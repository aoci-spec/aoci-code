package mcptools

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/databasebootstrap"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
	"github.com/aoci-spec/aoci-code/textassets"
)

type volumeMaintainCandidate struct {
	Domain              string `json:"domain"`
	Change              string `json:"change"`
	ObjectRef           string `json:"object_ref"`
	Path                string `json:"path,omitempty"`
	ExistingEntry       string `json:"existing_entry,omitempty"`
	ExistingEntrySHA256 string `json:"existing_entry_sha256,omitempty"`
	SourceSHA256        string `json:"source_sha256,omitempty"`
	EvidenceVersion     string `json:"evidence_version,omitempty"`
	EvidenceSHA256      string `json:"evidence_sha256,omitempty"`
	CandidateID         string `json:"candidate_id,omitempty"`
	// BatchID is carried by Database candidates (database_plan.batch_id). A
	// Code candidate carries none since 0.2.0: every candidate of a response
	// belongs to code_plan.batch_id, and repeating one identity per candidate
	// cost an eighth of every candidate on the default budget.
	BatchID            string                     `json:"batch_id,omitempty"`
	FileLines          *int                       `json:"file_lines,omitempty"`
	ExpectedE          []string                   `json:"expected_e,omitempty"`
	ModelAuthoringOnly bool                       `json:"model_authoring_only"`
	Importance         int                        `json:"importance,omitempty"`
	Cost               *cognitionOptimizationCost `json:"cost,omitempty"`
	SelectionReason    string                     `json:"selection_reason,omitempty"`
}

type volumeMaintainSets struct {
	Review []string `json:"review"`
	// ReviewTotal is the complete review-closure size when Review was cut to
	// the transport sample; zero means Review is complete. On an update batch
	// the relation closure routinely spans the Whole-Index, and that fact is
	// a count, not a path list the model must scroll.
	ReviewTotal int      `json:"review_total,omitempty"`
	Write       []string `json:"write"`
	// WriteTotal is the complete write-set size when Write was cut to the
	// transport sample; zero means Write is complete. While the response
	// carries candidates the write set is exactly their object references, so
	// the sample repeats nothing the candidates do not already say.
	WriteTotal int      `json:"write_total,omitempty"`
	Guard      []string `json:"guard"`
}

type volumeAuthoringBatch struct {
	LogicalPlan             string `json:"logical_plan"`
	BatchIdentity           string `json:"batch_identity"`
	TotalTargets            int    `json:"total_targets"`
	MaxEntries              int    `json:"max_entries"`
	TransportBudgetBytes    int    `json:"transport_budget_bytes,omitempty"`
	TransportBudgetExceeded bool   `json:"transport_budget_exceeded,omitempty"`
	// SourceLines is what this batch asks the model to read: the line counts
	// of its Code candidates, as file_lines reports each. SourceLinesBudget
	// is the bound the batch was cut under; a single larger file still ships,
	// alone.
	SourceLines          int    `json:"source_lines,omitempty"`
	SourceLinesBudget    int    `json:"source_lines_budget,omitempty"`
	Included             int    `json:"included"`
	Remaining            int    `json:"remaining"`
	CompleteCandidateSet bool   `json:"complete_candidate_set_for_current_batch"`
	ContinuationRequired bool   `json:"continuation_required"`
	CompositeIdentity    string `json:"composite_identity"`
	ScopePolicyIdentity  string `json:"scope_policy_identity"`
	NextAction           string `json:"next_action"`
}

type volumeMaintainResult struct {
	Version    int    `json:"version"`
	Status     string `json:"status"`
	Result     string `json:"result"`
	Aligned    bool   `json:"aligned"`
	NextAction string `json:"next_action"`
	// The continuation facts (action, instructions, commands, stop, batch,
	// review listing) are serialized before the candidate and governance lists
	// so that a Host reading the head of a large response acts on them (#162).
	Instructions []string `json:"instructions,omitempty"`
	// InstructionsRef replaces instructions and authoring_meta once this
	// process has sent them in the current refresh generation
	// (maintain_contract.go); include_instructions brings them back.
	InstructionsRef *maintainInstructionsRef `json:"instructions_ref,omitempty"`
	NextCommands    []string                 `json:"next_commands,omitempty"`
	// DatabaseBootstrap reports the completed auto-mode Database Volume
	// Bootstrap performed during this Maintain call (same shape as CLI accept).
	DatabaseBootstrap *databasebootstrap.Result `json:"database_bootstrap,omitempty"`
	// DatabaseBootstrapStopped carries only the redacted Diagnostic whitelist
	// when auto-mode Database Volume Bootstrap could not complete.
	DatabaseBootstrapStopped *databasebootstrap.Diagnostic `json:"database_bootstrap_stopped,omitempty"`
	// RootOverview invites the model to author the Root's two overview lines
	// once the index is aligned and they are still unauthored; advisory.
	RootOverview *rootOverviewInvite `json:"root_overview,omitempty"`
	// Stop carries an asset-level fact no candidate can repair, found before a batch
	// is issued, so that the model is not asked to author Entries the update path
	// would have to refuse. Absent otherwise.
	Stop *GlobalStopFacts `json:"stop,omitempty"`
	// volumeMoved and issueFailure never reach the wire: the Code Volume was
	// written between this call's load and its turn at the plan, so the call
	// starts over on the current bytes; or the batch could not be issued,
	// which is a failure to report and never an empty, aligned-looking answer.
	volumeMoved             bool
	issueFailure            string
	parallelOrphans         *parallelCodeOrphans
	deliveredBatch          bool
	releasePlanLock         func()
	publishCodeBatch        func() error
	checkParallelBudget     func(volumeMaintainResult) (int, error)
	lockErr                 error
	planMarker              string
	authoringContractDigest string
	Batch                   volumeAuthoringBatch `json:"authoring_batch"`
	// ObserveReview lists the Observe evidence a review_required policy is
	// waiting on, with the digest the observe_review intent confirms (#151).
	ObserveReview      *observeReviewListing            `json:"observe_review,omitempty"`
	RequestedScope     string                           `json:"requested_scope"`
	AffectedDomains    []string                         `json:"affected_domains"`
	Candidates         []volumeMaintainCandidate        `json:"candidates"`
	OrphanRemovals     []string                         `json:"orphan_remove_candidates"`
	OrphanRemovalTotal int                              `json:"orphan_remove_candidates_total,omitempty"`
	Sets               volumeMaintainSets               `json:"sets"`
	DatabasePlan       *dbcognition.Plan                `json:"database_plan,omitempty"`
	CodePlan           *codebatch.Plan                  `json:"code_plan,omitempty"`
	Governance         *volumegovernance.TransportFacts `json:"governance"`
	Receipt            cognitionReceipt                 `json:"cognition_receipt"`
	Metrics            autoMetrics                      `json:"metrics"`
	SemanticGenerated  bool                             `json:"semantic_generated"`
	NetworkAccessed    bool                             `json:"network_accessed"`
	AuthoringMeta      string                           `json:"authoring_meta,omitempty"`
	Optimization       *cognitionOptimizationStatus     `json:"optimization,omitempty"`
	// ServiceBinaryReplacedOnDisk is a purely advisory fact: the service binary on disk now differs from the one this process
	// started with, and the host should restart the MCP integration when convenient. It blocks no flow and is absent when there is no drift.
	ServiceBinaryReplacedOnDisk bool `json:"service_binary_replaced_on_disk,omitempty"`
}

// maintainReloadAttempts bounds how often one Maintain starts over because a
// sibling's Apply landed between its load and its turn at the plan.
const maintainReloadAttempts = 4

func reloadMaintainContext(root string, attempt int) (*cognitionRepoCtx, *mcp.CallToolResult) {
	if attempt >= maintainReloadAttempts {
		const reason = machinecontract.MaintainReasonSnapshotChanged
		result := errResult(errWriteConflict, reason, writeMessage("entry.batch.hint.replan"))
		result.StructuredContent = map[string]any{
			"status":                autoStatusStopped,
			"error_code":            errWriteConflict,
			"reason_code":           reason,
			"next_action":           machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch,
			"formal_writes_started": false,
		}
		return nil, result
	}
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return nil, failResult(fail)
	}
	return loaded, nil
}

// maintainAutoBootstrapState tracks at most one auto-mode Database Volume
// Bootstrap within a single Maintain call chain so reload never loops and the
// successful Result travels onto the reloaded authoring response.
type maintainAutoBootstrapState struct {
	attempted bool
	result    *databasebootstrap.Result
}

var beforeMaintainAutoBootstrap = func(string) {}

// afterMaintainAutoBootstrap runs once this call's own Bootstrap has landed,
// before the reload; tests use it to fail a later step.
var afterMaintainAutoBootstrap = func(string) {}

// withLandedDatabaseBootstrap keeps an error honest after this call's own
// Bootstrap already wrote the Database Volume: whichever later step failed,
// the result still reports the landed Result and that formal writes started,
// in the structured content and in the text a text-only Host reads.
func withLandedDatabaseBootstrap(failure *mcp.CallToolResult, landed *databasebootstrap.Result) *mcp.CallToolResult {
	if failure == nil || landed == nil || !failure.IsError {
		return failure
	}
	structured, _ := failure.StructuredContent.(map[string]any)
	if structured == nil {
		structured = map[string]any{}
	}
	structured["formal_writes_started"] = true
	structured["database_bootstrap"] = landed
	failure.StructuredContent = structured
	if wire, err := json.Marshal(map[string]any{"formal_writes_started": true, "database_bootstrap": landed}); err == nil {
		failure.Content = append(failure.Content, &mcp.TextContent{Text: string(wire)})
	}
	return failure
}

func handleVolumeMaintain(root, serviceVersion, requestedScope string, includeInstructions bool, loaded *cognitionRepoCtx, refreshSession *cognitionRefreshSession) *mcp.CallToolResult {
	autoBootstrap := &maintainAutoBootstrapState{}
	// Every error return after this call's own Bootstrap landed, however deep
	// in the reload chain, passes through here and keeps the landed write.
	return withLandedDatabaseBootstrap(
		handleVolumeMaintainAttempt(root, serviceVersion, requestedScope, includeInstructions, loaded, refreshSession, 1, autoBootstrap),
		autoBootstrap.result)
}

func handleVolumeMaintainAttempt(root, serviceVersion, requestedScope string, includeInstructions bool, loaded *cognitionRepoCtx, refreshSession *cognitionRefreshSession, attempt int, autoBootstrap *maintainAutoBootstrapState) *mcp.CallToolResult {
	start := time.Now()
	if requestedScope != "" && requestedScope != cognition.ScopeCode && requestedScope != cognition.ScopeDatabase && requestedScope != cognition.ScopeAll {
		return failResult(&Fail{Code: errBadArgs, Msg: "maintain_scope_invalid"})
	}
	if loaded.set.LayoutMode != cognition.LayoutVolumesV1 {
		return handleLegacyReadOnlyMaintain(root, serviceVersion)
	}
	reload := func() *mcp.CallToolResult {
		reloaded, failure := reloadMaintainContext(root, attempt)
		if failure != nil {
			return failure
		}
		return handleVolumeMaintainAttempt(root, serviceVersion, requestedScope, includeInstructions, reloaded, refreshSession, attempt+1, autoBootstrap)
	}
	// Bootstrap is attempted at most once per call, so the reload that follows
	// it is bounded on its own and not charged against maintainReloadAttempts,
	// which counts siblings' Applies landing under this call.
	reloadAfterBootstrap := func() *mcp.CallToolResult {
		reloaded, failure := loadCognitionCtx(root)
		if failure != nil {
			return failResult(failure)
		}
		return handleVolumeMaintainAttempt(root, serviceVersion, requestedScope, includeInstructions, reloaded, refreshSession, attempt, autoBootstrap)
	}
	// The snapshot the verdict was computed from binds the candidates: the
	// digest a target had when it was judged missing or stale, with no second
	// read of the tree.
	planMarker := codebatch.ParallelPlanMarker(root)
	facts, state, err := volumegovernance.AssessWithSnapshot(root, loaded.cfg, loaded.set)
	var badBaseline *volumegovernance.BaselineRestoreError
	assessment := codePlanAssessment{planMarker: planMarker, restore: true}
	switch {
	case errors.As(err, &badBaseline):
		assessment.baselineSHA256 = badBaseline.BaselineSHA256
	case facts != nil && facts.Result == volumegovernance.ResultBlocked && len(facts.RestoreSet()) > 0:
		assessment.baselineSHA256 = facts.BaselineSHA256
		assessment.recoveryPending = facts.RecoveryPending
	}
	if assessment.baselineSHA256 != "" {
		release, moved, lockErr := lockPlanOnLoadedVolume(root, loaded, &assessment)
		if lockErr != nil {
			return failResult(maintainLockFailure(lockErr))
		}
		if moved {
			return reload()
		}
		defer release()
	}
	if err != nil {
		// An unreadable Baseline names its own way out (a merge that left
		// conflict markers); the caller gets it instead of a bare internal code.
		if badBaseline != nil {
			return failResult(&Fail{Code: errIndexInvalid, Msg: "volumes_governance_baseline_invalid",
				Hint: machinecontract.MaintainActionRestoreFormalAssets + ": " + badBaseline.Command})
		}
		return failResult(&Fail{Code: errInternal, Msg: "volumes_governance_facts_invalid"})
	}
	requested := map[string]bool{
		cognition.ScopeCode:     requestedScope == "" || requestedScope == cognition.ScopeAll || requestedScope == cognition.ScopeCode,
		cognition.ScopeDatabase: requestedScope == "" || requestedScope == cognition.ScopeAll || requestedScope == cognition.ScopeDatabase,
	}
	var databaseBootstrapStopped *databasebootstrap.Diagnostic
	// Auto-mode Maintain runs Database Cognition Bootstrap directly once Code
	// is aligned and accepted Evidence is ready. AutoBootstrap acquires the
	// repository index lock itself; Maintain holds no index lock here because
	// assessment.baselineSHA256 is non-empty only on ResultBlocked restore
	// stops, never on bootstrap_database_cognition.
	if !autoBootstrap.attempted &&
		assessment.baselineSHA256 == "" &&
		facts.AutoBootstrapDatabaseOnMaintain() &&
		requested[cognition.ScopeDatabase] {
		autoBootstrap.attempted = true
		beforeMaintainAutoBootstrap(root)
		bootResult, deferred, bootErr := databasebootstrap.AutoBootstrap(root, time.Now())
		switch {
		case bootErr != nil:
			diagnostic := databasebootstrap.Diagnose(bootErr)
			databaseBootstrapStopped = &diagnostic
		case deferred != nil:
			diagnostic := deferred.Diagnostic
			databaseBootstrapStopped = &diagnostic
		case bootResult != nil:
			autoBootstrap.result = bootResult
			afterMaintainAutoBootstrap(root)
			return reloadAfterBootstrap()
		default:
			// A concurrent caller created the Database Volume between this
			// call's load and AutoBootstrap: the facts above are stale, so
			// start over from the landed Volume instead of reporting them.
			return reloadAfterBootstrap()
		}
	}
	refreshSession.RecordAlignedIdentity(
		newVolumeCognitionReceipt(root, serviceVersion, loaded.set, mustVolumeScope(loaded.set)).ScopeIdentity,
		facts.GovernanceAligned)
	result := volumeMaintainResult{
		Version: 1, Status: autoStatusStopped, Result: facts.Result, Aligned: facts.GovernanceAligned,
		DatabaseBootstrap: autoBootstrap.result, DatabaseBootstrapStopped: databaseBootstrapStopped,
		RequestedScope: requestedScope, AffectedDomains: append([]string{}, facts.AffectedDomains...),
		Candidates: []volumeMaintainCandidate{}, OrphanRemovals: []string{},
		Sets:       volumeMaintainSets{Review: []string{}, Write: []string{}, Guard: []string{"root", "meta"}},
		Governance: &volumegovernance.TransportFacts{Facts: facts}, Receipt: newVolumeCognitionReceipt(root, serviceVersion, loaded.set, mustVolumeScope(loaded.set)),
		Metrics: autoMetrics{AOCIToolCalls: 1}, SemanticGenerated: false, NetworkAccessed: false,
		ServiceBinaryReplacedOnDisk: serviceBinaryReplacedOnDisk(),
		NextAction:                  facts.NextRequiredAction,
		Batch: volumeAuthoringBatch{MaxEntries: codeBatchLimit(loaded.cfg),
			CompositeIdentity: facts.CompositeIdentity, ScopePolicyIdentity: facts.ManagedScope.PolicyIdentity},
	}
	codeWork := volumegovernance.CodeAuthoringWork{}
	if requested[cognition.ScopeCode] {
		codeWork = volumegovernance.CodeAuthoringWorkForFacts(loaded.set, facts)
	}

	// Pending Observe evidence alone is no reason to withhold the batch when
	// the posture lets the model confirm it: the batch is issued beside the
	// listing and confirms it on the way in (2026-11-01).
	observeRides := facts.NextRequiredAction == machinecontract.ActionReviewObservedEvidence && observeReviewRidesWithBatch(root, facts)

	base := result
	codeLimit, databaseLimit := codeBatchLimit(loaded.cfg), codeBatchLimit(loaded.cfg)
	var data []byte
	defer func() {
		if result.releasePlanLock != nil {
			result.releasePlanLock()
		}
	}()
	for {
		result = base
		if (facts.Result != volumegovernance.ResultBlocked && facts.Result != volumegovernance.ResultEvidenceRequired) || observeRides {
			if requested[cognition.ScopeCode] && facts.Code.Enabled {
				result.planMarker = planMarker
				buildVolumeCodeCandidates(root, loaded, &result, codeWork, snapshotOfState(state), codeLimit, codeContractOnWire(loaded.cfg, loaded.set, refreshSession, includeInstructions), refreshSession)
				if result.volumeMoved {
					return reload()
				}
				if result.lockErr != nil {
					return failResult(maintainLockFailure(result.lockErr))
				}
				if result.issueFailure != "" {
					return failResult(&Fail{Code: errInternal, Msg: "code_batch_issue_failed: " + result.issueFailure, Hint: writeMessage("entry.batch.hint.replan")})
				}
			}
			// Code siblings issued in parallel plan against the Database Volume's
			// bytes: a Database batch beside them would stale every sibling still
			// being authored once it applies (audit G2-05), so Database waits
			// until the siblings are in.
			if result.Stop == nil && requested[cognition.ScopeDatabase] && facts.Database.Enabled && !codeSiblingsIssued(result) &&
				!codeSiblingsOutstandingOnDisk(root, facts, loaded.set) {
				buildVolumeDatabaseCandidates(root, loaded, &result, min(databaseLimit, codeBatchLimit(loaded.cfg)-len(result.Candidates)))
			}
		}
		if failure := finishVolumeMaintainResult(root, loaded, &result, requested, codeWork, observeRides, includeInstructions, refreshSession); failure != nil {
			return failure
		}
		result.Metrics.DeterministicMs = elapsedMilliseconds(start)
		result.Metrics.SemanticFiles = len(result.Candidates)
		var fits bool
		data, fits, err = maintainPayload(result, loaded.cfg)
		if err != nil {
			return failResult(&Fail{Code: errInternal, Msg: "volumes_maintain_result_invalid"})
		}
		narrowSiblingLimit := 0
		if fits && result.checkParallelBudget != nil {
			narrowSiblingLimit, err = result.checkParallelBudget(result)
			if err != nil {
				return failResult(&Fail{Code: errInternal, Msg: "volumes_maintain_result_invalid"})
			}
			fits = narrowSiblingLimit == 0
		}
		if fits {
			break
		}
		databaseCount := 0
		if result.DatabasePlan != nil {
			databaseCount = result.DatabasePlan.TargetCount
		}
		if result.CodePlan == nil && databaseCount > 1 {
			budget := maintainTransportBudget(loaded.cfg)
			lockRelease := result.releasePlanLock
			lo, hi := 1, databaseCount-1
			var bestResult volumeMaintainResult
			var bestData []byte
			foundBest := false
			for lo <= hi {
				mid := lo + (hi-lo)/2
				candidateResult := base
				buildVolumeDatabaseCandidates(root, loaded, &candidateResult, mid)
				if failure := finishVolumeMaintainResult(root, loaded, &candidateResult, requested, codeWork, observeRides, includeInstructions, refreshSession); failure != nil {
					return failure
				}
				candidateResult.Metrics.DeterministicMs = elapsedMilliseconds(start)
				candidateResult.Metrics.SemanticFiles = len(candidateResult.Candidates)
				candidateData, candidateFits, candidateErr := maintainPayload(candidateResult, loaded.cfg)
				if candidateErr != nil {
					return failResult(&Fail{Code: errInternal, Msg: "volumes_maintain_result_invalid"})
				}
				if candidateFits && len(candidateData)+1 <= budget {
					bestResult = candidateResult
					bestData = candidateData
					foundBest = true
					lo = mid + 1
				} else {
					if mid == 1 && candidateFits && !foundBest {
						bestResult = candidateResult
						bestData = candidateData
						foundBest = true
					}
					hi = mid - 1
				}
			}
			if !foundBest {
				return failResult(&Fail{Code: errInternal, Msg: "volumes_maintain_result_invalid"})
			}
			bestResult.releasePlanLock = lockRelease
			result = bestResult
			data = bestData
			break
		}
		if databaseCount > 0 {
			databaseLimit = databaseCount / 2
		} else if narrowSiblingLimit > 0 {
			codeLimit = narrowSiblingLimit
		} else if len(result.Candidates) > 1 {
			codeLimit = len(result.Candidates) - 1
		} else {
			return failResult(&Fail{Code: errInternal, Msg: "volumes_maintain_result_invalid"})
		}
		if result.releasePlanLock != nil {
			// This attempt may have reconciled its own solo mark. Remember
			// that postimage while the lock still excludes other writers.
			planMarker = codebatch.ParallelPlanMarker(root)
			result.releasePlanLock()
			result.releasePlanLock = nil
		}
	}
	if result.DatabasePlan != nil {
		if err := dbcognition.PublishPlan(root, *result.DatabasePlan); err != nil {
			return failResult(&Fail{Code: errInternal, Msg: "database_candidate_batch_issue_failed", Hint: writeMessage("entry.batch.hint.replan")})
		}
	}
	if result.publishCodeBatch != nil {
		if err := result.publishCodeBatch(); err != nil {
			return failResult(&Fail{Code: errInternal, Msg: "code_batch_issue_failed: " + err.Error(), Hint: writeMessage("entry.batch.hint.replan")})
		}
	}
	response := maintainResponse(data, result, refreshSession)
	if refreshSession != nil && !response.IsError {
		refreshSession.noteSemanticThreshold(
			semanticFactsFromVolumeGovernance(loaded, facts).Count,
			loaded.cfg.CognitionRefreshThreshold,
		)
	}
	ledgerResult := ledger.ResultOK
	if result.Status == autoStatusStopped || response.IsError {
		ledgerResult = ledger.ResultError
	} else if result.Status == autoStatusRepairRequired {
		ledgerResult = ledger.ResultRepairRequired
	}
	event := ledger.Event{Op: "maintain", Source: ledger.SourceAgent,
		Result: ledgerResult, PathsCount: len(result.Candidates), DurationMs: result.Metrics.DeterministicMs,
		AOCIToolCalls: 1, SemanticFiles: len(result.Candidates),
		GovernanceResult: result.Result, NextAction: result.NextAction, FormalWritesStarted: ledgerFlag(result.DatabaseBootstrap != nil),
		BatchID: result.Batch.BatchIdentity}
	if result.CodePlan != nil && result.CodePlan.BatchID != "" {
		event.BatchID = result.CodePlan.BatchID
	}
	if result.Status == autoStatusStopped {
		event.Blocker = maintainBlocker(facts, databaseOrphans(result.OrphanRemovals), result.Stop != nil)
	}
	ledger.Append(root, loaded.cfg.LedgerEnabled, event)
	return response
}

// finishVolumeMaintainResult assembles the response without publishing any receipts.
// The same binding and authoring envelope is measured before it is delivered.
func finishVolumeMaintainResult(root string, loaded *cognitionRepoCtx, result *volumeMaintainResult, requested map[string]bool, codeWork volumegovernance.CodeAuthoringWork, observeRides, includeInstructions bool, refreshSession *cognitionRefreshSession) *mcp.CallToolResult {
	facts := result.Governance.Facts
	result.Batch.TotalTargets = volumeAuthoringTargetCount(facts, requested, codeWork)
	result.Batch.Included = len(result.Candidates)
	result.Batch.SourceLines, result.Batch.SourceLinesBudget = batchSourceLines(result.Candidates)
	result.Batch.Remaining = result.Batch.TotalTargets - result.Batch.Included
	if result.Batch.Remaining < 0 {
		result.Batch.Remaining = 0
	}
	result.Batch.CompleteCandidateSet = len(result.Candidates) > 0
	result.Batch.ContinuationRequired = result.Batch.Remaining > 0
	if codeSiblingsIssued(*result) {
		// Siblings issued ahead hold targets this response does not carry:
		// remaining counts what no sibling holds plus the Database work held
		// back, and the plan continues while either is outstanding.
		databaseOutstanding := 0
		if requested[cognition.ScopeDatabase] && facts.Database.Enabled {
			databaseOutstanding = databaseAuthoringTargetCountForFacts(facts)
		}
		result.Batch.Remaining = result.CodePlan.Remaining + databaseOutstanding
		result.Batch.ContinuationRequired = result.CodePlan.ContinuationRequired || databaseOutstanding > 0
	}
	result.Batch.NextAction = "author_complete_current_machine_batch"
	for _, item := range facts.DatabaseCognition.Items {
		if requested[cognition.ScopeDatabase] && item.State == machinecontract.DatabaseCognitionOrphan {
			result.OrphanRemovals = append(result.OrphanRemovals, item.ObjectRef)
		}
	}
	if requested[cognition.ScopeCode] {
		addMaintainCodeOrphans(result, facts.CodeDrift.Orphan)
	} else {
		result.OrphanRemovalTotal = len(result.OrphanRemovals)
	}
	result.Batch.LogicalPlan, result.Batch.BatchIdentity = volumeBatchIdentities(*result)
	result.Sets.Write = candidateRefs(result.Candidates)
	result.Sets.Review = reviewClosure(loaded.set, loaded.cfg, result.Candidates)
	if facts.Code.Enabled {
		result.Sets.Guard = append(result.Sets.Guard, cognition.ScopeCode)
	}
	if facts.Database.Enabled {
		result.Sets.Guard = append(result.Sets.Guard, cognition.ScopeDatabase, "database_evidence", "database_binding")
	}
	result.Sets.Guard = sortedUniqueStrings(result.Sets.Guard)

	switch {
	case result.Stop != nil:
		// A directory in the batch that would be issued has no section header that
		// reads back to it. No Entry edit clears that, so the batch is withheld and
		// the operator's way out is the answer; issuing it would have the model author
		// every Entry only for the update to stop, and the same batch come back.
		result.Status, result.Aligned, result.Result, result.NextAction = autoStatusStopped, false, volumegovernance.ResultBlocked, "resolve_unspellable_directory"
		result.Batch.NextAction = result.NextAction
	case facts.Result == volumegovernance.ResultEvidenceRequired:
		result.Status, result.Aligned = autoStatusStopped, false
		if result.DatabaseBootstrapStopped != nil {
			result.NextAction = machinecontract.DatabaseCognitionActionBootstrapVolume
			result.NextCommands = composeNextCommands(nextCommandPrefixFor(root), machinecontract.RemediationCommandDatabaseBootstrap)
		} else {
			result.NextCommands = evidenceNextCommands(root, facts)
		}
	case observeRides && len(result.Candidates) > 0:
		// Observe evidence waits beside authoring work and the posture lets the
		// model confirm it: the listing rides with the batch and the batch
		// confirms it through its own observe_review, one call instead of
		// three. A person's posture keeps the stop below.
		result.Status, result.Aligned, result.Result, result.NextAction = autoStatusRepairRequired, false, volumegovernance.ResultAuthoringRequired, result.Batch.NextAction
		result.ObserveReview = observeReviewForBatch(facts)
	case facts.Result == volumegovernance.ResultBlocked || len(databaseOrphans(result.OrphanRemovals)) > 0:
		// A Database orphan still goes through aoci_remove_entry; a Code orphan
		// is authoring work the batch below clears through removals.
		result.Status, result.Aligned, result.Result = autoStatusStopped, false, volumegovernance.ResultBlocked
		result.NextAction = blockedNextAction(facts, databaseOrphans(result.OrphanRemovals))
		result.NextCommands = blockedNextCommands(root, facts, databaseOrphans(result.OrphanRemovals))
		result.ObserveReview = observeReviewFor(facts)
	case len(result.Candidates) > 0:
		result.Status, result.Aligned, result.Result, result.NextAction = autoStatusRepairRequired, false, volumegovernance.ResultAuthoringRequired, result.Batch.NextAction
	case len(result.OrphanRemovals) > 0:
		// Nothing to author, only orphans to drop: one aoci_update_entry call
		// with removals and no entries closes them.
		result.Status, result.Aligned, result.Result = autoStatusRepairRequired, false, volumegovernance.ResultAuthoringRequired
		result.NextAction = machinecontract.MaintainActionRemoveOrphansInBatch
	default:
		result.Status, result.Aligned, result.Result, result.NextAction = autoStatusApplied, true, volumegovernance.ResultAligned, "none"
		result.RootOverview = rootOverviewInvitation(loaded, facts)
	}
	// A withheld or completed batch must never ask the host to author candidates
	// that were not issued: the batch action is the top-level action, including
	// an empty blocked batch and an aligned one (#162).
	result.Batch.NextAction = result.NextAction
	if result.Result == volumegovernance.ResultBlocked {
		var instructionErr error
		result.Instructions, instructionErr = textassets.BlockedContinuationInstructions(textassets.ActiveLocale())
		if result.NextAction == machinecontract.ActionReviewObservedEvidence {
			result.Instructions, instructionErr = textassets.ObservedReviewInstructions(textassets.ActiveLocale())
		}
		if instructionErr != nil {
			return failResult(&Fail{Code: errInternal, Msg: "volume_authoring_contract_invalid"})
		}
		if result.NextAction == machinecontract.MaintainActionExplicitOrphanRemove && hasDatabaseOrphanCandidate(result.OrphanRemovals) {
			result.Instructions = append(result.Instructions, mcpMessage("maintain.database_orphan_remove_instruction"))
		}
	}
	if len(result.Candidates) > 0 {
		// Whichever arm was taken, a response that names candidates carries the
		// contract to author them. Until v0.1.0-rc14 held sources were dressed as
		// orphans, the blocked arm ran first, and the candidates it still listed
		// came without authoring_meta or instructions, so a model told to author
		// had nothing to author against. The invariant lives here rather than in
		// one arm so no future arm can repeat that.
		affected := candidateDomains(result.Candidates)
		contract, contractErr := buildAuthoringContract(loaded.cfg, loaded.set.Meta.Raw, affected)
		if contractErr != nil {
			return failResult(&Fail{Code: errInternal, Msg: "volume_authoring_contract_invalid"})
		}
		// The continuation instructions of a blocked result that still lists
		// candidates stay ahead of the contract, and so does the one line that
		// tells the model to drop the listed orphans in this same batch.
		lead := append([]string{}, result.Instructions...)
		if result.ObserveReview != nil && result.Result == volumegovernance.ResultAuthoringRequired {
			lead = append(lead, mcpMessage("maintain.observe_review_in_batch_instruction", result.ObserveReview.ReviewDigest))
		}
		if len(result.OrphanRemovals) > 0 && result.Result == volumegovernance.ResultAuthoringRequired {
			lead = append(lead, mcpMessage("maintain.orphan_removals_instruction"))
		}
		if others := parallelSiblingsToHandOut(result.CodePlan); others > 0 {
			lead = append(lead, mcpMessage("maintain.parallel_siblings_instruction", others))
		}
		attachAuthoringContract(result, contract, nil, refreshSession, includeInstructions)
		if len(lead) > 0 {
			result.Instructions = append(lead, result.Instructions...)
		}
	} else if result.NextAction == machinecontract.MaintainActionRemoveOrphansInBatch {
		result.Instructions = append(result.Instructions, mcpMessage("maintain.orphan_removals_instruction"))
	}
	return nil
}

// addMaintainCodeOrphans uses the same combined candidate/removal ceiling
// that Apply validates. Database orphans remain separate removal actions.
func addMaintainCodeOrphans(result *volumeMaintainResult, orphans []string) {
	result.OrphanRemovalTotal = len(result.OrphanRemovals) + len(orphans)
	carried := codeOrphansForBatch(orphans, len(result.Candidates))
	held := len(carried)
	if result.parallelOrphans != nil {
		carried, held = result.parallelOrphans.carried, result.parallelOrphans.held
	}
	for _, path := range carried {
		result.OrphanRemovals = append(result.OrphanRemovals, "code:"+path)
	}
	sort.Strings(result.OrphanRemovals)
	result.Batch.Remaining += len(orphans) - held
	result.Batch.ContinuationRequired = result.Batch.ContinuationRequired || len(orphans) > held
	result.Batch.CompleteCandidateSet = result.Batch.CompleteCandidateSet || len(carried) > 0
}

func codeOrphansForBatch(orphans []string, candidates int) []string {
	return orphans[:min(len(orphans), machinecontract.EntriesBatchMaxItems-candidates)]
}

// SnapshotOfState is the Code source snapshot a governance verdict was
// computed from, or nil when the state has none; the Guide hands it to
// PlanCodeBatchIncluded so its projection binds the digests Maintain will.
func SnapshotOfState(state *managedstate.State) map[string]baseline.Fingerprint {
	return snapshotOfState(state)
}

func snapshotOfState(state *managedstate.State) map[string]baseline.Fingerprint {
	if state == nil {
		return nil
	}
	return state.Snapshot
}

func candidateDomains(candidates []volumeMaintainCandidate) []string {
	values := make([]string, 0, 2)
	for _, domain := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
		for _, candidate := range candidates {
			if candidate.Domain == domain {
				values = append(values, domain)
				break
			}
		}
	}
	return values
}

func mustVolumeScope(set *cognition.Set) cognition.ScopeView {
	view, _ := set.Scope(cognition.ScopeAll)
	return view
}

// buildVolumeCodeCandidates turns the shared authoring work into receipt-bound
// candidates: a target the Code Volume already describes is an update, any
// other is a create. The work set is the same value the batch total and Guide
// report, so the plan can never promise more than it issues.
func buildVolumeCodeCandidates(root string, loaded *cognitionRepoCtx, result *volumeMaintainResult, work volumegovernance.CodeAuthoringWork, snapshot map[string]baseline.Fingerprint, cutLimit int, contractOnWire bool, session *cognitionRefreshSession) {
	all, lines := codeCandidatesForWork(root, loaded.set, work, snapshot)
	var budget codebatch.Budget
	var ordered, selected []codebatch.Candidate
	if len(all) > 0 {
		budget = codeCandidateBudget(loaded.cfg, loaded.set, all, lines, contractOnWire)
		ordered, _ = codebatch.Select(all, 0)
		selected = cutMaintainCodeBatch(ordered, cutLimit, budget)
	}
	// The plan records are read and written under the index lock, on the
	// Volume bytes this call loaded: a sibling's Apply that landed since is
	// no reason to judge the plan broken, the call starts over instead. Work
	// that fits one batch with no plan on record touches no plan record and
	// takes no lock, as Maintain never did: a lock a killed writer left
	// behind must not hold up an ordinary Maintain. Plan records are only
	// ever dropped under the lock, so an unlocked Maintain can never remove
	// a plan another session recorded after this one looked.
	beforePlanRecordsCheck(root)
	recordsExist := codebatch.ParallelRecordsExist(root)
	afterPlanRecordsCheck(root)
	planLocked := recordsExist ||
		(loaded.cfg.CodeCognitionParallelBatchLimit() > 1 && len(selected) < len(all))
	if planLocked {
		assessment := codePlanAssessment{baselineSHA256: result.Governance.BaselineSHA256, planMarker: result.planMarker}
		release, moved, lockErr := lockPlanOnLoadedVolume(root, loaded, &assessment)
		if lockErr != nil {
			result.lockErr = lockErr
			return
		}
		if moved {
			result.volumeMoved = true
			return
		}
		result.releasePlanLock = release
	}
	if len(all) == 0 {
		if planLocked {
			_ = codebatch.RemoveParallelPlans(root)
			codebatch.ClearSoloBuild(root)
		}
		return
	}
	solo := planLocked && codebatch.SoloBuildCovers(root, all)
	parallelWork := planLocked && loaded.cfg.CodeCognitionParallelBatchLimit() > 1
	// Sibling batches exist for work one batch cannot hold: a plan with a
	// sibling still out continues, and work beyond one batch starts one.
	// Everything else is the single current batch, byte for byte, whatever
	// the parallel setting, so everyday maintenance never changes shape.
	// A Host that runs no subagents is recognised by what it does: a sibling
	// of the plan applied while the others were never handed to anyone.
	// Those are released, and until this authoring work is done the build is
	// one session's, served by full single batches.
	if parallel := loaded.cfg.CodeCognitionParallelBatchLimit(); parallelWork {
		outstanding, alone := parallelPlanState(root, parallelIdentitiesOf(result.Governance.Facts, loaded.set))
		if alone {
			_ = codebatch.RemoveParallelPlans(root)
			if err := codebatch.MarkSoloBuild(root, all); err != nil {
				result.issueFailure = err.Error()
				return
			}
			outstanding = false
			solo = true
		}
		if outstanding || (len(selected) < len(all) && !solo) {
			buildParallelCodeCandidates(root, loaded, result, ordered, lines, cutLimit, contractOnWire, parallel, session)
			return
		}
	}
	// One current batch per Maintain: a logical plan with nothing left out,
	// or left by a parallel setting that was since lowered, is dropped.
	if planLocked {
		_ = codebatch.RemoveParallelPlans(root)
	}
	if fail := firstUnspellableCandidate(root, loaded, selected); fail != nil {
		result.Stop = fail.GlobalStop
		return
	}
	ids := parallelIdentitiesOf(result.Governance.Facts, loaded.set)
	plan, publish, err := codebatch.PrepareBatch(ids, "", ordered, selected, codeBatchLimit(loaded.cfg), budget.Total)
	if err != nil {
		result.issueFailure = err.Error()
		return
	}
	result.publishCodeBatch = func() error { return publish(root) }
	result.CodePlan = transportCodePlan(plan)
	result.Batch.TransportBudgetBytes = plan.TransportBudgetBytes
	thresholds := optimizationEScaleThresholds(loaded.set)
	for _, candidate := range plan.Candidates {
		item := volumeMaintainCandidate{Domain: cognition.ScopeCode,
			Change: candidate.Change, ObjectRef: candidate.ObjectRef, Path: candidate.Path,
			ExistingEntry: candidate.ExistingEntry, SourceSHA256: candidate.SourceSHA256,
			CandidateID: candidate.CandidateID, ModelAuthoringOnly: true}
		fillVolumeCandidateScale(root, thresholds, &item)
		result.Candidates = append(result.Candidates, item)
	}
}

// codeCandidatesForWork turns the shared authoring work into the candidate list
// a batch is cut from: a target the Code Volume already describes is an update
// carrying its existing Entry, any other is a create. Maintain plans from it and
// the Guide projects the same batch from it (PlanCodeBatchIncluded). A
// target's digest is the one in the snapshot the verdict was computed from,
// so no target is read again (on a first build every target is a candidate
// every round; a path the snapshot lacks is hashed). Its line count is taken
// from the fingerprint cache only when the cache holds it for the file as it
// stands, never by reading: the count feeds the transport budget (the width
// of file_lines and expected_e), while the wire values are counted from the
// bytes the digest binds (fillVolumeCandidateScale). Nothing is stored, so
// the cache is not saved.
func codeCandidatesForWork(root string, set *cognition.Set, work volumegovernance.CodeAuthoringWork, snapshot map[string]baseline.Fingerprint) ([]codebatch.Candidate, map[string]int) {
	all := []codebatch.Candidate{}
	lines := map[string]int{}
	cache := baseline.OpenFingerprintCache(root)
	for _, path := range work.Targets {
		absolute := filepath.Join(root, filepath.FromSlash(path))
		fingerprint, known := snapshot[path]
		if !known || fingerprint.SHA256 == "" {
			hashed, hashErr := baseline.HashFile(absolute)
			if hashErr != nil {
				continue
			}
			fingerprint = hashed
		}
		if index.ShouldCheckEScalePath(path) {
			if count, ok := cache.KnownLines(absolute, path); ok {
				lines[path] = count
			}
		}
		if object := cognitionObjectByRef(set.Volumes[cognition.ScopeCode], "code:"+path); object != nil {
			all = append(all, codebatch.Candidate{Target: codebatch.Target{Change: cognition.ImpactChangeUpdate,
				ObjectRef: object.CanonicalRef, Path: path, ExistingEntry: object.CanonicalLine,
				SourceSHA256: fingerprint.SHA256}})
			continue
		}
		all = append(all, codebatch.Candidate{Target: codebatch.Target{Change: cognition.ImpactChangeCreate,
			ObjectRef: "code:" + path, Path: path, SourceSHA256: fingerprint.SHA256}})
	}
	return all, lines
}

// firstUnspellableCandidate asks, for every directory a create candidate of this
// batch lives in, whether the writer could record it, and answers the refusal the
// update path would give for the first one it could not. The Volume is parsed
// once for the whole batch, a directory that already has a section costs a lookup,
// and a new one is judged on the section list without re-parsing, so the check
// stays a small fraction of Maintain on a large index.
func firstUnspellableCandidate(root string, loaded *cognitionRepoCtx, selected []codebatch.Candidate) *Fail {
	code := loaded.set.Volumes[cognition.ScopeCode]
	if code == nil {
		return nil
	}
	var probe *index.InsertProbe
	probed := map[string]bool{}
	for _, candidate := range selected {
		directory := path.Dir(candidate.Path)
		if candidate.Change != cognition.ImpactChangeCreate || probed[directory] {
			continue
		}
		probed[directory] = true
		if probe == nil {
			probe = index.NewInsertProbe(string(code.Raw), root)
		}
		var unspellable *index.DirectoryUnspellableError
		if err := probe.Check(candidate.Path); errors.As(err, &unspellable) {
			return directoryUnspellableFail(root, candidate.Path, config.AOCIPaths(root, code.Descriptor.Path).IndexPath, unspellable)
		}
	}
	return nil
}

func buildVolumeDatabaseCandidates(root string, loaded *cognitionRepoCtx, result *volumeMaintainResult, capacity int) {
	if capacity <= 0 {
		return
	}
	assessment := result.Governance.DatabaseCognition
	objectLimit, evidenceLimit := loaded.cfg.DatabaseCognitionBatchLimits()
	if objectLimit > capacity {
		objectLimit = capacity
	}
	plan, err := dbcognition.PreparePlanWithTargets(root, assessment, loaded.set, objectLimit, evidenceLimit, volumegovernance.DatabaseStructuralFRASRefs(result.Governance.Facts))
	if err != nil {
		return
	}
	result.DatabasePlan = &plan
	if result.Batch.TransportBudgetBytes == 0 {
		result.Batch.TransportBudgetBytes = maintainTransportBudget(loaded.cfg)
	}
	for _, candidate := range plan.Candidates {
		change := cognition.ImpactChangeUpdate
		if candidate.CognitionState == machinecontract.DatabaseCognitionMissing {
			change = cognition.ImpactChangeCreate
		}
		result.Candidates = append(result.Candidates, volumeMaintainCandidate{Domain: cognition.ScopeDatabase,
			Change: change, ObjectRef: candidate.ObjectRef, ExistingEntry: candidate.ExistingDatabaseEntry,
			EvidenceVersion: candidate.EvidenceVersion, EvidenceSHA256: candidate.TableEvidenceSHA256,
			CandidateID: candidate.CandidateID, BatchID: plan.BatchID, ModelAuthoringOnly: true})
	}
}

// codeSiblingsIssued reports a parallel Code plan in this response; only the
// parallel issuer sets LogicalPlan.
func codeSiblingsIssued(result volumeMaintainResult) bool {
	return result.CodePlan != nil && result.CodePlan.LogicalPlan != ""
}

func volumeAuthoringTargetCount(facts *volumegovernance.Facts, requested map[string]bool, work volumegovernance.CodeAuthoringWork) int {
	total := 0
	if requested[cognition.ScopeCode] {
		total += len(work.Targets)
	}
	if requested[cognition.ScopeDatabase] {
		total += databaseAuthoringTargetCountForFacts(facts)
	}
	return total
}

func databaseAuthoringTargetCountForFacts(facts *volumegovernance.Facts) int {
	if facts == nil {
		return 0
	}
	return databaseAuthoringTargetCount(facts.DatabaseCognition.Summary) + len(volumegovernance.DatabaseStructuralFRASRefs(facts))
}

func databaseAuthoringTargetCount(summary dbcognition.Summary) int {
	return summary.Missing + summary.Stale + summary.Unbaselined
}

func volumeBatchIdentities(result volumeMaintainResult) (string, string) {
	codePlanID := "-"
	if result.CodePlan != nil {
		codePlanID = result.CodePlan.PlanID
	}
	databasePlanID := "-"
	if result.DatabasePlan != nil {
		databasePlanID = result.DatabasePlan.BatchID
	}
	logical := sha256.Sum256([]byte(fmt.Sprintf("volumes-authoring-plan/v1\x00%s\x00%s\x00%d\x00%s\x00%s",
		result.Batch.CompositeIdentity, result.Batch.ScopePolicyIdentity, result.Batch.TotalTargets,
		codePlanID, databasePlanID)))
	// The envelope identity hashes each candidate under its domain's batch id,
	// the value the Code candidate used to carry on the wire, so the identity
	// is the one it has been since the envelope was introduced.
	batchIDs := map[string]string{}
	if result.CodePlan != nil {
		batchIDs[cognition.ScopeCode] = result.CodePlan.BatchID
	}
	if result.DatabasePlan != nil {
		batchIDs[cognition.ScopeDatabase] = result.DatabasePlan.BatchID
	}
	parts := make([]string, 0, len(result.Candidates))
	for _, candidate := range result.Candidates {
		parts = append(parts, strings.Join([]string{candidate.Domain, candidate.ObjectRef, batchIDs[candidate.Domain],
			candidate.CandidateID, candidate.SourceSHA256, candidate.EvidenceSHA256}, "\x00"))
	}
	batch := sha256.Sum256([]byte(fmt.Sprintf("volumes-authoring-batch/v1\x00%x\x00%s\x00%d",
		logical, strings.Join(parts, "\x1e"), result.Batch.Included)))
	return fmt.Sprintf("%x", logical), fmt.Sprintf("%x", batch)
}

func candidateRefs(candidates []volumeMaintainCandidate) []string {
	values := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		values = append(values, candidate.ObjectRef)
	}
	return sortedUniqueStrings(values)
}

func reviewClosure(set *cognition.Set, cfg *config.Config, candidates []volumeMaintainCandidate) []string {
	review := candidateRefs(candidates)
	impactCandidates := []cognition.ImpactCandidate{}
	for candidateIndex, candidate := range candidates {
		if candidate.ExistingEntry == "" {
			continue
		}
		impactCandidates = append(impactCandidates, cognition.ImpactCandidate{Change: cognition.ImpactChangeUpdate,
			ObjectRef: candidate.ObjectRef, CanonicalLine: candidate.ExistingEntry, OriginalCandidateIndex: candidateIndex + 1})
	}
	if len(impactCandidates) == 0 {
		return review
	}
	var budget *cognitionbudget.Policy
	if cfg != nil {
		effective := cfg.EffectiveCognitionBudget()
		budget = &effective
	}
	impact, err := cognition.ResolveImpactWithBudget(set, impactCandidates, budget)
	if err != nil {
		return review
	}
	for _, item := range impact.ReviewSet {
		review = append(review, item.Object)
	}
	return sortedUniqueStrings(review)
}

func sortedUniqueStrings(values []string) []string {
	sort.Strings(values)
	result := values[:0]
	for _, value := range values {
		if len(result) == 0 || result[len(result)-1] != value {
			result = append(result, value)
		}
	}
	return result
}

// fillVolumeCandidateScale supplies advisory physical evidence, never a Tag or
// Entry. Count and digest consume the same stream; a changed or unreadable
// source leaves the facts absent and the existing Apply source guard in force.
func fillVolumeCandidateScale(root string, thresholds *index.EScaleThresholds, candidate *volumeMaintainCandidate) {
	if candidate.Domain != cognition.ScopeCode || candidate.SourceSHA256 == "" || !index.ShouldCheckEScalePath(candidate.Path) {
		return
	}
	source, err := os.Open(filepath.Join(root, filepath.FromSlash(candidate.Path)))
	if err != nil {
		return
	}
	defer source.Close()
	digest := sha256.New()
	lines, err := afs.CountLines(io.TeeReader(source, digest))
	if err != nil || fmt.Sprintf("%x", digest.Sum(nil)) != candidate.SourceSHA256 {
		return
	}
	candidate.FileLines = &lines
	candidate.ExpectedE = index.ExpectedEScaleSymbols(lines, thresholds)
}

// batchSourceLines sums the line counts the batch's Code candidates carry and
// names the bound they were cut under; a batch without a counted Code
// candidate reports neither.
func batchSourceLines(candidates []volumeMaintainCandidate) (int, int) {
	total, counted := 0, false
	for _, candidate := range candidates {
		if candidate.Domain == cognition.ScopeCode && candidate.FileLines != nil {
			total += *candidate.FileLines
			counted = true
		}
	}
	if !counted {
		return 0, 0
	}
	return total, machinecontract.CodeCognitionBatchSourceLines
}

// parallelSiblingsToHandOut counts the sibling batches of the plan this
// response did not deliver and that are not applied yet: the ones another
// Agent session can take now.
func parallelSiblingsToHandOut(plan *codebatch.Plan) int {
	if plan == nil || plan.LogicalPlan == "" {
		return 0
	}
	others := 0
	for _, sibling := range plan.Siblings {
		if sibling.BatchID != plan.BatchID && sibling.State != "applied" {
			others++
		}
	}
	return others
}

// databaseOrphans keeps the orphan markers that are not Code paths: those
// still need aoci_remove_entry, while Code orphans ride as removals of the
// update batch and never block.
func databaseOrphans(orphans []string) []string {
	result := []string{}
	for _, orphan := range orphans {
		if !strings.HasPrefix(orphan, "code:") {
			result = append(result, orphan)
		}
	}
	return result
}

func hasDatabaseOrphanCandidate(orphans []string) bool {
	for _, orphan := range orphans {
		if strings.HasPrefix(orphan, "database://") {
			return true
		}
	}
	return false
}

// blockedNextAction names the blocker a stopped Maintain wants cleared. The
// orphan token is answered only when orphan_remove_candidates is non-empty;
// every other blocked reason names itself in Guide-stop precedence, so a Host
// that acts on next_action alone no longer tries to remove orphans that do not
// exist when the only blocker is a pending Observe review (#147).
func blockedNextAction(facts *volumegovernance.Facts, orphans []string) string {
	_, action := blockingFinding(facts, orphans)
	return action
}

// blockingFinding is the one choice of which finding stops a blocked Maintain
// and the action that clears it, in Guide-stop precedence: next_action and
// the Ledger's blocker read the same answer. code is empty when no finding
// names the stop.
func blockingFinding(facts *volumegovernance.Facts, orphans []string) (string, string) {
	if len(orphans) > 0 {
		return "orphan", machinecontract.MaintainActionExplicitOrphanRemove
	}
	return facts.BlockingRemediation()
}

// maintainBlocker names, for the Ledger, what stopped a Maintain: the
// unspellable directory that withholds a batch, otherwise the blocking
// finding.
func maintainBlocker(facts *volumegovernance.Facts, orphans []string, unspellable bool) string {
	if unspellable {
		return errDirectoryUnspellable
	}
	code, _ := blockingFinding(facts, orphans)
	return code
}

// ledgerFlag is a Ledger boolean that records false as well as true.
func ledgerFlag(value bool) *bool {
	return &value
}

// afterPlanRecordsCheck lets a test land another session's plan record
// between the unlocked check and the rest of the call; production never sets it.
var afterPlanRecordsCheck = func(string) {}

// beforePlanRecordsCheck lets a test land another session's plan, and the
// source change behind it, after this call assessed the tree.
var beforePlanRecordsCheck = func(string) {}

// maintainLockFailure answers a plan lock Maintain could not take the way an
// Apply answers it: another writer holding the lock is a conflict worth
// retrying, any other failure (a read-only .aoci, a permission error) is not.
func maintainLockFailure(lockErr error) *Fail {
	if errors.Is(lockErr, afs.ErrLockTimeout) {
		return lockTimeoutFail(lockErr)
	}
	return &Fail{
		Code: errInternal,
		Msg:  writeMessage("entry.batch.lock_failed", localeSafeWriteDetail(lockErr.Error())),
		Hint: writeMessage("entry.write.hint.lock_failed"),
	}
}

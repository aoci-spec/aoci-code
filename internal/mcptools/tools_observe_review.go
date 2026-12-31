package mcptools

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/scopechange"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

// aoci_maintain intent=observe_review records the Host's review of the
// Observe evidence a blocked Maintain listed (#151).
//
// The CLI route stays (scope status, then scope acknowledge); this one keeps a
// Host on MCP. The confirmation names the review_digest Maintain published and
// the list is recomputed, so bytes that moved after the listing void the
// confirmation instead of being acknowledged unread. It runs the transaction
// scope acknowledge runs, with the same Baseline, Ledger, CAS, Recovery, and
// authorization posture; a posture that needs a person saves the preview and
// hands the caller the human_approval request instead.

var observeReviewDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// observeReviewListLimit is the longest list Maintain shows in full, and so the
// longest a Host may confirm here. The Scope transaction acknowledges only the
// complete pending set and a Host cannot review what it was not shown, so a
// longer list has no confirmation on MCP: it goes through scope status and
// scope acknowledge, which the blocked Maintain's next_commands carry. A
// variable so a test can shorten it.
var observeReviewListLimit = machinecontract.MaintainTransportListLimit

type observeReviewPageKey struct {
	owner  volumeDeliveryOwner
	digest string
}

type observeReviewPageCoverage struct {
	total  int
	viewed []bool
}

const observeReviewPageMaxEntries = 64

func (s *cognitionRefreshSession) recordObserveReviewPage(owner volumeDeliveryOwner, digest string, total, offset, count int) {
	if s == nil || digest == "" || total <= 0 || offset < 0 || count <= 0 || offset+count > total {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observeReviewPages == nil {
		s.observeReviewPages = map[observeReviewPageKey]*observeReviewPageCoverage{}
	}
	key := observeReviewPageKey{owner: owner, digest: digest}
	cov, ok := s.observeReviewPages[key]
	if !ok || cov.total != total {
		if !ok {
			for len(s.observeReviewPages) >= observeReviewPageMaxEntries && len(s.observeReviewPageOrder) > 0 {
				oldest := s.observeReviewPageOrder[0]
				s.observeReviewPageOrder = s.observeReviewPageOrder[1:]
				delete(s.observeReviewPages, oldest)
			}
			s.observeReviewPageOrder = append(s.observeReviewPageOrder, key)
		}
		cov = &observeReviewPageCoverage{total: total, viewed: make([]bool, total)}
		s.observeReviewPages[key] = cov
	}
	for i := offset; i < offset+count; i++ {
		cov.viewed[i] = true
	}
}

func (s *cognitionRefreshSession) observeReviewFullyViewed(owner volumeDeliveryOwner, digest string, total int) bool {
	if s == nil || digest == "" || total <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cov := s.observeReviewPages[observeReviewPageKey{owner: owner, digest: digest}]
	if cov == nil || cov.total != total {
		return false
	}
	for _, seen := range cov.viewed {
		if !seen {
			return false
		}
	}
	return true
}

func (s *cognitionRefreshSession) observeReviewFirstUnviewedOffset(owner volumeDeliveryOwner, digest string, total int) int {
	if s == nil || digest == "" || total <= 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cov := s.observeReviewPages[observeReviewPageKey{owner: owner, digest: digest}]
	if cov == nil || cov.total != total {
		return 0
	}
	for i, seen := range cov.viewed {
		if !seen {
			return i
		}
	}
	return total
}

func (s *cognitionRefreshSession) clearObserveReviewPages(owner volumeDeliveryOwner, digest string) {
	if s == nil || digest == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.observeReviewPages, observeReviewPageKey{owner: owner, digest: digest})
}

type observeReviewRequest struct {
	ReviewDigest string `json:"review_digest"`
	ReviewedBy   string `json:"reviewed_by,omitempty"`
	Offset       *int   `json:"offset,omitempty"`
}

// toolCallRequest is an MCP tool call a host can make as written.
type toolCallRequest struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments"`
}

// observeReviewListing is what a Maintain blocked by observed_pending or an
// observe_review page fetch publishes: the pending evidence slice, the
// complete count, the digest binding the complete list, optional pagination
// pointers when Total exceeds observeReviewListLimit, and confirm_request once
// the Host has received the complete pending set.
type observeReviewListing struct {
	ReviewDigest string                              `json:"review_digest"`
	Total        int                                 `json:"total"`
	Offset       int                                 `json:"offset,omitempty"`
	PageSize     int                                 `json:"page_size,omitempty"`
	HasMore      bool                                `json:"has_more,omitempty"`
	NextOffset   int                                 `json:"next_offset,omitempty"`
	Evidence     []volumegovernance.ObservedEvidence `json:"evidence"`
	Truncated    bool                                `json:"truncated,omitempty"`
	NextPage     *toolCallRequest                    `json:"next_page_request,omitempty"`
	Confirm      *toolCallRequest                    `json:"confirm_request,omitempty"`
}

type observeReviewResult struct {
	Version             int                   `json:"version"`
	Status              string                `json:"status"`
	FormalWritesStarted bool                  `json:"formal_writes_started"`
	ReviewDigest        string                `json:"review_digest,omitempty"`
	Acknowledged        int                   `json:"acknowledged,omitempty"`
	AcknowledgedPaths   []string              `json:"acknowledged_paths,omitempty"`
	TransactionID       string                `json:"transaction_id,omitempty"`
	ReviewedBy          string                `json:"reviewed_by,omitempty"`
	ObserveReview       *observeReviewListing `json:"observe_review,omitempty"`
	PreviewFile         string                `json:"preview_file,omitempty"`
	HostDialogRequest   *toolCallRequest      `json:"host_dialog_request,omitempty"`
	Message             string                `json:"message"`
	NextAction          string                `json:"next_action"`
	NextCommands        []string              `json:"next_commands,omitempty"`
	// TerminalProof closes a test-only change: when the acknowledgement
	// leaves the repository aligned there is nothing for Maintain to issue,
	// so the review result carries the same proof a final Apply does.
	TerminalProof *TerminalProof `json:"terminal_proof,omitempty"`
}

// observeReviewFor is the listing a blocked Maintain carries, or nil when no
// Observe evidence waits for review.
func observeReviewFor(facts *volumegovernance.Facts) *observeReviewListing {
	return observeReviewForSession(facts, nil, volumeDeliveryOwner{})
}

func observeReviewForSession(facts *volumegovernance.Facts, session *cognitionRefreshSession, owner volumeDeliveryOwner) *observeReviewListing {
	if facts == nil || facts.ObservedReviewDigest == "" {
		return nil
	}
	total := len(facts.ObservedEvidence)
	if total <= observeReviewListLimit {
		return &observeReviewListing{
			ReviewDigest: facts.ObservedReviewDigest,
			Total:        total,
			Evidence:     facts.ObservedEvidence,
			Confirm:      observeReviewConfirmCall(facts.ObservedReviewDigest),
		}
	}
	if observeReviewListLimit <= 0 {
		return &observeReviewListing{
			ReviewDigest: facts.ObservedReviewDigest,
			Total:        total,
			Evidence:     []volumegovernance.ObservedEvidence{},
			Truncated:    true,
		}
	}
	return observeReviewPageListing(facts, 0, observeReviewListLimit, session, owner)
}

func observeReviewConfirmCall(digest string) *toolCallRequest {
	return &toolCallRequest{Tool: "aoci_maintain", Arguments: map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": digest, "reviewed_by": "{agent}",
		},
	}}
}

func observeReviewNextPageCall(digest string, nextOffset int) *toolCallRequest {
	return &toolCallRequest{Tool: "aoci_maintain", Arguments: map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": digest, "offset": nextOffset,
		},
	}}
}

func observeReviewPageListing(facts *volumegovernance.Facts, offset, end int, session *cognitionRefreshSession, owner volumeDeliveryOwner) *observeReviewListing {
	total := len(facts.ObservedEvidence)
	listing := &observeReviewListing{
		ReviewDigest: facts.ObservedReviewDigest,
		Total:        total,
		Offset:       offset,
		PageSize:     observeReviewListLimit,
		Evidence:     append([]volumegovernance.ObservedEvidence{}, facts.ObservedEvidence[offset:end]...),
		Truncated:    total > observeReviewListLimit,
	}
	if session != nil && session.observeReviewFullyViewed(owner, facts.ObservedReviewDigest, total) {
		listing.Confirm = observeReviewConfirmCall(facts.ObservedReviewDigest)
		return listing
	}
	if end < total {
		listing.HasMore = true
		listing.NextOffset = end
		listing.NextPage = observeReviewNextPageCall(facts.ObservedReviewDigest, end)
		return listing
	}
	// Reached the tail of the list without having viewed every earlier item:
	// point the Host back to the first unviewed offset instead of offering
	// confirm_request over unseen items.
	firstUnviewed := 0
	if session != nil {
		firstUnviewed = session.observeReviewFirstUnviewedOffset(owner, facts.ObservedReviewDigest, total)
	}
	if firstUnviewed < total {
		listing.HasMore = true
		listing.NextOffset = firstUnviewed
		listing.NextPage = observeReviewNextPageCall(facts.ObservedReviewDigest, firstUnviewed)
		return listing
	}
	listing.Confirm = observeReviewConfirmCall(facts.ObservedReviewDigest)
	return listing
}

func validateObserveReviewRequest(input maintainIn) *Fail {
	request := input.ObserveReview
	switch {
	case request == nil:
		return &Fail{Code: errBadArgs, Msg: "observe_review_request_required"}
	case input.Scope != "" || len(input.ObjectRefs) != 0 || input.Filter != "" || input.ApprovalRequest != nil || input.BatchID != "":
		return &Fail{Code: errBadArgs, Msg: "observe_review_takes_only_observe_review"}
	case !observeReviewDigestPattern.MatchString(request.ReviewDigest):
		return &Fail{Code: errBadArgs, Msg: "observe_review_digest_invalid"}
	case request.Offset != nil && request.ReviewedBy != "":
		return &Fail{Code: errBadArgs, Msg: "observe_review_offset_and_reviewer_conflict"}
	case request.Offset != nil:
		if *request.Offset < 0 {
			return &Fail{Code: errBadArgs, Msg: "observe_review_offset_invalid"}
		}
		return nil
	case !cognitiontxn.ValidAuditActor(request.ReviewedBy):
		return &Fail{
			Code: errBadArgs,
			Msg:  "observe_review_reviewer_invalid",
			Findings: []cognition.RepairFinding{{
				Field:    "observe_review.reviewed_by",
				RuleCode: "observe_review_reviewer_invalid",
				Code:     "observe_review_reviewer_invalid",
				Expected: cognitiontxn.AuditActorPattern,
				Actual:   request.ReviewedBy,
			}},
			Repairable: true,
		}
	}
	return nil
}

func handleObserveReview(root string, input maintainIn) *mcp.CallToolResult {
	return handleObserveReviewFor(root, input, nil, volumeDeliveryOwner{direct: "direct"})
}

func handleObserveReviewFor(root string, input maintainIn, refreshSession *cognitionRefreshSession, owner volumeDeliveryOwner) *mcp.CallToolResult {
	start := time.Now()
	if fail := validateObserveReviewRequest(input); fail != nil {
		return failResult(fail)
	}
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return failResult(fail)
	}
	if loaded.set.LayoutMode != cognition.LayoutVolumesV1 {
		return failResult(legacyReadOnlyFail())
	}
	facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
	if err != nil {
		return failResult(&Fail{Code: errInternal, Msg: "volumes_governance_facts_invalid"})
	}
	if facts.ManagedScope.ScopeChangeRequired {
		return failResult(&Fail{Code: errBadArgs, Msg: "observe_review_requires_active_policy",
			Hint: mcpMessage("mcp.observe_review.hint.activate_first")})
	}
	request := input.ObserveReview
	// Read-only pagination mode (#239): offset fetches one page bound to the
	// current review_digest and records the delivered range for this Host
	// session; once every item [0, total) has been shown, confirm_request is
	// attached and the full set can be confirmed over MCP.
	if request.Offset != nil {
		result := &observeReviewResult{Version: 1}
		switch {
		case facts.ObservedReviewDigest == "":
			result.Status, result.Message = machinecontract.ObserveReviewStatusNotPending, mcpMessage("mcp.observe_review.not_pending")
			result.NextAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
		case facts.ObservedReviewDigest != request.ReviewDigest:
			refreshSession.clearObserveReviewPages(owner, request.ReviewDigest)
			result.Status, result.Message = machinecontract.ObserveReviewStatusStale, mcpMessage("mcp.observe_review.stale")
			result.NextAction = machinecontract.ObserveReviewActionReviewCurrent
			result.ObserveReview = observeReviewForSession(facts, refreshSession, owner)
			if result.ObserveReview != nil && len(result.ObserveReview.Evidence) > 0 {
				refreshSession.recordObserveReviewPage(owner, result.ObserveReview.ReviewDigest,
					result.ObserveReview.Total, result.ObserveReview.Offset, len(result.ObserveReview.Evidence))
			}
		default:
			total := len(facts.ObservedEvidence)
			if observeReviewListLimit <= 0 {
				return failResult(&Fail{Code: errBadArgs, Msg: "observe_review_list_exceeds_mcp_listing",
					Hint: mcpMessage("mcp.observe_review.hint.use_terminal", total, observeReviewListLimit)})
			}
			offset := *request.Offset
			if offset >= total {
				return failResult(&Fail{Code: errBadArgs, Msg: "observe_review_offset_out_of_range"})
			}
			end := min(offset+observeReviewListLimit, total)
			refreshSession.recordObserveReviewPage(owner, facts.ObservedReviewDigest, total, offset, end-offset)
			listing := observeReviewPageListing(facts, offset, end, refreshSession, owner)
			result.Status = machinecontract.ObserveReviewStatusPageListed
			result.ReviewDigest = facts.ObservedReviewDigest
			result.ObserveReview = listing
			if listing.Confirm != nil {
				result.NextAction = machinecontract.ObserveReviewActionConfirmReview
				result.Message = mcpMessage("mcp.observe_review.page_complete", offset+1, end, total)
			} else {
				result.NextAction = machinecontract.ObserveReviewActionReviewNextPage
				result.Message = mcpMessage("mcp.observe_review.page_listed", offset+1, end, total)
			}
		}
		ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{Op: "observe_review", Source: ledger.SourceAgent,
			Result: ledger.ResultOK, PathsCount: len(facts.ObservedEvidence), DurationMs: time.Since(start).Milliseconds(),
			GovernanceResult: result.Status, NextAction: result.NextAction, FormalWritesStarted: ledgerFlag(false)})
		data, err := json.Marshal(result)
		if err != nil {
			return errResult(errInternal, "observe_review_result_invalid", "")
		}
		return textResult(string(data) + "\n")
	}

	if len(facts.ObservedEvidence) > observeReviewListLimit {
		if observeReviewListLimit <= 0 || !refreshSession.observeReviewFullyViewed(owner, facts.ObservedReviewDigest, len(facts.ObservedEvidence)) {
			hint := mcpMessage("mcp.observe_review.hint.use_terminal", len(facts.ObservedEvidence), observeReviewListLimit)
			if observeReviewListLimit > 0 {
				nextOffset := refreshSession.observeReviewFirstUnviewedOffset(owner, facts.ObservedReviewDigest, len(facts.ObservedEvidence))
				hint = mcpMessage("mcp.observe_review.hint.page_or_terminal", len(facts.ObservedEvidence), observeReviewListLimit, nextOffset)
			}
			return failResult(&Fail{Code: errBadArgs, Msg: "observe_review_list_exceeds_mcp_listing", Hint: hint})
		}
	}
	result := &observeReviewResult{Version: 1, ReviewedBy: request.ReviewedBy}
	switch {
	case facts.ObservedReviewDigest == "":
		result.Status, result.Message = machinecontract.ObserveReviewStatusNotPending, mcpMessage("mcp.observe_review.not_pending")
		result.NextAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
	case facts.ObservedReviewDigest != request.ReviewDigest:
		refreshSession.clearObserveReviewPages(owner, request.ReviewDigest)
		result.Status, result.Message = machinecontract.ObserveReviewStatusStale, mcpMessage("mcp.observe_review.stale")
		result.NextAction, result.ObserveReview = machinecontract.ObserveReviewActionReviewCurrent, observeReviewForSession(facts, refreshSession, owner)
		if result.ObserveReview != nil && len(result.ObserveReview.Evidence) > 0 {
			refreshSession.recordObserveReviewPage(owner, result.ObserveReview.ReviewDigest,
				result.ObserveReview.Total, result.ObserveReview.Offset, len(result.ObserveReview.Evidence))
		}
	default:
		if fail := acknowledgeObservedEvidence(root, loaded, facts, request, result); fail != nil {
			return failResult(fail)
		}
		if result.Status == machinecontract.ObserveReviewStatusAcknowledged {
			refreshSession.clearObserveReviewPages(owner, request.ReviewDigest)
		}
	}
	ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{Op: "observe_review", Source: ledger.SourceAgent,
		Result: ledger.ResultOK, PathsCount: len(facts.ObservedEvidence), DurationMs: time.Since(start).Milliseconds(),
		GovernanceResult: result.Status, NextAction: result.NextAction, FormalWritesStarted: ledgerFlag(result.FormalWritesStarted)})
	data, err := json.Marshal(result)
	if err != nil {
		return errResult(errInternal, "observe_review_result_invalid", "")
	}
	return textResult(string(data) + "\n")
}

// acknowledgeObservedEvidence runs the scope acknowledge transaction over the
// reviewed list. The preview is checked against the reviewed bytes before
// anything is written: a file rewritten between the digest check and the
// preview would otherwise be acknowledged unread, so that answer is stale too
// and lists what is there now.
func acknowledgeObservedEvidence(root string, loaded *cognitionRepoCtx, facts *volumegovernance.Facts,
	request *observeReviewRequest, result *observeReviewResult) *Fail {
	paths := make([]string, 0, len(facts.ObservedEvidence))
	for _, item := range facts.ObservedEvidence {
		paths = append(paths, item.Path)
	}
	preview, err := scopechange.Build(root, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		observeReviewCandidates(facts.ObservedEvidence, request.ReviewedBy))
	if err != nil {
		return &Fail{Code: errBadArgs, Msg: localeSafeMCPDetail(err.Error())}
	}
	if !previewAcknowledgesReviewedBytes(preview, facts.ObservedEvidence) {
		result.Status, result.Message = machinecontract.ObserveReviewStatusStale, mcpMessage("mcp.observe_review.stale")
		result.NextAction = machinecontract.ObserveReviewActionReviewCurrent
		if current, err := volumegovernance.Assess(root, loaded.cfg, loaded.set); err == nil {
			result.ObserveReview = observeReviewFor(current)
		}
		return nil
	}
	if preview.Plan.InteractionRequired {
		previewPath, previewRel, saveErr := saveObserveReviewPreview(root, preview)
		if saveErr != nil {
			return &Fail{Code: errInternal, Msg: "observe_review_preview_save_failed"}
		}
		approvalPath := filepath.Join(filepath.Dir(previewPath), "approval.json")
		result.Status, result.PreviewFile = machinecontract.ObserveReviewStatusHumanApprovalRequired, previewRel
		result.ReviewDigest = request.ReviewDigest
		result.Message = mcpMessage("mcp.observe_review.human_approval_required", previewRel)
		result.NextAction = machinecontract.ObserveReviewActionHumanApproval
		if loaded.cfg.AdmitsApprovalMechanism(machinecontract.ApprovalMechanismHostElicitationConfirmation) && scopechange.HostDialogEligible(preview) {
			result.HostDialogRequest = &toolCallRequest{Tool: "aoci_maintain", Arguments: map[string]any{
				"intent": machinecontract.MaintainIntentHumanApproval,
				"approval_request": map[string]any{
					"kind": machinecontract.HumanApprovalKindScopeChange, "preview_file": previewRel,
				},
			}}
		}
		result.NextCommands = humanApprovalCommands(
			[]string{"--repo", root, "scope", "approve", "--preview-file", previewPath, "--out-file", approvalPath},
			[]string{"--repo", root, "scope", "apply", "--preview-file", previewPath, "--approval-file", approvalPath})
		return nil
	}
	applied, err := scopechange.Apply(root, preview, nil)
	if err != nil {
		return &Fail{Code: errBadArgs, Msg: localeSafeMCPDetail(err.Error())}
	}
	result.Status, result.FormalWritesStarted = machinecontract.ObserveReviewStatusAcknowledged, true
	result.ReviewDigest, result.Acknowledged, result.AcknowledgedPaths = request.ReviewDigest, len(paths), paths
	result.TransactionID = applied.TransactionID
	result.Message = mcpMessage("mcp.observe_review.acknowledged", len(paths))
	result.NextAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
	if proof, _ := BuildTerminalProof(root); proof != nil && proof.Aligned {
		result.TerminalProof = proof
		result.Message = mcpMessage("mcp.observe_review.acknowledged_aligned", len(paths))
		result.NextAction = "none"
	}
	return nil
}

// observeReviewCandidates is the Scope candidate set that acknowledges the
// listed evidence: no Entry, no disposition, the complete path list reviewed.
func observeReviewCandidates(evidence []volumegovernance.ObservedEvidence, reviewer string) scopechange.CandidateSet {
	paths := make([]string, 0, len(evidence))
	for _, item := range evidence {
		paths = append(paths, item.Path)
	}
	return scopechange.CandidateSet{Version: machinecontract.ManagedScopeCandidateSetV1,
		Entries: []scopechange.EntryCandidate{}, Dispositions: []scopechange.EntryDisposition{},
		ObserveReview: &scopechange.ObserveReview{Paths: paths, ReviewStatus: scopechange.ReviewStatusReviewed, Reviewer: reviewer}}
}

// observeReviewRidesWithBatch reports whether the pending Observe review may
// be confirmed by the model inside its update batch (2026-11-01): the
// listing fits the transport, no Scope Change is pending, and the
// authorization posture lets the model acknowledge on its own. A posture
// that needs a person keeps the review a stop, and the person answers in the
// dialog or the terminal as before.
func observeReviewRidesWithBatch(root string, facts *volumegovernance.Facts) bool {
	if facts == nil || facts.ObservedReviewDigest == "" || facts.ManagedScope.ScopeChangeRequired ||
		len(facts.ObservedEvidence) > observeReviewListLimit {
		return false
	}
	preview, err := scopechange.Build(root, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		observeReviewCandidates(facts.ObservedEvidence, "host_model"))
	return err == nil && !preview.Plan.InteractionRequired
}

// observeReviewForBatch is the listing a Maintain carries when the review
// rides with the batch: the same evidence and digest, confirmed through the
// batch's own observe_review field instead of a second call.
func observeReviewForBatch(facts *volumegovernance.Facts) *observeReviewListing {
	listing := observeReviewFor(facts)
	if listing == nil || listing.Confirm == nil {
		return listing
	}
	listing.Confirm = &toolCallRequest{Tool: "aoci_update_entry", Arguments: map[string]any{
		"observe_review": map[string]any{"review_digest": facts.ObservedReviewDigest, "reviewed_by": "{agent}"},
	}}
	return listing
}

// batchObserveReview is what an update batch reports about its Observe review.
type batchObserveReview struct {
	Status            string   `json:"status"`
	ReviewDigest      string   `json:"review_digest"`
	ReviewedBy        string   `json:"reviewed_by,omitempty"`
	Acknowledged      int      `json:"acknowledged,omitempty"`
	AcknowledgedPaths []string `json:"acknowledged_paths,omitempty"`
	TransactionID     string   `json:"transaction_id,omitempty"`
}

// inspectObserveReviewForBatch checks the submitted evidence and posture.
// After Entries commit it rebuilds the Scope preview against that postimage
// and confirms only the same reviewed evidence.
func inspectObserveReviewForBatch(root, mcpServiceVersion string, request *observeReviewRequest, confirm bool) (*batchObserveReview, *autoResult, *Fail) {
	return inspectObserveReviewForBatchSession(root, mcpServiceVersion, request, confirm, nil, volumeDeliveryOwner{direct: "direct"})
}

func inspectObserveReviewForBatchSession(root, mcpServiceVersion string, request *observeReviewRequest, confirm bool, refreshSession *cognitionRefreshSession, owner volumeDeliveryOwner) (*batchObserveReview, *autoResult, *Fail) {
	if request != nil && request.Offset != nil {
		return nil, nil, &Fail{Code: errBadArgs, Msg: "observe_review_batch_offset_unsupported"}
	}
	if fail := validateObserveReviewRequest(maintainIn{ObserveReview: request}); fail != nil {
		return nil, nil, fail
	}
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return nil, nil, fail
	}
	if loaded.set.LayoutMode != cognition.LayoutVolumesV1 {
		return nil, nil, legacyReadOnlyFail()
	}
	facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
	if err != nil {
		return nil, nil, &Fail{Code: errInternal, Msg: "volumes_governance_facts_invalid"}
	}
	if facts.ManagedScope.ScopeChangeRequired {
		return nil, nil, &Fail{Code: errBadArgs, Msg: "observe_review_requires_active_policy",
			Hint: mcpMessage("mcp.observe_review.hint.activate_first")}
	}
	if facts.ObservedReviewDigest == "" {
		return &batchObserveReview{Status: machinecontract.ObserveReviewStatusNotPending, ReviewDigest: request.ReviewDigest, ReviewedBy: request.ReviewedBy}, nil, nil
	}
	stale := func(current *volumegovernance.Facts) *autoResult {
		finding := LocalizeRepairFindings([]cognition.RepairFinding{{Field: "observe_review.review_digest",
			RuleCode: "observe_review_stale", Code: "observe_review_stale", Expected: current.ObservedReviewDigest,
			Actual: request.ReviewDigest, Cause: mcpMessage("mcp.observe_review.stale")}})
		return &autoResult{Version: 1, Status: autoStatusRepairRequired, Attempted: 0, Applied: 0,
			Receipt: currentWriteCognitionReceipt(root, mcpServiceVersion), Findings: machineFindings(finding),
			RetryScope: []string{"observe_review"}, NextAction: machinecontract.ObserveReviewActionReviewCurrent,
			ObserveReviewCurrent: observeReviewForBatch(current)}
	}
	if facts.ObservedReviewDigest != request.ReviewDigest {
		refreshSession.clearObserveReviewPages(owner, request.ReviewDigest)
		return nil, stale(facts), nil
	}
	if len(facts.ObservedEvidence) > observeReviewListLimit {
		if observeReviewListLimit <= 0 || !refreshSession.observeReviewFullyViewed(owner, facts.ObservedReviewDigest, len(facts.ObservedEvidence)) {
			hint := mcpMessage("mcp.observe_review.hint.use_terminal", len(facts.ObservedEvidence), observeReviewListLimit)
			if observeReviewListLimit > 0 {
				nextOffset := refreshSession.observeReviewFirstUnviewedOffset(owner, facts.ObservedReviewDigest, len(facts.ObservedEvidence))
				hint = mcpMessage("mcp.observe_review.hint.page_or_terminal", len(facts.ObservedEvidence), observeReviewListLimit, nextOffset)
			}
			return nil, nil, &Fail{Code: errBadArgs, Msg: "observe_review_list_exceeds_mcp_listing", Hint: hint}
		}
	}
	mode := loaded.cfg.EffectiveAutomationMode()
	if mode == machinecontract.ApplyAuthorizationOff {
		return nil, nil, &Fail{Code: errBadArgs, Msg: "managed_scope_apply_authorization_blocked: automation_off"}
	}
	// An Entries intent can only be replayed by its fully validated batch.
	// Defer the Scope preview until that intent has closed on replay.
	if !confirm && facts.RecoveryPending && mode == machinecontract.ApplyAuthorizationAuto {
		return nil, nil, nil
	}
	preview, err := scopechange.Build(root, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		observeReviewCandidates(facts.ObservedEvidence, request.ReviewedBy))
	if err != nil {
		return nil, nil, &Fail{Code: errBadArgs, Msg: localeSafeMCPDetail(err.Error())}
	}
	if !previewAcknowledgesReviewedBytes(preview, facts.ObservedEvidence) {
		current, assessErr := volumegovernance.Assess(root, loaded.cfg, loaded.set)
		if assessErr != nil {
			current = facts
		}
		return nil, stale(current), nil
	}
	if preview.Plan.InteractionRequired {
		// The standalone review can prepare an approval after the caller acts.
		// An Entries refusal does not leave an approval draft behind.
		return nil, &autoResult{Version: 1, Status: autoStatusStopped,
			Receipt:    currentWriteCognitionReceipt(root, mcpServiceVersion),
			Findings:   genericMachineFindings([]string{"observe_review_" + machinecontract.ObserveReviewStatusHumanApprovalRequired}),
			NextAction: machinecontract.ActionReviewObservedEvidence, ObserveReviewCurrent: observeReviewForSession(facts, refreshSession, owner),
			NextCommands: composeNextCommands(nextCommandPrefixFor(root), machinecontract.RemediationCommandScopeStatus, machinecontract.RemediationCommandScopeAcknowledge)}, nil
	}
	if !confirm {
		return nil, nil, nil
	}
	applied, err := scopechange.Apply(root, preview, nil)
	if err != nil {
		// Scope publishes the Baseline before it archives its receipt, so an
		// error can follow a write this transaction landed (rv94); only the
		// transaction's own record says so, never bytes another session may
		// have changed meanwhile (rv95).
		var published *scopechange.PublishedError
		return nil, nil, &Fail{Code: errBadArgs, Msg: localeSafeMCPDetail(err.Error()),
			FormalWritesStarted: errors.As(err, &published) && len(published.Written) > 0}
	}
	refreshSession.clearObserveReviewPages(owner, request.ReviewDigest)
	return &batchObserveReview{Status: machinecontract.ObserveReviewStatusAcknowledged, ReviewDigest: request.ReviewDigest,
		ReviewedBy: request.ReviewedBy, Acknowledged: len(facts.ObservedEvidence), AcknowledgedPaths: preview.CandidateSet.ObserveReview.Paths,
		TransactionID: applied.TransactionID}, nil, nil
}

func previewAcknowledgesReviewedBytes(preview *scopechange.Preview, evidence []volumegovernance.ObservedEvidence) bool {
	for _, item := range evidence {
		fingerprint, present := preview.Baseline.Files[item.Path]
		if item.Change == volumegovernance.ObservedChangeRemoved {
			if present {
				return false
			}
			continue
		}
		if !present || fingerprint.SHA256 != item.SHA256 {
			return false
		}
	}
	return true
}

// saveObserveReviewPreview keeps a preview that needs a person where a paused
// activation keeps its own, in a fresh directory that never replaces one
// under review.
func saveObserveReviewPreview(root string, preview *scopechange.Preview) (string, string, error) {
	if err := cognitiontxn.EnsureSafeDirectory(root, ".aoci/scope-change"); err != nil {
		return "", "", err
	}
	directory, err := os.MkdirTemp(filepath.Join(root, ".aoci", "scope-change"), "observe-")
	if err != nil {
		return "", "", err
	}
	encoded, err := json.MarshalIndent(preview, "", "  ")
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(directory, "preview.json")
	if err := afs.AtomicCreateCASMode(path, append(encoded, '\n'), humanApprovalArtifactMode); err != nil {
		return "", "", err
	}
	return path, ".aoci/scope-change/" + filepath.Base(directory) + "/preview.json", nil
}

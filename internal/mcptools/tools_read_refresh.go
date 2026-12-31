package mcptools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/curation"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
)

type cognitionRefreshSession struct {
	mu         sync.Mutex
	server     *mcp.Server
	deliveries *volumeDeliveryStore
	// heldSibling is the sibling batch a no-argument Maintain last handed
	// this server: asked again before that batch applied, it answers the
	// same one, as a single batch always did.
	heldSibling string

	established    bool
	generation     int
	lastReceipt    cognitionReceipt
	ownerReceipts  map[volumeDeliveryOwner]ownerReceiptState
	watchedOwners  map[volumeDeliveryOwner]bool
	pendingReasons map[string]bool
	pendingEvents  map[string]bool
	consumedEvents map[string]bool
	// governanceSnapshots binds a delivered Whole-Index body to the live,
	// commit-independent governance facts observed for that delivery.
	governanceSnapshots map[string]string
	// alignedIdentity caches the scope identity that "this session's latest expensive governance evaluation proved aligned".
	// The model's own write advances the receipt identity, but the write path proved the new identity aligned on the spot; the cheap
	// read tools can therefore still report refresh_not_required honestly instead of treating their own write as foreign
	// drift. It is only a cache and takes part in no identity derivation or refresh criterion.
	alignedIdentity string
	// deliveryEvidence remembers, per delivered body, the two halves of evidence that have arrived in this session: the host delivery confirmation and
	// the model attestation. Each half is cryptographically bound to the same body (the confirmation to the body sha and byte count, the attestation to
	// the index sha, sequence sha, count, and challenge digest), and arrival order carries no information,
	// so they may be submitted separately and in any order: when one half arrives and the other is already present it latches, exactly equivalent to
	// submitting both in one call. A brand-new complete delivery (carrying neither field, no cursor) resets that
	// body's evidence, so every delivery attempt still collects its own proof.
	deliveryEvidence map[deliveryKey]*overviewDeliveryEvidence
	// currentDeliveries holds the one current delivery of each Host session
	// and requested scope: its body, its retained delivery, and how far this
	// process has sent it. Transport progress, proofs, and retained cursors
	// all answer to it (beginDelivery, advanceDelivery, deliveryServed).
	// currentOrder is its eviction order, oldest first.
	currentDeliveries map[deliveryScope]*currentDelivery
	currentOrder      []deliveryScope
	// capacityStates, capacityOrder, compactionEvents, chains, and chainOrder
	// belong to the per-Host-session capacity loop breaker and the delivery
	// chain IDs the Ledger carries (overview_capacity.go). Consumed stops for
	// overflow hosts live directly on ownerReceipts so they share the exact
	// per-session lifetime without a separate FIFO cap.
	capacityStates       map[volumeDeliveryOwner]*hostCapacityState
	capacityOrder        []volumeDeliveryOwner
	compactionEvents     map[compactionEventKey]bool
	compactionEventOrder []compactionEventKey
	consumedEventOrder   []string
	chains               map[deliveryChainKey]string
	chainOrder           []deliveryChainKey
	// authoringContracts remembers, by contract digest, the refresh
	// generation in which this process last sent the complete authoring
	// contract on a Maintain response (maintain_contract.go).
	authoringContracts map[string]int
	// deltaBases and probePasses belong to incremental delivery (L5): the
	// base a delta is computed from and the machine proof that the Host still
	// holds it, each kept per Host session, since a session that received no
	// body holds no base and passed no probe (overview_delta_v1.go).
	deltaBases  map[volumeDeliveryOwner]*overviewDeltaBase
	probePasses map[volumeDeliveryOwner]probePass
	// observeReviewPages remembers, per Host session and pending observe
	// review_digest, which item indices have been delivered across pages so a
	// Host can review and confirm lists larger than observeReviewListLimit
	// without ever confirming unseen items (#239).
	observeReviewPages     map[observeReviewPageKey]*observeReviewPageCoverage
	observeReviewPageOrder []observeReviewPageKey
}

// probePass is one Host session's passing probe: the index identity and the
// refresh generation it was graded under.
type probePass struct {
	identity   string
	generation int
}

// deltaOwnerMax bounds the per-Host-session delta memory. Past it the memory
// starts over: a session without a base asks for the complete scope.
const deltaOwnerMax = 64

// overviewDeliveryEvidence is the half of evidence that has arrived in this session for one body. The attestation keeps
// the raw model report rather than a score: scoring depends on delivery completeness, and when the other half arrives it is re-scored
// by the completeness of that moment, instead of reusing an old conclusion computed under the "unconfirmed" premise.
type overviewDeliveryEvidence struct {
	confirmed   bool
	attestation *overviewModelAttestation
}

func newCognitionRefreshSession() *cognitionRefreshSession {
	return &cognitionRefreshSession{
		deliveries:          newVolumeDeliveryStore(),
		pendingReasons:      map[string]bool{},
		pendingEvents:       map[string]bool{},
		consumedEvents:      map[string]bool{},
		governanceSnapshots: map[string]string{},
		deliveryEvidence:    map[deliveryKey]*overviewDeliveryEvidence{},
	}
}

func (session *cognitionRefreshSession) bindVolumeGovernanceSnapshot(
	key, identity string,
	input overviewIn,
) bool {
	if session.governanceSnapshots == nil {
		session.governanceSnapshots = map[string]string{}
	}
	newDelivery := input.Cursor == "" && input.HostConfirmation == nil && input.ModelAttestation == nil
	if newDelivery {
		if len(session.governanceSnapshots) >= 32 {
			session.governanceSnapshots = map[string]string{}
		}
		session.governanceSnapshots[key] = identity
		return true
	}
	expected, exists := session.governanceSnapshots[key]
	if !exists || expected == "" {
		return false
	}
	if expected != identity {
		// Once any continuation or Attestation observes a different snapshot,
		// the delivery stays tainted until a new body starts a new binding.
		session.governanceSnapshots[key] = ""
		return false
	}
	return true
}

type semanticChangeFacts struct {
	baselineSHA256         string
	hasDatabaseEvidence    bool
	Count                  int    `json:"semantic_change_count"`
	Threshold              int    `json:"semantic_change_threshold"`
	PathSetSHA256          string `json:"semantic_change_paths_sha256"`
	SemanticStale          int    `json:"semantic_stale"`
	ActionableMissing      int    `json:"actionable_missing"`
	PendingCuration        int    `json:"pending_curation"`
	FormatOnly             int    `json:"format_only"`
	LineEndingOnly         int    `json:"line_ending_only"`
	CurationExcluded       int    `json:"curation_excluded"`
	TechnicalSkipped       int    `json:"technical_skipped"`
	Orphan                 int    `json:"orphan"`
	Unbaselined            int    `json:"unbaselined"`
	Warnings               int    `json:"warnings"`
	IndexSelfStale         bool   `json:"index_self_stale"`
	GovernanceBlockerCount int    `json:"governance_blocker_count"`
	GovernanceAligned      bool   `json:"governance_aligned"`
	ScopeChangeRequired    bool   `json:"scope_change_required"`
	ScopePolicyIdentity    string `json:"scope_policy_identity,omitempty"`
	ObservedNew            int    `json:"observed_new"`
	ObservedChanged        int    `json:"observed_changed"`
	ObservedRemoved        int    `json:"observed_removed"`
	ObservedPendingReview  int    `json:"observed_pending_review"`
	WholeIndexTokens       int    `json:"whole_index_tokens,omitempty"`
	BudgetMode             string `json:"budget_mode,omitempty"`
	BudgetStatus           string `json:"budget_status,omitempty"`
	BudgetViolationCount   int    `json:"budget_violation_count"`
}

type cognitionRefreshAssessment struct {
	Version          int                 `json:"version"`
	State            string              `json:"state"`
	Reason           string              `json:"reason"`
	Recall           string              `json:"recall"`
	RefreshStatus    string              `json:"refresh_status"`
	RefreshReasons   []string            `json:"refresh_reasons"`
	RefreshEventID   string              `json:"refresh_event_id,omitempty"`
	InitialCognition bool                `json:"initial_cognition"`
	StableCheckpoint bool                `json:"stable_checkpoint"`
	Semantic         semanticChangeFacts `json:"semantic"`
	Receipt          cognitionReceipt    `json:"cognition_receipt"`
	AOCIToolCalls    int                 `json:"aoci_tool_calls"`
	OverviewReads    int                 `json:"overview_reads"`
	LocalRecalls     int                 `json:"local_recalls"`
	NextAction       string              `json:"next_action"`
	DeliveryGuidance string              `json:"delivery_guidance,omitempty"`
	// Interruption is set when this evaluation recorded a compaction reload
	// interrupted by compaction; the handler writes it to the Ledger.
	Interruption          *hostCapacityInterruption `json:"-"`
	CapacityTrackingLimit bool                      `json:"-"`
	checkpointProof       *overviewCheckpointProof
}

func inspectSemanticChanges(
	root string,
	repository *repoCtx,
) (semanticChangeFacts, *Fail) {
	facts := semanticChangeFacts{}
	if repository == nil || repository.cfg == nil {
		return facts, &Fail{Code: errInternal, Msg: mcpMessage("mcp.error.internal_recovered")}
	}
	facts.Threshold = repository.cfg.CognitionRefreshThreshold

	value, _, baselineSHA256, err := baseline.LoadWithDigest(root)
	if err != nil {
		return facts, &Fail{Code: errInternal, Msg: mcpMessage("maintain.snapshot_failed", localeSafeMCPDetail(err.Error()))}
	}
	state, err := managedstate.LoadFromBaseline(root, repository.cfg, value)
	if err != nil {
		return facts, &Fail{
			Code: errInternal,
			Msg:  mcpMessage("maintain.snapshot_failed", localeSafeMCPDetail(err.Error())),
		}
	}
	snapshot, warnings := state.Snapshot, state.Warnings
	detected := &baseline.DetectResult{}
	if !state.ScopeChangeRequired {
		detected, err = managedstate.Detect(root, repository.cfg, repository.doc, state)
		if err != nil {
			return facts, &Fail{Code: errInternal, Msg: mcpMessage("maintain.snapshot_failed", localeSafeMCPDetail(err.Error()))}
		}
	}
	classification, _, _, err := curation.BuildClassification(
		root,
		repository.cfg,
		detected.Missing,
	)
	if err != nil {
		return facts, &Fail{
			Code: errIndexInvalid,
			Msg:  mcpMessage("maintain.curation_invalid", localeSafeMCPDetail(err.Error())),
		}
	}

	formatOnlyPaths := formatOnlyCandidates(
		repository.bl,
		snapshot,
		detected.Stale,
		repository.cfg.LineEndingTolerance,
	)
	facts = buildSemanticChangeFacts(
		repository,
		detected,
		classification,
		formatOnlyPaths,
		warnings,
	)
	facts.baselineSHA256 = baselineSHA256
	if !state.Legacy {
		facts.ScopeChangeRequired = state.ScopeChangeRequired
		facts.ScopePolicyIdentity = state.DesiredPolicyIdentity
		facts.ObservedNew, facts.ObservedChanged, facts.ObservedRemoved =
			len(detected.ObservedNew), len(detected.ObservedChanged), len(detected.ObservedRemoved)
		if repository.cfg.EffectiveManagedScope().ObserveChangePolicy == machinecontract.ObserveChangeReviewRequired {
			facts.ObservedPendingReview = facts.ObservedNew + facts.ObservedChanged + facts.ObservedRemoved
		}
		budget, budgetErr := cognitionbudget.Build(root, []byte(repository.text), repository.cfg.EffectiveCognitionBudget())
		if budgetErr != nil {
			return facts, &Fail{Code: errIndexInvalid, Msg: localeSafeMCPDetail(budgetErr.Error())}
		}
		facts.WholeIndexTokens, facts.BudgetMode, facts.BudgetStatus, facts.BudgetViolationCount =
			budget.WholeIndexTokens, budget.Mode, budget.Status, len(budget.Violations)
		facts.GovernanceBlockerCount += facts.ObservedPendingReview + facts.BudgetViolationCount
		if state.ScopeChangeRequired {
			facts.GovernanceBlockerCount++
		}
		facts.GovernanceAligned = facts.GovernanceBlockerCount == 0
	}
	return facts, nil
}

// buildSemanticChangeFacts is the Legacy counting authority shared by the
// compact Overview check and Maintain. Volumes adapts the shared live
// volumegovernance facts instead. Both count unique current objects, not edits.
func buildSemanticChangeFacts(
	repository *repoCtx,
	detected *baseline.DetectResult,
	classification curation.Classification,
	formatOnlyPaths []string,
	snapshotWarnings []string,
) semanticChangeFacts {
	facts := semanticChangeFacts{
		Threshold: repository.cfg.CognitionRefreshThreshold,
	}
	formatOnlySet := make(map[string]bool, len(formatOnlyPaths))
	for _, path := range formatOnlyPaths {
		formatOnlySet[path] = true
	}

	semanticPaths := map[string]bool{}
	for _, path := range detected.Stale {
		if path == repository.cfg.IndexPath {
			facts.IndexSelfStale = true
			continue
		}
		if formatOnlySet[path] {
			continue
		}
		semanticPaths[path] = true
		facts.SemanticStale++
	}
	for _, path := range classification.Actionable {
		semanticPaths[path] = true
	}
	for _, item := range classification.Pending {
		semanticPaths[item.Path] = true
	}

	pendingSet := make(map[string]bool, len(classification.Pending))
	for _, item := range classification.Pending {
		pendingSet[item.Path] = true
	}
	for _, item := range classification.Skipped {
		if !pendingSet[item.Path] {
			facts.TechnicalSkipped++
		}
	}

	paths := make([]string, 0, len(semanticPaths))
	for path := range semanticPaths {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	digest := sha256.Sum256([]byte(strings.Join(paths, "\x00")))

	facts.Count = len(paths)
	facts.PathSetSHA256 = hex.EncodeToString(digest[:])
	facts.ActionableMissing = len(classification.Actionable)
	facts.PendingCuration = len(classification.Pending)
	facts.FormatOnly = len(formatOnlyPaths)
	facts.LineEndingOnly = len(detected.LineEndingOnly)
	facts.CurationExcluded = len(classification.CurationExcluded)
	facts.Orphan = len(detected.Orphan)
	facts.Unbaselined = len(detected.Unbaselined)
	facts.Warnings = len(snapshotWarnings) + len(detected.Warnings)
	facts.GovernanceBlockerCount = facts.Count + facts.Orphan + facts.Unbaselined + facts.Warnings
	if facts.IndexSelfStale {
		facts.GovernanceBlockerCount++
	}
	facts.GovernanceAligned = facts.GovernanceBlockerCount == 0
	return facts
}

func normalizeRefreshInput(
	input overviewIn,
) ([]string, string, *Fail) {
	eventID := strings.TrimSpace(input.RefreshEventID)
	if utf8.RuneCountInString(eventID) > 128 || strings.ContainsFunc(eventID, unicode.IsControl) {
		return nil, "", &Fail{Code: errBadArgs, Msg: mcpMessage("overview.refresh.event_id_invalid")}
	}

	allowed := map[string]bool{
		machinecontract.RefreshReasonContextCompaction: true,
		machinecontract.RefreshReasonPhaseTransition:   true,
	}
	seen := map[string]bool{}
	reasons := []string{}
	for _, raw := range input.RefreshReasons {
		reason := strings.TrimSpace(raw)
		if !allowed[reason] {
			return nil, "", &Fail{
				Code: errBadArgs,
				Msg:  mcpMessage("overview.refresh.reason_invalid", reason),
			}
		}
		if !seen[reason] {
			seen[reason] = true
			reasons = append(reasons, reason)
		}
	}

	// Legacy model_cognition_state=invalid represents compaction only when it
	// invalidates a previously reliable complete receipt. Initial establishment
	// and post-governance uncertain receipts must not fabricate a host event.
	if input.ModelState == cognitionStateInvalid && input.Receipt != nil &&
		(input.Receipt.ModelFullReliable || input.Receipt.ModelScopeReliable) &&
		!seen[machinecontract.RefreshReasonContextCompaction] {
		reasons = append(reasons, machinecontract.RefreshReasonContextCompaction)
		seen[machinecontract.RefreshReasonContextCompaction] = true
		if eventID == "" {
			eventID = legacyRefreshEventID(input.Receipt)
		}
	}
	if len(reasons) > 0 && eventID == "" {
		return nil, "", &Fail{Code: errBadArgs, Msg: mcpMessage("overview.refresh.event_id_required")}
	}
	return orderedRefreshReasons(reasons), eventID, nil
}

func legacyRefreshEventID(receipt *cognitionReceipt) string {
	data, _ := json.Marshal(receipt)
	digest := sha256.Sum256(append([]byte("legacy-host-model-invalid\x00"), data...))
	return "legacy-" + hex.EncodeToString(digest[:8])
}

func receiptIdentityMatches(left, right cognitionReceipt) bool {
	if left.Version != right.Version ||
		left.RuntimeRepositoryRoot != right.RuntimeRepositoryRoot ||
		left.MCPServiceVersion != right.MCPServiceVersion ||
		left.Scope != right.Scope {
		return false
	}
	if left.Version == 2 {
		return left.LayoutMode == right.LayoutMode &&
			left.RequestedScope == right.RequestedScope &&
			left.EffectiveScope == right.EffectiveScope &&
			left.ScopeIdentity == right.ScopeIdentity
	}
	return left.Version == right.Version &&
		left.RuntimeRepositoryRoot == right.RuntimeRepositoryRoot &&
		left.IndexSHA256 == right.IndexSHA256 &&
		left.MCPServiceVersion == right.MCPServiceVersion &&
		left.Scope == right.Scope
}

// ownerReceiptState binds one Host session's latest cognition receipt and any
// consumed overflow capacity stop (when the 64-slot tracked capacity table was
// saturated) to the exact same per-owner lifecycle, released on session exit,
// attested delivery, or tracked-slot acquisition.
type ownerReceiptState struct {
	receipt      cognitionReceipt
	hasReceipt   bool
	overflowStop *cognitionReceipt
}

func (session *cognitionRefreshSession) lastReceiptFor(owner volumeDeliveryOwner) (cognitionReceipt, bool) {
	if session == nil {
		return cognitionReceipt{}, false
	}
	if owner.isSessionOwner() {
		entry, ok := session.ownerReceipts[owner]
		return entry.receipt, ok && entry.hasReceipt
	}
	if len(session.ownerReceipts) > 0 && owner != (volumeDeliveryOwner{}) {
		entry, ok := session.ownerReceipts[owner]
		return entry.receipt, ok && entry.hasReceipt
	}
	return session.lastReceipt, session.established
}

func (session *cognitionRefreshSession) setOwnerReceiptLocked(owner volumeDeliveryOwner, receipt cognitionReceipt) {
	if session == nil || owner == (volumeDeliveryOwner{}) {
		return
	}
	if session.ownerReceipts == nil {
		session.ownerReceipts = map[volumeDeliveryOwner]ownerReceiptState{}
	}
	entry := session.ownerReceipts[owner]
	if entry.hasReceipt && receipt.RefreshGeneration < entry.receipt.RefreshGeneration {
		return
	}
	entry.receipt = receipt
	entry.hasReceipt = true
	session.ownerReceipts[owner] = entry
	session.watchOwnerSessionLocked(owner)
}

func (session *cognitionRefreshSession) adoptReliableReceipt(
	owner volumeDeliveryOwner,
	input *cognitionReceipt,
	current cognitionReceipt,
	modelState string,
) {
	_, ownerEstablished := session.lastReceiptFor(owner)
	if ownerEstablished || input == nil || modelState != cognitionStateValid ||
		!receiptIdentityMatches(*input, current) {
		return
	}
	session.established = true
	if input.RefreshGeneration >= session.generation {
		session.generation = input.RefreshGeneration
	}
	// Preserve the v1 compatibility contract in which the Host's explicit
	// model_cognition_state=valid establishes an otherwise matching receipt.
	adopted := receiptWithState(*input, cognitionStateValid, true)
	session.lastReceipt = adopted
	session.setOwnerReceiptLocked(owner, adopted)
	session.consumeEvent(input.LastRefreshEventID)
	session.rememberCompactionEvent(owner, input.LastRefreshEventID)
}

func receiptReliable(receipt cognitionReceipt) bool {
	if receipt.Version == 2 {
		return receipt.ModelScopeReliable
	}
	return receipt.ModelFullReliable
}

// noteAlignedIdentity records or withdraws the aligned cache on paths that already hold session.mu.
func (session *cognitionRefreshSession) noteAlignedIdentity(identity string, aligned bool) {
	if aligned {
		session.alignedIdentity = identity
		return
	}
	if session.alignedIdentity == identity {
		session.alignedIdentity = ""
	}
}

// RecordAlignedIdentity is for governance paths (maintain/write) that do not hold the lock.
func (session *cognitionRefreshSession) RecordAlignedIdentity(identity string, aligned bool) {
	if session == nil || identity == "" {
		return
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	session.noteAlignedIdentity(identity, aligned)
}

// cognitionStatusLine renders one line of cognition status from pure session-level facts (zero filesystem scanning), appended to the
// tail of search/get_entries/header responses.
//
// Design constraint: this line must never provoke an excessive recall. Receipt identity drift is not by itself a refresh reason (rule §2),
// so when the identity has moved past what the session knows, this line does not fabricate a refresh_status verdict; it only uses the independent
// checkpoint=recommended to suggest one cheap check_only, forming the three-step ladder line → checkpoint → recall,
// each step blocking the abuse of the next. The normal output is refresh_not_required, which is
// the licence that "no recall is needed".
func (session *cognitionRefreshSession) cognitionStatusLine(current cognitionReceipt) string {
	return session.cognitionStatusLineFor(volumeDeliveryOwner{}, current)
}

func (session *cognitionRefreshSession) cognitionStatusLineFor(owner volumeDeliveryOwner, current cognitionReceipt) string {
	if session == nil {
		return ""
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	session.reapClosedOwnersLocked()
	generation := session.generation
	pending := session.pendingReasonListFor(owner)
	lastReceipt, established := session.lastReceiptFor(owner)
	identityMatches := established && receiptReliable(lastReceipt) &&
		receiptIdentityMatches(lastReceipt, current)
	const checkpointHint = "; next: call aoci_overview with check_only=true for the exact checkpoint"
	const overviewHint = "; next: call no-argument aoci_overview and follow next_cursor until completed=true"
	switch {
	case !established && len(pending) > 0:
		return fmt.Sprintf("cognition: refresh_status=%s generation=%d reasons=%s%s\n",
			machinecontract.RefreshStatusReadyForOverview, generation, strings.Join(pending, ","), overviewHint)
	case !established:
		return fmt.Sprintf("cognition: refresh_status=%s generation=%d%s\n",
			machinecontract.RefreshStatusReadyForOverview, generation, overviewHint)
	case len(pending) > 0 && identityMatches:
		return fmt.Sprintf("cognition: refresh_status=%s generation=%d reasons=%s%s\n",
			machinecontract.RefreshStatusReadyForOverview, generation, strings.Join(pending, ","), overviewHint)
	case len(pending) > 0:
		return fmt.Sprintf("cognition: refresh_status=%s generation=%d reasons=%s%s\n",
			machinecontract.RefreshStatusRequired, generation, strings.Join(pending, ","), checkpointHint)
	case identityMatches:
		return fmt.Sprintf("cognition: refresh_status=%s generation=%d\n",
			machinecontract.RefreshStatusNotRequired, generation)
	case session.alignedIdentity != "" && session.alignedIdentity == current.ScopeIdentity:
		return fmt.Sprintf("cognition: refresh_status=%s generation=%d\n",
			machinecontract.RefreshStatusNotRequired, generation)
	default:
		// The identity has moved past what the session knows: fabricate no verdict, only suggest one cheap checkpoint.
		return fmt.Sprintf("cognition: checkpoint=recommended generation=%d%s\n",
			generation, checkpointHint)
	}
}

// sessionCognitionSuffix produces the session cognition line suffix for Volumes v1 read tool responses.
// The Legacy layout, or a missing session, returns an empty string and the read tool outputs as it is.
func sessionCognitionSuffix(root, serviceVersion string, set *cognition.Set, session *cognitionRefreshSession) string {
	return sessionCognitionSuffixFor(root, serviceVersion, set, session, volumeDeliveryOwner{})
}

func sessionCognitionSuffixFor(root, serviceVersion string, set *cognition.Set, session *cognitionRefreshSession, owner volumeDeliveryOwner) string {
	if session == nil || set == nil || set.LayoutMode != cognition.LayoutVolumesV1 {
		return ""
	}
	return session.cognitionStatusLineFor(owner, newVolumeCognitionReceipt(root, serviceVersion, set, mustVolumeScope(set)))
}

func (session *cognitionRefreshSession) pendingReasonListFor(owner volumeDeliveryOwner) []string {
	reasons := make([]string, 0, len(session.pendingReasons)+1)
	hasCompaction := false
	for reason := range session.pendingReasons {
		if reason == machinecontract.RefreshReasonContextCompaction {
			hasCompaction = true
		}
		reasons = append(reasons, reason)
	}
	if !hasCompaction && session.compactionPendingFor(owner) {
		reasons = append(reasons, machinecontract.RefreshReasonContextCompaction)
	}
	return orderedRefreshReasons(reasons)
}

func (session *cognitionRefreshSession) addHostReasons(owner volumeDeliveryOwner, reasons []string, eventID string) bool {
	hasCompaction := containsString(reasons, machinecontract.RefreshReasonContextCompaction)
	compaction := session.newCompactionEvent(owner, reasons, eventID)
	if len(reasons) == 0 || (session.consumedEvents[eventID] && !compaction) {
		return false
	}
	if compaction {
		session.rememberCompactionEvent(owner, eventID)
		session.invalidateCompactionProof(owner)
	}
	if hasCompaction {
		st := session.ownerCapacityState(owner, true)
		if st == nil {
			// Overflow host cannot allocate a tracked capacity slot, so we must
			// still immediately withdraw any prior reliable receipt for this
			// owner before returning the conservative tracking-limit stop.
			if entry, ok := session.ownerReceipts[owner]; ok && entry.hasReceipt {
				entry.receipt = receiptWithState(entry.receipt, cognitionStateUncertain, false)
				session.ownerReceipts[owner] = entry
			}
			return true
		}
		session.clearOverflowCapacityStopLocked(owner)
		st.compactionPending = true
		if eventID != "" {
			if st.compactionEvents == nil {
				st.compactionEvents = map[string]bool{}
			}
			st.compactionEvents[eventID] = true
		}
	}
	for _, reason := range reasons {
		if reason == machinecontract.RefreshReasonContextCompaction {
			continue
		}
		session.pendingReasons[reason] = true
	}
	if !hasCompaction && eventID != "" {
		session.pendingEvents[eventID] = true
	}
	return false
}

// Keep old cursor bodies transportable, but withdraw their authority to
// establish cognition. A fresh delivery replaces the record for its scope.
func (session *cognitionRefreshSession) invalidateCompactionProof(owner volumeDeliveryOwner) {
	for scope, delivery := range session.currentDeliveries {
		if scope.owner == owner {
			delivery.beforeCompaction = true
			delivery.checkpoint = nil
			delete(session.deliveryEvidence, deliveryKey{owner: owner, body: delivery.body})
		}
	}
	delete(session.deltaBases, owner)
	delete(session.probePasses, owner)
}

func (session *cognitionRefreshSession) consumeEvent(eventID string) {
	if eventID == "" {
		return
	}
	if session.consumedEvents == nil {
		session.consumedEvents = map[string]bool{}
	}
	if session.consumedEvents[eventID] {
		return
	}
	for len(session.consumedEventOrder) >= 256 {
		oldest := session.consumedEventOrder[0]
		session.consumedEventOrder = session.consumedEventOrder[1:]
		delete(session.consumedEvents, oldest)
	}
	session.consumedEvents[eventID] = true
	session.consumedEventOrder = append(session.consumedEventOrder, eventID)
}

func (session *cognitionRefreshSession) evaluate(
	input overviewIn,
	current cognitionReceipt,
	facts semanticChangeFacts,
	hostReasons []string,
	eventID string,
) cognitionRefreshAssessment {
	return session.evaluateRefresh(input, current, facts, hostReasons, eventID, volumeDeliveryOwner{})
}

func (session *cognitionRefreshSession) evaluateOverview(
	input overviewIn, current cognitionReceipt, facts semanticChangeFacts,
	hostReasons []string, eventID string, owner volumeDeliveryOwner,
) cognitionRefreshAssessment {
	return session.evaluateRefresh(input, current, facts, hostReasons, eventID, owner)
}

func (session *cognitionRefreshSession) evaluateRefresh(
	input overviewIn, current cognitionReceipt, facts semanticChangeFacts,
	hostReasons []string, eventID string, owner volumeDeliveryOwner,
) cognitionRefreshAssessment {
	session.reapClosedOwnersLocked()
	projectCheckpoint := input.CheckOnly && cognitionStateV2Requested(input)
	if !projectCheckpoint {
		session.adoptReliableReceipt(owner, input.Receipt, current, input.ModelState)
	}
	// Read before this request's reasons join the pending set: a fresh
	// compaction declaration over an open compaction reload is the
	// interruption the Host-capacity verdict records.
	interruption := session.noteCompactionDeclaration(owner, hostReasons, eventID)
	lastReceipt, ownerEstablished := session.lastReceiptFor(owner)
	initial := !ownerEstablished
	hadPending := len(session.pendingReasons) > 0 || session.compactionPendingFor(owner)

	// A phase transition with no semantic change is acknowledged but does not
	// create a full-refresh obligation. When combined with another reason it is
	// retained as evidence for the single merged refresh.
	phaseOnlyClean := facts.Count == 0 && len(hostReasons) == 1 &&
		hostReasons[0] == machinecontract.RefreshReasonPhaseTransition
	capacityTrackingLimit := false
	if phaseOnlyClean && !hadPending {
		session.consumeEvent(eventID)
	} else {
		capacityTrackingLimit = session.addHostReasons(owner, hostReasons, eventID)
	}
	if facts.Count >= facts.Threshold {
		session.pendingReasons[machinecontract.RefreshReasonSemanticThreshold] = true
	}

	// The expensive evaluation has already computed the alignment fact; cache it for the cheap read-tool line to reuse (the caller holds the lock).
	session.noteAlignedIdentity(current.ScopeIdentity, facts.GovernanceAligned && facts.Count == 0)

	reasons := session.pendingReasonListFor(owner)
	if capacityTrackingLimit && !containsString(reasons, machinecontract.RefreshReasonContextCompaction) {
		reasons = orderedRefreshReasons(append(reasons, machinecontract.RefreshReasonContextCompaction))
	}
	stable := input.StableCheckpoint != nil && *input.StableCheckpoint
	status := machinecontract.RefreshStatusNotRequired
	identityMatches := receiptIdentityMatches(lastReceipt, current)
	identityReliable := ownerEstablished && identityMatches && receiptReliable(lastReceipt)
	ownerCapacityStopped := session.capacityStopMatches(owner, current)
	var proof *overviewCheckpointProof
	if projectCheckpoint {
		proof = session.currentCheckpointProof(owner, current, facts.baselineSHA256)
		identityMatches = proof != nil
		initial = proof == nil || !proof.attestation.ReportProvided || proof.hostStatus != hostDeliveryConfirmed
		identityReliable = proof != nil && proof.attestation.CognitionAssimilation == cognitionAssimilationComplete
	} else if ownerCapacityStopped {
		ownerProof := session.currentCheckpointProof(owner, current, facts.baselineSHA256)
		if ownerProof == nil || ownerProof.hostStatus != hostDeliveryConfirmed ||
			ownerProof.attestation.CognitionAssimilation != cognitionAssimilationComplete {
			identityReliable = false
		}
	}

	switch {
	case input.CheckOnly && len(reasons) == 0 && ownerCapacityStopped && !identityReliable:
		status = machinecontract.RefreshStatusNotRequired
	case (initial || projectCheckpoint) && !facts.GovernanceAligned:
		status = pendingRefreshStatus(false, facts.Count > 0, stable)
	case initial:
		status = machinecontract.RefreshStatusReadyForOverview
	case !identityMatches:
		// A different scope or changed Volume identity requires one delivery,
		// but does not invent a durable refresh reason or governance state.
		status = machinecontract.RefreshStatusReadyForOverview
	case len(reasons) == 0:
		status = machinecontract.RefreshStatusNotRequired
	default:
		status = pendingRefreshStatus(facts.GovernanceAligned, facts.Count > 0, stable)
	}

	// invalid is reserved for identity breaks: no delivery in this session, or a
	// receipt whose repository, service, or index no longer matches. A reliable
	// receipt with a pending refresh — a dirty tree deferring until stable, a
	// declared compaction, misaligned governance — is delivered cognition under
	// drift, which the runtime contract says stays described by its state and is
	// never demoted to no-cognition. This defaulted to invalid once, and a host
	// that had just passed a 10/10 attestation read "invalid" the moment its
	// working tree carried in-flight edits, which prompts a pointless 40k-token
	// redelivery instead of the maintain cycle the state was pointing at.
	state := cognitionStateInvalid
	if identityReliable {
		state = cognitionStateUncertain
	}
	recall := cognitionRecallNone
	reliable := false
	if status == machinecontract.RefreshStatusNotRequired {
		if identityReliable {
			state = cognitionStateValid
			reliable = true
		} else {
			state = cognitionStateUncertain
		}
	}
	if status == machinecontract.RefreshStatusReadyForOverview {
		recall = cognitionRecallFull
	}
	nextAction, guidance := refreshNextAction(status, facts.hasDatabaseEvidence), ""
	if input.CheckOnly && status == machinecontract.RefreshStatusNotRequired && !reliable {
		nextAction = mcpMessage("overview.refresh.source_bound")
		guidance = machinecontract.OverviewDeliveryGuidanceSourceBound
	}

	receiptEventID := lastReceipt.LastRefreshEventID
	if ownerCapacityStopped && !identityReliable {
		if stopReceipt, ok := session.capacityStopReceiptLocked(owner); ok {
			receiptEventID = stopReceipt.LastRefreshEventID
		}
	}
	receipt := receiptWithRefresh(
		receiptWithState(current, state, reliable),
		session.generation,
		receiptEventID,
		reasons,
	)
	return cognitionRefreshAssessment{
		Version:               1,
		State:                 state,
		Reason:                status,
		Recall:                recall,
		RefreshStatus:         status,
		RefreshReasons:        reasons,
		RefreshEventID:        eventID,
		InitialCognition:      initial,
		StableCheckpoint:      stable,
		Semantic:              facts,
		Receipt:               receipt,
		AOCIToolCalls:         1,
		OverviewReads:         0,
		LocalRecalls:          0,
		NextAction:            nextAction,
		DeliveryGuidance:      guidance,
		Interruption:          interruption,
		CapacityTrackingLimit: capacityTrackingLimit,
		checkpointProof:       proof,
	}
}

// pendingRefreshStatus maps governance alignment and in-flight semantic work
// onto the existing refresh_status vocabulary. Both check_only / Overview
// evaluation and post-Apply refresh projection share this decision.
func pendingRefreshStatus(aligned, hasPendingSemanticWork, stable bool) string {
	switch {
	case hasPendingSemanticWork && !stable:
		return machinecontract.RefreshStatusDeferredUntilStable
	case !aligned:
		return machinecontract.RefreshStatusRequired
	default:
		return machinecontract.RefreshStatusReadyForOverview
	}
}

func refreshNextAction(status string, hasDatabaseEvidence bool) string {
	switch status {
	case machinecontract.RefreshStatusDeferredUntilStable:
		return mcpMessage("overview.refresh.deferred")
	case machinecontract.RefreshStatusRequired:
		return mcpMessage("overview.refresh.maintain_required")
	case machinecontract.RefreshStatusReadyForOverview:
		if hasDatabaseEvidence {
			return mcpMessage("overview.refresh.ready_database")
		}
		return mcpMessage("overview.refresh.ready")
	default:
		return mcpMessage("overview.refresh.not_required")
	}
}

func (session *cognitionRefreshSession) deliveredReceipt(
	current cognitionReceipt,
	eventID string,
) cognitionReceipt {
	return session.deliveredReceiptFor(volumeDeliveryOwner{}, current, eventID)
}

func (session *cognitionRefreshSession) deliveredReceiptFor(
	owner volumeDeliveryOwner,
	current cognitionReceipt,
	eventID string,
) cognitionReceipt {
	if eventID == "" {
		eventID = session.pendingEventReceiptIDFor(owner)
	}
	return receiptWithRefresh(
		receiptWithState(current, cognitionStateValid, true),
		session.generation+1,
		eventID,
		nil,
	)
}

// explicitDeliveryReceiptFor separates delivery completeness from currency. A
// complete formal body can be returned while source governance is dirty, but
// that body must not establish or clear a reliable model receipt.
func (session *cognitionRefreshSession) explicitDeliveryReceiptFor(
	owner volumeDeliveryOwner,
	current cognitionReceipt,
	assessment cognitionRefreshAssessment,
	eventID string,
	complete bool,
) (cognitionReceipt, bool) {
	if complete && assessment.Semantic.GovernanceAligned {
		return session.deliveredReceiptFor(owner, current, eventID), true
	}
	state := cognitionStateUncertain
	if !assessment.Semantic.GovernanceAligned {
		state = cognitionStateInvalid
	}
	lastReceipt, _ := session.lastReceiptFor(owner)
	receipt := receiptWithRefresh(
		receiptWithState(current, state, false),
		session.generation,
		lastReceipt.LastRefreshEventID,
		assessment.RefreshReasons,
	)
	return receipt, false
}

func (session *cognitionRefreshSession) pendingEventReceiptID() string {
	return session.pendingEventReceiptIDFor(volumeDeliveryOwner{})
}

func (session *cognitionRefreshSession) pendingEventReceiptIDFor(owner volumeDeliveryOwner) string {
	seen := map[string]bool{}
	for eventID := range session.pendingEvents {
		seen[eventID] = true
	}
	if st := session.ownerCapacityState(owner, false); st != nil {
		for eventID := range st.compactionEvents {
			seen[eventID] = true
		}
	}
	events := make([]string, 0, len(seen))
	for eventID := range seen {
		events = append(events, eventID)
	}
	sort.Strings(events)
	switch len(events) {
	case 0:
		return ""
	case 1:
		return events[0]
	default:
		digest := sha256.Sum256([]byte(strings.Join(events, "\x00")))
		return "merged-" + hex.EncodeToString(digest[:8])
	}
}

// mergeDeliveryEvidence merges the half of evidence this call carries into the session memory and returns the host delivery status and
// model report in effect for that body: the half this call did not carry is filled from memory if it arrived earlier for the same
// body. Only a confirmation that hostDeliveryStatus validated as confirmed against the current framed body
// is remembered; a report is kept as it is, and the caller re-scores it against the current Challenge, where an old report
// with a mismatching identity is refused by the envelope validation.
//
// As with the other delivery-path methods in this file, the caller (the Overview handler) already holds session.mu.
func (session *cognitionRefreshSession) mergeDeliveryEvidence(
	owner volumeDeliveryOwner,
	bodySHA256 string,
	hostStatus string,
	report *overviewModelAttestation,
) (string, *overviewModelAttestation) {
	if session == nil || bodySHA256 == "" {
		return hostStatus, report
	}
	if session.deliveryEvidence == nil {
		session.deliveryEvidence = map[deliveryKey]*overviewDeliveryEvidence{}
	}
	key := deliveryKey{owner: owner, body: bodySHA256}
	evidence := session.deliveryEvidence[key]
	if evidence == nil {
		evidence = &overviewDeliveryEvidence{}
		session.deliveryEvidence[key] = evidence
	}
	// The half this call explicitly carries always wins as the latest (a mismatching confirmation means the host now
	// says "not fully received", overriding an earlier confirmation); memory only fills the half this call did not carry.
	switch hostStatus {
	case hostDeliveryConfirmed:
		evidence.confirmed = true
	case hostDeliveryIncomplete:
		evidence.confirmed = false
	default:
		if evidence.confirmed {
			hostStatus = hostDeliveryConfirmed
		}
	}
	if report != nil {
		evidence.attestation = report
	} else {
		report = evidence.attestation
	}
	return hostStatus, report
}

// deliveryCurrent reports whether the named retained delivery is the current
// one of its Host session and scope. A request that names none (the plain
// live path) answers for whatever is current.
func (session *cognitionRefreshSession) deliveryCurrent(owner volumeDeliveryOwner, scope, delivery string) bool {
	if session == nil || delivery == "" {
		return true
	}
	current := session.currentDeliveries[deliveryScope{owner: owner, scope: scope}]
	return current != nil && current.delivery == delivery
}

// pendingEvidence is what a rendered response would leave in the proof memory
// of its body: the state of both halves after this call. It is written only
// once the response is committed (commitEvidence), so a refused proof is
// forgotten whole.
type pendingEvidence struct {
	session     *cognitionRefreshSession
	key         deliveryKey
	confirmed   bool
	attestation *overviewModelAttestation
}

// peekDeliveryEvidence answers what mergeDeliveryEvidence would, and writes
// nothing: the half this call carries wins, memory fills the other.
func (session *cognitionRefreshSession) peekDeliveryEvidence(owner volumeDeliveryOwner, bodySHA256, hostStatus string, report *overviewModelAttestation) (string, *overviewModelAttestation) {
	if session == nil || bodySHA256 == "" {
		return hostStatus, report
	}
	evidence := session.deliveryEvidence[deliveryKey{owner: owner, body: bodySHA256}]
	if evidence == nil {
		return hostStatus, report
	}
	if hostStatus != hostDeliveryConfirmed && hostStatus != hostDeliveryIncomplete && evidence.confirmed {
		hostStatus = hostDeliveryConfirmed
	}
	if report == nil {
		report = evidence.attestation
	}
	return hostStatus, report
}

// commit writes a committed response's proof memory. The caller holds
// the Host session's lock.
func (pending *pendingEvidence) commit() {
	if pending == nil || pending.session == nil || pending.key.body == "" {
		return
	}
	if pending.session.deliveryEvidence == nil {
		pending.session.deliveryEvidence = map[deliveryKey]*overviewDeliveryEvidence{}
	}
	pending.session.deliveryEvidence[pending.key] = &overviewDeliveryEvidence{confirmed: pending.confirmed, attestation: pending.attestation}
}

// deliveryKey names one body as one Host session received it. Two MCP sessions
// of one server share the refresh session, and neither may ride the other's
// transport or proof.
type deliveryKey struct {
	owner volumeDeliveryOwner
	body  string
}

// deliveryScope names the one place a delivery can be current: a Host session
// and the scope it asked for.
type deliveryScope struct {
	owner volumeDeliveryOwner
	scope string
}

// currentDelivery is what this process is sending, or has sent, to one Host
// session for one requested scope since that session's last fresh request
// that was answered with a body: which body, through which retained delivery
// (empty on the live path), and the highest Chunk sent in order.
type currentDelivery struct {
	body, delivery   string
	sent, count      int
	checkpoint       *overviewCheckpointProof
	beforeCompaction bool
}

// currentDeliveryMax bounds the memory across up to 64 live Host sessions
// reading all five scopes concurrently without cross-host eviction.
const currentDeliveryMax = 320

// beginDelivery makes a fresh request's body the current delivery of its Host
// session and scope, at the Chunk it just sent. Whatever was current there is
// replaced, and the proof halves remembered for the replaced body go with it:
// they vouched for a transmission that is no longer the one in progress. The
// caller holds session.mu.
func (session *cognitionRefreshSession) beginDelivery(owner volumeDeliveryOwner, scope, bodySHA256, delivery string, index, count int) {
	if session == nil || bodySHA256 == "" {
		return
	}
	if session.currentDeliveries == nil {
		session.currentDeliveries = map[deliveryScope]*currentDelivery{}
	}
	key := deliveryScope{owner: owner, scope: scope}
	if previous := session.currentDeliveries[key]; previous == nil {
		session.currentOrder = append(session.currentOrder, key)
	} else {
		delete(session.deliveryEvidence, deliveryKey{owner: owner, body: previous.body})
	}
	delete(session.deliveryEvidence, deliveryKey{owner: owner, body: bodySHA256})
	session.currentDeliveries[key] = &currentDelivery{body: bodySHA256, delivery: delivery, sent: index, count: count}
	session.watchOwnerSessionLocked(owner)
	if len(session.currentOrder) > currentDeliveryMax {
		session.reapClosedOwnersLocked()
	}
	for len(session.currentOrder) > currentDeliveryMax {
		evictIdx := -1
		for idx, candidate := range session.currentOrder {
			if session.capacityStates == nil || session.capacityStates[candidate.owner] == nil || session.capacityStates[candidate.owner].attempt == nil {
				evictIdx = idx
				break
			}
		}
		if evictIdx < 0 {
			evictIdx = 0
		}
		delete(session.currentDeliveries, session.currentOrder[evictIdx])
		session.currentOrder = append(session.currentOrder[:evictIdx], session.currentOrder[evictIdx+1:]...)
	}
}

// advanceDelivery records a continuation Chunk. It counts only for the
// current delivery of that Host session and scope, the same body through the
// same retained delivery, and only as the next Chunk in order: a cursor of a
// superseded delivery, one still in flight when its successor began, a Chunk
// out of order, and a body this process has no fresh request for all leave
// the record as it is. It reports whether the transport record advanced in
// order. It never clears beforeCompaction: a delivery started before a
// compaction declaration cannot become a post-compaction proof by fetching
// remaining chunks. The caller holds session.mu.
func (session *cognitionRefreshSession) advanceDelivery(owner volumeDeliveryOwner, scope, bodySHA256, delivery string, index, count int) bool {
	if session == nil {
		return false
	}
	current := session.currentDeliveries[deliveryScope{owner: owner, scope: scope}]
	if current == nil || current.body != bodySHA256 || current.delivery != delivery || index != current.sent+1 {
		return false
	}
	current.sent, current.count = index, count
	return true
}

// commitTransport records a response that carried body bytes, once nothing
// can refuse it any more: a fresh one becomes the current delivery of its
// Host session and scope, a continuation advances it. It reports whether the
// transport layer accepted this response as current delivery progress (a fresh
// delivery or an in-order next Chunk of the current delivery). A request that
// failed after rendering never reaches this point, so it leaves the record,
// and the proof memory beginDelivery drops, as they were. A proof response
// carries no body and records no transport; its proof memory is committed
// beside this call (pendingEvidence). delivery names the retained delivery the
// response came through, empty on the live path. The caller holds session.mu.
func (session *cognitionRefreshSession) commitTransport(owner volumeDeliveryOwner, scope, delivery string, input overviewIn, facts overviewDeliveryFacts) bool {
	if session == nil || !facts.ChunkKnown {
		return false
	}
	if input.Cursor == "" {
		session.beginDelivery(owner, scope, facts.BodySHA256, delivery, facts.ChunkIndex, facts.ChunkCount)
		return facts.BodySHA256 != ""
	}
	return session.advanceDelivery(owner, scope, facts.BodySHA256, delivery, facts.ChunkIndex, facts.ChunkCount)
}

// deliveryServed reports whether that body is the current delivery of its
// Host session and scope and this process has sent it to its end. A proof
// that arrives through a retained delivery names it, and counts only while
// that delivery is the current one: a delivery replaced while its proof was
// on the way, even by one of the same bytes, proves nothing about its
// successor. The live path names none and answers for whatever is current,
// because its proof memory is the Host session's own, cleared when a
// delivery begins. A nil session has no transport to remember and answers
// true, as a caller without one always did.
func (session *cognitionRefreshSession) deliveryServed(owner volumeDeliveryOwner, scope, bodySHA256, delivery string) bool {
	if session == nil {
		return true
	}
	current := session.proofDelivery(owner, scope, bodySHA256, delivery)
	return current != nil && !current.beforeCompaction && current.count > 0 && current.sent >= current.count
}

func (session *cognitionRefreshSession) deliveryBeforeCompaction(owner volumeDeliveryOwner, scope, bodySHA256, delivery string) bool {
	current := session.proofDelivery(owner, scope, bodySHA256, delivery)
	return current != nil && current.beforeCompaction
}

func (session *cognitionRefreshSession) proofDelivery(owner volumeDeliveryOwner, scope, bodySHA256, delivery string) *currentDelivery {
	if session == nil {
		return nil
	}
	current := session.currentDeliveries[deliveryScope{owner: owner, scope: scope}]
	if current == nil || current.body != bodySHA256 || (delivery != "" && current.delivery != delivery) {
		return nil
	}
	return current
}

// recordAttestedDelivery consumes one complete, host-confirmed delivery
// attempt. A failed or partial model Attestation advances the generation but
// deliberately records an uncertain receipt, preventing refresh loops without
// granting permission to claim complete system cognition. The attestation
// result already reflects merged session evidence, so a confirmation and an
// Attestation submitted in separate calls latch here exactly like one call.
func (session *cognitionRefreshSession) recordAttestedDelivery(
	owner volumeDeliveryOwner,
	fullScope bool,
	delivered cognitionReceipt,
	attestation overviewAttestationResult,
	eligible bool,
) {
	if !eligible || !session.canFinishCompaction(owner, fullScope) || !attestation.ReportProvided ||
		attestation.DeliveryIntegrity != deliveryIntegrityConfirmed {
		return
	}
	reliable := attestation.CognitionAssimilation == cognitionAssimilationComplete
	state := cognitionStateUncertain
	if reliable {
		state = cognitionStateValid
	}
	if fullScope || session.capacityStopMatches(owner, delivered) {
		if st := session.ownerCapacityState(owner, false); st != nil {
			st.lastCapacityStop = nil
			session.pruneOwnerCapacityState(owner)
		}
		session.clearOverflowCapacityStopLocked(owner)
	}
	if fullScope {
		session.clearOwnerPendingCompaction(owner)
	}
	session.recordDeliveryAttemptFor(owner, receiptWithState(delivered, state, reliable))
}

func (session *cognitionRefreshSession) clearOwnerPendingCompaction(owner volumeDeliveryOwner) {
	if st := session.ownerCapacityState(owner, false); st != nil {
		for eventID := range st.compactionEvents {
			session.consumeEvent(eventID)
		}
		st.compactionPending = false
		st.compactionEvents = nil
		session.pruneOwnerCapacityState(owner)
	}
	if owner == (volumeDeliveryOwner{}) {
		delete(session.pendingReasons, machinecontract.RefreshReasonContextCompaction)
	}
}

// recordDeliveryAttemptFor consumes shared non-compaction pending refresh
// events and advances the session's delivery receipt without closing any
// owner's open compaction reload attempt or another owner's pending compaction.
func (session *cognitionRefreshSession) recordDeliveryAttemptFor(owner volumeDeliveryOwner, receipt cognitionReceipt) {
	for eventID := range session.pendingEvents {
		session.consumeEvent(eventID)
	}
	session.established = true
	// A chain started earlier can finish after a newer one: its frozen
	// receipt carries an older generation, which must not move the session
	// back or replace the newer receipt (audit G3-02).
	if receipt.RefreshGeneration >= session.generation {
		session.generation = receipt.RefreshGeneration
		session.lastReceipt = receipt
	}
	session.setOwnerReceiptLocked(owner, receipt)
	session.pendingReasons = map[string]bool{}
	session.pendingEvents = map[string]bool{}
}

func (session *cognitionRefreshSession) markDeliveryAttempt(receipt cognitionReceipt) {
	// Direct unit-test callers simulate consuming the session's reload events
	// and closing any open compaction reload attempt.
	for owner, st := range session.capacityStates {
		for eventID := range st.compactionEvents {
			session.consumeEvent(eventID)
		}
		st.compactionPending = false
		st.compactionEvents = nil
		st.attempt = nil
		session.pruneOwnerCapacityState(owner)
	}
	session.recordDeliveryAttemptFor(volumeDeliveryOwner{}, receipt)
}

// HeldSibling and HoldSibling keep the sibling batch a no-argument Maintain
// handed this server process; a nil session holds none.
func (session *cognitionRefreshSession) HeldSibling() string {
	if session == nil {
		return ""
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.heldSibling
}

func (session *cognitionRefreshSession) HoldSibling(batchID string) {
	if session == nil {
		return
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	session.heldSibling = batchID
}

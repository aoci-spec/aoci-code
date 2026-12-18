// Host capacity (#114): the loop breaker for context-compaction reloads.
//
// After a Host compacts its context, the runtime contract asks for one fresh
// complete Overview before the business task continues. When the Whole-Index
// does not fit the Host's post-compaction context, that reload is itself
// compacted before it can finish, the reload is asked for again, and the
// session never reaches its task. The MCP server process outlives the Host's
// compactions, so it can see what the Host cannot: a reload that started under
// a declared context_compaction was interrupted by the next declared
// context_compaction before any confirmed, attested delivery consumed it.
// That interruption is the capacity verdict. From then on, a fresh reload of
// a scope at least that large answers the capacity stop instead of another
// chain: no body, the generation consumed, an uncertain receipt, and
// source-bound continuation without an unqualified complete-system claim. An
// explicit Overview requested while no compaction refresh is pending still
// delivers, and a smaller scope still delivers, so nothing is withheld that
// the Host can hold. The verdict lasts until the Host confirms holding a
// complete delivery at least that large (#168): the interruption may have been
// the Host's own stop rather than its capacity, and a verdict that outlived
// the proof against it kept a long-lived Host source-bound for the rest of the
// server session. When multiple conversations share one MCP stdio session, an
// interleaved compaction declaration from conversation B can mark conversation
// A's in-flight chain as interrupted; if that exact chain subsequently advances
// in order past the interrupted chunk index (as accepted by transport
// accounting), its holder is still alive, so that false interruption is
// retracted back to any prior verdict while the compaction attempt stays armed
// until an accepted post-compaction proof closes it (a fresh ordinary
// full-scope Overview from the same Host session takes over that armed attempt
// so later interruptions and proofs bind to the new chain).
package mcptools

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// compactionDeliveryAttempt is the fresh complete delivery started while a
// declared context_compaction refresh was pending. It closes when a confirmed,
// attested delivery or a capacity stop consumes the pending events.
type compactionDeliveryAttempt struct {
	Owner            volumeDeliveryOwner
	ChainID          string
	ScopeIdentity    string
	EstimatedTokens  int
	ChunkCount       int
	ChunksServed     int
	NonCapacityFault string
}

// hostCapacityVerdict is what this server session learned about the Host: the
// smallest scope whose compaction reload was interrupted by compaction.
type hostCapacityVerdict struct {
	Owner                 volumeDeliveryOwner
	FailedEstimatedTokens int
	Interruptions         int
	InterruptedChainID    string
	InterruptedChunks     int
	InterruptedChunkCount int
	interruptedAttempt    compactionDeliveryAttempt
	previous              *hostCapacityVerdict
}

type consumedCapacityStop struct {
	owner   volumeDeliveryOwner
	receipt cognitionReceipt
}

type compactionEventKey struct {
	owner volumeDeliveryOwner
	id    string
}

type deliveryChainKey struct {
	owner      volumeDeliveryOwner
	bodySHA256 string
}

func (session *cognitionRefreshSession) newCompactionEvent(owner volumeDeliveryOwner, reasons []string, eventID string) bool {
	return eventID != "" && containsString(reasons, machinecontract.RefreshReasonContextCompaction) &&
		!session.compactionEvents[compactionEventKey{owner, eventID}]
}

func (session *cognitionRefreshSession) rememberCompactionEvent(owner volumeDeliveryOwner, eventID string) {
	if eventID == "" {
		return
	}
	if len(session.compactionEvents) >= 256 || session.compactionEvents == nil {
		session.compactionEvents = map[compactionEventKey]bool{}
	}
	session.compactionEvents[compactionEventKey{owner, eventID}] = true
}

// hostCapacityInterruption reports, to the handler that holds the Ledger, the
// interruption one evaluate call just recorded.
type hostCapacityInterruption struct {
	ChainID         string
	EstimatedTokens int
	ChunksServed    int
	ChunkCount      int
	EventID         string
	Result          string
	FallbackReason  string
}

// overviewDeliveryPlan is what a fresh complete delivery of one scope would
// transport, the cumulative cost a Host weighs before it starts the chain:
// chunk_tokens bounds one response, estimated_tokens is the whole chain.
type overviewDeliveryPlan struct {
	Scope           string `json:"scope"`
	ScopeIdentity   string `json:"scope_identity"`
	EntryCount      int    `json:"entry_count"`
	EstimatedTokens int    `json:"estimated_tokens"`
	BodyUTF8Bytes   int    `json:"body_utf8_bytes"`
	ChunkTokens     int    `json:"chunk_tokens"`
	ChunkCount      int    `json:"chunk_count"`
}

// hostCapacityFacts is the compact capacity view check_only and the stop
// itself report.
type hostCapacityFacts struct {
	Verdict                    bool   `json:"verdict"`
	FailedEstimatedTokens      int    `json:"failed_estimated_tokens,omitempty"`
	Interruptions              int    `json:"interruptions,omitempty"`
	InterruptedDeliveryChainID string `json:"interrupted_delivery_chain_id,omitempty"`
	InterruptedChunksServed    int    `json:"interrupted_chunks_served,omitempty"`
	InterruptedChunkCount      int    `json:"interrupted_chunk_count,omitempty"`
	// CompactionReload is what a fresh context-compaction reload of the
	// requested scope gets now: deliver or capacity_stop.
	CompactionReload string `json:"compaction_reload"`
}

// planOverviewDelivery measures one framed body with the delivery path's own
// chunk planner, so the plan a Host reads before the chain and the chain it
// then receives are one computation.
func planOverviewDelivery(framed framedOverviewBody, sequence []overviewChallengeTarget, scope, scopeIdentity string, entryCount, estimatedTokens, chunkTokens int) (overviewDeliveryPlan, error) {
	plan := overviewDeliveryPlan{
		Scope: scope, ScopeIdentity: scopeIdentity, EntryCount: entryCount,
		EstimatedTokens: estimatedTokens, BodyUTF8Bytes: framed.Receipt.BodyUTF8Bytes,
		ChunkTokens: chunkTokens, ChunkCount: 1,
	}
	if len(framed.Text)/3 <= chunkTokens {
		return plan, nil
	}
	spans, err := planOverviewChunks(framed.Text, chunkTokens, len(framed.Receipt.StartMarker)+1, sequence)
	if err != nil {
		return overviewDeliveryPlan{}, err
	}
	plan.ChunkCount = len(spans)
	return plan, nil
}

// noteCompactionDeclaration runs at the top of evaluate, before the request's
// own reasons join the pending set: a context_compaction declared with a
// fresh event while a compaction reload is still open is the interruption.
// If the server itself rejected a continuation request from that Host session
// while its compaction attempt was open (and no subsequent chunk of that
// attempt was served after the rejection), and that Host session has not yet
// spent its one damaged-reload exemption since its last proven completion,
// closing it records that non-capacity fault without setting or strengthening
// the capacity verdict and marks the session's exemption spent (#236). Before
// that exemption is reset (by a confirmed complete delivery large enough to
// prove the scope fits, or by a passing attestation or confirmation on the
// open attempt when no larger capacity verdict remains in force), any later
// interrupted reload for that Host session sets or strengthens the capacity
// verdict even if damaged, recording host_context_capacity_exceeded as Result
// and the continuation fault in FallbackReason so a genuinely capacity-limited
// Host still terminates at capacity_stop after at most one extra reload.
// The caller holds session.mu.
func (session *cognitionRefreshSession) noteCompactionDeclaration(owner volumeDeliveryOwner, hostReasons []string, eventID string) *hostCapacityInterruption {
	attempt := session.compactionAttempt
	if attempt == nil || attempt.Owner != owner || !session.newCompactionEvent(owner, hostReasons, eventID) {
		return nil
	}
	if attempt.NonCapacityFault != "" && !session.faultExemptionsUsed[owner] {
		if session.faultExemptionsUsed == nil {
			session.faultExemptionsUsed = map[volumeDeliveryOwner]bool{}
		}
		session.faultExemptionsUsed[owner] = true
		session.compactionAttempt = nil
		return &hostCapacityInterruption{
			ChainID: attempt.ChainID, EstimatedTokens: attempt.EstimatedTokens,
			ChunksServed: attempt.ChunksServed, ChunkCount: attempt.ChunkCount,
			EventID: eventID, Result: attempt.NonCapacityFault,
		}
	}
	var prev *hostCapacityVerdict
	failedTokens := attempt.EstimatedTokens
	interruptions := 1
	if existing := session.capacity; existing != nil && existing.Owner == owner {
		copied := *existing
		prev = &copied
		if existing.FailedEstimatedTokens > 0 && existing.FailedEstimatedTokens < failedTokens {
			failedTokens = existing.FailedEstimatedTokens
		}
		interruptions = existing.Interruptions + 1
	}
	session.capacity = &hostCapacityVerdict{
		Owner:                 owner,
		FailedEstimatedTokens: failedTokens,
		Interruptions:         interruptions,
		InterruptedChainID:    attempt.ChainID,
		InterruptedChunks:     attempt.ChunksServed,
		InterruptedChunkCount: attempt.ChunkCount,
		interruptedAttempt:    *attempt,
		previous:              prev,
	}
	// The interrupted attempt is over: the new declaration either stops or
	// opens an attempt of its own.
	session.compactionAttempt = nil
	return &hostCapacityInterruption{
		ChainID: attempt.ChainID, EstimatedTokens: attempt.EstimatedTokens,
		ChunksServed: attempt.ChunksServed, ChunkCount: attempt.ChunkCount,
		EventID: eventID, Result: machinecontract.OverviewFallbackHostContextCapacityExceeded,
		FallbackReason: attempt.NonCapacityFault,
	}
}

func isNonCapacityContinuationFault(code string) bool {
	switch code {
	case "overview_cursor_chain_mismatch",
		"overview_cursor_invalid",
		"overview_snapshot_changed",
		"overview_session_unavailable_restart_required",
		"overview_cursor_out_of_order",
		"overview_chunk_tokens_changed":
		return true
	default:
		return false
	}
}

// noteContinuationRejection marks the Host session's active compaction reload
// attempt as damaged when fault is a server-side cursor or snapshot rejection,
// and when entry is known returns its server-known chain ID and chunk progress
// for Ledger diagnostics without mutating chain state (#235, #236).
func (session *cognitionRefreshSession) noteContinuationRejection(owner volumeDeliveryOwner, entry *volumeDelivery, fault string) (chainID string, chunkIndex, chunkCount int) {
	if session == nil {
		return "", 0, 0
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.noteContinuationRejectionLocked(owner, entry, fault)
}

// noteContinuationRejectionLocked is the lock-held form of noteContinuationRejection.
// The caller holds session.mu.
func (session *cognitionRefreshSession) noteContinuationRejectionLocked(owner volumeDeliveryOwner, entry *volumeDelivery, fault string) (chainID string, chunkIndex, chunkCount int) {
	if session == nil {
		return "", 0, 0
	}
	session.noteContinuationFaultLocked(owner, fault)
	if entry == nil {
		return "", 0, 0
	}
	if entry.ctx.Prepared != nil {
		bodySHA := entry.ctx.Prepared.body.Receipt.BodySHA256
		if session.chains != nil {
			chainID = session.chains[deliveryChainKey{owner: owner, bodySHA256: bodySHA}]
		}
		chunkCount = len(entry.ctx.Prepared.spans)
	}
	if current := session.currentDeliveries[deliveryScope{owner: owner, scope: entry.ctx.RequestedScope}]; current != nil && current.delivery == entry.id {
		chunkIndex = current.sent
	} else if attempt := session.compactionAttempt; attempt != nil && attempt.Owner == owner && chainID != "" && attempt.ChainID == chainID {
		chunkIndex = attempt.ChunksServed
	}
	return chainID, chunkIndex, chunkCount
}

// noteContinuationFaultLocked marks the Host session's active compaction reload
// attempt as damaged by a server-observed continuation rejection. Foreign Host
// sessions never mark this session's attempt; once a fault is recorded before
// further chunk progress, the first fault stands until a subsequent chunk is
// served cleanly (#236).
// The caller holds session.mu.
func (session *cognitionRefreshSession) noteContinuationFaultLocked(owner volumeDeliveryOwner, fault string) {
	if session == nil || !isNonCapacityContinuationFault(fault) {
		return
	}
	attempt := session.compactionAttempt
	if attempt == nil || attempt.Owner != owner {
		return
	}
	if attempt.NonCapacityFault == "" {
		attempt.NonCapacityFault = fault
	}
}

// compactionPending reports whether a declared context_compaction refresh is
// still waiting for its delivery. The caller holds session.mu.
func (session *cognitionRefreshSession) compactionPending() bool {
	return session.pendingReasons[machinecontract.RefreshReasonContextCompaction]
}

func (session *cognitionRefreshSession) compactionPendingFor(owner volumeDeliveryOwner) bool {
	return session.compactionPending() && session.compactionOwner == owner
}

func (session *cognitionRefreshSession) canFinishCompaction(owner volumeDeliveryOwner, fullScope bool) bool {
	return !session.compactionPending() || (fullScope && session.compactionPendingFor(owner))
}

// noteFreshDelivery records the delivery chain a fresh complete request just
// started. Under a pending compaction refresh, or while the same Host session
// still has an open compaction reload attempt (for example, an attempt kept
// armed after in-order continuation retracted a false shared-session
// interruption), a fresh full-scope delivery opens or takes over that attempt
// so later progress, interruptions, and proofs bind to the live chain.
// The caller holds session.mu.
func (session *cognitionRefreshSession) noteFreshDelivery(owner volumeDeliveryOwner, chainID string, plan overviewDeliveryPlan, chunkIndex int) {
	openForOwner := session.compactionAttempt != nil && session.compactionAttempt.Owner == owner
	if !session.compactionPendingFor(owner) && !openForOwner {
		return
	}
	session.compactionAttempt = &compactionDeliveryAttempt{
		Owner:           owner,
		ChainID:         chainID,
		ScopeIdentity:   plan.ScopeIdentity,
		EstimatedTokens: plan.EstimatedTokens,
		ChunkCount:      plan.ChunkCount,
		ChunksServed:    chunkIndex,
	}
}

// noteChunkServed advances the open attempt's progress for the Ledger and the
// verdict. It consumes only in-order continuation progress accepted by the
// transport layer. Serving a subsequent chunk of that open attempt proves the
// Host reattached to the chain, so any earlier continuation fault on the
// attempt is cleared; a later interruption without another rejection is then
// treated as a capacity signal. When the exact chain blamed for the current
// capacity verdict advances in order past its interrupted chunk index, its
// holder is still alive (for example, two conversations sharing one MCP stdio
// session): the false interruption is retracted back to any prior verdict, and
// the attempt stays armed (including on the final chunk) until an accepted
// post-compaction proof closes it, so an unproved chain cannot restart
// compaction reloads in a loop. The caller holds session.mu.
func (session *cognitionRefreshSession) noteChunkServed(owner volumeDeliveryOwner, chainID string, chunkIndex int) {
	if attempt := session.compactionAttempt; attempt != nil && attempt.Owner == owner && attempt.ChainID == chainID && chunkIndex > attempt.ChunksServed {
		attempt.ChunksServed = chunkIndex
		attempt.NonCapacityFault = ""
		return
	}
	if verdict := session.capacity; verdict != nil && verdict.Owner == owner &&
		verdict.InterruptedChainID != "" && verdict.InterruptedChainID == chainID &&
		chunkIndex > verdict.InterruptedChunks {
		restored := verdict.interruptedAttempt
		session.capacity = verdict.previous
		if restored.ChainID != "" {
			restored.ChunksServed = chunkIndex
			restored.NonCapacityFault = ""
			session.compactionAttempt = &restored
		}
	}
}

// capacityStopApplies decides the stop for a fresh complete request: a
// compaction refresh is pending and the verdict covers a scope this large.
// The caller holds session.mu.
func (session *cognitionRefreshSession) capacityStopApplies(owner volumeDeliveryOwner, estimatedTokens int) bool {
	return session.capacity != nil && session.capacity.Owner == owner && session.compactionPendingFor(owner) &&
		estimatedTokens >= session.capacity.FailedEstimatedTokens
}

// capacityFacts reports the verdict and what a compaction reload of a scope
// this large would get. The caller holds session.mu.
func (session *cognitionRefreshSession) capacityFacts(owner volumeDeliveryOwner, estimatedTokens int) *hostCapacityFacts {
	facts := &hostCapacityFacts{CompactionReload: machinecontract.OverviewCompactionReloadDeliver}
	verdict := session.capacity
	if verdict == nil || verdict.Owner != owner {
		return facts
	}
	facts.Verdict = true
	facts.FailedEstimatedTokens = verdict.FailedEstimatedTokens
	facts.Interruptions = verdict.Interruptions
	facts.InterruptedDeliveryChainID = verdict.InterruptedChainID
	facts.InterruptedChunksServed = verdict.InterruptedChunks
	facts.InterruptedChunkCount = verdict.InterruptedChunkCount
	if estimatedTokens >= verdict.FailedEstimatedTokens {
		facts.CompactionReload = machinecontract.OverviewCompactionReloadCapacityStop
	}
	return facts
}

func (session *cognitionRefreshSession) smallerThanCapacityVerdict(owner volumeDeliveryOwner, estimatedTokens int) bool {
	return session.capacity != nil && session.capacity.Owner == owner && estimatedTokens < session.capacity.FailedEstimatedTokens
}

// clearCapacityVerdict forgets the verdict once the Host has confirmed holding
// a complete delivery at least as large as the scope whose reload was
// interrupted: the Host has then held every chunk of such a scope, so the
// verdict no longer describes it, and the Host session's damaged-reload
// exemption is reset. A smaller confirmed scope proves nothing about the whole
// and leaves both the verdict and any spent exemption in place. When no verdict
// exists, a confirmed complete delivery resets any spent exemption as well.
// The caller holds session.mu.
func (session *cognitionRefreshSession) clearCapacityVerdict(owner volumeDeliveryOwner, estimatedTokens int) {
	if session.capacity != nil && session.capacity.Owner == owner {
		if estimatedTokens < session.capacity.FailedEstimatedTokens {
			return
		}
		session.capacity = nil
	}
	delete(session.faultExemptionsUsed, owner)
}

// consumeCapacityStop answers the pending compaction refresh with the stop:
// the generation advances with an uncertain receipt, exactly like a complete
// transport whose Attestation fell short, so the Host continues source-bound
// instead of asking again. The caller holds session.mu.
func (session *cognitionRefreshSession) consumeCapacityStop(owner volumeDeliveryOwner, current cognitionReceipt, eventID string) cognitionReceipt {
	receipt := receiptWithState(session.deliveredReceipt(current, eventID), cognitionStateUncertain, false)
	if session.compactionAttempt != nil && session.compactionAttempt.Owner == owner {
		session.compactionAttempt = nil
	}
	session.recordDeliveryAttempt(receipt)
	session.lastCapacityStop = &consumedCapacityStop{owner: owner, receipt: receipt}
	return receipt
}

func (session *cognitionRefreshSession) capacityStopMatches(owner volumeDeliveryOwner, current cognitionReceipt) bool {
	stop := session.lastCapacityStop
	return stop != nil && stop.owner == owner && receiptIdentityMatches(stop.receipt, current)
}

// noteDeliveryChain stamps a rendered response with its chain ID and the
// refresh reasons it answered, and keeps the compaction reload attempt in
// step. Only a fresh delivery of the complete scope opens an attempt, because
// the contract's compaction reload is the Whole-Index: a scoped read proves
// nothing about whether the whole fits, and an unattested small one must
// never lower the verdict. A later chunk advances the attempt; a proof half
// for its body closes it, since the Host then held every chunk.
// The caller holds session.mu.
func (session *cognitionRefreshSession) noteDeliveryChain(owner volumeDeliveryOwner, delivery *overviewRendered, bodySHA256 string, fresh, fullScope, transportAdvanced bool, reasons []string, estimatedTokens int) {
	chainID := session.deliveryChainID(owner, bodySHA256, fresh)
	delivery.Facts.ChainID = chainID
	delivery.Facts.RefreshReasons = append([]string(nil), reasons...)
	if delivery.Facts.DeliveryMode == overviewDeliveryAttestation {
		// A proof half for a body this process has not sent to its end
		// proves no transport, whichever half it is: an earlier delivery's
		// Attestation submitted after one Chunk of a reload must not close
		// the reload attempt, or the next compaction finds nothing to stop.
		if !delivery.Facts.ServerSent {
			return
		}
		// An incomplete confirmation alone proves no transport. Keep the
		// attempt open without changing the independent model-proof path.
		if delivery.Attestation.DeliveryIntegrity == deliveryIntegrityIncomplete && !delivery.Attestation.ReportProvided {
			return
		}
		provenComplete := delivery.Attestation.DeliveryIntegrity == deliveryIntegrityConfirmed ||
			delivery.Attestation.ModelAttestation == modelAttestationPass
		if fullScope && delivery.Attestation.DeliveryIntegrity == deliveryIntegrityConfirmed {
			session.clearCapacityVerdict(owner, estimatedTokens)
		}
		if attempt := session.compactionAttempt; fullScope && attempt != nil &&
			attempt.Owner == owner &&
			attempt.ScopeIdentity == delivery.Facts.IndexSHA256 &&
			attempt.ChainID == chainID {
			session.compactionAttempt = nil
			if provenComplete && !session.smallerThanCapacityVerdict(owner, estimatedTokens) {
				delete(session.faultExemptionsUsed, owner)
			}
		}
		return
	}
	if !delivery.Facts.ChunkKnown {
		return
	}
	if fresh {
		if fullScope {
			session.noteFreshDelivery(owner, chainID, overviewDeliveryPlan{
				ScopeIdentity: delivery.Facts.IndexSHA256, EstimatedTokens: estimatedTokens,
				ChunkCount: delivery.Facts.ChunkCount,
			}, delivery.Facts.ChunkIndex)
		}
		return
	}
	if transportAdvanced {
		session.noteChunkServed(owner, chainID, delivery.Facts.ChunkIndex)
	}
}

var deliveryChainSequence atomic.Uint64

// deliveryChainID names one delivery chain for the Ledger. A fresh complete
// delivery mints the ID; its continuations and proof calls inherit it by Host
// session and body identity so another session reading the same body cannot
// overwrite this session's chain ID. A continuation this session never started
// (a v1 cursor carried across a server restart) gets an ID of its own. The
// caller holds session.mu.
func (session *cognitionRefreshSession) deliveryChainID(owner volumeDeliveryOwner, bodySHA256 string, fresh bool) string {
	if session.chains == nil {
		session.chains = map[deliveryChainKey]string{}
	}
	key := deliveryChainKey{owner: owner, bodySHA256: bodySHA256}
	if !fresh {
		if id := session.chains[key]; id != "" {
			return id
		}
	}
	id := newDeliveryChainID()
	if _, exists := session.chains[key]; !exists {
		session.chainOrder = append(session.chainOrder, key)
	}
	session.chains[key] = id
	for len(session.chainOrder) > 64 {
		delete(session.chains, session.chainOrder[0])
		session.chainOrder = session.chainOrder[1:]
	}
	return id
}

func newDeliveryChainID() string {
	sequence := deliveryChainSequence.Add(1)
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return fmt.Sprintf("chain-%016x", sequence)
	}
	return fmt.Sprintf("chain-%s-%04x", hex.EncodeToString(random[:]), sequence&0xffff)
}

// capacityStopView is everything the stop response states.
type capacityStopView struct {
	Root, MCPServiceVersion, LayoutMode string
	RequestedScope, EffectiveScope      string
	Plan                                overviewDeliveryPlan
	Capacity                            *hostCapacityFacts
	GovernanceAligned                   bool
	Receipt                             cognitionReceipt
	CognitionStateV2                    bool
	FullScope                           bool
}

// renderOverviewCapacityStop renders the stop in the metadata form full and
// attestation responses use. It carries no body and no cognition level: the
// level vocabulary describes a delivered index, and none was delivered.
func renderOverviewCapacityStop(view capacityStopView) string {
	receiptJSON, _ := json.Marshal(view.Receipt)
	receiptLabel := "cognition_receipt"
	if view.Receipt.Version == 2 {
		receiptLabel = "cognition_receipt_v2"
	}
	var builder strings.Builder
	fmt.Fprintf(&builder,
		"AOCI Overview Metadata:\nrequest_mode: full\ndelivery_mode: %s\ncompleted: false\ncontinuation_required: false\nfull_text_included: false\nfallback_reason: %s\n"+
			"runtime_repository_root: %s\nmcp_service_version: %s\nlayout_mode: %s\nrequested_scope: %s\neffective_scope: %s\n"+
			"index_sha256: %s\nentry_count: %d\nestimated_tokens: %d\nbody_utf8_bytes: %d\nchunk_tokens: %d\nchunk_count: %d\n"+
			"capacity_failed_estimated_tokens: %d\ncapacity_interruptions: %d\ninterrupted_delivery_chain_id: %s\n"+
			"interrupted_chunks_served: %d\ninterrupted_chunk_count: %d\n"+
			"governance_aligned: %t\nrefresh_generation: %d\nrefresh_status: %s\ncognition_state: %s\nmodel_full_cognition_reliable: false\n"+
			"delivery_guidance: %s\n%s: %s\nnext_action: %s\n",
		machinecontract.OverviewDeliveryModeCapacityStop, machinecontract.OverviewFallbackHostContextCapacityExceeded,
		view.Root, view.MCPServiceVersion, view.LayoutMode, view.RequestedScope, view.EffectiveScope,
		view.Plan.ScopeIdentity, view.Plan.EntryCount, view.Plan.EstimatedTokens, view.Plan.BodyUTF8Bytes,
		view.Plan.ChunkTokens, view.Plan.ChunkCount,
		view.Capacity.FailedEstimatedTokens, view.Capacity.Interruptions, view.Capacity.InterruptedDeliveryChainID,
		view.Capacity.InterruptedChunksServed, view.Capacity.InterruptedChunkCount,
		view.GovernanceAligned, view.Receipt.RefreshGeneration, machinecontract.RefreshStatusNotRequired,
		view.Receipt.State, machinecontract.OverviewDeliveryGuidanceSourceBound,
		receiptLabel, receiptJSON,
		overviewMetadataLineValue(mcpMessage("overview.capacity_stop.next", view.Plan.EstimatedTokens, view.Capacity.FailedEstimatedTokens)),
	)
	if view.CognitionStateV2 {
		state := assessOverviewCognitionStateV2(
			false, view.FullScope, view.GovernanceAligned, true,
			overviewAttestationResult{
				DeliveryIntegrity: deliveryIntegrityIncomplete,
				ModelAttestation:  modelAttestationNotProvided,
			},
		)
		encoded, _ := json.Marshal(state)
		fmt.Fprintf(&builder, "cognition_state_v2: %s\n", encoded)
	}
	return builder.String()
}

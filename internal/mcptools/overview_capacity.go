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

	"github.com/modelcontextprotocol/go-sdk/mcp"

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

// capacityOwnerMax bounds the number of simultaneously tracked online
// Host-session capacity lifecycles. Closed MCP sessions are reclaimed on
// session exit (and synchronously reaped via Server.Sessions), while still-live
// online hosts holding active attempts or verdicts are never evicted by LRU;
// an overflow online host beyond this cap fails closed conservatively with
// capacity_stop instead of stripping loop protection from tracked hosts.
const capacityOwnerMax = 64

// hostCapacityState holds the complete compaction-reload and capacity-verdict
// lifecycle for one Host session (volumeDeliveryOwner). Keeping these fields
// per owner ensures two independent Host sessions sharing one MCP server never
// overwrite each other's attempts, verdicts, exemptions, pending compaction
// flags, or consumed capacity stops.
type hostCapacityState struct {
	compactionPending  bool
	compactionEvents   map[string]bool
	attempt            *compactionDeliveryAttempt
	verdict            *hostCapacityVerdict
	faultExemptionUsed bool
	lastCapacityStop   *consumedCapacityStop
}

func (owner volumeDeliveryOwner) isSessionOwner() bool {
	return owner.direct == "" && owner != (volumeDeliveryOwner{})
}

func (session *cognitionRefreshSession) watchOwnerSessionLocked(owner volumeDeliveryOwner) {
	if session == nil || !owner.isSessionOwner() || session.watchedOwners[owner] {
		return
	}
	ss := owner.session.Value()
	if ss == nil {
		return
	}
	if session.watchedOwners == nil {
		session.watchedOwners = map[volumeDeliveryOwner]bool{}
	}
	session.watchedOwners[owner] = true
	go func(ss *mcp.ServerSession, owner volumeDeliveryOwner) {
		_ = ss.Wait()
		session.releaseClosedOwner(owner)
	}(ss, owner)
}

func (session *cognitionRefreshSession) releaseClosedOwner(owner volumeDeliveryOwner) {
	if session == nil {
		return
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	session.deleteOwnerStateLocked(owner)
}

// reapClosedOwnersLocked synchronously drops state for any MCP ServerSession
// that has already disconnected or been garbage-collected so rapid
// connect-compress-close bursts never consume capacity slots needed by online
// hosts. The caller holds session.mu.
func (session *cognitionRefreshSession) reapClosedOwnersLocked() {
	if session == nil {
		return
	}
	var live map[*mcp.ServerSession]bool
	if session.server != nil {
		live = map[*mcp.ServerSession]bool{}
		for ss := range session.server.Sessions() {
			live[ss] = true
		}
	}
	var closed []volumeDeliveryOwner
	check := func(owner volumeDeliveryOwner) {
		if !owner.isSessionOwner() {
			return
		}
		ss := owner.session.Value()
		if ss == nil || (live != nil && !live[ss]) {
			closed = append(closed, owner)
		}
	}
	for owner := range session.capacityStates {
		check(owner)
	}
	for owner := range session.ownerReceipts {
		check(owner)
	}
	for owner := range session.watchedOwners {
		check(owner)
	}
	for _, owner := range closed {
		session.deleteOwnerStateLocked(owner)
	}
}

func (session *cognitionRefreshSession) deleteOwnerStateLocked(owner volumeDeliveryOwner) {
	delete(session.watchedOwners, owner)
	delete(session.capacityStates, owner)
	for i := 0; i < len(session.capacityOrder); {
		if session.capacityOrder[i] == owner {
			session.capacityOrder = append(session.capacityOrder[:i], session.capacityOrder[i+1:]...)
		} else {
			i++
		}
	}
	delete(session.ownerReceipts, owner)
	delete(session.deltaBases, owner)
	delete(session.probePasses, owner)
	for key, delivery := range session.currentDeliveries {
		if key.owner == owner {
			delete(session.deliveryEvidence, deliveryKey{owner: owner, body: delivery.body})
			delete(session.currentDeliveries, key)
		}
	}
	for i := 0; i < len(session.currentOrder); {
		if session.currentOrder[i].owner == owner {
			session.currentOrder = append(session.currentOrder[:i], session.currentOrder[i+1:]...)
		} else {
			i++
		}
	}
	for key := range session.chains {
		if key.owner == owner {
			delete(session.chains, key)
		}
	}
	for i := 0; i < len(session.chainOrder); {
		if session.chainOrder[i].owner == owner {
			session.chainOrder = append(session.chainOrder[:i], session.chainOrder[i+1:]...)
		} else {
			i++
		}
	}
	for key := range session.compactionEvents {
		if key.owner == owner {
			delete(session.compactionEvents, key)
		}
	}
}

func (session *cognitionRefreshSession) ownerCapacityState(owner volumeDeliveryOwner, create bool) *hostCapacityState {
	if session == nil {
		return nil
	}
	if st := session.capacityStates[owner]; st != nil {
		session.touchCapacityOwner(owner)
		return st
	}
	if !create {
		return nil
	}
	session.reapClosedOwnersLocked()
	if st := session.capacityStates[owner]; st != nil {
		session.touchCapacityOwner(owner)
		return st
	}
	if len(session.capacityStates) >= capacityOwnerMax {
		// Never evict live online hosts holding active capacity state: refuse to
		// allocate a new slot so callers fail closed conservatively instead of
		// breaking loop termination for tracked hosts.
		return nil
	}
	if session.capacityStates == nil {
		session.capacityStates = map[volumeDeliveryOwner]*hostCapacityState{}
	}
	st := &hostCapacityState{}
	session.capacityStates[owner] = st
	session.capacityOrder = append(session.capacityOrder, owner)
	session.watchOwnerSessionLocked(owner)
	return st
}

func (session *cognitionRefreshSession) capacityTrackingAtLimit(owner volumeDeliveryOwner) bool {
	if session == nil {
		return false
	}
	session.reapClosedOwnersLocked()
	return session.capacityStates[owner] == nil && len(session.capacityStates) >= capacityOwnerMax
}

func (session *cognitionRefreshSession) recordOverflowCapacityStopLocked(owner volumeDeliveryOwner, receipt cognitionReceipt) {
	if session == nil {
		return
	}
	if session.ownerReceipts == nil {
		session.ownerReceipts = map[volumeDeliveryOwner]ownerReceiptState{}
	}
	entry := session.ownerReceipts[owner]
	copied := receipt
	entry.overflowStop = &copied
	session.ownerReceipts[owner] = entry
	session.watchOwnerSessionLocked(owner)
}

func (session *cognitionRefreshSession) clearOverflowCapacityStopLocked(owner volumeDeliveryOwner) {
	if session == nil {
		return
	}
	entry, ok := session.ownerReceipts[owner]
	if !ok || entry.overflowStop == nil {
		return
	}
	entry.overflowStop = nil
	if !entry.hasReceipt {
		delete(session.ownerReceipts, owner)
		return
	}
	session.ownerReceipts[owner] = entry
}

func (session *cognitionRefreshSession) capacityStopReceiptLocked(owner volumeDeliveryOwner) (cognitionReceipt, bool) {
	if session == nil {
		return cognitionReceipt{}, false
	}
	if st := session.ownerCapacityState(owner, false); st != nil && st.lastCapacityStop != nil {
		return st.lastCapacityStop.receipt, true
	}
	if entry, ok := session.ownerReceipts[owner]; ok && entry.overflowStop != nil {
		return *entry.overflowStop, true
	}
	return cognitionReceipt{}, false
}

func (session *cognitionRefreshSession) touchCapacityOwner(owner volumeDeliveryOwner) {
	n := len(session.capacityOrder)
	if n > 0 && session.capacityOrder[n-1] == owner {
		return
	}
	for i, existing := range session.capacityOrder {
		if existing == owner {
			session.capacityOrder = append(session.capacityOrder[:i], session.capacityOrder[i+1:]...)
			session.capacityOrder = append(session.capacityOrder, owner)
			return
		}
	}
	session.capacityOrder = append(session.capacityOrder, owner)
}

func (session *cognitionRefreshSession) pruneOwnerCapacityState(owner volumeDeliveryOwner) {
	st := session.capacityStates[owner]
	if st == nil {
		return
	}
	if st.compactionPending || len(st.compactionEvents) > 0 || st.attempt != nil ||
		st.verdict != nil || st.faultExemptionUsed || st.lastCapacityStop != nil {
		return
	}
	delete(session.capacityStates, owner)
	for i, existing := range session.capacityOrder {
		if existing == owner {
			session.capacityOrder = append(session.capacityOrder[:i], session.capacityOrder[i+1:]...)
			return
		}
	}
}

func (session *cognitionRefreshSession) capacityFor(owner volumeDeliveryOwner) *hostCapacityVerdict {
	if st := session.capacityStates[owner]; st != nil {
		return st.verdict
	}
	return nil
}

func (session *cognitionRefreshSession) compactionAttemptFor(owner volumeDeliveryOwner) *compactionDeliveryAttempt {
	if st := session.capacityStates[owner]; st != nil {
		return st.attempt
	}
	return nil
}

func (session *cognitionRefreshSession) anyCapacityVerdict() *hostCapacityVerdict {
	for i := len(session.capacityOrder) - 1; i >= 0; i-- {
		if st := session.capacityStates[session.capacityOrder[i]]; st != nil && st.verdict != nil {
			return st.verdict
		}
	}
	return nil
}

func (session *cognitionRefreshSession) anyCompactionAttempt() *compactionDeliveryAttempt {
	for i := len(session.capacityOrder) - 1; i >= 0; i-- {
		if st := session.capacityStates[session.capacityOrder[i]]; st != nil && st.attempt != nil {
			return st.attempt
		}
	}
	return nil
}

func (session *cognitionRefreshSession) newCompactionEvent(owner volumeDeliveryOwner, reasons []string, eventID string) bool {
	return eventID != "" && containsString(reasons, machinecontract.RefreshReasonContextCompaction) &&
		!session.compactionEvents[compactionEventKey{owner, eventID}]
}

func (session *cognitionRefreshSession) rememberCompactionEvent(owner volumeDeliveryOwner, eventID string) {
	if eventID == "" {
		return
	}
	if session.compactionEvents == nil {
		session.compactionEvents = map[compactionEventKey]bool{}
	}
	key := compactionEventKey{owner, eventID}
	if session.compactionEvents[key] {
		return
	}
	for len(session.compactionEventOrder) >= 256 {
		oldest := session.compactionEventOrder[0]
		session.compactionEventOrder = session.compactionEventOrder[1:]
		delete(session.compactionEvents, oldest)
	}
	session.compactionEvents[key] = true
	session.compactionEventOrder = append(session.compactionEventOrder, key)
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
	// CompactionReloadReason distinguishes why CompactionReload is
	// capacity_stop: host_context_capacity_exceeded (this Host session proved
	// unable to hold the scope) vs server_capacity_tracking_saturated (the
	// server's concurrent online Host tracking table is full; not evidence
	// about this Host's context size). Omitted when deliver.
	CompactionReloadReason string `json:"compaction_reload_reason,omitempty"`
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
	st := session.ownerCapacityState(owner, false)
	if st == nil || st.attempt == nil || !session.newCompactionEvent(owner, hostReasons, eventID) {
		return nil
	}
	attempt := st.attempt
	if attempt.NonCapacityFault != "" && !st.faultExemptionUsed {
		st.faultExemptionUsed = true
		st.attempt = nil
		return &hostCapacityInterruption{
			ChainID: attempt.ChainID, EstimatedTokens: attempt.EstimatedTokens,
			ChunksServed: attempt.ChunksServed, ChunkCount: attempt.ChunkCount,
			EventID: eventID, Result: attempt.NonCapacityFault,
		}
	}
	var prev *hostCapacityVerdict
	failedTokens := attempt.EstimatedTokens
	interruptions := 1
	if existing := st.verdict; existing != nil {
		copied := *existing
		prev = &copied
		if existing.FailedEstimatedTokens > 0 && existing.FailedEstimatedTokens < failedTokens {
			failedTokens = existing.FailedEstimatedTokens
		}
		interruptions = existing.Interruptions + 1
	}
	st.verdict = &hostCapacityVerdict{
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
	st.attempt = nil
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
	} else if st := session.ownerCapacityState(owner, false); st != nil && st.attempt != nil && chainID != "" && st.attempt.ChainID == chainID {
		chunkIndex = st.attempt.ChunksServed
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
	st := session.ownerCapacityState(owner, false)
	if st == nil || st.attempt == nil {
		return
	}
	if st.attempt.NonCapacityFault == "" {
		st.attempt.NonCapacityFault = fault
	}
}

// compactionPending reports whether any Host session has a declared
// context_compaction refresh still waiting for delivery.
func (session *cognitionRefreshSession) compactionPending() bool {
	if session.pendingReasons[machinecontract.RefreshReasonContextCompaction] {
		return true
	}
	for _, st := range session.capacityStates {
		if st != nil && st.compactionPending {
			return true
		}
	}
	return false
}

// compactionPendingFor reports whether a declared context_compaction refresh
// for owner is still waiting for its delivery. The caller holds session.mu.
func (session *cognitionRefreshSession) compactionPendingFor(owner volumeDeliveryOwner) bool {
	if st := session.ownerCapacityState(owner, false); st != nil && st.compactionPending {
		return true
	}
	return owner == (volumeDeliveryOwner{}) && session.pendingReasons[machinecontract.RefreshReasonContextCompaction]
}

func (session *cognitionRefreshSession) canFinishCompaction(owner volumeDeliveryOwner, fullScope bool) bool {
	return !session.compactionPendingFor(owner) || fullScope
}

// noteFreshDelivery records the delivery chain a fresh complete request just
// started. Under a pending compaction refresh, or while the same Host session
// still has an open compaction reload attempt (for example, an attempt kept
// armed after in-order continuation retracted a false shared-session
// interruption), a fresh full-scope delivery opens or takes over that attempt
// so later progress, interruptions, and proofs bind to the live chain.
// The caller holds session.mu.
func (session *cognitionRefreshSession) noteFreshDelivery(owner volumeDeliveryOwner, chainID string, plan overviewDeliveryPlan, chunkIndex int) {
	st := session.ownerCapacityState(owner, false)
	openForOwner := st != nil && st.attempt != nil
	if !session.compactionPendingFor(owner) && !openForOwner {
		return
	}
	st = session.ownerCapacityState(owner, true)
	if st == nil {
		return
	}
	st.attempt = &compactionDeliveryAttempt{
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
	st := session.ownerCapacityState(owner, false)
	if st == nil {
		return
	}
	if attempt := st.attempt; attempt != nil && attempt.ChainID == chainID && chunkIndex > attempt.ChunksServed {
		attempt.ChunksServed = chunkIndex
		attempt.NonCapacityFault = ""
		return
	}
	if verdict := st.verdict; verdict != nil &&
		verdict.InterruptedChainID != "" && verdict.InterruptedChainID == chainID &&
		chunkIndex > verdict.InterruptedChunks {
		restored := verdict.interruptedAttempt
		st.verdict = verdict.previous
		if restored.ChainID != "" {
			restored.ChunksServed = chunkIndex
			restored.NonCapacityFault = ""
			st.attempt = &restored
		}
		session.pruneOwnerCapacityState(owner)
	}
}

// capacityStopApplies decides the stop for a fresh complete request: a
// compaction refresh is pending and the verdict covers a scope this large.
// The caller holds session.mu.
func (session *cognitionRefreshSession) capacityStopApplies(owner volumeDeliveryOwner, estimatedTokens int) bool {
	session.reapClosedOwnersLocked()
	st := session.ownerCapacityState(owner, false)
	return st != nil && st.verdict != nil && session.compactionPendingFor(owner) &&
		estimatedTokens >= st.verdict.FailedEstimatedTokens
}

// capacityFacts reports the verdict and what a compaction reload of a scope
// this large would get. The caller holds session.mu.
func (session *cognitionRefreshSession) capacityFacts(owner volumeDeliveryOwner, estimatedTokens int) *hostCapacityFacts {
	session.reapClosedOwnersLocked()
	facts := &hostCapacityFacts{CompactionReload: machinecontract.OverviewCompactionReloadDeliver}
	st := session.ownerCapacityState(owner, false)
	if st == nil || st.verdict == nil {
		if session.capacityTrackingAtLimit(owner) {
			facts.CompactionReload = machinecontract.OverviewCompactionReloadCapacityStop
			facts.CompactionReloadReason = machinecontract.OverviewFallbackCapacityTrackingSaturated
		}
		return facts
	}
	verdict := st.verdict
	facts.Verdict = true
	facts.FailedEstimatedTokens = verdict.FailedEstimatedTokens
	facts.Interruptions = verdict.Interruptions
	facts.InterruptedDeliveryChainID = verdict.InterruptedChainID
	facts.InterruptedChunksServed = verdict.InterruptedChunks
	facts.InterruptedChunkCount = verdict.InterruptedChunkCount
	if estimatedTokens >= verdict.FailedEstimatedTokens {
		facts.CompactionReload = machinecontract.OverviewCompactionReloadCapacityStop
		facts.CompactionReloadReason = machinecontract.OverviewFallbackHostContextCapacityExceeded
	}
	return facts
}

func (session *cognitionRefreshSession) smallerThanCapacityVerdict(owner volumeDeliveryOwner, estimatedTokens int) bool {
	st := session.ownerCapacityState(owner, false)
	return st != nil && st.verdict != nil && estimatedTokens < st.verdict.FailedEstimatedTokens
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
	st := session.ownerCapacityState(owner, false)
	if st == nil {
		return
	}
	if st.verdict != nil {
		if estimatedTokens < st.verdict.FailedEstimatedTokens {
			return
		}
		st.verdict = nil
	}
	st.faultExemptionUsed = false
	session.pruneOwnerCapacityState(owner)
}

// consumeCapacityStop answers the pending compaction refresh with the stop:
// the generation advances with an uncertain receipt, exactly like a complete
// transport whose Attestation fell short, so the Host continues source-bound
// instead of asking again. The caller holds session.mu.
func (session *cognitionRefreshSession) consumeCapacityStop(owner volumeDeliveryOwner, current cognitionReceipt, eventID string) cognitionReceipt {
	receipt := receiptWithState(session.deliveredReceiptFor(owner, current, eventID), cognitionStateUncertain, false)
	session.clearOwnerPendingCompaction(owner)
	session.consumeEvent(eventID)
	if st := session.ownerCapacityState(owner, true); st != nil {
		st.attempt = nil
		st.lastCapacityStop = &consumedCapacityStop{owner: owner, receipt: receipt}
		session.clearOverflowCapacityStopLocked(owner)
	} else {
		session.recordOverflowCapacityStopLocked(owner, receipt)
	}
	session.recordDeliveryAttemptFor(owner, receipt)
	return receipt
}

func (session *cognitionRefreshSession) capacityStopMatches(owner volumeDeliveryOwner, current cognitionReceipt) bool {
	stopReceipt, ok := session.capacityStopReceiptLocked(owner)
	return ok && receiptIdentityMatches(stopReceipt, current)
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
		if st := session.ownerCapacityState(owner, false); fullScope && st != nil && st.attempt != nil &&
			st.attempt.ScopeIdentity == delivery.Facts.IndexSHA256 &&
			st.attempt.ChainID == chainID {
			st.attempt = nil
			if provenComplete && !session.smallerThanCapacityVerdict(owner, estimatedTokens) {
				st.faultExemptionUsed = false
			}
			session.pruneOwnerCapacityState(owner)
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
	session.watchOwnerSessionLocked(owner)
	if len(session.chainOrder) > 64 {
		session.reapClosedOwnersLocked()
	}
	// Never evict a chain ID referenced by a live host's open compaction
	// attempt or capacity blame; evict the oldest unpinned chain instead.
	for len(session.chainOrder) > 64 {
		evictIdx := -1
		for idx, candidate := range session.chainOrder {
			chainID := session.chains[candidate]
			if !session.isChainPinnedLocked(candidate.owner, chainID) {
				evictIdx = idx
				break
			}
		}
		if evictIdx < 0 {
			break
		}
		delete(session.chains, session.chainOrder[evictIdx])
		session.chainOrder = append(session.chainOrder[:evictIdx], session.chainOrder[evictIdx+1:]...)
	}
	return id
}

func (session *cognitionRefreshSession) isChainPinnedLocked(owner volumeDeliveryOwner, chainID string) bool {
	if chainID == "" || session.capacityStates == nil {
		return false
	}
	st := session.capacityStates[owner]
	if st == nil {
		return false
	}
	if st.attempt != nil && st.attempt.ChainID == chainID {
		return true
	}
	return st.verdict != nil && st.verdict.InterruptedChainID == chainID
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
	capacity := view.Capacity
	if capacity == nil {
		capacity = &hostCapacityFacts{}
	}
	fallbackReason := machinecontract.OverviewFallbackHostContextCapacityExceeded
	nextAction := mcpMessage("overview.capacity_stop.next", view.Plan.EstimatedTokens, capacity.FailedEstimatedTokens)
	if capacity.CompactionReloadReason == machinecontract.OverviewFallbackCapacityTrackingSaturated {
		fallbackReason = machinecontract.OverviewFallbackCapacityTrackingSaturated
		nextAction = mcpMessage("overview.capacity_stop.tracking_saturated.next", capacityOwnerMax, view.Plan.EstimatedTokens)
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
		machinecontract.OverviewDeliveryModeCapacityStop, fallbackReason,
		view.Root, view.MCPServiceVersion, view.LayoutMode, view.RequestedScope, view.EffectiveScope,
		view.Plan.ScopeIdentity, view.Plan.EntryCount, view.Plan.EstimatedTokens, view.Plan.BodyUTF8Bytes,
		view.Plan.ChunkTokens, view.Plan.ChunkCount,
		capacity.FailedEstimatedTokens, capacity.Interruptions, capacity.InterruptedDeliveryChainID,
		capacity.InterruptedChunksServed, capacity.InterruptedChunkCount,
		view.GovernanceAligned, view.Receipt.RefreshGeneration, machinecontract.RefreshStatusNotRequired,
		view.Receipt.State, machinecontract.OverviewDeliveryGuidanceSourceBound,
		receiptLabel, receiptJSON,
		overviewMetadataLineValue(nextAction),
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

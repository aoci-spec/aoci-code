package mcptools

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

const (
	overviewDeliveryV2IDBytes  = 8  // 64-bit random delivery ID (16 hex chars)
	overviewDeliveryV2MACBytes = 16 // 128-bit truncated HMAC-SHA256 (32 hex chars)
	overviewDeliveryV2Parts    = 4  // v2:<delivery_id>:<next_ordinal>:<mac>
)

// The store belongs to one MCP server, not a repository-global cache. Each
// delivery owns immutable bytes/guards and private split-proof evidence. Chunk
// position is encoded and authenticated in a token, never a mutable counter.
type volumeDeliveryStore struct {
	mu                 sync.Mutex
	entries            map[string]*volumeDelivery
	bytes              int
	now                func() time.Time
	maxCount, maxBytes int
}

// Weak object identity prevents address reuse without retaining closed SDK
// sessions or their transport buffers. Equality survives referent reclamation.
// Direct callers use a separate label namespace only for in-process tests.
type volumeDeliveryOwner struct {
	session weak.Pointer[mcp.ServerSession]
	direct  string
}

type volumeDelivery struct {
	id                 string
	owner              volumeDeliveryOwner
	secret             [32]byte
	ctx                overviewRenderContext
	guard              *overviewSourceGuard
	semantic           semanticChangeFacts
	governanceIdentity string
	tokens, bytes      int
	proofBytes         int // protected by store.mu; high-water retained proof accounting
	created, touched   time.Time
	complete           bool // protected by store.mu; no chunk position is retained
}

func newVolumeDeliveryStore() *volumeDeliveryStore {
	return &volumeDeliveryStore{entries: map[string]*volumeDelivery{}, now: time.Now, maxCount: machinecontract.OverviewDeliverySessionMaxCount, maxBytes: machinecontract.OverviewDeliverySessionMaxBytes}
}

func (store *volumeDeliveryStore) prune(now time.Time) {
	for id, entry := range store.entries {
		if now.Sub(entry.touched).Milliseconds() > machinecontract.OverviewDeliverySessionIdleMillis || now.Sub(entry.created).Milliseconds() > machinecontract.OverviewDeliverySessionLifetimeMillis {
			delete(store.entries, id)
			store.bytes -= entry.bytes
		}
	}
}

func (store *volumeDeliveryStore) put(entry *volumeDelivery) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.now()
	store.prune(now)
	if entry.bytes > store.maxBytes || store.maxCount < 1 {
		return fmt.Errorf("overview_session_capacity_exceeded")
	}
	for len(store.entries) >= store.maxCount || store.bytes+entry.bytes > store.maxBytes {
		var oldest *volumeDelivery
		for _, candidate := range store.entries {
			if oldest == nil || candidate.touched.Before(oldest.touched) {
				oldest = candidate
			}
		}
		delete(store.entries, oldest.id)
		store.bytes -= oldest.bytes
	}
	for _, exists := store.entries[entry.id]; exists; _, exists = store.entries[entry.id] {
		nonce := make([]byte, overviewDeliveryV2IDBytes)
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		entry.id = hex.EncodeToString(nonce)
		entry.ctx.DeliveryID = entry.id
	}
	entry.created, entry.touched = now, now
	store.entries[entry.id] = entry
	store.bytes += entry.bytes
	return nil
}

func (store *volumeDeliveryStore) lookup(id string, owner volumeDeliveryOwner) *volumeDelivery {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.now()
	store.prune(now)
	entry := store.entries[id]
	if entry == nil || entry.owner != owner {
		return nil
	}
	entry.touched = now
	return entry
}

func (store *volumeDeliveryStore) proof(owner volumeDeliveryOwner, identity, bodyHash string) *volumeDelivery {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := store.now()
	store.prune(now)
	var latest *volumeDelivery
	for _, entry := range store.entries {
		if entry.owner != owner || entry.ctx.ScopeIdentity != identity || !entry.complete {
			continue
		}
		if bodyHash != "" && entry.ctx.Prepared.body.Receipt.BodySHA256 != bodyHash {
			continue
		}
		if latest == nil || entry.created.After(latest.created) {
			latest = entry
		}
	}
	if latest != nil {
		latest.touched = now
	}
	return latest
}

func (store *volumeDeliveryStore) completed(entry *volumeDelivery) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.entries[entry.id] == entry {
		entry.complete = true
	}
}

// Proof halves are retained too. Reserve their conservative high-water cost
// before merge; replacement never reduces the budget while requests may hold
// the prior report. In-flight request arguments are transient, not store state.
// proofFits reports, without reserving or evicting anything, whether the
// store could retain that proof for the delivery.
func (store *volumeDeliveryStore) proofFits(entry *volumeDelivery, report *overviewModelAttestation) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.prune(store.now())
	if store.entries[entry.id] != entry {
		return false
	}
	if report == nil {
		return true
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return false
	}
	cost := 8*len(encoded) + 4096
	return cost <= entry.proofBytes || entry.bytes+cost-entry.proofBytes <= store.maxBytes
}

func (store *volumeDeliveryStore) reserveProof(entry *volumeDelivery, report *overviewModelAttestation) error {
	if report == nil {
		return nil
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return err
	}
	cost := 8*len(encoded) + 4096
	store.mu.Lock()
	defer store.mu.Unlock()
	store.prune(store.now())
	if store.entries[entry.id] != entry {
		return fmt.Errorf("overview_session_unavailable_restart_required")
	}
	if cost <= entry.proofBytes {
		return nil
	}
	delta := cost - entry.proofBytes
	if entry.bytes+delta > store.maxBytes {
		return fmt.Errorf("overview_session_capacity_exceeded")
	}
	for store.bytes+delta > store.maxBytes {
		var oldest *volumeDelivery
		for _, candidate := range store.entries {
			if candidate != entry && (oldest == nil || candidate.touched.Before(oldest.touched)) {
				oldest = candidate
			}
		}
		delete(store.entries, oldest.id)
		store.bytes -= oldest.bytes
	}
	entry.proofBytes = cost
	entry.bytes += delta
	store.bytes += delta
	return nil
}

func (store *volumeDeliveryStore) remove(entry *volumeDelivery) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.entries[entry.id] == entry {
		delete(store.entries, entry.id)
		store.bytes -= entry.bytes
	}
}

// supersede drops every delivery of one Host session for one requested scope
// but the one that replaces them, whatever index identity they carried: a
// fresh request for that scope that is answered with a body replaces them
// all. keep is nil when the replacement is served the live way.
func (store *volumeDeliveryStore) supersede(owner volumeDeliveryOwner, requestedScope string, keep *volumeDelivery) {
	store.mu.Lock()
	defer store.mu.Unlock()
	for id, entry := range store.entries {
		if entry != keep && entry.owner == owner && entry.ctx.RequestedScope == requestedScope {
			delete(store.entries, id)
			store.bytes -= entry.bytes
		}
	}
}

// holds reports whether the store still keeps that delivery: one superseded,
// evicted, or expired while a request for it waited is gone.
func (store *volumeDeliveryStore) holds(entry *volumeDelivery) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.prune(store.now())
	return store.entries[entry.id] == entry
}

// retainFullOverview accounts for the prepared frame and its replay data.
// Detach parsed strings so a short field cannot keep an entire input Volume
// alive behind its byte charge.
func retainFullOverview(ctx *overviewRenderContext) int64 {
	prepared := *ctx.Prepared
	ctx.Prepared = &prepared

	// Allow for fixed session state, allocator slack on strings, and the
	// backing capacity of chunk and section slices. Proofs are charged later.
	cost := int64(64<<10) + 2*int64(len(prepared.body.Text)) + 128*int64(cap(prepared.spans))
	for _, span := range prepared.spans {
		cost += 64 * int64(cap(span.SectionOrdinals))
		for _, section := range span.SectionOrdinals {
			cost += 2 * int64(len(section.Section))
		}
	}
	for _, obj := range ctx.Anchor.Objects {
		cost += 2 * int64(len(obj.Identity)+len(obj.LineSHA256))
	}

	// The challenge map and the ordered sequence both retain targets.
	retain := func(target overviewChallengeTarget) overviewChallengeTarget {
		target.ObjectIdentity = strings.Clone(target.ObjectIdentity)
		target.Tag = strings.Clone(target.Tag)
		target.CoreF = strings.Clone(target.CoreF)
		cost += 256 + 2*int64(len(target.ObjectIdentity)+len(target.Tag)+len(target.CoreF))
		return target
	}
	sequence := make([]overviewChallengeTarget, len(ctx.Sequence))
	for i, target := range ctx.Sequence {
		sequence[i] = retain(target)
	}
	ctx.Sequence = sequence
	targets := make(map[int]overviewChallengeTarget, len(prepared.challenge.Targets))
	for ordinal, target := range prepared.challenge.Targets {
		targets[ordinal] = retain(target)
	}
	prepared.challenge.Targets = targets
	return cost
}

func newVolumeDelivery(owner volumeDeliveryOwner, ctx overviewRenderContext, guard *overviewSourceGuard, semantic semanticChangeFacts, identity string, tokens int) (*volumeDelivery, error) {
	nonce := make([]byte, overviewDeliveryV2IDBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	// Prepared full deliveries render from the immutable frame. Drop the
	// unframed copy before retaining and charging it, keeping ContentBytes
	// for the receipt. Delta retention and fallback stay unchanged.
	if ctx.Delta == nil {
		ctx.Content = ""
	}
	entry := &volumeDelivery{id: hex.EncodeToString(nonce), owner: owner, ctx: ctx, guard: guard, semantic: semantic, governanceIdentity: identity, tokens: tokens}
	if _, err := rand.Read(entry.secret[:]); err != nil {
		return nil, err
	}
	var cost int64
	if ctx.Delta == nil && ctx.EffectiveScope == cognition.ScopeAll && ctx.Anchor != nil && len(ctx.Sequence) == ctx.EntryCount {
		cost = retainFullOverview(&entry.ctx)
	} else {
		// Scoped and delta deliveries keep their original retention estimate.
		cost = 8*int64(len(ctx.Content)) + 8*int64(len(ctx.Prepared.body.Text)) + 2048*int64(ctx.EntryCount)
	}
	for path := range guard.sources {
		cost += 512 + 4*int64(len(path))
	}
	for path := range guard.metadata {
		cost += 256 + 4*int64(len(path))
	}
	if ctx.Anchor != nil {
		cost += 192 * int64(len(ctx.Anchor.Objects))
	}
	// Preserve the over-budget decision on conversion to int on 32-bit hosts.
	entry.bytes = int(min(cost, machinecontract.OverviewDeliverySessionMaxBytes+1))
	entry.ctx.Session = newCognitionRefreshSession()
	entry.ctx.DeliveryID = entry.id
	return entry, nil
}

func (entry *volumeDelivery) cursor(legacy string) (string, error) {
	parts := strings.Split(legacy, ":")
	if len(parts) != 4 || parts[2] == "" {
		return "", fmt.Errorf("overview_session_cursor_invalid")
	}
	return entry.cursorForOrdinal(parts[2]), nil
}

func (entry *volumeDelivery) cursorForOrdinal(nextOrdinal string) string {
	prefix := machinecontract.OverviewDeliverySessionPrefix + ":" + entry.id + ":" + nextOrdinal
	mac := hmac.New(sha256.New, entry.secret[:])
	_, _ = mac.Write([]byte(prefix))
	return prefix + ":" + hex.EncodeToString(mac.Sum(nil)[:overviewDeliveryV2MACBytes])
}

func (entry *volumeDelivery) decode(cursor string) (string, error) {
	if len(cursor) > machinecontract.OverviewDeliveryCursorMaxBytes {
		return "", fmt.Errorf("overview_cursor_invalid")
	}
	parts := strings.Split(cursor, ":")
	if len(parts) != overviewDeliveryV2Parts || parts[0] != machinecontract.OverviewDeliverySessionPrefix || parts[1] != entry.id {
		return "", fmt.Errorf("overview_cursor_invalid")
	}
	if !isLowerHex(parts[3], 2*overviewDeliveryV2MACBytes) {
		return "", fmt.Errorf("overview_cursor_invalid")
	}
	signature, err := hex.DecodeString(parts[3])
	if err != nil {
		return "", fmt.Errorf("overview_cursor_invalid")
	}
	mac := hmac.New(sha256.New, entry.secret[:])
	_, _ = mac.Write([]byte(strings.Join(parts[:3], ":")))
	if !hmac.Equal(signature, mac.Sum(nil)[:overviewDeliveryV2MACBytes]) {
		return "", fmt.Errorf("overview_cursor_chain_mismatch")
	}
	nextOrdinal, err := strconv.Atoi(parts[2])
	if err != nil || nextOrdinal < 1 || strconv.Itoa(nextOrdinal) != parts[2] {
		return "", fmt.Errorf("overview_cursor_invalid")
	}
	legacy, err := entry.reconstructLegacyCursor(nextOrdinal)
	if err != nil {
		return "", err
	}
	if _, _, err := decodeOverviewCursor(legacy, entry.ctx.ScopeIdentity, entry.tokens); err != nil {
		return "", err
	}
	return legacy, nil
}

func (entry *volumeDelivery) reconstructLegacyCursor(nextOrdinal int) (string, error) {
	if entry.ctx.Prepared == nil {
		return "", fmt.Errorf("overview_session_unavailable_restart_required")
	}
	chunkIndex := -1
	for idx, span := range entry.ctx.Prepared.spans {
		if span.FirstOrdinal == nextOrdinal {
			chunkIndex = idx
			break
		}
	}
	if chunkIndex <= 0 {
		return "", fmt.Errorf("overview_cursor_out_of_order")
	}
	priorSpan := entry.ctx.Prepared.spans[chunkIndex-1]
	digest := sha256.Sum256([]byte(entry.ctx.Prepared.body.Text[priorSpan.Start:priorSpan.End]))
	return encodeOverviewCursor(entry.ctx.ScopeIdentity, entry.tokens, nextOrdinal, hex.EncodeToString(digest[:])), nil
}

func rewriteVolumeCursor(delivery *overviewRendered, entry *volumeDelivery) error {
	if !chunkedDeliveryMode(delivery.Facts.DeliveryMode) {
		return nil
	}
	prefix, body, ok := strings.Cut(delivery.Output, "\n"+overviewChunkBodyMarker+"\n")
	if !ok {
		return fmt.Errorf("overview_session_frame_invalid")
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(prefix), &metadata); err != nil {
		return err
	}
	if next, ok := metadata["next_cursor"].(string); ok && next != "" {
		compact, err := entry.cursor(next)
		if err != nil {
			return err
		}
		metadata["next_cursor"] = compact
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	delivery.Output = string(encoded) + "\n" + overviewChunkBodyMarker + "\n" + body
	delivery.Facts.OutputBytes = len(delivery.Output)
	return nil
}

type overviewWork struct {
	GovernanceEvals int `json:"governance_evals"`
	BodyBuilds      int `json:"body_builds"`
}

func overviewWorkResult(delivery overviewRendered, work overviewWork) *mcp.CallToolResult {
	result := textResult(delivery.Output)
	result.SetMeta(map[string]any{"aoci_work": work})
	return result
}

func volumeOwner(request *mcp.CallToolRequest) volumeDeliveryOwner {
	if request == nil || request.Session == nil {
		return volumeDeliveryOwner{direct: "direct"}
	}
	return volumeDeliveryOwner{session: weak.Make(request.Session)}
}

func deliveryCompleted(delivery overviewRendered, entry *volumeDelivery) bool {
	if delivery.Facts.DeliveryMode == overviewDeliveryFull || delivery.Facts.DeliveryMode == overviewDeliveryDelta {
		return true
	}
	if !chunkedDeliveryMode(delivery.Facts.DeliveryMode) {
		return false
	}
	return strings.HasSuffix(delivery.Output, entry.ctx.Prepared.body.Receipt.EndMarker+"\n")
}

// The token is bound to both the immutable snapshot and its Host session.
// Postflight repeats the cheap input guard, never the full policy evaluation.
// A nil result means the store could not retain the proof this call carries:
// the delivery is dropped and the caller serves the request the live way.
//
// From scoring to recording, the request holds the Host session's lock: a
// proof is judged against the delivery that is current and its result is
// recorded while that is still the case, so no fresh request can replace the
// delivery between the two. A request that waited for the lock while its
// delivery was replaced finds it gone and asks for a restart.
func serveVolumeDelivery(root string, input overviewIn, loaded *cognitionRepoCtx, refresh *cognitionRefreshSession, entry *volumeDelivery, start time.Time) *mcp.CallToolResult {
	if kind, err := entry.guard.validateKind(root, loaded); err != nil {
		refresh.deliveries.remove(entry)
		if input.Cursor != "" {
			chainID, chunkIdx, chunkCnt := refresh.noteContinuationRejection(entry.owner, entry, "overview_snapshot_changed")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, entry.ctx.ScopeIdentity, chainID, chunkIdx, chunkCnt, "overview_snapshot_changed", kind)
		}
		return overviewSnapshotFailure()
	}
	hostReasons, eventID, fail := normalizeRefreshInput(input)
	if fail != nil {
		return failResult(fail)
	}
	refresh.mu.Lock()
	defer refresh.mu.Unlock()
	if !refresh.deliveries.holds(entry) {
		if input.Cursor != "" {
			refresh.noteContinuationRejectionLocked(entry.owner, nil, "overview_session_unavailable_restart_required")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, entry.ctx.ScopeIdentity, "", 0, 0, "overview_session_unavailable_restart_required", "")
		}
		return errResult(errBadArgs, "overview_session_unavailable_restart_required", "")
	}
	ctx := entry.ctx
	if !refresh.deliveries.proofFits(entry, input.ModelAttestation) {
		// The live path takes over, with the halves this delivery already
		// accepted: they move to the Host session's own memory.
		for key, evidence := range entry.ctx.Session.deliveryEvidence {
			kept := *evidence
			refresh.deliveryEvidence[key] = &kept
		}
		refresh.deliveries.remove(entry)
		return nil
	}
	ctx.Assessment = refresh.evaluateOverview(input, ctx.Receipt, entry.semantic, hostReasons, eventID, entry.owner)
	delivery, err := renderOverviewDelivery(ctx, input, entry.tokens)
	if err != nil {
		if input.Cursor != "" {
			chainID, chunkIdx, chunkCnt := refresh.noteContinuationRejectionLocked(entry.owner, entry, err.Error())
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, entry.ctx.ScopeIdentity, chainID, chunkIdx, chunkCnt, err.Error(), "")
		}
		return errResult(errBadArgs, err.Error(), "")
	}
	if overviewRenderedHook != nil {
		overviewRenderedHook()
	}
	if kind, err := entry.guard.validateKind(root, loaded); err != nil {
		refresh.deliveries.remove(entry)
		if input.Cursor != "" {
			chainID, chunkIdx, chunkCnt := refresh.noteContinuationRejectionLocked(entry.owner, entry, "overview_snapshot_changed")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, entry.ctx.ScopeIdentity, chainID, chunkIdx, chunkCnt, "overview_snapshot_changed", kind)
		}
		return overviewSnapshotFailure()
	}
	if err := rewriteVolumeCursor(&delivery, entry); err != nil {
		return errResult(errInternal, err.Error(), "")
	}
	if deliveryCompleted(delivery, entry) {
		refresh.deliveries.completed(entry)
	}
	// The response stands. Only now is room made for its proof (which may
	// evict another delivery) and its proof memory written. If the delivery
	// store cannot expand to hold the proof, move proof evidence into the Host
	// session's own deliveryEvidence map so split-proof halves and v2
	// checkpoint proofs are never silently dropped on a committed response.
	proofRetained := delivery.evidence != nil && refresh.deliveries.reserveProof(entry, input.ModelAttestation) == nil
	if proofRetained {
		delivery.evidence.commit()
	} else if delivery.evidence != nil {
		delivery.evidence.commit()
		for key, evidence := range entry.ctx.Session.deliveryEvidence {
			kept := *evidence
			refresh.deliveryEvidence[key] = &kept
		}
		refresh.deliveries.remove(entry)
		proofRetained = true
	}
	transportAdvanced := refresh.commitTransport(entry.owner, ctx.RequestedScope, entry.id, input, delivery.Facts)
	if proofRetained {
		refresh.recordCheckpointProof(entry.owner, ctx.Receipt, entry.semantic.baselineSHA256, input, delivery.Facts)
	}
	// A reused delivery is never fresh, so it opens no attempt; its scope still
	// matters, because a confirmed complete delivery is the proof that clears
	// the capacity verdict (#168).
	fullScope := ctx.EffectiveScope == cognition.ScopeAll && ctx.Delta == nil
	refresh.noteDeliveryChain(entry.owner, &delivery, ctx.Prepared.body.Receipt.BodySHA256, false, fullScope, transportAdvanced, ctx.Assessment.RefreshReasons, ctx.EstimatedTokens)
	refresh.recordAttestedDelivery(entry.owner, fullScope, ctx.Receipt, delivery.Attestation, entry.semantic.GovernanceAligned)
	refresh.settleDeltaBase(ctx, delivery.Attestation)
	ledger.Append(root, loaded.cfg.LedgerEnabled, delivery.Facts.ledgerEvent(time.Since(start).Milliseconds()))
	recordOverviewProofEvents(root, loaded.cfg.LedgerEnabled, input, delivery, ctx.Prepared.body)
	recordCapacityEvents(root, loaded.cfg.LedgerEnabled, ctx.ScopeIdentity, ctx.Assessment.Interruption, nil, overviewDeliveryPlan{}, nil)
	return overviewWorkResult(delivery, overviewWork{})
}

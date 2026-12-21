package mcptools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

const (
	overviewDeliveryReceiptV1       = machinecontract.OverviewDeliveryReceiptV1
	overviewChunkReceiptV1          = machinecontract.OverviewChunkReceiptV1
	overviewRequestFull             = "full"
	overviewRequestCheckOnly        = "check_only"
	overviewDeliveryFull            = "full"
	overviewDeliveryChunked         = "chunked_full"
	overviewDeliveryAttestation     = "attestation"
	overviewDeliveryCheckpoint      = "checkpoint"
	overviewDeliveryBlocked         = "blocked"
	overviewCurrencyCurrent         = "current"
	overviewCurrencyDirty           = "dirty_or_stale"
	hostDeliveryUnconfirmed         = "host_delivery_unconfirmed"
	hostDeliveryConfirmed           = "host_delivery_confirmed"
	hostDeliveryIncomplete          = "host_delivery_incomplete"
	overviewChunkBodyMarker         = "<<<AOCI_OVERVIEW_CHUNK_BODY/v1>>>"
	overviewEntryExceedsChunkBudget = "overview_entry_exceeds_chunk_budget"
	overviewChunkSectionOrdinalsMax = 64
)

type overviewHostConfirmation struct {
	Version           string `json:"version"`
	BodySHA256        string `json:"body_sha256"`
	BodyBytes         int    `json:"body_bytes"`
	EndMarkerObserved bool   `json:"end_marker_observed"`
}

type overviewBodyReceipt struct {
	Version                string `json:"version"`
	RuntimeRepositoryRoot  string `json:"runtime_repository_root"`
	Scope                  string `json:"scope"`
	ScopeIdentity          string `json:"scope_identity"`
	EntryCount             int    `json:"entry_count"`
	BodyUTF8Bytes          int    `json:"body_utf8_bytes"`
	BodySHA256             string `json:"body_sha256"`
	StartMarker            string `json:"start_marker"`
	EndMarker              string `json:"end_marker"`
	ServerDeliveryComplete bool   `json:"server_delivery_complete"`
	HostDeliveryStatus     string `json:"host_delivery_status"`
}

type framedOverviewBody struct {
	Text    string
	Receipt overviewBodyReceipt
}

func frameOverviewBody(root, scope, scopeIdentity string, entryCount int, content string) framedOverviewBody {
	start := fmt.Sprintf("<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=%s>>>", scope)
	end := fmt.Sprintf("<<<AOCI_OVERVIEW_BODY_END/v1 scope=%s>>>", scope)
	text := start + "\n" + content
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	text += end + "\n"
	digest := sha256.Sum256([]byte(text))
	return framedOverviewBody{Text: text, Receipt: overviewBodyReceipt{
		Version: overviewDeliveryReceiptV1, RuntimeRepositoryRoot: root,
		Scope: scope, ScopeIdentity: scopeIdentity, EntryCount: entryCount,
		BodyUTF8Bytes: len(text), BodySHA256: hex.EncodeToString(digest[:]),
		StartMarker: start, EndMarker: end, ServerDeliveryComplete: true,
		HostDeliveryStatus: hostDeliveryUnconfirmed,
	}}
}

func hostDeliveryStatus(confirmation *overviewHostConfirmation, body framedOverviewBody) string {
	if confirmation == nil {
		return hostDeliveryUnconfirmed
	}
	if confirmation.Version == overviewDeliveryReceiptV1 && confirmation.EndMarkerObserved &&
		confirmation.BodySHA256 == body.Receipt.BodySHA256 && confirmation.BodyBytes == body.Receipt.BodyUTF8Bytes {
		return hostDeliveryConfirmed
	}
	return hostDeliveryIncomplete
}

type overviewCheckpointEnvelope struct {
	RequestMode            string                     `json:"request_mode"`
	DeliveryMode           string                     `json:"delivery_mode"`
	FullTextIncluded       bool                       `json:"full_text_included"`
	Reason                 string                     `json:"reason"`
	ServerDeliveryComplete bool                       `json:"server_delivery_complete"`
	HostDeliveryStatus     string                     `json:"host_delivery_status"`
	Assessment             cognitionRefreshAssessment `json:"assessment"`
	CognitionStateV2       *overviewCognitionStateV2  `json:"cognition_state_v2,omitempty"`
	CognitionProbe         *cognitionProbe            `json:"cognition_probe,omitempty"`
	ProbeResult            *cognitionProbeResult      `json:"probe_result,omitempty"`
	// DeliveryPlan is what a fresh complete delivery of the requested scope
	// would transport; HostCapacity is the server session's capacity verdict
	// and what a compaction reload of that scope would get (#114).
	DeliveryPlan      *overviewDeliveryPlan `json:"delivery_plan,omitempty"`
	HostCapacity      *hostCapacityFacts    `json:"host_capacity,omitempty"`
	GenerationWarning string                `json:"generation_warning,omitempty"`
}

// overviewCheckpointProof retains only the verdicts needed by a checkpoint.
// It lives on the current transport record of one Host and requested scope.
type overviewCheckpointProof struct {
	receipt        cognitionReceipt
	baselineSHA256 string
	hostStatus     string
	attestation    overviewAttestationResult
}

func checkpointDeliveryScope(receipt cognitionReceipt) string {
	if receipt.Version == 2 {
		return receipt.RequestedScope
	}
	return receipt.Scope
}

// Callers hold session.mu. A snapshot change withdraws the matching proof;
// a pending compaction withdraws the pre-compaction Host memory.
func (session *cognitionRefreshSession) currentCheckpointProof(owner volumeDeliveryOwner, receipt cognitionReceipt, baselineSHA256 string) *overviewCheckpointProof {
	delivery := session.currentDeliveries[deliveryScope{owner: owner, scope: checkpointDeliveryScope(receipt)}]
	if delivery == nil || delivery.beforeCompaction || delivery.sent < delivery.count || session.compactionPendingFor(owner) {
		return nil
	}
	proof := delivery.checkpoint
	if proof == nil || baselineSHA256 == "" || proof.baselineSHA256 != baselineSHA256 || !receiptIdentityMatches(proof.receipt, receipt) {
		return nil
	}
	return proof
}

// recordCheckpointProof runs after transport and proof acceptance. It keeps
// the scored result for this exact body without keeping any model answers.
func (session *cognitionRefreshSession) recordCheckpointProof(owner volumeDeliveryOwner, receipt cognitionReceipt, baselineSHA256 string, input overviewIn, facts overviewDeliveryFacts) {
	delivery := session.currentDeliveries[deliveryScope{owner: owner, scope: checkpointDeliveryScope(receipt)}]
	if delivery == nil || delivery.beforeCompaction || delivery.body != facts.BodySHA256 || baselineSHA256 == "" {
		return
	}
	if facts.ChunkKnown {
		if input.Cursor == "" {
			delivery.checkpoint = &overviewCheckpointProof{
				receipt: receipt, baselineSHA256: baselineSHA256, hostStatus: hostDeliveryUnconfirmed,
			}
		}
		return
	}
	proof := delivery.checkpoint
	if proof == nil || delivery.sent < delivery.count || proof.baselineSHA256 != baselineSHA256 ||
		!receiptIdentityMatches(proof.receipt, receipt) {
		return
	}
	result := facts.Attestation
	proof.hostStatus = facts.HostDeliveryStatus
	proof.attestation = overviewAttestationResult{
		DeliveryIntegrity:     result.DeliveryIntegrity,
		ModelAttestation:      result.ModelAttestation,
		CognitionAssimilation: result.CognitionAssimilation,
		ReportProvided:        result.ReportProvided,
		EnvelopeValid:         result.EnvelopeValid,
		TruncationDetected:    result.TruncationDetected,
		StrictFailureReasons:  append([]string(nil), result.StrictFailureReasons...),
	}
}

func renderOverviewCheckpoint(assessment cognitionRefreshAssessment, input overviewIn, fullScope bool,
	probe *cognitionProbe, probeResult *cognitionProbeResult, plan *overviewDeliveryPlan, capacity *hostCapacityFacts, generationWarning string) string {
	envelope := overviewCheckpointEnvelope{
		RequestMode: overviewRequestCheckOnly, DeliveryMode: overviewDeliveryCheckpoint,
		FullTextIncluded: false, Reason: "explicit_check_only",
		ServerDeliveryComplete: true, HostDeliveryStatus: hostDeliveryIncomplete,
		Assessment: assessment, CognitionProbe: probe, ProbeResult: probeResult,
		DeliveryPlan: plan, HostCapacity: capacity, GenerationWarning: generationWarning,
	}
	if cognitionStateV2Requested(input) {
		attestation := overviewAttestationResult{
			DeliveryIntegrity: deliveryIntegrityIncomplete,
			ModelAttestation:  modelAttestationNotProvided,
		}
		if proof := assessment.checkpointProof; proof != nil {
			attestation = proof.attestation
			envelope.HostDeliveryStatus = proof.hostStatus
		}
		state := assessOverviewCognitionStateV2(plan != nil, fullScope, assessment.Semantic.GovernanceAligned, true, attestation)
		state.CurrentSystemCognitionReliable = state.CurrentSystemCognitionReliable && assessment.Receipt.ModelFullReliable
		envelope.CognitionStateV2 = &state
	}
	data, _ := json.Marshal(envelope)
	return string(data)
}

func renderOverviewBlocked(root, reason string, includeCognitionStateV2 bool) string {
	level := noOverviewCognitionLevel()
	values := map[string]any{
		"request_mode": overviewRequestFull, "delivery_mode": overviewDeliveryBlocked,
		"full_text_included": false, "fallback_reason": reason,
		"runtime_repository_root": root, "server_delivery_complete": false,
		"host_delivery_status":          hostDeliveryIncomplete,
		"model_full_cognition_reliable": false,
		"cognition_level":               level.Level,
		"cognition_level_state":         level.State,
		"cognition_level_message":       level.Message,
	}
	if includeCognitionStateV2 {
		values["cognition_state_v2"] = assessOverviewCognitionStateV2(
			false, false, false, true,
			overviewAttestationResult{
				DeliveryIntegrity: deliveryIntegrityIncomplete,
				ModelAttestation:  modelAttestationNotProvided,
			},
		)
	}
	data, _ := json.Marshal(values)
	return string(data)
}

type overviewRenderContext struct {
	Root              string
	MCPServiceVersion string
	LayoutMode        string
	RequestedScope    string
	EffectiveScope    string
	AssetState        string
	ScopeIdentity     string
	Content           string
	ContentBytes      int
	EntryCount        int
	SectionCount      int
	SectionRoot       string
	EstimatedTokens   int
	Receipt           cognitionReceipt
	Assessment        cognitionRefreshAssessment
	Sequence          []overviewChallengeTarget
	// Session, when present, remembers the host confirmation and the model
	// Attestation per delivered body so the two may arrive in separate calls
	// in either order; nil keeps rendering a pure function of the input.
	Session *cognitionRefreshSession
	// Transport is the Host session's own refresh state: how far this process
	// has sent each body. Session may be a retained delivery's private
	// evidence memory, which a later delivery of the same body does not share.
	Transport *cognitionRefreshSession
	// Owner is the Host session the delivery belongs to: transport progress
	// and remembered proof halves are kept per Owner and body.
	Owner volumeDeliveryOwner
	// DeliveryID is the retained delivery this context renders, or the one a
	// request picked before it fell back to the live path; empty otherwise. A continuation advances the current delivery, and a proof
	// counts for it, only when it arrives through the delivery that is current.
	DeliveryID string
	// Prepared is immutable. Pure render callers may omit it; a delivery session
	// supplies it to reuse the exact frame, canonical sequence and chunk plan.
	Prepared      *preparedOverview
	LedgerEnabled bool
	// Delta, DeltaChallenge, and Anchor belong to incremental delivery (L5):
	// the facts a delta body reports, the Challenge drawn from the delivered
	// objects, and the current digest sequence a passing proof anchors the
	// base at. FallbackReason names why a delta_since request answered the
	// complete scope instead.
	Delta             *overviewDeltaFacts
	DeltaChallenge    *overviewChallenge
	Anchor            *overviewDeltaBase
	FallbackReason    string
	GenerationWarning string
}

type preparedOverview struct {
	body      framedOverviewBody
	challenge overviewChallenge
	spans     []overviewChunkSpan
}

func prepareOverview(ctx overviewRenderContext, tokens int) (*preparedOverview, error) {
	body := frameOverviewBody(ctx.Root, ctx.EffectiveScope, ctx.ScopeIdentity, ctx.EntryCount, ctx.Content)
	spans, err := planOverviewChunks(body.Text, tokens, len(body.Receipt.StartMarker)+1, ctx.Sequence)
	if err != nil {
		return nil, err
	}
	challenge := buildOverviewChallenge(ctx.ScopeIdentity, ctx.Sequence)
	if ctx.DeltaChallenge != nil {
		challenge = *ctx.DeltaChallenge
	}
	return &preparedOverview{body: body, challenge: challenge, spans: spans}, nil
}

type overviewDeliveryFacts struct {
	// ServerSent says whether this process has sent the body to its end for
	// this Host session since its last fresh request; a proof response
	// prints it as server_delivery_complete.
	ServerSent         bool
	DeliveryMode       string
	FullTextIncluded   bool
	IndexSHA256        string
	IndexBytes         int
	OutputBytes        int
	EstimatedTokens    int
	SectionCount       int
	EntryCount         int
	SemanticFiles      int
	BodyUTF8Bytes      int
	BodySHA256         string
	HostDeliveryStatus string
	Attestation        overviewAttestationResult
	// Position of this response in its delivery chain, known for full and
	// chunked deliveries; ChainID and RefreshReasons are set by the handler
	// that owns the session (#114).
	ChunkKnown     bool
	ChunkIndex     int
	ChunkCount     int
	Completed      bool
	ChainID        string
	RefreshReasons []string
	RefreshEventID string
}

// overviewChunkPosition is where one chunk response sits in its chain.
type overviewChunkPosition struct {
	Index, Count int
	Completed    bool
}

type overviewRendered struct {
	Output      string
	Facts       overviewDeliveryFacts
	Attestation overviewAttestationResult
	// evidence is the proof memory this response leaves once it is committed.
	evidence *pendingEvidence
}

// overviewRenderedHook is test-only: it fires once a response is rendered and
// before the checks that can still refuse it, the window in which a foreign
// write turns a rendered response into a refusal.
var overviewRenderedHook func()

// overviewLiveFallbackHook is test-only: it fires when a request that picked
// a retained delivery falls back to the live path, before it takes the Host
// session's lock again.
var overviewLiveFallbackHook func()

// transport is the session that remembers what this process sent; a context
// built without one (the engine's export, a test) falls back to Session.
func (ctx overviewRenderContext) transport() *cognitionRefreshSession {
	if ctx.Transport != nil {
		return ctx.Transport
	}
	return ctx.Session
}

// renderOverviewDelivery chooses the only two body delivery forms: one full
// response for a small body, or a deterministic Entry-boundary chunk chain.
// Attestation reuses the same body identity but never retransmits cognition.
// Rendering sends nothing: the handler records what it sent with
// commitTransport once every check that can still refuse the response has
// passed.
func renderOverviewDelivery(ctx overviewRenderContext, input overviewIn, chunkTokens int) (overviewRendered, error) {
	if len(ctx.Sequence) != ctx.EntryCount {
		return overviewRendered{}, fmt.Errorf("overview_cognition_sequence_count_mismatch")
	}
	var challenge overviewChallenge
	var framed framedOverviewBody
	if ctx.Prepared != nil {
		challenge, framed = ctx.Prepared.challenge, ctx.Prepared.body
	} else {
		challenge = buildOverviewChallenge(ctx.ScopeIdentity, ctx.Sequence)
		if ctx.DeltaChallenge != nil {
			challenge = *ctx.DeltaChallenge
		}
		framed = frameOverviewBody(ctx.Root, ctx.EffectiveScope, ctx.ScopeIdentity, ctx.EntryCount, ctx.Content)
	}
	// T3-02: Zero-entry deltas (deletion-only OR header-only Root/Meta changes)
	// carry no Entries to challenge; permit attestation to pass when delivery
	// is confirmed and governance is aligned.
	challenge.deletionOnlyDelta = ctx.Delta != nil && ctx.Delta.ObjectCount == 0 &&
		(len(ctx.Delta.RemovedIdentities) > 0 || ctx.Delta.HeaderIncluded)
	hostStatus := hostDeliveryStatus(input.HostConfirmation, framed)
	report := input.ModelAttestation
	body := framed.Receipt.BodySHA256
	proofRequest := input.HostConfirmation != nil || input.ModelAttestation != nil
	remembers := proofRequest || input.Cursor != ""
	if remembers {
		// The two proof halves each bind this exact body, so the half missing
		// from this call may be the one an earlier call already delivered. A
		// fresh request reads no memory: it takes its own evidence, and the
		// memory of the body it replaces is dropped only once its response is
		// committed (commitTransport), so a refused request forgets nothing.
		hostStatus, report = ctx.Session.peekDeliveryEvidence(ctx.Owner, body, hostStatus, report)
	}
	transport := ctx.transport()
	served := transport.deliveryServed(ctx.Owner, ctx.RequestedScope, body, ctx.DeliveryID)
	if hostStatus == hostDeliveryConfirmed && !served {
		// The body hash is printed on the first Chunk and an unchanged index
		// has the hash it had before, so a matching confirmation proves a
		// copy, not a transport. It counts only for the current delivery of
		// this Host session and scope, sent to its end, whether the
		// confirmation came with this call or from memory; and a confirmation
		// that does not count is not remembered.
		hostStatus = hostDeliveryIncomplete
	}
	// What this call leaves in the proof memory is written only when its
	// response is committed: a refused proof leaves no half behind.
	var evidence *pendingEvidence
	var attestation overviewAttestationResult
	stale := remembers && transport.deliveryBeforeCompaction(ctx.Owner, ctx.RequestedScope, body, ctx.DeliveryID)
	if stale && report != nil {
		reason := machinecontract.StrictAttestationReasonStalePreCompaction
		attestation = overviewAttestationResult{
			DeliveryIntegrity: deliveryIntegrityFromHostStatus(hostStatus), ModelAttestation: modelAttestationFail,
			CognitionAssimilation: cognitionAssimilationUncertain, ReportProvided: true, ChallengeTotal: len(challenge.Ordinals),
			StrictFailureReasons: []string{reason}, RejectionReason: reason,
		}
	} else {
		if remembers && !stale && ctx.Session != nil {
			evidence = &pendingEvidence{session: ctx.Session, key: deliveryKey{owner: ctx.Owner, body: body},
				confirmed: hostStatus == hostDeliveryConfirmed, attestation: report}
		}
		if report != nil {
			ledger.Append(ctx.Root, ctx.LedgerEnabled, ledger.Event{Op: "overview_attestation_scoring_started", Source: ledger.SourceAgent, IndexSHA256: ctx.ScopeIdentity, Result: "started"})
		}
		attestation = assessOverviewAttestation(
			challenge, ctx.EntryCount, ctx.EstimatedTokens,
			hostStatus, ctx.Assessment.Semantic.GovernanceAligned, report,
		)
		if report != nil {
			ledger.Append(ctx.Root, ctx.LedgerEnabled, ledger.Event{Op: "overview_attestation_scored", Source: ledger.SourceAgent, IndexSHA256: ctx.ScopeIdentity, Result: attestation.ModelAttestation})
		}
	}
	facts := overviewDeliveryFacts{
		IndexSHA256: ctx.ScopeIdentity, IndexBytes: ctx.ContentBytes,
		EstimatedTokens: ctx.EstimatedTokens, SectionCount: ctx.SectionCount,
		EntryCount: ctx.EntryCount, SemanticFiles: ctx.Assessment.Semantic.Count,
		BodyUTF8Bytes: framed.Receipt.BodyUTF8Bytes, BodySHA256: framed.Receipt.BodySHA256,
		RefreshEventID:     ctx.Assessment.RefreshEventID,
		HostDeliveryStatus: hostStatus, Attestation: attestation,
		// A response that carries the body to its end says so itself; only a
		// proof response speaks for an earlier transmission.
		ServerSent: served || !proofRequest,
	}

	if proofRequest {
		facts.DeliveryMode = overviewDeliveryAttestation
		facts.FullTextIncluded = false
		output := renderOverviewMetadata(
			ctx, challenge, facts, framed, attestation, true, true,
			cognitionStateV2Requested(input),
		)
		facts.OutputBytes = len(output)
		return overviewRendered{Output: output, Facts: facts, Attestation: attestation, evidence: evidence}, nil
	}

	if len(framed.Text)/3 <= chunkTokens && input.Cursor == "" {
		facts.DeliveryMode = overviewDeliveryFull
		if ctx.Delta != nil {
			facts.DeliveryMode = overviewDeliveryDelta
		}
		facts.FullTextIncluded = ctx.Delta == nil
		metadata := renderOverviewMetadata(
			ctx, challenge, facts, framed, attestation, false, false,
			cognitionStateV2Requested(input),
		)
		level := assessOverviewCognitionLevel(
			true, attestation.DeliveryIntegrity,
			attestation.ModelAttestation, ctx.Assessment.Semantic.GovernanceAligned,
		)
		// Keep the complete localized explanation in the response, but outside
		// the pre-body transport envelope so localized prose does not consume
		// its cross-platform path-length headroom. Chunk and Attestation
		// responses remain unchanged.
		output := metadata + "\n" + framed.Text + renderOverviewCognitionLevelMessage(level)
		facts.OutputBytes = len(output)
		facts.ChunkKnown, facts.ChunkIndex, facts.ChunkCount, facts.Completed = true, 1, 1, true
		return overviewRendered{Output: output, Facts: facts, Attestation: attestation, evidence: evidence}, nil
	}

	cursor := input.Cursor
	if cursor == "" {
		cursor = "start"
	}
	output, position, err := renderOverviewChunk(
		ctx, framed, challenge, cursor, chunkTokens, attestation,
		cognitionStateV2Requested(input),
	)
	if err != nil {
		return overviewRendered{}, err
	}
	facts.DeliveryMode = overviewDeliveryChunked
	if ctx.Delta != nil {
		facts.DeliveryMode = overviewDeliveryChunkedDelta
	}
	facts.FullTextIncluded = false
	facts.OutputBytes = len(output)
	facts.ChunkKnown, facts.ChunkIndex, facts.ChunkCount, facts.Completed = true, position.Index, position.Count, position.Completed
	return overviewRendered{Output: output, Facts: facts, Attestation: attestation, evidence: evidence}, nil
}

func renderOverviewMetadata(
	ctx overviewRenderContext,
	challenge overviewChallenge,
	facts overviewDeliveryFacts,
	framed framedOverviewBody,
	attestation overviewAttestationResult,
	attestationOnly bool,
	includeCognitionLevelMessage bool,
	includeCognitionStateV2 bool,
) string {
	receipt := ctx.Receipt
	reliable := attestation.CognitionAssimilation == cognitionAssimilationComplete
	state := cognitionStateUncertain
	if !ctx.Assessment.Semantic.GovernanceAligned {
		state = cognitionStateInvalid
	}
	if reliable {
		state = cognitionStateValid
	}
	receipt = receiptWithState(receipt, state, reliable)
	receiptJSON, _ := json.Marshal(receipt)
	receiptLabel := "cognition_receipt"
	if receipt.Version == 2 {
		receiptLabel = "cognition_receipt_v2"
	}
	currency := overviewCurrencyCurrent
	deliveryGuidance := machinecontract.OverviewDeliveryGuidanceNone
	refreshStatus := ctx.Assessment.RefreshStatus
	if !ctx.Assessment.Semantic.GovernanceAligned {
		currency = overviewCurrencyDirty
		deliveryGuidance = machinecontract.OverviewDeliveryGuidanceCurrentSource
	} else if attestationOnly &&
		attestation.DeliveryIntegrity == deliveryIntegrityConfirmed &&
		attestation.ModelAttestation != modelAttestationNotProvided {
		refreshStatus = machinecontract.RefreshStatusNotRequired
		if !reliable {
			deliveryGuidance = machinecontract.OverviewDeliveryGuidanceSourceBound
		}
	}
	completed := !attestationOnly
	deliveryMode := facts.DeliveryMode
	if attestationOnly {
		completed = reliable
	}
	level := assessOverviewCognitionLevel(
		true, attestation.DeliveryIntegrity,
		attestation.ModelAttestation, ctx.Assessment.Semantic.GovernanceAligned,
	)
	var builder strings.Builder
	fmt.Fprintf(&builder,
		"AOCI Overview Metadata:\nrequest_mode: full\ndelivery_mode: %s\ncompleted: %t\n"+
			"continuation_required: false\nfull_text_included: %t\nruntime_repository_root: %s\n"+
			"mcp_service_version: %s\nindex_sha256: %s\nentry_count: %d\nsection_count: %d\n"+
			"estimated_tokens: %d\nindex_bytes: %d\nbody_utf8_bytes: %d\nbody_sha256: %s\n"+
			"server_delivery_complete: %t\ndelivery_receipt_version: %s\nhost_delivery_status: %s\ngovernance_aligned: %t\n"+
			"cognition_currency: %s\ndelivery_guidance: %s\nrefresh_generation: %d\nrefresh_status: %s\n"+
			"cognition_state: %s\n"+
			"attestation_contract_version: %s\nchallenge_index_sha256: %s\n"+
			"challenge_entry_sequence_sha256: %s\nchallenge_entry_count: %d\n"+
			"challenge_digest: %s\nchallenge_ordinals: %s\n"+
			"challenge_count: %d\ncognition_level: %d\ncognition_level_state: %s\n"+
			"model_full_cognition_reliable: %t\n",
		deliveryMode, completed, facts.FullTextIncluded,
		overviewMetadataLineValue(ctx.Root), overviewMetadataLineValue(ctx.MCPServiceVersion), ctx.ScopeIdentity,
		ctx.EntryCount, ctx.SectionCount, ctx.EstimatedTokens, ctx.ContentBytes,
		framed.Receipt.BodyUTF8Bytes, framed.Receipt.BodySHA256, facts.ServerSent,
		overviewDeliveryReceiptV1, facts.HostDeliveryStatus, ctx.Assessment.Semantic.GovernanceAligned,
		currency, deliveryGuidance, receipt.RefreshGeneration, refreshStatus, receipt.State,
		modelCognitionAttestationV1, challenge.IndexSHA256,
		challenge.EntrySequenceSHA256, challenge.EntryCount, challenge.Digest,
		formatChallengeOrdinals(challenge.Ordinals), len(challenge.Ordinals),
		level.Level, level.State, fullScopeReliable(receipt, reliable),
	)
	if facts.DeliveryMode == overviewDeliveryFull && ctx.SectionRoot != "" {
		fmt.Fprintf(&builder, "section_root: %s\n", ctx.SectionRoot)
	}
	if includeCognitionLevelMessage {
		builder.WriteString(renderOverviewCognitionLevelMessage(level))
	}
	if ctx.FallbackReason != "" {
		fmt.Fprintf(&builder, "fallback_reason: %s\n", ctx.FallbackReason)
	}
	if ctx.Delta != nil {
		builder.WriteString(renderOverviewDeltaMetadata(*ctx.Delta))
	}
	if ctx.LayoutMode != "legacy-monolithic" {
		fmt.Fprintf(&builder,
			"layout_mode: %s\nrequested_scope: %s\neffective_scope: %s\nscope_available: true\nasset_state: %s\nmodel_scope_cognition_reliable: %t\n",
			ctx.LayoutMode, ctx.RequestedScope, ctx.EffectiveScope, ctx.AssetState, receipt.ModelScopeReliable,
		)
	}
	if attestationOnly {
		fmt.Fprintf(&builder,
			"delivery_integrity: %s\nmodel_attestation: %s\ncognition_assimilation: %s\n"+
				"reported_entry_count: %d\nreported_estimated_tokens: %d\ncoverage_percent: %.2f\n"+
				"system_mastery_percent: %.2f\nconfidence_percent: %.2f\ntruncation_detected: %t\n"+
				"unseen_sections: %s\nuncertainty_reasons: %s\nchallenge_passed: %d/%d\n",
			attestation.DeliveryIntegrity, attestation.ModelAttestation, attestation.CognitionAssimilation,
			attestation.ReportedEntryCount, attestation.ReportedEstimatedTokens, attestation.CoveragePercent,
			attestation.SystemMasteryPercent, attestation.ConfidencePercent, attestation.TruncationDetected,
			formatAttestationList(attestation.UnseenSections), formatAttestationList(attestation.UncertaintyReasons),
			attestation.ChallengePassed, attestation.ChallengeTotal,
		)
		if attestation.RejectionReason != "" {
			fmt.Fprintf(&builder, "model_attestation_failure_reason: %s\nmodel_attestation_failure_message: %s\n",
				attestation.RejectionReason, overviewMetadataLineValue(mcpMessage("overview.attestation.stale_pre_compaction_delivery")))
		}
	}
	if includeCognitionStateV2 {
		state := assessOverviewCognitionStateV2(
			true, overviewContextIsFullScope(ctx), ctx.Assessment.Semantic.GovernanceAligned,
			attestationOnly && attestation.ReportProvided, attestation,
		)
		encoded, _ := json.Marshal(state)
		fmt.Fprintf(&builder, "cognition_state_v2: %s\n", encoded)
	}
	// Advisory fact: the binary on disk was replaced and this process not restarted. It appears only on drift, as a reminder that this cognition
	// comes from a service process about to be outdated.
	if serviceBinaryReplacedOnDisk() {
		builder.WriteString("service_binary_replaced_on_disk: true\n")
	}
	if ctx.GenerationWarning != "" {
		fmt.Fprintf(&builder, "generation_warning: %s\n", overviewMetadataLineValue(ctx.GenerationWarning))
	}
	fmt.Fprintf(&builder, "%s: %s\n", receiptLabel, receiptJSON)
	return builder.String()
}

func renderOverviewCognitionLevelMessage(level overviewCognitionLevel) string {
	return fmt.Sprintf("cognition_level_message: %s\n", overviewMetadataLineValue(level.Message))
}

type overviewSectionOrdinalRange struct {
	Section      string `json:"section"`
	FirstOrdinal int    `json:"first_ordinal"`
	LastOrdinal  int    `json:"last_ordinal"`
}

func overviewSectionForObjectIdentity(identity string) string {
	if strings.HasPrefix(identity, "code:") {
		return path.Dir(strings.TrimPrefix(identity, "code:"))
	}
	if strings.HasPrefix(identity, "database://") {
		dir := path.Dir(strings.TrimPrefix(identity, "database://"))
		if dir == "." || dir == "" {
			return "database://"
		}
		return "database://" + dir
	}
	return path.Dir(identity)
}

type overviewChunkSpan struct {
	Start, End      int
	FirstOrdinal    int
	LastOrdinal     int
	SectionOrdinals []overviewSectionOrdinalRange
}

func renderOverviewChunk(
	ctx overviewRenderContext,
	body framedOverviewBody,
	challenge overviewChallenge,
	cursor string,
	chunkTokens int,
	attestation overviewAttestationResult,
	includeCognitionStateV2 bool,
) (string, overviewChunkPosition, error) {
	contentStart := len(body.Receipt.StartMarker) + 1
	var spans []overviewChunkSpan
	if ctx.Prepared != nil {
		spans = ctx.Prepared.spans
	} else {
		var err error
		spans, err = planOverviewChunks(body.Text, chunkTokens, contentStart, ctx.Sequence)
		if err != nil {
			return "", overviewChunkPosition{}, err
		}
	}
	chunkIndex := 0
	previousSHA := ""
	if cursor != "start" {
		nextOrdinal, prior, decodeErr := decodeOverviewCursor(cursor, ctx.ScopeIdentity, chunkTokens)
		if decodeErr != nil {
			return "", overviewChunkPosition{}, decodeErr
		}
		previousSHA = prior
		chunkIndex = -1
		for index, span := range spans {
			if span.FirstOrdinal == nextOrdinal {
				chunkIndex = index
				break
			}
		}
		if chunkIndex <= 0 {
			return "", overviewChunkPosition{}, fmt.Errorf("overview_cursor_out_of_order")
		}
		priorSpan := spans[chunkIndex-1]
		digest := sha256.Sum256([]byte(body.Text[priorSpan.Start:priorSpan.End]))
		if previousSHA != hex.EncodeToString(digest[:]) {
			return "", overviewChunkPosition{}, fmt.Errorf("overview_cursor_chain_mismatch")
		}
	}

	span := spans[chunkIndex]
	chunk := body.Text[span.Start:span.End]
	digest := sha256.Sum256([]byte(chunk))
	chunkSHA := hex.EncodeToString(digest[:])
	completed := chunkIndex == len(spans)-1
	next := ""
	if !completed {
		nextOrdinal := spans[chunkIndex+1].FirstOrdinal
		next = encodeOverviewCursor(ctx.ScopeIdentity, chunkTokens, nextOrdinal, chunkSHA)
	}
	mode := overviewDeliveryChunked
	if ctx.Delta != nil {
		mode = overviewDeliveryChunkedDelta
	}
	metadata := map[string]any{
		"receipt_version":               overviewChunkReceiptV1,
		"request_mode":                  overviewRequestFull,
		"delivery_mode":                 mode,
		"index_sha256":                  ctx.ScopeIdentity,
		"scope":                         ctx.EffectiveScope,
		"chunk_tokens":                  chunkTokens,
		"chunk_index":                   chunkIndex + 1,
		"chunk_count":                   len(spans),
		"first_entry_ordinal":           span.FirstOrdinal,
		"last_entry_ordinal":            span.LastOrdinal,
		"chunk_body_bytes":              len(chunk),
		"chunk_estimated_tokens":        len(chunk) / 3,
		"chunk_sha256":                  chunkSHA,
		"next_cursor":                   next,
		"completed":                     completed,
		"continuation_required":         !completed,
		"completed_marker":              completed && strings.Contains(chunk, body.Receipt.EndMarker),
		"model_full_cognition_reliable": false,
	}
	level := assessOverviewCognitionLevel(
		true, deliveryIntegrityFromHostStatus(hostDeliveryUnconfirmed),
		modelAttestationNotProvided, ctx.Assessment.Semantic.GovernanceAligned,
	)
	metadata["cognition_level"] = level.Level
	metadata["cognition_level_state"] = level.State
	metadata["cognition_level_message"] = level.Message
	if includeCognitionStateV2 {
		metadata["cognition_state_v2"] = assessOverviewCognitionStateV2(
			true, overviewContextIsFullScope(ctx), ctx.Assessment.Semantic.GovernanceAligned,
			false, attestation,
		)
	}
	if chunkIndex == 0 {
		metadata["runtime_repository_root"] = ctx.Root
		if ctx.Delta == nil && ctx.SectionRoot != "" {
			metadata["section_root"] = ctx.SectionRoot
		}
		metadata["entry_count"] = ctx.EntryCount
		metadata["section_count"] = ctx.SectionCount
		metadata["estimated_tokens"] = ctx.EstimatedTokens
		metadata["index_bytes"] = ctx.ContentBytes
		metadata["body_utf8_bytes"] = body.Receipt.BodyUTF8Bytes
		metadata["body_sha256"] = body.Receipt.BodySHA256
		metadata["governance_aligned"] = ctx.Assessment.Semantic.GovernanceAligned
		if ctx.FallbackReason != "" {
			metadata["fallback_reason"] = ctx.FallbackReason
		}
		if ctx.GenerationWarning != "" {
			metadata["generation_warning"] = ctx.GenerationWarning
		}
		if ctx.Delta != nil {
			ctx.Delta.chunkMetadata(metadata)
		}
	}
	if ctx.Delta == nil && len(span.SectionOrdinals) > 0 && len(span.SectionOrdinals) <= overviewChunkSectionOrdinalsMax {
		metadata["section_ordinals"] = span.SectionOrdinals
	}
	if completed {
		// Repeat aggregate body-receipt and attestation-echo facts on the final
		// Chunk so the Host has every confirmation and attestation input in the
		// same response as the Challenge without scrolling back to Chunk 1.
		metadata["body_utf8_bytes"] = body.Receipt.BodyUTF8Bytes
		metadata["body_sha256"] = body.Receipt.BodySHA256
		metadata["entry_count"] = ctx.EntryCount
		metadata["estimated_tokens"] = ctx.EstimatedTokens
		metadata["attestation_contract_version"] = modelCognitionAttestationV1
		metadata["challenge_version"] = challenge.Version
		metadata["challenge_index_sha256"] = challenge.IndexSHA256
		metadata["challenge_entry_sequence_sha256"] = challenge.EntrySequenceSHA256
		metadata["challenge_entry_count"] = challenge.EntryCount
		metadata["challenge_digest"] = challenge.Digest
		metadata["challenge_ordinals"] = challenge.Ordinals
		metadata["challenge_count"] = len(challenge.Ordinals)
		metadata["attestation_prompt"] = attestationPromptForCognitionState(includeCognitionStateV2)
		metadata["host_delivery_confirmation_version"] = overviewDeliveryReceiptV1
	}
	encoded, _ := json.Marshal(metadata)
	position := overviewChunkPosition{Index: chunkIndex + 1, Count: len(spans), Completed: completed}
	return string(encoded) + "\n" + overviewChunkBodyMarker + "\n" + chunk, position, nil
}

func planOverviewChunks(
	text string,
	chunkTokens int,
	contentStart int,
	sequence []overviewChallengeTarget,
) ([]overviewChunkSpan, error) {
	if chunkTokens < machinecontract.OverviewChunkTokensMin || chunkTokens > machinecontract.OverviewChunkTokensMax {
		return nil, fmt.Errorf("overview_chunk_tokens_invalid")
	}
	maxBytes := chunkTokens * 3
	entryOffsets := make([]int, len(sequence))
	previous := -1
	for ordinal, object := range sequence {
		offset := contentStart + object.ContentOffset
		if offset < contentStart || offset >= len(text) || offset <= previous {
			return nil, fmt.Errorf("overview_cognition_sequence_offset_invalid")
		}
		entryOffsets[ordinal] = offset
		previous = offset
	}
	for index, start := range entryOffsets {
		end := len(text)
		if newline := strings.IndexByte(text[start:], '\n'); newline >= 0 {
			end = start + newline + 1
		}
		if (end-start)/3 > chunkTokens {
			return nil, fmt.Errorf("%s(ordinal=%d,estimated_tokens=%d,chunk_tokens=%d)",
				overviewEntryExceedsChunkBudget, index+1, (end-start)/3, chunkTokens)
		}
	}
	candidates := make([]int, 0, len(entryOffsets)+1)
	for _, offset := range entryOffsets {
		if offset > 0 {
			candidates = append(candidates, offset)
		}
	}
	candidates = append(candidates, len(text))
	boundaries := []int{0}
	start := 0
	lastFit := 0
	for position := 0; position < len(candidates); {
		candidate := candidates[position]
		if candidate-start <= maxBytes {
			lastFit = candidate
			position++
			continue
		}
		if lastFit == start {
			return nil, fmt.Errorf("overview_chunk_budget_exceeded")
		}
		boundaries = append(boundaries, lastFit)
		start = lastFit
	}
	if boundaries[len(boundaries)-1] != len(text) {
		boundaries = append(boundaries, len(text))
	}
	spans := make([]overviewChunkSpan, 0, len(boundaries)-1)
	for index := 0; index < len(boundaries)-1; index++ {
		span := overviewChunkSpan{Start: boundaries[index], End: boundaries[index+1]}
		for ordinal, offset := range entryOffsets {
			if offset >= span.Start && offset < span.End {
				// A delta carries each Entry's ordinal in the formal sequence,
				// the one its Challenge asks for; chunk-local positions are
				// forbidden by the delivery contract (audit G3-03).
				formal := sequence[ordinal].Ordinal
				if formal <= 0 {
					formal = ordinal + 1
				}
				if span.FirstOrdinal == 0 {
					span.FirstOrdinal = formal
				}
				span.LastOrdinal = formal
				sec := overviewSectionForObjectIdentity(sequence[ordinal].ObjectIdentity)
				if n := len(span.SectionOrdinals); n > 0 && span.SectionOrdinals[n-1].Section == sec {
					span.SectionOrdinals[n-1].LastOrdinal = formal
				} else {
					span.SectionOrdinals = append(span.SectionOrdinals, overviewSectionOrdinalRange{
						Section:      sec,
						FirstOrdinal: formal,
						LastOrdinal:  formal,
					})
				}
			}
		}
		spans = append(spans, span)
	}
	return spans, nil
}

func encodeOverviewCursor(identity string, chunkTokens, nextOrdinal int, previousSHA string) string {
	return identity + ":" + strconv.Itoa(chunkTokens) + ":" + strconv.Itoa(nextOrdinal) + ":" + previousSHA
}

func isLowerHex(value string, exactLen int) bool {
	if len(value) != exactLen {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isValidOverviewV1CursorSyntax(cursor string) bool {
	if cursor == "start" {
		return true
	}
	parts := strings.Split(cursor, ":")
	if len(parts) != 4 || !isLowerHex(parts[0], 64) || !isLowerHex(parts[3], 64) {
		return false
	}
	if _, err := strconv.Atoi(parts[1]); err != nil {
		return false
	}
	ordinal, err := strconv.Atoi(parts[2])
	return err == nil && ordinal >= 1
}

func decodeOverviewCursor(cursor, currentIdentity string, currentTokens int) (int, string, error) {
	parts := strings.Split(cursor, ":")
	if len(parts) != 4 || !isLowerHex(parts[0], 64) {
		return 0, "", fmt.Errorf("overview_cursor_invalid")
	}
	if parts[0] != currentIdentity {
		return 0, "", fmt.Errorf("overview_snapshot_changed")
	}
	tokens, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, "", fmt.Errorf("overview_cursor_invalid")
	}
	if tokens != currentTokens {
		return 0, "", fmt.Errorf("overview_chunk_tokens_changed")
	}
	ordinal, err := strconv.Atoi(parts[2])
	if err != nil || ordinal < 1 || !isLowerHex(parts[3], 64) {
		return 0, "", fmt.Errorf("overview_cursor_invalid")
	}
	return ordinal, parts[3], nil
}

func countOverviewDimensions(document *index.Document) (int, int) {
	if document == nil {
		return 0, 0
	}
	sections, entries := 0, 0
	for _, section := range document.Sections {
		if section.AbsPath == "" {
			continue
		}
		sections++
		entries += len(section.Entries)
	}
	return sections, entries
}

func overviewMetadataLineValue(value string) string {
	return strings.NewReplacer("\r", "\\r", "\n", "\\n").Replace(value)
}

func overviewFallbackDisplayValue(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func (facts overviewDeliveryFacts) ledgerEvent(durationMs int64) ledger.Event {
	fullTextIncluded := facts.FullTextIncluded
	overviewReads := 0
	if completeDeliveryMode(facts.DeliveryMode) {
		overviewReads = 1
	}
	event := ledger.Event{
		Op: "overview", DurationMs: durationMs, Source: ledger.SourceAgent,
		DeliveryMode: facts.DeliveryMode, FullTextIncluded: &fullTextIncluded,
		IndexSHA256: facts.IndexSHA256, IndexBytes: facts.IndexBytes,
		OutputBytes: facts.OutputBytes, EstimatedTokens: facts.EstimatedTokens,
		SectionCount: facts.SectionCount, EntryCount: facts.EntryCount,
		SemanticFiles: facts.SemanticFiles, AOCIToolCalls: 1, OverviewReads: overviewReads,
		DeliveryChainID: facts.ChainID, RefreshReasons: facts.RefreshReasons,
		RefreshEventID: facts.RefreshEventID,
	}
	if facts.ChunkKnown {
		completed := facts.Completed
		event.ChunkIndex, event.ChunkCount, event.DeliveryCompleted = facts.ChunkIndex, facts.ChunkCount, &completed
	}
	if facts.DeliveryMode == overviewDeliveryAttestation {
		event.HostDeliveryStatus = facts.HostDeliveryStatus
		event.Result = facts.Attestation.ModelAttestation
	}
	return event
}

// fullScopeReliable is the top-level model_full_cognition_reliable line: the
// rule receiptWithState applies, so a passing Attestation of a partial scope
// never reads as complete-system cognition beside a receipt that says
// otherwise (audit G3-05).
func fullScopeReliable(receipt cognitionReceipt, reliable bool) bool {
	return receiptWithState(receipt, receipt.State, reliable).ModelFullReliable
}

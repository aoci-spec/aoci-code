package mcptools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func handleVolumeOverview(
	root, mcpServiceVersion string,
	input overviewIn,
	loaded *cognitionRepoCtx,
	refreshSession *cognitionRefreshSession,
	start time.Time,
	owner volumeDeliveryOwner,
) *mcp.CallToolResult {
	view, err := loaded.set.Scope(input.Scope)
	if err != nil {
		return errResult(errBadArgs, mcpMessage("mcp.scope.invalid", input.Scope), "")
	}
	hostReasons, eventID, fail := normalizeRefreshInput(input)
	if fail != nil {
		return failResult(fail)
	}
	current := newVolumeCognitionReceipt(root, mcpServiceVersion, loaded.set, view)
	// selected is the retained delivery this request arrived through when the
	// store could not keep serving it and the request falls back to the live
	// path: the live path still answers only for that delivery.
	selected := ""
	// V2 is ephemeral and owner-bound. Never reconstruct an unknown V2 token.
	if strings.HasPrefix(input.Cursor, "v2:") {
		if input.CheckOnly {
			return errResult(errBadArgs, "overview_cursor_requires_full_delivery", "")
		}
		if len(input.Cursor) > machinecontract.OverviewDeliveryCursorMaxBytes {
			refreshSession.noteContinuationRejection(owner, nil, "overview_cursor_invalid")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", 0, 0, "overview_cursor_invalid", "")
			return errResult(errBadArgs, "overview_cursor_invalid", "")
		}
		parts := strings.Split(input.Cursor, ":")
		var entry *volumeDelivery
		if len(parts) >= 2 {
			entry = refreshSession.deliveries.lookup(parts[1], owner)
		}
		if len(parts) != overviewDeliveryV2Parts {
			chainID, chunkIdx, chunkCnt := refreshSession.noteContinuationRejection(owner, entry, "overview_cursor_invalid")
			scopeID := view.ScopeIdentity
			if entry != nil {
				scopeID = entry.ctx.ScopeIdentity
			}
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, scopeID, chainID, chunkIdx, chunkCnt, "overview_cursor_invalid", "")
			return errResult(errBadArgs, "overview_cursor_invalid", "")
		}
		if entry == nil {
			refreshSession.noteContinuationRejection(owner, nil, "overview_session_unavailable_restart_required")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", 0, 0, "overview_session_unavailable_restart_required", "")
			return errResult(errBadArgs, "overview_session_unavailable_restart_required", "")
		}
		legacy, err := entry.decode(input.Cursor)
		if err != nil {
			chainID, chunkIdx, chunkCnt := refreshSession.noteContinuationRejection(owner, entry, err.Error())
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, entry.ctx.ScopeIdentity, chainID, chunkIdx, chunkCnt, err.Error(), "")
			return errResult(errBadArgs, err.Error(), "")
		}
		if mismatchKind := volumeEntrySnapshotMismatchKind(entry, view, loaded.cfg.OverviewDelivery.ChunkTokens); mismatchKind != "" {
			chainID, chunkIdx, chunkCnt := refreshSession.noteContinuationRejection(owner, entry, "overview_snapshot_changed")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, entry.ctx.ScopeIdentity, chainID, chunkIdx, chunkCnt, "overview_snapshot_changed", mismatchKind)
			return overviewSnapshotFailure()
		}
		input.Cursor = legacy
		if result := serveVolumeDelivery(root, input, loaded, refreshSession, entry, start); result != nil {
			return result
		}
		// The store could not retain the proof this call carries: the entry is
		// gone and the inner v1 cursor continues on the live path below.
		selected = entry.id
	} else if input.Cursor != "" && !input.CheckOnly {
		// A check-only request never reads the cursor, as on the Legacy path.
		if input.HostConfirmation == nil && input.ModelAttestation == nil && !isValidOverviewV1CursorSyntax(input.Cursor) {
			refreshSession.noteContinuationRejection(owner, nil, "overview_cursor_invalid")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", 0, 0, "overview_cursor_invalid", "")
			return errResult(errBadArgs, "overview_cursor_invalid", "")
		}
	}
	// Proof halves reuse only a complete delivery owned by this Host session.
	if !input.CheckOnly && input.Cursor == "" && (input.HostConfirmation != nil || input.ModelAttestation != nil) {
		hash := ""
		if input.HostConfirmation != nil {
			hash = input.HostConfirmation.BodySHA256
		}
		if entry := refreshSession.deliveries.proof(owner, view.ScopeIdentity, hash); entry != nil && entry.ctx.RequestedScope == view.RequestedScope {
			if entry.guard.validate(root, loaded) == nil {
				if result := serveVolumeDelivery(root, input, loaded, refreshSession, entry, start); result != nil {
					return result
				}
				// The store could not retain this proof; score it the live way.
				selected = entry.id
			} else {
				// Live governance still scores an already changed proof as unaligned.
				refreshSession.deliveries.remove(entry)
			}
		}
	}
	if selected != "" && overviewLiveFallbackHook != nil {
		overviewLiveFallbackHook()
	}
	metadata, metadataErr := deliveryMetadata(root, loaded)
	semantic, governanceIdentity, state, semanticFail := inspectVolumeGovernanceWithSnapshot(root, loaded)
	work := overviewWork{GovernanceEvals: 1}
	if semanticFail != nil {
		return failResult(semanticFail)
	}
	if input.CheckOnly && cognitionStateV2Requested(input) {
		if fail := confirmCognitionSnapshot(root, loaded.set); fail != nil {
			return failResult(fail)
		}
		if metadataErr != nil || metadata[loaded.paths.BaselinePath] != semantic.baselineSHA256 {
			semantic.baselineSHA256 = ""
		}
	}
	var guard *overviewSourceGuard
	if metadataErr == nil && input.Cursor == "" && input.HostConfirmation == nil && input.ModelAttestation == nil && !input.CheckOnly {
		guard = newOverviewSourceGuard(root, loaded, metadata, state)
	}

	refreshSession.mu.Lock()
	defer refreshSession.mu.Unlock()
	if !refreshSession.deliveryCurrent(owner, view.RequestedScope, selected) {
		// The delivery this request picked was replaced while it fell back.
		if !input.CheckOnly && input.Cursor != "" {
			refreshSession.noteContinuationRejectionLocked(owner, nil, "overview_session_unavailable_restart_required")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", 0, 0, "overview_session_unavailable_restart_required", "")
		}
		return errResult(errBadArgs, "overview_session_unavailable_restart_required", "")
	}
	assessment := refreshSession.evaluateOverview(input, current, semantic, hostReasons, eventID, owner)
	if input.CheckOnly {
		var probe *cognitionProbe
		var probeResult *cognitionProbeResult
		if input.Probe || input.ProbeAnswers != nil {
			_, sequence, sequenceErr := buildVolumeOverviewBody(view)
			if sequenceErr != nil {
				return errResult(errInternal, sequenceErr.Error(), "")
			}
			if input.Probe {
				probe = buildCognitionProbe(view.ScopeIdentity, assessment.Receipt.RefreshGeneration, sequence)
			} else {
				probeResult = gradeCognitionProbe(input.ProbeAnswers, view.ScopeIdentity, assessment.Receipt.RefreshGeneration, sequence)
				if probeResult != nil && probeResult.Result == probeResultPass {
					refreshSession.noteProbePass(owner, view.ScopeIdentity, assessment.Receipt.RefreshGeneration)
				}
			}
		}
		var plan *overviewDeliveryPlan
		var capacity *hostCapacityFacts
		if view.Available {
			body, sequence, planErr := buildVolumeOverviewBody(view)
			if planErr != nil {
				return errResult(errInternal, planErr.Error(), "")
			}
			framed := frameOverviewBody(root, view.EffectiveScope, view.ScopeIdentity, view.ObjectCount, body)
			measured, planErr := planOverviewDelivery(framed, sequence, view.EffectiveScope, view.ScopeIdentity, view.ObjectCount, volumeScopeBytes(view)/3, loaded.cfg.OverviewDelivery.ChunkTokens)
			if planErr != nil {
				return errResult(errBadArgs, planErr.Error(), "")
			}
			plan = &measured
			capacity = refreshSession.capacityFacts(owner, measured.EstimatedTokens)
		}
		compact := renderOverviewCheckpoint(
			assessment, input,
			view.EffectiveScope == cognition.ScopeAll,
			probe, probeResult, plan, capacity,
			mcpOverviewGenerationWarning(root, mcpServiceVersion),
		)
		ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{
			Op: "cognition_check", DurationMs: time.Since(start).Milliseconds(), Source: ledger.SourceAgent,
			AOCIToolCalls: 1, OutputBytes: len(compact), EstimatedTokens: len(compact) / 3,
			IndexSHA256: view.ScopeIdentity,
		})
		recordCapacityEvents(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, assessment.Interruption, nil, overviewDeliveryPlan{}, nil)
		return textResult(compact)
	}
	if deliveryFail := pendingCognitionDeliveryFail(root, loaded.set); deliveryFail != nil {
		return textResult(renderOverviewBlocked(root, "recovery_pending", cognitionStateV2Requested(input)))
	}
	if !view.Available {
		delivered, _ := refreshSession.explicitDeliveryReceiptFor(
			owner, current, assessment, eventID, false,
		)
		output := renderAbsentVolumeOverview(
			root, loaded.set, view, delivered, assessment,
			cognitionStateV2Requested(input),
		)
		ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{
			Op: "overview", DurationMs: time.Since(start).Milliseconds(), Source: ledger.SourceAgent,
			AOCIToolCalls: 1, OverviewReads: 1, IndexSHA256: view.ScopeIdentity,
			OutputBytes: len(output), EstimatedTokens: len(output) / 3,
			RefreshEventID: eventID,
		})
		return textResult(output)
	}
	work.BodyBuilds++
	body, sequence, sequenceErr := buildVolumeOverviewBody(view)
	if sequenceErr != nil {
		return errResult(errInternal, sequenceErr.Error(), "")
	}
	framed := frameOverviewBody(root, view.EffectiveScope, view.ScopeIdentity, view.ObjectCount, body)
	fresh := input.Cursor == "" && input.HostConfirmation == nil && input.ModelAttestation == nil
	estimatedTokens := volumeScopeBytes(view) / 3
	if fresh && (refreshSession.capacityStopApplies(owner, estimatedTokens) || assessment.CapacityTrackingLimit) {
		plan, planErr := planOverviewDelivery(framed, sequence, view.EffectiveScope, view.ScopeIdentity, view.ObjectCount, estimatedTokens, loaded.cfg.OverviewDelivery.ChunkTokens)
		if planErr != nil {
			return errResult(errBadArgs, planErr.Error(), "")
		}
		capacity := refreshSession.capacityFacts(owner, estimatedTokens)
		if assessment.CapacityTrackingLimit && !capacity.Verdict {
			capacity.CompactionReload = machinecontract.OverviewCompactionReloadCapacityStop
			capacity.CompactionReloadReason = machinecontract.OverviewFallbackCapacityTrackingSaturated
		}
		receipt := refreshSession.consumeCapacityStop(owner, current, eventID)
		output := renderOverviewCapacityStop(capacityStopView{
			Root: root, MCPServiceVersion: mcpServiceVersion, LayoutMode: string(loaded.set.LayoutMode),
			RequestedScope: view.RequestedScope, EffectiveScope: view.EffectiveScope,
			Plan: plan, Capacity: capacity, GovernanceAligned: assessment.Semantic.GovernanceAligned,
			Receipt: receipt, CognitionStateV2: cognitionStateV2Requested(input),
			FullScope: view.EffectiveScope == cognition.ScopeAll,
		})
		recordCapacityEvents(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, assessment.Interruption, capacity, plan, assessment.RefreshReasons)
		return textResult(output)
	}
	// Incremental delivery (L5): a delta_since request is served from the
	// session's base when it is eligible, and answers the complete scope with
	// the named fallback_reason otherwise. Every fresh all-scope delivery
	// carries the current digest sequence a passing proof anchors the base at.
	var anchor *overviewDeltaBase
	if view.EffectiveScope == cognition.ScopeAll {
		anchor = deltaDigestSequence(loaded.set, view, assessment.Receipt.RefreshGeneration)
	}
	var deltaFacts *overviewDeltaFacts
	var deltaChallenge *overviewChallenge
	fallbackReason := ""
	contentBytes := volumeScopeBytes(view)
	fullBody, fullSeq, fullTokens, fullContentBytes := body, sequence, estimatedTokens, contentBytes
	if fresh && input.DeltaSince != "" {
		fallbackReason = refreshSession.deltaFallbackReason(owner, input.DeltaSince, view.ScopeIdentity, assessment.Receipt.RefreshGeneration)
		if fallbackReason == "" {
			base := refreshSession.deltaBases[owner]
			plan := computeOverviewDelta(base, anchor)
			switch {
			case plan.exceedsShare(len(anchor.Objects)):
				fallbackReason = machinecontract.OverviewFallbackDeltaExceedsShare
			case guard == nil:
				fallbackReason = machinecontract.OverviewFallbackDeltaRetentionUnavailable
			case plan.deltaCount() == 0 && len(plan.removed) == 0 && !base.headerChanged(anchor):
				// Nothing changed since the base: answer without a body, a
				// Challenge, or a proof. Only aligned governance re-anchors the
				// base; under Dirty or Stale it stays where the last reliable
				// sequence left it (aoci-overview-delivery-v1, audit G3-04).
				lastReceipt, _ := refreshSession.lastReceiptFor(owner)
				receipt := receiptWithRefresh(receiptWithState(current, cognitionStateValid, true), refreshSession.generation, lastReceipt.LastRefreshEventID, nil)
				if assessment.Semantic.GovernanceAligned {
					base.ScopeIdentity, base.CompositeIdentity = view.ScopeIdentity, loaded.set.CompositeIdentity
				} else {
					receipt = receiptWithRefresh(receiptWithState(current, cognitionStateInvalid, false), refreshSession.generation, lastReceipt.LastRefreshEventID, assessment.RefreshReasons)
				}
				facts := overviewDeltaFacts{BaseScopeIdentity: input.DeltaSince, BaseGeneration: base.Generation,
					ChangedOrdinals: []int{}, AddedOrdinals: []int{}, RemovedIdentities: []string{}, ScopeObjectCount: view.ObjectCount}
				output := renderOverviewDeltaEmpty(overviewRenderContext{
					Root: root, MCPServiceVersion: mcpServiceVersion, LayoutMode: string(loaded.set.LayoutMode),
					RequestedScope: view.RequestedScope, EffectiveScope: view.EffectiveScope, AssetState: view.AssetState,
					ScopeIdentity: view.ScopeIdentity, Assessment: assessment,
					GenerationWarning: mcpOverviewGenerationWarning(root, mcpServiceVersion),
				}, receipt, facts, cognitionStateV2Requested(input))
				recordOverviewDeltaEvent(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", overviewDeliveryDelta, facts)
				ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{
					Op: "overview", DurationMs: time.Since(start).Milliseconds(), Source: ledger.SourceAgent,
					DeliveryMode: overviewDeliveryDelta, IndexSHA256: view.ScopeIdentity, AOCIToolCalls: 1,
					OutputBytes: len(output), EstimatedTokens: len(output) / 3,
					RefreshEventID: eventID,
				})
				return overviewWorkResult(overviewRendered{Output: output}, work)
			default:
				content, deltaSequence, facts, deltaErr := buildVolumeDeltaBody(loaded.set, view, base, anchor, plan)
				if deltaErr != nil {
					return errResult(errInternal, deltaErr.Error(), "")
				}
				challenge := buildDeltaChallenge(view.ScopeIdentity, sequence, deltaSequence)
				body, sequence = content, deltaSequence
				contentBytes, estimatedTokens = len(content), len(content)/3
				framed = frameOverviewBody(root, view.EffectiveScope, view.ScopeIdentity, len(deltaSequence), content)
				deltaFacts, deltaChallenge = &facts, &challenge
			}
		}
	}
	keyDigest := sha256.Sum256([]byte(view.ScopeIdentity + "\x00" + framed.Receipt.BodySHA256))
	governanceKey := hex.EncodeToString(keyDigest[:])
	// A fresh request binds its governance snapshot only once its response is
	// committed; until then the binding of the delivery it would replace stands.
	if !fresh && !refreshSession.bindVolumeGovernanceSnapshot(governanceKey, governanceIdentity, input) {
		assessment.Semantic.GovernanceAligned = false
		assessment.Semantic.GovernanceBlockerCount++
	}
	delivered, markDelivered := refreshSession.explicitDeliveryReceiptFor(
		owner, current, assessment, eventID, true,
	)
	delivered = receiptWithDeliveredVolumes(delivered, view)
	sectionCount, sectionRoot := volumeSectionMetadata(view)
	renderCtx := overviewRenderContext{
		Root: root, MCPServiceVersion: mcpServiceVersion,
		LayoutMode: string(loaded.set.LayoutMode), RequestedScope: view.RequestedScope,
		EffectiveScope: view.EffectiveScope, AssetState: view.AssetState,
		ScopeIdentity: view.ScopeIdentity, Content: body, ContentBytes: contentBytes,
		EntryCount: len(sequence), SectionCount: sectionCount, SectionRoot: sectionRoot,
		EstimatedTokens: estimatedTokens,
		Receipt:         delivered, Assessment: assessment, Sequence: sequence,
		Session: refreshSession, Transport: refreshSession, Owner: owner, DeliveryID: selected, LedgerEnabled: loaded.cfg.LedgerEnabled,
		Delta: deltaFacts, DeltaChallenge: deltaChallenge, Anchor: anchor, FallbackReason: fallbackReason,
		GenerationWarning: mcpOverviewGenerationWarning(root, mcpServiceVersion),
	}
	var entry *volumeDelivery
	if guard != nil {
		prepared, err := prepareOverview(renderCtx, loaded.cfg.OverviewDelivery.ChunkTokens)
		if err != nil {
			return errResult(errBadArgs, err.Error(), "")
		}
		renderCtx.Prepared = prepared
		entry, err = newVolumeDelivery(owner, renderCtx, guard, semantic, governanceIdentity, loaded.cfg.OverviewDelivery.ChunkTokens)
		if err != nil {
			return errResult(errInternal, err.Error(), "")
		}
		renderCtx = entry.ctx
	}
	delivery, renderErr := renderOverviewDelivery(renderCtx, input, loaded.cfg.OverviewDelivery.ChunkTokens)
	if renderErr != nil {
		if input.Cursor != "" {
			refreshSession.noteContinuationRejectionLocked(owner, nil, renderErr.Error())
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", 0, 0, renderErr.Error(), "")
		}
		return errResult(errBadArgs, renderErr.Error(), "")
	}
	if overviewRenderedHook != nil {
		overviewRenderedHook()
	}
	if snapshotFail := confirmCognitionSnapshot(root, loaded.set); snapshotFail != nil {
		if input.Cursor != "" {
			refreshSession.noteContinuationRejectionLocked(owner, nil, "overview_snapshot_changed")
			recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", 0, 0, "overview_snapshot_changed", "cognition_snapshot_changed")
		}
		return failResult(snapshotFail)
	}
	if guard != nil {
		if err := guard.validate(root, loaded); err != nil {
			return overviewSnapshotFailure()
		}
		// A delivery the store cannot retain (an index larger than the
		// retained-payload budget allows) is served the original live way: the
		// v1 cursor stays and continuation re-runs governance as before.
		if err := refreshSession.deliveries.put(entry); err != nil {
			guard, entry = nil, nil
			if deltaFacts != nil {
				// Per aoci-overview-delivery-v1, a delta delivery requires a
				// retained delivery for proof; if retention fails (e.g. >64 MiB),
				// fall back to full scope with delta_retention_unavailable.
				deltaFacts, deltaChallenge = nil, nil
				fallbackReason = machinecontract.OverviewFallbackDeltaRetentionUnavailable
				renderCtx.Content = fullBody
				renderCtx.ContentBytes = fullContentBytes
				renderCtx.EntryCount = len(fullSeq)
				renderCtx.EstimatedTokens = fullTokens
				renderCtx.Sequence = fullSeq
				renderCtx.Prepared = nil
				renderCtx.Delta = nil
				renderCtx.DeltaChallenge = nil
				renderCtx.FallbackReason = fallbackReason
				renderCtx.DeliveryID = ""
				renderCtx.Session = refreshSession
				// T3-01: Recompute framed, estimatedTokens, and governanceKey
				// for the full-scope fallback so governance snapshot binding
				// and ledger metrics match the delivered full body.
				framed = frameOverviewBody(root, view.EffectiveScope, view.ScopeIdentity, len(fullSeq), fullBody)
				estimatedTokens = fullTokens
				fallbackKeyDigest := sha256.Sum256([]byte(view.ScopeIdentity + "\x00" + framed.Receipt.BodySHA256))
				governanceKey = hex.EncodeToString(fallbackKeyDigest[:])
				delivery, renderErr = renderOverviewDelivery(renderCtx, input, loaded.cfg.OverviewDelivery.ChunkTokens)
				if renderErr != nil {
					return errResult(errBadArgs, renderErr.Error(), "")
				}
			}
		} else {
			renderCtx.DeliveryID = entry.id
		}
	}
	if guard != nil {
		if err := rewriteVolumeCursor(&delivery, entry); err != nil {
			refreshSession.deliveries.remove(entry)
			return errResult(errInternal, err.Error(), "")
		}
		if deliveryCompleted(delivery, entry) {
			refreshSession.deliveries.completed(entry)
		}
	} else {
		work.GovernanceEvals++
		if snapshotFail := confirmVolumeGovernanceSnapshot(root, loaded, governanceIdentity); snapshotFail != nil {
			if input.Cursor != "" {
				refreshSession.noteContinuationRejectionLocked(owner, nil, "overview_snapshot_changed")
				recordOverviewContinuationRejected(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, "", 0, 0, "overview_snapshot_changed", "governance_snapshot_changed")
			}
			return failResult(snapshotFail)
		}
	}
	// Nothing can refuse the response any more, so what it carries is sent.
	// A fresh request answered with a body is a new transmission: every other
	// delivery this Host session still holds for the requested scope is
	// superseded with its proof memory, and their cursors ask for a restart.
	// A capacity stop, an empty delta, and every refusal above return before
	// this point: they send nothing, supersede nothing, and advance nothing.
	deliveryID := selected
	if entry != nil {
		deliveryID = entry.id
	}
	if fresh {
		refreshSession.deliveries.supersede(owner, view.RequestedScope, entry)
		refreshSession.bindVolumeGovernanceSnapshot(governanceKey, governanceIdentity, input)
	}
	delivery.evidence.commit()
	transportAdvanced := refreshSession.commitTransport(owner, view.RequestedScope, deliveryID, input, delivery.Facts)
	refreshSession.recordCheckpointProof(owner, delivered, semantic.baselineSHA256, input, delivery.Facts)
	fullScope := view.EffectiveScope == cognition.ScopeAll && deltaFacts == nil
	refreshSession.noteDeliveryChain(owner, &delivery, framed.Receipt.BodySHA256, fresh, fullScope, transportAdvanced, assessment.RefreshReasons, estimatedTokens)
	refreshSession.recordAttestedDelivery(owner, fullScope, delivered, delivery.Attestation, markDelivered)
	refreshSession.settleDeltaBase(renderCtx, delivery.Attestation)
	ledger.Append(root, loaded.cfg.LedgerEnabled, delivery.Facts.ledgerEvent(time.Since(start).Milliseconds()))
	if deltaFacts != nil && fresh {
		recordOverviewDeltaEvent(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, delivery.Facts.ChainID, delivery.Facts.DeliveryMode, *deltaFacts)
	}
	recordOverviewProofEvents(root, loaded.cfg.LedgerEnabled, input, delivery, framed)
	recordCapacityEvents(root, loaded.cfg.LedgerEnabled, view.ScopeIdentity, assessment.Interruption, nil, overviewDeliveryPlan{}, nil)
	return overviewWorkResult(delivery, work)
}

func renderAbsentVolumeOverview(
	root string,
	set *cognition.Set,
	view cognition.ScopeView,
	receipt cognitionReceipt,
	assessment cognitionRefreshAssessment,
	includeCognitionStateV2 bool,
) string {
	receipt = receiptWithState(receipt, cognitionStateUncertain, false)
	receiptJSON, _ := json.Marshal(receipt)
	level := noOverviewCognitionLevel()
	var builder strings.Builder
	fmt.Fprintf(&builder,
		"AOCI Overview Metadata:\nrequest_mode: full\nlayout_mode: %s\nrequested_scope: %s\neffective_scope: %s\nscope_available: %t\nasset_state: %s\ndelivery_mode: scope_absent\ncompleted: false\ncontinuation_required: false\nfull_text_included: false\nfallback_reason: requested_object_volume_absent\nroot_sha256: %s\nmeta_sha256: %s\nscope_object_count: %d\nscope_identity: %s\ncomposite_identity: %s\ncognition_level: %d\ncognition_level_state: %s\ncognition_level_message: %s\nmodel_scope_cognition_reliable: false\nmodel_full_cognition_reliable: false\nrefresh_status: %s\nsemantic_change_count: %d\ncognition_receipt_v2: %s\n",
		set.LayoutMode, view.RequestedScope, view.EffectiveScope, view.Available, view.AssetState,
		set.Root.SHA256, set.Meta.SHA256, view.ObjectCount,
		view.ScopeIdentity, set.CompositeIdentity, level.Level, level.State,
		overviewMetadataLineValue(level.Message), assessment.RefreshStatus,
		assessment.Semantic.Count, receiptJSON)
	if includeCognitionStateV2 {
		state := assessOverviewCognitionStateV2(
			false, false, assessment.Semantic.GovernanceAligned, true,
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

func buildVolumeOverviewBody(view cognition.ScopeView) (string, []overviewChallengeTarget, error) {
	var builder strings.Builder
	sequence := make([]overviewChallengeTarget, 0, view.ObjectCount)
	for _, asset := range view.Assets {
		fmt.Fprintf(&builder, "──────────────────────────────\nAOCI Cognition Asset: id=%s kind=%s path=%s sha256=%s object_count=%d\n──────────────────────────────\n",
			asset.Descriptor.ID, asset.Descriptor.Kind, asset.Descriptor.Path, asset.SHA256, asset.ObjectCount)
		assetStart := builder.Len()
		builder.Write(asset.Raw)
		var lineIndex overviewLineIndex
		lineIndexReady := false
		for _, object := range asset.Objects {
			if object.Entry == nil {
				continue
			}
			if !lineIndexReady {
				lineIndex = newOverviewLineIndex(string(asset.Raw))
				lineIndexReady = true
			}
			offset, err := lineIndex.lineOffset(object.SourceLineNumber, object.Entry.FullLine)
			if err != nil {
				return "", nil, err
			}
			sequence = append(sequence, overviewChallengeTarget{
				ContentOffset: assetStart + offset, ObjectIdentity: object.CanonicalRef,
				Tag: object.Entry.TagsRaw, CoreF: object.Entry.F,
			})
		}
		if len(asset.Raw) == 0 || asset.Raw[len(asset.Raw)-1] != '\n' {
			builder.WriteByte('\n')
		}
	}
	if len(sequence) != view.ObjectCount {
		return "", nil, fmt.Errorf("overview_cognition_sequence_count_mismatch")
	}
	return builder.String(), sequence, nil
}

func volumeScopeBytes(view cognition.ScopeView) int {
	total := 0
	for _, asset := range view.Assets {
		total += len(asset.Raw)
	}
	return total
}

func volumeSectionMetadata(view cognition.ScopeView) (int, string) {
	count := 0
	allNeutral := true
	for _, asset := range view.Assets {
		if asset.Document == nil {
			continue
		}
		for _, section := range asset.Document.Sections {
			if section.AbsPath == "" {
				continue
			}
			count++
			allNeutral = allNeutral && (section.AbsPath == index.NeutralRepositoryRoot ||
				strings.HasPrefix(section.AbsPath, index.NeutralRepositoryRoot+"/"))
		}
	}
	if count == 0 {
		return 0, ""
	}
	if allNeutral {
		return count, machinecontract.OverviewSectionRootNeutral
	}
	return count, machinecontract.OverviewSectionRootRecorded
}

// The four read-only tools: aoci_rules / aoci_overview / aoci_get_entries / aoci_search
// Index entry: tools_read.go[MRD9L]
//
// Discipline:
//   - ordinary Overview delivers the complete requested scope either inline or
//     through the deterministic Entry-boundary continuation chain;
//   - check_only returns checkpoint facts and never vetoes an explicit body request;
//   - Dirty formal text is delivered without a reliable receipt, while pending
//     recovery and mixed snapshots fail closed;
//   - valid cognition can be reused; local uncertainty prefers source and local recall;
//   - get_entries computes the current fingerprint live before returning each entry and compares it with the Baseline under the team
//     line_ending_tolerance; a pure CRLF/LF representation difference is silently treated as equivalent, and no false STALE is injected into the Agent;
//   - a missing baseline is distinguished by the UNBASELINED wording and never misreported as STALE;
//   - dir mode is capped at 50 entries and search results at 30;
//   - every path argument first passes NormalizeRelPath;
//   - all four tools land in the Ledger.
//
// Overview transport never selects, summarizes, compresses, or rewrites FRAS.
// Chunking is only a transport frame over the same ordered Whole-Index bytes.
package mcptools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

const (
	maxDirEntries    = 50
	maxSearchResults = 30
)

type emptyIn struct{}

type overviewIn struct {
	Scope                 string                    `json:"scope,omitempty"`
	CognitionStateVersion string                    `json:"cognition_state_version,omitempty"`
	Receipt               *cognitionReceipt         `json:"cognition_receipt,omitempty"`
	ModelState            string                    `json:"model_cognition_state,omitempty"`
	ScopeCovered          *bool                     `json:"scope_covered,omitempty"`
	CheckOnly             bool                      `json:"check_only,omitempty"`
	RefreshReasons        []string                  `json:"refresh_reasons,omitempty"`
	RefreshEventID        string                    `json:"refresh_event_id,omitempty"`
	StableCheckpoint      *bool                     `json:"stable_checkpoint,omitempty"`
	HostConfirmation      *overviewHostConfirmation `json:"host_delivery_confirmation,omitempty"`
	ModelAttestation      *overviewModelAttestation `json:"model_cognition_attestation,omitempty"`
	Cursor                string                    `json:"cursor,omitempty"`
	Probe                 bool                      `json:"probe,omitempty"`
	ProbeAnswers          *overviewProbeAnswers     `json:"probe_answers,omitempty"`
	// DeltaSince asks for the objects changed since the delivery it names
	// (its scope_identity) instead of the complete scope (L5).
	DeltaSince string `json:"delta_since,omitempty"`
}

type getEntriesIn struct {
	Paths      []string `json:"paths,omitempty"`
	Dir        string   `json:"dir,omitempty"`
	VolumeID   string   `json:"volume_id,omitempty"`
	ObjectRefs []string `json:"object_refs,omitempty"`
}

type searchIn struct {
	Keyword   string `json:"keyword,omitempty"`
	TagFilter string `json:"tag_filter,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

func registerReadTools(
	server *mcp.Server,
	root string,
	mcpServiceVersion string,
	descriptions mcpToolDescriptions,
	inputSchemas mcpInputSchemas,
	refreshSession *cognitionRefreshSession,
) {
	if refreshSession == nil {
		refreshSession = newCognitionRefreshSession()
	}
	mcp.AddTool(
		server,
		&mcp.Tool{
			Name:        "aoci_rules",
			Description: descriptions[textassets.ContractMCPRulesDescription],
		},
		func(
			ctx context.Context,
			request *mcp.CallToolRequest,
			input emptyIn,
		) (
			*mcp.CallToolResult,
			any,
			error,
		) {
			return guard(
				func() *mcp.CallToolResult {
					start := time.Now()

					loaded, fail := loadCognitionCtx(root)
					if fail != nil {
						return failResult(fail)
					}

					output, resourceErr := index.BuildRuntimeRulesForLocale(
						loaded.set.Root.Document,
						loaded.cfg.CognitionRefreshThreshold,
						loaded.cfg.OverviewDelivery.ChunkTokens,
						loaded.cfg.Locale,
					)
					if resourceErr != nil {
						return errResult(
							errInternal,
							resourceErr.Error(),
							mcpMessage("mcp.asset.retry_hint"),
						)
					}

					// When the binary on disk was replaced and the process not restarted, append the machine fact at the end of the session contract,
					// so a new session knows at once that it is connected to an outdated service process.
					if serviceBinaryReplacedOnDisk() {
						output += "\nservice_binary_replaced_on_disk: true\n"
					}

					ledger.Append(
						root,
						loaded.cfg.LedgerEnabled,
						ledger.Event{
							Op: "rules",
							DurationMs: time.
								Since(start).
								Milliseconds(),
							Source: ledger.SourceAgent,
						},
					)

					return textResult(output)
				},
			), nil, nil
		},
	)

	mcp.AddTool(
		server,
		&mcp.Tool{
			Name:        "aoci_overview",
			Description: descriptions[textassets.ContractMCPOverviewDescription],
			InputSchema: inputSchemas["aoci_overview"],
			// A complete Overview chunk can exceed the size at which a Host
			// persists a tool result to disk and puts only a preview in the
			// model's context — which for cognition delivery is a silent
			// failure. This static declaration raises that threshold for this
			// tool alone. It is not Host capability detection: nothing is
			// probed, and a Host that does not know the key ignores it, as the
			// MCP specification requires.
			Meta: mcp.Meta{"anthropic/maxResultSizeChars": 200000},
		},
		func(
			ctx context.Context,
			request *mcp.CallToolRequest,
			input overviewIn,
		) (
			*mcp.CallToolResult,
			any,
			error,
		) {
			return guard(
				func() *mcp.CallToolResult {
					start := time.Now()
					if err := validateOverviewCognitionStateVersion(input.CognitionStateVersion); err != nil {
						return errResult(
							errBadArgs,
							mcpMessage("overview.cognition_state.version_invalid", input.CognitionStateVersion),
							"",
						)
					}
					if (input.Probe || input.ProbeAnswers != nil) && !input.CheckOnly {
						return errResult(errBadArgs, "cognition_probe_requires_check_only", "")
					}
					if input.Probe && input.ProbeAnswers != nil {
						return errResult(errBadArgs, "cognition_probe_request_and_answers_conflict", "")
					}
					if input.DeltaSince != "" {
						if reason := deltaSinceInputFault(input); reason != "" {
							return errResult(errBadArgs, reason, "")
						}
					}

					loaded, fail := loadCognitionCtx(root)
					if fail != nil {
						return failResult(fail)
					}
					if input.ModelAttestation != nil {
						// The SDK validated the arguments before this handler ran.
						ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{Op: "overview_attestation_schema_accepted", Source: ledger.SourceAgent, Result: "accepted"})
					}
					if loaded.set.LayoutMode == cognition.LayoutVolumesV1 {
						return handleVolumeOverview(root, mcpServiceVersion, input, loaded, refreshSession, start, volumeOwner(request))
					}
					if input.DeltaSince != "" {
						return errResult(errBadArgs, "overview_delta_requires_volumes_v1", "")
					}
					repository := loaded.legacyRepo()
					if input.Cursor != "" && !input.CheckOnly && input.HostConfirmation == nil && input.ModelAttestation == nil && !isValidOverviewV1CursorSyntax(input.Cursor) {
						currentReceipt := newCognitionReceipt(
							root, mcpServiceVersion, repository.text, cognitionScopeRepositoryFull,
						)
						owner := volumeOwner(request)
						refreshSession.noteContinuationRejection(owner, nil, "overview_cursor_invalid")
						recordOverviewContinuationRejected(root, repository.cfg.LedgerEnabled, currentReceipt.IndexSHA256, "", 0, 0, "overview_cursor_invalid", "")
						return errResult(errBadArgs, "overview_cursor_invalid", "")
					}

					semantic, semanticFail := inspectSemanticChanges(root, repository)
					if semanticFail != nil {
						return failResult(semanticFail)
					}
					hostReasons, eventID, inputFail := normalizeRefreshInput(input)
					if inputFail != nil {
						return failResult(inputFail)
					}

					currentReceipt := newCognitionReceipt(
						root, mcpServiceVersion, repository.text, cognitionScopeRepositoryFull,
					)
					refreshSession.mu.Lock()
					defer refreshSession.mu.Unlock()
					owner := volumeOwner(request)
					assessment := refreshSession.evaluateOverview(
						input,
						currentReceipt,
						semantic,
						hostReasons,
						eventID,
						owner,
					)
					if input.CheckOnly {
						var probe *cognitionProbe
						var probeResult *cognitionProbeResult
						if input.Probe || input.ProbeAnswers != nil {
							sequence, sequenceErr := legacyOverviewSequence(repository.doc, repository.text)
							if sequenceErr != nil {
								return errResult(errInternal, sequenceErr.Error(), "")
							}
							if input.Probe {
								probe = buildCognitionProbe(currentReceipt.IndexSHA256, assessment.Receipt.RefreshGeneration, sequence)
							} else {
								probeResult = gradeCognitionProbe(input.ProbeAnswers, currentReceipt.IndexSHA256, assessment.Receipt.RefreshGeneration, sequence)
							}
						}
						_, legacyEntries := countOverviewDimensions(repository.doc)
						legacySequence, sequenceErr := legacyOverviewSequence(repository.doc, repository.text)
						if sequenceErr != nil {
							return errResult(errInternal, sequenceErr.Error(), "")
						}
						legacyFramed := frameOverviewBody(root, cognitionScopeRepositoryFull, currentReceipt.IndexSHA256, legacyEntries, repository.text)
						measured, planErr := planOverviewDelivery(legacyFramed, legacySequence, cognitionScopeRepositoryFull, currentReceipt.IndexSHA256, legacyEntries, len(repository.text)/3, loaded.cfg.OverviewDelivery.ChunkTokens)
						if planErr != nil {
							return errResult(errBadArgs, planErr.Error(), "")
						}
						compact := renderOverviewCheckpoint(assessment, input, true, probe, probeResult, &measured, refreshSession.capacityFacts(owner, measured.EstimatedTokens), mcpOverviewGenerationWarning(root, mcpServiceVersion))
						recordCapacityEvents(root, repository.cfg.LedgerEnabled, currentReceipt.IndexSHA256, assessment.Interruption, nil, overviewDeliveryPlan{}, nil)
						ledger.Append(root, repository.cfg.LedgerEnabled, ledger.Event{
							Op:              "cognition_check",
							DurationMs:      time.Since(start).Milliseconds(),
							Source:          ledger.SourceAgent,
							AOCIToolCalls:   1,
							OverviewReads:   0,
							IndexSHA256:     currentReceipt.IndexSHA256,
							PathsCount:      semantic.Count,
							SemanticFiles:   semantic.Count,
							FormatOnlyFiles: semantic.FormatOnly,
							DriftWarned:     !semantic.GovernanceAligned,
							OutputBytes:     len(compact),
							EstimatedTokens: len(compact) / 3,
						})
						return textResult(compact)
					}
					if deliveryFail := pendingCognitionDeliveryFail(root, loaded.set); deliveryFail != nil {
						return textResult(renderOverviewBlocked(root, "recovery_pending", cognitionStateV2Requested(input)))
					}
					deliveredReceipt, markDelivered := refreshSession.explicitDeliveryReceiptFor(
						owner, currentReceipt, assessment, eventID, true,
					)
					sectionCount, entryCount := countOverviewDimensions(repository.doc)
					sequence, sequenceErr := legacyOverviewSequence(repository.doc, repository.text)
					if sequenceErr != nil {
						return errResult(errInternal, sequenceErr.Error(), "")
					}
					legacyFramed := frameOverviewBody(root, cognitionScopeRepositoryFull, currentReceipt.IndexSHA256, entryCount, repository.text)
					fresh := input.Cursor == "" && input.HostConfirmation == nil && input.ModelAttestation == nil
					estimatedTokens := len(repository.text) / 3
					if fresh && (refreshSession.capacityStopApplies(owner, estimatedTokens) || assessment.CapacityTrackingLimit) {
						plan, planErr := planOverviewDelivery(legacyFramed, sequence, cognitionScopeRepositoryFull, currentReceipt.IndexSHA256, entryCount, estimatedTokens, loaded.cfg.OverviewDelivery.ChunkTokens)
						if planErr != nil {
							return errResult(errBadArgs, planErr.Error(), "")
						}
						capacity := refreshSession.capacityFacts(owner, estimatedTokens)
						if assessment.CapacityTrackingLimit && !capacity.Verdict {
							capacity.CompactionReload = machinecontract.OverviewCompactionReloadCapacityStop
							capacity.CompactionReloadReason = machinecontract.OverviewFallbackCapacityTrackingSaturated
						}
						receipt := refreshSession.consumeCapacityStop(owner, currentReceipt, eventID)
						output := renderOverviewCapacityStop(capacityStopView{
							Root: root, MCPServiceVersion: mcpServiceVersion, LayoutMode: string(loaded.set.LayoutMode),
							RequestedScope: cognitionScopeRepositoryFull, EffectiveScope: cognitionScopeRepositoryFull,
							Plan: plan, Capacity: capacity, GovernanceAligned: assessment.Semantic.GovernanceAligned,
							Receipt: receipt, CognitionStateV2: cognitionStateV2Requested(input), FullScope: true,
						})
						recordCapacityEvents(root, repository.cfg.LedgerEnabled, currentReceipt.IndexSHA256, assessment.Interruption, capacity, plan, assessment.RefreshReasons)
						return textResult(output)
					}
					delivery, resourceErr := renderOverviewDelivery(overviewRenderContext{
						Root: root, MCPServiceVersion: mcpServiceVersion,
						LayoutMode:     string(loaded.set.LayoutMode),
						RequestedScope: cognitionScopeRepositoryFull,
						EffectiveScope: cognitionScopeRepositoryFull,
						ScopeIdentity:  currentReceipt.IndexSHA256,
						Content:        repository.text, ContentBytes: len(repository.text),
						EntryCount: entryCount, SectionCount: sectionCount,
						EstimatedTokens: len(repository.text) / 3,
						Receipt:         deliveredReceipt, Assessment: assessment,
						Sequence: sequence, Session: refreshSession, Owner: owner, LedgerEnabled: loaded.cfg.LedgerEnabled,
						GenerationWarning: mcpOverviewGenerationWarning(root, mcpServiceVersion),
					}, input, loaded.cfg.OverviewDelivery.ChunkTokens)
					if resourceErr != nil {
						if input.Cursor != "" {
							refreshSession.noteContinuationRejectionLocked(owner, nil, resourceErr.Error())
							recordOverviewContinuationRejected(root, repository.cfg.LedgerEnabled, currentReceipt.IndexSHA256, "", 0, 0, resourceErr.Error(), "")
						}
						return errResult(errBadArgs, resourceErr.Error(), "")
					}
					if snapshotFail := confirmCognitionSnapshot(root, loaded.set); snapshotFail != nil {
						if input.Cursor != "" {
							refreshSession.noteContinuationRejectionLocked(owner, nil, "overview_snapshot_changed")
							recordOverviewContinuationRejected(root, repository.cfg.LedgerEnabled, currentReceipt.IndexSHA256, "", 0, 0, "overview_snapshot_changed", "cognition_snapshot_changed")
						}
						return failResult(snapshotFail)
					}
					delivery.evidence.commit()
					transportAdvanced := refreshSession.commitTransport(owner, cognitionScopeRepositoryFull, "", input, delivery.Facts)
					refreshSession.recordCheckpointProof(owner, deliveredReceipt, semantic.baselineSHA256, input, delivery.Facts)
					refreshSession.noteDeliveryChain(owner, &delivery, legacyFramed.Receipt.BodySHA256, fresh, true, transportAdvanced, assessment.RefreshReasons, estimatedTokens)
					refreshSession.recordAttestedDelivery(
						owner, true, deliveredReceipt, delivery.Attestation, markDelivered,
					)

					ledger.Append(
						root,
						repository.cfg.LedgerEnabled,
						delivery.Facts.ledgerEvent(
							time.Since(start).
								Milliseconds(),
						),
					)

					recordOverviewProofEvents(root, loaded.cfg.LedgerEnabled, input, delivery, legacyFramed)
					recordCapacityEvents(root, repository.cfg.LedgerEnabled, currentReceipt.IndexSHA256, assessment.Interruption, nil, overviewDeliveryPlan{}, nil)
					return textResult(delivery.Output)
				},
			), nil, nil
		},
	)

	mcp.AddTool(
		server,
		&mcp.Tool{
			Name:        "aoci_get_entries",
			Description: descriptions[textassets.ContractMCPGetEntriesDescription],
			InputSchema: inputSchemas["aoci_get_entries"],
		},
		func(
			ctx context.Context,
			request *mcp.CallToolRequest,
			input getEntriesIn,
		) (
			*mcp.CallToolResult,
			any,
			error,
		) {
			return guard(
				func() *mcp.CallToolResult {
					return handleGetEntriesFor(
						root,
						mcpServiceVersion,
						input,
						refreshSession,
						volumeOwner(request),
					)
				},
			), nil, nil
		},
	)

	mcp.AddTool(
		server,
		&mcp.Tool{
			Name:        "aoci_search",
			Description: descriptions[textassets.ContractMCPSearchDescription],
			InputSchema: inputSchemas["aoci_search"],
		},
		func(
			ctx context.Context,
			request *mcp.CallToolRequest,
			input searchIn,
		) (
			*mcp.CallToolResult,
			any,
			error,
		) {
			return guard(
				func() *mcp.CallToolResult {
					return handleSearchFor(
						root,
						mcpServiceVersion,
						input,
						refreshSession,
						volumeOwner(request),
					)
				},
			), nil, nil
		},
	)
}

func handleGetEntries(
	root, mcpServiceVersion string,
	input getEntriesIn,
	refreshSession *cognitionRefreshSession,
) *mcp.CallToolResult {
	return handleGetEntriesFor(root, mcpServiceVersion, input, refreshSession, volumeDeliveryOwner{})
}

func handleGetEntriesFor(
	root, mcpServiceVersion string,
	input getEntriesIn,
	refreshSession *cognitionRefreshSession,
	owner volumeDeliveryOwner,
) *mcp.CallToolResult {
	start := time.Now()

	if len(input.Paths) == 0 &&
		strings.TrimSpace(input.Dir) == "" &&
		len(input.ObjectRefs) == 0 {
		return errResult(
			errBadArgs,
			mcpMessage("mcp.entries.missing_input"),
			mcpMessage("mcp.entries.missing_input_hint"),
		)
	}

	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return failResult(fail)
	}
	if deliveryFail := pendingCognitionDeliveryFail(root, loaded.set); deliveryFail != nil {
		return failResult(deliveryFail)
	}
	if loaded.set.LayoutMode == cognition.LayoutVolumesV1 {
		return handleVolumeGetEntries(root, mcpServiceVersion, input, loaded, refreshSession, owner, start)
	}
	repository := loaded.legacyRepo()

	var builder strings.Builder

	drift := false
	count := 0

	render := func(entry *index.Entry) {
		stale, unbaselined, _ :=
			baseline.IsStaleFileWith(
				root,
				entry.RelPath,
				repository.bl,
				repository.cfg.
					LineEndingTolerance,
			)

		if stale {
			builder.WriteString(mcpMessage("mcp.entries.stale"))

			drift = true
		} else if unbaselined {
			builder.WriteString(mcpMessage("mcp.entries.unbaselined"))
		}

		builder.WriteString(
			entry.FullLine + "\n",
		)

		count++
	}

	if len(input.Paths) > 0 {
		for _, rawPath := range input.Paths {
			relativePath, err :=
				afs.NormalizeRelPath(
					rawPath,
				)
			if err != nil {
				builder.WriteString(mcpMessage(
					"mcp.entries.unsafe_path",
					errPathUnsafe,
					rawPath,
					localizeRelPathError(err),
				))

				continue
			}

			entry := index.FindEntry(
				repository.doc,
				relativePath,
			)

			if entry == nil {
				builder.WriteString(mcpMessage("mcp.entries.not_indexed", relativePath))

				hints :=
					index.FindEntriesByFilename(
						repository.doc,
						relBase(relativePath),
					)

				if len(hints) > 0 {
					paths := []string{}

					for _, hint := range hints {
						if hint.RelPath != "" {
							paths = append(
								paths,
								hint.RelPath,
							)
						}
					}

					if len(paths) > 0 {
						builder.WriteString(mcpMessage(
							"mcp.entries.same_name",
							strings.Join(paths, ", "),
						))
					}
				}

				continue
			}

			render(entry)
		}
	} else {
		directory, err :=
			afs.NormalizeRelPath(
				input.Dir,
			)
		if err != nil {
			return errResult(
				errPathUnsafe,
				mcpMessage("mcp.entries.unsafe_dir", input.Dir, localizeRelPathError(err)),
				mcpMessage("mcp.entries.unsafe_dir_hint"),
			)
		}

		directory = strings.TrimSuffix(
			directory,
			"/",
		)

		hits := []*index.Entry{}

		for _, section := range repository.doc.Sections {
			for _, entry := range section.Entries {
				if entry.RelPath == "" {
					continue
				}

				if strings.HasPrefix(
					entry.RelPath,
					directory+"/",
				) ||
					entry.RelPath ==
						directory {
					hits = append(
						hits,
						entry,
					)
				}
			}
		}

		if len(hits) > maxDirEntries {
			return errResult(
				errBadArgs,
				mcpMessage("mcp.entries.dir_limit", directory, len(hits), maxDirEntries),
				mcpMessage("mcp.entries.dir_limit_hint"),
			)
		}

		for _, entry := range hits {
			render(entry)
		}

		if len(hits) == 0 {
			builder.WriteString(mcpMessage("mcp.entries.empty_dir", directory))
		}
	}

	ledger.Append(
		root,
		repository.cfg.LedgerEnabled,
		ledger.Event{
			Op:            "get_entries",
			PathsCount:    count,
			DurationMs:    time.Since(start).Milliseconds(),
			DriftWarned:   drift,
			Source:        ledger.SourceAgent,
			AOCIToolCalls: 1,
			LocalRecalls:  1,
		},
	)

	return textResult(mcpMessage("mcp.entries.summary", count) + builder.String())
}

func handleVolumeGetEntries(root, mcpServiceVersion string, input getEntriesIn, loaded *cognitionRepoCtx, refreshSession *cognitionRefreshSession, owner volumeDeliveryOwner, start time.Time) *mcp.CallToolResult {
	volumeID := strings.ToLower(strings.TrimSpace(input.VolumeID))
	if volumeID == "" && (len(input.Paths) > 0 || input.Dir != "") {
		volumeID = "code"
	}
	if volumeID != "code" && volumeID != "database" {
		return errResult(errBadArgs, mcpMessage("mcp.entries.volume_missing_input"), mcpMessage("mcp.entries.volume_missing_input_hint"))
	}
	if volumeID == "database" && (len(input.Paths) > 0 || strings.TrimSpace(input.Dir) != "") {
		return errResult(errBadArgs, mcpMessage("mcp.entries.volume_missing_input"), mcpMessage("mcp.entries.volume_missing_input_hint"))
	}
	if volumeID == "database" {
		for _, ref := range input.ObjectRefs {
			if !cognition.IsCanonicalDatabaseRef(strings.TrimSpace(ref)) {
				return errResult(errBadArgs, mcpMessage("mcp.entries.object_ref_invalid", ref), mcpMessage("mcp.entries.volume_missing_input_hint"))
			}
		}
	}
	asset := loaded.set.Volumes[volumeID]
	if asset == nil {
		ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{Op: "get_entries", DurationMs: time.Since(start).Milliseconds(), Source: ledger.SourceAgent, AOCIToolCalls: 1, LocalRecalls: 1})
		return textResult("AOCI Entries: volume_id=" + volumeID + " asset_state=absent scope_available=false count=0\n")
	}
	refs := append([]string{}, input.ObjectRefs...)
	if volumeID == "code" {
		refs = append(refs, input.Paths...)
	}
	var hits []cognition.Object
	if strings.TrimSpace(input.Dir) != "" {
		directory, err := afs.NormalizeRelPath(input.Dir)
		if err != nil {
			return errResult(errPathUnsafe, mcpMessage("mcp.entries.unsafe_dir", input.Dir, localizeRelPathError(err)), mcpMessage("mcp.entries.unsafe_dir_hint"))
		}
		directory = strings.TrimSuffix(directory, "/")
		for _, object := range asset.Objects {
			path := strings.TrimPrefix(object.CanonicalRef, "code:")
			if path == directory || strings.HasPrefix(path, directory+"/") {
				hits = append(hits, object)
			}
		}
		if len(hits) > maxDirEntries {
			return errResult(errBadArgs, mcpMessage("mcp.entries.dir_limit", directory, len(hits), maxDirEntries), mcpMessage("mcp.entries.dir_limit_hint"))
		}
	} else {
		for _, rawRef := range refs {
			ref := strings.TrimSpace(rawRef)
			if volumeID == "code" {
				normalized, err := afs.NormalizeRelPath(strings.TrimPrefix(ref, "code:"))
				if err != nil {
					return errResult(errPathUnsafe, mcpMessage("mcp.entries.unsafe_path", errPathUnsafe, rawRef, localizeRelPathError(err)), mcpMessage("mcp.entries.volume_missing_input_hint"))
				}
				ref = codeEntryRef(root, asset, strings.TrimPrefix(rawRef, "code:"), normalized)
			}
			found := false
			for _, object := range asset.Objects {
				if object.CanonicalRef == ref {
					hits = append(hits, object)
					found = true
					break
				}
			}
			if !found {
				hits = append(hits, cognition.Object{VolumeID: volumeID, CanonicalRef: ref})
			}
		}
	}
	var builder strings.Builder
	count := 0
	for _, object := range hits {
		if object.Entry == nil {
			builder.WriteString(mcpMessage("mcp.entries.object_ref_not_indexed", object.VolumeID, wireObjectRef(object.CanonicalRef)))
			continue
		}
		builder.WriteString("[volume_id=" + object.VolumeID + " object_ref=" + wireObjectRef(object.CanonicalRef) + "] " + object.Entry.FullLine + "\n")
		count++
	}
	ledger.Append(root, loaded.cfg.LedgerEnabled, ledger.Event{Op: "get_entries", PathsCount: count, DurationMs: time.Since(start).Milliseconds(), Source: ledger.SourceAgent, AOCIToolCalls: 1, LocalRecalls: count})
	return textResult(mcpMessage("mcp.entries.summary", count) + builder.String() +
		sessionCognitionSuffixFor(root, mcpServiceVersion, loaded.set, refreshSession, owner))
}

// codeEntryRef resolves a requested Code path to the identity it names. The
// path exactly as sent comes first: a file name may end in a space or hold a
// backslash, and such a file is its own object. Normalization (trimming,
// backslash as separator, dot segments) only serves a request that names no
// other file. A path with a ".." segment, or one that passes through a
// symbolic link, is no Git path and is answered as sent, so a request is
// never answered with another file's Entry and the probe never looks
// outside the repository.
func codeEntryRef(root string, asset *cognition.Asset, literal, normalized string) string {
	if literal == normalized {
		return "code:" + normalized
	}
	for _, object := range asset.Objects {
		if object.CanonicalRef == "code:"+literal {
			return object.CanonicalRef
		}
	}
	for _, part := range strings.Split(filepath.ToSlash(filepath.FromSlash(literal)), "/") {
		if part == ".." {
			return "code:" + literal
		}
	}
	literalInfo, literalState := rootedLstat(root, literal)
	switch literalState {
	case rootedThroughLink:
		return "code:" + literal
	case rootedMissing:
		return "code:" + normalized
	}
	normalizedInfo, normalizedState := rootedLstat(root, normalized)
	if normalizedState != rootedFound || !os.SameFile(literalInfo, normalizedInfo) {
		return "code:" + literal
	}
	return "code:" + normalized
}

const (
	rootedFound = iota
	rootedMissing
	rootedThroughLink
)

// rootedLstat looks a repository-relative path up one segment at a time,
// never folding a segment and never following a symbolic link on the way,
// so the probe can neither reach nor report anything outside the root.
func rootedLstat(root, rel string) (os.FileInfo, int) {
	parts := strings.Split(filepath.FromSlash(rel), string(filepath.Separator))
	current := root
	var info os.FileInfo
	for position, part := range parts {
		if part == "" || part == "." {
			continue
		}
		current += string(filepath.Separator) + part
		found, err := os.Lstat(current)
		if err != nil {
			return nil, rootedMissing
		}
		if found.Mode()&os.ModeSymlink != 0 && position < len(parts)-1 {
			return nil, rootedThroughLink
		}
		info = found
	}
	if info == nil {
		return nil, rootedMissing
	}
	return info, rootedFound
}

// wireObjectRef spells an object identity in an answer line. The line is
// "[volume_id=<v> object_ref=<ref>] <Entry>", read to the first "] ", so an
// identity holding "]", a quote, a backslash, or a control character would
// let a reader cut it in the wrong place; such an identity is written as a
// JSON string, which a reader recognises by the opening quote. Every other
// identity, which is nearly every one, is written as it always was.
func wireObjectRef(ref string) string {
	if !strings.ContainsAny(ref, "]\"\\") && !strings.ContainsFunc(ref, unicode.IsControl) {
		return ref
	}
	quoted, err := json.Marshal(ref)
	if err != nil {
		return ref
	}
	return string(quoted)
}

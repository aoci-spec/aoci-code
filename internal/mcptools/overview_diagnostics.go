package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The SDK validates arguments before the typed handler. This receiving
// boundary observes its schema errors without running the semantic scorer.
func overviewSchemaDiagnostics(root string, enabled bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, request)
			params, ok := request.GetParams().(*mcp.CallToolParamsRaw)
			if !ok || method != "tools/call" || params.Name != "aoci_overview" {
				return result, err
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(params.Arguments, &fields) != nil || fields["model_cognition_attestation"] == nil {
				return result, err
			}
			call, ok := result.(*mcp.CallToolResult)
			if !ok || call.GetError() == nil || !strings.HasPrefix(call.GetError().Error(), "validating \"arguments\":") {
				return result, err
			}
			call.Content = nil
			call.SetError(fmt.Errorf("%s; %s", call.GetError(), mcpMessage("overview.attestation.schema_expected")))
			ledger.Append(root, enabled, ledger.Event{Op: "overview_attestation_schema_rejected", Source: ledger.SourceAgent, Result: "schema_rejected"})
			return result, err
		}
	}
}

// compactToolListing shows a Host the advertised schemas on tools/list while
// every call is still validated against the closed schema its tool registered.
// The SDK lists the registered *mcp.Tool values themselves, so each replaced
// tool is a copy and the registration is never touched.
func compactToolListing(advertised map[string]any) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, request)
			listed, ok := result.(*mcp.ListToolsResult)
			if err != nil || method != "tools/list" || !ok || len(advertised) == 0 {
				return result, err
			}
			copied := *listed
			copied.Tools = make([]*mcp.Tool, len(listed.Tools))
			for index, tool := range listed.Tools {
				schema, replace := advertised[tool.Name]
				if !replace || tool == nil {
					copied.Tools[index] = tool
					continue
				}
				shown := *tool
				shown.InputSchema = schema
				copied.Tools[index] = &shown
			}
			return &copied, nil
		}
	}
}

func recordOverviewProofEvents(root string, enabled bool, input overviewIn, delivery overviewRendered, body framedOverviewBody) {
	chain := delivery.Facts.ChainID
	if delivery.Facts.DeliveryMode == overviewDeliveryFull || delivery.Facts.DeliveryMode == overviewDeliveryDelta ||
		(chunkedDeliveryMode(delivery.Facts.DeliveryMode) && strings.HasSuffix(delivery.Output, body.Receipt.EndMarker+"\n")) {
		ledger.Append(root, enabled, ledger.Event{Op: "overview_delivery_completed", Source: ledger.SourceAgent, IndexSHA256: delivery.Facts.IndexSHA256, Result: "completed", DeliveryChainID: chain})
	}
	// The status the delivery settled on, not the raw confirmation: one the
	// handler downgraded (a stale or partial delivery) is no accepted
	// confirmation in the audit trail (audit G3-10).
	if input.HostConfirmation != nil && delivery.Facts.HostDeliveryStatus == hostDeliveryConfirmed {
		ledger.Append(root, enabled, ledger.Event{Op: "overview_host_confirmation_accepted", Source: ledger.SourceAgent, IndexSHA256: delivery.Facts.IndexSHA256, Result: "accepted", DeliveryChainID: chain})
	}
}

// recordCapacityEvents writes the Host-capacity facts one request produced: the
// interruption its compaction declaration recorded and the stop it received.
func recordCapacityEvents(root string, enabled bool, indexSHA256 string, interruption *hostCapacityInterruption, stop *hostCapacityFacts, plan overviewDeliveryPlan, reasons []string) {
	if interruption != nil {
		completed := false
		result := interruption.Result
		if result == "" {
			result = machinecontract.OverviewFallbackHostContextCapacityExceeded
		}
		ledger.Append(root, enabled, ledger.Event{
			Op: "overview_delivery_interrupted", Source: ledger.SourceAgent, IndexSHA256: indexSHA256,
			DeliveryChainID: interruption.ChainID, ChunkIndex: interruption.ChunksServed, ChunkCount: interruption.ChunkCount,
			DeliveryCompleted: &completed, EstimatedTokens: interruption.EstimatedTokens, RefreshEventID: interruption.EventID,
			RefreshReasons: []string{machinecontract.RefreshReasonContextCompaction}, Result: result,
			FallbackReason: interruption.FallbackReason,
		})
	}
	if stop != nil {
		fallbackReason := stop.CompactionReloadReason
		if fallbackReason == "" {
			fallbackReason = machinecontract.OverviewFallbackHostContextCapacityExceeded
		}
		result := fmt.Sprintf("capacity_stop failed_estimated_tokens=%d interrupted_chunks=%d/%d interruptions=%d",
			stop.FailedEstimatedTokens, stop.InterruptedChunksServed, stop.InterruptedChunkCount, stop.Interruptions)
		if fallbackReason == machinecontract.OverviewFallbackCapacityTrackingSaturated {
			result = fmt.Sprintf("capacity_stop reason=%s tracked_hosts=%d", fallbackReason, capacityOwnerMax)
		}
		ledger.Append(root, enabled, ledger.Event{
			Op: "overview_capacity_stop", Source: ledger.SourceAgent, IndexSHA256: indexSHA256,
			DeliveryMode: machinecontract.OverviewDeliveryModeCapacityStop, FallbackReason: fallbackReason,
			EstimatedTokens: plan.EstimatedTokens, ChunkCount: plan.ChunkCount, EntryCount: plan.EntryCount,
			DeliveryChainID: stop.InterruptedDeliveryChainID, RefreshReasons: reasons, AOCIToolCalls: 1,
			Result: result,
		})
	}
}

// recordOverviewContinuationRejected writes one Ledger row when a continuation
// request is rejected by the server for a cursor or snapshot fault (#235). When
// the delivery is known it carries delivery_chain_id, chunk_index (chunks
// already served for that delivery), and chunk_count; when the delivery cannot
// be identified (e.g. damaged ID segment, missing prefix, oversized, expired,
// evicted, or unretained v1 cursor) it carries fail_code and the current
// index_sha256 only. It never records cursor bytes, file paths, or bodies.
func recordOverviewContinuationRejected(root string, enabled bool, indexSHA256, chainID string, chunkIndex, chunkCount int, failCode, fallbackReason string) {
	if !isNonCapacityContinuationFault(failCode) {
		return
	}
	ledger.Append(root, enabled, ledger.Event{
		Op:              "overview_continuation_rejected",
		Source:          ledger.SourceAgent,
		Result:          ledger.ResultRejected,
		FailCode:        failCode,
		FallbackReason:  fallbackReason,
		DeliveryChainID: chainID,
		ChunkIndex:      chunkIndex,
		ChunkCount:      chunkCount,
		IndexSHA256:     indexSHA256,
		AOCIToolCalls:   1,
	})
}

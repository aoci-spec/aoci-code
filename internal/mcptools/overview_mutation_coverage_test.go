package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func latestContinuationRejectedEvent(t *testing.T, root string) ledger.Event {
	t.Helper()
	var last ledger.Event
	found := false
	for _, ev := range overviewProofEvents(t, root) {
		if ev.Op == "overview_continuation_rejected" {
			last = ev
			found = true
		}
	}
	if !found {
		t.Fatal("missing overview_continuation_rejected ledger event")
	}
	return last
}

// Kills N01b (overview_cursor_out_of_order) and N01c (overview_chunk_tokens_changed)
// on the unretained live v1 continuation path: both must record an
// overview_continuation_rejected Ledger row and mark the open compaction
// attempt damaged so the next compaction reload is exempted.
func TestMutationCoverageN01bN01cOutOfOrderAndChunkTokensChanged(t *testing.T) {
	for _, tc := range []struct {
		name         string
		wantFailCode string
		mutateV1     func(t *testing.T, cur string) string
	}{
		{
			name:         "N01b_overview_cursor_out_of_order",
			wantFailCode: "overview_cursor_out_of_order",
			mutateV1: func(t *testing.T, cur string) string {
				parts := strings.Split(cur, ":")
				if len(parts) != 4 {
					t.Fatalf("expected 4-part v1 cursor, got %q", cur)
				}
				// Ordinal 1 belongs to chunk 0 (chunkIndex == 0 <= 0 -> out_of_order).
				parts[2] = "1"
				return strings.Join(parts, ":")
			},
		},
		{
			name:         "N01c_overview_chunk_tokens_changed",
			wantFailCode: "overview_chunk_tokens_changed",
			mutateV1: func(t *testing.T, cur string) string {
				parts := strings.Split(cur, ":")
				if len(parts) != 4 {
					t.Fatalf("expected 4-part v1 cursor, got %q", cur)
				}
				origTokens, err := strconv.Atoi(parts[1])
				if err != nil {
					t.Fatalf("parse chunk_tokens in v1 cursor %q: %v", cur, err)
				}
				parts[1] = strconv.Itoa(origTokens + 1000)
				return strings.Join(parts, ":")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chunkSessionRepo(t)
			session := newCognitionRefreshSession()
			session.deliveries.maxBytes = 1

			ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
			cur, _ := ev1["next_cursor"].(string)
			if cur == "" || strings.HasPrefix(cur, "v2:") {
				t.Fatalf("expected unretained v1 cursor, got %q", cur)
			}
			bad := tc.mutateV1(t, cur)

			res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: bad})
			if !res.IsError || !strings.Contains(resText(t, res), tc.wantFailCode) {
				t.Fatalf("%s: expected %q, got err=%v text=%s", tc.name, tc.wantFailCode, res.IsError, resText(t, res))
			}
			ev := latestContinuationRejectedEvent(t, root)
			if ev.FailCode != tc.wantFailCode {
				t.Fatalf("%s: ledger fail_code = %q, want %q (ev=%+v)", tc.name, ev.FailCode, tc.wantFailCode, ev)
			}

			ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
			if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || session.anyCapacityVerdict() != nil {
				t.Fatalf("%s: ev2 must be exempted after %s: ev2=%+v cap=%+v", tc.name, tc.wantFailCode, ev2, session.anyCapacityVerdict())
			}
		})
	}
}

// Kills N04: replaying an already-served chunk (chunkIndex == ChunksServed,
// not strictly greater) must NOT clear NonCapacityFault on the open compaction
// attempt.
func TestMutationCoverageN04ReplayOfServedChunkDoesNotClearFault(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	cur1, _ := ev1["next_cursor"].(string)
	ch2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur1}))
	if int(ch2["chunk_index"].(float64)) != 2 {
		t.Fatalf("expected chunk 2, got %+v", ch2)
	}
	cur2, _ := ch2["next_cursor"].(string)
	if cur2 == "" {
		t.Fatalf("expected >= 3 chunks in fixture: %+v", ch2)
	}

	// Damage the attempt at ChunksServed == 2.
	rej := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur2)})
	if !rej.IsError || !strings.Contains(resText(t, rej), "overview_cursor_chain_mismatch") {
		t.Fatalf("expected overview_cursor_chain_mismatch, got err=%v text=%s", rej.IsError, resText(t, rej))
	}

	// Replay cur1 -> re-serves chunk 2 (chunkIndex == 2 == ChunksServed).
	replay, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur1}))
	if int(replay["chunk_index"].(float64)) != 2 {
		t.Fatalf("expected replayed chunk 2, got %+v", replay)
	}

	// The fault must still stand, so ev2 is exempted rather than capacity_stop.
	ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
	if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || session.anyCapacityVerdict() != nil {
		t.Fatalf("N04: replaying an already-served chunk cleared NonCapacityFault: ev2=%+v cap=%+v", ev2, session.anyCapacityVerdict())
	}
	found := false
	for _, ev := range readLedgerOps(t, root) {
		if ev["op"] == "overview_delivery_interrupted" && ev["refresh_event_id"] == "ev2" {
			if ev["result"] != "overview_cursor_chain_mismatch" {
				t.Fatalf("N04: expected interruption result overview_cursor_chain_mismatch, got %v", ev["result"])
			}
			found = true
		}
	}
	if !found {
		t.Fatal("N04: missing overview_delivery_interrupted row for ev2")
	}
}

// Kills N19: on a Legacy-monolithic layout, a rejected continuation cursor
// must record an overview_continuation_rejected Ledger row and mark the open
// compaction attempt damaged so the next compaction reload is exempted.
func TestMutationCoverageN19LegacyLayoutCursorRejectionMarksAndLogs(t *testing.T) {
	root := t.TempDir()
	cfg := legacyTestConfig()
	cfg.IndexPath = "aoci.txt"
	cfg.LedgerEnabled = true
	cfg.OverviewDelivery.ChunkTokens = machinecontract.OverviewChunkTokensMin
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	var idx strings.Builder
	idx.WriteString("#====Legacy mutation fixture====\n#Locale: zh-CN\n===" + filepath.ToSlash(root) + "/===\n")
	for ordinal := 1; ordinal <= 400; ordinal++ {
		name := fmt.Sprintf("file-%04d.go", ordinal)
		if err := os.WriteFile(filepath.Join(root, name), []byte("package demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&idx, "%s[XUT5T]: F:preserve legacy object %04d across continuation rejection | R:- | A:- | S:-\n", name, ordinal)
	}
	if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(idx.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}

	client := connectMCPClient(t, root)
	firstText := callVolumeTool(t, client, "aoci_overview", map[string]any{
		"refresh_reasons":  []string{"context_compaction"},
		"refresh_event_id": "legacy-ev1",
	})
	prefix, _, ok := strings.Cut(firstText, "\n"+overviewChunkBodyMarker+"\n")
	if !ok {
		t.Fatalf("expected chunked legacy delivery: %.200s", firstText)
	}
	var firstMeta map[string]any
	if err := json.Unmarshal([]byte(prefix), &firstMeta); err != nil {
		t.Fatal(err)
	}
	cur, _ := firstMeta["next_cursor"].(string)
	wantIndexSHA, _ := firstMeta["index_sha256"].(string)
	if cur == "" {
		t.Fatalf("missing legacy next_cursor: %+v", firstMeta)
	}

	rejRes, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "aoci_overview",
		Arguments: map[string]any{"cursor": flipCursorHex(cur)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rejRes.IsError || !strings.Contains(resText(t, rejRes), "overview_cursor_chain_mismatch") {
		t.Fatalf("N19: expected overview_cursor_chain_mismatch, got err=%v text=%s", rejRes.IsError, resText(t, rejRes))
	}

	ev := latestContinuationRejectedEvent(t, root)
	if ev.FailCode != "overview_cursor_chain_mismatch" || ev.IndexSHA256 != wantIndexSHA {
		t.Fatalf("N19: unexpected legacy continuation_rejected event: %+v (want index_sha256=%s)", ev, wantIndexSHA)
	}

	ev2Text := callVolumeTool(t, client, "aoci_overview", map[string]any{
		"refresh_reasons":  []string{"context_compaction"},
		"refresh_event_id": "legacy-ev2",
	})
	if !strings.Contains(ev2Text, `"continuation_required":true`) || strings.Contains(ev2Text, "capacity_stop") {
		t.Fatalf("N19: legacy ev2 must be exempted and deliver chunk 1, got %.240s", ev2Text)
	}
}

// Kills N16 (live-path cognition_snapshot_changed) and N17 (live-path
// governance_snapshot_changed) on unretained v1 continuations.
func TestMutationCoverageN16N17LivePathSnapshotRejectionsMarkAndLog(t *testing.T) {
	for _, tc := range []struct {
		name          string
		wantFallback  string
		targetRelPath string
		appendBytes   []byte
	}{
		{
			name:          "N16_live_path_cognition_snapshot_changed",
			wantFallback:  "cognition_snapshot_changed",
			targetRelPath: "aoci.code.txt",
			appendBytes:   []byte("\n"),
		},
		{
			name:          "N17_live_path_governance_snapshot_changed",
			wantFallback:  "governance_snapshot_changed",
			targetRelPath: "entry-000.go",
			appendBytes:   []byte("// mid-chain live governance drift\n"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chunkSessionRepo(t)
			session := newCognitionRefreshSession()
			session.deliveries.maxBytes = 1

			ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
			cur, _ := ev1["next_cursor"].(string)
			if cur == "" || strings.HasPrefix(cur, "v2:") {
				t.Fatalf("expected unretained v1 cursor, got %q", cur)
			}

			targetPath := filepath.Join(root, tc.targetRelPath)
			orig, err := os.ReadFile(targetPath)
			if err != nil {
				t.Fatal(err)
			}
			hookFired := false
			origHook := overviewRenderedHook
			overviewRenderedHook = func() {
				if hookFired {
					return
				}
				hookFired = true
				_ = os.WriteFile(targetPath, append(append([]byte{}, orig...), tc.appendBytes...), 0o644)
			}
			t.Cleanup(func() {
				overviewRenderedHook = origHook
				_ = os.WriteFile(targetPath, orig, 0o644)
			})

			res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur})
			if !hookFired || !res.IsError || !strings.Contains(resText(t, res), "cognition_snapshot_unavailable") {
				t.Fatalf("%s: expected cognition_snapshot_unavailable: fired=%v err=%v text=%s", tc.name, hookFired, res.IsError, resText(t, res))
			}

			ev := latestContinuationRejectedEvent(t, root)
			if ev.FailCode != "overview_snapshot_changed" || ev.FallbackReason != tc.wantFallback {
				t.Fatalf("%s: unexpected ledger row: %+v (want fallback=%q)", tc.name, ev, tc.wantFallback)
			}

			// Restore file and confirm ev2 is exempted.
			if err := os.WriteFile(targetPath, orig, 0o644); err != nil {
				t.Fatal(err)
			}
			ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
			if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || session.anyCapacityVerdict() != nil {
				t.Fatalf("%s: ev2 must be exempted after live snapshot rejection: ev2=%+v cap=%+v", tc.name, ev2, session.anyCapacityVerdict())
			}
		})
	}
}

// Kills N14: a continuation request that fell back from a retained v2 delivery
// to the live path and found its delivery replaced while falling back must
// record overview_continuation_rejected and mark the open attempt damaged.
func TestMutationCoverageN14ReplacedWhileFallingBackMarksAndLogs(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	cur, _ := ev1["next_cursor"].(string)
	if !strings.HasPrefix(cur, "v2:") {
		t.Fatalf("expected v2 cursor, got %q", cur)
	}
	// Make proofFits return false so serveVolumeDelivery drops entry and falls
	// back to the live path with selected == entry.id and input.Cursor != "".
	session.deliveries.maxBytes = session.deliveries.bytes

	hookFired := false
	origHook := overviewLiveFallbackHook
	overviewLiveFallbackHook = func() {
		if hookFired {
			return
		}
		hookFired = true
		session.deliveries.maxBytes = 1
		// Supersede the delivery in currentDeliveries while keeping a pending
		// compaction attempt open for "host".
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all"})
	}
	t.Cleanup(func() { overviewLiveFallbackHook = origHook })

	res := sessionOverview(t, root, session, "host", overviewIn{
		Scope:  "all",
		Cursor: cur,
		ModelAttestation: &overviewModelAttestation{
			Version: modelCognitionAttestationV1,
		},
	})
	if !hookFired || !res.IsError || !strings.Contains(resText(t, res), "overview_session_unavailable_restart_required") {
		t.Fatalf("N14: expected restart_required after fallback replacement: fired=%v err=%v text=%s", hookFired, res.IsError, resText(t, res))
	}

	ev := latestContinuationRejectedEvent(t, root)
	if ev.FailCode != "overview_session_unavailable_restart_required" {
		t.Fatalf("N14: unexpected ledger event: %+v", ev)
	}

	ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
	if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || session.anyCapacityVerdict() != nil {
		t.Fatalf("N14: ev2 must be exempted after fallback replacement: ev2=%+v cap=%+v", ev2, session.anyCapacityVerdict())
	}
}

// Kills N18: inside serveVolumeDelivery, when the retained delivery was
// evicted or superseded while waiting for refresh.mu, a continuation call
// must record overview_continuation_rejected and mark the open attempt damaged.
func TestMutationCoverageN18DeliveryGoneWhileWaitingMarksAndLogs(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	cur, _ := ev1["next_cursor"].(string)
	parts := strings.Split(cur, ":")
	if len(parts) != overviewDeliveryV2Parts || parts[0] != "v2" {
		t.Fatalf("expected %d-part v2 cursor, got %q", overviewDeliveryV2Parts, cur)
	}
	owner := volumeDeliveryOwner{direct: "host"}
	entry := session.deliveries.lookup(parts[1], owner)
	if entry == nil {
		t.Fatal("expected retained delivery entry")
	}
	legacy, err := entry.decode(cur)
	if err != nil {
		t.Fatalf("entry.decode: %v", err)
	}
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		t.Fatalf("loadCognitionCtx: %+v", fail)
	}

	// Remove the entry from the store right before serveVolumeDelivery locks
	// refresh.mu, hitting !refresh.deliveries.holds(entry) deterministically.
	session.deliveries.remove(entry)
	res := serveVolumeDelivery(root, overviewIn{Scope: "all", Cursor: legacy}, loaded, session, entry, time.Now())
	if res == nil || !res.IsError || !strings.Contains(resText(t, res), "overview_session_unavailable_restart_required") {
		t.Fatalf("N18: expected restart_required, got %+v", res)
	}

	ev := latestContinuationRejectedEvent(t, root)
	if ev.FailCode != "overview_session_unavailable_restart_required" || ev.IndexSHA256 != entry.ctx.ScopeIdentity {
		t.Fatalf("N18: unexpected ledger event: %+v (want index_sha256=%s)", ev, entry.ctx.ScopeIdentity)
	}

	ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
	if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || session.anyCapacityVerdict() != nil {
		t.Fatalf("N18: ev2 must be exempted after delivery-gone-while-waiting: ev2=%+v cap=%+v", ev2, session.anyCapacityVerdict())
	}
}

// Kills N23: when a malformed v2 cursor (len(parts) != overviewDeliveryV2Parts) still identifies a
// known retained delivery, the overview_continuation_rejected Ledger row must
// record the delivery's ScopeIdentity rather than the request scope's
// ScopeIdentity.
func TestMutationCoverageN23MalformedCursorUsesKnownDeliveryScopeIdentity(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	allMeta, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	allScopeID, _ := allMeta["index_sha256"].(string)
	cur, _ := allMeta["next_cursor"].(string)
	parts := strings.Split(cur, ":")
	if len(parts) != overviewDeliveryV2Parts || parts[0] != "v2" {
		t.Fatalf("expected %d-part v2 cursor, got %q", overviewDeliveryV2Parts, cur)
	}

	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		t.Fatalf("loadCognitionCtx: %+v", fail)
	}
	codeView, err := loaded.set.Scope("code")
	if err != nil {
		t.Fatalf("Scope(code): %v", err)
	}
	if codeView.ScopeIdentity == allScopeID {
		t.Fatalf("test precondition failed: code and all scope identities must differ (%s)", allScopeID)
	}

	// Truncated v2 cursor (len(parts) == 3 != overviewDeliveryV2Parts) carrying the known scope=all
	// delivery ID, submitted on a scope=code request.
	res := sessionOverview(t, root, session, "host", overviewIn{
		Scope:  "code",
		Cursor: "v2:" + parts[1] + ":truncated",
	})
	if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
		t.Fatalf("N23: expected overview_cursor_invalid, got err=%v text=%s", res.IsError, resText(t, res))
	}

	ev := latestContinuationRejectedEvent(t, root)
	if ev.FailCode != "overview_cursor_invalid" || ev.IndexSHA256 != allScopeID || ev.IndexSHA256 == codeView.ScopeIdentity ||
		!strings.HasPrefix(ev.DeliveryChainID, "chain-") || ev.ChunkIndex != 1 || ev.ChunkCount < 2 {
		t.Fatalf("N23: malformed-cursor row must use known delivery scope identity %s (not %s): %+v",
			allScopeID, codeView.ScopeIdentity, ev)
	}
}

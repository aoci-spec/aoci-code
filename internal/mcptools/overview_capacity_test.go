package mcptools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func compactionReload(scope, event string) overviewIn {
	return overviewIn{Scope: scope, RefreshReasons: []string{machinecontract.RefreshReasonContextCompaction}, RefreshEventID: event}
}

func capacityStopFacts(t *testing.T, text string) map[string]string {
	t.Helper()
	if strings.Contains(text, "<<<AOCI_OVERVIEW_BODY_BEGIN") || strings.Contains(text, overviewChunkBodyMarker) {
		t.Fatalf("a capacity stop must carry no body:\n%s", text)
	}
	facts := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if key, value, ok := strings.Cut(line, ": "); ok {
			facts[key] = value
		}
	}
	return facts
}

func readLedgerOps(t *testing.T, root string) []map[string]any {
	t.Helper()
	file, err := os.Open(filepath.Join(root, ".aoci", "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var events []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var event map[string]any
		if json.Unmarshal(scanner.Bytes(), &event) == nil {
			events = append(events, event)
		}
	}
	return events
}

// The #114 loop: a compaction reload that is itself compacted before any
// attested delivery consumes it proves the Whole-Index does not fit. The next
// reload answers the capacity stop instead of another chain, every later one
// does too, and nothing else the Host can hold is withheld.
func TestCompactionReloadInterruptedByCompactionAnswersTheCapacityStop(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-1")))
	if first["continuation_required"] != true || int(first["chunk_count"].(float64)) < 2 {
		t.Fatalf("the fixture must chunk: %+v", first)
	}
	failedTokens := int(first["estimated_tokens"].(float64))

	stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-2"))))
	for key, want := range map[string]string{
		"delivery_mode":                    machinecontract.OverviewDeliveryModeCapacityStop,
		"fallback_reason":                  machinecontract.OverviewFallbackHostContextCapacityExceeded,
		"completed":                        "false",
		"continuation_required":            "false",
		"full_text_included":               "false",
		"refresh_status":                   machinecontract.RefreshStatusNotRequired,
		"cognition_state":                  cognitionStateUncertain,
		"model_full_cognition_reliable":    "false",
		"delivery_guidance":                machinecontract.OverviewDeliveryGuidanceSourceBound,
		"capacity_interruptions":           "1",
		"capacity_failed_estimated_tokens": fmt.Sprint(failedTokens),
		"interrupted_chunks_served":        "1",
		"chunk_count":                      fmt.Sprint(int(first["chunk_count"].(float64))),
	} {
		if stop[key] != want {
			t.Fatalf("stop %s = %q, want %q\n%v", key, stop[key], want, stop)
		}
	}
	if !strings.HasPrefix(stop["interrupted_delivery_chain_id"], "chain-") || stop["next_action"] == "" {
		t.Fatalf("stop must name the interrupted chain and the next action: %v", stop)
	}

	// check_only now reports the plan and the verdict before any transfer.
	var checkpoint overviewCheckpointEnvelope
	if err := json.Unmarshal([]byte(resText(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", CheckOnly: true}))), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint.DeliveryPlan == nil || checkpoint.DeliveryPlan.ChunkCount < 2 || checkpoint.DeliveryPlan.EstimatedTokens != failedTokens ||
		checkpoint.HostCapacity == nil || !checkpoint.HostCapacity.Verdict ||
		checkpoint.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop {
		t.Fatalf("check_only plan or capacity: plan=%+v capacity=%+v", checkpoint.DeliveryPlan, checkpoint.HostCapacity)
	}

	// Every later compaction reload stops at once; the stop opened no attempt,
	// so the interruption count stays where the evidence put it.
	again := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-3"))))
	if again["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop || again["capacity_interruptions"] != "1" {
		t.Fatalf("a later reload must stop without a new interruption: %v", again)
	}

	// An explicit Overview with no compaction pending still delivers in full.
	explicit, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	if int(explicit["chunk_index"].(float64)) != 1 {
		t.Fatalf("an explicit request must start the chain: %+v", explicit)
	}

	// A smaller scope still fits, and still delivers; being a scoped read, it
	// opens no reload attempt, so it can never lower the verdict.
	meta := resText(t, sessionOverview(t, root, session, "host", compactionReload("meta", "compact-4")))
	if strings.Contains(meta, "delivery_mode: "+machinecontract.OverviewDeliveryModeCapacityStop) || !strings.Contains(meta, "<<<AOCI_OVERVIEW_BODY_BEGIN/v1 scope=meta>>>") {
		t.Fatalf("a scope below the verdict must deliver:\n%s", meta)
	}
	if session.anyCompactionAttempt() != nil {
		t.Fatalf("a scoped delivery opened a reload attempt: %+v", session.anyCompactionAttempt())
	}
	// compact-4 is still pending, so the complete scope stops again, and the
	// interruption count has not moved.
	pending := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"})))
	if pending["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop || pending["capacity_interruptions"] != "1" {
		t.Fatalf("a pending compaction over the verdict must stop: %v", pending)
	}

	var sawChunk, sawInterruption, sawStop bool
	for _, event := range readLedgerOps(t, root) {
		switch event["op"] {
		case "overview":
			if event["delivery_chain_id"] != nil && event["chunk_index"] != nil && event["delivery_completed"] != nil {
				sawChunk = true
			}
		case "overview_delivery_interrupted":
			sawInterruption = event["delivery_chain_id"] == stop["interrupted_delivery_chain_id"] && event["chunk_index"] == float64(1)
		case "overview_capacity_stop":
			sawStop = event["delivery_mode"] == machinecontract.OverviewDeliveryModeCapacityStop
		}
	}
	if !sawChunk || !sawInterruption || !sawStop {
		t.Fatalf("ledger chain facts: chunk=%v interruption=%v stop=%v", sawChunk, sawInterruption, sawStop)
	}
}

// Only a reload that started under a declared compaction can prove the
// verdict: the session's first delivery being compacted proves nothing about
// a fresh context, and a reload that an attested delivery consumed is over.
func TestOnlyAnInterruptedCompactionReloadIsAVerdict(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	reload, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-1")))
	if int(reload["chunk_index"].(float64)) != 1 {
		t.Fatalf("compacting the first delivery must not stop the reload: %+v", reload)
	}

	// The reload's events are consumed (as a confirmed, attested delivery
	// would consume them), so the next compaction starts clean.
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		t.Fatal(fail)
	}
	view, err := loaded.set.Scope("all")
	if err != nil {
		t.Fatal(err)
	}
	session.mu.Lock()
	session.markDeliveryAttempt(receiptWithState(session.deliveredReceipt(newVolumeCognitionReceipt(root, "session-test", loaded.set, view), ""), cognitionStateValid, true))
	session.mu.Unlock()
	next, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-2")))
	if int(next["chunk_index"].(float64)) != 1 {
		t.Fatalf("a consumed reload is not an interruption: %+v", next)
	}

	// The same event declared again is not a new compaction.
	repeat, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-2")))
	if int(repeat["chunk_index"].(float64)) != 1 || session.anyCapacityVerdict() != nil {
		t.Fatalf("a repeated event id must not count: %+v capacity=%+v", repeat, session.anyCapacityVerdict())
	}
}

// A proof half for the reload's body closes the attempt: the Host held every
// chunk, so the next compaction is ordinary and its reload delivers.
func TestProofForTheReloadBodyClosesTheAttempt(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()
	first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-1")))
	cursor, _ := first["next_cursor"].(string)
	for cursor != "" {
		next, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cursor}))
		cursor, _ = next["next_cursor"].(string)
	}
	confirmation := &overviewHostConfirmation{
		Version: overviewDeliveryReceiptV1, BodySHA256: first["body_sha256"].(string),
		BodyBytes: int(first["body_utf8_bytes"].(float64)), EndMarkerObserved: true,
	}
	proof := resText(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", HostConfirmation: confirmation}))
	if !strings.Contains(proof, "host_delivery_status: host_delivery_confirmed") {
		t.Fatalf("confirmation not accepted:\n%.600s", proof)
	}
	if session.anyCompactionAttempt() != nil {
		t.Fatalf("a proof half left the attempt open: %+v", session.anyCompactionAttempt())
	}
	reload, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-2")))
	if int(reload["chunk_index"].(float64)) != 1 || session.anyCapacityVerdict() != nil {
		t.Fatalf("a proven transport is not an interruption: %+v capacity=%+v", reload, session.anyCapacityVerdict())
	}
}

// The stop answers fresh requests only: continuing a chain the Host already
// holds a cursor for, or submitting proof for it, is served as before.
func TestCapacityStopAnswersOnlyFreshRequests(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()
	first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-1")))
	capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-2"))))
	cursor, _ := first["next_cursor"].(string)
	if cursor == "" {
		t.Fatal("first chunk has no cursor")
	}
	second, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cursor}))
	if int(second["chunk_index"].(float64)) != 2 {
		t.Fatalf("a held cursor must continue its chain: %+v", second)
	}
}

func TestCompactionInvalidatesEarlierProofAndDeltaBase(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("capacity_stop_%t", stop), func(t *testing.T) {
			root, _ := deltaVolumesFixture(t, 10)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.LedgerEnabled = true
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			fixture := transportProofFixtureForRoot(t, root)
			const owner = "compacted-host"
			fixture.prove(owner, overviewIn{})
			proof := fixture.prove(owner, fixture.both)
			if overviewMetadataValue(t, proof, "model_full_cognition_reliable") != "true" {
				t.Fatal("fixture must first establish a reliable delivery")
			}
			if stop {
				fixture.prove(owner, compactionReload("all", "compact-1"))
				capacity := capacityStopFacts(t, fixture.prove(owner, compactionReload("all", "compact-2")))
				if capacity["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
					t.Fatalf("fixture must reach the stop: %v", capacity)
				}
				checkpoint := checkpointV2ForTest(t, root, fixture.session, owner, overviewIn{})
				assertCheckpointSourceBound(t, checkpoint.Assessment)
			} else {
				checkpointV2ForTest(t, root, fixture.session, owner, compactionReload("all", "compact-1"))
			}

			generation := fixture.session.generation
			compactionPending := fixture.session.compactionPending()
			old := fixture.both
			old.CognitionStateVersion = machinecontract.CognitionStateV2
			eventsBefore := len(overviewProofEvents(t, root))
			late := fixture.prove(owner, old)
			state := cognitionStateV2MetadataForTest(t, late)
			if overviewMetadataValue(t, late, "host_delivery_status") != hostDeliveryIncomplete ||
				state.CurrentSystemCognitionReliable ||
				fixture.session.generation != generation || fixture.session.compactionPending() != compactionPending {
				t.Errorf("old confirmation changed the host status or consumed compaction: host=%s generation=%d pending=%t",
					overviewMetadataValue(t, late, "host_delivery_status"), fixture.session.generation, fixture.session.compactionPending())
			}
			grade := overviewMetadataValue(t, late, "model_attestation")
			const reason = "stale_pre_compaction_delivery"
			if grade != modelAttestationFail || state.StrictAttestationVerified || state.ModelCognitionUsable ||
				len(state.StrictAttestationFailureReasons) != 1 || state.StrictAttestationFailureReasons[0] != reason {
				t.Errorf("old report must be rejected: model_attestation=%s strict_verified=%t reasons=%v usable=%t",
					grade, state.StrictAttestationVerified, state.StrictAttestationFailureReasons, state.ModelCognitionUsable)
			}
			if !strings.Contains(late, "\nmodel_attestation_failure_reason: "+reason+"\n") {
				t.Error("expected a machine-readable stale report rejection in ordinary metadata")
			}
			for _, event := range overviewProofEvents(t, root)[eventsBefore:] {
				if event.Op == "overview_attestation_scoring_started" || event.Op == "overview_attestation_scored" {
					t.Errorf("old report reached the scorer: %s/%s", event.Op, event.Result)
				}
			}
			// A probe at the current identity cannot revive the old anchor.
			fixture.session.noteProbePass(volumeDeliveryOwner{direct: owner}, fixture.identity, fixture.session.generation)
			reload := fixture.prove(owner, overviewIn{DeltaSince: fixture.identity})
			if overviewMetadataValue(t, reload, "delivery_mode") != overviewDeliveryFull ||
				overviewMetadataValue(t, reload, "fallback_reason") != machinecontract.OverviewFallbackDeltaBaseUnknown {
				t.Errorf("the old anchor must fall back to full/unknown: mode=%s reason=%s",
					overviewMetadataValue(t, reload, "delivery_mode"), overviewMetadataValue(t, reload, "fallback_reason"))
				return
			}
			checkpoint := checkpointV2ForTest(t, root, fixture.session, owner, overviewIn{})
			if checkpoint.CognitionStateV2.CurrentSystemCognitionReliable {
				t.Fatal("the fresh body alone cannot restore reliability")
			}
			first, second := fixture.host, fixture.model
			if stop {
				first, second = second, first
			}
			second.CognitionStateVersion = machinecontract.CognitionStateV2
			fixture.prove(owner, first)
			newProof := fixture.prove(owner, second)
			if overviewMetadataValue(t, newProof, "host_delivery_status") != hostDeliveryConfirmed ||
				overviewMetadataValue(t, newProof, "model_attestation") != modelAttestationPass ||
				!cognitionStateV2MetadataForTest(t, newProof).CurrentSystemCognitionReliable ||
				!checkpointV2ForTest(t, root, fixture.session, owner, overviewIn{}).CognitionStateV2.CurrentSystemCognitionReliable {
				t.Fatal("fresh full delivery and split proof must restore reliability")
			}
		})
	}
}

func TestOnlyTheCompactedHostsFullProofCanFinishRefresh(t *testing.T) {
	root, _ := deltaVolumesFixture(t, 10)
	full := transportProofFixtureForRoot(t, root)
	scoped := transportProofFixtureForScope(t, root, "code")
	scoped.session = full.session
	const owner, other, event = "owner", "other-host", "same-event-id"
	for _, host := range []string{owner, other} {
		full.prove(host, overviewIn{})
		full.prove(host, full.both)
	}
	checkpointV2ForTest(t, root, full.session, owner, compactionReload("all", event))
	scoped.prove(owner, overviewIn{Scope: "code"})
	local := scoped.prove(owner, scoped.both)
	if overviewMetadataValue(t, local, "host_delivery_status") != hostDeliveryConfirmed || !full.session.compactionPending() {
		t.Fatal("the scoped proof must succeed for its own body and leave compaction pending")
	}
	full.prove(other, full.both)
	if !full.session.compactionPending() || !checkpointV2ForTest(t, root, full.session, other, overviewIn{}).CognitionStateV2.CurrentSystemCognitionReliable {
		t.Fatal("another Host must keep its own proof without consuming the pending compaction")
	}
	checkpointV2ForTest(t, root, full.session, other, compactionReload("all", event))
	late := full.prove(other, full.both)
	if overviewMetadataValue(t, late, "host_delivery_status") != hostDeliveryIncomplete {
		t.Fatalf("the same event ID from a different Host must invalidate that Host's proof: %s", late)
	}
}

// The Legacy layout serves Overview too, and loops the same way.
func TestLegacyCompactionReloadLoopStops(t *testing.T) {
	root := t.TempDir()
	cfg := legacyTestConfig()
	cfg.IndexPath = "aoci.txt"
	cfg.OverviewDelivery.ChunkTokens = machinecontract.OverviewChunkTokensMin
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	var index strings.Builder
	index.WriteString("#====Legacy capacity fixture====\n#Locale: zh-CN\n===" + filepath.ToSlash(root) + "/===\n")
	for ordinal := 1; ordinal <= 400; ordinal++ {
		name := fmt.Sprintf("file-%04d.go", ordinal)
		if err := os.WriteFile(filepath.Join(root, name), []byte("package demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&index, "%s[XUT5T]: F:preserve legacy object %04d across a capacity stop | R:- | A:- | S:-\n", name, ordinal)
	}
	if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(index.String()), 0o644); err != nil {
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
	first := callVolumeTool(t, client, "aoci_overview", map[string]any{"refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "legacy-1"})
	if !strings.Contains(first, `"continuation_required":true`) {
		t.Fatalf("the Legacy fixture must chunk: %.300s", first)
	}
	stop := capacityStopFacts(t, callVolumeTool(t, client, "aoci_overview", map[string]any{"refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "legacy-2"}))
	if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop || stop["layout_mode"] != "legacy-monolithic" {
		t.Fatalf("Legacy stop: %v", stop)
	}
}

// The verdict describes capacity, and the proof against it is the Host
// confirming a complete delivery at least that large. A reload the Host
// stopped for its own reasons (a user interrupt, a cost cap, an unreachable
// model) is an interruption too, and before #168 the verdict it left outlived
// every later proof, keeping a long-lived Host source-bound for the rest of
// the server session.
func TestConfirmedCompleteDeliveryClearsTheVerdict(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()
	sessionOverview(t, root, session, "host", compactionReload("all", "compact-1"))
	capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-2"))))
	if session.anyCapacityVerdict() == nil {
		t.Fatal("the interrupted reload must have left a verdict")
	}
	first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	cursor, _ := first["next_cursor"].(string)
	for cursor != "" {
		next, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cursor}))
		cursor, _ = next["next_cursor"].(string)
	}
	if session.anyCapacityVerdict() == nil {
		t.Fatal("an unconfirmed delivery must not clear the verdict")
	}
	confirmation := &overviewHostConfirmation{
		Version: overviewDeliveryReceiptV1, BodySHA256: first["body_sha256"].(string),
		BodyBytes: int(first["body_utf8_bytes"].(float64)), EndMarkerObserved: true,
	}
	proof := resText(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", HostConfirmation: confirmation}))
	if !strings.Contains(proof, "host_delivery_status: host_delivery_confirmed") {
		t.Fatalf("confirmation not accepted:\n%.600s", proof)
	}
	if session.anyCapacityVerdict() != nil {
		t.Fatalf("a confirmed complete delivery must clear the verdict: %+v", session.anyCapacityVerdict())
	}
	reload, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "compact-3")))
	if int(reload["chunk_index"].(float64)) != 1 {
		t.Fatalf("after the proof a compaction reload must deliver again: %+v", reload)
	}
}

// #236: a server-rejected continuation (cursor HMAC mismatch, invalid cursor,
// or snapshot change) on the owner's open compaction attempt exempts only that
// damaged attempt from setting the Host-capacity verdict. The next fresh
// compaction closes the damaged attempt with the rejection code as its Ledger
// result and delivers normally; a subsequent fault-free interruption still
// triggers capacity_stop.
func TestContinuationRejectionExemptsDamagedCompactionAttemptOnly(t *testing.T) {
	flipLastHex := func(s string) string {
		if s[len(s)-1] == '0' {
			return s[:len(s)-1] + "1"
		}
		return s[:len(s)-1] + "0"
	}
	for _, tc := range []struct {
		name      string
		wantFault string
		trigger   func(t *testing.T, root string, session *cognitionRefreshSession, cursor string)
	}{
		{
			name:      "cursor_chain_mismatch",
			wantFault: "overview_cursor_chain_mismatch",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) {
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipLastHex(cursor)})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_chain_mismatch") {
					t.Fatalf("expected overview_cursor_chain_mismatch, got err=%v text=%s", res.IsError, resText(t, res))
				}
			},
		},
		{
			name:      "cursor_invalid_nonhex_hmac",
			wantFault: "overview_cursor_invalid",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) {
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cursor[:len(cursor)-1] + "Z"})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
					t.Fatalf("expected overview_cursor_invalid, got err=%v text=%s", res.IsError, resText(t, res))
				}
			},
		},
		{
			name:      "cursor_invalid_truncated_parts",
			wantFault: "overview_cursor_invalid",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) {
				parts := strings.Split(cursor, ":")
				truncated := strings.Join(parts[:len(parts)-1], ":")
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: truncated})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
					t.Fatalf("expected overview_cursor_invalid on truncated cursor, got err=%v text=%s", res.IsError, resText(t, res))
				}
			},
		},
		{
			// A mis-copied prefix is refused before any governance work, and
			// that early refusal must still exempt the next compaction reload.
			name:      "cursor_invalid_uppercase_prefix_pre_governance",
			wantFault: "overview_cursor_invalid",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) {
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: "V" + cursor[1:]})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
					t.Fatalf("expected overview_cursor_invalid on V2: prefix, got err=%v text=%s", res.IsError, resText(t, res))
				}
			},
		},
		{
			name:      "cursor_invalid_malformed_v1_pre_governance",
			wantFault: "overview_cursor_invalid",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) {
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: strings.Repeat("A", 64) + ":4000:2:" + strings.Repeat("0", 64)})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
					t.Fatalf("expected overview_cursor_invalid on malformed v1 cursor, got err=%v text=%s", res.IsError, resText(t, res))
				}
			},
		},
		{
			name:      "snapshot_changed",
			wantFault: "overview_snapshot_changed",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) {
				src := filepath.Join(root, "entry-000.go")
				orig, err := os.ReadFile(src)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(src, append(orig, []byte("// mid-chain edit\n")...), 0o644); err != nil {
					t.Fatal(err)
				}
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cursor})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_snapshot_changed") {
					t.Fatalf("expected overview_snapshot_changed, got err=%v text=%s", res.IsError, resText(t, res))
				}
				if err := os.WriteFile(src, orig, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chunkSessionRepo(t)
			session := newCognitionRefreshSession()

			first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
			cursor, _ := first["next_cursor"].(string)
			if cursor == "" {
				t.Fatalf("expected chunked delivery with next_cursor: %+v", first)
			}
			tc.trigger(t, root, session, cursor)

			// Next fresh compaction must NOT trigger capacity_stop; it delivers normally.
			ev2Res := sessionOverview(t, root, session, "host", compactionReload("all", "ev2"))
			ev2Meta, _ := chunkMetadata(t, ev2Res)
			if int(ev2Meta["chunk_index"].(float64)) != 1 || ev2Meta["delivery_mode"] != overviewDeliveryChunked {
				t.Fatalf("ev2 after %s must deliver normally, got %+v", tc.name, ev2Meta)
			}
			if session.anyCapacityVerdict() != nil {
				t.Fatalf("damaged attempt must not create capacity verdict: %+v", session.anyCapacityVerdict())
			}

			// Verify overview_delivery_interrupted recorded the non-capacity fault result.
			sawFaultInterruption := false
			for _, ev := range readLedgerOps(t, root) {
				if ev["op"] == "overview_delivery_interrupted" && ev["refresh_event_id"] == "ev2" {
					if ev["result"] == tc.wantFault {
						sawFaultInterruption = true
					} else {
						t.Fatalf("unexpected interruption result %v, want %q", ev["result"], tc.wantFault)
					}
				}
			}
			if !sawFaultInterruption {
				t.Fatalf("missing overview_delivery_interrupted event with result=%q", tc.wantFault)
			}

			// Only the damaged attempt was exempt: interrupting fault-free ev2 with ev3
			// MUST still trip capacity_stop.
			stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3"))))
			if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
				stop["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
				t.Fatalf("fault-free interruption ev3 must still trigger capacity_stop: %v", stop)
			}
		})
	}
}

// #236 isolation: cursor rejections from a foreign Host session, check_only
// requests with a cursor, and proof-only requests without a cursor must never
// mark this Host session's active compaction reload attempt.
func TestForeignOwnerCheckOnlyAndProofOnlyDoNotExemptCompactionAttempt(t *testing.T) {
	for _, tc := range []string{"foreign_owner", "check_only_with_cursor", "proof_only_no_cursor"} {
		t.Run(tc, func(t *testing.T) {
			root := chunkSessionRepo(t)
			session := newCognitionRefreshSession()

			first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
			cursor, _ := first["next_cursor"].(string)
			if cursor == "" {
				t.Fatalf("expected chunked cursor, got %+v", first)
			}

			switch tc {
			case "foreign_owner":
				res := sessionOverview(t, root, session, "other-host", overviewIn{Scope: "all", Cursor: flipCursorHex(cursor)})
				if !res.IsError {
					t.Fatal("foreign cursor must be rejected")
				}
			case "check_only_with_cursor":
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", CheckOnly: true, Cursor: cursor})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_requires_full_delivery") {
					t.Fatalf("check_only with cursor must reject with overview_cursor_requires_full_delivery: %s", resText(t, res))
				}
			case "proof_only_no_cursor":
				// A proof-only request without a cursor (incomplete confirmation) must not mark the attempt.
				res := sessionOverview(t, root, session, "host", overviewIn{
					Scope: "all",
					HostConfirmation: &overviewHostConfirmation{
						Version:           overviewDeliveryReceiptV1,
						BodySHA256:        strings.Repeat("0", 64),
						BodyBytes:         1,
						EndMarkerObserved: false,
					},
				})
				if res.IsError {
					t.Fatalf("unexpected error on incomplete proof: %s", resText(t, res))
				}
			}

			// The active scope=all compaction attempt was never damaged: ev2 must trigger capacity_stop.
			stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2"))))
			if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
				stop["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
				t.Fatalf("%s must not exempt the active attempt: %v", tc, stop)
			}
		})
	}
}

func flipCursorHex(s string) string {
	if s[len(s)-1] == '0' {
		return s[:len(s)-1] + "1"
	}
	return s[:len(s)-1] + "0"
}

func drainChunkedOverview(t *testing.T, root string, session *cognitionRefreshSession, owner string, first map[string]any) {
	t.Helper()
	cursor, _ := first["next_cursor"].(string)
	for cursor != "" {
		next, _ := chunkMetadata(t, sessionOverview(t, root, session, owner, overviewIn{Scope: "all", Cursor: cursor}))
		cursor, _ = next["next_cursor"].(string)
	}
}

// #236 termination bound (a): a genuinely capacity-limited Host that suffers
// compaction mid-chain and sends a broken cursor from its summary on every
// round gets at most one damaged-reload exemption before a proven completion.
// ev1 damaged -> ev2 delivers (exempted); ev2 damaged -> ev3 MUST capacity_stop,
// with overview_delivery_interrupted recording result=host_context_capacity_exceeded
// and fallback_reason=<fault>.
func TestFaultExemptionBoundedSecondDamagedReloadStops(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	cur1, _ := ev1["next_cursor"].(string)
	if res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur1)}); !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_chain_mismatch") {
		t.Fatalf("ev1 bad cursor expected overview_cursor_chain_mismatch: err=%v text=%s", res.IsError, resText(t, res))
	}

	// First damaged interruption is exempted: ev2 delivers chunk 1 normally.
	ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
	cur2, _ := ev2["next_cursor"].(string)
	if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || cur2 == "" {
		t.Fatalf("ev2 after first damaged attempt must deliver normally: %+v", ev2)
	}
	if session.anyCapacityVerdict() != nil {
		t.Fatalf("first exempt damaged attempt must not create capacity verdict: %+v", session.anyCapacityVerdict())
	}

	// Second damaged attempt (same owner, before any proven completion):
	// ev2 suffers a cursor fault and is interrupted by ev3 -> MUST capacity_stop.
	if res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur2)}); !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_chain_mismatch") {
		t.Fatalf("ev2 bad cursor expected overview_cursor_chain_mismatch: err=%v text=%s", res.IsError, resText(t, res))
	}
	stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3"))))
	if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
		stop["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
		t.Fatalf("second damaged reload must trigger capacity_stop: %v", stop)
	}

	// Verify Ledger recorded honest capacity verdict + fault in fallback_reason.
	sawEv2Exempt, sawEv3CapacityWithFault := false, false
	for _, ev := range readLedgerOps(t, root) {
		if ev["op"] != "overview_delivery_interrupted" {
			continue
		}
		if ev["refresh_event_id"] == "ev2" && ev["result"] == "overview_cursor_chain_mismatch" {
			if fb, _ := ev["fallback_reason"].(string); fb != "" {
				t.Fatalf("exempt interruption must not carry fallback_reason, got %q", fb)
			}
			sawEv2Exempt = true
		}
		if ev["refresh_event_id"] == "ev3" {
			if ev["result"] != machinecontract.OverviewFallbackHostContextCapacityExceeded ||
				ev["fallback_reason"] != "overview_cursor_chain_mismatch" {
				t.Fatalf("second damaged interruption ledger mismatch: %+v", ev)
			}
			sawEv3CapacityWithFault = true
		}
	}
	if !sawEv2Exempt || !sawEv3CapacityWithFault {
		t.Fatalf("expected both ev2 exempt (%v) and ev3 capacity+fault (%v) ledger events", sawEv2Exempt, sawEv3CapacityWithFault)
	}
}

// #236 termination bound (b): once the owner's compaction reload completes and
// is closed by proof, the damaged-reload exemption resets so a future round's
// damaged compaction attempt may be exempted once again. Covers both full
// confirmation+attestation and the independent model-attestation-only close
// (which exercises the attempt-close reset without calling clearCapacityVerdict).
func TestFaultExemptionResetsWhenCompactionReloadIsProvenClosed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		modelOnly bool
	}{
		{name: "confirmed_and_attested", modelOnly: false},
		{name: "model_attestation_only_closes_attempt", modelOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newTransportProofFixture(t)
			root, session := fx.root, fx.session

			ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
			cur1, _ := ev1["next_cursor"].(string)
			sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur1)})

			// ev2 is exempted; drain all chunks and prove it closed.
			ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
			if ev2["delivery_mode"] != overviewDeliveryChunked {
				t.Fatalf("ev2 must deliver normally: %+v", ev2)
			}
			drainChunkedOverview(t, root, session, "host", ev2)
			if tc.modelOnly {
				fx.prove("host", fx.model)
			} else {
				fx.prove("host", fx.both)
			}
			if session.anyCompactionAttempt() != nil {
				t.Fatalf("proof must close compactionAttempt: %+v", session.anyCompactionAttempt())
			}

			// New compaction round ev3 suffers a continuation fault: exemption
			// was reset, so ev4 must deliver normally rather than capacity_stop.
			ev3, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3")))
			cur3, _ := ev3["next_cursor"].(string)
			if cur3 == "" {
				t.Fatalf("ev3 must deliver chunked: %+v", ev3)
			}
			sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur3)})

			ev4, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev4")))
			if int(ev4["chunk_index"].(float64)) != 1 || ev4["delivery_mode"] != overviewDeliveryChunked {
				t.Fatalf("after proven close, ev4 must be exempted again: %+v", ev4)
			}
			if session.anyCapacityVerdict() != nil {
				t.Fatalf("re-exempted ev3 must not create capacity verdict: %+v", session.anyCapacityVerdict())
			}
		})
	}
}

// #236 termination bound (c): ev1 damaged (exempted), ev2 fault-free and
// interrupted by ev3 -> capacity_stop (original behavior unchanged, with empty
// fallback_reason on the fault-free interruption event).
func TestFaultExemptionDoesNotCoverSubsequentFaultFreeInterruption(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	cur1, _ := ev1["next_cursor"].(string)
	sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur1)})

	ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
	if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked {
		t.Fatalf("ev2 must deliver normally: %+v", ev2)
	}
	stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3"))))
	if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
		stop["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
		t.Fatalf("fault-free ev2 interrupted by ev3 must capacity_stop: %v", stop)
	}
	for _, ev := range readLedgerOps(t, root) {
		if ev["op"] == "overview_delivery_interrupted" && ev["refresh_event_id"] == "ev3" {
			if ev["result"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
				t.Fatalf("unexpected ev3 result: %+v", ev)
			}
			if fb, _ := ev["fallback_reason"].(string); fb != "" {
				t.Fatalf("fault-free ev3 must not record fallback_reason, got %q", fb)
			}
		}
	}
}

// #236 termination bound (d): exemption usage is tracked per Host owner in
// session memory. Owner A spending its exemption must not prevent Owner B from
// receiving its own first exemption, and Owner B's activity must not reset
// Owner A's spent exemption.
func TestFaultExemptionIsPerOwner(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	// Owner A spends its exemption on ev1-a -> ev2-a.
	ev1A, _ := chunkMetadata(t, sessionOverview(t, root, session, "owner-a", compactionReload("all", "ev1-a")))
	cur1A, _ := ev1A["next_cursor"].(string)
	sessionOverview(t, root, session, "owner-a", overviewIn{Scope: "all", Cursor: flipCursorHex(cur1A)})
	ev2A, _ := chunkMetadata(t, sessionOverview(t, root, session, "owner-a", compactionReload("all", "ev2-a")))
	if int(ev2A["chunk_index"].(float64)) != 1 || ev2A["delivery_mode"] != overviewDeliveryChunked {
		t.Fatalf("owner-a ev2-a must deliver normally: %+v", ev2A)
	}

	// Owner B has never spent its exemption: ev1-b damaged -> ev2-b MUST deliver.
	ev1B, _ := chunkMetadata(t, sessionOverview(t, root, session, "owner-b", compactionReload("all", "ev1-b")))
	cur1B, _ := ev1B["next_cursor"].(string)
	sessionOverview(t, root, session, "owner-b", overviewIn{Scope: "all", Cursor: flipCursorHex(cur1B)})
	ev2B, _ := chunkMetadata(t, sessionOverview(t, root, session, "owner-b", compactionReload("all", "ev2-b")))
	if int(ev2B["chunk_index"].(float64)) != 1 || ev2B["delivery_mode"] != overviewDeliveryChunked {
		t.Fatalf("owner-b must keep its own exemption unaffected by owner-a: %+v", ev2B)
	}

	// Owner A's ev2-a is still open (Owner B did not overwrite it), and Owner A's
	// exemption is still spent: damaging ev2-a and sending ev3-a MUST trip
	// capacity_stop with fallback_reason=overview_cursor_chain_mismatch rather
	// than granting a second exemption.
	cur2A, _ := ev2A["next_cursor"].(string)
	sessionOverview(t, root, session, "owner-a", overviewIn{Scope: "all", Cursor: flipCursorHex(cur2A)})
	stopA := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "owner-a", compactionReload("all", "ev3-a"))))
	if stopA["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
		t.Fatalf("owner-a spent exemption must still trip capacity_stop: %v", stopA)
	}
	foundEv3 := false
	for _, ev := range readLedgerOps(t, root) {
		if ev["op"] == "overview_delivery_interrupted" && ev["refresh_event_id"] == "ev3-a" {
			foundEv3 = true
			if ev["result"] != machinecontract.OverviewFallbackHostContextCapacityExceeded ||
				ev["fallback_reason"] != "overview_cursor_chain_mismatch" {
				t.Fatalf("expected damaged ev2-a interrupted by ev3-a to record capacity_exceeded + overview_cursor_chain_mismatch, got %+v", ev)
			}
		}
	}
	if !foundEv3 {
		t.Fatalf("missing overview_delivery_interrupted ledger event for ev3-a")
	}
}

// #236 termination bound (e): confirming a complete delivery large enough to
// clear the capacity verdict (clearCapacityVerdict, with no open compaction
// attempt) also resets that owner's spent damaged-reload exemption.
func TestFaultExemptionResetsAfterClearCapacityVerdict(t *testing.T) {
	fx := newTransportProofFixture(t)
	root, session := fx.root, fx.session

	// Spend exemption on ev1, then hit capacity_stop on ev3 (compactionAttempt=nil).
	ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev1["next_cursor"].(string))})
	ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
	sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev2["next_cursor"].(string))})
	stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3"))))
	if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
		t.Fatalf("expected capacity_stop on ev3: %v", stop)
	}
	if session.anyCapacityVerdict() == nil || session.anyCompactionAttempt() != nil {
		t.Fatalf("expected active capacity verdict and nil compactionAttempt: cap=%+v attempt=%+v", session.anyCapacityVerdict(), session.anyCompactionAttempt())
	}

	// Explicit complete delivery (no pending compaction -> compactionAttempt stays nil)
	// confirmed by the Host invokes clearCapacityVerdict, resetting both verdict and exemption.
	explicit, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	drainChunkedOverview(t, root, session, "host", explicit)
	if session.anyCompactionAttempt() != nil {
		t.Fatalf("explicit delivery must not open compactionAttempt: %+v", session.anyCompactionAttempt())
	}
	fx.prove("host", fx.host)
	if session.anyCapacityVerdict() != nil {
		t.Fatalf("confirmed explicit delivery must clear capacity verdict: %+v", session.anyCapacityVerdict())
	}

	// New compaction round ev4 damaged -> ev5 MUST be exempted again.
	ev4, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev4")))
	sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev4["next_cursor"].(string))})
	ev5, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev5")))
	if int(ev5["chunk_index"].(float64)) != 1 || ev5["delivery_mode"] != overviewDeliveryChunked {
		t.Fatalf("after clearCapacityVerdict, ev5 must be exempted again: %+v", ev5)
	}
	if session.anyCapacityVerdict() != nil {
		t.Fatalf("post-reset exempt ev4 must not recreate capacity verdict: %+v", session.anyCapacityVerdict())
	}
}

// Fix 2 (t19): a failed or partial attestation without Host confirmation closes
// the open compaction attempt, but MUST NOT reset the Host session's spent
// damaged-reload exemption. Alternating damaged reloads with fully served
// failed-proof reloads must terminate at capacity_stop.
func TestFailedProofDoesNotResetFaultExemption(t *testing.T) {
	fx := newTransportProofFixture(t)
	root, session := fx.root, fx.session

	// Build a wrong attestation with end_marker_observed=false.
	wrongAnswers := make([]overviewChallengeAnswer, len(fx.model.ModelAttestation.ChallengeAnswers))
	for i, a := range fx.model.ModelAttestation.ChallengeAnswers {
		a.CoreF = "completely wrong answer"
		wrongAnswers[i] = a
	}
	wrongReport := *fx.model.ModelAttestation
	wrongReport.ChallengeAnswers = wrongAnswers
	incompleteConfirm := *fx.host.HostConfirmation
	incompleteConfirm.EndMarkerObserved = false
	failedProof := overviewIn{
		Scope:            "all",
		ModelAttestation: &wrongReport,
		HostConfirmation: &incompleteConfirm,
	}

	// Round 1: ev1 damaged -> ev2 exempt, drained to end, answered with failed proof.
	ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev1["next_cursor"].(string))})
	ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
	if ev2["delivery_mode"] != overviewDeliveryChunked {
		t.Fatalf("ev2 must deliver normally: %+v", ev2)
	}
	drainChunkedOverview(t, root, session, "host", ev2)
	proofRes := fx.prove("host", failedProof)
	if !strings.Contains(proofRes, "model_attestation: fail") {
		t.Fatalf("expected failed model attestation: %.400s", proofRes)
	}
	if session.anyCompactionAttempt() != nil {
		t.Fatalf("failed proof on fully served reload must still close attempt: %+v", session.anyCompactionAttempt())
	}

	// Round 2: ev3 damaged -> exemption was NOT reset -> ev4 MUST capacity_stop!
	ev3, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3")))
	sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev3["next_cursor"].(string))})
	stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev4"))))
	if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
		stop["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
		t.Fatalf("t19: failed proof must not re-arm exemption; ev4 must capacity_stop: %v", stop)
	}
}

// Fix 3: any cursor/snapshot continuation rejection for the Host session while
// its compaction attempt is open marks the attempt and logs a sanitized
// overview_continuation_rejected row — including damaged delivery-ID segment,
// missing v2: prefix, oversized cursor (>512 bytes), idle-expired cursor,
// LRU-evicted cursor, and unretained v1 cursor on the live path.
func TestRelaxedContinuationFaultMarkingCoversUnidentifiedAndV1Rejections(t *testing.T) {
	for _, tc := range []struct {
		name         string
		wantFailCode string
		setup        func(t *testing.T, root string, session *cognitionRefreshSession)
		badCursor    func(t *testing.T, root string, session *cognitionRefreshSession, cur string) string
	}{
		{
			name:         "damaged_delivery_id_segment",
			wantFailCode: "overview_session_unavailable_restart_required",
			badCursor: func(t *testing.T, _ string, _ *cognitionRefreshSession, cur string) string {
				parts := strings.Split(cur, ":")
				parts[1] = flipCursorHex(parts[1])
				return strings.Join(parts, ":")
			},
		},
		{
			name:         "missing_v2_prefix",
			wantFailCode: "overview_cursor_invalid",
			badCursor: func(t *testing.T, _ string, _ *cognitionRefreshSession, cur string) string {
				return strings.TrimPrefix(cur, "v2:")
			},
		},
		{
			name:         "oversized_cursor_gt_512",
			wantFailCode: "overview_cursor_invalid",
			badCursor: func(t *testing.T, _ string, _ *cognitionRefreshSession, cur string) string {
				return cur + strings.Repeat("a", machinecontract.OverviewDeliveryCursorMaxBytes)
			},
		},
		{
			name:         "idle_expired_15min",
			wantFailCode: "overview_session_unavailable_restart_required",
			badCursor: func(t *testing.T, _ string, session *cognitionRefreshSession, cur string) string {
				base := time.Now()
				session.deliveries.now = func() time.Time {
					return base.Add(time.Duration(machinecontract.OverviewDeliverySessionIdleMillis+60_000) * time.Millisecond)
				}
				return cur
			},
		},
		{
			name:         "evicted_after_store_limit",
			wantFailCode: "overview_session_unavailable_restart_required",
			setup: func(t *testing.T, _ string, session *cognitionRefreshSession) {
				session.deliveries.maxCount = 1
			},
			badCursor: func(t *testing.T, root string, session *cognitionRefreshSession, cur string) string {
				// Another owner's delivery evicts host's retained entry without superseding host's attempt.
				sessionOverview(t, root, session, "other-host", overviewIn{Scope: "all"})
				return cur
			},
		},
		{
			name:         "unretained_v1_cursor_rejected_on_live_path",
			wantFailCode: "overview_cursor_chain_mismatch",
			setup: func(t *testing.T, _ string, session *cognitionRefreshSession) {
				// Force unretained live v1 delivery path.
				session.deliveries.maxBytes = 1
			},
			badCursor: func(t *testing.T, _ string, _ *cognitionRefreshSession, cur string) string {
				if strings.HasPrefix(cur, "v2:") {
					t.Fatalf("expected unretained v1 cursor, got %q", cur)
				}
				return flipCursorHex(cur)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chunkSessionRepo(t)
			session := newCognitionRefreshSession()
			if tc.setup != nil {
				tc.setup(t, root, session)
			}
			first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
			cur, _ := first["next_cursor"].(string)
			wantIndexSHA, _ := first["index_sha256"].(string)
			bad := tc.badCursor(t, root, session, cur)

			res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: bad})
			if !res.IsError || !strings.Contains(resText(t, res), tc.wantFailCode) {
				t.Fatalf("%s: expected error %q, got err=%v text=%s", tc.name, tc.wantFailCode, res.IsError, resText(t, res))
			}

			// Verify sanitized overview_continuation_rejected Ledger row for unknown/v1 delivery.
			rawLedger, err := os.ReadFile(filepath.Join(root, ".aoci", "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			sawRejected := false
			for _, line := range strings.Split(strings.TrimSpace(string(rawLedger)), "\n") {
				var ev ledger.Event
				if json.Unmarshal([]byte(line), &ev) == nil && ev.Op == "overview_continuation_rejected" {
					if ev.FailCode == tc.wantFailCode && ev.IndexSHA256 == wantIndexSHA && ev.DeliveryChainID == "" && ev.ChunkIndex == 0 {
						if strings.Contains(line, bad) || strings.Contains(line, "v2:") {
							t.Fatalf("%s: ledger row leaked cursor: %s", tc.name, line)
						}
						sawRejected = true
					}
				}
			}
			if !sawRejected {
				t.Fatalf("%s: missing sanitized overview_continuation_rejected row in ledger:\n%s", tc.name, rawLedger)
			}

			// Next compaction reload must be exempted and deliver normally.
			ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
			if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked {
				t.Fatalf("%s: ev2 must deliver normally after fault, got %+v", tc.name, ev2)
			}
			if session.anyCapacityVerdict() != nil {
				t.Fatalf("%s: exempted ev1 must not create capacity verdict: %+v", tc.name, session.anyCapacityVerdict())
			}
		})
	}
}

// Fix 4 & C10:
//   - Serving a subsequent chunk of the open compaction attempt clears any
//     earlier continuation fault mark, so a later plain compaction triggers
//     capacity_stop (t21).
//   - Consecutive rejections before progress preserve the first fault (kills C10).
//   - A new rejection after chunk progress records the new fault.
func TestContinuationFaultClearedByProgressAndC10FirstFaultWins(t *testing.T) {
	t.Run("C10_first_fault_wins_before_progress", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		cur := ev1["next_cursor"].(string)

		// First rejection: overview_cursor_invalid; second: overview_cursor_chain_mismatch.
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur[:len(cur)-1] + "Z"})
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur)})

		sessionOverview(t, root, session, "host", compactionReload("all", "ev2"))
		found := false
		for _, ev := range readLedgerOps(t, root) {
			if ev["op"] == "overview_delivery_interrupted" && ev["refresh_event_id"] == "ev2" {
				if ev["result"] != "overview_cursor_invalid" {
					t.Fatalf("C10: expected first fault overview_cursor_invalid, got %v", ev["result"])
				}
				found = true
			}
		}
		if !found {
			t.Fatal("missing overview_delivery_interrupted for ev2")
		}
	})

	t.Run("Fix4_subsequent_chunk_clears_fault_so_plain_compaction_stops", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		cur := ev1["next_cursor"].(string)

		// Reject once, then serve chunk 2 cleanly -> fault mark must clear!
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur)})
		ch2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur}))
		if int(ch2["chunk_index"].(float64)) != 2 {
			t.Fatalf("expected chunk 2, got %+v", ch2)
		}
		stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2"))))
		if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stop["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
			t.Fatalf("Fix 4: after chunk 2 cleared fault, plain compaction ev2 must capacity_stop: %v", stop)
		}
	})

	t.Run("Fix4_new_fault_after_progress_is_recorded", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		cur1 := ev1["next_cursor"].(string)

		// Fault 1 (chain mismatch) -> chunk 2 clears it -> Fault 2 (cursor_invalid).
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(cur1)})
		ch2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur1}))
		cur2, _ := ch2["next_cursor"].(string)
		if cur2 == "" {
			t.Fatalf("expected >= 3 chunks for post-progress fault test: %+v", ch2)
		}
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur2[:len(cur2)-1] + "Z"})

		ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
		if ev2["delivery_mode"] != overviewDeliveryChunked {
			t.Fatalf("ev2 after post-progress fault must deliver normally: %+v", ev2)
		}
		found := false
		for _, ev := range readLedgerOps(t, root) {
			if ev["op"] == "overview_delivery_interrupted" && ev["refresh_event_id"] == "ev2" {
				if ev["result"] != "overview_cursor_invalid" {
					t.Fatalf("expected post-progress fault overview_cursor_invalid, got %v", ev["result"])
				}
				found = true
			}
		}
		if !found {
			t.Fatal("missing overview_delivery_interrupted for ev2")
		}
	})
}

// Fix 5, X06, X10, and C02:
//   - X06 / Fix 5: a confirmed delivery smaller than an active capacity verdict
//     never resets the spent exemption, whether an attempt is open or closed.
//   - X10: when no capacity verdict exists, a confirmed complete full-scope
//     delivery still resets the spent exemption.
//   - C02: exempting a damaged attempt on a check_only compaction declaration
//     must close compactionAttempt (nil) rather than leaving it open.
func TestExemptionResetBoundsX06X10AndC02AttemptClose(t *testing.T) {
	t.Run("X06_smaller_confirmed_delivery_never_resets_closed_attempt", func(t *testing.T) {
		fx := newTransportProofFixture(t)
		root, session := fx.root, fx.session
		owner := volumeDeliveryOwner{direct: "host"}

		// Spend exemption and establish a verdict larger than the current repo size.
		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev1["next_cursor"].(string))})
		ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev2["next_cursor"].(string))})
		capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3"))))
		session.mu.Lock()
		session.capacityFor(owner).FailedEstimatedTokens += 50000
		session.mu.Unlock()

		// Confirm a complete delivery smaller than FailedEstimatedTokens (compactionAttempt == nil).
		explicit, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
		drainChunkedOverview(t, root, session, "host", explicit)
		fx.prove("host", fx.host)

		session.mu.Lock()
		capRemains := session.capacityFor(owner) != nil
		st := session.ownerCapacityState(owner, false)
		stillSpent := st != nil && st.faultExemptionUsed
		session.mu.Unlock()
		if !capRemains || !stillSpent {
			t.Fatalf("X06: smaller confirmed delivery must keep both verdict (%v) and spent exemption (%v)", capRemains, stillSpent)
		}
	})

	t.Run("Fix5_smaller_confirmed_delivery_never_resets_open_attempt", func(t *testing.T) {
		fx := newTransportProofFixture(t)
		root, session := fx.root, fx.session
		owner := volumeDeliveryOwner{direct: "host"}

		// Open a compaction reload while a larger capacity verdict is already recorded and exemption is spent.
		session.mu.Lock()
		st := session.ownerCapacityState(owner, true)
		st.faultExemptionUsed = true
		st.verdict = &hostCapacityVerdict{Owner: owner, FailedEstimatedTokens: 999999, Interruptions: 1}
		session.mu.Unlock()

		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		if ev1["delivery_mode"] != overviewDeliveryChunked {
			t.Fatalf("smaller-than-verdict compaction reload must deliver: %+v", ev1)
		}
		drainChunkedOverview(t, root, session, "host", ev1)
		fx.prove("host", fx.host)

		session.mu.Lock()
		attemptClosed := session.compactionAttemptFor(owner) == nil
		capRemains := session.capacityFor(owner) != nil
		stAfter := session.ownerCapacityState(owner, false)
		stillSpent := stAfter != nil && stAfter.faultExemptionUsed
		session.mu.Unlock()
		if !attemptClosed || !capRemains || !stillSpent {
			t.Fatalf("Fix 5: smaller confirmed open attempt must close attempt (%v) while keeping verdict (%v) and spent exemption (%v)",
				attemptClosed, capRemains, stillSpent)
		}
	})

	t.Run("X10_confirmed_complete_delivery_resets_when_no_verdict", func(t *testing.T) {
		fx := newTransportProofFixture(t)
		root, session := fx.root, fx.session
		owner := volumeDeliveryOwner{direct: "host"}

		// Exemption is spent, no capacity verdict exists, and no compaction is
		// pending (so the explicit complete delivery below opens no attempt).
		session.mu.Lock()
		st := session.ownerCapacityState(owner, true)
		st.faultExemptionUsed = true
		st.verdict = nil
		st.attempt = nil
		session.mu.Unlock()

		// Confirm an explicit complete full-scope delivery (no verdict, no open attempt):
		// clearCapacityVerdict MUST reset the spent exemption even when verdict == nil!
		explicit, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
		drainChunkedOverview(t, root, session, "host", explicit)
		session.mu.Lock()
		attemptNil := session.compactionAttemptFor(owner) == nil
		capNil := session.capacityFor(owner) == nil
		session.mu.Unlock()
		if !attemptNil || !capNil {
			t.Fatalf("precondition failed before proof: attemptNil=%v capNil=%v", attemptNil, capNil)
		}
		fx.prove("host", fx.host)

		session.mu.Lock()
		stAfter := session.ownerCapacityState(owner, false)
		stillSpent := stAfter != nil && stAfter.faultExemptionUsed
		session.mu.Unlock()
		if stillSpent {
			t.Fatalf("X10: confirmed complete delivery with no verdict must reset faultExemptionsUsed")
		}

		// Next damaged compaction round ev3 -> ev4 must be exempted again!
		ev3, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3")))
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev3["next_cursor"].(string))})
		ev4, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev4")))
		if int(ev4["chunk_index"].(float64)) != 1 || ev4["delivery_mode"] != overviewDeliveryChunked {
			t.Fatalf("X10: confirmed complete delivery with no verdict must reset exemption; ev4=%+v", ev4)
		}
	})

	t.Run("C02_exempted_attempt_closed_on_check_only_declaration", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: flipCursorHex(ev1["next_cursor"].(string))})

		// Declare ev2 via check_only=true: exempts ev1 and MUST close compactionAttempt = nil.
		chkArgs := compactionReload("all", "ev2")
		chkArgs.CheckOnly = true
		sessionOverview(t, root, session, "host", chkArgs)
		session.mu.Lock()
		openAfterExempt := session.anyCompactionAttempt() != nil
		session.mu.Unlock()
		if openAfterExempt {
			t.Fatalf("C02: exempting damaged attempt via check_only must close compactionAttempt")
		}
		// Another compaction declaration ev3 must deliver normally (not re-interrupt ev1 into capacity_stop!).
		ev3, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev3")))
		if int(ev3["chunk_index"].(float64)) != 1 || ev3["delivery_mode"] != overviewDeliveryChunked {
			t.Fatalf("C02: ev3 after check_only exemption must deliver normally: %+v", ev3)
		}
	})
}

func alignedChunkSessionRepo(t *testing.T) string {
	t.Helper()
	root := chunkSessionRepo(t)
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	return root
}

// Multi-conversation shared stdio MCP session (#126 / #129): when conversation
// B declares context_compaction while conversation A is mid-chain on the same
// MCP session, B triggers capacity_stop (without superseding A's delivery),
// and A subsequently fetches the remaining chunks of that same chain in order.
// Transport-accepted in-order continuation of the blamed chain retracts the
// false capacity verdict back to any prior verdict, while keeping the
// compaction attempt armed until an accepted post-compaction proof closes it
// and keeping beforeCompaction set on the pre-compaction chain so cached or
// pre-compaction proofs can never claim post-compaction reliability. After
// finishing or abandoning the old chain, a living conversation can start a
// fresh ordinary full Overview, prove it in the current generation, close the
// armed attempt, and unblock subsequent compaction reloads.
func TestInterleavedMultiConversationCompactionRevokesFalseVerdictAndAcceptsProof(t *testing.T) {
	for _, splitProof := range []bool{false, true} {
		name := "combined_proof"
		if splitProof {
			name = "split_proof"
		}
		t.Run("A_continues_revokes_verdict_old_proof_rejected_fresh_delivery_restores_"+name, func(t *testing.T) {
			fx := transportProofFixtureForRoot(t, alignedChunkSessionRepo(t))
			root, session := fx.root, fx.session
			const sharedOwner = "shared-stdio-host"

			// Conversation A starts a compaction reload.
			ch1 := fx.chunk(sharedOwner, compactionReload("all", "conv-a-compact-1"))
			chunkCount := int(ch1["chunk_count"].(float64))
			if chunkCount < 3 {
				t.Fatalf("fixture must produce at least 3 chunks for mid-chain interleaving, got %d", chunkCount)
			}
			// Verify ordinary overview Ledger row records refresh_event_id.
			sawOverviewEventID := false
			for _, ev := range readLedgerOps(t, root) {
				if ev["op"] == "overview" && ev["refresh_event_id"] == "conv-a-compact-1" {
					sawOverviewEventID = true
					break
				}
			}
			if !sawOverviewEventID {
				t.Fatal("expected ordinary overview ledger event to record refresh_event_id=conv-a-compact-1")
			}

			// A reads chunk 2 before B interrupts.
			ch2 := fx.chunk(sharedOwner, overviewIn{Scope: "all", Cursor: ch1["next_cursor"].(string)})
			if int(ch2["chunk_index"].(float64)) != 2 {
				t.Fatalf("expected chunk 2, got %+v", ch2)
			}

			// Conversation B compacts on the same shared MCP session -> capacity_stop.
			stopB := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "conv-b-compact-1"))))
			if stopB["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
				stopB["interrupted_chunks_served"] != "2" {
				t.Fatalf("expected B to hit capacity_stop at interrupted_chunks_served=2: %v", stopB)
			}
			if session.anyCapacityVerdict() == nil {
				t.Fatal("expected capacity verdict immediately after B's interruption")
			}

			// A continues fetching chunk 3 -> proves A's holder is still alive; verdict is retracted
			// BEFORE any proof is submitted, while compactionAttempt stays armed.
			cur := ch2["next_cursor"].(string)
			last := fx.chunk(sharedOwner, overviewIn{Scope: "all", Cursor: cur})
			if int(last["chunk_index"].(float64)) != 3 {
				t.Fatalf("expected A to continue at chunk 3, got %+v", last)
			}
			if session.anyCapacityVerdict() != nil {
				t.Fatalf("continuing the blamed chain past interrupted_chunks must retract the verdict: %+v", session.anyCapacityVerdict())
			}
			var chk overviewCheckpointEnvelope
			if err := json.Unmarshal([]byte(resText(t, sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "all", CheckOnly: true}))), &chk); err != nil {
				t.Fatal(err)
			}
			if chk.HostCapacity == nil || chk.HostCapacity.Verdict || chk.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadDeliver {
				t.Fatalf("check_only after A resumed must report no verdict and deliver: %+v", chk.HostCapacity)
			}

			// If A still has chunks left, another mid-chain compaction from C gets
			// capacity_stop without superseding A's delivery, and A's next chunk
			// retracts the verdict again.
			if nextCur, _ := last["next_cursor"].(string); nextCur != "" {
				stopC := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "conv-c-compact-1"))))
				if stopC["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop || stopC["interrupted_chunks_served"] != "3" {
					t.Fatalf("expected mid-chain C to stop without clobbering A: %v", stopC)
				}
				last = fx.chunk(sharedOwner, overviewIn{Scope: "all", Cursor: nextCur})
				if int(last["chunk_index"].(float64)) != 4 || session.anyCapacityVerdict() != nil {
					t.Fatalf("A chunk 4 must succeed and retract C's verdict: chunk=%+v cap=%+v", last, session.anyCapacityVerdict())
				}
			}

			// A drains any remaining chunks to completion. The verdict stays retracted
			// and the armed attempt stays open until a post-compaction proof is accepted.
			for cur, _ = last["next_cursor"].(string); cur != ""; cur, _ = last["next_cursor"].(string) {
				last = fx.chunk(sharedOwner, overviewIn{Scope: "all", Cursor: cur})
			}
			if last["completed"] != true {
				t.Fatalf("expected A chain to complete: %+v", last)
			}
			if session.anyCapacityVerdict() != nil || session.anyCompactionAttempt() == nil {
				t.Fatalf("after draining pre-compaction chain, verdict must stay retracted and attempt armed: cap=%+v attempt=%+v", session.anyCapacityVerdict(), session.anyCompactionAttempt())
			}

			// Finding 2: a proof submitted for the pre-compaction chain must STILL be
			// rejected as stale_pre_compaction_delivery and must not close the attempt.
			staleProof := fx.both
			staleProof.CognitionStateVersion = machinecontract.CognitionStateV2
			staleText := fx.prove(sharedOwner, staleProof)
			if overviewMetadataValue(t, staleText, "host_delivery_status") != hostDeliveryIncomplete ||
				overviewMetadataValue(t, staleText, "server_delivery_complete") != "false" ||
				overviewMetadataValue(t, staleText, "model_attestation") != modelAttestationFail ||
				!strings.Contains(staleText, machinecontract.StrictAttestationReasonStalePreCompaction) {
				t.Fatalf("pre-compaction chain proof must be rejected as stale:\n%.800s", staleText)
			}
			if session.anyCompactionAttempt() == nil {
				t.Fatal("rejected stale proof must not close the armed compaction attempt")
			}

			// Recovery: because the verdict is retracted, a fresh ordinary full Overview
			// delivers in the current generation, accepts confirmation+attestation,
			// closes the armed attempt, and restores reliable cognition.
			freshFirst := fx.chunk(sharedOwner, overviewIn{Scope: "all"})
			drainChunkedOverview(t, root, session, sharedOwner, freshFirst)
			var proofText string
			if splitProof {
				hostOnly := fx.host
				hostOnly.CognitionStateVersion = machinecontract.CognitionStateV2
				firstHalf := fx.prove(sharedOwner, hostOnly)
				if overviewMetadataValue(t, firstHalf, "host_delivery_status") != hostDeliveryConfirmed ||
					overviewMetadataValue(t, firstHalf, "server_delivery_complete") != "true" {
					t.Fatalf("split host confirmation on fresh post-compaction delivery must succeed:\n%.600s", firstHalf)
				}
				modelOnly := fx.model
				modelOnly.CognitionStateVersion = machinecontract.CognitionStateV2
				proofText = fx.prove(sharedOwner, modelOnly)
			} else {
				both := fx.both
				both.CognitionStateVersion = machinecontract.CognitionStateV2
				proofText = fx.prove(sharedOwner, both)
			}
			if overviewMetadataValue(t, proofText, "host_delivery_status") != hostDeliveryConfirmed ||
				overviewMetadataValue(t, proofText, "server_delivery_complete") != "true" ||
				overviewMetadataValue(t, proofText, "model_attestation") != modelAttestationPass {
				t.Fatalf("proof on fresh post-compaction delivery must pass:\n%.800s", proofText)
			}
			state := cognitionStateV2MetadataForTest(t, proofText)
			if !state.CurrentSystemCognitionReliable || !state.StrictAttestationVerified {
				t.Fatalf("expected reliable v2 state after fresh post-compaction proof: %+v", state)
			}
			chkV2 := checkpointV2ForTest(t, root, session, sharedOwner, overviewIn{})
			if !chkV2.CognitionStateV2.CurrentSystemCognitionReliable {
				t.Fatalf("check_only v2 must reflect reliable post-compaction proof: %+v", chkV2.CognitionStateV2)
			}
			if session.anyCompactionAttempt() != nil {
				t.Fatalf("accepted post-compaction proof must close armed attempt: %+v", session.anyCompactionAttempt())
			}

			// Subsequent compaction reload from B (or A) must deliver normally.
			nextReload, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "conv-b-compact-2")))
			if int(nextReload["chunk_index"].(float64)) != 1 || nextReload["delivery_mode"] != overviewDeliveryChunked {
				t.Fatalf("subsequent compaction reload after accepted proof must deliver normally: %+v", nextReload)
			}
		})
	}

	// Finding 1 regression: continuing to the final chunk WITHOUT submitting an
	// accepted proof keeps the compaction attempt armed, so the next compaction
	// declaration immediately returns capacity_stop instead of restarting a loop.
	t.Run("finding1_continuing_to_final_chunk_without_proof_still_stops_next_compaction", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		const owner = "looping-single-host"

		ch1, _ := chunkMetadata(t, sessionOverview(t, root, session, owner, compactionReload("all", "f1-ev1")))
		chunkCount := int(ch1["chunk_count"].(float64))
		if chunkCount < 3 {
			t.Fatalf("expected at least 3 chunks, got %d", chunkCount)
		}
		// Read up to chunkCount-1 before compaction.
		cur := ch1["next_cursor"].(string)
		var penultimate map[string]any
		for idx := 2; idx < chunkCount; idx++ {
			penultimate, _ = chunkMetadata(t, sessionOverview(t, root, session, owner, overviewIn{Scope: "all", Cursor: cur}))
			cur, _ = penultimate["next_cursor"].(string)
		}
		stop1 := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, owner, compactionReload("all", "f1-ev2"))))
		if stop1["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected capacity_stop on ev2: %v", stop1)
		}

		// Fetch only the final chunk and submit NO proof.
		finalChunk, _ := chunkMetadata(t, sessionOverview(t, root, session, owner, overviewIn{Scope: "all", Cursor: cur}))
		if finalChunk["completed"] != true {
			t.Fatalf("expected final chunk completion: %+v", finalChunk)
		}
		if session.anyCapacityVerdict() != nil {
			t.Fatalf("final in-order chunk should retract the verdict: %+v", session.anyCapacityVerdict())
		}
		if session.anyCompactionAttempt() == nil {
			t.Fatal("final chunk without proof must keep compactionAttempt armed")
		}

		// Next compaction declaration with no accepted proof MUST capacity_stop (at chunkCount/chunkCount),
		// and any subsequent compaction declaration MUST stay capacity_stop.
		stop2 := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, owner, compactionReload("all", "f1-ev3"))))
		if stop2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stop2["interrupted_chunks_served"] != fmt.Sprint(chunkCount) {
			t.Fatalf("unproved final chunk followed by compaction must capacity_stop at %d/%d: %v", chunkCount, chunkCount, stop2)
		}
		stop3 := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, owner, compactionReload("all", "f1-ev4"))))
		if stop3["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("subsequent compaction must remain capacity_stop: %v", stop3)
		}
	})

	// Finding 2 regression: a cached confirmation+attestation from an earlier
	// full read MUST NOT be accepted after fetching only the final chunk of a
	// pre-compaction reload after capacity_stop.
	t.Run("finding2_saved_proof_replay_after_post_compaction_final_chunk_rejected", func(t *testing.T) {
		fx := transportProofFixtureForRoot(t, alignedChunkSessionRepo(t))
		root, session := fx.root, fx.session
		const owner = "cached-proof-host"

		// Establish reliable cognition first and retain fx.both as the saved proof.
		initFirst := fx.chunk(owner, overviewIn{Scope: "all"})
		drainChunkedOverview(t, root, session, owner, initFirst)
		initProof := fx.prove(owner, fx.both)
		if overviewMetadataValue(t, initProof, "model_full_cognition_reliable") != "true" {
			t.Fatalf("initial proof must establish reliable cognition:\n%.600s", initProof)
		}

		// Start compaction reload, read up to penultimate chunk, then declare compaction.
		ch1 := fx.chunk(owner, compactionReload("all", "f2-ev1"))
		chunkCount := int(ch1["chunk_count"].(float64))
		cur := ch1["next_cursor"].(string)
		for idx := 2; idx < chunkCount; idx++ {
			next := fx.chunk(owner, overviewIn{Scope: "all", Cursor: cur})
			cur, _ = next["next_cursor"].(string)
		}
		stop := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, owner, compactionReload("all", "f2-ev2"))))
		if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected capacity_stop on f2-ev2: %v", stop)
		}

		// Fetch only the final chunk after capacity_stop, then replay the saved proof.
		finalChunk := fx.chunk(owner, overviewIn{Scope: "all", Cursor: cur})
		if finalChunk["completed"] != true {
			t.Fatalf("expected final chunk: %+v", finalChunk)
		}
		replayed := fx.both
		replayed.CognitionStateVersion = machinecontract.CognitionStateV2
		replayedText := fx.prove(owner, replayed)
		state := cognitionStateV2MetadataForTest(t, replayedText)
		if overviewMetadataValue(t, replayedText, "host_delivery_status") != hostDeliveryIncomplete ||
			overviewMetadataValue(t, replayedText, "model_attestation") != modelAttestationFail ||
			!strings.Contains(replayedText, machinecontract.StrictAttestationReasonStalePreCompaction) ||
			state.CurrentSystemCognitionReliable || state.StrictAttestationVerified {
			t.Fatalf("replayed proof after only final chunk post-compaction must be rejected:\n%.800s", replayedText)
		}
		chkV2 := checkpointV2ForTest(t, root, session, owner, overviewIn{})
		if chkV2.CognitionStateV2.CurrentSystemCognitionReliable {
			t.Fatalf("check_only v2 must remain unreliable after rejected replay: %+v", chkV2.CognitionStateV2)
		}
	})

	// Finding 3 regression: on a Legacy layout, submitting a real v1 cursor from
	// an earlier chain that jumps directly to the final chunk (skipping
	// intermediate chunks) is not accepted as in-order progress by transport and
	// MUST NOT retract the capacity verdict.
	t.Run("finding3_legacy_v1_cursor_jump_to_final_chunk_does_not_revoke_verdict", func(t *testing.T) {
		root := t.TempDir()
		cfg := legacyTestConfig()
		cfg.IndexPath = "aoci.txt"
		cfg.OverviewDelivery.ChunkTokens = machinecontract.OverviewChunkTokensMin
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		var index strings.Builder
		index.WriteString("#====Legacy jump fixture====\n#Locale: zh-CN\n===" + filepath.ToSlash(root) + "/===\n")
		padding := strings.Repeat("x", 180)
		for ordinal := 1; ordinal <= 240; ordinal++ {
			name := fmt.Sprintf("file-%04d.go", ordinal)
			if err := os.WriteFile(filepath.Join(root, name), []byte("package demo\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&index, "%s[XUT5T]: F:preserve legacy object %04d across jump | R:- | A:- | S:%s\n", name, ordinal, padding)
		}
		if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(index.String()), 0o644); err != nil {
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
		// Walk a full Legacy chain once and record the real v1 cursor pointing to the final chunk.
		firstText := callVolumeTool(t, client, "aoci_overview", map[string]any{})
		firstPrefix, _, ok := strings.Cut(firstText, "\n"+overviewChunkBodyMarker+"\n")
		if !ok {
			t.Fatalf("expected chunked legacy delivery: %.300s", firstText)
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(firstPrefix), &meta); err != nil {
			t.Fatal(err)
		}
		chunkCount := int(meta["chunk_count"].(float64))
		if chunkCount < 4 {
			t.Fatalf("expected >= 4 legacy chunks so jumping from 1 to %d skips >= 2 chunks, got %d", chunkCount, chunkCount)
		}
		var finalCursor string
		cur, _ := meta["next_cursor"].(string)
		for cur != "" {
			finalCursor = cur
			nextText := callVolumeTool(t, client, "aoci_overview", map[string]any{"cursor": cur})
			p, _, ok := strings.Cut(nextText, "\n"+overviewChunkBodyMarker+"\n")
			if !ok {
				t.Fatalf("expected chunk: %.200s", nextText)
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(p), &m); err != nil {
				t.Fatal(err)
			}
			cur, _ = m["next_cursor"].(string)
		}

		// Start a new Legacy compaction reload (chunk 1 only), interrupt it -> capacity_stop.
		callVolumeTool(t, client, "aoci_overview", map[string]any{"refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "leg-ev1"})
		stop1 := capacityStopFacts(t, callVolumeTool(t, client, "aoci_overview", map[string]any{"refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "leg-ev2"}))
		if stop1["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected legacy capacity_stop on leg-ev2: %v", stop1)
		}

		// Jump straight to the final chunk using the saved v1 cursor (skipping chunks 2..N-1).
		jumpText := callVolumeTool(t, client, "aoci_overview", map[string]any{"cursor": finalCursor})
		if !strings.Contains(jumpText, fmt.Sprintf(`"chunk_index":%d`, chunkCount)) {
			t.Fatalf("expected legacy jump to return chunk %d: %.300s", chunkCount, jumpText)
		}

		// Verdict MUST remain active and the next compaction reload MUST still capacity_stop.
		var chk overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(callVolumeTool(t, client, "aoci_overview", map[string]any{"check_only": true})), &chk); err != nil {
			t.Fatal(err)
		}
		if chk.HostCapacity == nil || !chk.HostCapacity.Verdict || chk.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop {
			t.Fatalf("skipped-chunk legacy jump must not retract capacity verdict: %+v", chk.HostCapacity)
		}
		stop2 := capacityStopFacts(t, callVolumeTool(t, client, "aoci_overview", map[string]any{"refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "leg-ev3"}))
		if stop2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("after skipped-chunk legacy jump, next compaction must still capacity_stop: %v", stop2)
		}
	})

	t.Run("genuine_too_small_host_and_partial_resume_still_stop", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		const owner = "small-host"

		// Genuine single-conversation overflow: ev1 starts, ev2 interrupts, ev1 never continues -> ev3 still stops.
		ch1, _ := chunkMetadata(t, sessionOverview(t, root, session, owner, compactionReload("all", "small-1")))
		stop2 := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, owner, compactionReload("all", "small-2"))))
		if stop2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("ev2 must capacity_stop: %v", stop2)
		}
		stop3 := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, owner, compactionReload("all", "small-3"))))
		if stop3["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("ev3 must remain capacity_stop when chain never resumed: %v", stop3)
		}

		// Even if a buggy Host leaks chunk 1's cursor after stop and fetches chunk 2
		// (still short of completion) before compacting again, ev4 MUST still stop.
		ch2, _ := chunkMetadata(t, sessionOverview(t, root, session, owner, overviewIn{Scope: "all", Cursor: ch1["next_cursor"].(string)}))
		if int(ch2["chunk_index"].(float64)) != 2 || ch2["completed"] == true {
			t.Fatalf("expected non-final chunk 2, got %+v", ch2)
		}
		stop4 := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, owner, compactionReload("all", "small-4"))))
		if stop4["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop || stop4["interrupted_chunks_served"] != "2" {
			t.Fatalf("abandoned partial resume must still capacity_stop on next compaction: %v", stop4)
		}
	})

	t.Run("prior_genuine_verdict_preserved_when_later_false_interruption_revoked", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		const sharedOwner = "shared-with-prior"
		ownerKey := volumeDeliveryOwner{direct: sharedOwner}

		// Seed a genuine prior verdict at a larger token bound.
		session.mu.Lock()
		session.ownerCapacityState(ownerKey, true).verdict = &hostCapacityVerdict{
			Owner:                 ownerKey,
			FailedEstimatedTokens: 999999,
			Interruptions:         1,
			InterruptedChainID:    "chain-genuine-prior",
			InterruptedChunks:     4,
			InterruptedChunkCount: 20,
		}
		session.mu.Unlock()

		// A smaller-than-prior compaction reload starts and is falsely interrupted by B.
		ch1, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "sub-a-1")))
		stopB := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "sub-b-1"))))
		if stopB["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop || stopB["capacity_interruptions"] != "2" {
			t.Fatalf("expected stacked verdict with 2 interruptions: %v", stopB)
		}

		// A continues chunk 2 -> retracts ONLY the false interruption, restoring the genuine prior verdict.
		ch2, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "all", Cursor: ch1["next_cursor"].(string)}))
		if int(ch2["chunk_index"].(float64)) != 2 {
			t.Fatalf("expected chunk 2, got %+v", ch2)
		}
		session.mu.Lock()
		got := session.anyCapacityVerdict()
		session.mu.Unlock()
		if got == nil || got.InterruptedChainID != "chain-genuine-prior" || got.FailedEstimatedTokens != 999999 || got.Interruptions != 1 {
			t.Fatalf("expected prior genuine verdict to be restored intact, got %+v", got)
		}
	})

	// Round-3 Path A regression: after A finishes the pre-compaction chain
	// (retracting B's false verdict while compactionAttempt stays armed on the
	// old chain) and starts a fresh ordinary full Overview (chain2), chain2
	// MUST take over the armed compactionAttempt (whereas scoped reads and
	// foreign owners must NOT). If a third conversation C declares compaction
	// after chain2 chunk 1, capacity_stop must blame chain2 at chunk 1 (not
	// the superseded old chain); when A fetches chain2 chunk 2..N, check_only
	// must report verdict=false / deliver; and if A leaves chain2 unproved,
	// the next compaction still stops at chain2's final chunk N/N.
	t.Run("pathA_ordinary_reread_takes_over_armed_attempt_for_third_conversation_interruption", func(t *testing.T) {
		fx := transportProofFixtureForRoot(t, alignedChunkSessionRepo(t))
		root, session := fx.root, fx.session
		const sharedOwner = "shared-stdio-path-a"

		// 1. Conversation A starts chain1 and reads up to the penultimate chunk.
		ch1 := fx.chunk(sharedOwner, compactionReload("all", "pa-a-1"))
		chunkCount := int(ch1["chunk_count"].(float64))
		if chunkCount < 3 {
			t.Fatalf("expected >= 3 chunks for Path A, got %d", chunkCount)
		}
		cur := ch1["next_cursor"].(string)
		for idx := 2; idx < chunkCount; idx++ {
			next := fx.chunk(sharedOwner, overviewIn{Scope: "all", Cursor: cur})
			cur, _ = next["next_cursor"].(string)
		}

		// 2. Conversation B compacts -> capacity_stop blaming chain1 at (N-1)/N.
		stopB := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "pa-b-1"))))
		if stopB["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stopB["interrupted_chunks_served"] != fmt.Sprint(chunkCount-1) {
			t.Fatalf("expected B to stop at %d/%d: %v", chunkCount-1, chunkCount, stopB)
		}
		oldChainID := stopB["interrupted_delivery_chain_id"]
		if oldChainID == "" {
			t.Fatalf("expected interrupted_delivery_chain_id on B's stop: %v", stopB)
		}

		// 3. Conversation A fetches the final chunk N/N -> retracts verdict, keeps attempt armed on chain1.
		finalOld := fx.chunk(sharedOwner, overviewIn{Scope: "all", Cursor: cur})
		if finalOld["completed"] != true {
			t.Fatalf("expected chain1 final chunk: %+v", finalOld)
		}
		if session.anyCapacityVerdict() != nil || session.anyCompactionAttempt() == nil || session.anyCompactionAttempt().ChainID != oldChainID {
			t.Fatalf("expected retracted verdict and armed old attempt %q: cap=%+v attempt=%+v", oldChainID, session.anyCapacityVerdict(), session.anyCompactionAttempt())
		}

		// Guard checks: scoped read and foreign owner's full read must NOT take over sharedOwner's armed attempt.
		scopedRes := sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "code"})
		if scopedRes.IsError {
			t.Fatalf("scoped read failed: %s", resText(t, scopedRes))
		}
		if session.anyCompactionAttempt() == nil || session.anyCompactionAttempt().ChainID != oldChainID {
			t.Fatalf("scoped read must not take over armed attempt %q: %+v", oldChainID, session.anyCompactionAttempt())
		}
		foreignRes := sessionOverview(t, root, session, "foreign-owner", overviewIn{Scope: "all"})
		if foreignRes.IsError {
			t.Fatalf("foreign full read failed: %s", resText(t, foreignRes))
		}
		if session.anyCompactionAttempt() == nil || session.anyCompactionAttempt().ChainID != oldChainID {
			t.Fatalf("foreign owner full read must not take over armed attempt %q: %+v", oldChainID, session.anyCompactionAttempt())
		}

		// 4. Conversation A starts a fresh ordinary full Overview (chain2, chunk 1/N).
		// It MUST take over the armed compactionAttempt.
		newCh1 := fx.chunk(sharedOwner, overviewIn{Scope: "all"})
		if int(newCh1["chunk_index"].(float64)) != 1 || newCh1["continuation_required"] != true {
			t.Fatalf("expected chain2 chunk 1: %+v", newCh1)
		}
		if session.anyCompactionAttempt() == nil || session.anyCompactionAttempt().ChainID == oldChainID || session.anyCompactionAttempt().ChunksServed != 1 {
			t.Fatalf("ordinary full reread must take over armed attempt at chunk 1 (old=%q): %+v", oldChainID, session.anyCompactionAttempt())
		}
		newChainID := session.anyCompactionAttempt().ChainID

		// 5. Third conversation C declares compaction right after chain2 chunk 1.
		// capacity_stop MUST blame chain2 at chunk 1, NOT the dead old chain1 at N/N.
		stopC := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "pa-c-1"))))
		if stopC["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stopC["interrupted_delivery_chain_id"] != newChainID ||
			stopC["interrupted_chunks_served"] != "1" {
			t.Fatalf("C's stop must blame chain2 (%q) at chunk 1 (not old %q at %d): %v", newChainID, oldChainID, chunkCount, stopC)
		}

		// 6. Conversation A continues chain2 chunk 2..N -> immediately retracts C's verdict.
		newCh2 := fx.chunk(sharedOwner, overviewIn{Scope: "all", Cursor: newCh1["next_cursor"].(string)})
		if int(newCh2["chunk_index"].(float64)) != 2 {
			t.Fatalf("expected chain2 chunk 2: %+v", newCh2)
		}
		if session.anyCapacityVerdict() != nil {
			t.Fatalf("continuing chain2 chunk 2 must retract C's verdict: %+v", session.anyCapacityVerdict())
		}
		drainChunkedOverview(t, root, session, sharedOwner, newCh2)
		var chk overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(resText(t, sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "all", CheckOnly: true}))), &chk); err != nil {
			t.Fatal(err)
		}
		if chk.HostCapacity == nil || chk.HostCapacity.Verdict || chk.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadDeliver {
			t.Fatalf("after draining chain2, check_only must report verdict=false / deliver: %+v", chk.HostCapacity)
		}

		// 7. A7 still holds: chain2 started before C's compaction, so its proof stays stale.
		staleProof := fx.both
		staleProof.CognitionStateVersion = machinecontract.CognitionStateV2
		staleText := fx.prove(sharedOwner, staleProof)
		if overviewMetadataValue(t, staleText, "host_delivery_status") != hostDeliveryIncomplete ||
			overviewMetadataValue(t, staleText, "model_attestation") != modelAttestationFail ||
			!strings.Contains(staleText, machinecontract.StrictAttestationReasonStalePreCompaction) {
			t.Fatalf("chain2 started before C's compaction must still reject proof as stale:\n%.800s", staleText)
		}

		// 8. Loop protection still holds: without an accepted post-compaction proof,
		// the next compaction stops immediately at chain2's final chunk N/N.
		stopD := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "pa-d-1"))))
		if stopD["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stopD["interrupted_delivery_chain_id"] != newChainID ||
			stopD["interrupted_chunks_served"] != fmt.Sprint(chunkCount) {
			t.Fatalf("unproved taken-over chain2 must stop next compaction at %d/%d on %q: %v", chunkCount, chunkCount, newChainID, stopD)
		}
	})

	// Round-3 Path B regression: after A finishes the pre-compaction chain
	// (retracting B's false verdict while compactionAttempt stays armed on the
	// old chain) and another session updates the index (changing ScopeIdentity
	// while keeping the repository aligned and non-shrinking), A starts a fresh
	// ordinary full Overview (chain2), drains it, and submits only
	// host_delivery_confirmation. Because chain2 took over compactionAttempt
	// with the new ScopeIdentity, the accepted Host confirmation closes the
	// attempt so the next compaction declaration delivers normally instead of
	// falsely tripping capacity_stop blaming the dead old chain.
	t.Run("pathB_index_change_ordinary_reread_host_confirmation_closes_taken_over_attempt", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		session := newCognitionRefreshSession()
		const sharedOwner = "shared-stdio-path-b"

		// 1. Conversation A starts chain1, reads up to penultimate chunk; B interrupts -> capacity_stop.
		ch1, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "pb-a-1")))
		chunkCount := int(ch1["chunk_count"].(float64))
		if chunkCount < 3 {
			t.Fatalf("expected >= 3 chunks for Path B, got %d", chunkCount)
		}
		oldScopeID, _ := ch1["index_sha256"].(string)
		cur := ch1["next_cursor"].(string)
		for idx := 2; idx < chunkCount; idx++ {
			next, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "all", Cursor: cur}))
			cur, _ = next["next_cursor"].(string)
		}
		stopB := capacityStopFacts(t, resText(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "pb-b-1"))))
		if stopB["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected B to hit capacity_stop: %v", stopB)
		}
		oldChainID := stopB["interrupted_delivery_chain_id"]

		// 2. A finishes chain1 final chunk -> retracts verdict, keeps attempt armed on old ScopeIdentity.
		finalOld, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "all", Cursor: cur}))
		if finalOld["completed"] != true {
			t.Fatalf("expected chain1 final chunk: %+v", finalOld)
		}
		if session.anyCapacityVerdict() != nil || session.anyCompactionAttempt() == nil || session.anyCompactionAttempt().ScopeIdentity != oldScopeID {
			t.Fatalf("expected retracted verdict and armed attempt for old ScopeIdentity %q: cap=%+v attempt=%+v", oldScopeID, session.anyCapacityVerdict(), session.anyCompactionAttempt())
		}

		// 3. Another session updates the repository index while keeping governance aligned
		// (changing ScopeIdentity without shrinking estimated_tokens).
		codePath := filepath.Join(root, "aoci.code.txt")
		codeBytes, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		oldLine := "entry-000.go[CD9S]: F:"
		newLine := "entry-000.go[CD9S]: F:updated semantic summary after concurrent session maintenance; "
		if !strings.Contains(string(codeBytes), oldLine) {
			t.Fatalf("expected %q in aoci.code.txt", oldLine)
		}
		updatedCode := strings.Replace(string(codeBytes), oldLine, newLine, 1)
		if err := os.WriteFile(codePath, []byte(updatedCode), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		snap, _, err := baseline.Snapshot(root, cfg.WalkOptions())
		if err != nil {
			t.Fatal(err)
		}
		if err := baseline.Save(root, baseline.NewBaseline(snap)); err != nil {
			t.Fatal(err)
		}

		// Verify repo is aligned and ScopeIdentity changed.
		var chkChanged overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(resText(t, sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "all", CheckOnly: true}))), &chkChanged); err != nil {
			t.Fatal(err)
		}
		if !chkChanged.Assessment.Semantic.GovernanceAligned || chkChanged.DeliveryPlan == nil || chkChanged.DeliveryPlan.ScopeIdentity == oldScopeID {
			t.Fatalf("expected aligned repo with changed ScopeIdentity (old=%q): %+v", oldScopeID, chkChanged)
		}
		newScopeID := chkChanged.DeliveryPlan.ScopeIdentity

		// 4. A starts fresh ordinary full Overview (chain2), drains it, and submits ONLY host_delivery_confirmation.
		freshCh1, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, overviewIn{Scope: "all"}))
		if freshCh1["index_sha256"] != newScopeID {
			t.Fatalf("expected chain2 to carry new ScopeIdentity %q, got %v", newScopeID, freshCh1["index_sha256"])
		}
		if session.anyCompactionAttempt() == nil || session.anyCompactionAttempt().ScopeIdentity != newScopeID || session.anyCompactionAttempt().ChainID == oldChainID {
			t.Fatalf("chain2 must take over compactionAttempt with new ScopeIdentity %q: %+v", newScopeID, session.anyCompactionAttempt())
		}
		drainChunkedOverview(t, root, session, sharedOwner, freshCh1)

		confirmRes := sessionOverview(t, root, session, sharedOwner, overviewIn{
			Scope: "all",
			HostConfirmation: &overviewHostConfirmation{
				Version:           overviewDeliveryReceiptV1,
				BodySHA256:        freshCh1["body_sha256"].(string),
				BodyBytes:         int(freshCh1["body_utf8_bytes"].(float64)),
				EndMarkerObserved: true,
			},
		})
		confirmText := resText(t, confirmRes)
		if confirmRes.IsError ||
			overviewMetadataValue(t, confirmText, "host_delivery_status") != hostDeliveryConfirmed ||
			overviewMetadataValue(t, confirmText, "server_delivery_complete") != "true" {
			t.Fatalf("host confirmation on chain2 must succeed:\n%.600s", confirmText)
		}
		if session.anyCompactionAttempt() != nil {
			t.Fatalf("accepted host confirmation on taken-over chain2 must close compactionAttempt: %+v", session.anyCompactionAttempt())
		}

		// 5. Next compaction declaration MUST deliver normally (not capacity_stop blaming old chain1).
		nextReload, _ := chunkMetadata(t, sessionOverview(t, root, session, sharedOwner, compactionReload("all", "pb-c-1")))
		if int(nextReload["chunk_index"].(float64)) != 1 || nextReload["delivery_mode"] != overviewDeliveryChunked {
			t.Fatalf("next compaction after host-confirmed chain2 must deliver normally: %+v", nextReload)
		}
	})
}

func TestCompactionAttemptProofAndChainIsolation(t *testing.T) {
	connectPair := func(t *testing.T, root string) (*mcp.ClientSession, *mcp.ClientSession) {
		t.Helper()
		server, err := NewServer(root, "test")
		if err != nil {
			t.Fatal(err)
		}
		connect := func() *mcp.ClientSession {
			t.Helper()
			ct, st := mcp.NewInMemoryTransports()
			ss, err := server.Connect(context.Background(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ss.Close() })
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(context.Background(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cs.Close() })
			return cs
		}
		return connect(), connect()
	}

	parseMeta := func(t *testing.T, text string) map[string]any {
		t.Helper()
		firstLine := strings.SplitN(text, "\n", 2)[0]
		var meta map[string]any
		if err := json.Unmarshal([]byte(firstLine), &meta); err != nil {
			t.Fatalf("parse chunk metadata JSON %q: %v", firstLine, err)
		}
		return meta
	}

	drainClientOverview := func(t *testing.T, client *mcp.ClientSession, scope string, first map[string]any) map[string]any {
		t.Helper()
		cur, _ := first["next_cursor"].(string)
		last := first
		for hops := 0; cur != "" && hops < 64; hops++ {
			args := map[string]any{"cursor": cur}
			if scope != "" {
				args["scope"] = scope
			}
			last = parseMeta(t, callVolumeTool(t, client, "aoci_overview", args))
			cur, _ = last["next_cursor"].(string)
		}
		if cur != "" {
			t.Fatalf("overview did not complete within 64 hops: %+v", last)
		}
		return last
	}

	buildScopeProofArgs := func(t *testing.T, root, scope string, failAnswers bool) map[string]any {
		t.Helper()
		fx := transportProofFixtureForScope(t, root, scope)
		report := *fx.model.ModelAttestation
		if failAnswers {
			wrong := make([]overviewChallengeAnswer, len(report.ChallengeAnswers))
			for i, ans := range report.ChallengeAnswers {
				ans.CoreF = "deliberately wrong core_f for scoped proof regression"
				wrong[i] = ans
			}
			report.ChallengeAnswers = wrong
		}
		return map[string]any{
			"scope": scope,
			"host_delivery_confirmation": map[string]any{
				"version":             fx.host.HostConfirmation.Version,
				"body_sha256":         fx.host.HostConfirmation.BodySHA256,
				"body_bytes":          fx.host.HostConfirmation.BodyBytes,
				"end_marker_observed": true,
			},
			"model_cognition_attestation": attestationMap(t, &report),
		}
	}

	t.Run("scoped_proof_does_not_close_armed_full_compaction_attempt", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			scope       string
			failAnswers bool
			wantAttest  string
		}{
			{name: "meta_failed_attestation", scope: cognition.ScopeMeta, failAnswers: true, wantAttest: modelAttestationFail},
			{name: "code_passing_attestation", scope: cognition.ScopeCode, failAnswers: false, wantAttest: modelAttestationPass},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := alignedChunkSessionRepo(t)
				clientA, _ := connectPair(t, root)

				// 1. Full compaction reload chunk 1 -> interrupted by ev2 -> capacity_stop.
				ch1 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
					"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "scoped-ev1",
				}))
				stop1 := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
					"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "scoped-ev2",
				}))
				if stop1["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
					t.Fatalf("expected capacity_stop on scoped-ev2: %v", stop1)
				}
				chainA := stop1["interrupted_delivery_chain_id"]
				if chainA == "" {
					t.Fatalf("expected interrupted_delivery_chain_id on scoped-ev2: %v", stop1)
				}

				// 2. Continue chunk 2 in order -> retracts false verdict while keeping attempt armed.
				ch2 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
					"scope": "all", "cursor": ch1["next_cursor"].(string),
				}))
				if int(ch2["chunk_index"].(float64)) != 2 {
					t.Fatalf("expected chunk 2, got %+v", ch2)
				}

				// 3. Deliver a non-all scope to completion and submit Host confirmation + Model attestation.
				scopedText := callVolumeTool(t, clientA, "aoci_overview", map[string]any{"scope": tc.scope})
				if strings.HasPrefix(scopedText, "{") {
					firstScoped := parseMeta(t, scopedText)
					lastScoped := drainClientOverview(t, clientA, tc.scope, firstScoped)
					if lastScoped["completed"] != true {
						t.Fatalf("expected scope=%s to complete: %+v", tc.scope, lastScoped)
					}
				} else if strings.Contains(scopedText, "continuation_required: true") {
					t.Fatalf("unexpected continuation on single-chunk scope=%s:\n%.400s", tc.scope, scopedText)
				}
				proofText := callVolumeTool(t, clientA, "aoci_overview", buildScopeProofArgs(t, root, tc.scope, tc.failAnswers))
				if overviewMetadataValue(t, proofText, "host_delivery_status") != hostDeliveryConfirmed ||
					overviewMetadataValue(t, proofText, "model_attestation") != tc.wantAttest {
					t.Fatalf("unexpected scope=%s proof outcome (want %s):\n%.600s", tc.scope, tc.wantAttest, proofText)
				}

				// 4. Next full compaction MUST still hit capacity_stop (attempt stayed armed).
				nextText := callVolumeTool(t, clientA, "aoci_overview", map[string]any{
					"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "scoped-ev3",
				})
				stop2 := capacityStopFacts(t, nextText)
				if stop2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
					stop2["interrupted_delivery_chain_id"] != chainA ||
					stop2["interrupted_chunks_served"] != "2" {
					t.Fatalf("scoped %s proof closed full compaction attempt; expected capacity_stop on %q at chunk 2, got:\n%.600s", tc.scope, chainA, nextText)
				}
			})
		}
	})

	t.Run("foreign_mcp_session_full_proof_does_not_close_armed_full_compaction_attempt", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		clientA, clientB := connectPair(t, root)

		// 1. Session A starts full compaction reload chunk 1 -> ev2 stops -> A continues chunk 2 (armed).
		ch1 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "for-a-ev1",
		}))
		stop1 := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "for-a-ev2",
		}))
		if stop1["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected capacity_stop on for-a-ev2: %v", stop1)
		}
		chainA := stop1["interrupted_delivery_chain_id"]
		ch2 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "cursor": ch1["next_cursor"].(string),
		}))
		if int(ch2["chunk_index"].(float64)) != 2 {
			t.Fatalf("expected chunk 2 for A, got %+v", ch2)
		}

		// 2. Independent MCP session B completes a full-scope Overview and submits passing proof.
		bCh1 := parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{"scope": "all"}))
		bLast := drainClientOverview(t, clientB, "all", bCh1)
		if bLast["completed"] != true {
			t.Fatalf("expected session B to complete full overview: %+v", bLast)
		}
		bProof := callVolumeTool(t, clientB, "aoci_overview", buildScopeProofArgs(t, root, cognition.ScopeAll, false))
		if overviewMetadataValue(t, bProof, "host_delivery_status") != hostDeliveryConfirmed ||
			overviewMetadataValue(t, bProof, "model_attestation") != modelAttestationPass {
			t.Fatalf("expected session B full proof to pass:\n%.600s", bProof)
		}

		// 3. Session A's next full compaction MUST still hit capacity_stop blaming chainA at chunk 2.
		nextText := callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "for-a-ev3",
		})
		stop2 := capacityStopFacts(t, nextText)
		if stop2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stop2["interrupted_delivery_chain_id"] != chainA ||
			stop2["interrupted_chunks_served"] != "2" {
			t.Fatalf("foreign session B full proof closed session A's compaction attempt; expected capacity_stop on %q at chunk 2, got:\n%.600s", chainA, nextText)
		}
	})

	t.Run("foreign_mcp_session_same_body_read_does_not_overwrite_capacity_chain_id", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		clientA, clientB := connectPair(t, root)

		// 1. Session A starts full compaction reload chunk 1 -> ev2 triggers capacity_stop (verdict=true).
		ch1 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "chain-a-ev1",
		}))
		stop1 := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "chain-a-ev2",
		}))
		if stop1["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected capacity_stop on chain-a-ev2: %v", stop1)
		}
		chainA := stop1["interrupted_delivery_chain_id"]

		// 2. Independent MCP session B issues an ordinary full-scope Overview of the exact same body.
		bCh1 := parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{"scope": "all"}))
		if bCh1["body_sha256"] != ch1["body_sha256"] {
			t.Fatalf("expected B to read the identical body_sha256: A=%v B=%v", ch1["body_sha256"], bCh1["body_sha256"])
		}

		// 3. Session A continues chunk 2 with its original cursor -> MUST retract A's false verdict.
		ch2 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "cursor": ch1["next_cursor"].(string),
		}))
		if int(ch2["chunk_index"].(float64)) != 2 {
			t.Fatalf("expected chunk 2 for A, got %+v", ch2)
		}

		var chk overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(callVolumeTool(t, clientA, "aoci_overview", map[string]any{"scope": "all", "check_only": true})), &chk); err != nil {
			t.Fatal(err)
		}
		if chk.HostCapacity == nil || chk.HostCapacity.Verdict || chk.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadDeliver {
			t.Fatalf("foreign session same-body read broke A's verdict retraction: %+v", chk.HostCapacity)
		}

		// 4. Without proof, A's next compaction still stops at chunk 2 on chainA (attempt remained armed).
		nextText := callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "chain-a-ev3",
		})
		stop2 := capacityStopFacts(t, nextText)
		if stop2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stop2["interrupted_delivery_chain_id"] != chainA ||
			stop2["interrupted_chunks_served"] != "2" {
			t.Fatalf("expected unproved A to stop on %q at chunk 2, got:\n%.600s", chainA, nextText)
		}
	})

	t.Run("mismatched_chain_proof_does_not_close_armed_attempt", func(t *testing.T) {
		session := newCognitionRefreshSession()
		owner := volumeDeliveryOwner{direct: "host-a"}
		const scopeID = "scope-identity-sha"
		const armedBody = "body-armed"
		const otherBody = "body-other"

		session.mu.Lock()
		armedChain := session.deliveryChainID(owner, armedBody, true)
		otherChain := session.deliveryChainID(owner, otherBody, true)
		session.ownerCapacityState(owner, true).attempt = &compactionDeliveryAttempt{
			Owner:           owner,
			ChainID:         armedChain,
			ScopeIdentity:   scopeID,
			EstimatedTokens: 20000,
			ChunkCount:      4,
			ChunksServed:    4,
		}
		wrongDelivery := overviewRendered{
			Facts: overviewDeliveryFacts{
				DeliveryMode: overviewDeliveryAttestation,
				IndexSHA256:  scopeID,
				ServerSent:   true,
			},
			Attestation: overviewAttestationResult{
				DeliveryIntegrity: deliveryIntegrityConfirmed,
				ModelAttestation:  modelAttestationPass,
				ReportProvided:    true,
			},
		}
		session.noteDeliveryChain(owner, &wrongDelivery, otherBody, false, true, false, nil, 20000)
		if session.anyCompactionAttempt() == nil || session.anyCompactionAttempt().ChainID != armedChain || wrongDelivery.Facts.ChainID != otherChain {
			session.mu.Unlock()
			t.Fatalf("proof on chain %q closed armed attempt on chain %q: attempt=%+v", otherChain, armedChain, session.anyCompactionAttempt())
		}
		// Matching chain proof closes the attempt.
		matchingDelivery := wrongDelivery
		session.noteDeliveryChain(owner, &matchingDelivery, armedBody, false, true, false, nil, 20000)
		stillOpen := session.anyCompactionAttempt()
		session.mu.Unlock()
		if stillOpen != nil {
			t.Fatalf("proof on matching chain %q did not close attempt: %+v", armedChain, stillOpen)
		}
	})
}

func TestMultiOwnerCapacityLifecycleIsolation(t *testing.T) {
	connectPair := func(t *testing.T, root string) (*mcp.ClientSession, *mcp.ClientSession) {
		t.Helper()
		server, err := NewServer(root, "test")
		if err != nil {
			t.Fatal(err)
		}
		connect := func() *mcp.ClientSession {
			t.Helper()
			ct, st := mcp.NewInMemoryTransports()
			ss, err := server.Connect(context.Background(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ss.Close() })
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(context.Background(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cs.Close() })
			return cs
		}
		return connect(), connect()
	}

	parseMeta := func(t *testing.T, text string) map[string]any {
		t.Helper()
		firstLine := strings.SplitN(text, "\n", 2)[0]
		var meta map[string]any
		if err := json.Unmarshal([]byte(firstLine), &meta); err != nil {
			t.Fatalf("parse chunk metadata JSON %q: %v", firstLine, err)
		}
		return meta
	}

	drainClientOverview := func(t *testing.T, client *mcp.ClientSession, first map[string]any) map[string]any {
		t.Helper()
		cur, _ := first["next_cursor"].(string)
		last := first
		for hops := 0; cur != "" && hops < 64; hops++ {
			last = parseMeta(t, callVolumeTool(t, client, "aoci_overview", map[string]any{"scope": "all", "cursor": cur}))
			cur, _ = last["next_cursor"].(string)
		}
		if cur != "" {
			t.Fatalf("overview did not complete within 64 hops: %+v", last)
		}
		return last
	}

	checkOnly := func(t *testing.T, client *mcp.ClientSession) overviewCheckpointEnvelope {
		t.Helper()
		raw := callVolumeTool(t, client, "aoci_overview", map[string]any{"scope": "all", "check_only": true})
		var env overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatalf("decode check_only: %v\n%s", err, raw)
		}
		return env
	}

	fullProofArgs := func(t *testing.T, root string) map[string]any {
		t.Helper()
		fx := transportProofFixtureForScope(t, root, cognition.ScopeAll)
		report := *fx.model.ModelAttestation
		return map[string]any{
			"scope": "all",
			"host_delivery_confirmation": map[string]any{
				"version":             fx.host.HostConfirmation.Version,
				"body_sha256":         fx.host.HostConfirmation.BodySHA256,
				"body_bytes":          fx.host.HostConfirmation.BodyBytes,
				"end_marker_observed": true,
			},
			"model_cognition_attestation": attestationMap(t, &report),
		}
	}

	t.Run("alternating_two_hosts_both_reach_capacity_stop", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		clientA, clientB := connectPair(t, root)

		// Round 1: both A and B declare compaction and only read chunk 1.
		chA1 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "alt-a-1",
		}))
		if int(chA1["chunk_index"].(float64)) != 1 {
			t.Fatalf("expected A round 1 chunk 1: %+v", chA1)
		}
		chB1 := parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "alt-b-1",
		}))
		if int(chB1["chunk_index"].(float64)) != 1 {
			t.Fatalf("expected B round 1 chunk 1: %+v", chB1)
		}

		// Round 2: both A and B compact again -> BOTH must hit capacity_stop independently.
		stopA2 := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "alt-a-2",
		}))
		if stopA2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stopA2["interrupted_chunks_served"] != "1" {
			t.Fatalf("expected A round 2 capacity_stop at chunk 1: %v", stopA2)
		}
		stopB2 := capacityStopFacts(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "alt-b-2",
		}))
		if stopB2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stopB2["interrupted_chunks_served"] != "1" {
			t.Fatalf("expected B round 2 capacity_stop at chunk 1: %v", stopB2)
		}

		// Both A and B check_only must retain verdict=true / capacity_stop.
		chkA := checkOnly(t, clientA)
		if chkA.HostCapacity == nil || !chkA.HostCapacity.Verdict || chkA.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop {
			t.Fatalf("expected A check_only verdict=true / capacity_stop: %+v", chkA.HostCapacity)
		}
		chkB := checkOnly(t, clientB)
		if chkB.HostCapacity == nil || !chkB.HostCapacity.Verdict || chkB.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop {
			t.Fatalf("expected B check_only verdict=true / capacity_stop: %+v", chkB.HostCapacity)
		}
	})

	t.Run("host_b_capacity_stop_and_proof_do_not_erase_host_a_verdict", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		clientA, clientB := connectPair(t, root)

		// 1. Host A compacts twice -> capacity_stop (verdict=true).
		parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "iso-a-1",
		}))
		stopA1 := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "iso-a-2",
		}))
		if stopA1["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected A capacity_stop on iso-a-2: %v", stopA1)
		}

		// 2. Host B compacts twice -> capacity_stop (verdict=true).
		parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "iso-b-1",
		}))
		stopB1 := capacityStopFacts(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "iso-b-2",
		}))
		if stopB1["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected B capacity_stop on iso-b-2: %v", stopB1)
		}

		// 3. Host A's verdict MUST still hold, and A's next compaction MUST still stop.
		chkA := checkOnly(t, clientA)
		if chkA.HostCapacity == nil || !chkA.HostCapacity.Verdict || chkA.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop {
			t.Fatalf("Host B capacity_stop erased Host A's verdict: %+v", chkA.HostCapacity)
		}
		stopA2 := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "iso-a-3",
		}))
		if stopA2["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected A to remain capacity_stop on iso-a-3: %v", stopA2)
		}

		// 4. Host B proves a complete ordinary full Overview -> clears ONLY B's verdict.
		bCh1 := parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{"scope": "all"}))
		drainClientOverview(t, clientB, bCh1)
		bProof := callVolumeTool(t, clientB, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, bProof, "host_delivery_status") != hostDeliveryConfirmed ||
			overviewMetadataValue(t, bProof, "model_attestation") != modelAttestationPass {
			t.Fatalf("expected B proof to pass:\n%.600s", bProof)
		}
		chkB := checkOnly(t, clientB)
		if chkB.HostCapacity == nil || chkB.HostCapacity.Verdict || chkB.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadDeliver {
			t.Fatalf("expected B verdict cleared after B's proof: %+v", chkB.HostCapacity)
		}

		// 5. Host A's verdict MUST STILL hold even after Host B cleared its own verdict!
		chkAAfter := checkOnly(t, clientA)
		if chkAAfter.HostCapacity == nil || !chkAAfter.HostCapacity.Verdict || chkAAfter.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop {
			t.Fatalf("Host B's proof cleared Host A's verdict: %+v", chkAAfter.HostCapacity)
		}
		stopA3 := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "iso-a-4",
		}))
		if stopA3["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected A to remain capacity_stop on iso-a-4: %v", stopA3)
		}
	})

	t.Run("host_b_proof_does_not_clear_host_a_pending_compaction", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		clientA, clientB := connectPair(t, root)

		// Host A declares compaction and reads chunk 1 (compactionPending=true for A).
		parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "pend-a-1",
		}))

		// Host B check_only must not inherit A's context_compaction reason.
		chkB := checkOnly(t, clientB)
		for _, reason := range chkB.Assessment.RefreshReasons {
			if reason == machinecontract.RefreshReasonContextCompaction {
				t.Fatalf("Host A's pending context_compaction leaked into Host B check_only: %+v", chkB.Assessment)
			}
		}

		// Host B completes an ordinary full Overview + passing proof.
		bCh1 := parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{"scope": "all"}))
		drainClientOverview(t, clientB, bCh1)
		bProof := callVolumeTool(t, clientB, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, bProof, "host_delivery_status") != hostDeliveryConfirmed ||
			overviewMetadataValue(t, bProof, "model_attestation") != modelAttestationPass {
			t.Fatalf("expected B proof to pass:\n%.600s", bProof)
		}

		// Read-tool status lines must reflect each Host's own pending compaction:
		// A still sees reasons=context_compaction; B does not.
		headerA := callVolumeTool(t, clientA, "aoci_header", map[string]any{})
		if !strings.Contains(headerA, "reasons=context_compaction") {
			t.Fatalf("Host A aoci_header must still report pending context_compaction:\n%s", headerA)
		}
		headerB := callVolumeTool(t, clientB, "aoci_header", map[string]any{})
		if strings.Contains(headerB, "context_compaction") {
			t.Fatalf("Host B aoci_header must not inherit Host A's pending context_compaction:\n%s", headerB)
		}

		// Host A's next compaction must still hit capacity_stop.
		stopA := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "pend-a-2",
		}))
		if stopA["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("Host B's proof cleared Host A's pending compaction: %v", stopA)
		}
	})

	t.Run("owner_capacity_state_eviction_is_bounded_and_preserves_active_owners", func(t *testing.T) {
		session := newCognitionRefreshSession()
		hotOwner := volumeDeliveryOwner{direct: "hot-active-host"}

		session.mu.Lock()
		// Seed hotOwner first, then flood more than capacityOwnerMax owners:
		// live/protected owners are never evicted, map stays bounded at
		// capacityOwnerMax, and overflow owners receive nil (conservative
		// capacity_stop).
		session.ownerCapacityState(hotOwner, true).verdict = &hostCapacityVerdict{
			Owner:                 hotOwner,
			FailedEstimatedTokens: 12000,
			Interruptions:         1,
		}
		overflowDenied := 0
		for i := 0; i < capacityOwnerMax+40; i++ {
			other := volumeDeliveryOwner{direct: fmt.Sprintf("transient-%03d", i)}
			st := session.ownerCapacityState(other, true)
			if st == nil {
				overflowDenied++
				continue
			}
			st.verdict = &hostCapacityVerdict{
				Owner:                 other,
				FailedEstimatedTokens: 15000,
				Interruptions:         1,
			}
		}
		mapLen := len(session.capacityStates)
		orderLen := len(session.capacityOrder)
		hotVerdict := session.capacityFor(hotOwner)
		firstOther := session.capacityFor(volumeDeliveryOwner{direct: "transient-000"})
		overflowOwner := volumeDeliveryOwner{direct: fmt.Sprintf("transient-%03d", capacityOwnerMax+10)}
		overflowFacts := session.capacityFacts(overflowOwner, 12000)
		session.mu.Unlock()

		if mapLen != capacityOwnerMax || orderLen != capacityOwnerMax {
			t.Fatalf("capacity state must stay strictly bounded at %d: map=%d order=%d", capacityOwnerMax, mapLen, orderLen)
		}
		if overflowDenied == 0 {
			t.Fatalf("expected overflow owners past %d to be denied new slots", capacityOwnerMax)
		}
		if hotVerdict == nil || hotVerdict.FailedEstimatedTokens != 12000 {
			t.Fatalf("active hotOwner verdict must never be evicted: %+v", hotVerdict)
		}
		if firstOther == nil || firstOther.FailedEstimatedTokens != 15000 {
			t.Fatalf("tracked live owner must never be evicted by overflow: %+v", firstOther)
		}
		if overflowFacts.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop {
			t.Fatalf("overflow owner must conservatively predict capacity_stop, got: %+v", overflowFacts)
		}
	})
}

// TestMultiOwnerCapacitySessionLifecycleAndDefaultCheckpoint locks the Round 6
// multi-host guarantees:
//  1. Live online hosts never have their open compaction attempts or verdicts
//     evicted by LRU when more than capacityOwnerMax online hosts connect; the
//     overflow host fails closed conservatively with capacity_stop instead of
//     breaking loop termination for the tracked hosts.
//  2. Closing transient MCP sessions reclaims their capacity state so 64
//     sequential create-compress-close sessions never evict an online Host's
//     capacity_stop verdict or source-bound checkpoint state.
//  3. Another Host's passing full proof never turns a capacity-stopped (or
//     unproved) Host's default aoci_overview(check_only=true) into valid /
//     model_full_cognition_reliable=true or drops its source-bound guidance.
func TestMultiOwnerCapacitySessionLifecycleAndDefaultCheckpoint(t *testing.T) {
	newSharedServer := func(t *testing.T, root string) *mcp.Server {
		t.Helper()
		server, err := NewServer(root, "test")
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		return server
	}
	connectClient := func(t *testing.T, server *mcp.Server) *mcp.ClientSession {
		t.Helper()
		ctx := context.Background()
		clientTransport, serverTransport := mcp.NewInMemoryTransports()
		if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
			t.Fatalf("server.Connect: %v", err)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
		cs, err := client.Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatalf("client.Connect: %v", err)
		}
		return cs
	}
	parseMeta := func(t *testing.T, raw string) map[string]any {
		t.Helper()
		first, _, _ := strings.Cut(raw, "\n")
		var meta map[string]any
		if err := json.Unmarshal([]byte(first), &meta); err != nil {
			t.Fatalf("parse chunk metadata JSON %q: %v", first, err)
		}
		return meta
	}
	checkOnly := func(t *testing.T, cs *mcp.ClientSession) overviewCheckpointEnvelope {
		t.Helper()
		raw := callVolumeTool(t, cs, "aoci_overview", map[string]any{"check_only": true})
		var env overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatalf("decode check_only JSON: %v\nraw=%s", err, raw)
		}
		return env
	}
	drainClientOverview := func(t *testing.T, cs *mcp.ClientSession, firstMeta map[string]any) {
		t.Helper()
		cur, _ := firstMeta["next_cursor"].(string)
		for cur != "" {
			nextMeta := parseMeta(t, callVolumeTool(t, cs, "aoci_overview", map[string]any{"scope": "all", "cursor": cur}))
			cur, _ = nextMeta["next_cursor"].(string)
		}
	}
	fullProofArgs := func(t *testing.T, root string) map[string]any {
		t.Helper()
		fx := transportProofFixtureForScope(t, root, cognition.ScopeAll)
		report := *fx.model.ModelAttestation
		return map[string]any{
			"scope": "all",
			"host_delivery_confirmation": map[string]any{
				"version":             fx.host.HostConfirmation.Version,
				"body_sha256":         fx.host.HostConfirmation.BodySHA256,
				"body_bytes":          fx.host.HostConfirmation.BodyBytes,
				"end_marker_observed": true,
			},
			"model_cognition_attestation": attestationMap(t, &report),
		}
	}

	t.Run("sixty_five_online_hosts_do_not_evict_each_other_and_all_reach_capacity_stop", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)
		const totalHosts = capacityOwnerMax + 1
		clients := make([]*mcp.ClientSession, totalHosts)
		for i := range clients {
			clients[i] = connectClient(t, server)
		}
		t.Cleanup(func() {
			for _, cs := range clients {
				if cs != nil {
					_ = cs.Close()
				}
			}
		})

		// Round 1: first 64 online hosts each open a tracked compaction attempt (chunk 1);
		// the 65th online host must NOT evict Host 0 and must conservatively capacity_stop.
		for i, cs := range clients {
			raw := callVolumeTool(t, cs, "aoci_overview", map[string]any{
				"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": fmt.Sprintf("r1-%d", i),
			})
			if i < capacityOwnerMax {
				meta := parseMeta(t, raw)
				if meta["delivery_mode"] != overviewDeliveryChunked || int(meta["chunk_index"].(float64)) != 1 {
					t.Fatalf("host %d round 1 expected chunk 1, got %+v", i, meta)
				}
			} else {
				stop := capacityStopFacts(t, raw)
				if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
					t.Fatalf("overflow host %d round 1 must conservatively capacity_stop instead of evicting online hosts: %v", i, stop)
				}
			}
		}

		// Round 2: ALL 65 online hosts must hit capacity_stop (zero eviction of hosts 0..63).
		for i, cs := range clients {
			raw := callVolumeTool(t, cs, "aoci_overview", map[string]any{
				"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": fmt.Sprintf("r2-%d", i),
			})
			stop := capacityStopFacts(t, raw)
			if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
				t.Fatalf("host %d round 2 expected capacity_stop, got %v", i, stop)
			}
		}

		// Closing Host 0 frees its slot so Host 64 can enter normal tracked compaction delivery.
		if err := clients[0].Close(); err != nil {
			t.Fatalf("close host 0: %v", err)
		}
		clients[0] = nil
		deadline := time.Now().Add(2 * time.Second)
		for {
			chk := checkOnly(t, clients[capacityOwnerMax])
			if chk.HostCapacity != nil && chk.HostCapacity.CompactionReload == machinecontract.OverviewCompactionReloadDeliver {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("closing host 0 did not free capacity slot for host 64: %+v", chk.HostCapacity)
			}
			time.Sleep(10 * time.Millisecond)
		}
		raw64 := callVolumeTool(t, clients[capacityOwnerMax], "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "r3-64-open",
		})
		meta64 := parseMeta(t, raw64)
		if meta64["delivery_mode"] != overviewDeliveryChunked || int(meta64["chunk_index"].(float64)) != 1 {
			t.Fatalf("host 64 after slot release expected chunk 1, got %+v", meta64)
		}
		stop64 := capacityStopFacts(t, callVolumeTool(t, clients[capacityOwnerMax], "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "r3-64-stop",
		}))
		if stop64["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("host 64 second compaction must capacity_stop: %v", stop64)
		}
	})

	t.Run("sixty_four_closed_transient_sessions_do_not_evict_online_host_a_verdict", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)
		clientA := connectClient(t, server)
		t.Cleanup(func() { _ = clientA.Close() })

		// Host A reaches capacity_stop and keeps its connection open.
		parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "keep-a-1",
		}))
		stopA := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "keep-a-2",
		}))
		if stopA["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected initial capacity_stop for A: %v", stopA)
		}

		// Sequentially open, compact (chunk 1), and close 64 transient sessions (at most 2 live at once).
		for i := 0; i < capacityOwnerMax; i++ {
			tmp := connectClient(t, server)
			meta := parseMeta(t, callVolumeTool(t, tmp, "aoci_overview", map[string]any{
				"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": fmt.Sprintf("tmp-%d", i),
			}))
			if meta["delivery_mode"] != overviewDeliveryChunked || int(meta["chunk_index"].(float64)) != 1 {
				_ = tmp.Close()
				t.Fatalf("transient host %d expected chunk 1, got %+v", i, meta)
			}
			_ = tmp.Close()
		}

		// Online Host A MUST still hold its verdict and source-bound checkpoint state.
		chkA := checkOnly(t, clientA)
		if chkA.HostCapacity == nil || !chkA.HostCapacity.Verdict ||
			chkA.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop ||
			chkA.Assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
			chkA.Assessment.Recall != cognitionRecallNone ||
			chkA.Assessment.DeliveryGuidance != machinecontract.OverviewDeliveryGuidanceSourceBound {
			t.Fatalf("64 closed transient sessions evicted online Host A state: cap=%+v assessment=%+v", chkA.HostCapacity, chkA.Assessment)
		}
		stopAAfter := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "keep-a-3",
		}))
		if stopAAfter["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("online Host A next compaction must still capacity_stop: %v", stopAAfter)
		}
	})

	t.Run("foreign_host_proof_does_not_turn_capacity_stopped_host_default_checkpoint_reliable", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)
		clientA := connectClient(t, server)
		clientB := connectClient(t, server)
		clientC := connectClient(t, server)
		t.Cleanup(func() {
			_ = clientA.Close()
			_ = clientB.Close()
			_ = clientC.Close()
		})

		// 1. Host A reaches capacity_stop.
		parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "ckpt-a-1",
		}))
		stopA := capacityStopFacts(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "ckpt-a-2",
		}))
		if stopA["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("expected capacity_stop for A: %v", stopA)
		}

		// 2. Host B completes an ordinary full Overview + passing double proof.
		bCh1 := parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{"scope": "all"}))
		drainClientOverview(t, clientB, bCh1)
		bProof := callVolumeTool(t, clientB, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, bProof, "host_delivery_status") != hostDeliveryConfirmed ||
			overviewMetadataValue(t, bProof, "model_attestation") != modelAttestationPass {
			t.Fatalf("expected B proof to pass:\n%.600s", bProof)
		}

		// 3. Host A default check_only (WITHOUT cognition-state/v2) MUST remain uncertain,
		//    model_full_cognition_reliable=false, and preserve source-bound guidance.
		chkA := checkOnly(t, clientA)
		if chkA.HostCapacity == nil || !chkA.HostCapacity.Verdict ||
			chkA.Assessment.State != cognitionStateUncertain ||
			chkA.Assessment.Receipt.State != cognitionStateUncertain ||
			chkA.Assessment.Receipt.ModelFullReliable ||
			chkA.Assessment.Receipt.ModelScopeReliable ||
			chkA.Assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
			chkA.Assessment.Recall != cognitionRecallNone ||
			chkA.Assessment.DeliveryGuidance != machinecontract.OverviewDeliveryGuidanceSourceBound {
			t.Fatalf("foreign Host B proof poisoned Host A default checkpoint: cap=%+v assessment=%+v", chkA.HostCapacity, chkA.Assessment)
		}

		// 4. Host B default check_only sees its own valid/reliable cognition.
		chkB := checkOnly(t, clientB)
		if chkB.HostCapacity == nil || chkB.HostCapacity.Verdict ||
			chkB.Assessment.State != cognitionStateValid ||
			!chkB.Assessment.Receipt.ModelFullReliable ||
			chkB.Assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired {
			t.Fatalf("Host B default checkpoint should remain valid/reliable: cap=%+v assessment=%+v", chkB.HostCapacity, chkB.Assessment)
		}

		// 5. Unproved Host C default check_only must NOT inherit Host B's valid receipt.
		chkC := checkOnly(t, clientC)
		if chkC.Assessment.State != cognitionStateInvalid || chkC.Assessment.Receipt.ModelFullReliable ||
			chkC.Assessment.Recall != cognitionRecallFull {
			t.Fatalf("unproved Host C must not inherit Host B reliable receipt: %+v", chkC.Assessment)
		}

		// 6. Once Host A ITSELF completes an explicit full Overview + passing double proof,
		//    Host A's default check_only becomes valid/reliable and clears its verdict.
		aCh1 := parseMeta(t, callVolumeTool(t, clientA, "aoci_overview", map[string]any{"scope": "all"}))
		drainClientOverview(t, clientA, aCh1)
		aProof := callVolumeTool(t, clientA, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, aProof, "host_delivery_status") != hostDeliveryConfirmed ||
			overviewMetadataValue(t, aProof, "model_attestation") != modelAttestationPass {
			t.Fatalf("expected A own proof to pass:\n%.600s", aProof)
		}
		chkAAfter := checkOnly(t, clientA)
		if chkAAfter.HostCapacity == nil || chkAAfter.HostCapacity.Verdict ||
			chkAAfter.Assessment.State != cognitionStateValid ||
			!chkAAfter.Assessment.Receipt.ModelFullReliable ||
			chkAAfter.Assessment.DeliveryGuidance != "" {
			t.Fatalf("Host A own passing proof must restore valid/reliable checkpoint: cap=%+v assessment=%+v", chkAAfter.HostCapacity, chkAAfter.Assessment)
		}
	})
}

func TestOverflowCapacityStopA7ClosedOwnerReceiptAndSaturationReason(t *testing.T) {
	newSharedServer := func(t *testing.T, root string) *mcp.Server {
		t.Helper()
		server, err := NewServer(root, "test")
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		return server
	}
	connectClient := func(t *testing.T, server *mcp.Server) *mcp.ClientSession {
		t.Helper()
		ctx := context.Background()
		clientTransport, serverTransport := mcp.NewInMemoryTransports()
		if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
			t.Fatalf("server.Connect: %v", err)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
		cs, err := client.Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatalf("client.Connect: %v", err)
		}
		return cs
	}
	parseMeta := func(t *testing.T, raw string) map[string]any {
		t.Helper()
		first, _, _ := strings.Cut(raw, "\n")
		var meta map[string]any
		if err := json.Unmarshal([]byte(first), &meta); err != nil {
			t.Fatalf("parse chunk metadata JSON %q: %v", first, err)
		}
		return meta
	}
	checkOnlyRaw := func(t *testing.T, cs *mcp.ClientSession, v2 bool) (string, overviewCheckpointEnvelope) {
		t.Helper()
		args := map[string]any{"check_only": true}
		if v2 {
			args["cognition_state_version"] = machinecontract.CognitionStateV2
		}
		raw := callVolumeTool(t, cs, "aoci_overview", args)
		var env overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatalf("decode check_only JSON: %v\nraw=%s", err, raw)
		}
		return raw, env
	}
	drainClientOverview := func(t *testing.T, cs *mcp.ClientSession, firstMeta map[string]any) {
		t.Helper()
		cur, _ := firstMeta["next_cursor"].(string)
		for cur != "" {
			nextMeta := parseMeta(t, callVolumeTool(t, cs, "aoci_overview", map[string]any{"scope": "all", "cursor": cur}))
			cur, _ = nextMeta["next_cursor"].(string)
		}
	}
	fullProofArgs := func(t *testing.T, root string) map[string]any {
		t.Helper()
		fx := transportProofFixtureForScope(t, root, cognition.ScopeAll)
		report := *fx.model.ModelAttestation
		return map[string]any{
			"scope": "all",
			"host_delivery_confirmation": map[string]any{
				"version":             fx.host.HostConfirmation.Version,
				"body_sha256":         fx.host.HostConfirmation.BodySHA256,
				"body_bytes":          fx.host.HostConfirmation.BodyBytes,
				"end_marker_observed": true,
			},
			"model_cognition_attestation": attestationMap(t, &report),
		}
	}
	saturate64Hosts := func(t *testing.T, server *mcp.Server) []*mcp.ClientSession {
		t.Helper()
		hosts := make([]*mcp.ClientSession, capacityOwnerMax)
		for i := range hosts {
			hosts[i] = connectClient(t, server)
			raw := callVolumeTool(t, hosts[i], "aoci_overview", map[string]any{
				"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": fmt.Sprintf("sat-fill-%d", i),
			})
			meta := parseMeta(t, raw)
			if meta["delivery_mode"] != overviewDeliveryChunked || int(meta["chunk_index"].(float64)) != 1 {
				t.Fatalf("fill host %d expected chunk 1, got %+v", i, meta)
			}
		}
		t.Cleanup(func() {
			for _, cs := range hosts {
				if cs != nil {
					_ = cs.Close()
				}
			}
		})
		return hosts
	}

	t.Run("overflow_host_capacity_stop_enforces_a7_consumes_refresh_and_downgrades_checkpoint", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)
		tracked := saturate64Hosts(t, server)

		// 1a. Fresh unproved overflow host H64a gets capacity_stop; subsequent default & v2
		//     checkpoints MUST stay uncertain/reliable=false/refresh_not_required/recall=none/source_bound.
		h64a := connectClient(t, server)
		t.Cleanup(func() { _ = h64a.Close() })
		stopA := capacityStopFacts(t, callVolumeTool(t, h64a, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "ovf-a-1",
		}))
		if stopA["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("H64a expected capacity_stop, got %v", stopA)
		}
		for _, v2 := range []bool{false, true} {
			_, chk := checkOnlyRaw(t, h64a, v2)
			if chk.Assessment.State != cognitionStateUncertain ||
				chk.Assessment.Receipt.State != cognitionStateUncertain ||
				chk.Assessment.Receipt.ModelFullReliable ||
				chk.Assessment.Receipt.ModelScopeReliable ||
				chk.Assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
				chk.Assessment.Recall != cognitionRecallNone ||
				chk.Assessment.DeliveryGuidance != machinecontract.OverviewDeliveryGuidanceSourceBound ||
				chk.Assessment.Receipt.LastRefreshEventID != "ovf-a-1" {
				t.Fatalf("H64a checkpoint (v2=%t) after overflow capacity_stop lost stop state: %+v", v2, chk.Assessment)
			}
			if v2 && (chk.CognitionStateV2 == nil || chk.CognitionStateV2.CurrentSystemCognitionReliable || chk.CognitionStateV2.StrictAttestationVerified) {
				t.Fatalf("H64a v2 checkpoint must not report reliable cognition: %+v", chk.CognitionStateV2)
			}
		}

		// 1b. Overflow host H64b reads complete Overview BEFORE compaction (not yet proved),
		//     then declares compaction -> capacity_stop. Submitting pre-compaction proof MUST fail (A7).
		h64b := connectClient(t, server)
		t.Cleanup(func() { _ = h64b.Close() })
		bCh1 := parseMeta(t, callVolumeTool(t, h64b, "aoci_overview", map[string]any{"scope": "all"}))
		drainClientOverview(t, h64b, bCh1)
		stopB := capacityStopFacts(t, callVolumeTool(t, h64b, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "ovf-b-1",
		}))
		if stopB["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("H64b expected capacity_stop, got %v", stopB)
		}
		bProofAfter := callVolumeTool(t, h64b, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, bProofAfter, "host_delivery_status") == hostDeliveryConfirmed ||
			overviewMetadataValue(t, bProofAfter, "model_attestation") == modelAttestationPass ||
			overviewMetadataValue(t, bProofAfter, "model_full_cognition_reliable") == "true" ||
			overviewMetadataValue(t, bProofAfter, "model_attestation_failure_reason") != machinecontract.StrictAttestationReasonStalePreCompaction {
			t.Fatalf("H64b pre-compaction proof after overflow capacity_stop breached A7:\n%.800s", bProofAfter)
		}

		// 1c. Overflow host H64c completes Overview AND passes proof BEFORE compaction,
		//     then declares compaction -> capacity_stop. Both default & v2 checkpoints MUST
		//     downgrade to uncertain/reliable=false/source_bound, generation MUST advance,
		//     and resubmitting pre-compaction proof MUST be rejected.
		h64c := connectClient(t, server)
		t.Cleanup(func() { _ = h64c.Close() })
		cCh1 := parseMeta(t, callVolumeTool(t, h64c, "aoci_overview", map[string]any{"scope": "all"}))
		drainClientOverview(t, h64c, cCh1)
		cProofBefore := callVolumeTool(t, h64c, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, cProofBefore, "model_attestation") != modelAttestationPass {
			t.Fatalf("H64c initial proof should pass:\n%.600s", cProofBefore)
		}
		_, chkCBefore := checkOnlyRaw(t, h64c, false)
		genBefore := chkCBefore.Assessment.Receipt.RefreshGeneration
		stopC := capacityStopFacts(t, callVolumeTool(t, h64c, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "ovf-c-1",
		}))
		if stopC["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop {
			t.Fatalf("H64c expected capacity_stop, got %v", stopC)
		}
		for _, v2 := range []bool{false, true} {
			_, chkC := checkOnlyRaw(t, h64c, v2)
			if chkC.Assessment.State != cognitionStateUncertain ||
				chkC.Assessment.Receipt.State != cognitionStateUncertain ||
				chkC.Assessment.Receipt.ModelFullReliable ||
				chkC.Assessment.Receipt.ModelScopeReliable ||
				chkC.Assessment.Receipt.RefreshGeneration <= genBefore ||
				chkC.Assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
				chkC.Assessment.Recall != cognitionRecallNone ||
				chkC.Assessment.DeliveryGuidance != machinecontract.OverviewDeliveryGuidanceSourceBound ||
				chkC.Assessment.Receipt.LastRefreshEventID != "ovf-c-1" {
				t.Fatalf("H64c checkpoint (v2=%t) after overflow capacity_stop remained reliable or did not advance generation (before=%d): %+v", v2, genBefore, chkC.Assessment)
			}
			if v2 && (chkC.CognitionStateV2 == nil || chkC.CognitionStateV2.CurrentSystemCognitionReliable || chkC.CognitionStateV2.StrictAttestationVerified) {
				t.Fatalf("H64c v2 checkpoint after overflow capacity_stop must not claim reliable cognition: %+v", chkC.CognitionStateV2)
			}
		}
		cProofAfter := callVolumeTool(t, h64c, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, cProofAfter, "model_attestation") == modelAttestationPass ||
			overviewMetadataValue(t, cProofAfter, "host_delivery_status") == hostDeliveryConfirmed ||
			overviewMetadataValue(t, cProofAfter, "model_attestation_failure_reason") != machinecontract.StrictAttestationReasonStalePreCompaction {
			t.Fatalf("H64c re-submitted pre-compaction proof after overflow capacity_stop breached A7:\n%.800s", cProofAfter)
		}

		// Tracked Host 0 must still hold its attempt and reach real capacity_stop (zero eviction).
		stop0 := capacityStopFacts(t, callVolumeTool(t, tracked[0], "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "tracked-0-2",
		}))
		if stop0["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stop0["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded {
			t.Fatalf("tracked host 0 must still hit host capacity_stop: %v", stop0)
		}
	})

	t.Run("closing_last_proved_session_never_leaks_reliable_receipt_to_other_or_new_sessions", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)
		clientB := connectClient(t, server)
		clientC := connectClient(t, server)
		t.Cleanup(func() {
			_ = clientC.Close()
		})

		// 1. Host B completes full Overview + passing double proof.
		bCh1 := parseMeta(t, callVolumeTool(t, clientB, "aoci_overview", map[string]any{"scope": "all"}))
		drainClientOverview(t, clientB, bCh1)
		bProof := callVolumeTool(t, clientB, "aoci_overview", fullProofArgs(t, root))
		if overviewMetadataValue(t, bProof, "model_attestation") != modelAttestationPass {
			t.Fatalf("expected B proof pass:\n%.600s", bProof)
		}

		// 2. Unproved Host C sees invalid / recall=full while B is open.
		_, chkCBefore := checkOnlyRaw(t, clientC, false)
		if chkCBefore.Assessment.State != cognitionStateInvalid || chkCBefore.Assessment.Receipt.ModelFullReliable ||
			chkCBefore.Assessment.Recall != cognitionRecallFull {
			t.Fatalf("Host C before B close should be unestablished: %+v", chkCBefore.Assessment)
		}

		// 3. Close B (the ONLY proved session so ownerReceipts becomes empty) and wait for disconnect.
		if err := clientB.Close(); err != nil {
			t.Fatalf("close B: %v", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			count := 0
			for range server.Sessions() {
				count++
			}
			if count == 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)

		// 4. Existing unproved Host C MUST still be invalid/reliable=false on default checkpoint AND aoci_header.
		_, chkCAfter := checkOnlyRaw(t, clientC, false)
		if chkCAfter.Assessment.State != cognitionStateInvalid ||
			chkCAfter.Assessment.Receipt.ModelFullReliable ||
			chkCAfter.Assessment.Receipt.ModelScopeReliable ||
			chkCAfter.Assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview ||
			chkCAfter.Assessment.Recall != cognitionRecallFull {
			t.Fatalf("Host C inherited closed Host B reliable receipt on default checkpoint: %+v", chkCAfter.Assessment)
		}
		headerC := callVolumeTool(t, clientC, "aoci_header", map[string]any{})
		if !strings.Contains(headerC, "refresh_status=refresh_ready_for_overview") {
			t.Fatalf("Host C aoci_header inherited closed Host B reliable receipt:\n%s", headerC)
		}

		// 5. Brand-new Host D connecting after B closed MUST also see unestablished cognition.
		clientD := connectClient(t, server)
		t.Cleanup(func() { _ = clientD.Close() })
		_, chkD := checkOnlyRaw(t, clientD, false)
		if chkD.Assessment.State != cognitionStateInvalid ||
			chkD.Assessment.Receipt.ModelFullReliable ||
			chkD.Assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview ||
			chkD.Assessment.Recall != cognitionRecallFull {
			t.Fatalf("new Host D inherited closed Host B reliable receipt: %+v", chkD.Assessment)
		}
		headerD := callVolumeTool(t, clientD, "aoci_header", map[string]any{})
		if !strings.Contains(headerD, "refresh_status=refresh_ready_for_overview") {
			t.Fatalf("new Host D aoci_header inherited closed Host B reliable receipt:\n%s", headerD)
		}
	})

	t.Run("overflow_capacity_stop_distinguishes_server_tracking_saturation_from_host_capacity", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)
		tracked := saturate64Hosts(t, server)

		h64 := connectClient(t, server)
		t.Cleanup(func() { _ = h64.Close() })

		// Check_only on overflow host reports saturation reason, NOT a host capacity verdict.
		rawChk, chk := checkOnlyRaw(t, h64, false)
		if chk.HostCapacity == nil || chk.HostCapacity.Verdict ||
			chk.HostCapacity.FailedEstimatedTokens != 0 ||
			chk.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop ||
			chk.HostCapacity.CompactionReloadReason != machinecontract.OverviewFallbackCapacityTrackingSaturated ||
			!strings.Contains(rawChk, `"compaction_reload_reason":"server_capacity_tracking_saturated"`) {
			t.Fatalf("overflow check_only must distinguish server tracking saturation from host verdict: raw=%s", rawChk)
		}

		// Compaction reload on overflow host returns capacity_stop with server_capacity_tracking_saturated,
		// source-bound guidance, zero failed_estimated_tokens/interruptions, and wording that explains
		// server concurrent host tracking saturation (never claiming this Host's context cannot hold it).
		rawStop := callVolumeTool(t, h64, "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "sat-reason-1",
		})
		stop := capacityStopFacts(t, rawStop)
		if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			stop["fallback_reason"] != machinecontract.OverviewFallbackCapacityTrackingSaturated ||
			stop["delivery_guidance"] != machinecontract.OverviewDeliveryGuidanceSourceBound ||
			stop["capacity_failed_estimated_tokens"] != "0" ||
			stop["capacity_interruptions"] != "0" {
			t.Fatalf("overflow capacity_stop must carry server_capacity_tracking_saturated without host failure metrics: %v", stop)
		}
		nextAction := overviewMetadataValue(t, rawStop, "next_action")
		if strings.Contains(nextAction, "This Host's context cannot hold") || strings.Contains(nextAction, "本宿主的上下文装不下") {
			t.Fatalf("overflow capacity_stop next_action must not claim Host context cannot hold Overview: %q", nextAction)
		}
		if !strings.Contains(strings.ToLower(nextAction), "online") && !strings.Contains(nextAction, "同时在线") {
			t.Fatalf("overflow capacity_stop next_action should explain server concurrent online host limit: %q", nextAction)
		}

		// Contrast: tracked host 0 hitting real second compaction carries host_context_capacity_exceeded.
		rawHostStop := callVolumeTool(t, tracked[0], "aoci_overview", map[string]any{
			"scope": "all", "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "host-reason-2",
		})
		hostStop := capacityStopFacts(t, rawHostStop)
		if hostStop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
			hostStop["fallback_reason"] != machinecontract.OverviewFallbackHostContextCapacityExceeded ||
			hostStop["capacity_interruptions"] != "1" {
			t.Fatalf("real host capacity_stop must keep host_context_capacity_exceeded: %v", hostStop)
		}
		rawChk0, chk0 := checkOnlyRaw(t, tracked[0], false)
		if chk0.HostCapacity == nil || !chk0.HostCapacity.Verdict ||
			chk0.HostCapacity.CompactionReloadReason != machinecontract.OverviewFallbackHostContextCapacityExceeded ||
			!strings.Contains(rawChk0, `"compaction_reload_reason":"host_context_capacity_exceeded"`) {
			t.Fatalf("real host check_only must report host_context_capacity_exceeded: raw=%s", rawChk0)
		}

		// Ledger must record the distinct fallback_reason for the saturation stop.
		events := readLedgerOps(t, root)
		sawSatLedger := false
		for _, ev := range events {
			if ev["op"] == "overview_capacity_stop" && ev["fallback_reason"] == machinecontract.OverviewFallbackCapacityTrackingSaturated {
				sawSatLedger = true
				break
			}
		}
		if !sawSatLedger {
			t.Fatalf("expected overview_capacity_stop ledger event with fallback_reason=server_capacity_tracking_saturated")
		}
	})
}

func TestOverflowOnlineHostsNeverEvictStopAndRuntimeWordingDistinguishesSaturation(t *testing.T) {
	newSharedServer := func(t *testing.T, root string) *mcp.Server {
		t.Helper()
		server, err := NewServer(root, "test")
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		return server
	}
	connectClient := func(t *testing.T, server *mcp.Server) *mcp.ClientSession {
		t.Helper()
		ctx := context.Background()
		clientTransport, serverTransport := mcp.NewInMemoryTransports()
		if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
			t.Fatalf("server.Connect: %v", err)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "test-host", Version: "1.0.0"}, nil)
		cs, err := client.Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatalf("client.Connect: %v", err)
		}
		return cs
	}
	parseMeta := func(t *testing.T, raw string) map[string]any {
		t.Helper()
		first, _, _ := strings.Cut(raw, "\n")
		var meta map[string]any
		if err := json.Unmarshal([]byte(first), &meta); err != nil {
			t.Fatalf("parse chunk metadata JSON %q: %v", first, err)
		}
		return meta
	}
	checkOnlyRaw := func(t *testing.T, cs *mcp.ClientSession, v2 bool) (string, overviewCheckpointEnvelope) {
		t.Helper()
		args := map[string]any{"check_only": true}
		if v2 {
			args["cognition_state_version"] = machinecontract.CognitionStateV2
		}
		raw := callVolumeTool(t, cs, "aoci_overview", args)
		var out overviewCheckpointEnvelope
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("unmarshal check_only (v2=%t): %v\nraw=%s", v2, err, raw)
		}
		return raw, out
	}

	t.Run("more_than_256_overflow_online_hosts_retain_consumed_stop_without_reopening_reload_loop", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)

		// Occupy all 64 tracked capacity slots with live online hosts.
		tracked := make([]*mcp.ClientSession, capacityOwnerMax)
		for i := range capacityOwnerMax {
			cs := connectClient(t, server)
			tracked[i] = cs
			t.Cleanup(func() { _ = cs.Close() })
			meta := parseMeta(t, callVolumeTool(t, cs, "aoci_overview", map[string]any{
				"scope":            "all",
				"refresh_reasons":  []string{"context_compaction"},
				"refresh_event_id": fmt.Sprintf("r8-tracked-%d", i),
			}))
			if meta["chunk_index"] != float64(1) {
				t.Fatalf("tracked host %d expected chunk 1, got %v", i, meta)
			}
		}

		// Connect >256 overflow online hosts (260 overflow hosts => 324 total online hosts)
		// and trigger capacity_stop on every one of them without closing any session.
		const overflowCount = 260
		overflow := make([]*mcp.ClientSession, overflowCount)
		for i := range overflowCount {
			cs := connectClient(t, server)
			overflow[i] = cs
			stop := capacityStopFacts(t, callVolumeTool(t, cs, "aoci_overview", map[string]any{
				"scope":            "all",
				"refresh_reasons":  []string{"context_compaction"},
				"refresh_event_id": fmt.Sprintf("r8-ovf-%d", i),
			}))
			if stop["delivery_mode"] != machinecontract.OverviewDeliveryModeCapacityStop ||
				stop["fallback_reason"] != machinecontract.OverviewFallbackCapacityTrackingSaturated {
				t.Fatalf("overflow host %d expected tracking-saturated capacity_stop, got %v", i, stop)
			}
		}
		t.Cleanup(func() {
			for _, cs := range overflow {
				_ = cs.Close()
			}
		})

		// The earliest overflow hosts (indices 0, 1, 2, 3 — previously evicted past 256)
		// MUST keep uncertain / refresh_not_required / recall=none / source-bound on BOTH
		// default AND cognition-state/v2 check_only, never reopening a reload loop.
		for _, idx := range []int{0, 1, 2, 3, overflowCount - 1} {
			wantEvent := fmt.Sprintf("r8-ovf-%d", idx)
			for _, v2 := range []bool{false, true} {
				_, chk := checkOnlyRaw(t, overflow[idx], v2)
				if chk.Assessment.State != cognitionStateUncertain ||
					chk.Assessment.Receipt.State != cognitionStateUncertain ||
					chk.Assessment.Receipt.ModelFullReliable ||
					chk.Assessment.Receipt.ModelScopeReliable ||
					chk.Assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
					chk.Assessment.Recall != cognitionRecallNone ||
					chk.Assessment.DeliveryGuidance != machinecontract.OverviewDeliveryGuidanceSourceBound ||
					chk.Assessment.Receipt.LastRefreshEventID != wantEvent {
					t.Fatalf("overflow host %d checkpoint (v2=%t) lost consumed stop and reopened reload loop: %+v", idx, v2, chk.Assessment)
				}
				if chk.HostCapacity == nil || chk.HostCapacity.Verdict ||
					chk.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadCapacityStop ||
					chk.HostCapacity.CompactionReloadReason != machinecontract.OverviewFallbackCapacityTrackingSaturated {
					t.Fatalf("overflow host %d checkpoint (v2=%t) host_capacity mismatch: %+v", idx, v2, chk.HostCapacity)
				}
			}
		}

		// Closing overflow[1:] and tracked[0] frees a tracked slot; overflow[0] keeps
		// its consumed stop until it acquires that slot on a new compaction reload.
		for _, cs := range overflow[1:] {
			if err := cs.Close(); err != nil {
				t.Fatalf("close overflow host: %v", err)
			}
		}
		if err := tracked[0].Close(); err != nil {
			t.Fatalf("close tracked[0]: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			count := 0
			for range server.Sessions() {
				count++
			}
			if count == capacityOwnerMax {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		// overflow[0] still retains its consumed stop (no loop reopened) while check_only now sees a free slot.
		_, chkBeforeSlot := checkOnlyRaw(t, overflow[0], true)
		if chkBeforeSlot.Assessment.State != cognitionStateUncertain ||
			chkBeforeSlot.Assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
			chkBeforeSlot.Assessment.Recall != cognitionRecallNone ||
			chkBeforeSlot.HostCapacity == nil ||
			chkBeforeSlot.HostCapacity.CompactionReload != machinecontract.OverviewCompactionReloadDeliver {
			t.Fatalf("overflow[0] after slot freed must retain consumed stop until reload: %+v cap=%+v",
				chkBeforeSlot.Assessment, chkBeforeSlot.HostCapacity)
		}
		// Acquiring the freed slot on a new compaction reload delivers chunk 1 and clears overflowStop.
		metaSlot := parseMeta(t, callVolumeTool(t, overflow[0], "aoci_overview", map[string]any{
			"scope":            "all",
			"refresh_reasons":  []string{"context_compaction"},
			"refresh_event_id": "r8-ovf-0-acquired-slot",
		}))
		if metaSlot["chunk_index"] != float64(1) {
			t.Fatalf("overflow[0] acquiring freed slot expected chunk 1, got %v", metaSlot)
		}
		// Close overflow[0] and verify live server sessions drop to 63.
		if err := overflow[0].Close(); err != nil {
			t.Fatalf("close overflow[0]: %v", err)
		}
		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			count := 0
			for range server.Sessions() {
				count++
			}
			if count == capacityOwnerMax-1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		_, _ = checkOnlyRaw(t, tracked[1], true)
		count := 0
		for range server.Sessions() {
			count++
		}
		if count != capacityOwnerMax-1 {
			t.Fatalf("expected %d remaining live server sessions after closing overflow hosts and tracked[0], got %d", capacityOwnerMax-1, count)
		}
	})

	t.Run("runtime_wording_distinguishes_server_capacity_tracking_saturated", func(t *testing.T) {
		root := alignedChunkSessionRepo(t)
		server := newSharedServer(t, root)
		client := connectClient(t, server)
		t.Cleanup(func() { _ = client.Close() })

		// 1. Live MCP aoci_rules tool response must explain server_capacity_tracking_saturated.
		rulesOut := callVolumeTool(t, client, "aoci_rules", map[string]any{})
		if !strings.Contains(rulesOut, machinecontract.OverviewFallbackHostContextCapacityExceeded) ||
			!strings.Contains(rulesOut, machinecontract.OverviewFallbackCapacityTrackingSaturated) {
			t.Fatalf("aoci_rules runtime contract must distinguish %s and %s:\n%s",
				machinecontract.OverviewFallbackHostContextCapacityExceeded,
				machinecontract.OverviewFallbackCapacityTrackingSaturated, rulesOut)
		}

		// 2. Live MCP tools/list description & refresh_reasons schema description for aoci_overview
		// must explain server_capacity_tracking_saturated.
		listed, err := client.ListTools(context.Background(), &mcp.ListToolsParams{})
		if err != nil {
			t.Fatalf("ListTools: %v", err)
		}
		var overviewTool *mcp.Tool
		for _, tool := range listed.Tools {
			if tool.Name == "aoci_overview" {
				overviewTool = tool
				break
			}
		}
		if overviewTool == nil {
			t.Fatalf("ListTools missing aoci_overview")
		}
		if !strings.Contains(overviewTool.Description, machinecontract.OverviewFallbackHostContextCapacityExceeded) ||
			!strings.Contains(overviewTool.Description, machinecontract.OverviewFallbackCapacityTrackingSaturated) {
			t.Fatalf("aoci_overview tool description must distinguish %s and %s:\n%s",
				machinecontract.OverviewFallbackHostContextCapacityExceeded,
				machinecontract.OverviewFallbackCapacityTrackingSaturated, overviewTool.Description)
		}
		schemaBytes, err := json.Marshal(overviewTool.InputSchema)
		if err != nil {
			t.Fatalf("marshal aoci_overview input schema: %v", err)
		}
		if !strings.Contains(string(schemaBytes), machinecontract.OverviewFallbackCapacityTrackingSaturated) {
			t.Fatalf("aoci_overview input schema must mention %s:\n%s",
				machinecontract.OverviewFallbackCapacityTrackingSaturated, string(schemaBytes))
		}

		// 3. Bilingual runtime assets (runtime-rules, overview-description, hook.codex_compact_context)
		// must all mention server_capacity_tracking_saturated and not claim all capacity_stop means Host overflow.
		for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
			rulesText, err := textassets.Load(locale, textassets.ContractRuntimeRules)
			if err != nil {
				t.Fatalf("load runtime-rules (%s): %v", locale, err)
			}
			if !strings.Contains(rulesText, machinecontract.OverviewFallbackCapacityTrackingSaturated) {
				t.Fatalf("runtime-rules (%s) missing %s", locale, machinecontract.OverviewFallbackCapacityTrackingSaturated)
			}
			descText, err := textassets.Load(locale, textassets.ContractMCPOverviewDescription)
			if err != nil {
				t.Fatalf("load overview-description (%s): %v", locale, err)
			}
			if !strings.Contains(descText, machinecontract.OverviewFallbackCapacityTrackingSaturated) {
				t.Fatalf("overview-description (%s) missing %s", locale, machinecontract.OverviewFallbackCapacityTrackingSaturated)
			}
			hookMsg, err := textassets.Message(locale, "hook.codex_compact_context", "evt-1", "evt-1")
			if err != nil {
				t.Fatalf("load hook.codex_compact_context (%s): %v", locale, err)
			}
			if !strings.Contains(hookMsg, machinecontract.OverviewFallbackHostContextCapacityExceeded) ||
				!strings.Contains(hookMsg, machinecontract.OverviewFallbackCapacityTrackingSaturated) {
				t.Fatalf("hook.codex_compact_context (%s) must distinguish %s and %s:\n%s",
					locale, machinecontract.OverviewFallbackHostContextCapacityExceeded,
					machinecontract.OverviewFallbackCapacityTrackingSaturated, hookMsg)
			}
		}
	})
}

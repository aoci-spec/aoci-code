package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func overviewProofEvents(t *testing.T, root string) []ledger.Event {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".aoci/ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var events []ledger.Event
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event ledger.Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(event.Op, "overview_") {
			events = append(events, event)
		}
	}
	return events
}

func TestAttestationSchemaBoundaryDiagnosticsAndScoringStates(t *testing.T) {
	for _, key := range []string{"object", "object_ref", "object_identity"} {
		t.Run(key, func(t *testing.T) {
			root := buildObservedVolumeRepo(t)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.LedgerEnabled = true
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			session := connectMCPClient(t, root)
			first := callVolumeTool(t, session, "aoci_overview", map[string]any{})
			args := volumeAttestationArguments(t, root, first, false)
			report := args["model_cognition_attestation"].(map[string]any)
			if key != "object_identity" {
				for _, value := range report["challenge_answers"].([]any) {
					answer := value.(map[string]any)
					answer[key] = answer["object_identity"]
					delete(answer, "object_identity")
				}
			}
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "aoci_overview", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			events := overviewProofEvents(t, root)
			ops := map[string]int{}
			for _, event := range events {
				ops[event.Op+":"+event.Result]++
			}
			if ops["overview_delivery_completed:completed"] != 1 {
				t.Fatal("delivery completion not distinct")
			}
			if key != "object_identity" {
				if !result.IsError || !strings.Contains(resText(t, result), "object_identity") || !strings.Contains(resText(t, result), "additionalProperties=false") {
					t.Fatalf("missing precise schema diagnostic: %s", resText(t, result))
				}
				if ops["overview_attestation_schema_rejected:schema_rejected"] != 1 || ops["overview_attestation_scoring_started:started"] != 0 || ops["overview_attestation_schema_accepted:accepted"] != 0 || ops["overview_attestation_scored:fail"] != 0 {
					t.Fatalf("schema error reached scorer: %v", events)
				}
				if strings.Contains(resText(t, result), "cognition_usable") || strings.Contains(resText(t, result), "model_attestation: fail") {
					t.Fatal("schema rejection claimed semantic cognition state")
				}
			} else {
				if result.IsError || !strings.Contains(resText(t, result), "model_attestation: pass") {
					t.Fatalf("correct schema failed: %s", resText(t, result))
				}
				for _, op := range []string{"overview_host_confirmation_accepted:accepted", "overview_attestation_schema_accepted:accepted", "overview_attestation_scoring_started:started", "overview_attestation_scored:pass"} {
					if ops[op] != 1 {
						t.Fatalf("missing %s: %v", op, events)
					}
				}
				// A schema-valid identity error reaches the unchanged semantic scorer.
				for _, value := range report["challenge_answers"].([]any) {
					value.(map[string]any)["object_identity"] = "code:wrong.go"
				}
				result, err = session.CallTool(context.Background(), &mcp.CallToolParams{Name: "aoci_overview", Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				if result.IsError || !strings.Contains(resText(t, result), "model_attestation: fail") {
					t.Fatal("semantic failure not reported distinctly")
				}
				events = overviewProofEvents(t, root)
				if events[len(events)-2].Op == "overview_attestation_schema_rejected" {
					t.Fatal("semantic failure misclassified")
				}
				found := false
				for _, event := range events {
					if event.Op == "overview_attestation_scored" && event.Result == "fail" {
						found = true
					}
				}
				if !found {
					t.Fatal("semantic failure event missing")
				}
			}
		})
	}
}

// #235: known-delivery continuation rejections (cursor mismatch, invalid cursor,
// snapshot changed) write one Ledger row carrying op, fail_code, delivery_chain_id,
// chunk_index, index_sha256, and (for snapshot_changed) a path-free fallback_reason
// change category, without bumping schema_version or leaking cursor/path/body bytes.
func TestOverviewContinuationRejectionsRecordSanitizedLedgerRows(t *testing.T) {
	flipLastHex := func(s string) string {
		if s[len(s)-1] == '0' {
			return s[:len(s)-1] + "1"
		}
		return s[:len(s)-1] + "0"
	}
	for _, tc := range []struct {
		name           string
		wantFailCode   string
		wantFallback   string
		trigger        func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) string
		forbiddenToken string
	}{
		{
			name:         "cursor_chain_mismatch",
			wantFailCode: "overview_cursor_chain_mismatch",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) string {
				bad := flipLastHex(cursor)
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: bad})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_chain_mismatch") {
					t.Fatalf("unexpected result: err=%v text=%s", res.IsError, resText(t, res))
				}
				return bad
			},
		},
		{
			name:         "cursor_invalid",
			wantFailCode: "overview_cursor_invalid",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) string {
				bad := cursor[:len(cursor)-1] + "Z"
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: bad})
				if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
					t.Fatalf("unexpected result: err=%v text=%s", res.IsError, resText(t, res))
				}
				return bad
			},
		},
		{
			name:           "snapshot_changed_source",
			wantFailCode:   "overview_snapshot_changed",
			wantFallback:   "source_changed",
			forbiddenToken: "entry-000.go",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) string {
				src := filepath.Join(root, "entry-000.go")
				orig, err := os.ReadFile(src)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(src, append(orig, []byte("// secret-sentinel-body\n")...), 0o644); err != nil {
					t.Fatal(err)
				}
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cursor})
				txt := resText(t, res)
				if !res.IsError || !strings.Contains(txt, "overview_snapshot_changed") || strings.Contains(txt, "source_changed") {
					t.Fatalf("caller error text must stay overview_snapshot_changed: err=%v text=%s", res.IsError, txt)
				}
				return cursor
			},
		},
		{
			name:         "snapshot_changed_chunk_tokens",
			wantFailCode: "overview_snapshot_changed",
			wantFallback: "chunk_tokens_changed",
			trigger: func(t *testing.T, root string, session *cognitionRefreshSession, cursor string) string {
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.OverviewDelivery.ChunkTokens += 1000
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cursor})
				txt := resText(t, res)
				if !res.IsError || !strings.Contains(txt, "overview_snapshot_changed") || strings.Contains(txt, "chunk_tokens_changed") {
					t.Fatalf("caller error text must stay overview_snapshot_changed: err=%v text=%s", res.IsError, txt)
				}
				return cursor
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chunkSessionRepo(t)
			session := newCognitionRefreshSession()

			first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
			cursor, _ := first["next_cursor"].(string)
			wantIndexSHA, _ := first["index_sha256"].(string)
			usedCursor := tc.trigger(t, root, session, cursor)

			rawLedger, err := os.ReadFile(filepath.Join(root, ".aoci", "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var matchedLine string
			var matched ledger.Event
			for _, line := range strings.Split(strings.TrimSpace(string(rawLedger)), "\n") {
				var ev ledger.Event
				if json.Unmarshal([]byte(line), &ev) == nil && ev.Op == "overview_continuation_rejected" {
					matchedLine = line
					matched = ev
				}
			}
			if matchedLine == "" {
				t.Fatalf("missing overview_continuation_rejected row in ledger:\n%s", rawLedger)
			}
			if matched.SchemaVersion != 9 {
				t.Fatalf("schema_version = %d, want 9", matched.SchemaVersion)
			}
			if matched.FailCode != tc.wantFailCode || matched.Result != ledger.ResultRejected ||
				matched.FallbackReason != tc.wantFallback || !strings.HasPrefix(matched.DeliveryChainID, "chain-") ||
				matched.ChunkIndex != 1 || matched.ChunkCount != int(first["chunk_count"].(float64)) || matched.ChunkCount < 2 ||
				matched.IndexSHA256 != wantIndexSHA {
				t.Fatalf("unexpected continuation rejection event: %+v (want chunk_count=%v)", matched, first["chunk_count"])
			}
			// Privacy: never leak cursor bytes, file paths, or source content.
			for _, forbidden := range []string{"v2:", usedCursor, "secret-sentinel-body", tc.forbiddenToken} {
				if forbidden != "" && strings.Contains(matchedLine, forbidden) {
					t.Fatalf("ledger row leaked %q: %s", forbidden, matchedLine)
				}
			}
		})
	}
}

// #235: overview_capacity_stop carries its triggering threshold in existing
// Ledger fields without bumping schema_version.
func TestOverviewCapacityStopLedgerCarriesTriggerThreshold(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()
	first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
	wantThreshold := int(first["estimated_tokens"].(float64))
	wantChunks := int(first["chunk_count"].(float64))
	capacityStopFacts(t, resText(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2"))))

	var found *ledger.Event
	for _, ev := range overviewProofEvents(t, root) {
		if ev.Op == "overview_capacity_stop" {
			copyEv := ev
			found = &copyEv
		}
	}
	if found == nil {
		t.Fatal("missing overview_capacity_stop ledger event")
	}
	if found.SchemaVersion != 9 {
		t.Fatalf("schema_version = %d, want 9", found.SchemaVersion)
	}
	wantSub := fmt.Sprintf("failed_estimated_tokens=%d interrupted_chunks=1/%d interruptions=1", wantThreshold, wantChunks)
	if !strings.Contains(found.Result, wantSub) {
		t.Fatalf("overview_capacity_stop result = %q, want substring %q", found.Result, wantSub)
	}
}

// Kills surviving mutants V06, S02, S06, S08, G01, G02, G03, G04, G09, G10, G11
// by driving each source-guard change category and handler/postflight rejection
// site, verifying both the Ledger fallback_reason category and that the active
// compaction attempt is marked exempt.
func TestOverviewGuardCategoriesAndPostflightRejectionMarking(t *testing.T) {
	latestRejected := func(t *testing.T, root string) ledger.Event {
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

	// V06: handler-level entry/view mismatch (scope_changed) must both record
	// fallback_reason and mark the open compaction attempt exempt.
	t.Run("V06_handler_mismatch_marks_attempt_exempt", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		cur := ev1["next_cursor"].(string)

		// Send scope=all cursor with scope=code -> volumeEntrySnapshotMismatchKind == "scope_changed".
		res := sessionOverview(t, root, session, "host", overviewIn{Scope: "code", Cursor: cur})
		if !res.IsError || !strings.Contains(resText(t, res), "overview_snapshot_changed") {
			t.Fatalf("V06 expected overview_snapshot_changed, got err=%v text=%s", res.IsError, resText(t, res))
		}
		ev := latestRejected(t, root)
		if ev.FallbackReason != "scope_identity_changed" || ev.ChunkCount < 2 {
			t.Fatalf("V06 unexpected ledger event: %+v", ev)
		}
		ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
		if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || session.anyCapacityVerdict() != nil {
			t.Fatalf("V06: mismatch rejection must exempt ev1 so ev2 delivers cleanly: ev2=%+v cap=%+v", ev2, session.anyCapacityVerdict())
		}
	})

	// S02, S06, S08, G09: postflight guard (after renderOverviewDelivery, via
	// overviewRenderedHook) detects on-disk cognition file modification, records
	// fallback_reason="cognition_snapshot_changed", and marks the open attempt exempt.
	t.Run("S02_S06_S08_G09_postflight_guard_cognition_snapshot_changed", func(t *testing.T) {
		root := chunkSessionRepo(t)
		session := newCognitionRefreshSession()
		ev1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev1")))
		cur := ev1["next_cursor"].(string)

		codePath := filepath.Join(root, "aoci.code.txt")
		origCode, err := os.ReadFile(codePath)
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
			_ = os.WriteFile(codePath, append(append([]byte{}, origCode...), []byte("\n")...), 0o644)
		}
		t.Cleanup(func() {
			overviewRenderedHook = origHook
			_ = os.WriteFile(codePath, origCode, 0o644)
		})

		res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur})
		if !hookFired || !res.IsError || !strings.Contains(resText(t, res), "overview_snapshot_changed") {
			t.Fatalf("postflight guard must reject with overview_snapshot_changed: fired=%v err=%v text=%s", hookFired, res.IsError, resText(t, res))
		}
		ev := latestRejected(t, root)
		if ev.FallbackReason != "cognition_snapshot_changed" || ev.FailCode != "overview_snapshot_changed" {
			t.Fatalf("S06/G09: expected cognition_snapshot_changed in postflight ledger row, got %+v", ev)
		}
		// Restore code volume and confirm ev2 is exempted (kills S08).
		if err := os.WriteFile(codePath, origCode, 0o644); err != nil {
			t.Fatal(err)
		}
		ev2, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", compactionReload("all", "ev2")))
		if int(ev2["chunk_index"].(float64)) != 1 || ev2["delivery_mode"] != overviewDeliveryChunked || session.anyCapacityVerdict() != nil {
			t.Fatalf("S08: postflight rejection must mark attempt exempt so ev2 delivers: ev2=%+v cap=%+v", ev2, session.anyCapacityVerdict())
		}
	})

	// G01 & G03 (config_changed), G04 (inventory_changed), G10 (recovery_pending), G11 (metadata_changed).
	for _, tc := range []struct {
		name     string
		wantKind string
		mutate   func(t *testing.T, root string)
	}{
		{
			name:     "G01_G03_config_changed",
			wantKind: "config_changed",
			mutate: func(t *testing.T, root string) {
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.CognitionRefreshThreshold += 3
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:     "G04_inventory_changed",
			wantKind: "inventory_changed",
			mutate: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, "added_midchain.go"), []byte("package demo\nfunc Added() {}\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:     "G10_recovery_pending",
			wantKind: "recovery_pending",
			mutate: func(t *testing.T, root string) {
				txDir := filepath.Join(root, ".aoci", "transactions")
				if err := os.MkdirAll(txDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(txDir, "remove-deadbeef.json"), []byte("{}\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:     "G11_metadata_changed",
			wantKind: "metadata_changed",
			mutate: func(t *testing.T, root string) {
				blPath := filepath.Join(root, ".aoci", "baseline.json")
				raw, err := os.ReadFile(blPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(blPath, append(raw, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chunkSessionRepo(t)
			session := newCognitionRefreshSession()
			first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
			cur := first["next_cursor"].(string)
			tc.mutate(t, root)
			res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur})
			if !res.IsError || !strings.Contains(resText(t, res), "overview_snapshot_changed") {
				t.Fatalf("%s expected overview_snapshot_changed: err=%v text=%s", tc.name, res.IsError, resText(t, res))
			}
			ev := latestRejected(t, root)
			if ev.FallbackReason != tc.wantKind {
				t.Fatalf("%s fallback_reason = %q, want %q (event=%+v)", tc.name, ev.FallbackReason, tc.wantKind, ev)
			}
		})
	}

	// G01 direct behavior check + G02 (composite_identity_changed) via validateKind:
	// - G01: in-memory config identity change (with on-disk config.json untouched) must be caught by overviewConfigIdentity.
	// - G02: CompositeIdentity change (e.g. sibling volume change while requested scope's ScopeIdentity stayed equal) returns composite_identity_changed.
	t.Run("G01_in_memory_config_and_G02_composite_identity", func(t *testing.T) {
		root := chunkSessionRepo(t)
		loaded, fail := loadCognitionCtx(root)
		if fail != nil {
			t.Fatalf("loadCognitionCtx: %+v", fail)
		}
		meta, err := deliveryMetadata(root, loaded)
		if err != nil {
			t.Fatal(err)
		}
		_, _, state, semFail := inspectVolumeGovernanceWithSnapshot(root, loaded)
		if semFail != nil {
			t.Fatalf("inspectVolumeGovernanceWithSnapshot: %+v", semFail)
		}
		guard := newOverviewSourceGuard(root, loaded, meta, state)
		if guard == nil {
			t.Fatal("expected non-nil overviewSourceGuard")
		}

		// G01: mutate cfg in memory only (on-disk metadata unchanged).
		cfgCopy := *loaded.cfg
		cfgCopy.CognitionRefreshThreshold += 11
		loadedCfgDiff := *loaded
		loadedCfgDiff.cfg = &cfgCopy
		if kind, err := guard.validateKind(root, &loadedCfgDiff); err == nil || kind != "config_changed" {
			t.Fatalf("G01: in-memory config change must return config_changed, got kind=%q err=%v", kind, err)
		}

		// G02: mutate CompositeIdentity on loaded.set.
		setCopy := *loaded.set
		setCopy.CompositeIdentity = strings.Repeat("f", 64)
		loadedCompDiff := *loaded
		loadedCompDiff.set = &setCopy
		if kind, err := guard.validateKind(root, &loadedCompDiff); err == nil || kind != "composite_identity_changed" {
			t.Fatalf("G02: CompositeIdentity change must return composite_identity_changed, got kind=%q err=%v", kind, err)
		}
	})
}

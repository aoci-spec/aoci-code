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

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func callOverviewSessionResult(t *testing.T, session *mcp.ClientSession, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "aoci_overview",
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(aoci_overview): %v", err)
	}
	return res
}

// Verifies the compact v2 continuation cursor format (v2:<id>:<ord>:<mac>),
// length bound (<= 60 bytes, <= OverviewDeliveryCursorMaxBytes), tamper matrix
// (delivery_id, ordinal, MAC, truncation, extra segment, legacy 7-segment),
// replay/reordering parity, and server-side v1 cursor reconstruction.
func TestOverviewV2CompactCursorFormatTamperAndParity(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	m1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	cur1, _ := m1["next_cursor"].(string)
	if !strings.HasPrefix(cur1, "v2:") {
		t.Fatalf("expected v2 cursor, got %q", cur1)
	}
	if len(cur1) > 60 || len(cur1) > machinecontract.OverviewDeliveryCursorMaxBytes {
		t.Fatalf("compact v2 cursor exceeds 60 bytes or max=%d: len=%d cur=%q",
			machinecontract.OverviewDeliveryCursorMaxBytes, len(cur1), cur1)
	}
	parts1 := strings.Split(cur1, ":")
	if len(parts1) != overviewDeliveryV2Parts || len(parts1[1]) != 2*overviewDeliveryV2IDBytes || len(parts1[3]) != 2*overviewDeliveryV2MACBytes {
		t.Fatalf("unexpected v2 cursor shape: %q (parts=%v)", cur1, parts1)
	}

	m2, b2 := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur1}))
	cur2, _ := m2["next_cursor"].(string)
	if cur2 == "" {
		t.Fatal("fixture must have >= 3 chunks")
	}
	m3, b3 := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur2}))
	cur3, _ := m3["next_cursor"].(string)

	// Exact replay of cur1 after advancing to chunk 3 returns identical chunk 2 bytes & cursor.
	m2Rep, b2Rep := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur1}))
	if int(m2Rep["chunk_index"].(float64)) != 2 || b2Rep != b2 || m2Rep["next_cursor"] != cur2 {
		t.Fatalf("replayed cur1 drifted: chunk=%v sameBody=%v next=%v", m2Rep["chunk_index"], b2Rep == b2, m2Rep["next_cursor"])
	}
	// Jumping directly to an already-issued valid cur2 after replaying cur1 returns identical chunk 3 bytes.
	m3Jump, b3Jump := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: cur2}))
	if int(m3Jump["chunk_index"].(float64)) != 3 || b3Jump != b3 {
		t.Fatalf("valid cur2 after cur1 drifted: chunk=%v sameBody=%v", m3Jump["chunk_index"], b3Jump == b3)
	}

	parts2 := strings.Split(cur2, ":")
	otherOrd := strconv.Itoa(int(m2["first_entry_ordinal"].(float64)))
	if otherOrd == parts2[2] {
		otherOrd = "1"
	}
	legacy7Full := fmt.Sprintf("v2:%s:%s:%d:%s:%s:%s",
		parts2[1], m2["index_sha256"], int(m2["chunk_tokens"].(float64)), parts2[2], m2["chunk_sha256"], strings.Repeat("a", 64))
	legacy7Short := fmt.Sprintf("v2:%s:aa:4000:%s:bb:cc", parts2[1], parts2[2])

	mixedUpperMAC := func(mac string) string {
		b := []byte(mac)
		for i := range b {
			if b[i] >= 'a' && b[i] <= 'f' {
				b[i] = b[i] - 'a' + 'A'
				break
			}
		}
		return string(b)
	}(parts2[3])

	tampers := []struct {
		name     string
		cursor   string
		wantCode string
		zeroWork bool
	}{
		{
			name:     "delivery_id_1char_flip",
			cursor:   strings.Join([]string{parts2[0], flipCursorHex(parts2[1]), parts2[2], parts2[3]}, ":"),
			wantCode: "overview_session_unavailable_restart_required",
			zeroWork: true,
		},
		{
			name:     "ordinal_changed_to_other_chunk",
			cursor:   strings.Join([]string{parts2[0], parts2[1], otherOrd, parts2[3]}, ":"),
			wantCode: "overview_cursor_chain_mismatch",
			zeroWork: true,
		},
		{
			name:     "ordinal_changed_to_1",
			cursor:   strings.Join([]string{parts2[0], parts2[1], "1", parts2[3]}, ":"),
			wantCode: "overview_cursor_chain_mismatch",
			zeroWork: true,
		},
		{
			name:     "mac_1char_hex_flip",
			cursor:   strings.Join([]string{parts2[0], parts2[1], parts2[2], flipCursorHex(parts2[3])}, ":"),
			wantCode: "overview_cursor_chain_mismatch",
			zeroWork: true,
		},
		{
			name:     "mac_uppercase_all",
			cursor:   strings.Join([]string{parts2[0], parts2[1], parts2[2], strings.ToUpper(parts2[3])}, ":"),
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "mac_uppercase_mixed",
			cursor:   strings.Join([]string{parts2[0], parts2[1], parts2[2], mixedUpperMAC}, ":"),
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "mac_non_hex",
			cursor:   strings.Join([]string{parts2[0], parts2[1], parts2[2], parts2[3][:len(parts2[3])-1] + "Z"}, ":"),
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "mac_truncated_2chars",
			cursor:   cur2[:len(cur2)-2],
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "mac_overlong_2chars",
			cursor:   cur2 + "aa",
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "prefix_uppercase_V2",
			cursor:   "V2:" + cur2[3:],
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "prefix_leading_space",
			cursor:   " " + cur2,
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "truncated_drop_mac_segment",
			cursor:   strings.Join(parts2[:3], ":"),
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "truncated_id_only",
			cursor:   strings.Join(parts2[:2], ":"),
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "extra_segment",
			cursor:   cur2 + ":extra",
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "legacy_7part_full_rejected",
			cursor:   legacy7Full,
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
		{
			name:     "legacy_7part_short_rejected",
			cursor:   legacy7Short,
			wantCode: "overview_cursor_invalid",
			zeroWork: true,
		},
	}

	for _, tc := range tampers {
		t.Run(tc.name, func(t *testing.T) {
			res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: tc.cursor})
			if !res.IsError || !strings.Contains(resText(t, res), tc.wantCode) {
				t.Fatalf("%s: got err=%v text=%s, want %s", tc.name, res.IsError, resText(t, res), tc.wantCode)
			}
			if tc.zeroWork {
				if work := workCounters(t, res); work != (overviewWork{}) {
					t.Fatalf("%s: malformed/rejected cursor must not run live governance/body work, got %+v", tc.name, work)
				}
			}
		})
	}

	// Ensure cur3 (if present) also respects the <= 60 byte bound.
	if cur3 != "" && len(cur3) > 60 {
		t.Fatalf("cur3 exceeds 60 bytes: len=%d cur=%q", len(cur3), cur3)
	}
}

// Verifies that if a MAC were somehow forged for a non-boundary or chunk-1
// ordinal, reconstructLegacyCursor still fails closed with out_of_order, and
// that a valid compact cursor decodes to the exact v1 cursor expected by the
// renderer.
func TestOverviewV2DecodeReconstructsExactLegacyCursor(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()

	m1, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	cur1, _ := m1["next_cursor"].(string)
	parts := strings.Split(cur1, ":")
	entry := session.deliveries.lookup(parts[1], volumeDeliveryOwner{direct: "host"})
	if entry == nil {
		t.Fatal("missing retained delivery")
	}

	gotLegacy, err := entry.decode(cur1)
	if err != nil {
		t.Fatalf("entry.decode(cur1): %v", err)
	}
	wantLegacy := encodeOverviewCursor(
		m1["index_sha256"].(string),
		int(m1["chunk_tokens"].(float64)),
		int(m1["last_entry_ordinal"].(float64))+1,
		m1["chunk_sha256"].(string),
	)
	if gotLegacy != wantLegacy {
		t.Fatalf("reconstructed legacy cursor = %q, want %q", gotLegacy, wantLegacy)
	}

	// Out-of-order ordinal (1 = chunk 1) signed with the delivery's own secret
	// must still fail with overview_cursor_out_of_order.
	signedOrd1 := entry.cursorForOrdinal("1")
	if _, err := entry.decode(signedOrd1); err == nil || err.Error() != "overview_cursor_out_of_order" {
		t.Fatalf("signed ordinal 1: got err=%v, want overview_cursor_out_of_order", err)
	}
	// Non-boundary ordinal signed with the delivery's own secret must fail too.
	signedMid := entry.cursorForOrdinal("2")
	if _, err := entry.decode(signedMid); err == nil || err.Error() != "overview_cursor_out_of_order" {
		t.Fatalf("signed non-boundary ordinal 2: got err=%v, want overview_cursor_out_of_order", err)
	}
}

// Verifies Legacy layout rejects a compact 4-segment v2 cursor (as well as
// uppercase prefix / leading whitespace) with overview_cursor_invalid rather
// than mistaking it for a v1 snapshot mismatch.
func TestOverviewLegacyLayoutRejectsV2CursorAsInvalid(t *testing.T) {
	root := buildRepo(t)
	session := connectMCPClient(t, root)
	for name, cur := range map[string]string{
		"v2_compact":    "v2:0123456789abcdef:2:0123456789abcdef0123456789abcdef",
		"v2_upper":      "V2:0123456789abcdef:2:0123456789abcdef0123456789abcdef",
		"leading_space": " v2:0123456789abcdef:2:0123456789abcdef0123456789abcdef",
	} {
		t.Run(name, func(t *testing.T) {
			res := callOverviewSessionResult(t, session, map[string]any{"cursor": cur})
			if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
				t.Fatalf("%s: got err=%v text=%s, want overview_cursor_invalid", name, res.IsError, resText(t, res))
			}
		})
	}
}

// Verifies multi-chunk chunked_delta (#243) delivers through compact v2
// cursors (<= 60 bytes) to completion and passes delta Attestation cleanly.
func TestOverviewChunkedDeltaUsesCompactV2CursorToCompletion(t *testing.T) {
	root := buildManyFileVolumesRepo(t, 130)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.OverviewDelivery.ChunkTokens = machinecontract.OverviewChunkTokensMin
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	session := connectMCPClient(t, root)
	richEntry := func(rel string) string {
		name := filepath.Base(rel)
		return fmt.Sprintf(
			"%s[CD5T]: F:Provides deterministic test fixture module %s for multi-chunk delta overview verification | R:- | A:exported test value | S:keeps stable entry payload size so a sub-50-percent delta spans multiple chunks",
			name, rel,
		)
	}
	alignVolumes(t, session, richEntry)

	// Walk full overview to completion via compact v2 cursors and attest to anchor base.
	var fullFirstMeta, fullLastMeta map[string]any
	cursor := ""
	for step := 0; step < 30; step++ {
		args := map[string]any{"scope": "all"}
		if cursor != "" {
			args["cursor"] = cursor
		}
		res := callOverviewSessionResult(t, session, args)
		if res.IsError {
			t.Fatalf("full overview step %d failed: %s", step, resText(t, res))
		}
		meta, _ := chunkMetadata(t, res)
		if step == 0 {
			fullFirstMeta = meta
		}
		fullLastMeta = meta
		if meta["completed"] == true {
			break
		}
		next, _ := meta["next_cursor"].(string)
		if !strings.HasPrefix(next, "v2:") || len(next) > 60 {
			t.Fatalf("full overview step %d next_cursor invalid: len=%d cur=%q", step, len(next), next)
		}
		cursor = next
	}
	if fullLastMeta["completed"] != true {
		t.Fatal("full overview never completed")
	}
	base := fullFirstMeta["index_sha256"].(string)
	attestChunked := func(firstMeta, lastMeta map[string]any) string {
		sequence := currentVolumeSequence(t, root)
		rawOrds, _ := lastMeta["challenge_ordinals"].([]any)
		answers := make([]map[string]any, 0, len(rawOrds))
		for _, item := range rawOrds {
			ord := int(item.(float64))
			target := sequence[ord-1]
			answers = append(answers, map[string]any{
				"ordinal": ord, "object_identity": target.ObjectIdentity,
				"tag": target.Tag, "core_f": target.CoreF,
			})
		}
		confirmation := map[string]any{
			"version":             overviewDeliveryReceiptV1,
			"body_sha256":         firstMeta["body_sha256"].(string),
			"body_bytes":          int(firstMeta["body_utf8_bytes"].(float64)),
			"end_marker_observed": true,
		}
		attestation := map[string]any{
			"version":                   modelCognitionAttestationV1,
			"index_sha256":              lastMeta["challenge_index_sha256"].(string),
			"entry_sequence_sha256":     lastMeta["challenge_entry_sequence_sha256"].(string),
			"entry_count":               int(lastMeta["challenge_entry_count"].(float64)),
			"challenge_digest":          lastMeta["challenge_digest"].(string),
			"reported_entry_count":      int(lastMeta["challenge_entry_count"].(float64)),
			"reported_estimated_tokens": 10000,
			"coverage_percent":          100,
			"system_mastery_percent":    90,
			"confidence_percent":        90,
			"truncation_detected":       false,
			"unseen_sections":           []string{},
			"uncertainty_reasons":       []string{},
			"challenge_answers":         answers,
		}
		return callVolumeTool(t, session, "aoci_overview", map[string]any{
			"host_delivery_confirmation":  confirmation,
			"model_cognition_attestation": attestation,
		})
	}
	if proof := attestChunked(fullFirstMeta, fullLastMeta); overviewMetadataValue(t, proof, "model_attestation") != "pass" {
		t.Fatalf("full overview attestation failed: %s", proof)
	}

	// Modify 55 of 130 files (< 50% share) with revised rich entries so delta exceeds 4000 tokens.
	modified := make([]string, 0, 55)
	for i := 0; i < 55; i++ {
		modified = append(modified, fmt.Sprintf("pkg/mod000/file%03d.go", i))
	}
	revisedEntry := func(rel string) string {
		name := filepath.Base(rel)
		return fmt.Sprintf(
			"%s[CD5T]: F:Provides revised test fixture module %s for chunked delta continuation coverage | R:- | A:revised test value | S:updated deterministic payload keeping chunked_delta past the 4000-token chunk boundary",
			name, rel,
		)
	}
	reviseSources(t, session, root, revisedEntry, modified...)
	passProbe(t, session, root)

	// Walk chunked_delta through compact v2 cursors to completion.
	var deltaFirstMeta, deltaLastMeta map[string]any
	deltaChunks := 0
	deltaCursor := ""
	for step := 0; step < 20; step++ {
		args := map[string]any{"scope": "all"}
		if step == 0 {
			args["delta_since"] = base
		} else {
			args["cursor"] = deltaCursor
		}
		res := callOverviewSessionResult(t, session, args)
		if res.IsError {
			t.Fatalf("chunked_delta step %d failed: %s", step, resText(t, res))
		}
		meta, _ := chunkMetadata(t, res)
		if mode, _ := meta["delivery_mode"].(string); mode != overviewDeliveryChunkedDelta {
			t.Fatalf("step %d: expected delivery_mode=%q, got %q (meta=%v)", step, overviewDeliveryChunkedDelta, mode, meta)
		}
		deltaChunks++
		if step == 0 {
			deltaFirstMeta = meta
		}
		deltaLastMeta = meta
		if meta["completed"] == true {
			break
		}
		next, _ := meta["next_cursor"].(string)
		parts := strings.Split(next, ":")
		if len(parts) != overviewDeliveryV2Parts || parts[0] != "v2" || len(next) > 60 {
			t.Fatalf("chunked_delta step %d next_cursor not compact v2: len=%d cur=%q", step, len(next), next)
		}
		deltaCursor = next
	}
	if deltaChunks < 2 || deltaLastMeta["completed"] != true {
		t.Fatalf("expected multi-chunk chunked_delta to complete, chunks=%d completed=%v", deltaChunks, deltaLastMeta["completed"])
	}
	deltaProof := attestChunked(deltaFirstMeta, deltaLastMeta)
	if overviewMetadataValue(t, deltaProof, "model_attestation") != "pass" ||
		overviewMetadataValue(t, deltaProof, "model_full_cognition_reliable") != "true" {
		t.Fatalf("chunked_delta attestation failed: %s", deltaProof)
	}
	// Verify the new base is anchored: an immediate next delta_since is an empty delta.
	passProbe(t, session, root)
	nextEmpty := callVolumeTool(t, session, "aoci_overview", map[string]any{
		"delta_since": deltaFirstMeta["index_sha256"].(string),
	})
	if overviewMetadataValue(t, nextEmpty, "delivery_mode") != overviewDeliveryDelta || strings.Contains(nextEmpty, "challenge_digest") {
		t.Fatalf("re-anchored chunked_delta did not yield empty delta: %s", nextEmpty)
	}
}

// Verifies store.put regenerates a colliding 64-bit delivery ID without
// overwriting or corrupting byte accounting, and cursor()/rewriteVolumeCursor
// return an error rather than silently leaking a non-4-part legacy cursor.
func TestVolumeDeliveryStorePutRegeneratesCollidingIDAndCursorRejectsMalformed(t *testing.T) {
	store := newVolumeDeliveryStore()
	first := &volumeDelivery{id: "0123456789abcdef", owner: volumeDeliveryOwner{direct: "a"}, bytes: 100}
	first.ctx.DeliveryID = first.id
	if err := store.put(first); err != nil {
		t.Fatalf("put first: %v", err)
	}
	second := &volumeDelivery{id: "0123456789abcdef", owner: volumeDeliveryOwner{direct: "b"}, bytes: 250}
	second.ctx.DeliveryID = second.id
	if err := store.put(second); err != nil {
		t.Fatalf("put colliding second: %v", err)
	}
	if second.id == first.id || second.ctx.DeliveryID != second.id || !isLowerHex(second.id, 2*overviewDeliveryV2IDBytes) {
		t.Fatalf("colliding delivery ID was not regenerated cleanly: first=%q second=%q ctx=%q", first.id, second.id, second.ctx.DeliveryID)
	}
	if store.entries[first.id] != first || store.entries[second.id] != second {
		t.Fatalf("collision overwrote existing delivery: entries=%d", len(store.entries))
	}
	if store.bytes != 350 {
		t.Fatalf("store.bytes = %d, want 350", store.bytes)
	}

	if _, err := first.cursor("not-a-four-part-cursor"); err == nil {
		t.Fatal("cursor() accepted malformed legacy cursor")
	}
	metaJSON, _ := json.Marshal(map[string]any{"next_cursor": "bad-legacy"})
	rendered := &overviewRendered{
		Output: string(metaJSON) + "\n" + overviewChunkBodyMarker + "\nbody",
		Facts:  overviewDeliveryFacts{DeliveryMode: overviewDeliveryChunked},
	}
	if err := rewriteVolumeCursor(rendered, first); err == nil {
		t.Fatal("rewriteVolumeCursor silently passed through malformed next_cursor")
	}
}

// A check-only request never reads a non-v2 cursor: it answers the checkpoint
// as it did before compact cursors, on Volumes as on the Legacy path.
func TestOverviewCheckOnlyIgnoresNonV2Cursor(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()
	for _, cursor := range []string{"garbage", "V2:0123456789abcdef:2:" + strings.Repeat("0", 32), strings.Repeat("a", 64) + ":4000:2:" + strings.Repeat("0", 64)} {
		res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", CheckOnly: true, Cursor: cursor})
		if res.IsError {
			t.Fatalf("check_only with cursor %q must answer the checkpoint, got %s", cursor, resText(t, res))
		}
	}
}

// A malformed or mis-copied cursor is refused before any governance work. A
// planted pending Recovery makes governance fail closed, so a cursor that
// reached it would answer something other than overview_cursor_invalid.
// (Error results carry no aoci_work counters, so this is how "before
// governance" is observable.)
func TestOverviewMalformedCursorRefusedBeforeGovernance(t *testing.T) {
	root := chunkSessionRepo(t)
	session := newCognitionRefreshSession()
	first, _ := chunkMetadata(t, sessionOverview(t, root, session, "host", overviewIn{Scope: "all"}))
	cursor, _ := first["next_cursor"].(string)
	if !strings.HasPrefix(cursor, "v2:") {
		t.Fatalf("expected a compact v2 cursor, got %q", cursor)
	}
	txDir := filepath.Join(root, ".aoci", "transactions")
	if err := os.MkdirAll(txDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(txDir, "remove-deadbeef.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"uppercase_prefix": "V" + cursor[1:],
		"leading_space":    " " + cursor,
		"uppercase_v1":     strings.Repeat("A", 64) + ":4000:2:" + strings.Repeat("0", 64),
	} {
		res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: bad})
		if !res.IsError || !strings.Contains(resText(t, res), "overview_cursor_invalid") {
			t.Fatalf("%s: must be refused as overview_cursor_invalid before governance, got err=%v text=%s", name, res.IsError, resText(t, res))
		}
	}
}

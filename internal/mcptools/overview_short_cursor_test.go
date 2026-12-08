package mcptools

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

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

	tampers := []struct {
		name     string
		cursor   string
		wantCode string
	}{
		{
			name:     "delivery_id_1char_flip",
			cursor:   strings.Join([]string{parts2[0], flipCursorHex(parts2[1]), parts2[2], parts2[3]}, ":"),
			wantCode: "overview_session_unavailable_restart_required",
		},
		{
			name:     "ordinal_changed_to_other_chunk",
			cursor:   strings.Join([]string{parts2[0], parts2[1], otherOrd, parts2[3]}, ":"),
			wantCode: "overview_cursor_chain_mismatch",
		},
		{
			name:     "ordinal_changed_to_1",
			cursor:   strings.Join([]string{parts2[0], parts2[1], "1", parts2[3]}, ":"),
			wantCode: "overview_cursor_chain_mismatch",
		},
		{
			name:     "mac_1char_hex_flip",
			cursor:   strings.Join([]string{parts2[0], parts2[1], parts2[2], flipCursorHex(parts2[3])}, ":"),
			wantCode: "overview_cursor_chain_mismatch",
		},
		{
			name:     "mac_non_hex",
			cursor:   strings.Join([]string{parts2[0], parts2[1], parts2[2], parts2[3][:len(parts2[3])-1] + "Z"}, ":"),
			wantCode: "overview_cursor_invalid",
		},
		{
			name:     "mac_truncated_2chars",
			cursor:   cur2[:len(cur2)-2],
			wantCode: "overview_cursor_chain_mismatch",
		},
		{
			name:     "truncated_drop_mac_segment",
			cursor:   strings.Join(parts2[:3], ":"),
			wantCode: "overview_cursor_invalid",
		},
		{
			name:     "truncated_id_only",
			cursor:   strings.Join(parts2[:2], ":"),
			wantCode: "overview_cursor_invalid",
		},
		{
			name:     "extra_segment",
			cursor:   cur2 + ":extra",
			wantCode: "overview_cursor_invalid",
		},
		{
			name:     "legacy_7part_full_rejected",
			cursor:   legacy7Full,
			wantCode: "overview_cursor_invalid",
		},
		{
			name:     "legacy_7part_short_rejected",
			cursor:   legacy7Short,
			wantCode: "overview_cursor_invalid",
		},
	}

	for _, tc := range tampers {
		t.Run(tc.name, func(t *testing.T) {
			res := sessionOverview(t, root, session, "host", overviewIn{Scope: "all", Cursor: tc.cursor})
			if !res.IsError || !strings.Contains(resText(t, res), tc.wantCode) {
				t.Fatalf("%s: got err=%v text=%s, want %s", tc.name, res.IsError, resText(t, res), tc.wantCode)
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

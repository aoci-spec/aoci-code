package mcptools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func buildSyntheticChunkedOverviewFixture(t *testing.T, specs []struct {
	section string
	prefix  string
	count   int
}) (overviewRenderContext, string) {
	t.Helper()
	var body strings.Builder
	body.WriteString("#AOCI-CODE-VOLUME: 1\n")
	sequence := make([]overviewChallengeTarget, 0)
	ordinal := 0
	for _, spec := range specs {
		body.WriteString("\n===/<repository>/")
		if spec.section != "." && !strings.HasPrefix(spec.section, "database://") {
			body.WriteString(spec.section + "/")
		}
		body.WriteString("===\n")
		for i := 1; i <= spec.count; i++ {
			ordinal++
			offset := body.Len()
			var name, identity string
			if strings.HasPrefix(spec.section, "database://") {
				name = fmt.Sprintf("tbl_%03d", i)
				identity = spec.section + "/" + name
			} else if spec.section == "." {
				name = fmt.Sprintf("%s_%03d.go", spec.prefix, i)
				identity = "code:" + name
			} else {
				name = fmt.Sprintf("%s_%03d.go", spec.prefix, i)
				identity = "code:" + spec.section + "/" + name
			}
			coreF := fmt.Sprintf("Handles deterministic chunk metadata verification for object %d in %s with padding text to fill chunk boundaries reliably", ordinal, spec.section)
			line := fmt.Sprintf("%s[CG7S]: F:%s | R:- | A:- | S:Non-inferable constraint %d for test coverage", name, coreF, ordinal)
			body.WriteString(line + "\n")
			sequence = append(sequence, overviewChallengeTarget{
				ContentOffset:  offset,
				Ordinal:        ordinal,
				ObjectIdentity: identity,
				Tag:            "CG7S",
				CoreF:          coreF,
			})
		}
	}
	content := body.String()
	digest := sha256.Sum256([]byte(content))
	scopeIdentity := hex.EncodeToString(digest[:])
	ctx := overviewRenderContext{
		Root:              "/workspace/demo",
		MCPServiceVersion: "v0.2.0-test",
		LayoutMode:        "volumes-v1",
		RequestedScope:    "all",
		EffectiveScope:    "all",
		AssetState:        "present",
		ScopeIdentity:     scopeIdentity,
		Content:           content,
		ContentBytes:      len(content),
		EntryCount:        len(sequence),
		SectionCount:      len(specs),
		SectionRoot:       "neutral",
		EstimatedTokens:   len(content) / 3,
		Sequence:          sequence,
		Assessment: cognitionRefreshAssessment{
			Semantic: semanticChangeFacts{GovernanceAligned: true},
		},
	}
	return ctx, content
}

func parseChunkReceiptAndBody(t *testing.T, rendered string) (map[string]any, string) {
	t.Helper()
	marker := "\n" + overviewChunkBodyMarker + "\n"
	idx := strings.Index(rendered, marker)
	if idx < 0 {
		t.Fatalf("missing chunk body marker in rendered chunk")
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(rendered[:idx]), &meta); err != nil {
		t.Fatalf("unmarshal chunk metadata: %v", err)
	}
	return meta, rendered[idx+len(marker):]
}

func TestOverviewChunkFinalMetadataAndSectionOrdinals(t *testing.T) {
	ctx, _ := buildSyntheticChunkedOverviewFixture(t, []struct {
		section string
		prefix  string
		count   int
	}{
		{section: ".", prefix: "root", count: 12},
		{section: "internal/alpha", prefix: "alpha", count: 40},
		{section: "internal/beta/sub", prefix: "beta", count: 45},
		{section: "database://main/public", prefix: "db", count: 30},
	})
	const chunkTokens = 4000
	prepared, err := prepareOverview(ctx, chunkTokens)
	if err != nil {
		t.Fatalf("prepareOverview: %v", err)
	}
	if len(prepared.spans) < 3 {
		t.Fatalf("expected at least 3 chunks to exercise first/middle/final, got %d", len(prepared.spans))
	}
	ctx.Prepared = prepared

	var chunks []map[string]any
	var assembled strings.Builder
	cursor := "start"
	for {
		out, pos, err := renderOverviewChunk(ctx, prepared.body, prepared.challenge, cursor, chunkTokens, overviewAttestationResult{}, true)
		if err != nil {
			t.Fatalf("renderOverviewChunk(%q): %v", cursor, err)
		}
		meta, chunkBody := parseChunkReceiptAndBody(t, out)
		chunks = append(chunks, meta)
		assembled.WriteString(chunkBody)
		if pos.Completed {
			break
		}
		next, _ := meta["next_cursor"].(string)
		if next == "" {
			t.Fatalf("chunk %d missing next_cursor", pos.Index)
		}
		cursor = next
	}

	// Body integrity must remain completely unchanged.
	sum := sha256.Sum256([]byte(assembled.String()))
	if got := hex.EncodeToString(sum[:]); got != prepared.body.Receipt.BodySHA256 {
		t.Fatalf("assembled body sha256=%s want=%s", got, prepared.body.Receipt.BodySHA256)
	}

	first := chunks[0]
	middle := chunks[1]
	last := chunks[len(chunks)-1]

	// Final chunk redundantly carries the 4 confirmation/attestation summary fields.
	for _, key := range []string{"body_sha256", "body_utf8_bytes", "entry_count", "estimated_tokens"} {
		if first[key] == nil {
			t.Fatalf("chunk 1 missing %q", key)
		}
		if last[key] == nil {
			t.Fatalf("final chunk missing %q", key)
		}
		if fmt.Sprint(last[key]) != fmt.Sprint(first[key]) {
			t.Fatalf("final chunk %q=%v != chunk 1 %v", key, last[key], first[key])
		}
		if _, exists := middle[key]; exists {
			t.Fatalf("middle chunk unexpectedly carried %q", key)
		}
	}

	// Verify section_ordinals contiguously partition every chunk and never leak object names.
	expectedNext := 1
	sawDatabaseSection := false
	sawRootSection := false
	for idx, meta := range chunks {
		rawSections, err := json.Marshal(meta["section_ordinals"])
		if err != nil {
			t.Fatalf("marshal section_ordinals on chunk %d: %v", idx+1, err)
		}
		var ranges []overviewSectionOrdinalRange
		if err := json.Unmarshal(rawSections, &ranges); err != nil {
			t.Fatalf("unmarshal section_ordinals on chunk %d: %v", idx+1, err)
		}
		if len(ranges) == 0 {
			t.Fatalf("chunk %d missing section_ordinals", idx+1)
		}
		chunkFirst := int(meta["first_entry_ordinal"].(float64))
		chunkLast := int(meta["last_entry_ordinal"].(float64))
		if ranges[0].FirstOrdinal != chunkFirst || ranges[len(ranges)-1].LastOrdinal != chunkLast {
			t.Fatalf("chunk %d section_ordinals bounds [%d..%d] != chunk bounds [%d..%d]",
				idx+1, ranges[0].FirstOrdinal, ranges[len(ranges)-1].LastOrdinal, chunkFirst, chunkLast)
		}
		for _, r := range ranges {
			if r.FirstOrdinal != expectedNext {
				t.Fatalf("chunk %d section %q first_ordinal=%d want %d", idx+1, r.Section, r.FirstOrdinal, expectedNext)
			}
			if r.LastOrdinal < r.FirstOrdinal {
				t.Fatalf("chunk %d section %q inverted range %d..%d", idx+1, r.Section, r.FirstOrdinal, r.LastOrdinal)
			}
			for ord := r.FirstOrdinal; ord <= r.LastOrdinal; ord++ {
				wantSec := overviewSectionForObjectIdentity(ctx.Sequence[ord-1].ObjectIdentity)
				if r.Section != wantSec {
					t.Fatalf("ordinal %d section=%q want %q", ord, r.Section, wantSec)
				}
			}
			if r.Section == "." {
				sawRootSection = true
			}
			if r.Section == "database://main/public" {
				sawDatabaseSection = true
			}
			expectedNext = r.LastOrdinal + 1
		}
		// Challenge answers (full canonical object identities) must never appear in chunk metadata.
		metaJSON, _ := json.Marshal(meta)
		for _, target := range prepared.challenge.Targets {
			if strings.Contains(string(metaJSON), target.ObjectIdentity) {
				t.Fatalf("chunk %d metadata leaked challenge object_identity %q", idx+1, target.ObjectIdentity)
			}
		}
	}
	if expectedNext-1 != ctx.EntryCount {
		t.Fatalf("section_ordinals covered %d entries, want %d", expectedNext-1, ctx.EntryCount)
	}
	if !sawRootSection || !sawDatabaseSection {
		t.Fatalf("expected both root (.) and database:// sections in section_ordinals (root=%t db=%t)", sawRootSection, sawDatabaseSection)
	}
}

func TestOverviewChunkDeltaOmitsSectionOrdinalsButKeepsFinalSummary(t *testing.T) {
	ctx, _ := buildSyntheticChunkedOverviewFixture(t, []struct {
		section string
		prefix  string
		count   int
	}{
		{section: "internal/alpha", prefix: "alpha", count: 60},
		{section: "internal/beta", prefix: "beta", count: 60},
	})
	ctx.Delta = &overviewDeltaFacts{
		BaseScopeIdentity: strings.Repeat("a", 64),
		ObjectCount:       ctx.EntryCount,
		ScopeObjectCount:  ctx.EntryCount * 3,
	}
	const chunkTokens = 4000
	prepared, err := prepareOverview(ctx, chunkTokens)
	if err != nil {
		t.Fatalf("prepareOverview: %v", err)
	}
	if len(prepared.spans) < 2 {
		t.Fatalf("expected multi-chunk delta, got %d chunks", len(prepared.spans))
	}
	ctx.Prepared = prepared

	cursor := "start"
	var first, last map[string]any
	for {
		out, pos, err := renderOverviewChunk(ctx, prepared.body, prepared.challenge, cursor, chunkTokens, overviewAttestationResult{}, true)
		if err != nil {
			t.Fatalf("renderOverviewChunk: %v", err)
		}
		meta, _ := parseChunkReceiptAndBody(t, out)
		if _, exists := meta["section_ordinals"]; exists {
			t.Fatalf("delta chunk %d must omit section_ordinals", pos.Index)
		}
		if first == nil {
			first = meta
		}
		last = meta
		if pos.Completed {
			break
		}
		cursor = meta["next_cursor"].(string)
	}
	for _, key := range []string{"body_sha256", "body_utf8_bytes", "entry_count", "estimated_tokens"} {
		if fmt.Sprint(last[key]) != fmt.Sprint(first[key]) {
			t.Fatalf("delta final chunk %q=%v != chunk 1 %v", key, last[key], first[key])
		}
	}
}

func TestOverviewChunkOmitsSectionOrdinalsAboveBound(t *testing.T) {
	specs := make([]struct {
		section string
		prefix  string
		count   int
	}, 0, overviewChunkSectionOrdinalsMax+20)
	for i := 1; i <= overviewChunkSectionOrdinalsMax+20; i++ {
		specs = append(specs, struct {
			section string
			prefix  string
			count   int
		}{
			section: fmt.Sprintf("pkg/d%03d", i),
			prefix:  "f",
			count:   1,
		})
	}
	ctx, _ := buildSyntheticChunkedOverviewFixture(t, specs)
	// Use a large enough chunk budget that the first chunk holds >64 single-file sections,
	// while still splitting into 2 chunks overall.
	const chunkTokens = 8000
	prepared, err := prepareOverview(ctx, chunkTokens)
	if err != nil {
		t.Fatalf("prepareOverview: %v", err)
	}
	if len(prepared.spans[0].SectionOrdinals) <= overviewChunkSectionOrdinalsMax {
		t.Fatalf("test fixture needs >%d sections in chunk 1, got %d",
			overviewChunkSectionOrdinalsMax, len(prepared.spans[0].SectionOrdinals))
	}
	ctx.Prepared = prepared
	out, _, err := renderOverviewChunk(ctx, prepared.body, prepared.challenge, "start", chunkTokens, overviewAttestationResult{}, true)
	if err != nil {
		t.Fatalf("renderOverviewChunk: %v", err)
	}
	meta, _ := parseChunkReceiptAndBody(t, out)
	if _, exists := meta["section_ordinals"]; exists {
		t.Fatalf("chunk with %d sections (> %d) should omit section_ordinals",
			len(prepared.spans[0].SectionOrdinals), overviewChunkSectionOrdinalsMax)
	}
}

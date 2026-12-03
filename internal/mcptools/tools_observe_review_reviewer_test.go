package mcptools

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestObserveReviewReviewerInvalidReportsRuleAndExampleAndSchema(t *testing.T) {
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			root := buildLargeCodeCandidateRepo(t, 1)
			session := connectMCPClient(t, root)

			// 1. tools/list schema carries AuditActor length and pattern on both tools.
			listed, err := session.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("ListTools failed: %v", err)
			}
			checkedTools := 0
			for _, tool := range listed.Tools {
				if tool.Name != "aoci_maintain" && tool.Name != "aoci_update_entry" {
					continue
				}
				checkedTools++
				schema, ok := tool.InputSchema.(map[string]any)
				if !ok {
					t.Fatalf("%s input schema is not a map: %T", tool.Name, tool.InputSchema)
				}
				props := schema["properties"].(map[string]any)
				obs := props["observe_review"].(map[string]any)
				obsDesc, _ := obs["description"].(string)
				if !strings.Contains(obsDesc, "2-128") || !strings.Contains(obsDesc, "codex-agent") {
					t.Fatalf("%s observe_review description must state length and example, got %q", tool.Name, obsDesc)
				}
				obsProps := obs["properties"].(map[string]any)
				rev := obsProps["reviewed_by"].(map[string]any)
				if rev["pattern"] != cognitiontxn.AuditActorPattern {
					t.Fatalf("%s reviewed_by pattern=%v, want %q", tool.Name, rev["pattern"], cognitiontxn.AuditActorPattern)
				}
				if int(rev["minLength"].(float64)) != cognitiontxn.AuditActorMinLength ||
					int(rev["maxLength"].(float64)) != cognitiontxn.AuditActorMaxLength {
					t.Fatalf("%s reviewed_by length bounds=%v..%v, want %d..%d", tool.Name, rev["minLength"], rev["maxLength"],
						cognitiontxn.AuditActorMinLength, cognitiontxn.AuditActorMaxLength)
				}
			}
			if checkedTools != 2 {
				t.Fatalf("expected 2 tools checked, got %d", checkedTools)
			}

			// 2. Wire-level MCP call enforces schema constraints immediately on invalid reviewed_by.
			digest := strings.Repeat("a", 64)
			for _, bad := range []string{"a", "bad reviewer with spaces", "a/b", "-lead", strings.Repeat("a", 129)} {
				res, callErr := session.CallTool(context.Background(), &mcp.CallToolParams{
					Name: "aoci_maintain",
					Arguments: map[string]any{
						"intent": machinecontract.MaintainIntentObserveReview,
						"observe_review": map[string]any{
							"review_digest": digest,
							"reviewed_by":   bad,
						},
					},
				})
				if callErr == nil && (res == nil || !res.IsError) {
					t.Fatalf("wire call must reject invalid reviewed_by %q", bad)
				}
				// 3. Direct handler path produces observe_review_reviewer_invalid with rule + example.
				handled := handleObserveReview(root, maintainIn{
					Intent: machinecontract.MaintainIntentObserveReview,
					ObserveReview: &observeReviewRequest{
						ReviewDigest: digest,
						ReviewedBy:   bad,
					},
				})
				raw := resText(t, handled)
				if !handled.IsError ||
					!strings.Contains(raw, "observe_review_reviewer_invalid") ||
					!strings.Contains(raw, cognitiontxn.AuditActorPattern) ||
					!strings.Contains(raw, "codex-agent") {
					t.Fatalf("handleObserveReview invalid reviewed_by %q must include rule and example, got %q", bad, raw)
				}
			}

			// 4. Batch-attached observe_review handler path returns structured finding with rule + example.
			_, _, fail := inspectObserveReviewForBatch(root, "0.2.0-rc10", &observeReviewRequest{
				ReviewDigest: digest,
				ReviewedBy:   "bad reviewer with spaces",
			}, false)
			if fail == nil || fail.Msg != "observe_review_reviewer_invalid" ||
				!strings.Contains(fail.Hint, cognitiontxn.AuditActorPattern) ||
				!strings.Contains(fail.Hint, "codex-agent") ||
				len(fail.Findings) == 0 ||
				!strings.Contains(fail.Findings[0].SafeRepairAction, cognitiontxn.AuditActorPattern) {
				t.Fatalf("inspectObserveReviewForBatch invalid reviewed_by must include rule and example: %#v", fail)
			}
		})
	}
}

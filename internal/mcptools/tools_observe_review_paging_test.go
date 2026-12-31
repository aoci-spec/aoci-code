package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
)

func pendingMultiObserveRepo(t *testing.T, count int) string {
	t.Helper()
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n")
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetAutomationMode(config.AutomationModeAuto); err != nil {
		t.Fatal(err)
	}
	policy := managedscope.LegacyPolicy()
	policy.Rules = append(policy.Rules, managedscope.Rule{
		RuleID: "observe-notes-glob", Action: machinecontract.ScopeRoleObserve,
		Pattern: "obs_*.txt", PatternKind: machinecontract.ScopePatternGlob,
		Reason: "observe notes files", Source: machinecontract.ScopeRuleUser,
		CreatedBy: "paging-test", Order: 1, Enabled: true,
	})
	policy, err = managedscope.Normalize(policy)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ManagedScope = &policy
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	eval, err := managedscope.Build(root, policy, managedscope.BuildOptions{WalkOptions: cfg.WalkOptions()})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := managedscope.Snapshot(root, eval)
	if err != nil {
		t.Fatal(err)
	}
	budget := cfg.EffectiveCognitionBudget()
	budgetID, err := cognitionbudget.Identity(budget)
	if err != nil {
		t.Fatal(err)
	}
	bl := baseline.NewBaseline(snap)
	bl.ManagedScope = &baseline.ManagedScopeState{
		Version:                machinecontract.ManagedScopeBaselineV1,
		PolicyIdentity:         eval.PolicyIdentity,
		ObserveChangePolicy:    policy.ObserveChangePolicy,
		BudgetPolicyIdentity:   budgetID,
		BudgetPolicy:           &budget,
		ApplyAuthorizationMode: config.AutomationModeAuto,
	}
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("obs_%02d.txt", i)
		body := fmt.Sprintf("observe file %d\n", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func callMaintainJSON(t *testing.T, session *mcp.ClientSession, args map[string]any) (string, bool) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "aoci_maintain",
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("aoci_maintain call failed: %v", err)
	}
	return resText(t, res), res.IsError
}

func TestObserveReviewPaginationAndSessionScopedConfirmation(t *testing.T) {
	saved := observeReviewListLimit
	observeReviewListLimit = 2
	t.Cleanup(func() { observeReviewListLimit = saved })

	root := pendingMultiObserveRepo(t, 5)
	server, err := NewServer(root, "0.2.8-test")
	if err != nil {
		t.Fatal(err)
	}
	sessionA := connectSessionToServer(t, server)
	sessionB := connectSessionToServer(t, server)

	// 1. Blocked ordinary Maintain returns page 1 (items 0..1) and next_page_request (offset=2), no confirm_request.
	rawBlocked, isErr := callMaintainJSON(t, sessionA, map[string]any{})
	if isErr {
		t.Fatalf("blocked maintain errored: %s", rawBlocked)
	}
	var blocked struct {
		Status        string                `json:"status"`
		ObserveReview *observeReviewListing `json:"observe_review"`
	}
	if err := json.Unmarshal([]byte(rawBlocked), &blocked); err != nil {
		t.Fatalf("unmarshal blocked maintain: %v\n%s", err, rawBlocked)
	}
	if blocked.ObserveReview == nil || blocked.ObserveReview.Total != 5 || len(blocked.ObserveReview.Evidence) != 2 ||
		!blocked.ObserveReview.Truncated || !blocked.ObserveReview.HasMore || blocked.ObserveReview.NextOffset != 2 ||
		blocked.ObserveReview.NextPage == nil || blocked.ObserveReview.Confirm != nil {
		t.Fatalf("unexpected page 1 observe_review listing: %#v", blocked.ObserveReview)
	}
	digest := blocked.ObserveReview.ReviewDigest

	// 2. Confirming immediately before paging all items fails closed with zero Baseline writes.
	baselineBefore, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	rawEarly, earlyErr := callMaintainJSON(t, sessionA, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": digest,
			"reviewed_by":   "codex-agent",
		},
	})
	if !earlyErr || !strings.Contains(rawEarly, "observe_review_list_exceeds_mcp_listing") ||
		!strings.Contains(rawEarly, "offset=2") || !strings.Contains(rawEarly, "scope acknowledge") {
		t.Fatalf("early confirm before paging must fail closed with offset=2 and terminal hint, got: %s", rawEarly)
	}

	// 3. Skipping page 2 (jumping straight to offset=4) must NOT offer confirm_request; points back to offset=2.
	rawTail, tailErr := callMaintainJSON(t, sessionA, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": digest,
			"offset":        4,
		},
	})
	if tailErr {
		t.Fatalf("page fetch offset=4 errored: %s", rawTail)
	}
	var pageTail observeReviewResult
	if err := json.Unmarshal([]byte(rawTail), &pageTail); err != nil {
		t.Fatalf("unmarshal tail page: %v\n%s", err, rawTail)
	}
	if pageTail.Status != machinecontract.ObserveReviewStatusPageListed ||
		pageTail.NextAction != machinecontract.ObserveReviewActionReviewNextPage ||
		pageTail.ObserveReview == nil || len(pageTail.ObserveReview.Evidence) != 1 ||
		pageTail.ObserveReview.Confirm != nil || pageTail.ObserveReview.NextOffset != 2 || pageTail.ObserveReview.NextPage == nil {
		t.Fatalf("skipping page 2 must point back to offset=2 without confirm_request: %#v", pageTail)
	}

	// 4. Fetching missing middle page (offset=2) completes coverage [0,5) and attaches confirm_request.
	rawMid, midErr := callMaintainJSON(t, sessionA, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": digest,
			"offset":        2,
		},
	})
	if midErr {
		t.Fatalf("page fetch offset=2 errored: %s", rawMid)
	}
	var pageMid observeReviewResult
	if err := json.Unmarshal([]byte(rawMid), &pageMid); err != nil {
		t.Fatalf("unmarshal mid page: %v\n%s", err, rawMid)
	}
	if pageMid.Status != machinecontract.ObserveReviewStatusPageListed ||
		pageMid.NextAction != machinecontract.ObserveReviewActionConfirmReview ||
		pageMid.ObserveReview == nil || len(pageMid.ObserveReview.Evidence) != 2 ||
		pageMid.ObserveReview.Confirm == nil {
		t.Fatalf("completing all pages must attach confirm_request: %#v", pageMid)
	}

	// 5. A separate MCP session (sessionB) that did NOT view the pages cannot confirm sessionA's review.
	rawCross, crossErr := callMaintainJSON(t, sessionB, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": digest,
			"reviewed_by":   "other-agent",
		},
	})
	if !crossErr || !strings.Contains(rawCross, "observe_review_list_exceeds_mcp_listing") {
		t.Fatalf("independent session without viewing pages must be refused, got: %s", rawCross)
	}
	baselineMid, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
	if err != nil || string(baselineMid) != string(baselineBefore) {
		t.Fatal("read-only paging and refused confirmations must not mutate Baseline")
	}

	// 6. Confirming in sessionA now succeeds atomically across all 5 files and aligns the repository.
	rawDone, doneErr := callMaintainJSON(t, sessionA, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": digest,
			"reviewed_by":   "codex-agent",
		},
	})
	if doneErr {
		t.Fatalf("confirmed observe_review errored: %s", rawDone)
	}
	var done observeReviewResult
	if err := json.Unmarshal([]byte(rawDone), &done); err != nil {
		t.Fatalf("unmarshal confirm result: %v\n%s", err, rawDone)
	}
	if done.Status != machinecontract.ObserveReviewStatusAcknowledged || !done.FormalWritesStarted ||
		done.Acknowledged != 5 || len(done.AcknowledgedPaths) != 5 || done.TerminalProof == nil || !done.TerminalProof.Aligned {
		t.Fatalf("expected full 5-item aligned acknowledgement: %#v", done)
	}
}

func TestObserveReviewPaginationDetectsMidPagingStaleAndBadArgs(t *testing.T) {
	saved := observeReviewListLimit
	observeReviewListLimit = 2
	t.Cleanup(func() { observeReviewListLimit = saved })

	root := pendingMultiObserveRepo(t, 4)
	session := connectMCPClient(t, root)

	rawBlocked, isErr := callMaintainJSON(t, session, map[string]any{})
	if isErr {
		t.Fatalf("blocked maintain errored: %s", rawBlocked)
	}
	var blocked struct {
		ObserveReview *observeReviewListing `json:"observe_review"`
	}
	if err := json.Unmarshal([]byte(rawBlocked), &blocked); err != nil {
		t.Fatal(err)
	}
	oldDigest := blocked.ObserveReview.ReviewDigest

	// Conflict: both offset and reviewed_by must fail closed.
	if raw, errFlag := callMaintainJSON(t, session, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": oldDigest,
			"reviewed_by":   "codex-agent",
			"offset":        2,
		},
	}); !errFlag || !strings.Contains(raw, "observe_review_offset_and_reviewer_conflict") {
		t.Fatalf("offset+reviewed_by must fail closed, got: %s", raw)
	}

	// Out-of-range offset must fail closed.
	if raw, errFlag := callMaintainJSON(t, session, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": oldDigest,
			"offset":        4,
		},
	}); !errFlag || !strings.Contains(raw, "observe_review_offset_out_of_range") {
		t.Fatalf("out-of-range offset must fail closed, got: %s", raw)
	}

	// Mutate an Observe file mid-paging -> page fetch with old digest returns stale with new digest.
	if err := os.WriteFile(filepath.Join(root, "obs_03.txt"), []byte("mutated mid-paging\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rawStale, staleErr := callMaintainJSON(t, session, map[string]any{
		"intent": machinecontract.MaintainIntentObserveReview,
		"observe_review": map[string]any{
			"review_digest": oldDigest,
			"offset":        2,
		},
	})
	if staleErr {
		t.Fatalf("stale page fetch must return structured stale status, got error: %s", rawStale)
	}
	var stale observeReviewResult
	if err := json.Unmarshal([]byte(rawStale), &stale); err != nil {
		t.Fatal(err)
	}
	if stale.Status != machinecontract.ObserveReviewStatusStale || stale.ObserveReview == nil ||
		stale.ObserveReview.ReviewDigest == oldDigest || stale.ObserveReview.Offset != 0 {
		t.Fatalf("expected stale response with refreshed page 1: %#v", stale)
	}
}

func connectSessionToServer(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverTransport, nil); err != nil {
		t.Fatalf("connect server: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

package mcptools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func buildEScaleMismatchOptimizationRepo(t *testing.T) string {
	t.Helper()
	root := buildLargeCodeCandidateRepo(t, 4)
	// Upgrade the fixture Meta E-scale line to numeric bands and refresh its Baseline fingerprint.
	metaPath := filepath.Join(root, "aoci.meta.txt")
	metaRaw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedMeta := strings.Replace(string(metaRaw), "#E Scale: L M S T\n", "#E Scale: L-large>400 M-medium200-400 S-small100-200 T-tiny<100\n", 1)
	if err := os.WriteFile(metaPath, []byte(updatedMeta), 0o644); err != nil {
		t.Fatal(err)
	}
	bl, exists, err := baseline.Load(root)
	if err != nil || !exists {
		t.Fatalf("load baseline: exists=%t err=%v", exists, err)
	}
	metaFP, err := baseline.HashFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if prev, ok := bl.Files["aoci.meta.txt"]; ok {
		metaFP.Role = prev.Role
	}
	bl.Files["aoci.meta.txt"] = metaFP
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}
	// Also fix main.go's entry E-scale in aoci.code.txt to T (matches its ~3 lines) so ONLY 0000.go and 0001.go mismatch.
	codePath := filepath.Join(root, "aoci.code.txt")
	codeRaw, err := os.ReadFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	updatedCode := strings.Replace(string(codeRaw), "main.go[CD9S]:", "main.go[CD9T]:", 1)
	if err := os.WriteFile(codePath, []byte(updatedCode), 0o644); err != nil {
		t.Fatal(err)
	}
	codeFP, err := baseline.HashFile(codePath)
	if err != nil {
		t.Fatal(err)
	}
	if prev, ok := bl.Files["aoci.code.txt"]; ok {
		codeFP.Role = prev.Role
	}
	bl.Files["aoci.code.txt"] = codeFP
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}
	// Make generated/0001.go 120+ lines (belongs in S) while authoring it as T (mismatch),
	// generated/0000.go (tiny -> T) authored as L (mismatch),
	// generated/0002.go (tiny -> T) authored as C8 T with S:- (matches E),
	// and all remaining files authored matching their actual E-scale.
	var big strings.Builder
	big.WriteString("package generated\n")
	for i := 0; i < 120; i++ {
		big.WriteString("// padding line\n")
	}
	if err := os.WriteFile(filepath.Join(root, "generated", "0001.go"), []byte(big.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	session := connectMCPClient(t, root)
	for round := 0; round < 5; round++ {
		rawMaintain, isErr := callMaintainJSON(t, session, map[string]any{})
		if isErr {
			t.Fatalf("maintain failed: %s", rawMaintain)
		}
		var m struct {
			Aligned  bool `json:"aligned"`
			CodePlan *struct {
				BatchID string `json:"batch_id"`
			} `json:"code_plan"`
			Candidates []struct {
				Path      string   `json:"path"`
				ExpectedE []string `json:"expected_e"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(rawMaintain), &m); err != nil {
			t.Fatal(err)
		}
		if m.Aligned {
			return root
		}
		if m.CodePlan == nil || len(m.Candidates) == 0 {
			t.Fatalf("expected candidates to reach alignment, got: %s", rawMaintain)
		}
		entries := make([]map[string]any, 0, len(m.Candidates))
		for _, c := range m.Candidates {
			base := filepath.Base(c.Path)
			eLetter := "T"
			if len(c.ExpectedE) > 0 {
				eLetter = c.ExpectedE[0]
			}
			line := base + "[CD5" + eLetter + "]: F:Fixture file matching E-scale | R:- | A:- | S:-"
			switch c.Path {
			case "generated/0000.go":
				line = "0000.go[CD5L]: F:Tiny file deliberately tagged L for E-scale test | R:- | A:Value0 | S:-"
			case "generated/0001.go":
				line = "0001.go[CD5T]: F:Medium-small file deliberately tagged T for E-scale test | R:- | A:Value1 | S:-"
			case "generated/0002.go":
				line = "0002.go[CD8T]: F:High-importance file with matching E-scale and S dash | R:- | A:Value2 | S:-"
			}
			entries = append(entries, map[string]any{"path": c.Path, "new_entry": line})
		}
		updRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "aoci_update_entry",
			Arguments: map[string]any{
				"code_batch_id": m.CodePlan.BatchID,
				"entries":       entries,
			},
		})
		if err != nil || updRes.IsError {
			t.Fatalf("initial update failed: err=%v res=%s", err, resText(t, updRes))
		}
		var updDoc struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(resText(t, updRes)), &updDoc); err != nil || updDoc.Status != "applied" {
			t.Fatalf("initial update did not apply: %s", resText(t, updRes))
		}
	}
	t.Fatal("failed to align fixture repo within 5 rounds")
	return root
}

func TestCognitionOptimizationEScaleMismatchFilterEndToEnd(t *testing.T) {
	root := buildEScaleMismatchOptimizationRepo(t)
	session := connectMCPClient(t, root)

	// 1. Invalid filter combos fail closed.
	if raw, isErr := callMaintainJSON(t, session, map[string]any{
		"filter": machinecontract.OptimizationFilterEScaleMismatch,
	}); !isErr || !strings.Contains(raw, "maintain_filter_requires_cognition_optimization") {
		t.Fatalf("filter without intent must fail closed, got: %s", raw)
	}
	if raw, isErr := callMaintainJSON(t, session, map[string]any{
		"intent":      "cognition_optimization",
		"filter":      machinecontract.OptimizationFilterEScaleMismatch,
		"object_refs": []string{"code:generated/0000.go"},
	}); !isErr || !strings.Contains(raw, "cognition_optimization_filter_with_object_refs_unsupported") {
		t.Fatalf("filter + object_refs must fail closed, got: %s", raw)
	}

	// 1b. Opening an unfiltered pass and switching to filter="escale_mismatch" drops the open pass cleanly.
	rawFull, fullErr := callMaintainJSON(t, session, map[string]any{
		"intent": "cognition_optimization",
	})
	if fullErr {
		t.Fatalf("open full optimization failed: %s", rawFull)
	}

	// 2. Switching to filter="escale_mismatch" drops the open pass and returns ONLY the 2 mismatched files (excludes C=8 S:- generated/0002.go).
	raw, isErr := callMaintainJSON(t, session, map[string]any{
		"intent": "cognition_optimization",
		"filter": machinecontract.OptimizationFilterEScaleMismatch,
	})
	if isErr {
		t.Fatalf("escale_mismatch maintain failed: %s", raw)
	}
	var maintain struct {
		CodePlan *struct {
			BatchID string `json:"batch_id"`
		} `json:"code_plan"`
		Optimization *cognitionOptimizationStatus `json:"optimization"`
		Candidates   []struct {
			Path            string `json:"path"`
			SelectionReason string `json:"selection_reason"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
		t.Fatalf("unmarshal maintain: %v\n%s", err, raw)
	}
	if maintain.Optimization == nil || maintain.Optimization.SelectionFilter != machinecontract.OptimizationFilterEScaleMismatch ||
		maintain.Optimization.TotalTargets != 2 || len(maintain.Candidates) != 2 || maintain.Optimization.DroppedOpenPass == 0 {
		t.Fatalf("expected exactly 2 E-scale mismatch targets replacing open full pass, got opt=%#v candidates=%#v", maintain.Optimization, maintain.Candidates)
	}
	paths := map[string]bool{}
	for _, c := range maintain.Candidates {
		paths[c.Path] = true
		if c.SelectionReason != optimizationReasonEScaleMismatch {
			t.Fatalf("candidate %s selection_reason=%q, want %q", c.Path, c.SelectionReason, optimizationReasonEScaleMismatch)
		}
	}
	if !paths["generated/0000.go"] || !paths["generated/0001.go"] || paths["generated/0002.go"] || paths["generated/0003.go"] {
		t.Fatalf("unexpected candidate set: %#v", paths)
	}

	// 3. Ledger records selection_filter for attribution (#258).
	events, _ := ledger.Recent(root, 20)
	foundLedgerFilter := false
	for _, ev := range events {
		if ev.Op == "maintain" && ev.SelectionFilter == machinecontract.OptimizationFilterEScaleMismatch {
			foundLedgerFilter = true
		}
	}
	if !foundLedgerFilter {
		t.Fatalf("expected Ledger maintain event to carry selection_filter=escale_mismatch: %+v", events)
	}

	// 4. Resuming without filter keeps the open escale_mismatch pass intact.
	rawResume, resumeErr := callMaintainJSON(t, session, map[string]any{
		"intent": "cognition_optimization",
	})
	if resumeErr {
		t.Fatalf("resume failed: %s", rawResume)
	}
	var resumed struct {
		Optimization *cognitionOptimizationStatus `json:"optimization"`
	}
	if err := json.Unmarshal([]byte(rawResume), &resumed); err != nil {
		t.Fatal(err)
	}
	if resumed.Optimization == nil || resumed.Optimization.SelectionFilter != machinecontract.OptimizationFilterEScaleMismatch ||
		resumed.Optimization.OptimizationID != maintain.Optimization.OptimizationID {
		t.Fatalf("resume dropped selection_filter or pass identity: %#v", resumed.Optimization)
	}

	// 5. Applying corrected E tags closes the pass cleanly.
	applyRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "aoci_update_entry",
		Arguments: map[string]any{
			"code_batch_id": maintain.CodePlan.BatchID,
			"entries": []map[string]any{
				{"path": "generated/0000.go", "new_entry": "0000.go[CD5T]: F:Tiny file corrected to T | R:- | A:Value0 | S:-"},
				{"path": "generated/0001.go", "new_entry": "0001.go[CD5S]: F:Demonstrates E-scale mismatch selection corrected to S | R:- | A:Value1 | S:-"},
			},
		},
	})
	if err != nil || applyRes.IsError {
		t.Fatalf("apply failed: err=%v res=%s", err, resText(t, applyRes))
	}
	var applied struct {
		Status       string                       `json:"status"`
		Optimization *cognitionOptimizationStatus `json:"optimization"`
	}
	if err := json.Unmarshal([]byte(resText(t, applyRes)), &applied); err != nil {
		t.Fatal(err)
	}
	if applied.Status != "applied" || applied.Optimization == nil ||
		applied.Optimization.State != "complete" || applied.Optimization.SelectionFilter != machinecontract.OptimizationFilterEScaleMismatch {
		t.Fatalf("unexpected apply outcome: %#v", applied)
	}

	// 6. Calling escale_mismatch again with 0 mismatches returns complete empty with next_action=none.
	rawEmpty, emptyErr := callMaintainJSON(t, session, map[string]any{
		"intent": "cognition_optimization",
		"filter": machinecontract.OptimizationFilterEScaleMismatch,
	})
	if emptyErr {
		t.Fatalf("empty escale_mismatch failed: %s", rawEmpty)
	}
	var empty struct {
		NextAction   string                       `json:"next_action"`
		Candidates   []any                        `json:"candidates"`
		Optimization *cognitionOptimizationStatus `json:"optimization"`
	}
	if err := json.Unmarshal([]byte(rawEmpty), &empty); err != nil {
		t.Fatal(err)
	}
	if empty.NextAction != "none" || len(empty.Candidates) != 0 || empty.Optimization == nil ||
		empty.Optimization.State != "complete" || empty.Optimization.SelectionFilter != machinecontract.OptimizationFilterEScaleMismatch {
		t.Fatalf("expected clean empty complete escale_mismatch pass: %#v", empty)
	}
}

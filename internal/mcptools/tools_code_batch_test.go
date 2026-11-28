package mcptools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestVolumeCodeCandidateBindingTypoReturnsExactZeroWriteRepairAndSameBatchSucceeds(t *testing.T) {
	tests := []struct {
		name  string
		field string
		alter func(map[string]any) string
	}{
		{name: "path", field: "path", alter: func(entry map[string]any) string {
			actual := entry["path"].(string) + "x"
			entry["path"] = actual
			return actual
		}},
		{name: "candidate_id", field: "candidate_id", alter: func(entry map[string]any) string {
			actual := oneHexTypo(entry["candidate_id"].(string))
			entry["candidate_id"] = actual
			return actual
		}},
		{name: "source_sha256", field: "source_sha256", alter: func(entry map[string]any) string {
			actual := oneHexTypo(entry["source_sha256"].(string))
			entry["source_sha256"] = actual
			return actual
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 2)
			session := connectMCPClient(t, root)
			maintain := maintainVolumeBatch(t, session)
			if maintain.CodePlan == nil || len(maintain.Candidates) != 2 {
				t.Fatalf("expected two Code candidates: %#v", maintain.CodePlan)
			}
			arguments := codeBatchArguments(wireCodePlan(maintain))
			entries := arguments["entries"].([]map[string]any)
			expectedCandidate := maintain.Candidates[1]
			actual := test.alter(entries[1])
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
			baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

			rejected := applyVolumeBatch(t, session, arguments)
			if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				len(rejected.Findings) != 1 || !rejected.PreserveOtherCandidates {
				t.Fatalf("binding typo did not return one zero-write repair: %#v", rejected)
			}
			finding := rejected.Findings[0]
			if finding.CandidateIndex != 2 || finding.Path != expectedCandidate.Path ||
				finding.CanonicalObjectIdentity != expectedCandidate.ObjectRef || finding.Domain != cognition.ScopeCode ||
				finding.Field != test.field || finding.Expected == "" || finding.Actual != actual ||
				finding.Cause == "" || finding.SafeRepairAction == "" {
				t.Fatalf("binding typo diagnostic is incomplete or ambiguous: %+v", finding)
			}
			if len(rejected.RetryScope) != 1 || rejected.RetryScope[0] != expectedCandidate.ObjectRef {
				t.Fatalf("binding typo repair scope is not exact: %#v", rejected.RetryScope)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)

			corrected := codeBatchArguments(wireCodePlan(maintain))
			applied := applyVolumeBatch(t, session, corrected)
			if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 2 {
				t.Fatalf("corrected unchanged machine batch did not apply: %#v", applied)
			}
			assertVolumeTerminalProofAction(t, applied.NextAction, false)
			duplicate := applyVolumeBatch(t, session, corrected)
			if duplicate.Status != autoStatusApplied || !duplicate.Aligned || duplicate.Applied != 0 ||
				duplicate.Metrics.DuplicateApplies != 1 {
				t.Fatalf("repeated final Code batch was not idempotent: %#v", duplicate)
			}
			assertVolumeTerminalProofAction(t, duplicate.NextAction, true)
		})
	}
}

func TestVolumeCodeCandidateBindingTypoWithSourceDriftStaysStopped(t *testing.T) {
	tests := []struct {
		name  string
		alter func(map[string]any)
	}{
		{name: "candidate_id", alter: func(entry map[string]any) {
			entry["candidate_id"] = oneHexTypo(entry["candidate_id"].(string))
		}},
		{name: "source_sha256", alter: func(entry map[string]any) {
			entry["source_sha256"] = oneHexTypo(entry["source_sha256"].(string))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 2)
			session := connectMCPClient(t, root)
			maintain := maintainVolumeBatch(t, session)
			if maintain.CodePlan == nil || len(maintain.Candidates) != 2 {
				t.Fatalf("expected two Code candidates: %#v", maintain.CodePlan)
			}
			arguments := codeBatchArguments(wireCodePlan(maintain))
			test.alter(arguments["entries"].([]map[string]any)[1])
			driftPath := filepath.Join(root, filepath.FromSlash(maintain.Candidates[0].Path))
			data, err := os.ReadFile(driftPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(driftPath, append(data, []byte("// drift\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
			baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

			rejected := applyVolumeBatch(t, session, arguments)
			if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				rejected.PreserveOtherCandidates || len(rejected.RetryScope) != 0 {
				t.Fatalf("source drift with a binding typo was downgraded to repair: %#v", rejected)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)
		})
	}
}

func TestVolumeCodeConflictingValidBindingsRequireUniqueSourceAnchor(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 2)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeBatch(t, session)
	if maintain.CodePlan == nil || len(maintain.Candidates) != 2 {
		t.Fatalf("expected two Code candidates: %#v", maintain.CodePlan)
	}
	arguments := codeBatchArguments(wireCodePlan(maintain))
	entries := arguments["entries"].([]map[string]any)
	entries[0]["path"], entries[1]["path"] = entries[1]["path"], entries[0]["path"]
	codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
	baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

	rejected := applyVolumeBatch(t, session, arguments)
	if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted ||
		len(rejected.Findings) != 2 || !rejected.PreserveOtherCandidates {
		t.Fatalf("uniquely source-bound path swap did not return exact repairs: %#v", rejected)
	}
	findings := map[int]cognition.RepairFinding{}
	for _, finding := range rejected.Findings {
		findings[finding.CandidateIndex] = finding
	}
	for index, candidate := range maintain.Candidates {
		finding := findings[index+1]
		if finding.Field != "path" || finding.Path != candidate.Path ||
			finding.CanonicalObjectIdentity != candidate.ObjectRef ||
			finding.Expected != candidate.Path || finding.Actual != maintain.Candidates[1-index].Path {
			t.Fatalf("candidate %d lost its unique source anchor: %+v", index+1, finding)
		}
	}
	assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
	assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)

	applied := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintain)))
	if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 2 {
		t.Fatalf("corrected uniquely source-bound batch did not apply: %#v", applied)
	}
}

func TestVolumeCodeConflictingValidBindingsWithSharedSourceStayStopped(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 2)
	firstPath := filepath.Join(root, "generated", "0000.go")
	sharedSource, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "generated", "0001.go"), sharedSource, 0o644); err != nil {
		t.Fatal(err)
	}
	session := connectMCPClient(t, root)
	maintain := maintainVolumeBatch(t, session)
	if maintain.CodePlan == nil || len(maintain.Candidates) != 2 ||
		maintain.Candidates[0].SourceSHA256 != maintain.Candidates[1].SourceSHA256 {
		t.Fatalf("fixture did not create two candidates with shared source bytes: %#v", maintain.CodePlan)
	}
	arguments := codeBatchArguments(wireCodePlan(maintain))
	entries := arguments["entries"].([]map[string]any)
	entries[0]["path"], entries[1]["path"] = entries[1]["path"], entries[0]["path"]
	codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
	baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

	rejected := applyVolumeBatch(t, session, arguments)
	if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
		rejected.PreserveOtherCandidates || len(rejected.RetryScope) != 0 {
		t.Fatalf("ambiguous path/candidate bindings were downgraded to repair: %#v", rejected)
	}
	assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
	assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)
}

func TestVolumeCodeWrongBatchDoesNotRepairUnprovenReceipt(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, string, *volumeMaintainResult, map[string]any)
	}{
		{name: "incomplete", mutate: func(t *testing.T, _ string, _ *volumeMaintainResult, arguments map[string]any) {
			entries := arguments["entries"].([]map[string]any)
			arguments["entries"] = entries[:len(entries)-1]
		}},
		{name: "stale", mutate: func(t *testing.T, root string, maintain *volumeMaintainResult, _ map[string]any) {
			path := filepath.Join(root, filepath.FromSlash(maintain.Candidates[0].Path))
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(data, []byte("// drift\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "ambiguous", mutate: func(t *testing.T, root string, maintain *volumeMaintainResult, _ map[string]any) {
			directory := filepath.Join(root, ".aoci", "drafts", "code-cognition")
			data, err := os.ReadFile(filepath.Join(directory, "batch-"+maintain.CodePlan.BatchID+".json"))
			if err != nil {
				t.Fatal(err)
			}
			alias := strings.Repeat("e", 64)
			if alias == maintain.CodePlan.BatchID || alias == maintain.Batch.BatchIdentity {
				alias = strings.Repeat("f", 64)
			}
			if err := os.WriteFile(filepath.Join(directory, "batch-"+alias+".json"), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 2)
			session := connectMCPClient(t, root)
			maintain := maintainVolumeBatch(t, session)
			if maintain.CodePlan == nil || maintain.Batch.BatchIdentity == "" ||
				maintain.Batch.BatchIdentity == maintain.CodePlan.BatchID {
				t.Fatalf("fixture did not expose distinct batch identities: %#v", maintain)
			}
			arguments := codeBatchArguments(wireCodePlan(maintain))
			arguments["code_batch_id"] = maintain.Batch.BatchIdentity
			test.mutate(t, root, &maintain, arguments)
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
			baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

			rejected := applyVolumeBatch(t, session, arguments)
			if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				rejected.PreserveOtherCandidates || len(rejected.RetryScope) != 0 {
				t.Fatalf("unproven wrong batch was downgraded to repair: %#v", rejected)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)
		})
	}
}

func TestVolumeCodeAuthoringEnvelopeIdentityExplainsDomainBatchAndStaysZeroWrite(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 1)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeBatch(t, session)
	if maintain.CodePlan == nil || maintain.Batch.BatchIdentity == "" ||
		maintain.Batch.BatchIdentity == maintain.CodePlan.BatchID {
		t.Fatalf("fixture did not expose distinct envelope and Code batch identities: %#v", maintain)
	}
	arguments := codeBatchArguments(wireCodePlan(maintain))
	arguments["code_batch_id"] = maintain.Batch.BatchIdentity
	codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
	baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

	rejected := applyVolumeBatch(t, session, arguments)
	if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted ||
		len(rejected.Findings) != 1 || !rejected.PreserveOtherCandidates || len(rejected.RetryScope) != 0 {
		t.Fatalf("envelope identity misuse did not return a top-level zero-write repair: %#v", rejected)
	}
	finding := rejected.Findings[0]
	if finding.CandidateIndex != 1 || finding.Path != maintain.Candidates[0].Path ||
		finding.Field != "code_batch_id" || finding.RuleCode != "code_candidate_batch_id_mismatch" ||
		!strings.Contains(finding.Expected, "code_plan.batch_id="+maintain.CodePlan.BatchID) ||
		!strings.Contains(finding.Expected, "candidates[].batch_id="+maintain.CodePlan.BatchID) ||
		!strings.Contains(finding.Actual, "code_batch_id="+maintain.Batch.BatchIdentity) ||
		!strings.Contains(finding.Actual, "authoring_batch.batch_identity") || finding.Cause == "" ||
		finding.SafeRepairAction == "" {
		t.Fatalf("envelope identity diagnostic did not name both identities: %+v", finding)
	}
	assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
	assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)

	applied := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintain)))
	if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 1 {
		t.Fatalf("same machine batch did not apply after correcting only code_batch_id: %#v", applied)
	}
}

func TestVolumeCodeIncompleteBatchReturnsRepairRequiredNamingMissingPaths(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(previousLocale) })

	for _, tc := range []struct {
		locale               string
		wantActionSubstr     string
		wantNextActionSubstr string
		wantManySubstr       string
		forbidSubstr         string
	}{
		{
			locale:               textassets.DefaultLocale,
			wantActionSubstr:     "Add the missing candidate(s) and resubmit the same complete batch",
			wantNextActionSubstr: "complete candidate list of the same issued batch",
			wantManySubstr:       "+2 more",
			forbidSubstr:         "unlocalized",
		},
		{
			locale:               textassets.LegacyLocale,
			wantActionSubstr:     "补齐缺失候选后重交同一完整批次",
			wantNextActionSubstr: "用同一签发批次的完整候选清单补齐全部缺项",
			wantManySubstr:       "另有2个未列出",
			forbidSubstr:         "非本Locale",
		},
	} {
		t.Run(tc.locale+"/single_missing_candidate", func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 5)
			pinSingleBatch(t, root)
			session := connectMCPClient(t, root)
			if err := textassets.SetActiveLocale(tc.locale); err != nil {
				t.Fatal(err)
			}
			maintain := maintainVolumeBatch(t, session)
			plan := wireCodePlan(maintain)
			if len(plan.Candidates) != 5 {
				t.Fatalf("expected 5 issued candidates, got %d", len(plan.Candidates))
			}

			// Drop candidate index 2 (3rd item) and omit per-item bindings as models do.
			missing := plan.Candidates[2]
			fullArgs := codeBatchArguments(plan)
			fullEntries := fullArgs["entries"].([]map[string]any)
			partialEntries := make([]map[string]any, 0, len(fullEntries)-1)
			for i, entry := range fullEntries {
				if i == 2 {
					continue
				}
				partialEntries = append(partialEntries, map[string]any{
					"path":      entry["path"],
					"new_entry": entry["new_entry"],
				})
			}
			partialArgs := map[string]any{
				"code_batch_id": plan.BatchID,
				"entries":       partialEntries,
			}
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
			baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

			rawRejected := callVolumeTool(t, session, "aoci_update_entry", partialArgs)
			if strings.Contains(rawRejected, `"candidate_index":0`) || strings.Contains(rawRejected, `"candidate_index": 0`) {
				t.Fatalf("missing-candidate finding must omit candidate_index rather than emitting 0:\n%s", rawRejected)
			}
			var rejected autoResult
			if err := json.Unmarshal([]byte(rawRejected), &rejected); err != nil {
				t.Fatal(err)
			}
			if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				!rejected.PreserveOtherCandidates || len(rejected.Findings) != 1 {
				t.Fatalf("incomplete batch must return zero-write repair_required with 1 finding: %#v", rejected)
			}
			if !strings.Contains(rejected.NextAction, tc.wantNextActionSubstr) {
				t.Fatalf("top-level next_action must instruct adding all missing candidates from same issued batch: %q", rejected.NextAction)
			}
			if len(rejected.RetryScope) != 1 || rejected.RetryScope[0] != missing.ObjectRef {
				t.Fatalf("retry_scope = %v, want [%s]", rejected.RetryScope, missing.ObjectRef)
			}
			finding := rejected.Findings[0]
			if finding.RuleCode != "code_candidate_batch_incomplete" || finding.Field != "entries" ||
				finding.Path != missing.Path || finding.CanonicalObjectIdentity != missing.ObjectRef ||
				finding.Expected != "batch_entries=5" || finding.Actual != "submitted_entries=4; missing_count=1" ||
				!strings.Contains(finding.Cause, missing.Path) ||
				!strings.Contains(finding.Cause, "5") || !strings.Contains(finding.Cause, "4") ||
				strings.Contains(finding.Cause, tc.forbidSubstr) ||
				!strings.Contains(finding.SafeRepairAction, tc.wantActionSubstr) {
				t.Fatalf("incomplete batch finding did not localize missing target clearly: %+v", finding)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)

			// Adding the missing candidate back into the same batch applies cleanly.
			applied := applyVolumeBatch(t, session, fullArgs)
			if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 5 {
				t.Fatalf("resubmitting complete batch after adding missing candidate failed: %#v", applied)
			}
		})

		t.Run(tc.locale+"/many_missing_candidates_summarized", func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 15)
			pinSingleBatch(t, root)
			session := connectMCPClient(t, root)
			if err := textassets.SetActiveLocale(tc.locale); err != nil {
				t.Fatal(err)
			}
			maintain := maintainVolumeBatch(t, session)
			plan := wireCodePlan(maintain)
			if len(plan.Candidates) != 15 {
				t.Fatalf("expected 15 issued candidates, got %d", len(plan.Candidates))
			}

			fullArgs := codeBatchArguments(plan)
			fullEntries := fullArgs["entries"].([]map[string]any)
			partialArgs := map[string]any{
				"code_batch_id": plan.BatchID,
				"entries":       fullEntries[:3], // 12 missing (>10 cap)
			}
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")

			rawRejected := callVolumeTool(t, session, "aoci_update_entry", partialArgs)
			if strings.Contains(rawRejected, `"candidate_index":0`) || strings.Contains(rawRejected, `"candidate_index": 0`) {
				t.Fatalf("many-missing summary finding must omit candidate_index rather than emitting 0:\n%s", rawRejected)
			}
			var rejected autoResult
			if err := json.Unmarshal([]byte(rawRejected), &rejected); err != nil {
				t.Fatal(err)
			}
			if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				!rejected.PreserveOtherCandidates || len(rejected.Findings) != 1 || len(rejected.RetryScope) != 0 {
				t.Fatalf("many-missing incomplete batch must return 1 summary repair_required finding: %#v", rejected)
			}
			if !strings.Contains(rejected.NextAction, tc.wantNextActionSubstr) {
				t.Fatalf("many-missing top-level next_action must instruct completing from the same issued batch (not generic field repair): %q", rejected.NextAction)
			}
			finding := rejected.Findings[0]
			if finding.RuleCode != "code_candidate_batch_incomplete" || finding.Field != "entries" ||
				finding.Expected != "batch_entries=15" || finding.Actual != "submitted_entries=3; missing_count=12" ||
				len(finding.Candidates) != 10 ||
				!strings.Contains(finding.Cause, plan.Candidates[3].Path) ||
				!strings.Contains(finding.Cause, tc.wantManySubstr) ||
				strings.Contains(finding.Cause, tc.forbidSubstr) ||
				!strings.Contains(finding.SafeRepairAction, tc.wantActionSubstr) {
				t.Fatalf("many-missing summary finding incomplete: %+v", finding)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
		})
	}

	t.Run("parallel_sibling_missing_candidate", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 6)
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		cfg.CodeCognitionBatchEntries = 3
		cfg.CodeCognitionParallelBatches = 2
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		if err := textassets.SetActiveLocale(textassets.LegacyLocale); err != nil {
			t.Fatal(err)
		}
		session := connectMCPClient(t, root)
		maintain := maintainVolumeBatch(t, session)
		plan := wireCodePlan(maintain)
		if plan == nil || plan.LogicalPlan == "" || len(plan.Candidates) != 3 {
			t.Fatalf("expected 3-candidate parallel sibling batch: %#v", plan)
		}
		missing := plan.Candidates[1]
		fullArgs := codeBatchArguments(plan)
		fullEntries := fullArgs["entries"].([]map[string]any)
		partialArgs := map[string]any{
			"code_batch_id": plan.BatchID,
			"entries":       []map[string]any{fullEntries[0], fullEntries[2]},
		}
		rejected := applyVolumeBatch(t, session, partialArgs)
		if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted ||
			len(rejected.Findings) != 1 || len(rejected.RetryScope) != 1 || rejected.RetryScope[0] != missing.ObjectRef ||
			rejected.Findings[0].RuleCode != "code_candidate_batch_incomplete" ||
			!strings.Contains(rejected.Findings[0].Cause, missing.Path) {
			t.Fatalf("parallel sibling incomplete batch must return repair_required naming missing path: %#v", rejected)
		}
		applied := applyVolumeBatch(t, session, fullArgs)
		if applied.Status != autoStatusApplied || applied.Applied != 3 {
			t.Fatalf("parallel sibling complete batch did not apply after repair: %#v", applied)
		}
	})
}

func TestVolumeCodeIncompleteBatchWithDriftedSourceStaysStopped(t *testing.T) {
	for _, tc := range []struct {
		name       string
		driftIndex int
		omitIndex  int
	}{
		{name: "drifted_target_omitted", driftIndex: 2, omitIndex: 2},
		{name: "drifted_target_submitted", driftIndex: 0, omitIndex: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 6)
			pinSingleBatch(t, root)
			session := connectMCPClient(t, root)
			maintain := maintainVolumeBatch(t, session)
			plan := wireCodePlan(maintain)
			if len(plan.Candidates) != 6 {
				t.Fatalf("expected 6 issued candidates, got %d", len(plan.Candidates))
			}

			// Mutate the chosen source file on disk after Maintain issued the batch.
			drifted := plan.Candidates[tc.driftIndex]
			fullPath := filepath.Join(root, filepath.FromSlash(drifted.Path))
			beforeBytes, err := os.ReadFile(fullPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fullPath, append(beforeBytes, []byte("// source drift\n")...), 0o644); err != nil {
				t.Fatal(err)
			}

			fullArgs := codeBatchArguments(plan)
			fullEntries := fullArgs["entries"].([]map[string]any)
			partialEntries := make([]map[string]any, 0, len(fullEntries)-1)
			for i, entry := range fullEntries {
				if i == tc.omitIndex {
					continue
				}
				partialEntries = append(partialEntries, entry)
			}
			partialArgs := map[string]any{
				"code_batch_id": plan.BatchID,
				"entries":       partialEntries,
			}
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
			baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

			rejected := applyVolumeBatch(t, session, partialArgs)
			if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				rejected.PreserveOtherCandidates || len(rejected.RetryScope) != 0 {
				t.Fatalf("%s: drifted source on incomplete batch must remain stopped, got %#v", tc.name, rejected)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)
		})
	}
}

func TestVolumeCodeOverSubmittedUnissuedTargetStaysStoppedAndControlsPreserved(t *testing.T) {
	for _, explicitBinding := range []bool{true, false} {
		name := "omitted_binding"
		if explicitBinding {
			name = "explicit_binding"
		}
		t.Run("over_submitted/"+name, func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 4)
			pinSingleBatch(t, root)
			session := connectMCPClient(t, root)
			maintain := maintainVolumeBatch(t, session)
			plan := wireCodePlan(maintain)
			args := codeBatchArguments(plan)
			entries := append([]map[string]any{}, args["entries"].([]map[string]any)...)
			extra := map[string]any{
				"path":      "pkg/extra.go",
				"new_entry": "extra.go[CD5T]: F:extra fixture | R:- | A:- | S:-",
			}
			if explicitBinding {
				extra["source_sha256"] = strings.Repeat("a", 64)
				extra["candidate_id"] = strings.Repeat("b", 64)
			}
			args["entries"] = append(entries, extra)
			codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")
			baselineBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))

			rejected := applyVolumeBatch(t, session, args)
			if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
				rejected.PreserveOtherCandidates || len(rejected.RetryScope) != 0 {
				t.Fatalf("over-submitted batch (%s) must stay stopped, got %#v", name, rejected)
			}
			for _, f := range rejected.Findings {
				if f.RuleCode == "code_candidate_batch_incomplete" {
					t.Fatalf("over-submitted batch (%s) must never report code_candidate_batch_incomplete: %+v", name, f)
				}
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), baselineBefore)
		})
	}

	t.Run("under_submitted_with_unissued_target_stays_stopped", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 5)
		pinSingleBatch(t, root)
		session := connectMCPClient(t, root)
		maintain := maintainVolumeBatch(t, session)
		plan := wireCodePlan(maintain)
		args := codeBatchArguments(plan)
		entries := append([]map[string]any{}, args["entries"].([]map[string]any)[:3]...)
		entries = append(entries, map[string]any{
			"path":          "pkg/extra.go",
			"source_sha256": strings.Repeat("a", 64),
			"candidate_id":  strings.Repeat("b", 64),
			"new_entry":     "extra.go[CD5T]: F:extra fixture | R:- | A:- | S:-",
		})
		args["entries"] = entries
		rejected := applyVolumeBatch(t, session, args)
		if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted {
			t.Fatalf("under-submitted batch with unissued target must stay stopped, got %#v", rejected)
		}
	})

	t.Run("control_duplicate_path_and_wrong_path_replacement_unchanged", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 3)
		pinSingleBatch(t, root)
		session := connectMCPClient(t, root)
		maintain := maintainVolumeBatch(t, session)
		plan := wireCodePlan(maintain)

		// Wrong path replacement preserving original candidate_id/source_sha256 -> code_candidate_path_mismatch.
		replaceArgs := codeBatchArguments(plan)
		replaceEntries := replaceArgs["entries"].([]map[string]any)
		replaceEntries[1]["path"] = replaceEntries[1]["path"].(string) + "x"
		replaced := applyVolumeBatch(t, session, replaceArgs)
		if replaced.Status != autoStatusRepairRequired || len(replaced.Findings) != 1 ||
			replaced.Findings[0].RuleCode != "code_candidate_path_mismatch" {
			t.Fatalf("wrong-path replacement must still report code_candidate_path_mismatch: %#v", replaced)
		}

		// Duplicate path -> rejected with zero writes (not code_candidate_batch_incomplete).
		dupArgs := codeBatchArguments(plan)
		dupEntries := append([]map[string]any{}, dupArgs["entries"].([]map[string]any)...)
		dupEntries = append(dupEntries, map[string]any{
			"path":          dupEntries[0]["path"],
			"source_sha256": dupEntries[0]["source_sha256"],
			"candidate_id":  dupEntries[0]["candidate_id"],
			"new_entry":     dupEntries[0]["new_entry"],
		})
		dupArgs["entries"] = dupEntries
		duped := applyVolumeBatch(t, session, dupArgs)
		if duped.Applied != 0 || duped.FormalWritesStarted {
			t.Fatalf("duplicate path must reject with zero writes: %#v", duped)
		}
		for _, f := range duped.Findings {
			if f.RuleCode == "code_candidate_batch_incomplete" {
				t.Fatalf("duplicate path must not report code_candidate_batch_incomplete: %+v", f)
			}
		}
	})
}

func TestVolumeCodeIncompleteBatchReportsSubmittedBindingErrorsAndRejectsSymlinkSource(t *testing.T) {
	t.Run("wrong_candidate_id_on_submitted_item_reported_in_first_round", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 6)
		pinSingleBatch(t, root)
		session := connectMCPClient(t, root)
		maintain := maintainVolumeBatch(t, session)
		plan := wireCodePlan(maintain)
		missing := plan.Candidates[4]
		corrupt := plan.Candidates[1]
		other := plan.Candidates[2]

		fullArgs := codeBatchArguments(plan)
		fullEntries := fullArgs["entries"].([]map[string]any)
		partialEntries := make([]map[string]any, 0, len(fullEntries)-1)
		for i, entry := range fullEntries {
			if i == 4 {
				continue
			}
			copied := map[string]any{
				"path":          entry["path"],
				"source_sha256": entry["source_sha256"],
				"candidate_id":  entry["candidate_id"],
				"new_entry":     entry["new_entry"],
			}
			if i == 1 {
				copied["candidate_id"] = other.CandidateID
			}
			partialEntries = append(partialEntries, copied)
		}
		codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")

		rejected := applyVolumeBatch(t, session, map[string]any{
			"code_batch_id": plan.BatchID,
			"entries":       partialEntries,
		})
		if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted {
			t.Fatalf("expected zero-write repair_required: %#v", rejected)
		}
		foundIDMismatch, foundIncomplete := false, false
		for _, f := range rejected.Findings {
			if f.RuleCode == "code_candidate_id_mismatch" && f.Path == corrupt.Path && f.CandidateIndex == 2 &&
				f.Field == "candidate_id" && f.Expected == corrupt.CandidateID && f.Actual == other.CandidateID {
				foundIDMismatch = true
			}
			if f.RuleCode == "code_candidate_batch_incomplete" && f.Path == missing.Path {
				foundIncomplete = true
			}
		}
		if !foundIDMismatch || !foundIncomplete {
			t.Fatalf("first round must report both candidate_id_mismatch and missing target: %+v", rejected.Findings)
		}
		scopeJoined := strings.Join(rejected.RetryScope, ",")
		if !strings.Contains(scopeJoined, corrupt.ObjectRef) || !strings.Contains(scopeJoined, missing.ObjectRef) {
			t.Fatalf("retry_scope must include both corrupt and missing targets: %v", rejected.RetryScope)
		}
		assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
	})

	t.Run("wrong_source_sha256_on_submitted_item_reported_in_first_round", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 6)
		pinSingleBatch(t, root)
		session := connectMCPClient(t, root)
		maintain := maintainVolumeBatch(t, session)
		plan := wireCodePlan(maintain)
		missing := plan.Candidates[4]
		corrupt := plan.Candidates[1]
		badSHA := oneHexTypo(corrupt.SourceSHA256)

		fullArgs := codeBatchArguments(plan)
		fullEntries := fullArgs["entries"].([]map[string]any)
		partialEntries := make([]map[string]any, 0, len(fullEntries)-1)
		for i, entry := range fullEntries {
			if i == 4 {
				continue
			}
			copied := map[string]any{
				"path":          entry["path"],
				"source_sha256": entry["source_sha256"],
				"candidate_id":  entry["candidate_id"],
				"new_entry":     entry["new_entry"],
			}
			if i == 1 {
				copied["source_sha256"] = badSHA
			}
			partialEntries = append(partialEntries, copied)
		}

		rejected := applyVolumeBatch(t, session, map[string]any{
			"code_batch_id": plan.BatchID,
			"entries":       partialEntries,
		})
		if rejected.Status != autoStatusRepairRequired || rejected.Applied != 0 || rejected.FormalWritesStarted {
			t.Fatalf("expected zero-write repair_required: %#v", rejected)
		}
		foundSHAMismatch, foundIncomplete := false, false
		for _, f := range rejected.Findings {
			if f.RuleCode == "code_candidate_source_sha256_mismatch" && f.Path == corrupt.Path && f.CandidateIndex == 2 &&
				f.Field == "source_sha256" && f.Expected == corrupt.SourceSHA256 && f.Actual == badSHA {
				foundSHAMismatch = true
			}
			if f.RuleCode == "code_candidate_batch_incomplete" && f.Path == missing.Path {
				foundIncomplete = true
			}
		}
		if !foundSHAMismatch || !foundIncomplete {
			t.Fatalf("first round must report both source_sha256_mismatch and missing target: %+v", rejected.Findings)
		}
	})

	t.Run("omitted_source_replaced_by_same_bytes_symlink_stays_stopped", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 5)
		pinSingleBatch(t, root)
		session := connectMCPClient(t, root)
		maintain := maintainVolumeBatch(t, session)
		plan := wireCodePlan(maintain)
		omitted := plan.Candidates[2]
		omittedFull := filepath.Join(root, filepath.FromSlash(omitted.Path))
		origBytes, err := os.ReadFile(omittedFull)
		if err != nil {
			t.Fatal(err)
		}
		outsideCopy := filepath.Join(t.TempDir(), "identical.go")
		if err := os.WriteFile(outsideCopy, origBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(omittedFull); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideCopy, omittedFull); err != nil {
			t.Skip("symlinks unavailable")
		}

		fullArgs := codeBatchArguments(plan)
		fullEntries := fullArgs["entries"].([]map[string]any)
		partialEntries := append([]map[string]any{}, fullEntries[:2]...)
		partialEntries = append(partialEntries, fullEntries[3:]...)
		codeBefore := readCodeBatchFormalAsset(t, root, "aoci.code.txt")

		rejected := applyVolumeBatch(t, session, map[string]any{
			"code_batch_id": plan.BatchID,
			"entries":       partialEntries,
		})
		if rejected.Status != autoStatusStopped || rejected.Applied != 0 || rejected.FormalWritesStarted ||
			rejected.PreserveOtherCandidates || len(rejected.RetryScope) != 0 {
			t.Fatalf("omitted source replaced by symlink must stay stopped, got %#v", rejected)
		}
		assertCodeBatchFormalAssetUnchanged(t, root, "aoci.code.txt", codeBefore)
	})
}

func oneHexTypo(value string) string {
	if strings.HasSuffix(value, "0") {
		return strings.TrimSuffix(value, "0") + "1"
	}
	return value[:len(value)-1] + "0"
}

func readCodeBatchFormalAsset(t *testing.T, root, rel string) []byte {
	t.Helper()
	value, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func assertCodeBatchFormalAssetUnchanged(t *testing.T, root, rel string, before []byte) {
	t.Helper()
	after := readCodeBatchFormalAsset(t, root, rel)
	if !bytes.Equal(before, after) {
		t.Fatalf("zero-write repair changed formal asset %s", rel)
	}
}

func TestVolumeCode201CandidatesApplyAs200PlusOne(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 201)
	pinSingleBatch(t, root)
	session := connectMCPClient(t, root)
	first := maintainVolumeBatch(t, session)
	if first.CodePlan == nil || first.Batch.TotalTargets != 201 || first.Batch.Included != 200 ||
		first.Batch.Remaining != 1 || !first.Batch.ContinuationRequired || len(first.Candidates) != 200 {
		t.Fatalf("first machine batch is invalid: %#v", first)
	}
	firstArgs := codeBatchArguments(wireCodePlan(first))
	firstApply := applyVolumeBatch(t, session, firstArgs)
	if firstApply.Status != autoStatusApplied || firstApply.Aligned || firstApply.Applied != 200 || firstApply.Remaining != 1 {
		t.Fatalf("first batch claimed whole-index alignment: %#v", firstApply)
	}
	second := maintainVolumeBatch(t, session)
	if second.CodePlan == nil || second.Batch.TotalTargets != 1 || second.Batch.Included != 1 || second.Batch.Remaining != 0 {
		t.Fatalf("second machine batch is invalid: %#v", second)
	}
	secondApply := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(second)))
	if secondApply.Status != autoStatusApplied || !secondApply.Aligned || secondApply.Applied != 1 || secondApply.Remaining != 0 {
		t.Fatalf("second batch did not close alignment: %#v", secondApply)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeCode].ObjectCount != 202 {
		t.Fatalf("final code entry set is incomplete: count=%d err=%v", set.Volumes[cognition.ScopeCode].ObjectCount, err)
	}
}

func TestVolumeCodeBatchSourceDriftAndDuplicateSubmissionStaySafe(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 201)
	session := connectMCPClient(t, root)
	first := maintainVolumeBatch(t, session)
	firstArgs := codeBatchArguments(wireCodePlan(first))
	if applied := applyVolumeBatch(t, session, firstArgs); applied.Applied != 200 || applied.Aligned {
		t.Fatalf("first batch failed: %#v", applied)
	}
	duplicate := applyVolumeBatch(t, session, firstArgs)
	if duplicate.Status != autoStatusApplied || duplicate.Applied != 0 || duplicate.Metrics.DuplicateApplies != 1 {
		t.Fatalf("duplicate batch was not stable: %#v", duplicate)
	}
	second := maintainVolumeBatch(t, session)
	path := second.Candidates[0].Path
	fullPath := filepath.Join(root, filepath.FromSlash(path))
	data, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, append(data, []byte("// drift\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	drift := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(second)))
	if drift.Status != autoStatusStopped || drift.Applied != 0 || drift.FormalWritesStarted {
		t.Fatalf("source drift did not fail closed: %#v", drift)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeCode].ObjectCount != 201 {
		t.Fatalf("successful first batch was lost or repeated: count=%d err=%v", set.Volumes[cognition.ScopeCode].ObjectCount, err)
	}
}

func TestVolumeCodeSecondBatchRepairPreservesFirstBatch(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 201)
	session := connectMCPClient(t, root)
	first := maintainVolumeBatch(t, session)
	if applied := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(first))); applied.Applied != 200 || applied.Aligned {
		t.Fatalf("first batch failed: %#v", applied)
	}
	second := maintainVolumeBatch(t, session)
	broken := codeBatchArguments(wireCodePlan(second))
	broken["entries"].([]map[string]any)[0]["new_entry"] = "not an entry"
	repair := applyVolumeBatch(t, session, broken)
	if repair.Status != autoStatusRepairRequired || repair.Applied != 0 || repair.FormalWritesStarted {
		t.Fatalf("second batch repair was not isolated: %#v", repair)
	}
	if applied := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(second))); !applied.Aligned || applied.Applied != 1 {
		t.Fatalf("repaired second batch did not complete: %#v", applied)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeCode].ObjectCount != 202 {
		t.Fatalf("repair changed the successful first batch: count=%d err=%v", set.Volumes[cognition.ScopeCode].ObjectCount, err)
	}
}

func TestVolumeCodeScopeChangeInvalidatesOutstandingBatch(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 201)
	session := connectMCPClient(t, root)
	first := maintainVolumeBatch(t, session)
	if applied := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(first))); applied.Applied != 200 || applied.Aligned {
		t.Fatalf("first batch failed: %#v", applied)
	}
	second := maintainVolumeBatch(t, session)
	if err := config.MutateManagedScope(root, func(policy *managedscope.Policy) error {
		policy.Rules = append(policy.Rules, managedscope.Rule{RuleID: "batch-scope-change", Action: machinecontract.ScopeRoleIndex,
			Pattern: "generated/**", PatternKind: machinecontract.ScopePatternGlob, Reason: "fixture policy change",
			DecisionBasis: machinecontract.ScopeDecisionSemanticDensity, Source: machinecontract.ScopeRuleUser,
			CreatedBy: "batch-test", Order: 0, Enabled: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stale := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(second)))
	if stale.Status != autoStatusStopped || stale.Applied != 0 || stale.FormalWritesStarted {
		t.Fatalf("scope drift did not invalidate the outstanding batch: %#v", stale)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeCode].ObjectCount != 201 {
		t.Fatalf("scope drift changed successful entries: count=%d err=%v", set.Volumes[cognition.ScopeCode].ObjectCount, err)
	}
}

func TestVolumeCodeSecondBatchRecoveryDoesNotReplayFirstBatch(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 201)
	first := maintainVolumeBatch(t, connectMCPClient(t, root))
	if applied := applyVolumeBatch(t, connectMCPClient(t, root), codeBatchArguments(wireCodePlan(first))); applied.Applied != 200 {
		t.Fatalf("first batch failed: %#v", applied)
	}
	second := maintainVolumeBatch(t, connectMCPClient(t, root))
	items := atomicCodeBatchItems(wireCodePlan(second))
	original := writeAtomicIndex
	t.Cleanup(func() { writeAtomicIndex = original })
	writeAtomicIndex = func(target string, data []byte, expected string) error {
		if err := original(target, data, expected); err != nil {
			return err
		}
		return errors.New("simulated second-batch interruption")
	}
	interrupted, fail := ApplyUpdateEntriesAtomic(root, items, ledger.SourceAgent, false)
	writeAtomicIndex = original
	if fail != nil || interrupted == nil || interrupted.BaselineComplete || interrupted.AppliedCount != 0 {
		t.Fatalf("second batch did not retain recovery: outcome=%#v fail=%+v", interrupted, fail)
	}
	recovered, fail := ApplyUpdateEntriesAtomic(root, items, ledger.SourceAgent, false)
	if fail != nil || recovered == nil || !recovered.BaselineComplete || !recovered.AlreadyApplied || recovered.RecoveredCount != 1 {
		t.Fatalf("second batch recovery did not converge: outcome=%#v fail=%+v", recovered, fail)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeCode].ObjectCount != 202 {
		t.Fatalf("recovery replayed or lost the first batch: count=%d err=%v", set.Volumes[cognition.ScopeCode].ObjectCount, err)
	}
}

// Pointing at an object "authored only in the next batch" is entirely normal authoring behaviour: the model sees the code batch by batch, and it
// naturally writes down relations not yet landed. The machine neither reorders nor blocks, both batches roll through as usual, and the index is built as usual.
//
// This case used to be the reverse: back then one cross-batch R triggered a zero-write reorder, and on a real relation-dense repository it
// reordered again and again without converging, deadlocking the index build of a 400+ file repository outright.
func TestVolumeCodeRelationToLaterBatchAppliesWithoutReplan(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 201)
	session := connectMCPClient(t, root)
	first := maintainVolumeBatch(t, session)
	arguments := codeBatchArguments(wireCodePlan(first))
	entries := arguments["entries"].([]map[string]any)
	entries[0]["new_entry"] = filepath.Base(entries[0]["path"].(string)) +
		"[CD5S]: F:implement fixture behavior | R:code:generated/0200.go | A:- | S:Keep the fixture deterministic"
	applied := applyVolumeBatch(t, session, arguments)
	if applied.Status != autoStatusApplied || applied.Aligned || applied.Applied != 200 || applied.CodePlan != nil {
		t.Fatalf("跨批关系不应触发重排: %#v", applied)
	}
	last := maintainVolumeBatch(t, session)
	if last.CodePlan == nil || last.CodePlan.Included != 1 {
		t.Fatalf("末批计划不对: %#v", last)
	}
	if applied := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(last))); !applied.Aligned || applied.Applied != 1 {
		t.Fatalf("末批失败: %#v", applied)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || len(set.Warnings) != 0 || set.Volumes[cognition.ScopeCode].ObjectCount != 202 {
		t.Fatalf("最终索引不完整: warnings=%#v count=%d err=%v",
			set.Warnings, set.Volumes[cognition.ScopeCode].ObjectCount, err)
	}
}

// Mutual cycles are the normal state of real code (A calls B, B calls A back). When the whole cycle is far larger than the batch cap, the old mechanism
// reported "the smallest indivisible component 203 > 200" and stopped completely: exactly the user's dead end on a real repository. Relations are
// no longer a scheduling constraint, and the same shape must roll all the way through.
func TestVolumeCodeMutualRelationsAcrossBatchesStillCompleteTheIndex(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 260)
	session := connectMCPClient(t, root)
	total := 0
	for round := 0; round < 4; round++ {
		plan := maintainVolumeBatch(t, session)
		if plan.CodePlan == nil {
			break
		}
		arguments := codeBatchArguments(wireCodePlan(plan))
		entries := arguments["entries"].([]map[string]any)
		// Every entry points at the next object in the whole set, joined end to end: one big cycle spanning every batch.
		for _, entry := range entries {
			path := entry["path"].(string)
			var index int
			if _, err := fmt.Sscanf(filepath.Base(path), "%04d.go", &index); err != nil {
				t.Fatal(err)
			}
			entry["new_entry"] = fmt.Sprintf("%s[CD5S]: F:implement fixture behavior | R:code:generated/%04d.go | A:- | S:Keep the fixture deterministic",
				filepath.Base(path), (index+1)%260)
		}
		applied := applyVolumeBatch(t, session, arguments)
		if applied.Status == autoStatusStopped || applied.CodePlan != nil {
			t.Fatalf("第 %d 批被关系环卡住: %#v", round, applied)
		}
		total += applied.Applied
		if applied.Aligned {
			break
		}
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeCode].ObjectCount != 261 {
		t.Fatalf("大环仓库未能建成索引: applied=%d count=%d err=%v",
			total, set.Volumes[cognition.ScopeCode].ObjectCount, err)
	}
}

// setTeamCodeBatchEntries sets the fixture's team batch size to the given value. The large-batch fixtures specifically exercise
// multi-batch rolling, recovery, and alternative-plan semantics at the wire ceiling (EntriesBatchMaxItems), while the machine default
// batch has been lowered to 20 for the host window, so these fixtures pull the batch up to the ceiling explicitly; the default itself is pinned by the transport test.
// The transport budget is the operative bound of a batch, so a fixture that wants the wire ceiling per
// batch raises the budget to its maximum as well; the count alone would still
// be cut at the default 24 KiB.
func setTeamCodeBatchEntries(t *testing.T, root string, entries int) {
	t.Helper()
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetCodeCognitionBatchEntries(entries); err != nil {
		t.Fatal(err)
	}
	if entries > machinecontract.CodeCognitionBatchEntriesDefault {
		if err := cfg.SetMaintainTransportBudgetBytes(machinecontract.MaintainTransportBudgetBytesMax); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
}

func buildLargeCodeCandidateRepo(t *testing.T, count int) string {
	t.Helper()
	root := buildVolumeRepo(t, true, false)
	setTeamCodeBatchEntries(t, root, machinecontract.EntriesBatchMaxItems)
	for index := 0; index < count; index++ {
		path := filepath.Join(root, "generated", fmt.Sprintf("%04d.go", index))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(fmt.Sprintf("package generated\n\nconst Value%d = %d\n", index, index)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func maintainVolumeBatch(t *testing.T, session *mcp.ClientSession) volumeMaintainResult {
	t.Helper()
	text := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	var result volumeMaintainResult
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

// wireCodePlan rebuilds the issued batch from a Maintain response: the wire
// plan carries identities and counts only, and the candidates arrive once at
// the top level, so tests that drive a submission from "the plan" read them
// from there.
func wireCodePlan(maintain volumeMaintainResult) *codebatch.Plan {
	if maintain.CodePlan == nil {
		return nil
	}
	plan := *maintain.CodePlan
	plan.Candidates = nil
	for _, candidate := range maintain.Candidates {
		if candidate.Domain != cognition.ScopeCode {
			continue
		}
		plan.Candidates = append(plan.Candidates, codebatch.Candidate{Target: codebatch.Target{CandidateID: candidate.CandidateID,
			ObjectRef: candidate.ObjectRef, Path: candidate.Path, Change: candidate.Change,
			SourceSHA256: candidate.SourceSHA256, ExistingEntry: candidate.ExistingEntry}})
	}
	return &plan
}

func codeBatchArguments(plan *codebatch.Plan) map[string]any {
	entries := make([]map[string]any, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		entries = append(entries, map[string]any{"path": candidate.Path, "source_sha256": candidate.SourceSHA256,
			"candidate_id": candidate.CandidateID, "new_entry": filepath.Base(candidate.Path) +
				"[CD5S]: F:implement fixture behavior | R:- | A:- | S:Keep the fixture deterministic"})
	}
	return map[string]any{"code_batch_id": plan.BatchID, "entries": entries}
}

func applyVolumeBatch(t *testing.T, session *mcp.ClientSession, arguments map[string]any) autoResult {
	t.Helper()
	text := callVolumeTool(t, session, "aoci_update_entry", arguments)
	var result autoResult
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("decode update result: %v\n%s", err, text)
	}
	return result
}

func atomicCodeBatchItems(plan *codebatch.Plan) []AtomicUpdateItem {
	result := make([]AtomicUpdateItem, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		result = append(result, AtomicUpdateItem{Path: candidate.Path, SourceSHA256: candidate.SourceSHA256,
			CandidateID: candidate.CandidateID, BatchID: plan.BatchID, NewEntry: filepath.Base(candidate.Path) +
				"[CD5S]: F:implement fixture behavior | R:- | A:- | S:Keep the fixture deterministic"})
	}
	return result
}

package mcptools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
)

func setupV1StructuralRepairRepo(t *testing.T, badMainEntry string) string {
	t.Helper()
	root := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Locale = "en-US"
	cfg.IndexPath = "aoci.txt"
	cfg.CodeCognitionBatchEntries = 1
	cfg.CodeCognitionParallelBatches = 1
	scope := cfg.EffectiveManagedScope()
	cfg.ManagedScope = &scope
	v1 := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
	cfg.CognitionBudget = &v1
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a_other.go", "package main\nfunc helper() {}\n")
	write("main.go", "package main\nfunc main() { helper() }\n")
	write("aoci.txt", cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: v1-repair-test\n"+
		"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=-\n"+
		"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta\n")
	write("aoci.meta.txt", cognition.MetaVolumeMarker+"\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n"+
		"#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n"+
		"#Object-Kinds: code=file database=table\n#S quota: C9-8≤600 C7-4≤200 C3-1≤50\n"+
		"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"+
		"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n")
	write("aoci.code.txt", cognition.CodeVolumeMarker+"\n\n===/<repository>/===\n"+
		"a_other.go[CD5T]: F:helper function | R:- | A:helper | S:-\n"+
		badMainEntry+"\n")
	msState, err := managedstate.Load(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := managedscope.Snapshot(root, msState.Evaluation, managedscope.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bl := baseline.NewBaseline(snap)
	budgetID, err := cognitionbudget.Identity(v1)
	if err != nil {
		t.Fatal(err)
	}
	bl.ManagedScope = &baseline.ManagedScopeState{
		Version:                machinecontract.ManagedScopeBaselineV1,
		PolicyIdentity:         msState.DesiredPolicyIdentity,
		ObserveChangePolicy:    scope.ObserveChangePolicy,
		BudgetPolicyIdentity:   budgetID,
		BudgetPolicy:           &v1,
		ApplyAuthorizationMode: machinecontract.ApplyAuthorizationAuto,
	}
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestV1StructuralFRASViolationBlocksTerminalProofAndRepairsViaMaintain(t *testing.T) {
	cases := []struct {
		name      string
		badEntry  string
		wantCode  string
		goodEntry string
	}{
		{
			name:      "F_200",
			badEntry:  "main.go[CD5T]: F:" + strings.Repeat("f", 200) + " | R:- | A:main | S:-",
			wantCode:  machinecontract.FindingCodeFRASFTooLong,
			goodEntry: "main.go[CD5T]: F:runs main entrypoint | R:code:a_other.go | A:main | S:-",
		},
		{
			name:      "R_400_ascii",
			badEntry:  "main.go[CD9T]: F:runs main entrypoint | R:" + strings.Repeat("r", 400) + " | A:main | S:-",
			wantCode:  machinecontract.FindingCodeFRASRTooLong,
			goodEntry: "main.go[CD9T]: F:runs main entrypoint | R:code:a_other.go | A:main | S:-",
		},
		{
			name:      "C3_S_60",
			badEntry:  "main.go[CD3T]: F:runs main entrypoint | R:- | A:main | S:" + strings.Repeat("s", 60),
			wantCode:  machinecontract.FindingCodeFRASSTooLong,
			goodEntry: "main.go[CD3T]: F:runs main entrypoint | R:- | A:main | S:keep entrypoint minimal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := setupV1StructuralRepairRepo(t, tc.badEntry)
			client := connectMCPClient(t, root)

			// 1. Overview check_only sees governance_aligned=false.
			chkRaw := callVolumeTool(t, client, "aoci_overview", map[string]any{"check_only": true})
			var chk struct {
				Assessment struct {
					Semantic struct {
						GovernanceAligned      bool `json:"governance_aligned"`
						GovernanceBlockerCount int  `json:"governance_blocker_count"`
					} `json:"semantic"`
				} `json:"assessment"`
			}
			if err := json.Unmarshal([]byte(chkRaw), &chk); err != nil {
				t.Fatalf("unmarshal check_only: %v\n%s", err, chkRaw)
			}
			if chk.Assessment.Semantic.GovernanceAligned || chk.Assessment.Semantic.GovernanceBlockerCount == 0 {
				t.Fatalf("overview check_only must report unaligned with blocker, got %+v", chk.Assessment.Semantic)
			}

			// 2. Updating an unrelated file (a_other.go) while main.go still violates FRAS limits
			//    MUST NOT sign aligned or aligned terminal_proof.
			if err := os.WriteFile(filepath.Join(root, "a_other.go"), []byte("package main\nfunc helper() { _ = 1 }\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			m1Raw := callVolumeTool(t, client, "aoci_maintain", map[string]any{})
			var m1 struct {
				Status     string `json:"status"`
				Aligned    bool   `json:"aligned"`
				Candidates []struct {
					Path         string `json:"path"`
					SourceSHA256 string `json:"source_sha256"`
					CandidateID  string `json:"candidate_id"`
				} `json:"candidates"`
				CodePlan *struct {
					BatchID string `json:"batch_id"`
				} `json:"code_plan"`
			}
			if err := json.Unmarshal([]byte(m1Raw), &m1); err != nil {
				t.Fatalf("unmarshal maintain 1: %v\n%s", err, m1Raw)
			}
			if m1.Aligned || len(m1.Candidates) != 1 || m1.Candidates[0].Path != "a_other.go" || m1.CodePlan == nil {
				t.Fatalf("expected batch 1 to target stale a_other.go, got %s", m1Raw)
			}
			apply1Raw := callVolumeTool(t, client, "aoci_update_entry", map[string]any{
				"code_batch_id": m1.CodePlan.BatchID,
				"entries": []map[string]any{{
					"path":          "a_other.go",
					"new_entry":     "a_other.go[CD5T]: F:updated helper function | R:- | A:helper | S:-",
					"source_sha256": m1.Candidates[0].SourceSHA256,
					"candidate_id":  m1.Candidates[0].CandidateID,
				}},
			})
			var apply1 struct {
				Status        string         `json:"status"`
				Aligned       bool           `json:"aligned"`
				Remaining     int            `json:"remaining"`
				TerminalProof *TerminalProof `json:"terminal_proof"`
			}
			if err := json.Unmarshal([]byte(apply1Raw), &apply1); err != nil {
				t.Fatalf("unmarshal apply 1: %v\n%s", err, apply1Raw)
			}
			if apply1.Aligned || apply1.Remaining == 0 || (apply1.TerminalProof != nil && apply1.TerminalProof.Aligned) {
				t.Fatalf("updating unrelated file must NEVER sign aligned while main.go violates %s: %s", tc.wantCode, apply1Raw)
			}

			// 3. Next Maintain issues main.go as an authoring repair candidate with the exact fras_*_too_long finding.
			m2Raw := callVolumeTool(t, client, "aoci_maintain", map[string]any{})
			var m2 struct {
				Status     string `json:"status"`
				Result     string `json:"result"`
				Aligned    bool   `json:"aligned"`
				Candidates []struct {
					Path         string `json:"path"`
					SourceSHA256 string `json:"source_sha256"`
					CandidateID  string `json:"candidate_id"`
				} `json:"candidates"`
				CodePlan *struct {
					BatchID string `json:"batch_id"`
				} `json:"code_plan"`
				Governance struct {
					Findings []struct {
						Code   string `json:"code"`
						Target string `json:"target"`
					} `json:"findings"`
				} `json:"governance"`
			}
			if err := json.Unmarshal([]byte(m2Raw), &m2); err != nil {
				t.Fatalf("unmarshal maintain 2: %v\n%s", err, m2Raw)
			}
			if m2.Aligned || m2.Status != autoStatusRepairRequired || m2.Result != "authoring_required" ||
				len(m2.Candidates) != 1 || m2.Candidates[0].Path != "main.go" || m2.CodePlan == nil {
				t.Fatalf("expected Maintain to issue main.go repair candidate, got %s", m2Raw)
			}
			foundFinding := false
			for _, f := range m2.Governance.Findings {
				if f.Code == tc.wantCode && f.Target == "code:main.go" {
					foundFinding = true
				}
			}
			if !foundFinding {
				t.Fatalf("expected governance finding %s for code:main.go, got %+v", tc.wantCode, m2.Governance.Findings)
			}

			// 3b. Re-submitting the oversized entry is still rejected with repair_required and zero writes.
			rejectRaw := callVolumeTool(t, client, "aoci_update_entry", map[string]any{
				"code_batch_id": m2.CodePlan.BatchID,
				"entries": []map[string]any{{
					"path":          "main.go",
					"new_entry":     tc.badEntry,
					"source_sha256": m2.Candidates[0].SourceSHA256,
					"candidate_id":  m2.Candidates[0].CandidateID,
				}},
			})
			var rejected struct {
				Status              string `json:"status"`
				FormalWritesStarted bool   `json:"formal_writes_started"`
			}
			if err := json.Unmarshal([]byte(rejectRaw), &rejected); err != nil {
				t.Fatalf("unmarshal reject: %v\n%s", err, rejectRaw)
			}
			if rejected.Status != autoStatusRepairRequired || rejected.FormalWritesStarted {
				t.Fatalf("expected repair_required zero-write rejection for still-oversized entry, got %s", rejectRaw)
			}

			// 4. Re-authoring main.go within v1 limits closes the violation and signs aligned terminal_proof.
			apply2Raw := callVolumeTool(t, client, "aoci_update_entry", map[string]any{
				"code_batch_id": m2.CodePlan.BatchID,
				"entries": []map[string]any{{
					"path":          "main.go",
					"new_entry":     tc.goodEntry,
					"source_sha256": m2.Candidates[0].SourceSHA256,
					"candidate_id":  m2.Candidates[0].CandidateID,
				}},
			})
			var apply2 struct {
				Status        string         `json:"status"`
				Aligned       bool           `json:"aligned"`
				Remaining     int            `json:"remaining"`
				TerminalProof *TerminalProof `json:"terminal_proof"`
			}
			if err := json.Unmarshal([]byte(apply2Raw), &apply2); err != nil {
				t.Fatalf("unmarshal apply 2: %v\n%s", err, apply2Raw)
			}
			if apply2.Status != autoStatusApplied || !apply2.Aligned || apply2.Remaining != 0 ||
				apply2.TerminalProof == nil || !apply2.TerminalProof.Aligned || !apply2.TerminalProof.CheckPassed || !apply2.TerminalProof.GuideComplete {
				t.Fatalf("repair apply did not reach aligned terminal_proof: %s", apply2Raw)
			}
		})
	}
}

func TestV1StructuralFRASRepairPreservesReviewClosure(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		badEntry string
	}{
		{
			name:     "F_200_enforce",
			mode:     machinecontract.BudgetModeEnforce,
			badEntry: "main.go[CD5T]: F:" + strings.Repeat("f", 200) + " | R:code:a_other.go | A:main | S:-",
		},
		{
			name:     "R_400_enforce",
			mode:     machinecontract.BudgetModeEnforce,
			badEntry: "main.go[CD9T]: F:runs main entrypoint | R:code:a_other.go," + strings.Repeat("r", 390) + " | A:main | S:-",
		},
		{
			name:     "C3_S_60_enforce",
			mode:     machinecontract.BudgetModeEnforce,
			badEntry: "main.go[CD3T]: F:runs main entrypoint | R:code:a_other.go | A:main | S:" + strings.Repeat("s", 60),
		},
		{
			name:     "F_200_observe",
			mode:     machinecontract.BudgetModeObserve,
			badEntry: "main.go[CD5T]: F:" + strings.Repeat("f", 200) + " | R:code:a_other.go | A:main | S:-",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := setupV1StructuralRepairRepo(t, tc.badEntry)
			// Add mutual R relation on a_other.go -> main.go and re-sync config/baseline.
			codePath := filepath.Join(root, "aoci.code.txt")
			codeText := cognition.CodeVolumeMarker + "\n\n===/<repository>/===\n" +
				"a_other.go[CD5T]: F:helper function | R:code:main.go | A:helper | S:-\n" +
				tc.badEntry + "\n"
			if err := os.WriteFile(codePath, []byte(codeText), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			v1 := cognitionbudget.DefaultV1Policy(tc.mode)
			cfg.CognitionBudget = &v1
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			msState, err := managedstate.Load(root, cfg)
			if err != nil {
				t.Fatal(err)
			}
			snap, err := managedscope.Snapshot(root, msState.Evaluation, managedscope.SnapshotOptions{})
			if err != nil {
				t.Fatal(err)
			}
			bl := baseline.NewBaseline(snap)
			budgetID, err := cognitionbudget.Identity(v1)
			if err != nil {
				t.Fatal(err)
			}
			scope := cfg.EffectiveManagedScope()
			bl.ManagedScope = &baseline.ManagedScopeState{
				Version:                machinecontract.ManagedScopeBaselineV1,
				PolicyIdentity:         msState.DesiredPolicyIdentity,
				ObserveChangePolicy:    scope.ObserveChangePolicy,
				BudgetPolicyIdentity:   budgetID,
				BudgetPolicy:           &v1,
				ApplyAuthorizationMode: machinecontract.ApplyAuthorizationAuto,
			}
			if err := baseline.Save(root, bl); err != nil {
				t.Fatal(err)
			}

			client := connectMCPClient(t, root)
			raw := callVolumeTool(t, client, "aoci_maintain", map[string]any{})
			var maintain volumeMaintainResult
			if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
				t.Fatalf("unmarshal maintain: %v\n%s", err, raw)
			}
			if maintain.Status != autoStatusRepairRequired || len(maintain.Candidates) != 1 || maintain.Candidates[0].Path != "main.go" {
				t.Fatalf("expected structural repair batch for main.go: %s", raw)
			}
			if strings.Join(maintain.Sets.Write, ",") != "code:main.go" {
				t.Fatalf("sets.write = %v, want [code:main.go]", maintain.Sets.Write)
			}
			if strings.Join(maintain.Sets.Review, ",") != "code:a_other.go,code:main.go" {
				t.Fatalf("sets.review = %v, want [code:a_other.go code:main.go] (review closure lost)", maintain.Sets.Review)
			}
		})
	}
}

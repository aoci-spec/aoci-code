package mcptools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/testkit"
)

// One repair_required response names every candidate the model has to fix.
// Until v0.1.0-rc15 validation returned at the first failing candidate, so a
// batch with three bad Entries cost three round trips.
func TestBatchValidationReportsEveryRepairableCandidateInOneResponse(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		path := filepath.Join(root, "pkg", name+".go")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("package pkg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	buildVolumeRepoAt(t, root, true, false, "")
	plan := maintainVolumeResult(t, root)
	if heldCandidatePaths(plan) != "pkg/a.go,pkg/b.go,pkg/c.go" || plan.CodePlan == nil {
		t.Fatalf("unexpected batch: %s", heldCandidatePaths(plan))
	}
	entries := make([]map[string]any, 0, 3)
	for _, candidate := range plan.Candidates {
		tag := "CD5T"
		if candidate.Path != "pkg/b.go" {
			tag = "ZZ"
		}
		entries = append(entries, map[string]any{"path": candidate.Path, "source_sha256": candidate.SourceSHA256,
			"candidate_id": candidate.CandidateID,
			"new_entry":    filepath.Base(candidate.Path) + "[" + tag + "]: F:Provides a fixture unit | R:- | A:- | S:-"})
	}
	output := callVolumeTool(t, connectMCPClient(t, root), "aoci_update_entry", map[string]any{
		"code_batch_id": plan.CodePlan.BatchID, "entries": entries})
	var result struct {
		Status     string   `json:"status"`
		RetryScope []string `json:"retry_scope"`
		Findings   []struct {
			CandidateIndex int `json:"candidate_index"`
		} `json:"findings"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("%v:\n%s", err, output)
	}
	indices := map[int]bool{}
	for _, finding := range result.Findings {
		indices[finding.CandidateIndex] = true
	}
	if result.Status != autoStatusRepairRequired || !indices[1] || !indices[3] || indices[2] ||
		!strings.Contains(strings.Join(result.RetryScope, ","), "code:pkg/a.go") ||
		!strings.Contains(strings.Join(result.RetryScope, ","), "code:pkg/c.go") {
		t.Fatalf("every failed candidate must be reported at once: status=%s indices=%v retry=%v\n%s",
			result.Status, indices, result.RetryScope, output)
	}
}

// A Maintain receipt names the Volumes it stands for, paths included, the way
// an Overview receipt does: a Host that must know where the Code Volume lives
// had only identities to go on and parsed the Root manifest itself (#168).
func TestMaintainReceiptNamesItsVolumes(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	plan := maintainVolumeResult(t, root)
	paths := map[string]string{}
	for _, volume := range plan.Receipt.DeliveredVolumes {
		paths[volume.Kind] = volume.Path
	}
	if paths["code"] != "aoci.code.txt" || paths["meta"] != "aoci.meta.txt" || paths["root"] != "" {
		t.Fatalf("Maintain receipt must name its Volumes with paths: %#v", plan.Receipt.DeliveredVolumes)
	}
}

func TestCognitionProbeAnswerInstructionsIncludeJSONTemplate(t *testing.T) {
	probe := buildCognitionProbe(
		strings.Repeat("a", 64),
		1,
		[]overviewChallengeTarget{
			{ObjectIdentity: "code:a.go", Tag: "CD5T", CoreF: "Provides A"},
			{ObjectIdentity: "code:b.go", Tag: "CD5T", CoreF: "Provides B"},
		},
	)
	if probe == nil {
		t.Fatal("expected non-nil probe")
	}
	for _, token := range []string{
		"probe_answers",
		cognitionProbeV1,
		`"digest"`,
		`"answers"`,
		`"ordinal"`,
		`"object_identity"`,
		`"tag"`,
		`"core_f"`,
	} {
		if !strings.Contains(probe.AnswerInstructions, token) {
			t.Fatalf("probe answer_instructions missing %q: %s", token, probe.AnswerInstructions)
		}
	}
}

func TestCodeEntryDirectoryPrefixFilenameRepairGuidance(t *testing.T) {
	for _, tc := range []struct {
		locale       string
		wantCauseSub string
		wantActSub   string
	}{
		{locale: "en-US", wantCauseSub: `bare filename "index.tsx"`, wantActSub: `bare filename "index.tsx"`},
		{locale: "zh-CN", wantCauseSub: `纯文件名 "index.tsx"`, wantActSub: `纯文件名 "index.tsx"`},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			testkit.PinLocale(t, tc.locale)
			root := t.TempDir()
			target := filepath.Join(root, "packages", "ui", "Stats", "index.tsx")
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("export const Stats = () => null;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			buildVolumeRepoAt(t, root, true, false, "")
			if tc.locale != "zh-CN" {
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Locale = tc.locale
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				rootPath := filepath.Join(root, "aoci.txt")
				raw, err := os.ReadFile(rootPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(rootPath, []byte(strings.Replace(string(raw), "#Locale: zh-CN", "#Locale: "+tc.locale, 1)), 0o644); err != nil {
					t.Fatal(err)
				}
				bl, _, err := baseline.Load(root)
				if err != nil {
					t.Fatal(err)
				}
				fp, err := baseline.HashFile(rootPath)
				if err != nil {
					t.Fatal(err)
				}
				bl.Files["aoci.txt"] = fp
				if err := baseline.Save(root, bl); err != nil {
					t.Fatal(err)
				}
			}
			plan := maintainVolumeResult(t, root)
			if plan.CodePlan == nil || len(plan.Candidates) != 1 {
				t.Fatalf("unexpected plan: %#v", plan)
			}
			cand := plan.Candidates[0]
			output := callVolumeTool(t, connectMCPClient(t, root), "aoci_update_entry", map[string]any{
				"code_batch_id": plan.CodePlan.BatchID,
				"entries": []map[string]any{{
					"path":          cand.Path,
					"source_sha256": cand.SourceSHA256,
					"candidate_id":  cand.CandidateID,
					"new_entry":     "Stats/index.tsx[EU5T]: F:Renders stats widget | R:- | A:Stats | S:-",
				}},
			})
			var result struct {
				Status   string `json:"status"`
				Findings []struct {
					RuleCode         string `json:"rule_code"`
					Field            string `json:"field"`
					Expected         string `json:"expected"`
					Actual           string `json:"actual"`
					Cause            string `json:"cause"`
					SafeRepairAction string `json:"safe_repair_action"`
				} `json:"findings"`
			}
			if err := json.Unmarshal([]byte(output), &result); err != nil {
				t.Fatalf("%v:\n%s", err, output)
			}
			if result.Status != autoStatusRepairRequired || len(result.Findings) != 1 {
				t.Fatalf("expected 1 repair finding, got status=%s findings=%#v\n%s", result.Status, result.Findings, output)
			}
			f := result.Findings[0]
			if f.RuleCode != "impact_object_identity_invalid" || f.Field != "canonical_object_identity" {
				t.Fatalf("unexpected rule/field: %#v", f)
			}
			if f.Expected != "entry_filename=index.tsx" || f.Actual != "entry_filename=Stats/index.tsx" {
				t.Fatalf("unexpected expected/actual: %#v", f)
			}
			if !strings.Contains(f.Cause, tc.wantCauseSub) || !strings.Contains(f.Cause, "Stats/index.tsx") {
				t.Fatalf("cause did not explain bare filename clearly: %q", f.Cause)
			}
			if !strings.Contains(f.SafeRepairAction, tc.wantActSub) {
				t.Fatalf("safe_repair_action did not explain bare filename clearly: %q", f.SafeRepairAction)
			}
		})
	}
}

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitionplan"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func runCLITestCommand(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	stdout, stderr, code := runCLI(t, dir, args...)
	return code, stdout, stderr
}

func TestCLICognitionPlanBootstrapValidateRespectsWideV2Budget(t *testing.T) {
	root := t.TempDir()
	for _, gitArgs := range [][]string{{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		cmd := exec.Command("git", gitArgs...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", gitArgs, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, out, errOut := runCLITestCommand(t, root, "init", "--locale", "en-US"); rc != ExitOK {
		t.Fatalf("init failed: rc=%d out=%s err=%s", rc, out, errOut)
	}
	// Keep only main.go + formal assets so main.go is the single Code source.
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case ".git", ".aoci", "aoci.txt", "aoci.meta.txt", "aoci.code.txt", "main.go":
			continue
		}
		_ = os.RemoveAll(filepath.Join(root, e.Name()))
	}
	policy := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
	for i := range policy.Fields.S {
		if policy.Fields.S[i].MinC == 1 && policy.Fields.S[i].MaxC == 3 {
			policy.Fields.S[i].MaxRunes = 100
			policy.Fields.S[i].MaxBytes = 200
		}
	}
	policyBytes, err := json.MarshalIndent(policy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	policyFile := filepath.Join(root, "wide-v2.json")
	if err := os.WriteFile(policyFile, policyBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, out, errOut := runCLITestCommand(t, root, "scope", "budget", "set", "--policy-file", policyFile); rc != ExitOK {
		t.Fatalf("scope budget set failed: rc=%d out=%s err=%s", rc, out, errOut)
	}
	_ = os.Remove(policyFile)
	addCmd := exec.Command("git", "add", ".")
	addCmd.Dir = root
	if out, err := addCmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if rc, out, errOut := runCLITestCommand(t, root, "scan"); rc != ExitOK {
		t.Fatalf("scan failed: rc=%d out=%s err=%s", rc, out, errOut)
	}
	// Remove formal assets to run clean CLI cognition plan bootstrap under active wide v2 policy.
	for _, fn := range []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt"} {
		_ = os.Remove(filepath.Join(root, fn))
	}

	rc, planJSON, errOut := runCLITestCommand(t, root, "cognition", "plan", "bootstrap", "--kind", "code", "--locale", "en-US", "--json")
	if rc != ExitOK {
		t.Fatalf("cognition plan bootstrap failed: rc=%d out=%s err=%s", rc, planJSON, errOut)
	}
	var plan cognitionplan.Plan
	if err := json.Unmarshal([]byte(planJSON), &plan); err != nil {
		t.Fatalf("unmarshal plan: %v\n%s", err, planJSON)
	}
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, []byte(planJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	buildCandidateFile := func(sLen int) string {
		cand := &cognitionplan.LayoutCandidate{
			Version: machinecontract.CognitionLayoutCandidateV1,
			PlanID:  plan.PlanID,
			Assets: []cognitionplan.CandidateAsset{
				{
					AssetID: "root", Path: "aoci.txt",
					Content: cognition.RootManifestMarker + "\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: wide-v2-cli\n#Global-Invariants: keep bootstrap deterministic\n" +
						"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=- state=enabled\n" +
						"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta state=enabled\n",
				},
				{
					AssetID: "meta", Path: "aoci.meta.txt",
					Content: cognition.MetaVolumeMarker + "\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n#Object-Kinds: code=file database=table\n" +
						"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n" +
						"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n",
				},
				{
					AssetID: "code", Path: "aoci.code.txt",
					Content: cognition.CodeVolumeMarker + "\n\n===/<repository>/===\nmain.go[CD3T]: F:main entry | R:- | A:main | S:" + strings.Repeat("s", sLen) + "\n",
				},
			},
			MappingResolutions: []cognitionplan.MappingResolution{},
		}
		cand.SemanticAuthoringProvenance = &cognitionplan.SemanticAuthoringProvenance{
			Version:               machinecontract.SemanticAuthoringProvenanceV1,
			Origin:                machinecontract.SemanticAuthoringOriginHostModel,
			AuthoringRunID:        "cli-wide-v2-check",
			PlanID:                plan.PlanID,
			EvidenceBindingSHA256: cognitionplan.SemanticAuthoringEvidenceBindingSHA256(&plan),
		}
		cand.SemanticAuthoringProvenance.CandidatePayloadSHA256 = cognitionplan.CandidatePayloadSHA256(cand)
		data, err := json.MarshalIndent(cand, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "candidate.json")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// S=60 under C3 S<=100 v2 policy -> preview_ready, rc=0, risks=[].
	rc60, out60, err60 := runCLITestCommand(t, root, "cognition", "plan", "validate", "--plan-file", planFile, "--candidate-file", buildCandidateFile(60), "--json")
	if rc60 != ExitOK {
		t.Fatalf("expected rc=0 preview_ready for S=60 under wide v2, got rc=%d out=%s err=%s", rc60, out60, err60)
	}
	var pv60 cognitionplan.Preview
	if err := json.Unmarshal([]byte(out60), &pv60); err != nil {
		t.Fatalf("unmarshal preview 60: %v\n%s", err, out60)
	}
	if pv60.Status != machinecontract.CognitionPlannerPreviewReady || len(pv60.Risks) != 0 {
		t.Fatalf("expected preview_ready with empty risks, got status=%s risks=%+v", pv60.Status, pv60.Risks)
	}

	// S=101 under C3 S<=100 v2 policy -> rejected.
	rc101, out101, _ := runCLITestCommand(t, root, "cognition", "plan", "validate", "--plan-file", planFile, "--candidate-file", buildCandidateFile(101), "--json")
	if rc101 == ExitOK {
		t.Fatalf("expected non-zero rejection for S=101 under wide v2, got rc=0 out=%s", out101)
	}
}

func TestCLIV1StructuralFRASFindingsRejectVerifyCheckAndGuide(t *testing.T) {
	cases := []struct {
		name     string
		entry    string
		wantCode string
	}{
		{"F_200", "main.go[CD5T]: F:" + strings.Repeat("f", 200) + " | R:- | A:- | S:-", machinecontract.FindingCodeFRASFTooLong},
		{"R_400_ascii", "main.go[CD9T]: F:main entry | R:" + strings.Repeat("r", 400) + " | A:- | S:-", machinecontract.FindingCodeFRASRTooLong},
		{"C3_S_60", "main.go[CD3T]: F:main entry | R:- | A:- | S:" + strings.Repeat("s", 60), machinecontract.FindingCodeFRASSTooLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, gitArgs := range [][]string{{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
				cmd := exec.Command("git", gitArgs...)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", gitArgs, err, out)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultConfig()
			cfg.Locale = "en-US"
			cfg.IndexPath = "aoci.txt"
			scope := cfg.EffectiveManagedScope()
			cfg.ManagedScope = &scope
			v1 := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
			cfg.CognitionBudget = &v1
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: cli-v1-check\n"+
				"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=-\n"+
				"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "aoci.meta.txt"), []byte(cognition.MetaVolumeMarker+"\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n"+
				"#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n#Object-Kinds: code=file database=table\n"+
				"#S quota: C9-8≤600 C7-4≤200 C3-1≤50\n"+
				"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"+
				"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "aoci.code.txt"), []byte(cognition.CodeVolumeMarker+"\n\n===/<repository>/===\n"+tc.entry+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			addCmd := exec.Command("git", "add", ".")
			addCmd.Dir = root
			if out, err := addCmd.CombinedOutput(); err != nil {
				t.Fatalf("git add: %v\n%s", err, out)
			}

			// scan binds baseline but must still report 1 target needing authoring (not 0).
			rcScan, outScan, errScan := runCLITestCommand(t, root, "scan", "--json")
			if rcScan != ExitOK {
				t.Fatalf("scan failed: rc=%d out=%s err=%s", rcScan, outScan, errScan)
			}
			var scanRes struct {
				AuthoringEstimate struct {
					Targets int `json:"targets"`
				} `json:"authoring_estimate"`
			}
			if err := json.Unmarshal([]byte(outScan), &scanRes); err != nil {
				t.Fatalf("unmarshal scan: %v\n%s", err, outScan)
			}
			if scanRes.AuthoringEstimate.Targets != 1 {
				t.Fatalf("scan must not treat oversized v1 entry as already authored, got targets=%d", scanRes.AuthoringEstimate.Targets)
			}

			// verify fails with ExitDrift and reports fras_*_too_long.
			rcVerify, outVerify, _ := runCLITestCommand(t, root, "verify", "--json")
			if rcVerify == ExitOK || !strings.Contains(outVerify, tc.wantCode) || !strings.Contains(outVerify, `"governance_aligned": false`) {
				t.Fatalf("verify must fail with %s and governance_aligned=false: rc=%d out=%s", tc.wantCode, rcVerify, outVerify)
			}

			// check fails with ExitDrift and reports fras_*_too_long.
			rcCheck, outCheck, _ := runCLITestCommand(t, root, "check", "--json")
			if rcCheck == ExitOK || !strings.Contains(outCheck, tc.wantCode) || !strings.Contains(outCheck, `"ok": false`) {
				t.Fatalf("check must fail with %s and ok=false: rc=%d out=%s", tc.wantCode, rcCheck, outCheck)
			}

			// guide reports complete=false and authoring_required.
			rcGuide, outGuide, _ := runCLITestCommand(t, root, "index", "agent", "guide", "--agent", "codex", "--json")
			if rcGuide != ExitOK || !strings.Contains(outGuide, `"complete": false`) || !strings.Contains(outGuide, `"stage": "authoring_required"`) {
				t.Fatalf("guide must report complete=false authoring_required: rc=%d out=%s", rcGuide, outGuide)
			}
		})
	}
}

package volumegovernance

import (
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

func buildStructuralFRASFixture(t *testing.T, policy cognitionbudget.Policy, metaExtra string, entryLine string) (string, *config.Config, *cognition.Set) {
	t.Helper()
	root := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Locale = "en-US"
	cfg.IndexPath = "aoci.txt"
	scope := cfg.EffectiveManagedScope()
	cfg.ManagedScope = &scope
	cloned := cognitionbudget.Clone(policy)
	cfg.CognitionBudget = &cloned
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
	write("main.go", "package main\nfunc main() {}\n")
	write("aoci.txt", cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: structural-fras-test\n"+
		"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=-\n"+
		"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta\n")
	meta := cognition.MetaVolumeMarker + "\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n" +
		"#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n" +
		"#Object-Kinds: code=file database=table\n" + metaExtra +
		"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n" +
		"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"
	write("aoci.meta.txt", meta)
	write("aoci.code.txt", cognition.CodeVolumeMarker+"\n\n===/<repository>/===\n"+entryLine+"\n")

	msState, err := managedstate.Load(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := managedscope.Snapshot(root, msState.Evaluation, managedscope.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	bl := baseline.NewBaseline(snap)
	budgetID, err := cognitionbudget.Identity(policy)
	if err != nil {
		t.Fatal(err)
	}
	bl.ManagedScope = &baseline.ManagedScopeState{
		Version:                machinecontract.ManagedScopeBaselineV1,
		PolicyIdentity:         msState.DesiredPolicyIdentity,
		ObserveChangePolicy:    scope.ObserveChangePolicy,
		BudgetPolicyIdentity:   budgetID,
		BudgetPolicy:           &cloned,
		ApplyAuthorizationMode: machinecontract.ApplyAuthorizationAuto,
	}
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatalf("cognition.Load should keep oversized entry readable: %v", err)
	}
	return root, cfg, set
}

func TestV1StructuralFRASLimitsReportedInGovernance(t *testing.T) {
	v1MetaQuota := "#S quota: C9-8≤600 C7-4≤200 C3-1≤50\n"
	cases := []struct {
		name     string
		mode     string
		entry    string
		wantCode string
	}{
		{
			name:     "v1_enforce_F200",
			mode:     machinecontract.BudgetModeEnforce,
			entry:    "main.go[CD5T]: F:" + strings.Repeat("f", 200) + " | R:- | A:- | S:-",
			wantCode: machinecontract.FindingCodeFRASFTooLong,
		},
		{
			name:     "v1_enforce_R400_ascii",
			mode:     machinecontract.BudgetModeEnforce,
			entry:    "main.go[CD9T]: F:main entry | R:" + strings.Repeat("r", 400) + " | A:- | S:-",
			wantCode: machinecontract.FindingCodeFRASRTooLong,
		},
		{
			name:     "v1_enforce_C3_S60",
			mode:     machinecontract.BudgetModeEnforce,
			entry:    "main.go[CD3T]: F:main entry | R:- | A:- | S:" + strings.Repeat("s", 60),
			wantCode: machinecontract.FindingCodeFRASSTooLong,
		},
		{
			name:     "v1_observe_F200_still_blocks_alignment",
			mode:     machinecontract.BudgetModeObserve,
			entry:    "main.go[CD5T]: F:" + strings.Repeat("f", 200) + " | R:- | A:- | S:-",
			wantCode: machinecontract.FindingCodeFRASFTooLong,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := cognitionbudget.DefaultV1Policy(tc.mode)
			root, cfg, set := buildStructuralFRASFixture(t, policy, v1MetaQuota, tc.entry)
			facts, err := Assess(root, cfg, set)
			if err != nil {
				t.Fatalf("Assess: %v", err)
			}
			if facts.GovernanceAligned {
				t.Fatalf("expected GovernanceAligned=false for %s, got aligned=true findings=%+v", tc.name, facts.Findings)
			}
			if facts.Result != ResultAuthoringRequired {
				t.Fatalf("expected Result=%s so Maintain can issue repair candidate, got %s findings=%+v", ResultAuthoringRequired, facts.Result, facts.Findings)
			}
			if facts.CodeReadyForDatabaseBootstrap() {
				t.Fatalf("CodeReadyForDatabaseBootstrap must be false when structural FRAS finding is present")
			}
			found := false
			for _, f := range facts.Findings {
				if f.Code == tc.wantCode && f.Domain == cognition.ScopeCode && f.Target == "code:main.go" {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected finding %s on code:main.go, got %+v", tc.wantCode, facts.Findings)
			}
			work := CodeAuthoringWorkForFacts(set, facts)
			if len(work.Targets) != 1 || work.Targets[0] != "main.go" {
				t.Fatalf("expected CodeAuthoringWorkForFacts to schedule main.go repair, got %+v", work.Targets)
			}
		})
	}
}

func TestV1CustomMetaSQuotaRespectedByGovernance(t *testing.T) {
	policy := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
	wideMeta := "#S quota: C9-8≤800 C7-4≤200 C3-1≤50\n"

	rootOK, cfgOK, setOK := buildStructuralFRASFixture(t, policy, wideMeta, "main.go[CD9T]: F:main | R:- | A:- | S:"+strings.Repeat("s", 700))
	factsOK, err := Assess(rootOK, cfgOK, setOK)
	if err != nil {
		t.Fatal(err)
	}
	if !factsOK.GovernanceAligned {
		t.Fatalf("S=700 inside custom Meta C9-8<=800 must stay aligned, got findings=%+v", factsOK.Findings)
	}

	rootBad, cfgBad, setBad := buildStructuralFRASFixture(t, policy, wideMeta, "main.go[CD9T]: F:main | R:- | A:- | S:"+strings.Repeat("s", 801))
	factsBad, err := Assess(rootBad, cfgBad, setBad)
	if err != nil {
		t.Fatal(err)
	}
	if factsBad.GovernanceAligned {
		t.Fatalf("S=801 above custom Meta C9-8<=800 must not be aligned")
	}
	if len(AssessStructuralFRASFindings(cfgBad, setBad)) != 1 || AssessStructuralFRASFindings(cfgBad, setBad)[0].Code != machinecontract.FindingCodeFRASSTooLong {
		t.Fatalf("expected single fras_s_too_long finding, got %+v", AssessStructuralFRASFindings(cfgBad, setBad))
	}
}

func TestV2DoesNotDoubleCountStructuralFRASFindings(t *testing.T) {
	// v2 enforce reports via budget (cognition_budget_exceeded) without adding duplicate fras_*_too_long findings.
	v2Enforce := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
	rootE, cfgE, setE := buildStructuralFRASFixture(t, v2Enforce, "", "main.go[CD5T]: F:"+strings.Repeat("f", 200)+" | R:- | A:- | S:-")
	factsE, err := Assess(rootE, cfgE, setE)
	if err != nil {
		t.Fatal(err)
	}
	if factsE.GovernanceAligned {
		t.Fatalf("v2 enforce F=200 must not be aligned")
	}
	if got := AssessStructuralFRASFindings(cfgE, setE); len(got) != 0 {
		t.Fatalf("v2 enforce must not duplicate structural FRAS findings: %+v", got)
	}
	for _, f := range factsE.Findings {
		if IsStructuralFRASFinding(f.Code) {
			t.Fatalf("v2 enforce emitted duplicate structural finding: %+v", f)
		}
	}

	// v2 observe stays unblocked so cognition_optimization migration can proceed.
	v2Observe := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve)
	rootO, cfgO, setO := buildStructuralFRASFixture(t, v2Observe, "", "main.go[CD5T]: F:"+strings.Repeat("f", 200)+" | R:- | A:- | S:-")
	factsO, err := Assess(rootO, cfgO, setO)
	if err != nil {
		t.Fatal(err)
	}
	if !factsO.GovernanceAligned {
		t.Fatalf("v2 observe must stay aligned for cognition_optimization migration, got findings=%+v", factsO.Findings)
	}
	if len(factsO.Budget.Violations) == 0 {
		t.Fatalf("v2 observe should still report budget violations for optimization targeting")
	}
}

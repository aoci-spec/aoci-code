package cognitionplan

import (
	"sort"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
)

func TestValidateCandidateUsesEffectiveV2WideBudget(t *testing.T) {
	saveWideV2Config := func(t *testing.T, root string) {
		t.Helper()
		cfg := config.DefaultConfig()
		cfg.Locale = "en-US"
		cfg.IndexPath = "aoci.txt"
		policy := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
		for i := range policy.Fields.S {
			if policy.Fields.S[i].MinC == 1 && policy.Fields.S[i].MaxC == 3 {
				policy.Fields.S[i].MaxRunes = 100
				policy.Fields.S[i].MaxBytes = 200
			}
		}
		scope := cfg.EffectiveManagedScope()
		cfg.ManagedScope = &scope
		cfg.CognitionBudget = &policy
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
		budgetID, err := cognitionbudget.Identity(policy)
		if err != nil {
			t.Fatal(err)
		}
		bl := baseline.NewBaseline(snap)
		bl.ManagedScope = &baseline.ManagedScopeState{
			Version:                machinecontract.ManagedScopeBaselineV1,
			PolicyIdentity:         msState.DesiredPolicyIdentity,
			ObserveChangePolicy:    scope.ObserveChangePolicy,
			BudgetPolicyIdentity:   budgetID,
			BudgetPolicy:           &policy,
			ApplyAuthorizationMode: machinecontract.ApplyAuthorizationAuto,
		}
		if err := baseline.Save(root, bl); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("bootstrap_accepts_C3_S60_and_rejects_S101_under_wide_v2", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "main.go", "package main\nfunc main() {}\n")
		saveWideV2Config(t, root)

		plan, err := BootstrapPlan(Options{RepositoryRoot: root, Locale: "en-US", TargetKinds: []string{"code"}})
		if err != nil {
			t.Fatal(err)
		}
		// Ensure Meta omits #S quota: (new v2 default) and Code carries C3 S=60 (illegal under v1 default 50, legal under v2 C3<=100).
		buildCand := func(sLen int) *LayoutCandidate {
			cand := validCandidate(t, root, plan)
			for i := range cand.Assets {
				switch cand.Assets[i].AssetID {
				case "meta":
					lines := strings.Split(cand.Assets[i].Content, "\n")
					kept := make([]string, 0, len(lines))
					for _, l := range lines {
						if !strings.HasPrefix(l, "#S quota:") {
							kept = append(kept, l)
						}
					}
					cand.Assets[i].Content = strings.Join(kept, "\n")
				case "code":
					cand.Assets[i].Content = "#AOCI-CODE-VOLUME: 1\n\n===/<repository>/===\n" +
						"main.go[CD3S]: F:main entry | R:- | A:- | S:" + strings.Repeat("s", sLen) + "\n"
				}
			}
			attachTestHostModelProvenance(plan, cand)
			return cand
		}

		previewOK, err := ValidateCandidate(root, plan, buildCand(60))
		if err != nil {
			t.Fatal(err)
		}
		if previewOK.Status != machinecontract.CognitionPlannerPreviewReady || len(previewOK.Risks) != 0 {
			t.Fatalf("expected preview_ready with zero risks for C3 S=60 under v2 C3<=100, got status=%s risks=%+v", previewOK.Status, previewOK.Risks)
		}

		previewBad, err := ValidateCandidate(root, plan, buildCand(101))
		if err != nil {
			t.Fatal(err)
		}
		if previewBad.Status == machinecontract.CognitionPlannerPreviewReady || len(previewBad.Risks) == 0 {
			t.Fatalf("expected rejection for C3 S=101 under v2 C3<=100, got status=%s risks=%+v", previewBad.Status, previewBad.Risks)
		}
	})

	t.Run("migration_accepts_C3_S60_under_wide_v2", func(t *testing.T) {
		root := legacyFixture(t, false)
		saveWideV2Config(t, root)

		plan, err := MigrationPlan(Options{RepositoryRoot: root, Locale: "en-US", TargetKinds: []string{"code"}})
		if err != nil {
			t.Fatal(err)
		}
		cand := validCandidate(t, root, plan)
		for _, record := range plan.Mapping.Records {
			if record.Mode != machinecontract.CognitionMappingModelRegenerationRequired {
				continue
			}
			resolution := MappingResolution{UnitID: record.UnitID, TargetAsset: "root", Reviewer: "model", SemanticReviewed: true}
			if record.UnitKind == "entry" {
				resolution.TargetAsset = "code"
				resolution.TargetRef = "code:" + firstCodePath(plan)
			}
			cand.MappingResolutions = append(cand.MappingResolutions, resolution)
		}
		sort.Slice(cand.MappingResolutions, func(i, j int) bool {
			return cand.MappingResolutions[i].UnitID < cand.MappingResolutions[j].UnitID
		})
		for i := range cand.Assets {
			switch cand.Assets[i].AssetID {
			case "meta":
				lines := strings.Split(cand.Assets[i].Content, "\n")
				kept := make([]string, 0, len(lines))
				for _, l := range lines {
					if !strings.HasPrefix(l, "#S quota:") && !strings.HasPrefix(l, "#S配额:") {
						kept = append(kept, l)
					}
				}
				cand.Assets[i].Content = strings.Join(kept, "\n")
			case "code":
				// Replace first entry with a C3 S=60 entry (exceeds v1 default 50, fits wide v2 C3<=100).
				lines := strings.Split(cand.Assets[i].Content, "\n")
				replaced := false
				for idx, line := range lines {
					if strings.Contains(line, ".go[") && strings.Contains(line, " | S:") {
						prefix, _, ok := strings.Cut(line, "[")
						if ok {
							lines[idx] = prefix + "[CD3S]: F:migrated entry | R:- | A:- | S:" + strings.Repeat("s", 60)
							replaced = true
							break
						}
					}
				}
				if !replaced {
					t.Fatalf("could not find code entry to replace in migration candidate: %s", cand.Assets[i].Content)
				}
				cand.Assets[i].Content = strings.Join(lines, "\n")
			}
		}
		attachTestHostModelProvenance(plan, cand)
		previewOK, err := ValidateCandidate(root, plan, cand)
		if err != nil {
			t.Fatal(err)
		}
		if previewOK.Status != machinecontract.CognitionPlannerPreviewReady || len(previewOK.Risks) != 0 {
			t.Fatalf("expected migration preview_ready for C3 S=60 under v2 C3<=100, got status=%s risks=%+v", previewOK.Status, previewOK.Risks)
		}
	})
}

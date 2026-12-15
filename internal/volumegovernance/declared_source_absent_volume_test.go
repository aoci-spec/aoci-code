package volumegovernance

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestDatabaseBootstrapRoutingAcrossCodeStates(t *testing.T) {
	maintain := machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
	snapshot := machinecontract.DatabaseCognitionActionSnapshotOrRepair
	bootstrap := machinecontract.DatabaseCognitionActionBootstrapVolume
	for _, code := range []struct {
		name, finding string
		drift         Drift
	}{
		{name: "unwritten", finding: "code_missing", drift: Drift{Missing: []string{"first.go", "second.go"}}},
		{name: "partial", finding: "code_missing", drift: Drift{Missing: []string{"second.go"}}},
		{name: "aligned"},
	} {
		codeAction := "none"
		acceptedAction := bootstrap
		if code.finding != "" {
			codeAction, acceptedAction = maintain, maintain
		}
		for _, mode := range []string{config.AutomationModeReview, config.AutomationModeOff, config.AutomationModeLegacy, config.AutomationModeAuto} {
			modeAcceptedAction := acceptedAction
			if mode == config.AutomationModeAuto && code.finding == "" {
				modeAcceptedAction = maintain
			}
			for _, database := range []struct {
				name, finding, domainAction, want string
			}{
				{"no_evidence", machinecontract.DatabaseCognitionEvidenceUnavailable, snapshot, snapshot},
				{"accepted_waiting_for_volume", "database_evidence_bootstrap_required", bootstrap, modeAcceptedAction},
				{"marker_only_volume", "database_missing", maintain, maintain},
				{"source_disabled", "", machinecontract.DatabaseCognitionActionNoConfiguration, codeAction},
			} {
				t.Run(mode+"/"+code.name+"/"+database.name, func(t *testing.T) {
					facts := &Facts{AutomationMode: mode, Layout: cognition.LayoutVolumesV1,
						StructureValid: true, ManagedScope: ManagedScopeFacts{Aligned: true},
						Code: AssetState{AssetState: cognition.AssetPresent}, CodeDrift: code.drift,
						DatabaseCognition: dbcognition.Assessment{NextAction: database.domainAction}}
					if code.finding != "" {
						facts.Findings = append(facts.Findings, Finding{Code: code.finding, Domain: cognition.ScopeCode})
					}
					if database.finding != "" {
						facts.Findings = append(facts.Findings, Finding{Code: database.finding, Domain: cognition.ScopeDatabase})
					}
					finalize(facts)
					if facts.NextRequiredAction != database.want || facts.GovernanceAligned != (database.want == "none") {
						t.Fatalf("result=%s next=%s aligned=%t, want next=%s", facts.Result, facts.NextRequiredAction, facts.GovernanceAligned, database.want)
					}
					wantAutoBootstrap := mode == config.AutomationModeAuto && code.finding == "" && database.name == "accepted_waiting_for_volume"
					if facts.AutoBootstrapDatabaseOnMaintain() != wantAutoBootstrap {
						t.Fatalf("AutoBootstrapDatabaseOnMaintain()=%t, want %t", facts.AutoBootstrapDatabaseOnMaintain(), wantAutoBootstrap)
					}
					wantCLIBootstrap := mode != config.AutomationModeAuto && code.finding == "" && database.name == "accepted_waiting_for_volume"
					if gotBootstrap, _ := facts.DatabaseEvidenceRemediation(); gotBootstrap != wantCLIBootstrap {
						t.Fatalf("DatabaseEvidenceRemediation() bootstrap=%t, want %t", gotBootstrap, wantCLIBootstrap)
					}
				})
			}
		}
	}
}

// A declared, enabled, collectable source counts before its Database Volume
// exists. The absent-Volume branch used to assess no sources at all, so a
// repository could declare a source, never snapshot it, and stay aligned.
func TestDeclaredSourceWithoutVolumeRequiresEvidenceThenBootstrap(t *testing.T) {
	root, cfg := alignedFixture(t, true, false)
	cfg.DatabaseSources = []dbevidence.SourceConfig{{SourceID: "local", Engine: dbevidence.EngineSQLite,
		Path: "data/app.db", Namespaces: []string{"main"}, Enabled: true}}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	assess := func() *Facts {
		t.Helper()
		loaded, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		set, err := cognition.Load(root, loaded.IndexPath)
		if err != nil {
			t.Fatal(err)
		}
		facts, err := Assess(root, loaded, set)
		if err != nil {
			t.Fatal(err)
		}
		return facts
	}

	facts := assess()
	if facts.GovernanceAligned || facts.Result != ResultEvidenceRequired ||
		facts.NextRequiredAction != machinecontract.DatabaseCognitionActionSnapshotOrRepair ||
		facts.DatabaseEvidence.Configured != 1 || facts.DatabaseCognition.BlockingSourceCount != 1 {
		t.Fatalf("declared source without Evidence stayed aligned: result=%s next=%s evidence=%+v findings=%+v",
			facts.Result, facts.NextRequiredAction, facts.DatabaseEvidence, facts.Findings)
	}
	named := false
	for _, finding := range facts.Findings {
		named = named || finding.Code == machinecontract.DatabaseCognitionEvidenceUnavailable && finding.Target == "local"
	}
	if !named {
		t.Fatalf("the blocking source is not named: %+v", facts.Findings)
	}

	// Accepted Evidence with the Volume still absent routes to bootstrap.
	manifest := dbevidence.SourceManifest{Version: dbevidence.SourceManifestVersion, SourceID: "local",
		Engine: dbevidence.EngineSQLite, Database: "data/app.db", Namespaces: []string{"main"}, IncludeNamespaces: []string{},
		ExcludeNamespaces: []string{}, IncludeTables: []string{}, ExcludeTables: []string{},
		CaseSemantics: dbevidence.CaseSemantics{IdentifierCase: "preserve_ascii_case_insensitive"}, BusinessDataRead: false}
	table := dbevidence.TableEvidence{Version: dbevidence.EvidenceVersion, ObjectRef: "database://local/main/items",
		Engine: dbevidence.EngineSQLite, SourceID: "local", Database: "data/app.db", Namespace: "main", Name: "items", Kind: "base_table",
		Columns:    []dbevidence.Column{{Ordinal: 1, Name: "id", NativeType: "INTEGER", CanonicalType: "integer", Nullable: false}},
		PrimaryKey: &dbevidence.KeyConstraint{Name: "sqlite_primary_key", Columns: []string{"id"}}, UniqueConstraints: []dbevidence.KeyConstraint{},
		ForeignKeys: []dbevidence.ForeignKey{}, Checks: []dbevidence.CheckConstraint{}, Indexes: []dbevidence.Index{}}
	snapshot, files, err := dbevidence.BuildSnapshot(manifest, []dbevidence.TableEvidence{table})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}
	facts = assess()
	if facts.GovernanceAligned || facts.Result != ResultEvidenceRequired ||
		facts.NextRequiredAction != machinecontract.DatabaseCognitionActionBootstrapVolume || facts.DatabaseEvidence.Accepted != 1 ||
		facts.DatabaseEvidence.State != machinecontract.DatabaseCognitionCurrent || !facts.DatabaseEvidence.BaselineCurrent {
		t.Fatalf("accepted Evidence without a Volume did not route to bootstrap: result=%s next=%s evidence=%+v findings=%+v",
			facts.Result, facts.NextRequiredAction, facts.DatabaseEvidence, facts.Findings)
	}

	// A symlinked Evidence Baseline is what Bootstrap refuses, so it is not
	// current here either (rv99); the same bytes as a regular file are.
	if runtime.GOOS != "windows" {
		baselinePath := dbevidence.BaselinePath(root)
		raw, err := os.ReadFile(baselinePath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath+".real", raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(baselinePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Base(baselinePath)+".real", baselinePath); err != nil {
			t.Fatal(err)
		}
		facts = assess()
		if facts.NextRequiredAction == machinecontract.DatabaseCognitionActionBootstrapVolume || facts.DatabaseEvidence.BaselineCurrent ||
			facts.DatabaseEvidence.State == machinecontract.DatabaseCognitionCurrent {
			t.Fatalf("a symlinked Evidence Baseline routed to bootstrap: next=%s evidence=%+v", facts.NextRequiredAction, facts.DatabaseEvidence)
		}
		if err := os.Remove(baselinePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(baselinePath+".real", baselinePath); err != nil {
			t.Fatal(err)
		}
		if facts = assess(); facts.NextRequiredAction != machinecontract.DatabaseCognitionActionBootstrapVolume || !facts.DatabaseEvidence.BaselineCurrent {
			t.Fatalf("the restored regular Evidence Baseline did not route to bootstrap: next=%s evidence=%+v", facts.NextRequiredAction, facts.DatabaseEvidence)
		}
	}

	// In auto mode the same accepted Evidence keeps result=evidence_required
	// and aligned=false, while routing NextRequiredAction to no-argument
	// Maintain and omitting CLI bootstrap remediation.
	if err := cfg.SetAutomationMode(config.AutomationModeAuto); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	facts = assess()
	if facts.GovernanceAligned || facts.Result != ResultEvidenceRequired ||
		facts.NextRequiredAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch ||
		!facts.AutoBootstrapDatabaseOnMaintain() {
		t.Fatalf("auto mode accepted Evidence without Volume did not route to Maintain: result=%s next=%s aligned=%t auto=%t",
			facts.Result, facts.NextRequiredAction, facts.GovernanceAligned, facts.AutoBootstrapDatabaseOnMaintain())
	}
	if bootstrap, sources := facts.DatabaseEvidenceRemediation(); bootstrap || len(sources) != 0 {
		t.Fatalf("auto mode must not prescribe CLI bootstrap remediation: bootstrap=%t sources=%v", bootstrap, sources)
	}
	if report := facts.DatabaseCognitionReport(); report.NextAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch {
		t.Fatalf("auto mode DatabaseCognitionReport next_action=%s, want Maintain", report.NextAction)
	}

	// A disabled source governs nothing before a Volume exists.
	cfg.DatabaseSources[0].Enabled = false
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	if facts = assess(); !facts.GovernanceAligned || facts.Result != ResultAligned {
		t.Fatalf("a disabled source blocked a Code-only repository: result=%s findings=%+v", facts.Result, facts.Findings)
	}
	_ = os.Remove(filepath.Join(root, ".aoci", "database-baseline.json"))
}

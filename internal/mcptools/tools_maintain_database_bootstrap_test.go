package mcptools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/databasebootstrap"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// buildAlignedCodeWithAcceptedSQLiteEvidenceRepo constructs a Volumes v1
// Code-only repository whose Code cognition is aligned, whose SQLite source
// has an accepted canonical snapshot in .aoci/database-baseline.json, and
// whose Database Volume (aoci.database.txt) has not been bootstrapped yet.
func buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t *testing.T, automationMode string) string {
	t.Helper()
	root := t.TempDir()
	cfg := legacyTestConfig()
	cfg.IndexPath = "aoci.txt"
	if err := cfg.SetAutomationMode(automationMode); err != nil {
		t.Fatal(err)
	}
	cfg.DatabaseSources = []dbevidence.SourceConfig{{
		SourceID:   "local",
		Engine:     dbevidence.EngineSQLite,
		Path:       "data/app.db",
		Namespaces: []string{"main"},
		Enabled:    true,
	}}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}

	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("aoci.txt", cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: zh-CN\n#Project: MCP bootstrap fixture\n#Global-Invariants: deterministic test-only bytes\n#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=- state=enabled\n#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta state=enabled\n")
	write("aoci.meta.txt", cognition.MetaVolumeMarker+"\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n#Object-Kinds: code=file database=table\n#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n")
	write("main.go", "package main\n")
	write("aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources/"+filepath.ToSlash(root)+"/===\nmain.go[CD9S]: F:run the fixture | R:aoci.meta.txt | A:main | S:Keep execution deterministic\n")

	snapFiles, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapFiles)); err != nil {
		t.Fatal(err)
	}

	manifest := dbevidence.SourceManifest{
		Version:           dbevidence.SourceManifestVersion,
		SourceID:          "local",
		Engine:            dbevidence.EngineSQLite,
		Database:          "data/app.db",
		Namespaces:        []string{"main"},
		IncludeNamespaces: []string{},
		ExcludeNamespaces: []string{},
		IncludeTables:     []string{},
		ExcludeTables:     []string{},
		CaseSemantics:     dbevidence.CaseSemantics{IdentifierCase: "preserve_ascii_case_insensitive"},
		BusinessDataRead:  false,
	}
	table := dbevidence.TableEvidence{
		Version:           dbevidence.EvidenceVersion,
		ObjectRef:         "database://local/main/items",
		Engine:            dbevidence.EngineSQLite,
		SourceID:          "local",
		Database:          "data/app.db",
		Namespace:         "main",
		Name:              "items",
		Kind:              "base_table",
		Columns:           []dbevidence.Column{{Ordinal: 1, Name: "id", NativeType: "INTEGER", CanonicalType: "integer", Nullable: false}},
		PrimaryKey:        &dbevidence.KeyConstraint{Name: "sqlite_primary_key", Columns: []string{"id"}},
		UniqueConstraints: []dbevidence.KeyConstraint{},
		ForeignKeys:       []dbevidence.ForeignKey{},
		Checks:            []dbevidence.CheckConstraint{},
		Indexes:           []dbevidence.Index{},
	}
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
	return root
}

func TestMaintainAutoBootstrapsDatabaseVolumeWhenCodeAligned(t *testing.T) {
	t.Run("auto_mode_bootstraps_and_returns_database_candidates", func(t *testing.T) {
		root := buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t, config.AutomationModeAuto)
		if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); !os.IsNotExist(err) {
			t.Fatalf("fixture must start without aoci.database.txt: %v", err)
		}

		raw := resText(t, handleMaintainInput(root, "test", maintainIn{}, nil))
		var got volumeMaintainResult
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("unmarshal maintain result: %v\n%s", err, raw)
		}
		if got.Status != autoStatusRepairRequired || got.Result != volumegovernance.ResultAuthoringRequired || got.Aligned {
			t.Fatalf("auto maintain must return database authoring batch directly: status=%s result=%s aligned=%t next=%s stopped=%+v",
				got.Status, got.Result, got.Aligned, got.NextAction, got.DatabaseBootstrapStopped)
		}
		if len(got.Candidates) != 1 || got.Candidates[0].Domain != cognition.ScopeDatabase ||
			got.Candidates[0].ObjectRef != "database://local/main/items" {
			t.Fatalf("expected 1 database candidate after auto bootstrap, got %+v", got.Candidates)
		}
		if got.DatabasePlan == nil || got.DatabasePlan.BatchID == "" {
			t.Fatalf("expected database_plan after auto bootstrap: %#v", got.DatabasePlan)
		}
		if got.DatabaseBootstrap == nil || got.DatabaseBootstrap.Status != databasebootstrap.StatusApplied ||
			!got.DatabaseBootstrap.DatabaseReady || got.DatabaseBootstrap.DatabaseEntryCount != 0 ||
			got.DatabaseBootstrap.TransactionID == "" || got.DatabaseBootstrap.RootSHA256 == "" ||
			got.DatabaseBootstrap.BaselineSHA256 == "" {
			t.Fatalf("expected database_bootstrap result matching CLI accept shape, got %#v", got.DatabaseBootstrap)
		}
		if got.DatabaseBootstrapStopped != nil {
			t.Fatalf("successful auto bootstrap must omit database_bootstrap_stopped: %#v", got.DatabaseBootstrapStopped)
		}

		if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); err != nil {
			t.Fatalf("expected aoci.database.txt on disk after auto bootstrap: %v", err)
		}
		rootText := volumeFileText(t, root, "aoci.txt")
		if !strings.Contains(rootText, "id=database") {
			t.Fatalf("Root aoci.txt was not updated with database descriptor:\n%s", rootText)
		}
		base, exists, err := baseline.Load(root)
		if err != nil || !exists || base == nil {
			t.Fatalf("baseline load after auto bootstrap: exists=%t err=%v", exists, err)
		}
		if _, ok := base.Files["aoci.database.txt"]; !ok {
			t.Fatal("baseline.json does not bind aoci.database.txt after auto bootstrap")
		}
	})

	t.Run("review_mode_stays_stopped_with_manual_command_and_zero_writes", func(t *testing.T) {
		for _, mode := range []string{config.AutomationModeReview, config.AutomationModeOff} {
			t.Run(mode, func(t *testing.T) {
				root := buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t, mode)
				rootBefore := volumeFileText(t, root, "aoci.txt")
				baselineBefore := volumeFileText(t, root, ".aoci/baseline.json")
				bootCalled := false
				prev := beforeMaintainAutoBootstrap
				beforeMaintainAutoBootstrap = func(string) { bootCalled = true }
				t.Cleanup(func() { beforeMaintainAutoBootstrap = prev })

				raw := resText(t, handleMaintainInput(root, "test", maintainIn{}, nil))
				beforeMaintainAutoBootstrap = prev
				if bootCalled {
					t.Fatalf("%s mode must not attempt AutoBootstrap", mode)
				}
				var got volumeMaintainResult
				if err := json.Unmarshal([]byte(raw), &got); err != nil {
					t.Fatalf("unmarshal maintain result: %v\n%s", err, raw)
				}
				if got.Status != autoStatusStopped || got.Result != volumegovernance.ResultEvidenceRequired ||
					got.Aligned || got.NextAction != machinecontract.DatabaseCognitionActionBootstrapVolume {
					t.Fatalf("%s mode must stop at bootstrap_database_cognition: status=%s result=%s next=%s",
						mode, got.Status, got.Result, got.NextAction)
				}
				if len(got.Candidates) != 0 || got.DatabaseBootstrap != nil || got.DatabaseBootstrapStopped != nil {
					t.Fatalf("%s mode must not bootstrap or emit candidates: candidates=%d boot=%#v stopped=%#v",
						mode, len(got.Candidates), got.DatabaseBootstrap, got.DatabaseBootstrapStopped)
				}
				if !strings.Contains(strings.Join(got.NextCommands, "\n"), machinecontract.RemediationCommandDatabaseBootstrap) {
					t.Fatalf("%s mode must name manual bootstrap command in next_commands: %v", mode, got.NextCommands)
				}
				if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); !os.IsNotExist(err) {
					t.Fatalf("%s mode must not create aoci.database.txt: %v", mode, err)
				}
				if volumeFileText(t, root, "aoci.txt") != rootBefore || volumeFileText(t, root, ".aoci/baseline.json") != baselineBefore {
					t.Fatalf("%s mode mutated Root or Baseline", mode)
				}
			})
		}
	})

	t.Run("scope_code_excludes_database_bootstrap", func(t *testing.T) {
		root := buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t, config.AutomationModeAuto)
		raw := resText(t, handleMaintainInput(root, "test", maintainIn{Scope: cognition.ScopeCode}, nil))
		var got volumeMaintainResult
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("unmarshal maintain result: %v\n%s", err, raw)
		}
		if got.DatabaseBootstrap != nil || got.Status != autoStatusStopped ||
			got.NextAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch {
			t.Fatalf("scope=code must not auto-bootstrap Database Volume and must direct to no-argument Maintain: status=%s next=%s boot=%#v",
				got.Status, got.NextAction, got.DatabaseBootstrap)
		}
		if len(got.NextCommands) != 0 {
			t.Fatalf("scope=code in auto mode must not emit CLI bootstrap commands: %v", got.NextCommands)
		}
		if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); !os.IsNotExist(err) {
			t.Fatalf("scope=code created aoci.database.txt: %v", err)
		}
	})

	t.Run("concurrent_landing_reloads_to_database_batch", func(t *testing.T) {
		root := buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t, config.AutomationModeAuto)
		prev := beforeMaintainAutoBootstrap
		beforeMaintainAutoBootstrap = func(r string) {
			// Another host's Maintain wins and lands the Volume first.
			if result, _, err := databasebootstrap.AutoBootstrap(r, time.Now()); err != nil || result == nil {
				t.Fatalf("concurrent bootstrap: result=%#v err=%v", result, err)
			}
		}
		t.Cleanup(func() { beforeMaintainAutoBootstrap = prev })
		raw := resText(t, handleMaintainInput(root, "test", maintainIn{}, nil))
		beforeMaintainAutoBootstrap = prev
		var got volumeMaintainResult
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("unmarshal maintain result: %v\n%s", err, raw)
		}
		if got.Status != autoStatusRepairRequired || got.Result != volumegovernance.ResultAuthoringRequired ||
			got.NextAction == machinecontract.DatabaseCognitionActionBootstrapVolume {
			t.Fatalf("loser must reload onto the landed Volume, not report stale facts: status=%s result=%s next=%s stopped=%#v",
				got.Status, got.Result, got.NextAction, got.DatabaseBootstrapStopped)
		}
		if got.DatabaseBootstrap != nil || got.DatabaseBootstrapStopped != nil {
			t.Fatalf("loser wrote nothing and must not claim or deny a bootstrap: boot=%#v stopped=%#v",
				got.DatabaseBootstrap, got.DatabaseBootstrapStopped)
		}
		if len(got.Candidates) != 1 || got.Candidates[0].Domain != cognition.ScopeDatabase {
			t.Fatalf("loser must receive the database batch: %+v", got.Candidates)
		}
	})

	t.Run("failure_after_landing_reports_the_landed_bootstrap", func(t *testing.T) {
		root := buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t, config.AutomationModeAuto)
		prev := afterMaintainAutoBootstrap
		afterMaintainAutoBootstrap = func(r string) {
			// A later step fails after this call's Bootstrap wrote the Volume.
			if err := os.WriteFile(filepath.Join(r, "aoci.meta.txt"), []byte("not a meta volume\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { afterMaintainAutoBootstrap = prev })
		result := handleMaintainInput(root, "test", maintainIn{}, nil)
		afterMaintainAutoBootstrap = prev
		if !result.IsError {
			t.Fatalf("a broken Meta after Bootstrap must fail the call: %#v", result.StructuredContent)
		}
		structured, _ := result.StructuredContent.(map[string]any)
		landed, _ := structured["database_bootstrap"].(*databasebootstrap.Result)
		if structured["formal_writes_started"] != true || landed == nil || landed.Status != databasebootstrap.StatusApplied {
			t.Fatalf("the error must keep the landed bootstrap: %#v", result.StructuredContent)
		}
		var text strings.Builder
		for _, c := range result.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text.WriteString(tc.Text)
			}
		}
		if !strings.Contains(text.String(), `"formal_writes_started":true`) || !strings.Contains(text.String(), landed.TransactionID) {
			t.Fatalf("a text-only Host must see the landed bootstrap: %s", text.String())
		}
		if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); err != nil {
			t.Fatalf("the Volume landed before the failure: %v", err)
		}
	})

	t.Run("landed_bootstrap_leaves_successes_and_unrelated_failures_alone", func(t *testing.T) {
		landed := &databasebootstrap.Result{Status: databasebootstrap.StatusApplied, TransactionID: "t"}
		ok := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "{}"}}}
		if withLandedDatabaseBootstrap(ok, landed).StructuredContent != nil || len(ok.Content) != 1 {
			t.Fatal("a successful result must stay untouched")
		}
		plain := errResult(errInternal, "x", "")
		if withLandedDatabaseBootstrap(plain, nil).StructuredContent != nil || len(plain.Content) != 1 {
			t.Fatal("no landed bootstrap must leave the failure untouched")
		}
	})

	t.Run("bootstrap_failure_reports_whitelisted_diagnostic_and_manual_fallback", func(t *testing.T) {
		cases := []struct {
			name   string
			skip   func(*testing.T)
			inject func(*testing.T, string)
		}{
			{
				name: "symlink_evidence_baseline",
				skip: func(t *testing.T) {
					if runtime.GOOS == "windows" {
						t.Skip("POSIX symlink test")
					}
				},
				inject: func(t *testing.T, root string) {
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
				},
			},
			{
				name: "corrupt_evidence_baseline",
				inject: func(t *testing.T, root string) {
					if err := os.WriteFile(dbevidence.BaselinePath(root), []byte("{corrupt"), 0o644); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "ambiguous_pending_bootstrap_receipts",
				inject: func(t *testing.T, root string) {
					dir := filepath.Join(root, ".aoci", "transactions")
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
					for _, name := range []string{"database-bootstrap-111111111111111111111111.json", "database-bootstrap-222222222222222222222222.json"} {
						if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o644); err != nil {
							t.Fatal(err)
						}
					}
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if tc.skip != nil {
					tc.skip(t)
				}
				root := buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t, config.AutomationModeAuto)
				prev := beforeMaintainAutoBootstrap
				beforeMaintainAutoBootstrap = func(r string) { tc.inject(t, r) }
				t.Cleanup(func() { beforeMaintainAutoBootstrap = prev })

				raw := resText(t, handleMaintainInput(root, "test", maintainIn{}, nil))
				beforeMaintainAutoBootstrap = prev

				var got volumeMaintainResult
				if err := json.Unmarshal([]byte(raw), &got); err != nil {
					t.Fatalf("unmarshal maintain result: %v\n%s", err, raw)
				}
				if got.Status != autoStatusStopped || got.Aligned || got.Result != volumegovernance.ResultEvidenceRequired ||
					got.NextAction != machinecontract.DatabaseCognitionActionBootstrapVolume {
					t.Fatalf("failed auto bootstrap must keep stopped bootstrap verdict: status=%s result=%s next=%s",
						got.Status, got.Result, got.NextAction)
				}
				if got.DatabaseBootstrap != nil || got.DatabaseBootstrapStopped == nil ||
					got.DatabaseBootstrapStopped.CauseCode == "" || got.DatabaseBootstrapStopped.SafeNextAction == "" {
					t.Fatalf("expected whitelisted database_bootstrap_stopped diagnostic: boot=%#v stopped=%#v",
						got.DatabaseBootstrap, got.DatabaseBootstrapStopped)
				}
				// Verify database_bootstrap_stopped contains ONLY Diagnostic's whitelisted keys.
				var wire map[string]any
				if err := json.Unmarshal([]byte(raw), &wire); err != nil {
					t.Fatal(err)
				}
				stoppedMap, ok := wire["database_bootstrap_stopped"].(map[string]any)
				if !ok || len(stoppedMap) != 2 {
					t.Fatalf("database_bootstrap_stopped must carry only cause_code and safe_next_action: %#v", wire["database_bootstrap_stopped"])
				}
				if _, ok := stoppedMap["cause_code"]; !ok {
					t.Fatalf("missing cause_code: %#v", stoppedMap)
				}
				if _, ok := stoppedMap["safe_next_action"]; !ok {
					t.Fatalf("missing safe_next_action: %#v", stoppedMap)
				}
				if strings.Contains(got.DatabaseBootstrapStopped.CauseCode, root) ||
					strings.Contains(got.DatabaseBootstrapStopped.SafeNextAction, root) {
					t.Fatalf("diagnostic must not leak repository paths: %#v", got.DatabaseBootstrapStopped)
				}
				if !strings.Contains(strings.Join(got.NextCommands, "\n"), machinecontract.RemediationCommandDatabaseBootstrap) {
					t.Fatalf("failed auto bootstrap must keep manual bootstrap fallback command: %v", got.NextCommands)
				}
				if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); !os.IsNotExist(err) {
					t.Fatalf("failed auto bootstrap must not create aoci.database.txt: %v", err)
				}
			})
		}
	})
}

func TestFinalCodeBatchApplyGuidanceForDatabaseBootstrap(t *testing.T) {
	for _, tc := range []struct {
		name               string
		mode               string
		wantNextAction     string
		wantBootstrapCmd   bool
		wantScopeDBNext    string
		wantNextMaintainDB bool
	}{
		{
			name:               "auto_mode_points_to_maintain_without_cli_bootstrap",
			mode:               config.AutomationModeAuto,
			wantNextAction:     machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch,
			wantBootstrapCmd:   false,
			wantScopeDBNext:    machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch,
			wantNextMaintainDB: true,
		},
		{
			name:               "review_mode_keeps_cli_bootstrap_guidance",
			mode:               config.AutomationModeReview,
			wantNextAction:     machinecontract.DatabaseCognitionActionBootstrapVolume,
			wantBootstrapCmd:   true,
			wantScopeDBNext:    machinecontract.DatabaseCognitionActionBootstrapVolume,
			wantNextMaintainDB: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildAlignedCodeWithAcceptedSQLiteEvidenceRepo(t, tc.mode)
			// Modify main.go so one final Code batch is required before Code aligns.
			if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			maintainRaw := resText(t, handleMaintainInput(root, "test", maintainIn{}, nil))
			var codeBatch volumeMaintainResult
			if err := json.Unmarshal([]byte(maintainRaw), &codeBatch); err != nil {
				t.Fatalf("unmarshal code maintain: %v\n%s", err, maintainRaw)
			}
			if codeBatch.Status != autoStatusRepairRequired || len(codeBatch.Candidates) != 1 ||
				codeBatch.Candidates[0].Domain != cognition.ScopeCode || codeBatch.CodePlan == nil {
				t.Fatalf("expected 1 code candidate batch, got status=%s candidates=%+v", codeBatch.Status, codeBatch.Candidates)
			}

			applyInput := updateEntryIn{
				CodeBatchID: codeBatch.CodePlan.BatchID,
				Entries: []updateEntryItemIn{{
					Path:           codeBatch.Candidates[0].Path,
					SourceSHA256:   codeBatch.Candidates[0].SourceSHA256,
					CandidateID:    codeBatch.Candidates[0].CandidateID,
					NewEntry:       "main.go[CD9S]: F:run the fixture entrypoint | R:aoci.meta.txt | A:main | S:Keep execution deterministic",
					sourceGiven:    true,
					candidateGiven: true,
				}},
			}
			applyItems := withVolumeBatchIDs(applyInput.Entries, applyInput.CodeBatchID, "")
			applyRaw := resText(t, handleMCPUpdateBatchReviewed(root, "test", applyItems, &applyInput, nil))
			var applied struct {
				Status        string         `json:"status"`
				Aligned       bool           `json:"aligned"`
				NextAction    string         `json:"next_action"`
				NextCommands  []string       `json:"next_commands"`
				TerminalProof *TerminalProof `json:"terminal_proof"`
			}
			if err := json.Unmarshal([]byte(applyRaw), &applied); err != nil {
				t.Fatalf("unmarshal apply result: %v\n%s", err, applyRaw)
			}
			if applied.Status != autoStatusApplied || applied.Aligned {
				t.Fatalf("final Code batch apply must be applied and unaligned until Database completes: %+v", applied)
			}
			if applied.TerminalProof == nil {
				t.Fatalf("final Code batch apply must carry terminal_proof: %s", applyRaw)
			}
			proof := applied.TerminalProof
			if proof.Aligned || proof.CheckPassed || proof.GuideComplete ||
				proof.GovernanceResult != volumegovernance.ResultEvidenceRequired ||
				proof.GuideNextAction != tc.wantNextAction {
				t.Fatalf("unexpected terminal_proof: %+v, want guide_next_action=%s", proof, tc.wantNextAction)
			}
			hasBootstrapCmd := strings.Contains(strings.Join(applied.NextCommands, "\n"), machinecontract.RemediationCommandDatabaseBootstrap)
			if hasBootstrapCmd != tc.wantBootstrapCmd {
				t.Fatalf("next_commands bootstrap presence=%t, want %t; next_commands=%v", hasBootstrapCmd, tc.wantBootstrapCmd, applied.NextCommands)
			}
			if !tc.wantBootstrapCmd && len(applied.NextCommands) != 0 {
				t.Fatalf("auto mode final Code batch must omit next_commands, got %v", applied.NextCommands)
			}

			// Explicit scope=database stays read-only and echoes the shared next_action.
			dbScopeRaw := resText(t, handleMaintainInput(root, "test", maintainIn{Scope: cognition.ScopeDatabase}, nil))
			var dbScope databaseMaintainResult
			if err := json.Unmarshal([]byte(dbScopeRaw), &dbScope); err != nil {
				t.Fatalf("unmarshal scope=database maintain: %v\n%s", err, dbScopeRaw)
			}
			if dbScope.Aligned || dbScope.NextAction != tc.wantScopeDBNext {
				t.Fatalf("scope=database next_action=%s aligned=%t, want %s", dbScope.NextAction, dbScope.Aligned, tc.wantScopeDBNext)
			}
			if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); !os.IsNotExist(err) {
				t.Fatalf("scope=database must stay read-only: %v", err)
			}

			// Next no-argument Maintain bootstraps in auto mode and stays stopped in review mode.
			nextRaw := resText(t, handleMaintainInput(root, "test", maintainIn{}, nil))
			var next volumeMaintainResult
			if err := json.Unmarshal([]byte(nextRaw), &next); err != nil {
				t.Fatalf("unmarshal follow-up maintain: %v\n%s", err, nextRaw)
			}
			if tc.wantNextMaintainDB {
				if next.DatabaseBootstrap == nil || next.DatabaseBootstrap.Status != databasebootstrap.StatusApplied ||
					len(next.Candidates) != 1 || next.Candidates[0].Domain != cognition.ScopeDatabase {
					t.Fatalf("auto follow-up maintain must bootstrap and issue database batch: boot=%#v candidates=%+v",
						next.DatabaseBootstrap, next.Candidates)
				}
			} else {
				if next.DatabaseBootstrap != nil || next.Status != autoStatusStopped ||
					next.NextAction != machinecontract.DatabaseCognitionActionBootstrapVolume ||
					!strings.Contains(strings.Join(next.NextCommands, "\n"), machinecontract.RemediationCommandDatabaseBootstrap) {
					t.Fatalf("review follow-up maintain must keep manual bootstrap stop: status=%s next=%s cmds=%v",
						next.Status, next.NextAction, next.NextCommands)
				}
			}
		})
	}
}

package mcptools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestFinalApplyAndRefreshReadySelectDatabaseWordingByConfiguredSource(t *testing.T) {
	prevLocale := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })

	requiredDBCommands := []string{
		"aoci database verify --source <id>",
		"aoci database snapshot --source <id>",
		"aoci database baseline accept --source <id> --snapshot-sha <sha>",
	}

	assertCodeOnlyOriginalWording := func(t *testing.T, root, locale string) {
		t.Helper()
		writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"no-db-code-edit\") }\n")
		session := connectMCPClient(t, root)
		if err := textassets.SetActiveLocale(locale); err != nil {
			t.Fatal(err)
		}

		codeMaintRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var codeMaint volumeMaintainResult
		if err := json.Unmarshal([]byte(codeMaintRaw), &codeMaint); err != nil {
			t.Fatalf("decode code maintain: %v\n%s", err, codeMaintRaw)
		}
		if codeMaint.CodePlan == nil || len(codeMaint.Candidates) != 1 {
			t.Fatalf("expected one code candidate, got %+v", codeMaint)
		}
		codeCand := codeMaint.Candidates[0]
		codeApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"code_batch_id": codeMaint.CodePlan.BatchID,
			"entries": []map[string]any{{
				"path":          codeCand.Path,
				"source_sha256": codeCand.SourceSHA256,
				"candidate_id":  codeCand.CandidateID,
				"new_entry":     codeCand.ExistingEntry,
			}},
		})
		var codeApply autoResult
		if err := json.Unmarshal([]byte(codeApplyRaw), &codeApply); err != nil {
			t.Fatalf("decode code apply: %v\n%s", err, codeApplyRaw)
		}
		wantApply := textassets.MustRender(locale, textassets.ContractMaintainActionApplyFinalProof, nil)
		if !codeApply.Aligned || codeApply.NextAction != wantApply {
			t.Fatalf("expected original final-proof wording without collectable DB source, aligned=%v got=%q want=%q",
				codeApply.Aligned, codeApply.NextAction, wantApply)
		}
		if strings.Contains(codeApply.NextAction, "aoci database verify") {
			t.Fatalf("code-only final-proof wording must not mention database verify: %q", codeApply.NextAction)
		}

		checkRaw := callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true})
		var check struct {
			Assessment cognitionRefreshAssessment `json:"assessment"`
		}
		if err := json.Unmarshal([]byte(checkRaw), &check); err != nil {
			t.Fatalf("decode check_only: %v\n%s", err, checkRaw)
		}
		wantCheck, err := textassets.Message(locale, "overview.refresh.ready")
		if err != nil {
			t.Fatal(err)
		}
		if check.Assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview || check.Assessment.NextAction != wantCheck {
			t.Fatalf("expected original ready check_only wording without collectable DB source, status=%q got=%q want=%q",
				check.Assessment.RefreshStatus, check.Assessment.NextAction, wantCheck)
		}
	}

	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			t.Run("with_enabled_database_source", func(t *testing.T) {
				root := databaseCognitionWriteFixture(t, []string{"users"})
				session := connectMCPClient(t, root)
				if err := textassets.SetActiveLocale(locale); err != nil {
					t.Fatal(err)
				}

				// First align the database entry so only Code drifts next.
				rawInit := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
				var initMaintain volumeMaintainResult
				if err := json.Unmarshal([]byte(rawInit), &initMaintain); err != nil {
					t.Fatalf("decode initial maintain: %v\n%s", err, rawInit)
				}
				if initMaintain.DatabasePlan == nil || len(initMaintain.Candidates) != 1 {
					t.Fatalf("expected one initial database candidate, got %+v", initMaintain)
				}
				dbCand := initMaintain.Candidates[0]
				initApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
					"batch_id": initMaintain.DatabasePlan.BatchID,
					"entries": []map[string]any{{
						"object_ref":   dbCand.ObjectRef,
						"candidate_id": dbCand.CandidateID,
						"new_entry":    modelAuthoredDatabaseTestEntry(dbCand.ObjectRef),
					}},
				})
				var initApply autoResult
				if err := json.Unmarshal([]byte(initApplyRaw), &initApply); err != nil {
					t.Fatalf("decode initial apply: %v\n%s", err, initApplyRaw)
				}
				if !initApply.Aligned {
					t.Fatalf("expected aligned after initial db apply: %s", initApplyRaw)
				}

				// Now modify a Code file and complete Code-only Maintain -> Update.
				writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"schema-check-code-edit\") }\n")
				codeMaintRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
				var codeMaint volumeMaintainResult
				if err := json.Unmarshal([]byte(codeMaintRaw), &codeMaint); err != nil {
					t.Fatalf("decode code maintain: %v\n%s", err, codeMaintRaw)
				}
				if codeMaint.CodePlan == nil || len(codeMaint.Candidates) != 1 {
					t.Fatalf("expected one code candidate, got %+v", codeMaint)
				}
				codeCand := codeMaint.Candidates[0]
				codeApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
					"code_batch_id": codeMaint.CodePlan.BatchID,
					"entries": []map[string]any{{
						"path":          codeCand.Path,
						"source_sha256": codeCand.SourceSHA256,
						"candidate_id":  codeCand.CandidateID,
						"new_entry":     codeCand.ExistingEntry,
					}},
				})
				var codeApply autoResult
				if err := json.Unmarshal([]byte(codeApplyRaw), &codeApply); err != nil {
					t.Fatalf("decode code apply: %v\n%s", err, codeApplyRaw)
				}
				wantApply := textassets.MustRender(locale, textassets.ContractMaintainActionApplyFinalProofDatabase, nil)
				if !codeApply.Aligned || codeApply.NextAction != wantApply {
					t.Fatalf("expected database-qualified final-proof wording, aligned=%v got=%q want=%q",
						codeApply.Aligned, codeApply.NextAction, wantApply)
				}
				for _, cmd := range requiredDBCommands {
					if !strings.Contains(codeApply.NextAction, cmd) {
						t.Fatalf("final-proof database next_action missing %q: %q", cmd, codeApply.NextAction)
					}
				}

				// check_only on aligned repository with enabled DB source must select overview.refresh.ready_database.
				checkRaw := callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true})
				var check struct {
					Assessment cognitionRefreshAssessment `json:"assessment"`
				}
				if err := json.Unmarshal([]byte(checkRaw), &check); err != nil {
					t.Fatalf("decode check_only: %v\n%s", err, checkRaw)
				}
				wantCheck, err := textassets.Message(locale, "overview.refresh.ready_database")
				if err != nil {
					t.Fatal(err)
				}
				if check.Assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview || check.Assessment.NextAction != wantCheck {
					t.Fatalf("expected ready_database check_only wording, status=%q got=%q want=%q",
						check.Assessment.RefreshStatus, check.Assessment.NextAction, wantCheck)
				}
				for _, cmd := range requiredDBCommands {
					if !strings.Contains(check.Assessment.NextAction, cmd) {
						t.Fatalf("ready_database check_only next_action missing %q: %q", cmd, check.Assessment.NextAction)
					}
				}
			})

			t.Run("without_database_source", func(t *testing.T) {
				root := buildVolumeRepo(t, true, false)
				assertCodeOnlyOriginalWording(t, root, locale)
			})

			t.Run("with_disabled_database_source_only", func(t *testing.T) {
				root := buildVolumeRepo(t, true, false)
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.DatabaseSources = []dbevidence.SourceConfig{{
					SourceID: "parked",
					Engine:   dbevidence.EngineSQLite,
					Path:     "data/app.db",
					Enabled:  false,
				}}
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				assertCodeOnlyOriginalWording(t, root, locale)
			})

			t.Run("with_disabled_mongodb_source_only", func(t *testing.T) {
				root := buildVolumeRepo(t, true, false)
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.DatabaseSources = []dbevidence.SourceConfig{{
					SourceID:      "app",
					Engine:        dbevidence.EngineMongoDB,
					Database:      "app",
					CredentialEnv: "AOCI_DB_APP_URI",
					Enabled:       false,
				}}
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				assertCodeOnlyOriginalWording(t, root, locale)
			})
		})
	}
}

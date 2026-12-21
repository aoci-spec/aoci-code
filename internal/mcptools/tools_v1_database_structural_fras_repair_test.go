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
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

func setupV1DatabaseStructuralRepairRepo(t *testing.T, tableEntries map[string]string, tableOrder []string) string {
	return setupV1DatabaseStructuralRepairRepoWithColumns(t, tableEntries, tableOrder, 0)
}

func setupV1DatabaseStructuralRepairRepoWithColumns(t *testing.T, tableEntries map[string]string, tableOrder []string, extraColumns int) string {
	t.Helper()
	root := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Locale = "en-US"
	cfg.IndexPath = "aoci.txt"
	cfg.CodeCognitionBatchEntries = 10
	cfg.CodeCognitionParallelBatches = 1
	scope := cfg.EffectiveManagedScope()
	cfg.ManagedScope = &scope
	v1 := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
	cfg.CognitionBudget = &v1
	cfg.DatabaseSources = []dbevidence.SourceConfig{{
		SourceID:              "primary",
		Engine:                dbevidence.EnginePostgreSQL,
		Database:              "app",
		Namespaces:            []string{"public"},
		CredentialEnv:         "TEST_DSN",
		ConnectTimeoutSeconds: 10,
		QueryTimeoutSeconds:   30,
		Enabled:               true,
	}}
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
	write("aoci.txt", cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: v1-db-repair-test\n"+
		"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=-\n"+
		"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta\n"+
		"#Volume: id=database kind=database path=aoci.database.txt format=table-fras-v2 depends=meta\n")
	write("aoci.meta.txt", cognition.MetaVolumeMarker+"\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n"+
		"#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n"+
		"#Object-Kinds: code=file database=table\n#S quota: C9-8≤600 C7-4≤200 C3-1≤50\n"+
		"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"+
		"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n")
	write("aoci.code.txt", cognition.CodeVolumeMarker+"\n\n===/<repository>/===\n"+
		"main.go[CD5T]: F:runs main entrypoint | R:- | A:main | S:-\n")

	var dbBody strings.Builder
	dbBody.WriteString(cognition.DatabaseMarker + "\n===Primary tables/database://primary/public/===\n")
	tables := make([]dbevidence.TableEvidence, 0, len(tableOrder))
	for _, name := range tableOrder {
		dbBody.WriteString(tableEntries[name] + "\n")
		if extraColumns > 0 {
			tables = append(tables, largeDatabaseEvidenceTable(name, extraColumns))
		} else {
			tables = append(tables, databaseEvidenceTable(name))
		}
	}
	write("aoci.database.txt", dbBody.String())
	writeDatabaseEvidenceFixture(t, root, tables)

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
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil {
		t.Fatal(err)
	}
	// Bind every database table to its current evidence and exact Entry bytes so
	// dbcognition.Assess reports cognition_current for all tables.
	initial := dbcognition.Assess(root, cfg.DatabaseSources, set, bl)
	for _, name := range tableOrder {
		ref := "database://primary/public/" + name
		var found *dbcognition.Item
		for i := range initial.Items {
			if initial.Items[i].ObjectRef == ref {
				found = &initial.Items[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("missing database assessment item for %s", ref)
		}
		if err := baseline.UpdateDatabaseCognitionBinding(bl, baseline.DatabaseCognitionBinding{
			ObjectRef:           found.ObjectRef,
			SourceID:            found.SourceID,
			EvidenceVersion:     found.EvidenceVersion,
			TableEvidenceSHA256: found.TableEvidenceSHA256,
			EntrySHA256:         dbcognition.EntrySHA256(found.CurrentEntry),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := baseline.Save(root, bl); err != nil {
		t.Fatal(err)
	}

	// Verify test setup: dbcognition is cognition_current, while volumegovernance
	// sees the structural FRAS violation and routes to authoring_required.
	checkAssess := dbcognition.Assess(root, cfg.DatabaseSources, set, bl)
	if !checkAssess.CognitionCurrent || checkAssess.Summary.Current != len(tableOrder) {
		t.Fatalf("setup must start cognition_current: %#v", checkAssess)
	}
	return root
}

func TestV1DatabaseStructuralFRASRepairViaNoArgMaintainAndScopeDatabase(t *testing.T) {
	cases := []struct {
		name      string
		badEntry  string
		wantCode  string
		goodEntry string
	}{
		{
			name:      "C3_S_60",
			badEntry:  "users[DB3T]: F:hold durable user identity | R:- | A:user identity | S:" + strings.Repeat("s", 60),
			wantCode:  machinecontract.FindingCodeFRASSTooLong,
			goodEntry: "users[DB3T]: F:hold durable user identity | R:- | A:user identity | S:retention workflow governs deletion",
		},
		{
			name:      "F_200",
			badEntry:  "users[DB5T]: F:" + strings.Repeat("f", 200) + " | R:- | A:user identity | S:-",
			wantCode:  machinecontract.FindingCodeFRASFTooLong,
			goodEntry: "users[DB5T]: F:hold durable user identity | R:- | A:user identity | S:-",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/no_arg_maintain", func(t *testing.T) {
			root := setupV1DatabaseStructuralRepairRepo(t, map[string]string{
				"orders": "orders[DB7S]: F:coordinate durable purchase lifecycle | R:- | A:order identity | S:transitions commit with payment effects",
				"users":  tc.badEntry,
			}, []string{"orders", "users"})
			client := connectMCPClient(t, root)

			// 1. Governance facts & overview check_only must report unaligned / authoring_required.
			loaded, fail := loadCognitionCtx(root)
			if fail != nil {
				t.Fatalf("loadCognitionCtx failed: %+v", fail)
			}
			facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
			if err != nil {
				t.Fatal(err)
			}
			if facts.GovernanceAligned || facts.Result != volumegovernance.ResultAuthoringRequired {
				t.Fatalf("governance facts must be unaligned authoring_required: aligned=%t result=%q findings=%+v", facts.GovernanceAligned, facts.Result, facts.Findings)
			}

			// 2. No-argument aoci_maintain must issue the Database repair candidate
			//    without database_candidate_batch_issue_failed.
			mRaw := callVolumeTool(t, client, "aoci_maintain", map[string]any{})
			var maintain volumeMaintainResult
			if err := json.Unmarshal([]byte(mRaw), &maintain); err != nil {
				t.Fatalf("unmarshal no-arg maintain: %v\n%s", err, mRaw)
			}
			if maintain.Status != autoStatusRepairRequired || maintain.Result != volumegovernance.ResultAuthoringRequired ||
				maintain.Aligned || maintain.DatabasePlan == nil || maintain.DatabasePlan.BatchID == "" ||
				len(maintain.Candidates) != 1 || maintain.Candidates[0].Domain != cognition.ScopeDatabase ||
				maintain.Candidates[0].ObjectRef != "database://primary/public/users" ||
				maintain.Candidates[0].Change != cognition.ImpactChangeUpdate {
				t.Fatalf("no-arg maintain did not issue Database structural repair batch: %s", mRaw)
			}
			foundCode := false
			for _, f := range maintain.Governance.Findings {
				if f.Code == tc.wantCode && f.Domain == cognition.ScopeDatabase && f.Target == "database://primary/public/users" {
					foundCode = true
				}
			}
			if !foundCode {
				t.Fatalf("no-arg maintain missing %s finding: %s", tc.wantCode, mRaw)
			}

			// 3. Submitting a still-oversized rewrite must fail closed with zero writes.
			dbBefore := readCodeBatchFormalAsset(t, root, "aoci.database.txt")
			blBefore := readCodeBatchFormalAsset(t, root, filepath.Join(".aoci", "baseline.json"))
			badRaw := callVolumeTool(t, client, "aoci_update_entry", map[string]any{
				"batch_id": maintain.DatabasePlan.BatchID,
				"entries": []map[string]any{{
					"object_ref":   "database://primary/public/users",
					"candidate_id": maintain.Candidates[0].CandidateID,
					"new_entry":    tc.badEntry,
				}},
			})
			var badRes autoResult
			if err := json.Unmarshal([]byte(badRaw), &badRes); err != nil {
				t.Fatalf("unmarshal rejected apply: %v\n%s", err, badRaw)
			}
			if badRes.Status != autoStatusRepairRequired || badRes.Applied != 0 || badRes.FormalWritesStarted {
				t.Fatalf("still-oversized database rewrite must be rejected zero-write: %s", badRaw)
			}
			assertCodeBatchFormalAssetUnchanged(t, root, "aoci.database.txt", dbBefore)
			assertCodeBatchFormalAssetUnchanged(t, root, filepath.Join(".aoci", "baseline.json"), blBefore)

			// 4. Submitting a compliant rewrite applies and reaches aligned terminal_proof.
			applied := applyVolumeBatch(t, client, map[string]any{
				"batch_id": maintain.DatabasePlan.BatchID,
				"entries": []map[string]any{{
					"object_ref":   "database://primary/public/users",
					"candidate_id": maintain.Candidates[0].CandidateID,
					"new_entry":    tc.goodEntry,
				}},
			})
			if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 1 ||
				applied.TerminalProof == nil || !applied.TerminalProof.Aligned ||
				!applied.TerminalProof.CheckPassed || !applied.TerminalProof.GuideComplete {
				t.Fatalf("compliant database repair did not reach aligned terminal_proof: %+v", applied)
			}

			// 5. Subsequent no-arg and scope=database Maintain both report aligned.
			afterNoArgRaw := callVolumeTool(t, client, "aoci_maintain", map[string]any{})
			var afterNoArg volumeMaintainResult
			if err := json.Unmarshal([]byte(afterNoArgRaw), &afterNoArg); err != nil {
				t.Fatalf("unmarshal after no-arg maintain: %v\n%s", err, afterNoArgRaw)
			}
			if afterNoArg.Status != autoStatusApplied || !afterNoArg.Aligned {
				t.Fatalf("no-arg maintain after repair must be aligned: %s", afterNoArgRaw)
			}
			afterScopeDBRaw := callVolumeTool(t, client, "aoci_maintain", map[string]any{"scope": cognition.ScopeDatabase})
			var afterScopeDB databaseMaintainResult
			if err := json.Unmarshal([]byte(afterScopeDBRaw), &afterScopeDB); err != nil {
				t.Fatalf("unmarshal after scope=database maintain: %v\n%s", err, afterScopeDBRaw)
			}
			if afterScopeDB.Status != autoStatusApplied || !afterScopeDB.Aligned {
				t.Fatalf("scope=database maintain after repair must be aligned: %s", afterScopeDBRaw)
			}
		})

		t.Run(tc.name+"/scope_database", func(t *testing.T) {
			root := setupV1DatabaseStructuralRepairRepo(t, map[string]string{
				"orders": "orders[DB7S]: F:coordinate durable purchase lifecycle | R:- | A:order identity | S:transitions commit with payment effects",
				"users":  tc.badEntry,
			}, []string{"orders", "users"})
			// Plant an AtomicWriteCAS exchange leftover beside aoci.database.txt to
			// prove scope="database" preserves its read-only / no-exchange-settlement
			// contract even while detecting and issuing structural FRAS repairs.
			swapPath := filepath.Join(root, "aoci.database.txt.aoci-cas.swap")
			intentPath := filepath.Join(root, "aoci.database.txt.aoci-cas.intent")
			dbBytes := readCodeBatchFormalAsset(t, root, "aoci.database.txt")
			if err := os.WriteFile(swapPath, dbBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(intentPath, []byte(`{"version":1,"target":"aoci.database.txt"}`), 0o644); err != nil {
				t.Fatal(err)
			}

			client := connectMCPClient(t, root)
			raw := callVolumeTool(t, client, "aoci_maintain", map[string]any{"scope": cognition.ScopeDatabase})
			var maintain databaseMaintainResult
			if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
				t.Fatalf("unmarshal scope=database maintain: %v\n%s", err, raw)
			}
			if maintain.Status != autoStatusRepairRequired || maintain.Aligned ||
				maintain.Plan == nil || maintain.Plan.BatchID == "" ||
				maintain.Plan.TargetCount != 1 || len(maintain.Plan.Candidates) != 1 ||
				maintain.Plan.Candidates[0].ObjectRef != "database://primary/public/users" ||
				maintain.Plan.Candidates[0].CognitionState != machinecontract.DatabaseCognitionStale ||
				maintain.Metrics.SemanticFiles != 1 {
				t.Fatalf("scope=database maintain must block alignment and issue repair candidate: %s", raw)
			}
			wantFinding := tc.wantCode + ": database://primary/public/users"
			if !containsString(maintain.Findings, wantFinding) {
				t.Fatalf("scope=database maintain findings = %v, want %q", maintain.Findings, wantFinding)
			}
			// Exchange files must remain untouched by scope="database".
			if _, err := os.Stat(swapPath); err != nil {
				t.Fatalf("scope=database must not settle swap exchange file: %v", err)
			}
			if _, err := os.Stat(intentPath); err != nil {
				t.Fatalf("scope=database must not settle intent exchange file: %v", err)
			}

			// Remove the synthetic exchange leftovers before applying so the normal
			// guarded write path proceeds cleanly.
			_ = os.Remove(swapPath)
			_ = os.Remove(intentPath)

			applied := applyVolumeBatch(t, client, map[string]any{
				"batch_id": maintain.Plan.BatchID,
				"entries": []map[string]any{{
					"object_ref":   maintain.Plan.Candidates[0].ObjectRef,
					"candidate_id": maintain.Plan.Candidates[0].CandidateID,
					"new_entry":    tc.goodEntry,
				}},
			})
			if applied.Status != autoStatusApplied || !applied.Aligned || applied.Applied != 1 ||
				applied.TerminalProof == nil || !applied.TerminalProof.Aligned ||
				!applied.TerminalProof.CheckPassed || !applied.TerminalProof.GuideComplete {
				t.Fatalf("scope=database repair apply did not reach aligned terminal_proof: %+v", applied)
			}

			afterRaw := callVolumeTool(t, client, "aoci_maintain", map[string]any{"scope": cognition.ScopeDatabase})
			var after databaseMaintainResult
			if err := json.Unmarshal([]byte(afterRaw), &after); err != nil {
				t.Fatalf("unmarshal post-repair scope=database: %v\n%s", err, afterRaw)
			}
			if after.Status != autoStatusApplied || !after.Aligned || len(after.Findings) != 0 {
				t.Fatalf("scope=database must report aligned after repair: %s", afterRaw)
			}
		})
	}
}

func TestScopeDatabaseStructuralFRASPreservedUnderTransportBudgetCut(t *testing.T) {
	// Two tables both violate v1 S quota while cognition_current. Tight transport
	// budget forces the binary-search cut loop in handleDatabaseMaintainWithSession
	// to re-invoke PreparePlanWithTargets with mid=1; both batches must carry the
	// extra structural repair targets until aligned.
	root := setupV1DatabaseStructuralRepairRepoWithColumns(t, map[string]string{
		"orders": "orders[DB3T]: F:coordinate durable purchase lifecycle | R:- | A:order identity | S:" + strings.Repeat("o", 60),
		"users":  "users[DB3T]: F:hold durable user identity | R:- | A:user identity | S:" + strings.Repeat("u", 60),
	}, []string{"orders", "users"}, 24)

	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetMaintainTransportBudgetBytes(machinecontract.MaintainTransportBudgetBytesMin); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}

	goodEntries := map[string]string{
		"database://primary/public/orders": "orders[DB3T]: F:coordinate durable purchase lifecycle | R:- | A:order identity | S:transitions commit with payment",
		"database://primary/public/users":  "users[DB3T]: F:hold durable user identity | R:- | A:user identity | S:retention governs deletion",
	}

	client := connectMCPClient(t, root)
	repaired := map[string]bool{}
	for round := 0; round < 3; round++ {
		raw := callVolumeTool(t, client, "aoci_maintain", map[string]any{"scope": cognition.ScopeDatabase})
		var maintain databaseMaintainResult
		if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
			t.Fatalf("round %d unmarshal: %v\n%s", round, err, raw)
		}
		if maintain.Aligned {
			break
		}
		if maintain.Status != autoStatusRepairRequired || maintain.Plan == nil || len(maintain.Plan.Candidates) == 0 {
			t.Fatalf("round %d expected repair_required with candidates: %s", round, raw)
		}
		if round == 0 && maintain.Plan.TargetCount != 1 {
			t.Fatalf("round 0 expected transport cut to 1 target, got %d (remaining=%d)", maintain.Plan.TargetCount, maintain.Plan.Remaining)
		}
		entries := make([]map[string]any, 0, len(maintain.Plan.Candidates))
		for _, c := range maintain.Plan.Candidates {
			repaired[c.ObjectRef] = true
			entries = append(entries, map[string]any{
				"object_ref":   c.ObjectRef,
				"candidate_id": c.CandidateID,
				"new_entry":    goodEntries[c.ObjectRef],
			})
		}
		applied := applyVolumeBatch(t, client, map[string]any{
			"batch_id": maintain.Plan.BatchID,
			"entries":  entries,
		})
		if applied.Status != autoStatusApplied {
			t.Fatalf("round %d apply failed: %+v", round, applied)
		}
		if len(repaired) == 1 && applied.Aligned {
			t.Fatalf("repo must not report aligned while second database table still violates S quota: %+v", applied)
		}
		if len(repaired) == 2 && (!applied.Aligned || applied.TerminalProof == nil || !applied.TerminalProof.Aligned) {
			t.Fatalf("final repair must reach aligned terminal_proof: %+v", applied)
		}
	}
	if len(repaired) != 2 {
		t.Fatalf("expected both database tables to be repaired, repaired=%v", repaired)
	}
}

func TestParallelCodeSiblingApplyCountsDatabaseStructuralFRASRemaining(t *testing.T) {
	// v1 repo with one cognition_current Database table carrying fras_s_too_long
	// plus two new Code files under parallel batching (batch_entries=1,
	// parallel_batches=2). Both Code sibling Applies must report remaining=1
	// (not 0) while the Database structural FRAS repair target is still unissued.
	root := setupV1DatabaseStructuralRepairRepo(t, map[string]string{
		"users": "users[DB3T]: F:hold durable user identity | R:- | A:user identity | S:" + strings.Repeat("s", 60),
	}, []string{"users"})

	cfg, err := config.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CodeCognitionBatchEntries = 1
	cfg.CodeCognitionParallelBatches = 2
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct{ rel, body string }{
		{"alpha.go", "package main\nfunc alpha() {}\n"},
		{"beta.go", "package main\nfunc beta() {}\n"},
	} {
		if err := os.WriteFile(filepath.Join(root, file.rel), []byte(file.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	client := connectMCPClient(t, root)
	mRaw := callVolumeTool(t, client, "aoci_maintain", map[string]any{})
	var m1 volumeMaintainResult
	if err := json.Unmarshal([]byte(mRaw), &m1); err != nil {
		t.Fatalf("unmarshal maintain: %v\n%s", err, mRaw)
	}
	if m1.CodePlan == nil || m1.CodePlan.LogicalPlan == "" || len(m1.CodePlan.Siblings) != 1 {
		t.Fatalf("expected 1 additional parallel Code sibling: %s", mRaw)
	}
	if m1.Batch.TotalTargets != 3 || m1.Batch.Remaining != 1 {
		t.Fatalf("maintain total_targets=%d remaining=%d, want 3 and 1: %s", m1.Batch.TotalTargets, m1.Batch.Remaining, mRaw)
	}

	// Apply sibling 1.
	cand1 := m1.Candidates[0]
	apply1 := applyVolumeBatch(t, client, map[string]any{
		"code_batch_id": m1.CodePlan.BatchID,
		"entries": []map[string]any{{
			"path":          cand1.Path,
			"candidate_id":  cand1.CandidateID,
			"source_sha256": cand1.SourceSHA256,
			"new_entry":     cand1.Path + "[CD5T]: F:helper file " + cand1.Path + " | R:- | A:- | S:-",
		}},
	})
	if apply1.Status != autoStatusApplied || apply1.Aligned || apply1.Remaining != 1 {
		t.Fatalf("sibling 1 apply must report aligned=false remaining=1 while Database structural repair remains: %+v", apply1)
	}

	// Fetch sibling 2 by batch_id and apply it.
	var sibling2ID string
	for _, s := range m1.CodePlan.Siblings {
		if s.BatchID != m1.CodePlan.BatchID {
			sibling2ID = s.BatchID
			break
		}
	}
	if sibling2ID == "" {
		t.Fatalf("missing second sibling batch_id in %+v", m1.CodePlan.Siblings)
	}
	m2Raw := callVolumeTool(t, client, "aoci_maintain", map[string]any{"batch_id": sibling2ID})
	var m2 volumeMaintainResult
	if err := json.Unmarshal([]byte(m2Raw), &m2); err != nil {
		t.Fatalf("unmarshal sibling 2: %v\n%s", err, m2Raw)
	}
	cand2 := m2.Candidates[0]
	apply2 := applyVolumeBatch(t, client, map[string]any{
		"code_batch_id": m2.CodePlan.BatchID,
		"entries": []map[string]any{{
			"path":          cand2.Path,
			"candidate_id":  cand2.CandidateID,
			"source_sha256": cand2.SourceSHA256,
			"new_entry":     cand2.Path + "[CD5T]: F:helper file " + cand2.Path + " | R:- | A:- | S:-",
		}},
	})
	hasDBFinding := false
	for _, f := range apply2.Findings {
		if strings.Contains(f.Message, "fras_s_too_long: database://primary/public/users") ||
			strings.Contains(f.Cause, "fras_s_too_long: database://primary/public/users") {
			hasDBFinding = true
			break
		}
	}
	if apply2.Status != autoStatusApplied || apply2.Aligned || apply2.Remaining != 1 || !hasDBFinding {
		t.Fatalf("sibling 2 apply must report aligned=false remaining=1 with Database structural finding: %+v", apply2)
	}

	// Next Maintain issues the Database structural FRAS repair batch, and applying
	// a compliant rewrite finishes aligned.
	m3Raw := callVolumeTool(t, client, "aoci_maintain", map[string]any{})
	var m3 volumeMaintainResult
	if err := json.Unmarshal([]byte(m3Raw), &m3); err != nil {
		t.Fatalf("unmarshal db repair maintain: %v\n%s", err, m3Raw)
	}
	if m3.DatabasePlan == nil || len(m3.Candidates) != 1 || m3.Candidates[0].ObjectRef != "database://primary/public/users" {
		t.Fatalf("expected Database repair batch after Code siblings finish: %s", m3Raw)
	}
	apply3 := applyVolumeBatch(t, client, map[string]any{
		"batch_id": m3.DatabasePlan.BatchID,
		"entries": []map[string]any{{
			"object_ref":   m3.Candidates[0].ObjectRef,
			"candidate_id": m3.Candidates[0].CandidateID,
			"new_entry":    "users[DB3T]: F:hold durable user identity | R:- | A:user identity | S:retention governs deletion",
		}},
	})
	if apply3.Status != autoStatusApplied || !apply3.Aligned || apply3.Remaining != 0 ||
		apply3.TerminalProof == nil || !apply3.TerminalProof.Aligned {
		t.Fatalf("final Database repair must reach aligned terminal_proof: %+v", apply3)
	}
}

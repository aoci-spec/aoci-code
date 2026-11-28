package mcptools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func largeDatabaseEvidenceTable(name string, columnCount int) dbevidence.TableEvidence {
	cols := make([]dbevidence.Column, 0, columnCount+1)
	cols = append(cols, dbevidence.Column{
		Ordinal: 1, Name: "id", NativeType: "bigint", CanonicalType: "bigint", Nullable: false,
	})
	for i := 1; i <= columnCount; i++ {
		defExpr := fmt.Sprintf("'durable-domain-attribute-%03d-%s'", i, name)
		cols = append(cols, dbevidence.Column{
			Ordinal:           i + 1,
			Name:              fmt.Sprintf("business_attribute_%03d_descriptor", i),
			NativeType:        "character varying(255)",
			CanonicalType:     "varchar",
			Nullable:          i%2 == 0,
			DefaultExpression: &defExpr,
		})
	}
	return dbevidence.TableEvidence{
		Version:           dbevidence.EvidenceVersion,
		ObjectRef:         "database://primary/public/" + name,
		Engine:            dbevidence.EnginePostgreSQL,
		SourceID:          "primary",
		Database:          "app",
		Namespace:         "public",
		Name:              name,
		Kind:              "base_table",
		Columns:           cols,
		PrimaryKey:        &dbevidence.KeyConstraint{Name: name + "_pkey", Columns: []string{"id"}},
		UniqueConstraints: []dbevidence.KeyConstraint{},
		ForeignKeys:       []dbevidence.ForeignKey{},
		Checks:            []dbevidence.CheckConstraint{},
		Indexes:           []dbevidence.Index{},
	}
}

func databaseBudgetFixture(t *testing.T, tables []dbevidence.TableEvidence, transportBudget, evidenceBytes int) string {
	t.Helper()
	root := buildVolumeRepo(t, true, true)
	if err := os.WriteFile(filepath.Join(root, "aoci.database.txt"), []byte(cognition.DatabaseMarker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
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
	if transportBudget > 0 {
		if err := cfg.SetMaintainTransportBudgetBytes(transportBudget); err != nil {
			t.Fatal(err)
		}
	}
	if evidenceBytes > 0 {
		cfg.DatabaseCognitionBatchEvidenceBytes = evidenceBytes
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	writeDatabaseEvidenceFixture(t, root, tables)
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	return root
}

func authoredEntryForTable(objectRef string) string {
	name := objectRef[strings.LastIndexByte(objectRef, '/')+1:]
	return fmt.Sprintf("%s[DB7S]: F:store durable %s records | R:- | A:id | S:mutations preserve primary key boundary", name, name)
}

func TestDatabaseMaintainVolumeCapsResponseToTransportBudgetAndCompletesAllTables(t *testing.T) {
	const tableCount = 12
	tables := make([]dbevidence.TableEvidence, 0, tableCount)
	for i := 0; i < tableCount; i++ {
		// ~16 columns each (~3.3 KiB canonical evidence), so 12 tables (~40 KiB)
		// fit under the 64 KiB evidence limit while overflowing the 24 KiB team
		// transport budget unless Maintain cuts the Database batch by wire bytes.
		tables = append(tables, largeDatabaseEvidenceTable(fmt.Sprintf("entity_%02d", i), 16))
	}
	budget := machinecontract.MaintainTransportBudgetBytesDefault
	root := databaseBudgetFixture(t, tables, budget, 0)
	session := connectMCPClient(t, root)

	authored := map[string]bool{}
	rounds := 0
	for {
		raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		if len(raw) > budget {
			t.Fatalf("round %d: Database Maintain response %d bytes exceeds transport budget %d", rounds+1, len(raw), budget)
		}
		var maintain volumeMaintainResult
		if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
			t.Fatalf("round %d: decode maintain: %v", rounds+1, err)
		}
		if maintain.Aligned {
			break
		}
		rounds++
		if rounds > tableCount {
			t.Fatalf("did not converge within %d rounds (authored=%d)", tableCount, len(authored))
		}
		if maintain.DatabasePlan == nil || len(maintain.Candidates) == 0 {
			t.Fatalf("round %d: expected Database candidates, got %#v", rounds, maintain)
		}
		if maintain.Batch.TransportBudgetBytes != budget {
			t.Fatalf("round %d: transport_budget_bytes=%d, want %d", rounds, maintain.Batch.TransportBudgetBytes, budget)
		}
		if maintain.Batch.TransportBudgetExceeded || strings.Contains(raw, `"transport_budget_exceeded"`) {
			t.Fatalf("round %d: within-budget batch must omit transport_budget_exceeded", rounds)
		}
		if rounds == 1 && len(maintain.Candidates) >= tableCount {
			t.Fatalf("round 1: expected transport budget to split %d tables, got all %d in %d bytes", tableCount, len(maintain.Candidates), len(raw))
		}
		entries := make([]map[string]any, 0, len(maintain.Candidates))
		for _, candidate := range maintain.Candidates {
			authored[candidate.ObjectRef] = true
			entries = append(entries, map[string]any{
				"object_ref":   candidate.ObjectRef,
				"candidate_id": candidate.CandidateID,
				"new_entry":    authoredEntryForTable(candidate.ObjectRef),
			})
		}
		applyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"batch_id": maintain.DatabasePlan.BatchID,
			"entries":  entries,
		})
		var applied autoResult
		if err := json.Unmarshal([]byte(applyRaw), &applied); err != nil {
			t.Fatalf("round %d: decode apply: %v", rounds, err)
		}
		if applied.Status != autoStatusApplied || applied.Applied != len(entries) {
			t.Fatalf("round %d: apply failed: %#v", rounds, applied)
		}
	}
	if rounds < 2 {
		t.Fatalf("expected multiple transport-bounded batches, completed in %d round(s)", rounds)
	}
	if len(authored) != tableCount {
		t.Fatalf("authored %d tables, want %d", len(authored), tableCount)
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeDatabase].ObjectCount != tableCount {
		t.Fatalf("Database Volume missing authored tables: count=%d err=%v", set.Volumes[cognition.ScopeDatabase].ObjectCount, err)
	}
}

func TestDatabaseMaintainSingleOversizedTableShipsCompleteWithMarker(t *testing.T) {
	// 120 columns produces ~28 KiB of canonical Table Evidence: larger than the
	// 24 KiB transport budget while still below the 64 KiB evidence ceiling.
	const oversizedCols = 120
	tables := []dbevidence.TableEvidence{
		largeDatabaseEvidenceTable("a_huge_table", oversizedCols),
		largeDatabaseEvidenceTable("b_small_table", 2),
	}
	budget := machinecontract.MaintainTransportBudgetBytesDefault
	root := databaseBudgetFixture(t, tables, budget, 0)
	session := connectMCPClient(t, root)

	firstRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	var first volumeMaintainResult
	if err := json.Unmarshal([]byte(firstRaw), &first); err != nil {
		t.Fatal(err)
	}
	if len(firstRaw) <= budget {
		t.Fatalf("fixture setup failed: single oversized table response was %d bytes <= budget %d", len(firstRaw), budget)
	}
	if first.DatabasePlan == nil || len(first.Candidates) != 1 || first.Candidates[0].ObjectRef != "database://primary/public/a_huge_table" {
		t.Fatalf("expected single oversized table alone, got %d candidates: %#v", len(first.Candidates), first.Candidates)
	}
	if len(first.DatabasePlan.Candidates) != 1 || len(first.DatabasePlan.Candidates[0].EvidenceBundle.TableEvidence.Columns) != oversizedCols+1 {
		t.Fatalf("oversized table evidence must ship complete: cols=%d want=%d",
			len(first.DatabasePlan.Candidates[0].EvidenceBundle.TableEvidence.Columns), oversizedCols+1)
	}
	if first.Batch.TransportBudgetBytes != budget || !first.Batch.TransportBudgetExceeded {
		t.Fatalf("oversized single table must set transport_budget_bytes=%d and transport_budget_exceeded=true, got %+v", budget, first.Batch)
	}
	if first.Batch.Remaining != 1 || !first.Batch.ContinuationRequired {
		t.Fatalf("expected remaining=1 continuation_required=true after single oversized table, got %+v", first.Batch)
	}

	applyFirst := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
		"batch_id": first.DatabasePlan.BatchID,
		"entries": []map[string]any{{
			"object_ref":   first.Candidates[0].ObjectRef,
			"candidate_id": first.Candidates[0].CandidateID,
			"new_entry":    authoredEntryForTable(first.Candidates[0].ObjectRef),
		}},
	})
	var appliedFirst autoResult
	if err := json.Unmarshal([]byte(applyFirst), &appliedFirst); err != nil || appliedFirst.Status != autoStatusApplied {
		t.Fatalf("failed to apply oversized table: %s err=%v", applyFirst, err)
	}

	secondRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	var second volumeMaintainResult
	if err := json.Unmarshal([]byte(secondRaw), &second); err != nil {
		t.Fatal(err)
	}
	if len(secondRaw) > budget {
		t.Fatalf("second table response %d bytes exceeds budget %d", len(secondRaw), budget)
	}
	if len(second.Candidates) != 1 || second.Candidates[0].ObjectRef != "database://primary/public/b_small_table" {
		t.Fatalf("expected second small table, got %#v", second.Candidates)
	}
	if second.Batch.TransportBudgetExceeded || strings.Contains(secondRaw, `"transport_budget_exceeded"`) {
		t.Fatalf("within-budget second table must omit transport_budget_exceeded: %+v", second.Batch)
	}
}

func TestDatabaseMaintainExplicitScopeRespectsTransportBudget(t *testing.T) {
	t.Run("multi_table_capped", func(t *testing.T) {
		const tableCount = 10
		tables := make([]dbevidence.TableEvidence, 0, tableCount)
		for i := 0; i < tableCount; i++ {
			tables = append(tables, largeDatabaseEvidenceTable(fmt.Sprintf("explicit_%02d", i), 16))
		}
		budget := machinecontract.MaintainTransportBudgetBytesDefault
		root := databaseBudgetFixture(t, tables, budget, 0)

		rounds := 0
		for {
			res := handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase)
			raw := resText(t, res)
			if len(raw) > budget {
				t.Fatalf("round %d: explicit scope=database response %d bytes exceeds budget %d", rounds+1, len(raw), budget)
			}
			maintain := decodeDatabaseMaintain(t, res)
			if maintain.Aligned {
				break
			}
			rounds++
			if rounds > tableCount || maintain.Plan == nil || len(maintain.Plan.Candidates) == 0 {
				t.Fatalf("round %d: unexpected explicit maintain result: %#v", rounds, maintain)
			}
			if maintain.TransportBudgetBytes != budget || maintain.TransportBudgetExceeded {
				t.Fatalf("round %d: unexpected budget markers: bytes=%d exceeded=%v", rounds, maintain.TransportBudgetBytes, maintain.TransportBudgetExceeded)
			}
			input := make([]updateEntryItemIn, 0, len(maintain.Plan.Candidates))
			for _, candidate := range maintain.Plan.Candidates {
				input = append(input, updateEntryItemIn{
					ObjectRef:   candidate.ObjectRef,
					CandidateID: candidate.CandidateID,
					BatchID:     maintain.Plan.BatchID,
					NewEntry:    authoredEntryForTable(candidate.ObjectRef),
				})
			}
			applied := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", input))
			if applied.Status != autoStatusApplied {
				t.Fatalf("round %d: apply failed: %#v", rounds, applied)
			}
		}
		if rounds < 2 {
			t.Fatalf("expected explicit scope=database to split across batches, got %d round(s)", rounds)
		}
	})

	t.Run("single_oversized_table", func(t *testing.T) {
		tables := []dbevidence.TableEvidence{
			largeDatabaseEvidenceTable("a_huge_explicit", 120),
			largeDatabaseEvidenceTable("b_small_explicit", 2),
		}
		budget := machinecontract.MaintainTransportBudgetBytesDefault
		root := databaseBudgetFixture(t, tables, budget, 0)

		res := handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase)
		raw := resText(t, res)
		maintain := decodeDatabaseMaintain(t, res)
		if len(raw) <= budget {
			t.Fatalf("fixture did not exceed budget: len=%d budget=%d", len(raw), budget)
		}
		if maintain.Plan == nil || maintain.Plan.TargetCount != 1 || maintain.Plan.Candidates[0].ObjectRef != "database://primary/public/a_huge_explicit" {
			t.Fatalf("expected 1 oversized table, got %#v", maintain.Plan)
		}
		if maintain.TransportBudgetBytes != budget || !maintain.TransportBudgetExceeded {
			t.Fatalf("expected transport_budget_bytes=%d and transport_budget_exceeded=true, got bytes=%d exceeded=%v",
				budget, maintain.TransportBudgetBytes, maintain.TransportBudgetExceeded)
		}
	})
}

func TestDatabaseMaintainEvidenceBytesRemainsSecondUpperBound(t *testing.T) {
	tables := make([]dbevidence.TableEvidence, 0, 14)
	for i := 0; i < 14; i++ {
		tables = append(tables, largeDatabaseEvidenceTable(fmt.Sprintf("bounded_%02d", i), 18))
	}
	evidenceCap := machinecontract.DatabaseCognitionBatchEvidenceBytesMin
	root := databaseBudgetFixture(t, tables, machinecontract.MaintainTransportBudgetBytesMax, evidenceCap)
	session := connectMCPClient(t, root)

	raw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	var maintain volumeMaintainResult
	if err := json.Unmarshal([]byte(raw), &maintain); err != nil {
		t.Fatal(err)
	}
	if maintain.DatabasePlan == nil || len(maintain.Candidates) == 0 || len(maintain.Candidates) >= len(tables) {
		t.Fatalf("evidence limit did not bound batch under wide transport budget: included=%d total=%d",
			len(maintain.Candidates), len(tables))
	}
	if maintain.DatabasePlan.EvidenceBytes > evidenceCap {
		t.Fatalf("database_plan.evidence_bytes=%d exceeds configured limit %d",
			maintain.DatabasePlan.EvidenceBytes, evidenceCap)
	}
	if maintain.Batch.TransportBudgetExceeded {
		t.Fatalf("within-budget response must not set transport_budget_exceeded")
	}
}

func TestDatabaseMaintainExplicitScope82SmallTablesFitsBudgetAndAligned(t *testing.T) {
	const tableCount = 82
	tables := make([]dbevidence.TableEvidence, 0, tableCount)
	for i := 0; i < tableCount; i++ {
		tables = append(tables, largeDatabaseEvidenceTable(fmt.Sprintf("tbl_%02d", i), 2))
	}
	budget := machinecontract.MaintainTransportBudgetBytesDefault
	root := databaseBudgetFixture(t, tables, budget, 0)

	// 1. Authoring round 1: 82 small tables must bound database_cognition.items
	//    so multiple tables fit within 24 KiB without falsely marking single-table overflow.
	firstRes := handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase)
	firstRaw := resText(t, firstRes)
	if len(firstRaw) > budget {
		t.Fatalf("round 1 explicit scope=database response %d bytes exceeds budget %d", len(firstRaw), budget)
	}
	first := decodeDatabaseMaintain(t, firstRes)
	if first.Plan == nil || first.Plan.TargetCount < 2 {
		t.Fatalf("expected multiple small tables per batch under %d B budget, got plan=%#v", budget, first.Plan)
	}
	if first.TransportBudgetExceeded || strings.Contains(firstRaw, `"transport_budget_exceeded"`) {
		t.Fatalf("within-budget 82-table batch must omit transport_budget_exceeded")
	}
	if first.Assessment.Summary.Missing != tableCount {
		t.Fatalf("summary.missing=%d, want %d", first.Assessment.Summary.Missing, tableCount)
	}
	var firstWire map[string]any
	if err := json.Unmarshal([]byte(firstRaw), &firstWire); err != nil {
		t.Fatal(err)
	}
	trunc, _ := firstWire["list_truncation"].(map[string]any)
	totals, _ := trunc["totals"].(map[string]any)
	if totals == nil || int(totals["database_cognition.items"].(float64)) != tableCount {
		t.Fatalf("round 1 missing list_truncation total for database_cognition.items: %v", firstWire["list_truncation"])
	}

	// 2. Roll through every batch to aligned, verifying every round stays <= budget.
	authored := map[string]bool{}
	plan := first.Plan
	for rounds := 1; plan != nil; rounds++ {
		if rounds > tableCount {
			t.Fatalf("did not converge within %d rounds", tableCount)
		}
		input := make([]updateEntryItemIn, 0, len(plan.Candidates))
		for _, candidate := range plan.Candidates {
			if authored[candidate.ObjectRef] {
				t.Fatalf("duplicate table delivered: %s", candidate.ObjectRef)
			}
			authored[candidate.ObjectRef] = true
			input = append(input, updateEntryItemIn{
				ObjectRef:   candidate.ObjectRef,
				CandidateID: candidate.CandidateID,
				BatchID:     plan.BatchID,
				NewEntry:    authoredEntryForTable(candidate.ObjectRef),
			})
		}
		applied := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", input))
		if applied.Status != autoStatusApplied {
			t.Fatalf("round %d apply failed: %#v", rounds, applied)
		}
		nextRes := handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase)
		nextRaw := resText(t, nextRes)
		if len(nextRaw) > budget {
			t.Fatalf("round %d+1 explicit scope=database response %d bytes exceeds budget %d", rounds, len(nextRaw), budget)
		}
		next := decodeDatabaseMaintain(t, nextRes)
		if next.Aligned {
			// 3. Aligned no-candidate response must fold current items and fit <= budget.
			if next.Assessment.Summary.Current != tableCount {
				t.Fatalf("aligned summary.current=%d, want %d", next.Assessment.Summary.Current, tableCount)
			}
			if len(next.Assessment.Items) != 0 {
				t.Fatalf("aligned response should fold current items, got %d items", len(next.Assessment.Items))
			}
			if next.TransportBudgetExceeded || strings.Contains(nextRaw, `"transport_budget_exceeded"`) {
				t.Fatalf("within-budget aligned response must omit transport_budget_exceeded")
			}
			var alignedWire map[string]any
			if err := json.Unmarshal([]byte(nextRaw), &alignedWire); err != nil {
				t.Fatal(err)
			}
			at, _ := alignedWire["list_truncation"].(map[string]any)
			atot, _ := at["totals"].(map[string]any)
			if atot == nil || int(atot["database_cognition.items"].(float64)) != tableCount {
				t.Fatalf("aligned response missing list_truncation total: %v", alignedWire["list_truncation"])
			}
			plan = nil
			break
		}
		plan = next.Plan
	}
	if len(authored) != tableCount {
		t.Fatalf("authored %d tables, want %d", len(authored), tableCount)
	}

	// 4. Blocked no-candidate response (82 orphans after emptying snapshot) must also stay <= budget.
	writeDatabaseEvidenceFixture(t, root, []dbevidence.TableEvidence{})
	blockedRes := handleDatabaseMaintain(root, "test-version", cognition.ScopeDatabase)
	blockedRaw := resText(t, blockedRes)
	if len(blockedRaw) > budget {
		t.Fatalf("blocked 82-orphan explicit scope=database response %d bytes exceeds budget %d", len(blockedRaw), budget)
	}
	blocked := decodeDatabaseMaintain(t, blockedRes)
	if blocked.Status != autoStatusStopped || blocked.Plan != nil || blocked.Assessment.Summary.Orphan != tableCount {
		t.Fatalf("unexpected blocked orphan result: status=%s plan=%v orphans=%d", blocked.Status, blocked.Plan, blocked.Assessment.Summary.Orphan)
	}
	var blockedWire map[string]any
	if err := json.Unmarshal([]byte(blockedRaw), &blockedWire); err != nil {
		t.Fatal(err)
	}
	bt, _ := blockedWire["list_truncation"].(map[string]any)
	btot, _ := bt["totals"].(map[string]any)
	if btot == nil || int(btot["database_cognition.items"].(float64)) != tableCount || int(btot["findings"].(float64)) != tableCount {
		t.Fatalf("blocked response missing list_truncation totals: %v", blockedWire["list_truncation"])
	}
}

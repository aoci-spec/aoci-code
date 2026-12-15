package volumegovernance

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
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestFourLegalVolumeLayoutsAreGovernanceAligned(t *testing.T) {
	for _, test := range []struct {
		name        string
		code        bool
		database    bool
		wantDomains int
	}{
		{"root_meta", false, false, 0},
		{"code_only", true, false, 1},
		{"database_only", false, true, 1},
		{"code_database", true, true, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, cfg := alignedFixture(t, test.code, test.database)
			set, err := cognition.Load(root, cfg.IndexPath)
			if err != nil {
				t.Fatal(err)
			}
			facts, err := Assess(root, cfg, set)
			if err != nil {
				t.Fatal(err)
			}
			if !facts.StructureValid || !facts.GovernanceAligned || facts.Result != ResultAligned ||
				facts.NextRequiredAction != "none" || len(facts.EnabledDomains) != test.wantDomains || facts.NetworkAccessed {
				t.Fatalf("legal layout is not aligned: %#v", facts)
			}
			if !test.code && (facts.Code.Applicable || facts.Code.DomainState != "not_applicable" || len(facts.CodeDrift.Missing)+len(facts.CodeDrift.Orphan)+len(facts.CodeDrift.Stale)+len(facts.CodeDrift.Unbaselined) != 0) {
				t.Fatalf("absent Code acquired debt: %#v", facts.CodeDrift)
			}
			if !test.database && (facts.Database.Applicable || facts.Database.DomainState != "not_applicable" || facts.DatabaseEvidence.State != "not_applicable" || facts.DatabaseBindingCount != 0 || facts.DatabaseCognition.NetworkAccessed) {
				t.Fatalf("absent Database acquired debt: %#v", facts.DatabaseCognition)
			}
		})
	}
}

func TestEnabledDatabaseWithoutAcceptedEvidenceRequiresEvidence(t *testing.T) {
	root, cfg := baseFixture(t, false, true)
	state := baseline.NewBaseline(nil)
	fingerprint, err := baseline.HashFile(filepath.Join(root, "aoci.database.txt"))
	if err != nil {
		t.Fatal(err)
	}
	state.Files["aoci.database.txt"] = fingerprint
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Result != ResultEvidenceRequired || facts.GovernanceAligned || facts.NetworkAccessed {
		t.Fatalf("missing Evidence did not fail closed: %#v", facts)
	}
}

func TestRootOwnedAssetInCodeVolumeReportsActionableOwnershipConflict(t *testing.T) {
	root, cfg := alignedFixture(t, true, false)
	writeFixtureFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD7S]: F:run the test-only fixture | R:- | A:main | S:Execution must remain deterministic\n"+
		"aoci.txt[CD7S]: F:describe the repository cognition root | R:- | A:- | S:Root ownership must remain exclusive\n")
	state := baseline.NewBaseline(nil)
	for _, rel := range []string{"main.go", "aoci.code.txt"} {
		fingerprint, err := baseline.HashFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		state.Files[rel] = fingerprint
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	if facts.GovernanceAligned || facts.CodeSourceCount != 1 || facts.CodeEntryCount != 2 ||
		len(facts.CodeDrift.Orphan) != 1 || facts.CodeDrift.Orphan[0] != "aoci.txt" {
		t.Fatalf("ownership conflict counts are incorrect: %#v", facts)
	}
	found := false
	for _, finding := range facts.Findings {
		if finding.Code != "code_orphan" || finding.Target != "aoci.txt" {
			continue
		}
		found = finding.Cause == "volume_ownership_conflict" &&
			finding.ExpectedOwner == cognition.OwnerRoot && finding.ActualOwner == cognition.OwnerCode &&
			finding.AffectedPath == "aoci.txt" && finding.SafeRepairAction == "aoci_remove_entry path=code:aoci.txt"
	}
	if !found {
		t.Fatalf("ownership conflict lacks actionable diagnostics: %#v", facts.Findings)
	}
}

func facts1000Fixture(t testing.TB) (string, *config.Config, *cognition.Set) {
	t.Helper()
	root, cfg := baseFixture(t, true, false)
	var volume strings.Builder
	volume.WriteString(cognition.CodeVolumeMarker + "\n")
	volume.WriteString("===Root source" + filepath.ToSlash(root) + "/===\n")
	volume.WriteString("main.go[CD7S]: F:run the test-only fixture | R:- | A:main | S:Execution must remain deterministic\n")
	volume.WriteString("===Scale sources" + filepath.ToSlash(filepath.Join(root, "internal", "scale")) + "/===\n")
	for index := 1; index < 1000; index++ {
		name := fmt.Sprintf("object_%04d.go", index)
		rel := filepath.ToSlash(filepath.Join("internal", "scale", name))
		writeFixtureFile(t, root, rel, fmt.Sprintf("package scale\n// TestOnly%04d is deterministic.\n", index))
		volume.WriteString(name + "[CD7S]: F:provide deterministic scale fixture behavior | R:- | A:- | S:Replay preserves the exact object boundary\n")
	}
	writeFixtureFile(t, root, "aoci.code.txt", volume.String())
	state := baseline.NewBaseline(nil)
	for _, rel := range []string{"main.go", "aoci.code.txt"} {
		fingerprint, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		state.Files[rel] = fingerprint
	}
	for index := 1; index < 1000; index++ {
		rel := filepath.ToSlash(filepath.Join("internal", "scale", fmt.Sprintf("object_%04d.go", index)))
		fingerprint, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		state.Files[rel] = fingerprint
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	return root, cfg, set
}

func TestFacts1000CodeObjectsRemainDeterministic(t *testing.T) {
	root, cfg, set := facts1000Fixture(t)
	first, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) || !first.GovernanceAligned || first.CodeSourceCount != 1000 || first.CodeEntryCount != 1000 {
		t.Fatalf("1000-object facts are not deterministic/aligned: first=%#v second=%#v", first, second)
	}
}

func BenchmarkFacts1000CodeObjects(b *testing.B) {
	root, cfg, set := facts1000Fixture(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Assess(root, cfg, set); err != nil {
			b.Fatal(err)
		}
	}
}

func TestFactsTwentyCodeThreeDatabaseFixtureIsAligned(t *testing.T) {
	root, cfg := baseFixture(t, true, true)
	codeLines := make([]string, 0, 20)
	for index := 0; index < 20; index++ {
		rel := "main.go"
		name := "main.go"
		if index > 0 {
			name = fmt.Sprintf("object_%02d.go", index)
			rel = filepath.ToSlash(filepath.Join("internal", "fixture", name))
			writeFixtureFile(t, root, rel, fmt.Sprintf("package fixture\n// Object%02d is test-only.\n", index))
		}
		relation := "-"
		if index == 0 {
			relation = "database://primary/public/users"
		}
		codeLines = append(codeLines, name+"[CD7S]: F:provide deterministic test-only behavior | R:"+relation+" | A:- | S:Replay preserves the exact object boundary")
	}
	codeText := cognition.CodeVolumeMarker + "\n===Root" + filepath.ToSlash(root) + "/===\n" + codeLines[0] + "\n" +
		"===Fixture" + filepath.ToSlash(filepath.Join(root, "internal", "fixture")) + "/===\n" + strings.Join(codeLines[1:], "\n") + "\n"
	writeFixtureFile(t, root, "aoci.code.txt", codeText)

	databaseLines := []string{
		"users[DB7S]: F:store canonical user state | R:code:main.go | A:id | S:Retained ownership records prevent direct identity deletion",
		"orders[DB7S]: F:store canonical order state | R:- | A:id | S:Order transitions preserve deterministic transaction boundaries",
		"audit_events[DB7S]: F:store append-only audit state | R:- | A:id | S:Audit records are never rewritten by ordinary maintenance",
	}
	writeFixtureFile(t, root, "aoci.database.txt", cognition.DatabaseMarker+"\n===Primary tables/database://primary/public/===\n"+strings.Join(databaseLines, "\n")+"\n")
	manifest := dbevidence.SourceManifest{Version: dbevidence.SourceManifestVersion, SourceID: "primary",
		Engine: dbevidence.EnginePostgreSQL, Database: "app", Namespaces: []string{"public"},
		IncludeNamespaces: []string{}, ExcludeNamespaces: []string{}, IncludeTables: []string{}, ExcludeTables: []string{},
		CaseSemantics: dbevidence.CaseSemantics{IdentifierCase: "preserve_quoted_fold_unquoted_lower"}, BusinessDataRead: false}
	tables := make([]dbevidence.TableEvidence, 0, 3)
	for _, name := range []string{"users", "orders", "audit_events"} {
		tables = append(tables, dbevidence.TableEvidence{Version: dbevidence.EvidenceVersion,
			ObjectRef: "database://primary/public/" + name, Engine: dbevidence.EnginePostgreSQL,
			SourceID: "primary", Database: "app", Namespace: "public", Name: name, Kind: "base_table",
			Columns:           []dbevidence.Column{{Ordinal: 1, Name: "id", NativeType: "bigint", CanonicalType: "bigint", Nullable: false}},
			PrimaryKey:        &dbevidence.KeyConstraint{Name: name + "_pkey", Columns: []string{"id"}},
			UniqueConstraints: []dbevidence.KeyConstraint{}, ForeignKeys: []dbevidence.ForeignKey{},
			Checks: []dbevidence.CheckConstraint{}, Indexes: []dbevidence.Index{}})
	}
	snapshot, files, err := dbevidence.BuildSnapshot(manifest, tables)
	if err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}

	state := baseline.NewBaseline(nil)
	for index := 0; index < 20; index++ {
		rel := "main.go"
		if index > 0 {
			rel = filepath.ToSlash(filepath.Join("internal", "fixture", fmt.Sprintf("object_%02d.go", index)))
		}
		fingerprint, hashErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if hashErr != nil {
			t.Fatal(hashErr)
		}
		state.Files[rel] = fingerprint
	}
	for _, rel := range []string{"aoci.code.txt", "aoci.database.txt"} {
		fingerprint, hashErr := baseline.HashFile(filepath.Join(root, rel))
		if hashErr != nil {
			t.Fatal(hashErr)
		}
		state.Files[rel] = fingerprint
	}
	lineByRef := map[string]string{
		"database://primary/public/users":        databaseLines[0],
		"database://primary/public/orders":       databaseLines[1],
		"database://primary/public/audit_events": databaseLines[2],
	}
	for _, table := range snapshot.Tables {
		if err := baseline.UpdateDatabaseCognitionBinding(state, baseline.DatabaseCognitionBinding{
			ObjectRef: table.ObjectRef, SourceID: "primary", EvidenceVersion: snapshot.EvidenceVersion,
			TableEvidenceSHA256: table.TableEvidenceSHA256, EntrySHA256: dbcognition.EntrySHA256(lineByRef[table.ObjectRef]),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := Assess(root, cfg, set)
	if err != nil || !facts.GovernanceAligned || facts.CodeSourceCount != 20 || facts.CodeEntryCount != 20 ||
		facts.DatabaseEntryCount != 3 || facts.DatabaseBindingCount != 3 || len(facts.RelationFindings) != 0 {
		t.Fatalf("20+3 shared facts mismatch: facts=%#v err=%v", facts, err)
	}
}

func alignedFixture(t *testing.T, code, database bool) (string, *config.Config) {
	t.Helper()
	root, cfg := baseFixture(t, code, database)
	state := baseline.NewBaseline(nil)
	if code {
		for _, rel := range []string{"main.go", "aoci.code.txt"} {
			fingerprint, err := baseline.HashFile(filepath.Join(root, rel))
			if err != nil {
				t.Fatal(err)
			}
			state.Files[rel] = fingerprint
		}
	}
	if database {
		snapshot := writeAcceptedEvidence(t, root)
		fingerprint, err := baseline.HashFile(filepath.Join(root, "aoci.database.txt"))
		if err != nil {
			t.Fatal(err)
		}
		state.Files["aoci.database.txt"] = fingerprint
		line := "users[DB7S]: F:store canonical user state | R:- | A:id | S:Retained ownership records prevent direct identity deletion"
		if err := baseline.UpdateDatabaseCognitionBinding(state, baseline.DatabaseCognitionBinding{
			ObjectRef: "database://primary/public/users", SourceID: "primary", EvidenceVersion: snapshot.EvidenceVersion,
			TableEvidenceSHA256: snapshot.Tables[0].TableEvidenceSHA256, EntrySHA256: dbcognition.EntrySHA256(line),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	return root, cfg
}

func baseFixture(t testing.TB, code, database bool) (string, *config.Config) {
	t.Helper()
	root := t.TempDir()
	declarations := "#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=- state=enabled\n"
	if code {
		declarations += "#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta state=enabled\n"
	}
	if database {
		declarations += "#Volume: id=database kind=database path=aoci.database.txt format=table-fras-v2 depends=meta state=enabled\n"
	}
	writeFixtureFile(t, root, "aoci.txt", cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: governance fixture\n#Global-Invariants: deterministic test-only bytes\n"+declarations)
	writeFixtureFile(t, root, "aoci.meta.txt", cognition.MetaVolumeMarker+"\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n#Object-Kinds: code=file database=table\n#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n")
	if code {
		writeFixtureFile(t, root, "main.go", "package main\n")
		writeFixtureFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\nmain.go[CD7S]: F:run the test-only fixture | R:- | A:main | S:Execution must remain deterministic\n")
	}
	if database {
		writeFixtureFile(t, root, "aoci.database.txt", cognition.DatabaseMarker+"\n===Primary tables/database://primary/public/===\nusers[DB7S]: F:store canonical user state | R:- | A:id | S:Retained ownership records prevent direct identity deletion\n")
	}
	cfg := config.DefaultConfig()
	cfg.IndexPath = "aoci.txt"
	cfg.LedgerEnabled = false
	if database {
		cfg.DatabaseSources = []dbevidence.SourceConfig{{SourceID: "primary", Engine: dbevidence.EnginePostgreSQL,
			Database: "app", Namespaces: []string{"public"}, CredentialEnv: "TEST_ONLY_DSN",
			ConnectTimeoutSeconds: 10, QueryTimeoutSeconds: 30, Enabled: true}}
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	return root, cfg
}

func writeAcceptedEvidence(t *testing.T, root string) dbevidence.Snapshot {
	t.Helper()
	manifest := dbevidence.SourceManifest{Version: dbevidence.SourceManifestVersion, SourceID: "primary",
		Engine: dbevidence.EnginePostgreSQL, Database: "app", Namespaces: []string{"public"},
		IncludeNamespaces: []string{}, ExcludeNamespaces: []string{}, IncludeTables: []string{}, ExcludeTables: []string{},
		CaseSemantics: dbevidence.CaseSemantics{IdentifierCase: "preserve_quoted_fold_unquoted_lower"}, BusinessDataRead: false}
	table := dbevidence.TableEvidence{Version: dbevidence.EvidenceVersion, ObjectRef: "database://primary/public/users",
		Engine: dbevidence.EnginePostgreSQL, SourceID: "primary", Database: "app", Namespace: "public", Name: "users", Kind: "base_table",
		Columns:    []dbevidence.Column{{Ordinal: 1, Name: "id", NativeType: "bigint", CanonicalType: "bigint", Nullable: false}},
		PrimaryKey: &dbevidence.KeyConstraint{Name: "users_pkey", Columns: []string{"id"}}, UniqueConstraints: []dbevidence.KeyConstraint{},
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
	return snapshot
}

func writeFixtureFile(t testing.TB, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(fmt.Errorf("write %s: %w", rel, err))
	}
}

// The transport copy drops current database items entirely rather than
// sampling them. A current item feeds no Maintain decision — candidates are
// built from the unbounded facts before the projection runs — but each one
// carries its complete Entry text plus evidence and binding hashes, and a
// 52-table all-current repository answered one Maintain with 53 KB, which a
// real host spilled to disk. Actionable items must survive, in order, up to
// the limit, and the original facts must stay untouched.
func TestBoundListsForTransportDropsCurrentDatabaseItems(t *testing.T) {
	facts := &Facts{}
	for index := 0; index < 30; index++ {
		state := machinecontract.DatabaseCognitionCurrent
		if index%3 == 0 {
			state = machinecontract.DatabaseCognitionStale
		}
		facts.DatabaseCognition.Items = append(facts.DatabaseCognition.Items, dbcognition.Item{
			ObjectRef:    fmt.Sprintf("database://s1/public/t%02d", index),
			State:        state,
			CurrentEntry: "t[DS7S]: F:x | R:- | A:- | S:-",
		})
	}

	bounded := BoundListsForTransport(facts, 20)

	if len(facts.DatabaseCognition.Items) != 30 {
		t.Fatalf("projection mutated the original facts: %d items", len(facts.DatabaseCognition.Items))
	}
	if len(bounded.DatabaseCognition.Items) != 10 {
		t.Fatalf("expected the 10 stale items only, got %d", len(bounded.DatabaseCognition.Items))
	}
	for _, item := range bounded.DatabaseCognition.Items {
		if item.State == machinecontract.DatabaseCognitionCurrent {
			t.Fatalf("a current item crossed into the transport copy: %s", item.ObjectRef)
		}
	}
	if bounded.ListTruncation == nil || bounded.ListTruncation.Totals["database_cognition.items"] != 30 {
		t.Fatalf("the omission must stay visible in list truncation totals: %+v", bounded.ListTruncation)
	}

	// More actionable items than the limit still bound to the limit.
	overflow := &Facts{}
	for index := 0; index < 25; index++ {
		overflow.DatabaseCognition.Items = append(overflow.DatabaseCognition.Items, dbcognition.Item{
			ObjectRef: fmt.Sprintf("database://s1/public/m%02d", index),
			State:     machinecontract.DatabaseCognitionMissing,
		})
	}
	cut := BoundListsForTransport(overflow, 20)
	if len(cut.DatabaseCognition.Items) != 20 || cut.ListTruncation.Totals["database_cognition.items"] != 25 {
		t.Fatalf("actionable overflow must bound to the limit with the total recorded: %d %+v",
			len(cut.DatabaseCognition.Items), cut.ListTruncation)
	}

	// All current with no overflow: items vanish, totals still name the drop.
	allCurrent := &Facts{}
	for index := 0; index < 5; index++ {
		allCurrent.DatabaseCognition.Items = append(allCurrent.DatabaseCognition.Items, dbcognition.Item{
			ObjectRef: fmt.Sprintf("database://s1/public/c%02d", index),
			State:     machinecontract.DatabaseCognitionCurrent,
		})
	}
	folded := BoundListsForTransport(allCurrent, 20)
	if len(folded.DatabaseCognition.Items) != 0 || folded.ListTruncation.Totals["database_cognition.items"] != 5 {
		t.Fatalf("all-current items must fold away with the total recorded: %d %+v",
			len(folded.DatabaseCognition.Items), folded.ListTruncation)
	}
}

// A cut AtomicWriteCAS exchange (.aoci-cas.intent or .aoci-cas.swap beside any
// formal asset or .aoci/baseline.json) without a pending transaction receipt
// must prevent governance from reporting aligned and must leave the tree untouched
// (read-only contract).
func TestAssessReportsRecoveryPendingOnUnsettledAtomicCASExchangeWithoutReceipt(t *testing.T) {
	cases := []struct {
		rel            string
		wantSettleable bool
		wantNextAction string
	}{
		{"aoci.code.txt.aoci-cas.intent", true, machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch},
		{"aoci.code.txt.aoci-cas.swap", false, ResultBlocked},
		{"aoci.txt.aoci-cas.intent", true, machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch},
		{"aoci.meta.txt.aoci-cas.swap", false, ResultBlocked},
		{".aoci/baseline.json.aoci-cas.intent", true, machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch},
		{".aoci/baseline.json.aoci-cas.swap", false, ResultBlocked},
	}
	for _, tc := range cases {
		rel := tc.rel
		t.Run(rel, func(t *testing.T) {
			root, cfg := alignedFixture(t, true, false)
			artifact := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.WriteFile(artifact, []byte(`{"target":"x"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			set, err := cognition.Load(root, cfg.IndexPath)
			if err != nil {
				t.Fatal(err)
			}
			facts, err := Assess(root, cfg, set)
			if err != nil {
				t.Fatal(err)
			}
			if !facts.RecoveryPending || facts.GovernanceAligned || facts.Result != ResultBlocked {
				t.Fatalf("%s must report recovery_pending and not aligned: %#v", rel, facts)
			}
			if !facts.HasOnlyReceiptlessAtomicWritePending() {
				t.Fatalf("%s must report HasOnlyReceiptlessAtomicWritePending=true", rel)
			}
			if facts.HasOnlySettleableReceiptlessAtomicWritePending() != tc.wantSettleable {
				t.Fatalf("%s HasOnlySettleableReceiptlessAtomicWritePending = %v, want %v",
					rel, facts.HasOnlySettleableReceiptlessAtomicWritePending(), tc.wantSettleable)
			}
			if facts.NextRequiredAction != tc.wantNextAction {
				t.Fatalf("%s NextRequiredAction = %q, want %q",
					rel, facts.NextRequiredAction, tc.wantNextAction)
			}
			code, action := facts.BlockingRemediation()
			if code != "recovery_pending" || action != machinecontract.MaintainActionClosePendingRecovery {
				t.Fatalf("%s blocking remediation = (%q, %q), want (recovery_pending, %q)",
					rel, code, action, machinecontract.MaintainActionClosePendingRecovery)
			}
			found := false
			for _, f := range facts.Findings {
				if f.Code == "recovery_pending" && f.Target == rel && f.Cause == "pending_atomic_write" {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s missing recovery_pending/pending_atomic_write finding: %+v", rel, facts.Findings)
			}
			if _, statErr := os.Lstat(artifact); statErr != nil {
				t.Fatalf("read-only Assess must not modify or delete %s: %v", rel, statErr)
			}
		})
	}
}

// GuardedAtomicWritePaths must inspect only formal cognition assets and
// .aoci/baseline.json: a .aoci-cas.{intent,swap} file beside a non-formal path
// (such as AGENTS.md or an arbitrary document) must not trigger recovery_pending,
// and a pending receipt under .aoci/transactions must keep receipt-mode
// remediation rather than receiptless Maintain settlement.
func TestAssessIgnoresAtomicCASArtifactsOnNonFormalPathsAndPreservesReceiptPrecedence(t *testing.T) {
	root, cfg := alignedFixture(t, true, false)
	for _, rel := range []string{
		"AGENTS.md.aoci-cas.intent",
		"AGENTS.md.aoci-cas.swap",
		"docs/notes.md.aoci-cas.swap",
	} {
		writeFixtureFile(t, root, rel, `{"target":"non-formal"}`)
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	if facts.RecoveryPending || !facts.GovernanceAligned || facts.Result != ResultAligned {
		t.Fatalf("non-formal .aoci-cas artifacts must not trigger recovery_pending: %+v", facts.Findings)
	}

	// Planting a transaction receipt alongside a guarded atomic-write file must
	// keep HasOnlyReceiptlessAtomicWritePending=false and NextRequiredAction=blocked.
	writeFixtureFile(t, root, "aoci.code.txt.aoci-cas.intent", `{"target":"aoci.code.txt"}`)
	writeFixtureFile(t, root, ".aoci/transactions/remove-deadbeef.json", "{}\n")
	factsWithReceipt, err := Assess(root, cfg, set)
	if err != nil {
		t.Fatal(err)
	}
	if !factsWithReceipt.RecoveryPending || factsWithReceipt.HasOnlyReceiptlessAtomicWritePending() {
		t.Fatalf("pending receipt beside atomic write must not classify as receiptless: %+v", factsWithReceipt)
	}
	if factsWithReceipt.NextRequiredAction != ResultBlocked {
		t.Fatalf("pending receipt NextRequiredAction = %q, want %q", factsWithReceipt.NextRequiredAction, ResultBlocked)
	}
}

// Governance must distinguish settleable receiptless CAS leftovers (which
// ordinary Maintain can clear without changing asset bytes) from unsettleable
// ones (swap-only, corrupt intent, both unplanned, target==new with unrelated
// swap, or mixed with any unsettleable asset) so Guide/Verify/Check never loop
// back to aoci_maintain, and must never override next_required_action when
// another blocking finding or pending receipt/other recovery cause is present.
func TestReceiptlessAtomicWriteClassificationAndBlockerPrecedence(t *testing.T) {
	hashOf := func(t *testing.T, path string) string {
		t.Helper()
		fp, err := baseline.HashFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return fp.SHA256
	}
	writeIntent := func(t *testing.T, target, expected, next string) {
		t.Helper()
		raw, err := json.Marshal(map[string]string{
			"target":          filepath.Base(target),
			"expected_sha256": expected,
			"new_sha256":      next,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target+".aoci-cas.intent", raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Unsettleable shapes must keep NextRequiredAction=blocked (never loop maintain).
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, root string)
	}{
		{
			name: "S9_target_equals_new_and_swap_unrelated",
			plant: func(t *testing.T, root string) {
				code := filepath.Join(root, "aoci.code.txt")
				writeIntent(t, code, strings.Repeat("1", 64), hashOf(t, code))
				writeFixtureFile(t, root, "aoci.code.txt.aoci-cas.swap", "#AOCI-CODE-VOLUME: 1\nunplanned swap\n")
			},
		},
		{
			name: "S4_corrupt_intent_and_swap",
			plant: func(t *testing.T, root string) {
				writeFixtureFile(t, root, "aoci.code.txt.aoci-cas.intent", "{broken json")
				writeFixtureFile(t, root, "aoci.code.txt.aoci-cas.swap", "unmatched")
			},
		},
		{
			name: "both_unplanned",
			plant: func(t *testing.T, root string) {
				code := filepath.Join(root, "aoci.code.txt")
				writeIntent(t, code, strings.Repeat("1", 64), strings.Repeat("2", 64))
				writeFixtureFile(t, root, "aoci.code.txt.aoci-cas.swap", "neither expected nor new")
			},
		},
		{
			name: "S8_mixed_settleable_and_unsettleable",
			plant: func(t *testing.T, root string) {
				rootFile := filepath.Join(root, "aoci.txt")
				writeIntent(t, rootFile, hashOf(t, rootFile), strings.Repeat("a", 64))
				writeFixtureFile(t, root, "aoci.meta.txt.aoci-cas.swap", "orphan swap")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, cfg := alignedFixture(t, true, false)
			tc.plant(t, root)
			set, err := cognition.Load(root, cfg.IndexPath)
			if err != nil {
				t.Fatal(err)
			}
			facts, err := Assess(root, cfg, set)
			if err != nil {
				t.Fatal(err)
			}
			if !facts.RecoveryPending || !facts.HasOnlyReceiptlessAtomicWritePending() {
				t.Fatalf("%s must report receiptless recovery_pending: %+v", tc.name, facts)
			}
			if facts.HasOnlySettleableReceiptlessAtomicWritePending() {
				t.Fatalf("%s must not classify as settleable", tc.name)
			}
			if facts.NextRequiredAction != ResultBlocked {
				t.Fatalf("%s NextRequiredAction = %q, want %q", tc.name, facts.NextRequiredAction, ResultBlocked)
			}
		})
	}

	// Q14: a settleable receiptless leftover alongside another blocking finding
	// (such as root_locale_mismatch) must NOT override NextRequiredAction to Maintain.
	t.Run("Q14_other_blocker_prevents_maintain_override", func(t *testing.T) {
		root, cfg := alignedFixture(t, true, false)
		code := filepath.Join(root, "aoci.code.txt")
		writeIntent(t, code, hashOf(t, code), strings.Repeat("a", 64))
		cfg.Locale = "zh-CN" // Root has en-US -> root_locale_mismatch blocking finding.
		set, err := cognition.Load(root, cfg.IndexPath)
		if err != nil {
			t.Fatal(err)
		}
		facts, err := Assess(root, cfg, set)
		if err != nil {
			t.Fatal(err)
		}
		if !facts.HasOnlySettleableReceiptlessAtomicWritePending() {
			t.Fatalf("expected settleable receiptless atomic write alongside locale mismatch: %+v", facts)
		}
		if facts.NextRequiredAction != ResultBlocked {
			t.Fatalf("Q14: other blocker beside settleable atomic write must keep NextRequiredAction=%q, got %q", ResultBlocked, facts.NextRequiredAction)
		}
	})

	// Q15: HasOnlyReceiptlessAtomicWritePending must return false whenever
	// PendingTransactions > 0 or PendingTransactionFiles is non-empty, even if
	// every recovery_pending finding carries Cause="pending_atomic_write".
	t.Run("Q15_pending_transactions_count_or_files_rejects_receiptless", func(t *testing.T) {
		baseFindings := []Finding{{Code: "recovery_pending", Target: "aoci.code.txt.aoci-cas.intent", Cause: "pending_atomic_write"}}
		withCount := &Facts{
			RecoveryPending:                     true,
			PendingTransactions:                 1,
			Findings:                            baseFindings,
			receiptlessAtomicWriteAllSettleable: true,
		}
		if withCount.HasOnlyReceiptlessAtomicWritePending() || withCount.HasOnlySettleableReceiptlessAtomicWritePending() {
			t.Fatalf("Q15: PendingTransactions>0 must return false")
		}
		withFiles := &Facts{
			RecoveryPending:                     true,
			PendingTransactionFiles:             []string{"remove-deadbeef.json"},
			Findings:                            baseFindings,
			receiptlessAtomicWriteAllSettleable: true,
		}
		if withFiles.HasOnlyReceiptlessAtomicWritePending() || withFiles.HasOnlySettleableReceiptlessAtomicWritePending() {
			t.Fatalf("Q15: non-empty PendingTransactionFiles must return false")
		}
	})

	// Q16: HasOnlyReceiptlessAtomicWritePending must return false when any
	// recovery_pending finding has a Cause other than "pending_atomic_write",
	// even if PendingTransactions==0 and PendingTransactionFiles is empty.
	t.Run("Q16_other_recovery_cause_rejects_receiptless", func(t *testing.T) {
		mixed := &Facts{
			RecoveryPending: true,
			Findings: []Finding{
				{Code: "recovery_pending", Target: "aoci.code.txt.aoci-cas.intent", Cause: "pending_atomic_write"},
				{Code: "recovery_pending", Target: "remove-deadbeef.json", Cause: "remove"},
			},
			receiptlessAtomicWriteAllSettleable: true,
		}
		if mixed.HasOnlyReceiptlessAtomicWritePending() || mixed.HasOnlySettleableReceiptlessAtomicWritePending() {
			t.Fatalf("Q16: non-pending_atomic_write recovery cause must return false")
		}
	})
}

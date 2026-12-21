package dbcognition

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// An enabled SQLite source now requires Evidence alongside server sources,
// with or without a Database Volume, including when it is the only source.
func TestSQLiteSourceParticipatesInCognitionAssessment(t *testing.T) {
	declared := dbevidence.SourceConfig{SourceID: "local", Engine: dbevidence.EngineSQLite, Path: "data/app.db",
		Namespaces: []string{"main"}, Enabled: true}

	root, sources := databaseFixture(t, []string{"users"}, []string{"users"})
	set := loadFixtureSet(t, root)
	state := baseline.NewBaseline(nil)
	users := itemByRef(t, Assess(root, sources, set, state), "database://primary/public/users")
	if err := baseline.UpdateDatabaseCognitionBinding(state, baseline.DatabaseCognitionBinding{
		ObjectRef: users.ObjectRef, SourceID: users.SourceID, EvidenceVersion: users.EvidenceVersion,
		TableEvidenceSHA256: users.TableEvidenceSHA256, EntrySHA256: EntrySHA256(users.CurrentEntry),
	}); err != nil {
		t.Fatal(err)
	}
	beside := Assess(root, append(append([]dbevidence.SourceConfig{}, sources...), declared), set, state)
	if beside.CognitionCurrent || beside.BlockingSourceCount != 1 || beside.NextAction != machinecontract.DatabaseCognitionActionSnapshotOrRepair ||
		declaredSourceState(beside, "local") != machinecontract.DatabaseCognitionEvidenceUnavailable {
		t.Fatalf("missing SQLite Evidence was ignored: %#v", beside)
	}

	absent, absentSources := databaseFixture(t, []string{"users"}, nil)
	rootPath := filepath.Join(absent, "aoci.txt")
	rootRaw, err := os.ReadFile(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	rootRaw = []byte(strings.ReplaceAll(string(rootRaw), "#Volume: id=database kind=database path=aoci.database.txt format=table-fras-v2 depends=meta\n", ""))
	if err := os.WriteFile(rootPath, rootRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(absent, "aoci.database.txt")); err != nil {
		t.Fatal(err)
	}
	_, snapshot, exists, err := dbevidence.LoadSnapshot(absent, "primary")
	if err != nil || !exists {
		t.Fatalf("load snapshot: exists=%t err=%v", exists, err)
	}
	if err := dbevidence.AcceptSnapshot(absent, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}
	absentSet := loadFixtureSet(t, absent)
	routed := Assess(absent, append(absentSources, declared), absentSet, baseline.NewBaseline(nil))
	if routed.BlockingSourceCount != 1 || routed.NextAction != machinecontract.DatabaseCognitionActionSnapshotOrRepair ||
		declaredSourceState(routed, "local") != machinecontract.DatabaseCognitionEvidenceUnavailable {
		t.Fatalf("SQLite was ignored before Bootstrap: %#v", routed)
	}
	alone := Assess(absent, []dbevidence.SourceConfig{declared}, absentSet, baseline.NewBaseline(nil))
	if alone.CognitionCurrent || alone.BlockingSourceCount != 1 || alone.NextAction != machinecontract.DatabaseCognitionActionSnapshotOrRepair ||
		declaredSourceState(alone, "local") != machinecontract.DatabaseCognitionEvidenceUnavailable {
		t.Fatalf("SQLite alone was treated as no configuration: %#v", alone)
	}
}

func declaredSourceState(assessment Assessment, sourceID string) string {
	for _, source := range assessment.Sources {
		if source.SourceID == sourceID {
			return source.State
		}
	}
	return ""
}

func TestMongoDBSourceParticipatesInCognitionAssessment(t *testing.T) {
	root, sources := databaseFixture(t, []string{"users"}, []string{"users"})
	set := loadFixtureSet(t, root)
	state := baseline.NewBaseline(nil)
	users := itemByRef(t, Assess(root, sources, set, state), "database://primary/public/users")
	if err := baseline.UpdateDatabaseCognitionBinding(state, baseline.DatabaseCognitionBinding{
		ObjectRef: users.ObjectRef, SourceID: users.SourceID, EvidenceVersion: users.EvidenceVersion,
		TableEvidenceSHA256: users.TableEvidenceSHA256, EntrySHA256: EntrySHA256(users.CurrentEntry),
	}); err != nil {
		t.Fatal(err)
	}
	if before := Assess(root, sources, set, state); !before.CognitionCurrent {
		t.Fatalf("existing source is not current: %+v", before)
	}
	mongoSource := dbevidence.SourceConfig{SourceID: "app", Engine: dbevidence.EngineMongoDB,
		Database: "app", CredentialEnv: "AOCI_DB_APP_URI", Enabled: true}
	if err := dbevidence.NormalizeSource(&mongoSource); err != nil {
		t.Fatal(err)
	}
	after := Assess(root, append(sources, mongoSource), set, state)
	if after.CognitionCurrent || after.BlockingSourceCount != 1 || after.NextAction != machinecontract.DatabaseCognitionActionSnapshotOrRepair ||
		declaredSourceState(after, "app") != machinecontract.DatabaseCognitionEvidenceUnavailable {
		t.Fatalf("missing MongoDB Evidence was ignored: %+v", after)
	}
	// An uncollectable future engine declaration still stays non-blocking.
	futureDeclared := dbevidence.SourceConfig{SourceID: "future", Engine: dbevidence.Engine("future_unimplemented"),
		Database: "app", CredentialEnv: "AOCI_DB_FUTURE_URI", Enabled: true}
	if future := Assess(root, append(sources, futureDeclared), set, state); !future.CognitionCurrent || future.BlockingSourceCount != 0 ||
		declaredSourceState(future, "future") != machinecontract.DatabaseCognitionEngineNotImplemented {
		t.Fatalf("uncollectable declaration blocked existing cognition: %+v", future)
	}
	// A disabled MongoDB source with no Entries does not block existing aligned sources.
	disabled := mongoSource
	disabled.SourceID, disabled.Enabled = "parked", false
	if parked := Assess(root, append(sources, disabled), set, state); !parked.CognitionCurrent || parked.BlockingSourceCount != 0 {
		t.Fatalf("a disabled MongoDB source without Entries blocked existing cognition: %+v", parked)
	}
	alone := Assess(t.TempDir(), []dbevidence.SourceConfig{mongoSource}, nil, baseline.NewBaseline(nil))
	if alone.CognitionCurrent || alone.BlockingSourceCount != 1 || alone.NextAction != machinecontract.DatabaseCognitionActionSnapshotOrRepair ||
		declaredSourceState(alone, "app") != machinecontract.DatabaseCognitionEvidenceUnavailable {
		t.Fatalf("MongoDB alone did not require Evidence: %+v", alone)
	}
}

func TestMongoDBCollectionPlanAndSubmissionValidation(t *testing.T) {
	root, _ := databaseFixture(t, nil, nil)
	source := dbevidence.SourceConfig{SourceID: "mongo", Engine: dbevidence.EngineMongoDB, Database: "shop", CredentialEnv: "AOCI_DB_MONGO_URI", Enabled: true}
	if err := dbevidence.NormalizeSource(&source); err != nil {
		t.Fatal(err)
	}
	manifest := dbevidence.SourceManifest{
		Version: dbevidence.SourceManifestVersion, SourceID: "mongo", Engine: dbevidence.EngineMongoDB,
		Database: "shop", Namespaces: []string{"shop"},
		IncludeNamespaces: []string{}, ExcludeNamespaces: []string{},
		IncludeTables: []string{}, ExcludeTables: []string{},
		CaseSemantics: dbevidence.CaseSemantics{IdentifierCase: "preserve_exact"},
	}
	col := dbevidence.CollectionEvidence{
		Version:   dbevidence.CollectionEvidenceVersion,
		ObjectRef: "database://mongo/shop/orders",
		Engine:    dbevidence.EngineMongoDB,
		SourceID:  "mongo",
		Database:  "shop",
		Namespace: "shop",
		Name:      "orders",
		Kind:      "collection",
		Options:   json.RawMessage(`{}`),
		Validator: json.RawMessage(`{"validator":{"$jsonSchema":{"required":["total"]}}}`),
		Indexes:   []json.RawMessage{json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`)},
	}
	snapshot, files, err := dbevidence.BuildCollectionSnapshot(manifest, []dbevidence.CollectionEvidence{col})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}
	set := loadFixtureSet(t, root)
	assessment := Assess(root, []dbevidence.SourceConfig{source}, set, baseline.NewBaseline(nil))
	if assessment.CognitionCurrent || assessment.Summary.Missing != 1 || assessment.NextAction != machinecontract.DatabaseCognitionActionMaintain {
		t.Fatalf("expected 1 missing MongoDB collection: %+v", assessment)
	}
	plan, err := BuildPlan(root, assessment, set, 10, 64*1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Candidates) != 1 || plan.Candidates[0].EvidenceVersion != dbevidence.CollectionEvidenceVersion ||
		plan.Candidates[0].EvidenceBundle.CollectionEvidence == nil || plan.Candidates[0].EvidenceBundle.TableEvidence != nil {
		t.Fatalf("unexpected MongoDB cognition plan: %+v", plan)
	}
	receipt, err := ValidateSubmission(root, []dbevidence.SourceConfig{source}, plan.BatchID, []Submission{{
		ObjectRef:   plan.Candidates[0].ObjectRef,
		CandidateID: plan.Candidates[0].CandidateID,
	}})
	if err != nil || receipt.BatchID != plan.BatchID {
		t.Fatalf("ValidateSubmission failed for MongoDB collection: receipt=%+v err=%v", receipt, err)
	}
}

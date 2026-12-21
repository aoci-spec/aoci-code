package cognitionplan

import (
	"encoding/json"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
)

func TestMongoDBSourceEntersDatabaseBootstrapWhenAccepted(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "src/main.go", "package main\n")
	source := dbevidence.SourceConfig{SourceID: "primary", Engine: dbevidence.EngineMongoDB,
		Database: "fixture", CredentialEnv: "AOCI_DB_PRIMARY_URI", Enabled: true}
	cfg := config.DefaultConfig()
	cfg.DatabaseSources = []dbevidence.SourceConfig{source}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	manifest := dbevidence.SourceManifest{
		Version: dbevidence.SourceManifestVersion, SourceID: "primary", Engine: dbevidence.EngineMongoDB,
		Database: "fixture", Namespaces: []string{"fixture"},
		IncludeNamespaces: []string{}, ExcludeNamespaces: []string{},
		IncludeTables: []string{}, ExcludeTables: []string{},
		CaseSemantics: dbevidence.CaseSemantics{IdentifierCase: "preserve_exact"},
	}
	collection := dbevidence.CollectionEvidence{
		Version:   dbevidence.CollectionEvidenceVersion,
		ObjectRef: "database://primary/fixture/orders",
		Engine:    dbevidence.EngineMongoDB,
		SourceID:  "primary",
		Database:  "fixture",
		Namespace: "fixture",
		Name:      "orders",
		Kind:      "collection",
		Options:   json.RawMessage(`{}`),
		Indexes:   []json.RawMessage{json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`)},
	}
	snapshot, files, err := dbevidence.BuildCollectionSnapshot(manifest, []dbevidence.CollectionEvidence{collection})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}
	plan, err := BootstrapPlan(Options{RepositoryRoot: root, Locale: "en-US"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.NetworkAccessed || !containsString(plan.RecommendedKinds, "database") || len(plan.Evidence) != 1 ||
		plan.Evidence[0].ObjectRef != "database://primary/fixture/orders" ||
		plan.Evidence[0].EvidenceVersion != dbevidence.CollectionEvidenceVersion {
		t.Fatalf("MongoDB accepted Evidence did not enter Database bootstrap: %+v", plan)
	}
}

func TestDisabledMongoDBSourceDoesNotRecommendDatabaseBootstrap(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "src/main.go", "package main\n")
	cfg := config.DefaultConfig()
	cfg.DatabaseSources = []dbevidence.SourceConfig{{SourceID: "primary", Engine: dbevidence.EngineMongoDB,
		Database: "fixture", CredentialEnv: "AOCI_DB_PRIMARY_URI", Enabled: false}}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	plan, err := BootstrapPlan(Options{RepositoryRoot: root, Locale: "en-US"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.NetworkAccessed || len(plan.Evidence) != 0 || containsString(plan.RecommendedKinds, "database") {
		t.Fatalf("disabled MongoDB source entered Database bootstrap: %+v", plan)
	}
}

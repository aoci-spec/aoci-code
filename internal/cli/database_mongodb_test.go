package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
)

func TestMongoDBSourceCLIAccessInventoryAcceptAndBundle(t *testing.T) {
	root := databaseCLIRepo(t)
	const uri = "mongodb+srv://secret-user:secret-password@secret-host/app"
	t.Setenv("AOCI_DB_APP_URI", "")
	mustCLI(t, root, "--json", "database", "source", "add", "--source-id", "app", "--engine", "mongodb",
		"--database-name", "app", "--credential-env", "AOCI_DB_APP_URI", "--include-table", "orders*", "--exclude-table", "orders_temp")
	cfg, err := config.LoadBase(root)
	if err != nil || len(cfg.DatabaseSources) != 1 {
		t.Fatalf("load declaration: cfg=%+v err=%v", cfg, err)
	}
	source := cfg.DatabaseSources[0]
	if source.Engine != dbevidence.EngineMongoDB || source.Database != "app" || !source.Enabled ||
		source.CredentialEnv != "AOCI_DB_APP_URI" || !slices.Equal(source.Namespaces, []string{"app"}) ||
		!slices.Equal(source.IncludeTables, []string{"orders*"}) || !slices.Equal(source.ExcludeTables, []string{"orders_temp"}) {
		t.Fatalf("declaration did not round-trip: %+v", source)
	}
	listed := mustCLI(t, root, "--json", "database", "source", "list")
	var result struct {
		Sources         []dbevidence.SourceConfig `json:"sources"`
		CredentialSaved bool                      `json:"credential_saved"`
		NetworkAccessed bool                      `json:"network_accessed"`
	}
	if err := json.Unmarshal([]byte(listed), &result); err != nil || len(result.Sources) != 1 || result.CredentialSaved || result.NetworkAccessed {
		t.Fatalf("bad source list: %s err=%v", listed, err)
	}

	// Missing credential reports action_required with canonical mongodb:// placeholder.
	missingAccess := mustCLI(t, root, "--json", "database", "source", "access", "--source", "app")
	var accessPlan dbevidence.AccessPlan
	if err := json.Unmarshal([]byte(missingAccess), &accessPlan); err != nil {
		t.Fatal(err)
	}
	if accessPlan.Status != dbevidence.AccessStatusActionRequired || !strings.HasPrefix(accessPlan.ConnectionStringExample, "mongodb://") || accessPlan.NetworkAccessed {
		t.Fatalf("unexpected missing access plan: %+v", accessPlan)
	}

	// Present credential reports ready without connecting or leaking secret.
	t.Setenv("AOCI_DB_APP_URI", uri)
	readyAccess := mustCLI(t, root, "--json", "database", "source", "access", "--source", "app")
	if strings.Contains(readyAccess, "secret-") || strings.Contains(readyAccess, "mongodb+srv://") {
		t.Fatalf("access leaked credentials: %s", readyAccess)
	}
	if err := json.Unmarshal([]byte(readyAccess), &accessPlan); err != nil || accessPlan.Status != dbevidence.AccessStatusReady || accessPlan.NetworkAccessed {
		t.Fatalf("unexpected ready access plan: %s err=%v", readyAccess, err)
	}

	raw, err := os.ReadFile(config.FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw)+listed, "secret-") || strings.Contains(string(raw)+listed, "mongodb+srv://") {
		t.Fatal("source declaration stored or listed credential material")
	}

	// Persist a canonical MongoDB collection snapshot and exercise accept + inventory + bundle (with inferred --source).
	manifest := dbevidence.SourceManifest{
		Version: dbevidence.SourceManifestVersion, SourceID: "app", Engine: dbevidence.EngineMongoDB,
		Database: "app", Namespaces: []string{"app"},
		IncludeNamespaces: []string{}, ExcludeNamespaces: []string{},
		IncludeTables: []string{"orders*"}, ExcludeTables: []string{"orders_temp"},
		CaseSemantics: dbevidence.CaseSemantics{IdentifierCase: "preserve_exact"},
		ServerVersion: "8.0.38",
	}
	collection := dbevidence.CollectionEvidence{
		Version:   dbevidence.CollectionEvidenceVersion,
		ObjectRef: "database://app/app/orders",
		Engine:    dbevidence.EngineMongoDB,
		SourceID:  "app",
		Database:  "app",
		Namespace: "app",
		Name:      "orders",
		Kind:      "collection",
		Options:   json.RawMessage(`{}`),
		Validator: json.RawMessage(`{"validator":{"$jsonSchema":{"required":["amount"]}}}`),
		Indexes:   []json.RawMessage{json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`)},
	}
	snapshot, files, err := dbevidence.BuildCollectionSnapshot(manifest, []dbevidence.CollectionEvidence{collection})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, root, "--json", "database", "baseline", "accept", "--source", "app", "--snapshot-sha", snapshot.SourceSnapshotSHA256)
	inventory := mustCLI(t, root, "--json", "database", "inventory", "--source", "app")
	var drift dbevidence.DriftReport
	if err := json.Unmarshal([]byte(inventory), &drift); err != nil || drift.Engine != dbevidence.EngineMongoDB || drift.Summary.Unchanged != 1 {
		t.Fatalf("unexpected inventory report: %s err=%v", inventory, err)
	}
	bundleRaw := mustCLI(t, root, "--json", "database", "evidence", "bundle", "--object", "database://app/app/orders")
	var bundle dbevidence.EvidenceBundle
	if err := json.Unmarshal([]byte(bundleRaw), &bundle); err != nil {
		t.Fatal(err)
	}
	if bundle.TableEvidence != nil || bundle.CollectionEvidence == nil || bundle.EvidenceVersion != dbevidence.CollectionEvidenceVersion ||
		bundle.CollectionEvidence.Name != "orders" || bundle.BusinessDataRead {
		t.Fatalf("unexpected MongoDB CLI bundle: %+v", bundle)
	}
	if _, err := os.Stat(filepath.Join(dbevidence.RuntimeEvidenceRoot(root), "app", "collections", snapshot.Tables[0].TableEvidenceSHA256+".json")); err != nil {
		t.Fatalf("expected persisted collection evidence file: %v", err)
	}
}

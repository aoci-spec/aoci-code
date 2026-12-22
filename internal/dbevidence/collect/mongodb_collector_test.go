package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/dbevidence/mongocatalog"
)

func mongoFixtureCatalog() *mongocatalog.Catalog {
	return &mongocatalog.Catalog{
		ServerVersion: "8.0.38",
		Collections: []mongocatalog.Collection{
			{
				Name:      "orders",
				Kind:      "collection",
				Options:   json.RawMessage(`{"capped":false}`),
				Validator: json.RawMessage(`{"validator":{"$jsonSchema":{"properties":{"amount":{"bsonType":"decimal","maximum":{"$numberDecimal":"19.9900"}},"quantity":{"bsonType":"long","minimum":{"$numberLong":"1"}}},"required":["quantity","amount"]}}}`),
				Indexes: []json.RawMessage{
					json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`),
					json.RawMessage(`{"key":{"tenant":{"$numberInt":"1"},"created":{"$numberInt":"-1"}},"name":"tenant_created","unique":true,"v":{"$numberInt":"2"}}`),
				},
			},
			{
				Name:    "orders_view",
				Kind:    "view",
				Options: json.RawMessage(`{}`),
				View: &mongocatalog.ViewDefinition{
					ViewOn:   "orders",
					Pipeline: json.RawMessage(`[{"$match":{"quantity":{"$gte":{"$numberLong":"1"}}}}]`),
				},
				Indexes: []json.RawMessage{},
			},
			{
				Name:    "scratch_temp",
				Kind:    "collection",
				Options: json.RawMessage(`{}`),
				Indexes: []json.RawMessage{json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`)},
			},
		},
	}
}

func TestMongoDBCollectStoreDriftAndBundle(t *testing.T) {
	root := t.TempDir()
	source := dbevidence.SourceConfig{
		SourceID:      "app",
		Engine:        dbevidence.EngineMongoDB,
		Database:      "shop",
		CredentialEnv: "AOCI_DB_APP_URI",
		ExcludeTables: []string{"*_temp"},
		Enabled:       true,
	}
	current := mongoFixtureCatalog()
	var seenTimeout bool
	collector := NewCollectorAtRoot(root)
	collector.credentialProvider = dbevidence.NewEnvironmentCredentialProvider(func(name string) string {
		if name == "AOCI_DB_APP_URI" {
			return "mongodb://reader:secret@127.0.0.1:27017/shop?authSource=shop"
		}
		return ""
	})
	collector.collectMongo = func(_ context.Context, _ string, database string, opts mongocatalog.Options) (*mongocatalog.Catalog, error) {
		if database != "shop" {
			t.Fatalf("unexpected database %q", database)
		}
		seenTimeout = opts.ConnectTimeout == 10*time.Second
		filtered := make([]mongocatalog.Collection, 0, len(current.Collections))
		for _, item := range current.Collections {
			if opts.Include == nil || opts.Include(item.Name) {
				filtered = append(filtered, item)
			}
		}
		return &mongocatalog.Catalog{ServerVersion: current.ServerVersion, Collections: filtered}, nil
	}

	inspection, err := collector.Inspect(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	if !seenTimeout || inspection.VisibleTables != 2 || len(inspection.VisibleNamespaces) != 1 || inspection.VisibleNamespaces[0] != "shop" || inspection.BusinessDataRead {
		t.Fatalf("unexpected MongoDB inspection: %+v", inspection)
	}

	manifest, snapshot, files, err := collector.Snapshot(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.EvidenceVersion != dbevidence.CollectionEvidenceVersion || len(snapshot.Tables) != 2 {
		t.Fatalf("unexpected MongoDB snapshot: %+v", snapshot)
	}
	for _, rec := range snapshot.Tables {
		if !strings.HasPrefix(rec.EvidenceRef, "app/collections/") {
			t.Fatalf("expected collections/ evidence_ref, got %s", rec.EvidenceRef)
		}
		if rec.ComponentHashes.Columns != "" || rec.ComponentHashes.Options == "" || rec.ComponentHashes.Validator == "" || rec.ComponentHashes.Indexes == "" || rec.ComponentHashes.View == "" {
			t.Fatalf("unexpected component hashes for MongoDB: %+v", rec.ComponentHashes)
		}
	}
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	loadedManifest, loadedSnapshot, exists, err := dbevidence.LoadSnapshot(root, "app")
	if err != nil || !exists || loadedManifest.ServerVersion != "8.0.38" || loadedSnapshot.SourceSnapshotSHA256 != snapshot.SourceSnapshotSHA256 {
		t.Fatalf("LoadSnapshot mismatch: exists=%t err=%v snap=%+v", exists, err, loadedSnapshot)
	}
	if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}
	baseline, present, err := dbevidence.LoadBaseline(root)
	if err != nil || !present {
		t.Fatalf("LoadBaseline failed: present=%t err=%v", present, err)
	}
	unchanged := dbevidence.CompareSnapshot(snapshot, baseline, present)
	if unchanged.Summary.Unchanged != 2 || unchanged.Summary.Changed != 0 || unchanged.SourceIdentityChanged {
		t.Fatalf("expected unchanged drift report: %+v", unchanged)
	}

	// Verify EvidenceBundle returns CollectionEvidence (never fake TableEvidence) with BSON types intact.
	bundle, rawBytes, err := dbevidence.LoadEvidenceBundle(root, snapshot.EvidenceVersion, snapshot.Tables[0], nil, []string{"code:models/Order.ts"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.TableEvidence != nil || bundle.CollectionEvidence == nil || bundle.EvidenceVersion != dbevidence.CollectionEvidenceVersion ||
		bundle.ReadyFor != "model_authored_collection_fras" || bundle.BusinessDataRead ||
		!bytes.Contains(rawBytes, []byte(`"$numberDecimal": "19.9900"`)) {
		t.Fatalf("unexpected MongoDB EvidenceBundle: %+v raw=%s", bundle, string(rawBytes))
	}

	// Mutate validator on orders and view pipeline on orders_view; verify exact component drift names.
	current.Collections[0].Validator = json.RawMessage(`{"validationLevel":"moderate","validator":{"$jsonSchema":{"properties":{"amount":{"bsonType":"decimal","maximum":{"$numberDecimal":"99.9900"}}}}}}`)
	current.Collections[1].View.Pipeline = json.RawMessage(`[{"$match":{"quantity":{"$gte":{"$numberLong":"5"}}}}]`)
	_, changedSnapshot, _, err := collector.Snapshot(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	drift := dbevidence.CompareSnapshot(changedSnapshot, baseline, present)
	if drift.Summary.Changed != 2 {
		t.Fatalf("expected 2 changed collections, got %+v", drift)
	}
	if len(drift.Items[0].ChangedComponents) != 1 || drift.Items[0].ChangedComponents[0] != "validator" {
		t.Fatalf("expected validator-only drift on orders, got %+v", drift.Items[0].ChangedComponents)
	}
	if len(drift.Items[1].ChangedComponents) != 1 || drift.Items[1].ChangedComponents[0] != "view" {
		t.Fatalf("expected view-only drift on orders_view, got %+v", drift.Items[1].ChangedComponents)
	}
}

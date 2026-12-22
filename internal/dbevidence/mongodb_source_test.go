package dbevidence

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestMongoDBDeclarationValidation(t *testing.T) {
	valid := SourceConfig{SourceID: "app", Engine: EngineMongoDB, Database: "App",
		CredentialEnv: "AOCI_DB_APP_URI", Enabled: true}
	source := valid
	if err := NormalizeSource(&source); err != nil {
		t.Fatal(err)
	}
	if len(source.Namespaces) != 1 || source.Namespaces[0] != "App" || !EngineCollectable(source.Engine) {
		t.Fatalf("unexpected declaration: %+v", source)
	}
	for _, sys := range []string{"admin", "config", "local"} {
		if Included(SourceConfig{SourceID: "app", Engine: EngineMongoDB, Database: sys, Namespaces: []string{sys}, Enabled: true}, sys, "orders") {
			t.Fatalf("system namespace %q must be excluded for MongoDB", sys)
		}
	}
	for name, change := range map[string]func(*SourceConfig){
		"database required":          func(s *SourceConfig) { s.Database = "" },
		"database not URI":           func(s *SourceConfig) { s.Database = "mongodb://user:secret@host/app" },
		"credential reference only":  func(s *SourceConfig) { s.CredentialEnv = "mongodb+srv://user:secret@host/app" },
		"no file path":               func(s *SourceConfig) { s.Path = "app.db" },
		"one database":               func(s *SourceConfig) { s.Namespaces = []string{"App", "other"} },
		"namespace matches database": func(s *SourceConfig) { s.Namespaces = []string{"app"} },
		"no URI filter":              func(s *SourceConfig) { s.IncludeTables = []string{"mongodb://host/app"} },
		"no engine alias":            func(s *SourceConfig) { s.Engine = "mongo" },
	} {
		t.Run(name, func(t *testing.T) {
			source := valid
			change(&source)
			if err := NormalizeSource(&source); err == nil {
				t.Fatalf("accepted invalid declaration: %+v", source)
			}
		})
	}
}

func TestMongoDBAccessPreflightAndExample(t *testing.T) {
	source := SourceConfig{SourceID: "app", Engine: EngineMongoDB, Database: "app",
		CredentialEnv: "AOCI_DB_APP_URI", Enabled: true}
	missingPlan, err := InspectAccess(context.Background(), source, NewEnvironmentCredentialProvider(func(string) string { return "" }))
	if err != nil {
		t.Fatal(err)
	}
	if missingPlan.Status != AccessStatusActionRequired || !strings.HasPrefix(missingPlan.ConnectionStringExample, "mongodb://") || missingPlan.NetworkAccessed {
		t.Fatalf("unexpected missing-credential access plan: %+v", missingPlan)
	}
	readyPlan, err := InspectAccess(context.Background(), source, NewEnvironmentCredentialProvider(func(name string) string {
		if name == "AOCI_DB_APP_URI" {
			return "mongodb://reader:secret@127.0.0.1:27017/app?authSource=app"
		}
		return ""
	}))
	if err != nil {
		t.Fatal(err)
	}
	if readyPlan.Status != AccessStatusReady || readyPlan.NextAction != AccessActionInspectSource || readyPlan.ConnectionStringExample != "" || readyPlan.NetworkAccessed {
		t.Fatalf("unexpected ready access plan: %+v", readyPlan)
	}
}

func TestMongoDBRejectsSQLTableEvidenceShape(t *testing.T) {
	table, manifest := fixtureTable("users"), fixtureManifest()
	snapshot, _, err := BuildSnapshot(manifest, []TableEvidence{table})
	if err != nil {
		t.Fatal(err)
	}
	baseline := Baseline{Version: BaselineVersion, Sources: []BaselineSource{{SourceID: "primary",
		Engine: EnginePostgreSQL, Database: "app", EvidenceVersion: EvidenceVersion,
		SourceSnapshotSHA256: snapshot.SourceSnapshotSHA256}}}
	if err := validateBaseline(baseline); err != nil {
		t.Fatal(err)
	}
	table.Engine, manifest.Engine, snapshot.Engine, baseline.Sources[0].Engine = EngineMongoDB, EngineMongoDB, EngineMongoDB, EngineMongoDB
	_, _, _, _, tableErr := CanonicalTable(table)
	if tableErr == nil || !strings.Contains(tableErr.Error(), "engine") {
		t.Fatalf("CanonicalTable must reject MongoDB: %v", tableErr)
	}
	if err := validateSnapshot(snapshot); err == nil || !strings.Contains(err.Error(), "evidence version") {
		t.Fatalf("validateSnapshot must reject SQL EvidenceVersion for MongoDB: %v", err)
	}
	if err := validateBaseline(baseline); err == nil || !strings.Contains(err.Error(), "evidence version") {
		t.Fatalf("validateBaseline must reject SQL EvidenceVersion for MongoDB: %v", err)
	}
}

func TestMongoDBCanonicalSnapshotStoreDriftAndBundleOffline(t *testing.T) {
	root := t.TempDir()
	manifest := SourceManifest{
		Version:          SourceManifestVersion,
		SourceID:         "app",
		Engine:           EngineMongoDB,
		Database:         "shop",
		Namespaces:       []string{"shop"},
		CaseSemantics:    CaseSemantics{IdentifierCase: "preserve_exact"},
		ServerVersion:    "8.0.38",
		BusinessDataRead: false,
	}
	orders := CollectionEvidence{
		Version:   CollectionEvidenceVersion,
		Engine:    EngineMongoDB,
		SourceID:  "app",
		Database:  "shop",
		Namespace: "shop",
		Name:      "orders",
		Kind:      "collection",
		Options:   json.RawMessage(`{"capped":false}`),
		Validator: json.RawMessage(`{"validator":{"$jsonSchema":{"properties":{"amount":{"bsonType":"decimal","maximum":{"$numberDecimal":"19.9900"}},"quantity":{"bsonType":"long","minimum":{"$numberLong":"1"}}},"required":["quantity","amount"]}}}`),
		Indexes: []json.RawMessage{
			json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`),
			json.RawMessage(`{"key":{"tenant":{"$numberInt":"1"},"created":{"$numberInt":"-1"}},"name":"tenant_created","unique":true,"v":{"$numberInt":"2"}}`),
		},
	}
	view := CollectionEvidence{
		Version:   CollectionEvidenceVersion,
		Engine:    EngineMongoDB,
		SourceID:  "app",
		Database:  "shop",
		Namespace: "shop",
		Name:      "orders_view",
		Kind:      "view",
		Options:   json.RawMessage(`{}`),
		View: &CollectionView{
			ViewOn:   "orders",
			Pipeline: json.RawMessage(`[{"$match":{"quantity":{"$gte":{"$numberLong":"1"}}}}]`),
		},
		Indexes: []json.RawMessage{},
	}

	snapshot, files, err := BuildCollectionSnapshot(manifest, []CollectionEvidence{orders, view})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	loadedManifest, loadedSnapshot, exists, err := LoadSnapshot(root, "app")
	if err != nil || !exists || loadedManifest.ServerVersion != "8.0.38" || loadedSnapshot.SourceSnapshotSHA256 != snapshot.SourceSnapshotSHA256 {
		t.Fatalf("LoadSnapshot mismatch: exists=%t err=%v snap=%+v", exists, err, loadedSnapshot)
	}
	if err := AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}
	baseline, present, err := LoadBaseline(root)
	if err != nil || !present {
		t.Fatalf("LoadBaseline failed: present=%t err=%v", present, err)
	}
	unchanged := CompareSnapshot(snapshot, baseline, present)
	if unchanged.Summary.Unchanged != 2 || unchanged.Summary.Changed != 0 {
		t.Fatalf("expected unchanged drift report: %+v", unchanged)
	}
	bundle, rawBytes, err := LoadEvidenceBundle(root, snapshot.EvidenceVersion, snapshot.Tables[0], nil, []string{"code:models/Order.ts"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.TableEvidence != nil || bundle.CollectionEvidence == nil || !bytes.Contains(rawBytes, []byte(`"$numberDecimal": "19.9900"`)) {
		t.Fatalf("unexpected MongoDB EvidenceBundle: %+v raw=%s", bundle, string(rawBytes))
	}

	orders.Validator = json.RawMessage(`{"validationLevel":"moderate","validator":{"$jsonSchema":{"properties":{"amount":{"bsonType":"decimal","maximum":{"$numberDecimal":"99.9900"}}}}}}`)
	view.View.Pipeline = json.RawMessage(`[{"$match":{"quantity":{"$gte":{"$numberLong":"5"}}}}]`)
	changedSnapshot, _, err := BuildCollectionSnapshot(manifest, []CollectionEvidence{orders, view})
	if err != nil {
		t.Fatal(err)
	}
	drift := CompareSnapshot(changedSnapshot, baseline, present)
	if drift.Summary.Changed != 2 || len(drift.Items[0].ChangedComponents) != 1 || drift.Items[0].ChangedComponents[0] != "validator" ||
		len(drift.Items[1].ChangedComponents) != 1 || drift.Items[1].ChangedComponents[0] != "view" {
		t.Fatalf("unexpected MongoDB drift report: %+v", drift)
	}

	// Cover CanonicalCollection & BuildCollectionSnapshot fail-closed validation paths.
	badCases := []struct {
		name string
		edit func(*CollectionEvidence)
	}{
		{"invalid_utf8", func(c *CollectionEvidence) { c.Name = string([]byte{0xff}) }},
		{"bad_version", func(c *CollectionEvidence) { c.Version = "wrong/v0" }},
		{"bad_engine", func(c *CollectionEvidence) { c.Engine = EnginePostgreSQL }},
		{"namespace_mismatch", func(c *CollectionEvidence) { c.Namespace = "other" }},
		{"bad_name", func(c *CollectionEvidence) { c.Name = "system.profile" }},
		{"object_ref_mismatch", func(c *CollectionEvidence) { c.ObjectRef = "database://app/shop/wrong" }},
		{"non_view_with_view", func(c *CollectionEvidence) { c.View = &CollectionView{ViewOn: "orders"} }},
		{"view_without_def", func(c *CollectionEvidence) { c.Kind = "view"; c.Validator = nil; c.Indexes = nil }},
		{"view_with_validator", func(c *CollectionEvidence) {
			c.Kind = "view"
			c.View = &CollectionView{ViewOn: "orders"}
			c.Indexes = nil
		}},
		{"view_with_indexes", func(c *CollectionEvidence) {
			c.Kind = "view"
			c.View = &CollectionView{ViewOn: "orders"}
			c.Validator = nil
		}},
		{"unknown_kind", func(c *CollectionEvidence) { c.Kind = "bucket" }},
		{"bad_options", func(c *CollectionEvidence) { c.Options = json.RawMessage(`not-json`) }},
		{"bad_validator", func(c *CollectionEvidence) { c.Validator = json.RawMessage(`not-json`) }},
		{"bad_index", func(c *CollectionEvidence) { c.Indexes = []json.RawMessage{json.RawMessage(`not-json`)} }},
		{"dup_index", func(c *CollectionEvidence) {
			c.Indexes = []json.RawMessage{
				json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`),
				json.RawMessage(`{"key":{"_id":{"$numberInt":"1"}},"name":"_id_","v":{"$numberInt":"2"}}`),
			}
		}},
	}
	for _, tc := range badCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			copyCol := orders
			tc.edit(&copyCol)
			if _, _, _, _, err := CanonicalCollection(copyCol); err == nil {
				t.Fatalf("expected CanonicalCollection failure for %s", tc.name)
			}
		})
	}
	if _, _, err := BuildCollectionSnapshot(manifest, []CollectionEvidence{orders, orders}); err == nil {
		t.Fatal("expected BuildCollectionSnapshot to reject duplicate collection identity")
	}
	emptySnap, emptyFiles, err := BuildCollectionSnapshot(manifest, nil)
	if err != nil || emptySnap.State != "present_empty" || len(emptyFiles) != 0 {
		t.Fatalf("expected present_empty MongoDB snapshot, got snap=%+v err=%v", emptySnap, err)
	}
}

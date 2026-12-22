//go:build integration

package collect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestMongoDBRealCatalogCollectionAndDrift(t *testing.T) {
	adminURI := os.Getenv("AOCI_TEST_MONGODB_ADMIN_URI")
	if adminURI == "" {
		t.Skip("temporary MongoDB admin connection is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	dbName := fmt.Sprintf("aoci_evidence_%d", time.Now().UnixNano())
	adminClient, err := mongo.Connect(options.Client().ApplyURI(adminURI).SetServerSelectionTimeout(5 * time.Second))
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_ = adminClient.Database(dbName).Drop(cleanCtx)
		_ = adminClient.Disconnect(cleanCtx)
	})
	setup := adminClient.Database(dbName)

	const docSentinel = "aoci-mongo-business-doc-sentinel-never-export"
	const readerPassword = "aoci-mongo-reader-secret-password"

	mustRun := func(cmd bson.D) {
		t.Helper()
		if err := setup.RunCommand(ctx, cmd).Err(); err != nil {
			t.Fatalf("setup %s failed: %v", cmd[0].Key, err)
		}
	}

	// Ordinary collection without validator + compound index with collation + business document sentinel.
	mustRun(bson.D{{Key: "create", Value: "menu"}})
	if _, err := setup.Collection("menu").InsertOne(ctx, bson.D{{Key: "secret_note", Value: docSentinel}}); err != nil {
		t.Fatalf("insert sentinel: %v", err)
	}
	if _, err := setup.Collection("menu").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "company", Value: 1}, {Key: "service_date", Value: -1}},
		Options: options.Index().SetName("company_date").SetUnique(true).
			SetCollation(&options.Collation{Locale: "en", Strength: 2}),
	}); err != nil {
		t.Fatalf("create menu index: %v", err)
	}

	// Validated collection with BSON int64 and Decimal128.
	decimalMax, err := bson.ParseDecimal128("99.9500")
	if err != nil {
		t.Fatal(err)
	}
	mustRun(bson.D{
		{Key: "create", Value: "orders"},
		{Key: "validator", Value: bson.D{{Key: "$jsonSchema", Value: bson.D{
			{Key: "required", Value: bson.A{"amount", "qty"}},
			{Key: "properties", Value: bson.D{
				{Key: "qty", Value: bson.D{{Key: "bsonType", Value: "long"}, {Key: "minimum", Value: int64(1)}}},
				{Key: "amount", Value: bson.D{{Key: "bsonType", Value: "decimal"}, {Key: "maximum", Value: decimalMax}}},
			}},
		}}}},
		{Key: "validationLevel", Value: "strict"},
		{Key: "validationAction", Value: "error"},
	})

	// View over orders.
	mustRun(bson.D{
		{Key: "create", Value: "orders_view"},
		{Key: "viewOn", Value: "orders"},
		{Key: "pipeline", Value: bson.A{bson.D{{Key: "$project", Value: bson.D{{Key: "amount", Value: 1}}}}}},
	})

	// Time-series collection.
	mustRun(bson.D{
		{Key: "create", Value: "metrics"},
		{Key: "timeseries", Value: bson.D{{Key: "timeField", Value: "observed_at"}, {Key: "metaField", Value: "sensor"}}},
	})

	// Excluded collection (must never appear in Evidence).
	mustRun(bson.D{{Key: "create", Value: "scratch_temp"}})

	// Catalog-only role and reader user (no find/aggregate document read privileges).
	mustRun(bson.D{
		{Key: "createRole", Value: "catalogOnly"},
		{Key: "privileges", Value: bson.A{bson.D{
			{Key: "resource", Value: bson.D{{Key: "db", Value: dbName}, {Key: "collection", Value: ""}}},
			{Key: "actions", Value: bson.A{"listCollections", "listIndexes"}},
		}}},
		{Key: "roles", Value: bson.A{}},
	})
	mustRun(bson.D{
		{Key: "createUser", Value: "reader"},
		{Key: "pwd", Value: readerPassword},
		{Key: "roles", Value: bson.A{"catalogOnly"}},
	})

	readerURL, err := url.Parse(adminURI)
	if err != nil {
		t.Fatal(err)
	}
	readerURL.User = url.UserPassword("reader", readerPassword)
	params := readerURL.Query()
	params.Set("authSource", dbName)
	readerURL.RawQuery = params.Encode()
	readerURI := readerURL.String()

	repoRoot := t.TempDir()
	source := dbevidence.SourceConfig{
		SourceID:      "mongo",
		Engine:        dbevidence.EngineMongoDB,
		Database:      dbName,
		CredentialEnv: "AOCI_DB_MONGO_URI",
		ExcludeTables: []string{"*_temp"},
		Enabled:       true,
	}
	collector := NewCollectorAtRoot(repoRoot)
	collector.credentialProvider = dbevidence.NewEnvironmentCredentialProvider(func(name string) string {
		if name == "AOCI_DB_MONGO_URI" {
			return readerURI
		}
		return ""
	})

	// 1. Inspect + repeat byte-identical Snapshot + Write/Load/Accept/Bundle.
	inspection, err := collector.Inspect(ctx, source)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if inspection.VisibleTables != 4 || inspection.BusinessDataRead || inspection.ServerVersion == "" {
		t.Fatalf("unexpected inspection: %+v", inspection)
	}

	manifest1, snap1, files1, err := collector.Snapshot(ctx, source)
	if err != nil {
		t.Fatalf("Snapshot 1 failed: %v", err)
	}
	_, snap2, files2, err := collector.Snapshot(ctx, source)
	if err != nil {
		t.Fatalf("Snapshot 2 failed: %v", err)
	}
	if snap1.SourceSnapshotSHA256 != snap2.SourceSnapshotSHA256 || len(snap1.Tables) != 4 {
		t.Fatalf("repeat snapshot mismatch: %s vs %s (len=%d)", snap1.SourceSnapshotSHA256, snap2.SourceSnapshotSHA256, len(snap1.Tables))
	}
	for ref, data := range files1 {
		if !bytes.Equal(data, files2[ref]) {
			t.Fatalf("repeat bytes differed for %s", ref)
		}
		if bytes.Contains(data, []byte(docSentinel)) || bytes.Contains(data, []byte(readerPassword)) {
			t.Fatalf("sentinel leaked into %s", ref)
		}
	}
	if err := dbevidence.WriteSnapshot(repoRoot, manifest1, snap1, files1); err != nil {
		t.Fatalf("WriteSnapshot failed: %v", err)
	}
	if _, loaded, exists, err := dbevidence.LoadSnapshot(repoRoot, "mongo"); err != nil || !exists || loaded.SourceSnapshotSHA256 != snap1.SourceSnapshotSHA256 {
		t.Fatalf("LoadSnapshot failed: exists=%t err=%v", exists, err)
	}
	if err := dbevidence.AcceptSnapshot(repoRoot, snap1, snap1.SourceSnapshotSHA256); err != nil {
		t.Fatalf("AcceptSnapshot failed: %v", err)
	}
	baseline, present, err := dbevidence.LoadBaseline(repoRoot)
	if err != nil || !present {
		t.Fatalf("LoadBaseline failed: present=%t err=%v", present, err)
	}
	if report := dbevidence.CompareSnapshot(snap1, baseline, present); report.Summary.Unchanged != 4 || report.Summary.Changed != 0 {
		t.Fatalf("expected unchanged replay: %+v", report)
	}

	// Verify EvidenceBundle preserves BSON int64 & Decimal128 without leaking sentinels.
	ordersRef, _ := dbevidence.CanonicalObjectRef("mongo", dbName, "orders")
	var ordersRec dbevidence.SnapshotTable
	for _, rec := range snap1.Tables {
		if rec.ObjectRef == ordersRef {
			ordersRec = rec
		}
	}
	bundle, bundleBytes, err := dbevidence.LoadEvidenceBundle(repoRoot, snap1.EvidenceVersion, ordersRec, nil, nil, nil)
	if err != nil {
		t.Fatalf("LoadEvidenceBundle failed: %v", err)
	}
	if bundle.TableEvidence != nil || bundle.CollectionEvidence == nil || bundle.BusinessDataRead ||
		!bytes.Contains(bundleBytes, []byte(`"$numberLong": "1"`)) || !bytes.Contains(bundleBytes, []byte(`"$numberDecimal": "99.9500"`)) {
		t.Fatalf("unexpected bundle: %s", string(bundleBytes))
	}

	// 2. Component drift (index on menu, validator on orders), new collection, removed view; metrics stays unchanged!
	if _, err := setup.Collection("menu").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "status", Value: 1}},
		Options: options.Index().SetName("status_1"),
	}); err != nil {
		t.Fatalf("add menu index: %v", err)
	}
	mustRun(bson.D{
		{Key: "collMod", Value: "orders"},
		{Key: "validationAction", Value: "warn"},
	})
	mustRun(bson.D{{Key: "create", Value: "audit_log"}})
	if err := setup.Collection("orders_view").Drop(ctx); err != nil {
		t.Fatalf("drop view: %v", err)
	}

	_, snapDrift, _, err := collector.Snapshot(ctx, source)
	if err != nil {
		t.Fatalf("drift Snapshot failed: %v", err)
	}
	drift := dbevidence.CompareSnapshot(snapDrift, baseline, present)
	if drift.Summary.Unchanged != 1 || drift.Summary.Changed != 2 || drift.Summary.New != 1 || drift.Summary.Removed != 1 {
		t.Fatalf("unexpected drift summary: %+v items=%+v", drift.Summary, drift.Items)
	}
	menuRef, _ := dbevidence.CanonicalObjectRef("mongo", dbName, "menu")
	metricsRef, _ := dbevidence.CanonicalObjectRef("mongo", dbName, "metrics")
	for _, item := range drift.Items {
		switch item.ObjectRef {
		case menuRef:
			if item.Status != dbevidence.DriftChanged || !slices.Equal(item.ChangedComponents, []string{"indexes"}) {
				t.Fatalf("unexpected menu drift: %+v", item)
			}
		case ordersRef:
			if item.Status != dbevidence.DriftChanged || !slices.Equal(item.ChangedComponents, []string{"validator"}) {
				t.Fatalf("unexpected orders drift: %+v", item)
			}
		case metricsRef:
			if item.Status != dbevidence.DriftUnchanged {
				t.Fatalf("unrelated metrics collection drifted: %+v", item)
			}
		}
	}

	// 3. TLS-disabling URI is refused without advancing Baseline or leaking password.
	badCollector := NewCollectorAtRoot(repoRoot)
	badCollector.credentialProvider = dbevidence.NewEnvironmentCredentialProvider(func(string) string {
		return readerURI + "&tlsInsecure=true"
	})
	if _, _, _, err := badCollector.Snapshot(ctx, source); err == nil {
		t.Fatal("accepted tlsInsecure=true URI")
	} else {
		var srcErr *dbevidence.SourceError
		if !errors.As(err, &srcErr) || srcErr.Code != "connection_failed" || strings.Contains(err.Error(), readerPassword) {
			t.Fatalf("unexpected TLS refusal error: %v", err)
		}
	}
}

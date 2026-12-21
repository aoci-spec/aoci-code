//go:build integration

package mongocatalog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestMongoDBCatalog(t *testing.T) {
	uri := os.Getenv("AOCI_TEST_MONGODB_ADMIN_URI")
	if uri == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("missing AOCI_TEST_MONGODB_ADMIN_URI")
		}
		t.Skip("set AOCI_TEST_MONGODB_ADMIN_URI to a disposable MongoDB server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	databaseName := fmt.Sprintf("aoci_catalog_%d", time.Now().UnixNano())
	admin := catalogTestClient(t, options.Client().ApplyURI(uri))
	setup := admin.Database(databaseName)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := setup.Drop(cleanup); err != nil {
			t.Error("fixture database cleanup failed")
		}
	})

	const documentSentinel = "aoci-document-must-stay-private"
	runSetup(t, ctx, setup, bson.D{{Key: "create", Value: "menu"}})
	if _, err := setup.Collection("menu").InsertOne(ctx, bson.D{{Key: "private_field", Value: documentSentinel}}); err != nil {
		t.Fatal("fixture document insert failed")
	}
	_, err := setup.Collection("menu").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "company", Value: 1}, {Key: "service_date", Value: -1}},
		Options: options.Index().SetName("company_date").SetUnique(true).
			SetCollation(&options.Collation{Locale: "en", Strength: 2}),
	})
	if err != nil {
		t.Fatal("fixture compound index creation failed")
	}
	runSetup(t, ctx, setup, bson.D{
		{Key: "create", Value: "validated"},
		{Key: "validator", Value: bson.D{{Key: "$jsonSchema", Value: bson.D{
			{Key: "required", Value: bson.A{"amount"}},
			{Key: "properties", Value: bson.D{{Key: "amount", Value: bson.D{{Key: "minimum", Value: int64(1)}}}}},
		}}}},
	})
	runSetup(t, ctx, setup, bson.D{
		{Key: "create", Value: "validated_view"},
		{Key: "viewOn", Value: "validated"},
		{Key: "pipeline", Value: bson.A{bson.D{{Key: "$project", Value: bson.D{{Key: "amount", Value: 1}}}}}},
	})
	runSetup(t, ctx, setup, timeSeriesCommand())

	const readerPassword = "aoci-catalog-test-password"
	runSetup(t, ctx, setup, bson.D{
		{Key: "createRole", Value: "catalogOnly"},
		{Key: "privileges", Value: bson.A{bson.D{
			{Key: "resource", Value: bson.D{{Key: "db", Value: databaseName}, {Key: "collection", Value: ""}}},
			{Key: "actions", Value: bson.A{"listCollections", "listIndexes"}},
		}}},
		{Key: "roles", Value: bson.A{}},
	})
	runSetup(t, ctx, setup, bson.D{
		{Key: "createUser", Value: "reader"},
		{Key: "pwd", Value: readerPassword},
		{Key: "roles", Value: bson.A{"catalogOnly"}},
	})

	var trace commandTrace
	readerURL, err := url.Parse(uri)
	if err != nil {
		t.Fatal("invalid MongoDB fixture URI")
	}
	readerURL.User = url.UserPassword("reader", readerPassword)
	params := readerURL.Query()
	params.Set("authSource", databaseName)
	readerURL.RawQuery = params.Encode()
	readerURI := readerURL.String()
	opts, err := clientOptions(readerURI)
	if err != nil {
		t.Fatal(err)
	}
	reader := catalogTestClient(t, opts.SetMonitor(&event.CommandMonitor{Started: trace.started})).Database(databaseName)

	t.Run("stable read with only catalog privileges", func(t *testing.T) {
		result, err := collect(ctx, reader)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Collections []struct {
				Name    string
				Kind    string
				Options bson.Raw
				Indexes []bson.Raw
			}
		}
		if err := bson.Unmarshal(result.Evidence, &doc); err != nil {
			t.Fatal(err)
		}
		catalog := doc.Collections
		commands := trace.snapshot()
		if len(catalog) != 4 || !onlyCatalogCommands(commands) {
			t.Fatalf("catalog names or command boundary mismatch: collections=%d, commands=%v", len(catalog), commands)
		}
		menu, metrics, validated, view := catalog[0], catalog[1], catalog[2], catalog[3]
		if menu.Name != "menu" || metrics.Name != "metrics" || validated.Name != "validated" || view.Name != "validated_view" {
			t.Fatal("logical collection names should be sorted and exclude system collections")
		}
		if menu.Options.Lookup("validator").Type != 0 {
			t.Fatal("absent validator must stay absent")
		}
		if minimum, ok := validated.Options.Lookup("validator", "$jsonSchema", "properties", "amount", "minimum").Int64OK(); !ok || minimum != 1 {
			t.Fatal("catalog lost the BSON int64 in the validator")
		}
		if bytes.Contains(result.Evidence, []byte(documentSentinel)) || bytes.Contains(result.Evidence, []byte(readerPassword)) ||
			bytes.Contains(result.Evidence, []byte("idIndex")) || bytes.Contains(result.Evidence, []byte("uuid")) {
			t.Fatal("unexpected raw catalog data")
		}
		again, err := Collect(ctx, readerURI, databaseName)
		if err != nil || result.ServerVersion == "" || result.ServerVersion != again.ServerVersion || !bytes.Equal(result.Evidence, again.Evidence) {
			t.Fatalf("repeat capture differs: %v", err)
		}
		t.Logf("catalog-only buildInfo reports MongoDB %s", result.ServerVersion)
		if len(menu.Indexes) != 2 {
			t.Fatalf("expected both menu indexes, got %d", len(menu.Indexes))
		}
		compound := menu.Indexes[1]
		keys, err := compound.Lookup("key").Document().Elements()
		if err != nil || len(keys) != 2 || keys[0].Key() != "company" || keys[1].Key() != "service_date" ||
			keys[1].Value().Int32() != -1 || compound.Lookup("collation", "strength").Int32() != 2 {
			t.Fatal("catalog lost compound index order or options")
		}
		if metrics.Kind != "timeseries" || view.Kind != "view" || len(view.Indexes) != 0 ||
			view.Options.Lookup("viewOn").StringValue() != "validated" {
			t.Fatal("catalog lost a logical time-series collection or view")
		}
	})

	t.Run("cursor pagination and permissions", func(t *testing.T) {
		trace.reset("", 0, nil)
		docs, err := readDocuments(ctx, reader, bson.D{
			{Key: "listIndexes", Value: "menu"},
			{Key: "cursor", Value: bson.D{{Key: "batchSize", Value: 1}}},
		})
		commands := trace.snapshot()
		if err != nil || len(docs) != 2 || !slices.Contains(commands, "getMore") {
			t.Fatalf("metadata cursor was not exhausted: documents=%d, commands=%v, error=%v", len(docs), commands, err)
		}
		var denied mongo.CommandError
		err = reader.RunCommand(ctx, bson.D{{Key: "find", Value: "menu"}}).Err()
		if !errors.As(err, &denied) || denied.Code != 13 {
			t.Fatal("catalog role must not be able to read business documents")
		}
	})

	t.Run("cancel while fetching the next cursor batch", func(t *testing.T) {
		reading, cancel := context.WithCancel(ctx)
		defer cancel()
		trace.reset("getMore", 1, cancel)
		defer trace.reset("", 0, nil)
		docs, err := readDocuments(reading, reader, bson.D{
			{Key: "listIndexes", Value: "menu"},
			{Key: "cursor", Value: bson.D{{Key: "batchSize", Value: 1}}},
		})
		if !errors.Is(err, context.Canceled) || docs != nil || !slices.Contains(trace.snapshot(), "getMore") {
			t.Fatalf("canceled getMore returned %d documents: %v", len(docs), err)
		}
	})

	// The monitor runs on the driver side. Pass setup errors back to the
	// test goroutine without retaining a mutable result across callbacks.
	betweenReads := func(t *testing.T, mutate func() error) (*Catalog, error) {
		t.Helper()
		done := make(chan error, 1)
		trace.reset("listCollections", 2, func() { done <- mutate() })
		defer trace.reset("", 0, nil)
		result, err := collect(ctx, reader)
		select {
		case setupErr := <-done:
			if setupErr != nil {
				t.Fatal("fixture mutation failed")
			}
		default:
			t.Fatalf("second pass did not run: %v", err)
		}
		return result, err
	}

	t.Run("index-only mutation fails the double read", func(t *testing.T) {
		catalog, err := betweenReads(t, func() error {
			_, setupError := setup.Collection("menu").Indexes().CreateOne(ctx, mongo.IndexModel{
				Keys: bson.D{{Key: "status", Value: 1}},
			})
			return setupError
		})
		if !errors.Is(err, ErrCatalogChanged) || catalog != nil {
			t.Fatalf("expected index-only change to refuse the catalog, got %v", err)
		}
	})

	t.Run("time-series replacement changes the guard", func(t *testing.T) {
		catalog, err := betweenReads(t, func() error {
			setupError := setup.Collection("metrics").Drop(ctx)
			if setupError == nil {
				setupError = setup.RunCommand(ctx, timeSeriesCommand()).Err()
			}
			return setupError
		})
		if !errors.Is(err, ErrCatalogChanged) || catalog != nil {
			t.Fatalf("expected time-series replacement to refuse the catalog, got %v", err)
		}
	})

	t.Run("canceled reads return no rows", func(t *testing.T) {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		catalog, err := collect(canceled, reader)
		if !errors.Is(err, context.Canceled) || catalog != nil {
			t.Fatalf("expected cancellation without partial catalog, got %v", err)
		}
	})

	t.Run("second pass authorization failure returns no rows", func(t *testing.T) {
		catalog, err := betweenReads(t, func() error {
			return setup.RunCommand(ctx, bson.D{
				{Key: "revokePrivilegesFromRole", Value: "catalogOnly"},
				{Key: "privileges", Value: bson.A{bson.D{
					{Key: "resource", Value: bson.D{{Key: "db", Value: databaseName}, {Key: "collection", Value: ""}}},
					{Key: "actions", Value: bson.A{"listIndexes"}},
				}}},
			}).Err()
		})
		var denied *Error
		if !errors.As(err, &denied) || denied.Code != "permission_denied" || denied.Op != "listIndexes" || catalog != nil || errors.Unwrap(err) != nil {
			t.Fatalf("expected a redacted second-pass error without observations, got %v", err)
		}
	})
}

type commandTrace struct {
	mu        sync.Mutex
	commands  []string
	watch     string
	remaining int
	hook      func()
}

func (t *commandTrace) started(_ context.Context, command *event.CommandStartedEvent) {
	t.mu.Lock()
	t.commands = append(t.commands, command.CommandName)
	var hook func()
	if command.CommandName == t.watch {
		t.remaining--
		if t.remaining == 0 {
			hook = t.hook
		}
	}
	t.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (t *commandTrace) reset(command string, nth int, hook func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.commands = nil
	t.watch, t.remaining, t.hook = command, nth, hook
}

func (t *commandTrace) snapshot() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.commands)
}

func catalogTestClient(t *testing.T, config *options.ClientOptions) *mongo.Client {
	t.Helper()
	client, err := mongo.Connect(config.SetServerSelectionTimeout(5 * time.Second))
	if err != nil {
		t.Fatal("fixture MongoDB client configuration failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.Disconnect(ctx); err != nil {
			t.Error("fixture MongoDB disconnect failed")
		}
	})
	return client
}

func runSetup(t *testing.T, ctx context.Context, db *mongo.Database, command bson.D) {
	t.Helper()
	if err := db.RunCommand(ctx, command).Err(); err != nil {
		t.Fatalf("MongoDB fixture setup command %s failed", command[0].Key)
	}
}

func onlyCatalogCommands(commands []string) bool {
	var listings, builds int
	for _, command := range commands {
		switch command {
		case "buildInfo":
			builds++
		case "listCollections":
			listings++
		case "listIndexes", "getMore", "killCursors":
		default:
			return false
		}
	}
	return builds == 1 && listings == 2 && commands[0] == "buildInfo"
}

func timeSeriesCommand() bson.D {
	return bson.D{
		{Key: "create", Value: "metrics"},
		{Key: "timeseries", Value: bson.D{{Key: "timeField", Value: "observed_at"}, {Key: "metaField", Value: "sensor"}}},
	}
}

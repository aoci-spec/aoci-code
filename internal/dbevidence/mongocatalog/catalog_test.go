package mongocatalog

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func requireFailure(t *testing.T, err error, code, object string) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != code || failure.Object != object || errors.Unwrap(err) != nil {
		t.Fatalf("want redacted %s for %q, got %v", code, object, err)
	}
}

func TestConnectionPolicy(t *testing.T) {
	for _, prefix := range []string{"mongodb://", "mongodb+srv://"} {
		uri := prefix + "example.test/db?"
		if err := checkURI(uri + "tls=true"); err != nil {
			t.Fatal(err)
		}
		for _, option := range []string{"tlsInsecure=true", "sslInsecure=true", "tlsAllowInvalidCertificates=true", "TLSAllowInvalidHostnames=TRUE", "tls%49nsecure=true&tlsInsecure=false", "tls=true;tlsInsecure=true"} {
			_, err := clientOptions(uri + option)
			requireFailure(t, err, "connection_failed", "")
		}
	}
	if _, err := clientOptions("mongodb://localhost:27017/?tls=true"); err != nil {
		t.Fatal(err)
	}
	for _, uri := range []string{"http://example.test", "mongodb://bad:secret@localhost/?connectTimeoutMS=wrong", "mongodb://localhost/?tlsInsecure=%zz"} {
		_, err := clientOptions(uri)
		requireFailure(t, err, "connection_failed", "")
		if strings.Contains(err.Error(), "secret") {
			t.Fatal("URI leaked")
		}
	}
	for _, host := range []string{"test.docdb.amazonaws.com", "test.mongo.cosmos.azure.com", "test.documents.azure.com"} {
		_, err := clientOptions("mongodb://" + host + ":27017/")
		requireFailure(t, err, "unsupported_catalog_feature", "")
	}
}

func TestBuildInfoRequiresMongoDBMetadata(t *testing.T) {
	fields := bson.D{{Key: "version", Value: "8.0.38"}, {Key: "gitVersion", Value: strings.Repeat("a", 40)}, {Key: "versionArray", Value: bson.A{8, 0, 38, 0}}, {Key: "buildEnvironment", Value: bson.D{}}}
	if v, err := identifyServer(evidenceBSON(t, fields)); err != nil || v != "8.0.38" {
		t.Fatalf("unexpected server %q: %v", v, err)
	}
	for _, product := range []string{"DocumentDB", "Cosmos DB", "FerretDB"} {
		_, err := identifyServer(evidenceBSON(t, append(fields, bson.E{Key: "service", Value: product})))
		requireFailure(t, err, "unsupported_catalog_feature", "")
	}
	_, err := identifyServer(evidenceBSON(t, fields[:1]))
	requireFailure(t, err, "unsupported_catalog_feature", "")
}

func TestCatalogFailures(t *testing.T) {
	ctx := context.Background()
	for _, code := range []int32{13, 18, 999} {
		driver := mongo.CommandError{Code: code, Message: "secret diagnostic"}
		err := queryError(ctx, "listIndexes", driver)
		want := "permission_denied"
		if code == 999 {
			want = "catalog_query_failed"
		}
		requireFailure(t, err, want, "")
		if strings.Contains(err.Error(), "secret") || errors.As(err, &driver) {
			t.Fatal("driver error leaked")
		}
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if !errors.Is(queryError(ctx, "listCollections", cause), cause) {
			t.Fatalf("lost %v", cause)
		}
	}
	var missing context.Context
	if c, err := Collect(missing, "mongodb://localhost", "test"); err == nil || c != nil {
		t.Fatal("nil context")
	}
	if c, err := collect(ctx, nil); err == nil || c != nil {
		t.Fatal("nil database")
	}
	if docs, err := readDocuments(missing, nil, nil); err == nil || docs != nil {
		t.Fatal("nil cursor inputs")
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if c, err := Collect(expired, "mongodb://localhost", "test"); !errors.Is(err, context.DeadlineExceeded) || c != nil {
		t.Fatal("deadline not honored")
	}
}

func TestCatalogGuards(t *testing.T) {
	doc := func(kind string) bson.Raw {
		return evidenceBSON(t, bson.D{{Key: "name", Value: "metrics"}, {Key: "type", Value: kind}})
	}
	_, err := observe(doc("other"), bson.RawValue{})
	requireFailure(t, err, "unsupported_catalog_feature", "metrics")
	uuid := func(subtype byte, size int) bson.RawValue {
		return evidenceBSON(t, bson.D{{Key: "id", Value: bson.Binary{Subtype: subtype, Data: make([]byte, size)}}}).Lookup("id")
	}
	for _, invalid := range []bson.RawValue{{}, uuid(0, 16), uuid(4, 15)} {
		_, err := observe(doc("timeseries"), invalid)
		requireFailure(t, err, "unsupported_catalog_feature", "metrics")
	}
	a, err := observe(doc("timeseries"), uuid(4, 16))
	if err != nil || !equalCollection(a, a) {
		t.Fatal("valid bucket UUID rejected")
	}
	b := a
	b.bucketUUID = uuid(4, 16)
	b.bucketUUID.Value[5] = 1
	if equalCollection(a, b) {
		t.Fatal("ignored bucket replacement")
	}
	b = a
	b.Indexes = []bson.Raw{doc("index")}
	if equalCollection(a, b) {
		t.Fatal("ignored index drift")
	}
	b = a
	b.Metadata = doc("view")
	if equalCollection(a, b) {
		t.Fatal("ignored metadata drift")
	}
}

func TestSortNames(t *testing.T) {
	named := func(name string) bson.Raw { return evidenceBSON(t, bson.D{{Key: "name", Value: name}}) }
	a, b := named("a"), named("b")
	docs := []bson.Raw{b, a}
	if err := sortNames(docs); err != nil || !bytes.Equal(docs[0], a) {
		t.Fatalf("not sorted: %v", err)
	}
	for _, bad := range [][]bson.Raw{{a, b, a}, {named("")}, {evidenceBSON(t, bson.D{})}} {
		if sortNames(bad) == nil {
			t.Fatal("accepted duplicate or missing name")
		}
	}
}

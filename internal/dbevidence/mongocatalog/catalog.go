// Package mongocatalog reads MongoDB catalog metadata into memory.
package mongocatalog

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// ErrCatalogChanged indicates that two complete observations differed.
var ErrCatalogChanged = errors.New("MongoDB catalog changed between reads")

// observation retains raw catalog bytes, including UUIDs, only for the two reads.
type observation struct {
	Name     string
	Kind     string
	Metadata bson.Raw
	Indexes  []bson.Raw

	bucketUUID bson.RawValue
}

// Matching passes cannot detect changes reverted between observations.
func collect(ctx context.Context, database *mongo.Database) (*Catalog, error) {
	return collectWithFilter(ctx, database, nil)
}

func collectWithFilter(ctx context.Context, database *mongo.Database, include func(string) bool) (*Catalog, error) {
	if ctx == nil || database == nil {
		return nil, &Error{Code: "connection_failed", Op: "open"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	version, err := serverVersion(ctx, database)
	if err != nil {
		return nil, err
	}
	first, err := readCatalog(ctx, database, include)
	if err != nil {
		return nil, err
	}
	second, err := readCatalog(ctx, database, include)
	if err != nil {
		return nil, err
	}
	if !slices.EqualFunc(first, second, equalCollection) {
		return nil, ErrCatalogChanged
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	encoded, err := encodeEvidence(second)
	if err != nil {
		return nil, err
	}
	projected, err := projectCollections(second)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Catalog{ServerVersion: version, Evidence: encoded, Collections: projected}, nil
}

func readCatalog(ctx context.Context, database *mongo.Database, include func(string) bool) ([]observation, error) {
	listing, err := readDocuments(ctx, database, bson.D{{Key: "listCollections", Value: 1}})
	if err != nil {
		return nil, err
	}
	if err := sortNames(listing); err != nil {
		return nil, queryError(ctx, "listCollections", err)
	}

	buckets := make(map[string]bson.RawValue)
	for _, item := range listing {
		name := item.Lookup("name").StringValue()
		if strings.HasPrefix(name, "system.buckets.") {
			buckets[name] = item.Lookup("info", "uuid")
		}
	}
	collections := make([]observation, 0, len(listing))
	for _, item := range listing {
		name := item.Lookup("name").StringValue()
		if strings.HasPrefix(name, "system.") {
			continue
		}
		if include != nil && !include(name) {
			continue
		}
		entry, err := observe(item, buckets["system.buckets."+name])
		if err != nil {
			return nil, err
		}
		if entry.Kind != "view" {
			entry.Indexes, err = readDocuments(ctx, database, bson.D{{Key: "listIndexes", Value: name}})
			if err != nil {
				return nil, err
			}
			if err := sortNames(entry.Indexes); err != nil {
				return nil, queryError(ctx, "listIndexes", err)
			}
		}
		collections = append(collections, entry)
	}
	return collections, nil
}

func observe(item bson.Raw, bucket bson.RawValue) (observation, error) {
	name, _ := item.Lookup("name").StringValueOK()
	kind, _ := item.Lookup("type").StringValueOK()
	entry := observation{Name: name, Kind: kind, Metadata: item}
	switch kind {
	case "collection", "view":
	case "timeseries":
		// The logical listing may omit its UUID. Use the backing bucket only as a guard.
		subtype, uuid, ok := bucket.BinaryOK()
		if !ok || subtype != 4 || len(uuid) != 16 {
			return observation{}, unsupported(name)
		}
		entry.bucketUUID = bucket
	default:
		return observation{}, unsupported(name)
	}
	return entry, nil
}

func readDocuments(ctx context.Context, database *mongo.Database, command bson.D) ([]bson.Raw, error) {
	if ctx == nil || database == nil || len(command) == 0 {
		return nil, &Error{Code: "catalog_query_failed", Op: "cursor"}
	}
	cursor, err := database.RunCommandCursor(ctx, command)
	if err != nil {
		return nil, queryError(ctx, command[0].Key, err)
	}
	defer func() {
		// A canceled read can still leave a server-side cursor. Give its
		// cleanup a separate bounded context.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = cursor.Close(cleanup)
	}()
	var documents []bson.Raw
	for cursor.Next(ctx) {
		documents = append(documents, bytes.Clone(cursor.Current))
	}
	if err := cursor.Err(); err != nil {
		return nil, queryError(ctx, command[0].Key, err)
	}
	return documents, nil
}

func sortNames(documents []bson.Raw) error {
	for _, document := range documents {
		if name, ok := document.Lookup("name").StringValueOK(); !ok || name == "" {
			return errors.New("catalog document has no name")
		}
	}
	slices.SortFunc(documents, func(left, right bson.Raw) int {
		return strings.Compare(left.Lookup("name").StringValue(), right.Lookup("name").StringValue())
	})
	for i := 1; i < len(documents); i++ {
		if documents[i-1].Lookup("name").StringValue() == documents[i].Lookup("name").StringValue() {
			return errors.New("catalog contains a duplicate name")
		}
	}
	return nil
}

func equalCollection(left, right observation) bool {
	return left.Name == right.Name && left.Kind == right.Kind && bytes.Equal(left.Metadata, right.Metadata) &&
		left.bucketUUID.Equal(right.bucketUUID) &&
		slices.EqualFunc(left.Indexes, right.Indexes, func(a, b bson.Raw) bool { return bytes.Equal(a, b) })
}

package mongocatalog

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// encodeEvidence encodes the structural observations for one selected database
// as deterministic BSON. The result is internal to the catalog package's
// callers and carries no Snapshot or Baseline identity.
func encodeEvidence(catalog []observation) (bson.Raw, error) {
	collections := slices.Clone(catalog)
	slices.SortFunc(collections, func(left, right observation) int {
		return strings.Compare(url.PathEscape(left.Name), url.PathEscape(right.Name))
	})
	records := make(bson.A, 0, len(collections))
	for index, collection := range collections {
		if index > 0 && collection.Name == collections[index-1].Name {
			return nil, errors.New("MongoDB Evidence contains duplicate collection names")
		}
		record, err := encodeCollection(collection)
		if err != nil {
			return nil, unsupported(collection.Name)
		}
		records = append(records, record)
	}
	return bson.Marshal(bson.D{{Key: "collections", Value: records}})
}

func encodeCollection(collection observation) (bson.D, error) {
	name := collection.Name
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) || strings.TrimSpace(name) != name ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 || strings.HasPrefix(name, "system.") {
		return nil, errors.New("MongoDB Evidence requires a logical collection name")
	}
	switch collection.Kind {
	case "collection", "timeseries":
	case "view":
		if len(collection.Indexes) > 0 {
			return nil, errors.New("MongoDB Evidence views cannot carry indexes")
		}
	default:
		return nil, errors.New("MongoDB Evidence contains an unsupported collection kind")
	}
	if err := collection.Metadata.Validate(); err != nil {
		return nil, errors.New("MongoDB Evidence contains invalid collection BSON")
	}
	if _, err := orderedDocument(collection.Metadata); err != nil {
		return nil, err
	}
	listedName, _ := collection.Metadata.Lookup("name").StringValueOK()
	kind, _ := collection.Metadata.Lookup("type").StringValueOK()
	options, ok := collection.Metadata.Lookup("options").DocumentOK()
	if collection.Name != listedName || collection.Kind != kind || !ok {
		return nil, errors.New("MongoDB Evidence requires complete, matching collection metadata")
	}
	orderedOptions, err := orderedDocument(options)
	if err != nil {
		return nil, err
	}
	orderedOptions = slices.DeleteFunc(orderedOptions, func(field bson.E) bool { return field.Key == "storageEngine" })
	indexes, err := encodeIndexes(collection.Indexes)
	if err != nil {
		return nil, err
	}
	// UUIDs and idIndex belong to the catalog observation. The authoritative
	// index definitions, including _id, are already in the listIndexes result.
	return bson.D{
		{Key: "name", Value: collection.Name},
		{Key: "kind", Value: collection.Kind},
		{Key: "options", Value: orderedOptions},
		{Key: "indexes", Value: indexes},
	}, nil
}

func encodeIndexes(indexes []bson.Raw) (bson.A, error) {
	sorted := slices.Clone(indexes)
	for _, index := range sorted {
		if err := index.Validate(); err != nil {
			return nil, errors.New("MongoDB Evidence contains invalid index BSON")
		}
	}
	if err := sortNames(sorted); err != nil {
		return nil, err
	}
	records := make(bson.A, 0, len(sorted))
	for _, index := range sorted {
		if _, ok := index.Lookup("key").DocumentOK(); !ok {
			return nil, errors.New("MongoDB Evidence index has no key document")
		}
		if index.Lookup("buildUUID").Type != 0 {
			return nil, errors.New("MongoDB Evidence cannot encode an unfinished index build")
		}
		fields, err := orderedDocument(index)
		if err != nil {
			return nil, err
		}
		// Namespace is already bound by the outer collection; storageEngine
		// describes the physical layout rather than the index definition.
		fields = slices.DeleteFunc(fields, func(field bson.E) bool {
			return field.Key == "ns" || field.Key == "storageEngine"
		})
		records = append(records, fields)
	}
	return records, nil
}

// orderedDocument sorts independent fields at this level only. A RawValue is
// emitted with its original bytes, preserving BSON types and nested order.
func orderedDocument(document bson.Raw) (bson.D, error) {
	elements, err := document.Elements()
	if err != nil {
		return nil, errors.New("MongoDB Evidence contains an invalid BSON document")
	}
	fields := make(bson.D, 0, len(elements))
	for _, element := range elements {
		fields = append(fields, bson.E{Key: element.Key(), Value: element.Value()})
	}
	slices.SortFunc(fields, func(left, right bson.E) int { return strings.Compare(left.Key, right.Key) })
	for i := 1; i < len(fields); i++ {
		if fields[i-1].Key == fields[i].Key {
			return nil, errors.New("MongoDB Evidence contains duplicate BSON field names")
		}
	}
	return fields, nil
}

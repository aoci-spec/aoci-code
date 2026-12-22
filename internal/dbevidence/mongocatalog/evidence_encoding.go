package mongocatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aoci-spec/aoci-code/internal/dbevidence/mongocatalog/extjson"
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

func orderedDocument(document bson.Raw) (bson.D, error) {
	return extjson.OrderedDocument(document)
}

func projectCollections(catalog []observation) ([]Collection, error) {
	collections := slices.Clone(catalog)
	slices.SortFunc(collections, func(left, right observation) int {
		return strings.Compare(url.PathEscape(left.Name), url.PathEscape(right.Name))
	})
	result := make([]Collection, 0, len(collections))
	for index, collection := range collections {
		if index > 0 && collection.Name == collections[index-1].Name {
			return nil, errors.New("MongoDB Evidence contains duplicate collection names")
		}
		projected, err := projectCollection(collection)
		if err != nil {
			return nil, unsupported(collection.Name)
		}
		result = append(result, projected)
	}
	return result, nil
}

func projectCollection(collection observation) (Collection, error) {
	name := collection.Name
	if !ValidCollectionName(name) {
		return Collection{}, errors.New("MongoDB Evidence requires a logical collection name")
	}
	switch collection.Kind {
	case "collection", "timeseries":
	case "view":
		if len(collection.Indexes) > 0 {
			return Collection{}, errors.New("MongoDB Evidence views cannot carry indexes")
		}
	default:
		return Collection{}, errors.New("MongoDB Evidence contains an unsupported collection kind")
	}
	if err := collection.Metadata.Validate(); err != nil {
		return Collection{}, errors.New("MongoDB Evidence contains invalid collection BSON")
	}
	if _, err := orderedDocument(collection.Metadata); err != nil {
		return Collection{}, err
	}
	listedName, _ := collection.Metadata.Lookup("name").StringValueOK()
	kind, _ := collection.Metadata.Lookup("type").StringValueOK()
	optionsRaw, ok := collection.Metadata.Lookup("options").DocumentOK()
	if collection.Name != listedName || collection.Kind != kind || !ok {
		return Collection{}, errors.New("MongoDB Evidence requires complete, matching collection metadata")
	}
	orderedOptions, err := orderedDocument(optionsRaw)
	if err != nil {
		return Collection{}, err
	}

	var generalOptions bson.D
	var validatorOptions bson.D
	var viewOn string
	var hasViewOn bool
	var pipelineVal bson.RawValue
	var hasPipeline bool
	for _, field := range orderedOptions {
		switch field.Key {
		case "storageEngine":
			continue
		case "validator", "validationLevel", "validationAction":
			validatorOptions = append(validatorOptions, field)
		case "viewOn":
			rawVal, ok := field.Value.(bson.RawValue)
			if !ok {
				return Collection{}, errors.New("MongoDB Evidence viewOn must be a string")
			}
			v, ok := rawVal.StringValueOK()
			if !ok || v == "" {
				return Collection{}, errors.New("MongoDB Evidence viewOn must be a non-empty string")
			}
			viewOn = v
			hasViewOn = true
		case "pipeline":
			rawVal, ok := field.Value.(bson.RawValue)
			if !ok || rawVal.Type != bson.TypeArray {
				return Collection{}, errors.New("MongoDB Evidence view pipeline must be an array")
			}
			pipelineVal = rawVal
			hasPipeline = true
		default:
			generalOptions = append(generalOptions, field)
		}
	}

	var view *ViewDefinition
	var validatorJSON json.RawMessage
	if collection.Kind == "view" {
		if len(validatorOptions) > 0 || !hasViewOn {
			return Collection{}, errors.New("MongoDB Evidence view definition is invalid")
		}
		var pipelineAny any = bson.A{}
		if hasPipeline {
			arr := pipelineVal.Array()
			if err := validatePipelineArray(arr); err != nil {
				return Collection{}, err
			}
			pipelineAny = arr
		}
		pipelineJSON, err := marshalExtJSONArray(pipelineAny, marshalCatalogDoc)
		if err != nil {
			return Collection{}, err
		}
		view = &ViewDefinition{ViewOn: viewOn, Pipeline: pipelineJSON}
	} else {
		if hasViewOn || hasPipeline {
			return Collection{}, errors.New("MongoDB Evidence non-view cannot carry view options")
		}
		if len(validatorOptions) > 0 {
			validatorJSON, err = marshalCatalogDoc(validatorOptions)
			if err != nil {
				return Collection{}, err
			}
		}
	}

	optionsJSON, err := marshalCatalogDoc(generalOptions)
	if err != nil {
		return Collection{}, err
	}
	encodedIndexes, err := encodeIndexes(collection.Indexes)
	if err != nil {
		return Collection{}, err
	}
	indexesJSON := make([]json.RawMessage, 0, len(encodedIndexes))
	for _, entry := range encodedIndexes {
		doc, ok := entry.(bson.D)
		if !ok {
			return Collection{}, errors.New("MongoDB Evidence index record is invalid")
		}
		encoded, err := marshalCatalogDoc(doc)
		if err != nil {
			return Collection{}, err
		}
		indexesJSON = append(indexesJSON, encoded)
	}
	return Collection{
		Name:      collection.Name,
		Kind:      collection.Kind,
		Options:   optionsJSON,
		Validator: validatorJSON,
		View:      view,
		Indexes:   indexesJSON,
	}, nil
}

// ValidCollectionName reports whether name is an admissible logical MongoDB
// collection or view name for Evidence identity and storage.
func ValidCollectionName(name string) bool {
	return extjson.ValidCollectionName(name)
}

// CanonicalizeOptionsJSON parses and re-encodes a MongoDB collection options
// document as strict Canonical Extended JSON with sorted top-level keys and
// preserved nested BSON types and order.
func CanonicalizeOptionsJSON(raw json.RawMessage) (json.RawMessage, error) {
	return extjson.CanonicalizeOptionsJSON(raw)
}

// CanonicalizeValidatorJSON parses and re-encodes a MongoDB validator object
// (validator, validationLevel, validationAction) as strict Canonical Extended JSON.
func CanonicalizeValidatorJSON(raw json.RawMessage) (json.RawMessage, error) {
	return extjson.CanonicalizeValidatorJSON(raw)
}

// CanonicalizePipelineJSON parses and re-encodes a MongoDB view pipeline array
// as strict Canonical Extended JSON, preserving stage and expression order.
func CanonicalizePipelineJSON(raw json.RawMessage) (json.RawMessage, error) {
	return extjson.CanonicalizePipelineJSON(raw)
}

// CanonicalizeIndexJSON parses and re-encodes one MongoDB index definition as
// strict Canonical Extended JSON and returns its canonical index name.
func CanonicalizeIndexJSON(raw json.RawMessage) (string, json.RawMessage, error) {
	return extjson.CanonicalizeIndexJSON(raw)
}

func validatePipelineArray(arr bson.RawArray) error {
	return extjson.ValidatePipelineArray(arr)
}

func unmarshalExtJSONDoc(raw json.RawMessage) (bson.Raw, error) {
	return extjson.UnmarshalDoc(raw)
}

func marshalExtJSONDoc(doc bson.D) (json.RawMessage, error) {
	return extjson.MarshalDoc(doc)
}

// A literal document such as {"$numberLong":"42"} encodes exactly like
// int64(42). Check the live catalog before the original BSON is lost.
func marshalCatalogDoc(doc bson.D) (json.RawMessage, error) {
	if doc == nil {
		doc = bson.D{}
	}
	encoded, err := marshalExtJSONDoc(doc)
	if err != nil {
		return nil, err
	}
	original, err := bson.Marshal(doc)
	if err != nil {
		return nil, err
	}
	decoded, err := unmarshalExtJSONDoc(encoded)
	if err != nil || !sameBSONTypes(original, decoded) {
		return nil, errors.New("MongoDB Evidence cannot preserve BSON types in Canonical Extended JSON")
	}
	return encoded, nil
}

func sameBSONTypes(a, b bson.Raw) bool {
	if bytes.Equal(a, b) {
		return true
	}
	// Scalar encodings (notably NaN payloads) can normalize without a type change.
	left, err := a.Elements()
	if err != nil {
		return false
	}
	right, err := b.Elements()
	if err != nil || len(left) != len(right) {
		return false
	}
	for i, field := range left {
		x, y := field.Value(), right[i].Value()
		if field.Key() != right[i].Key() || x.Type != y.Type {
			return false
		}
		switch x.Type {
		case bson.TypeEmbeddedDocument, bson.TypeArray:
			if !sameBSONTypes(x.Value, y.Value) {
				return false
			}
		case bson.TypeCodeWithScope:
			_, xs, xok := x.CodeWithScopeOK()
			_, ys, yok := y.CodeWithScopeOK()
			if !xok || !yok || !sameBSONTypes(xs, ys) {
				return false
			}
		}
	}
	return true
}

func marshalExtJSONArray(arr any, encode func(bson.D) (json.RawMessage, error)) (json.RawMessage, error) {
	return extjson.MarshalArray(arr, encode)
}

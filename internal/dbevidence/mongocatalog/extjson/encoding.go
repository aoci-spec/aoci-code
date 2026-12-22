// Package extjson provides pure Canonical Extended JSON validation and
// canonicalization for MongoDB Collection Evidence without importing the
// online MongoDB client driver stack.
package extjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ValidCollectionName reports whether name is an admissible logical MongoDB
// collection or view name for Evidence identity and storage.
func ValidCollectionName(name string) bool {
	return name != "" && name != "." && name != ".." && utf8.ValidString(name) &&
		strings.TrimSpace(name) == name && strings.IndexFunc(name, unicode.IsControl) < 0 &&
		!strings.HasPrefix(name, "system.")
}

// OrderedDocument sorts independent fields at this level only. A RawValue is
// emitted with its original bytes, preserving BSON types and nested order.
func OrderedDocument(document bson.Raw) (bson.D, error) {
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

// CanonicalizeOptionsJSON parses and re-encodes a MongoDB collection options
// document as strict Canonical Extended JSON with sorted top-level keys and
// preserved nested BSON types and order.
func CanonicalizeOptionsJSON(raw json.RawMessage) (json.RawMessage, error) {
	doc, err := UnmarshalDoc(raw)
	if err != nil {
		return nil, err
	}
	fields, err := OrderedDocument(doc)
	if err != nil {
		return nil, err
	}
	for _, field := range fields {
		switch field.Key {
		case "storageEngine", "validator", "validationLevel", "validationAction", "viewOn", "pipeline":
			return nil, errors.New("MongoDB Evidence options contains disallowed field " + field.Key)
		}
	}
	return MarshalDoc(fields)
}

// CanonicalizeValidatorJSON parses and re-encodes a MongoDB validator object
// (validator, validationLevel, validationAction) as strict Canonical Extended JSON.
func CanonicalizeValidatorJSON(raw json.RawMessage) (json.RawMessage, error) {
	doc, err := UnmarshalDoc(raw)
	if err != nil {
		return nil, err
	}
	fields, err := OrderedDocument(doc)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, errors.New("MongoDB Evidence validator must be omitted when empty")
	}
	for _, field := range fields {
		switch field.Key {
		case "validator", "validationLevel", "validationAction":
		default:
			return nil, errors.New("MongoDB Evidence validator contains unexpected field " + field.Key)
		}
	}
	return MarshalDoc(fields)
}

// CanonicalizePipelineJSON parses and re-encodes a MongoDB view pipeline array
// as strict Canonical Extended JSON, preserving stage and expression order.
func CanonicalizePipelineJSON(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '[' || trimmed[len(trimmed)-1] != ']' {
		return nil, errors.New("MongoDB Evidence view pipeline must be a JSON array")
	}
	wrapped := make([]byte, 0, len(trimmed)+6)
	wrapped = append(wrapped, `{"p":`...)
	wrapped = append(wrapped, trimmed...)
	wrapped = append(wrapped, '}')
	var doc bson.Raw
	if err := bson.UnmarshalExtJSON(wrapped, true, &doc); err != nil {
		return nil, errors.New("MongoDB Evidence view pipeline is not valid Canonical Extended JSON")
	}
	if err := doc.Validate(); err != nil {
		return nil, errors.New("MongoDB Evidence view pipeline contains invalid BSON")
	}
	arr, ok := doc.Lookup("p").ArrayOK()
	if !ok {
		return nil, errors.New("MongoDB Evidence view pipeline must decode to a BSON array")
	}
	if err := ValidatePipelineArray(arr); err != nil {
		return nil, err
	}
	return MarshalArray(arr, MarshalDoc)
}

// CanonicalizeIndexJSON parses and re-encodes one MongoDB index definition as
// strict Canonical Extended JSON and returns its canonical index name.
func CanonicalizeIndexJSON(raw json.RawMessage) (string, json.RawMessage, error) {
	doc, err := UnmarshalDoc(raw)
	if err != nil {
		return "", nil, err
	}
	name, ok := doc.Lookup("name").StringValueOK()
	if !ok || name == "" {
		return "", nil, errors.New("MongoDB Evidence index has no name")
	}
	if _, ok := doc.Lookup("key").DocumentOK(); !ok {
		return "", nil, errors.New("MongoDB Evidence index has no key document")
	}
	if doc.Lookup("buildUUID").Type != 0 {
		return "", nil, errors.New("MongoDB Evidence cannot encode an unfinished index build")
	}
	fields, err := OrderedDocument(doc)
	if err != nil {
		return "", nil, err
	}
	for _, field := range fields {
		if field.Key == "ns" || field.Key == "storageEngine" {
			return "", nil, errors.New("MongoDB Evidence index contains disallowed field " + field.Key)
		}
	}
	encoded, err := MarshalDoc(fields)
	if err != nil {
		return "", nil, err
	}
	return name, encoded, nil
}

// ValidatePipelineArray checks that every pipeline stage is a valid BSON document.
func ValidatePipelineArray(arr bson.RawArray) error {
	if err := arr.Validate(); err != nil {
		return errors.New("MongoDB Evidence view pipeline contains invalid BSON")
	}
	values, err := arr.Values()
	if err != nil {
		return errors.New("MongoDB Evidence view pipeline stages are unreadable")
	}
	for _, value := range values {
		stage, ok := value.DocumentOK()
		if !ok {
			return errors.New("MongoDB Evidence view pipeline stage must be a document")
		}
		if err := stage.Validate(); err != nil {
			return errors.New("MongoDB Evidence view pipeline stage contains invalid BSON")
		}
	}
	return nil
}

// UnmarshalDoc decodes a Canonical Extended JSON object into validated bson.Raw.
func UnmarshalDoc(raw json.RawMessage) (bson.Raw, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return nil, errors.New("MongoDB Evidence expects a JSON object")
	}
	var doc bson.Raw
	if err := bson.UnmarshalExtJSON(trimmed, true, &doc); err != nil {
		return nil, errors.New("MongoDB Evidence is not valid Canonical Extended JSON")
	}
	if err := doc.Validate(); err != nil {
		return nil, errors.New("MongoDB Evidence contains invalid BSON")
	}
	return doc, nil
}

// MarshalDoc encodes a bson.D as strict Canonical Extended JSON.
func MarshalDoc(doc bson.D) (json.RawMessage, error) {
	if doc == nil {
		doc = bson.D{}
	}
	encoded, err := bson.MarshalExtJSON(doc, true, false)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

// MarshalArray encodes a BSON array using the supplied document encoder.
func MarshalArray(arr any, encode func(bson.D) (json.RawMessage, error)) (json.RawMessage, error) {
	if rawArr, ok := arr.(bson.RawArray); ok {
		arr = bson.RawValue{Type: bson.TypeArray, Value: rawArr}
	}
	encoded, err := encode(bson.D{{Key: "p", Value: arr}})
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(encoded, []byte(`{"p":`)) || !bytes.HasSuffix(encoded, []byte("}")) {
		return nil, errors.New("unexpected Extended JSON array wrapper")
	}
	return json.RawMessage(encoded[5 : len(encoded)-1]), nil
}

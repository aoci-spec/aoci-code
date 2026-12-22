package dbevidence

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"

	"github.com/aoci-spec/aoci-code/internal/dbevidence/mongocatalog"
)

// CanonicalCollection validates and canonicalizes one MongoDB CollectionEvidence
// document, returning its deterministic JSON bytes, SHA-256 digest, and four
// component hashes (options, validator, indexes, view).
func CanonicalCollection(collection CollectionEvidence) (CollectionEvidence, []byte, string, ComponentHashes, error) {
	if !allStringsUTF8(reflect.ValueOf(collection)) {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("collection evidence contains invalid UTF-8")
	}
	if collection.Version == "" {
		collection.Version = CollectionEvidenceVersion
	}
	if collection.Version != CollectionEvidenceVersion {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("unsupported collection evidence version %q", collection.Version)
	}
	if collection.Engine != EngineMongoDB {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("unsupported collection evidence engine %q", collection.Engine)
	}
	if collection.Database == "" || collection.Namespace != collection.Database {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("collection namespace must equal database")
	}
	if !mongocatalog.ValidCollectionName(collection.Name) {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("collection name %q is invalid", collection.Name)
	}
	wantRef, err := CanonicalObjectRef(collection.SourceID, collection.Namespace, collection.Name)
	if err != nil {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, err
	}
	if collection.ObjectRef == "" {
		collection.ObjectRef = wantRef
	}
	if collection.ObjectRef != wantRef {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("object_ref %q does not match canonical identity %q", collection.ObjectRef, wantRef)
	}

	switch collection.Kind {
	case "collection", "timeseries":
		if collection.View != nil {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("non-view collection %s cannot carry view definition", collection.ObjectRef)
		}
	case "view":
		if collection.View == nil {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("view %s requires view definition", collection.ObjectRef)
		}
		if len(collection.Validator) > 0 {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("view %s cannot carry validator", collection.ObjectRef)
		}
		if len(collection.Indexes) > 0 {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("view %s cannot carry indexes", collection.ObjectRef)
		}
	default:
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("unsupported collection kind %q", collection.Kind)
	}

	canonOpts, err := mongocatalog.CanonicalizeOptionsJSON(collection.Options)
	if err != nil {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("collection %s options: %w", collection.ObjectRef, err)
	}
	collection.Options = canonOpts

	if len(collection.Validator) > 0 {
		canonValidator, err := mongocatalog.CanonicalizeValidatorJSON(collection.Validator)
		if err != nil {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("collection %s validator: %w", collection.ObjectRef, err)
		}
		collection.Validator = canonValidator
	} else {
		collection.Validator = nil
	}

	if collection.View != nil {
		if !mongocatalog.ValidCollectionName(collection.View.ViewOn) {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("view %s has invalid view_on %q", collection.ObjectRef, collection.View.ViewOn)
		}
		canonPipeline, err := mongocatalog.CanonicalizePipelineJSON(collection.View.Pipeline)
		if err != nil {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("view %s pipeline: %w", collection.ObjectRef, err)
		}
		collection.View = &CollectionView{ViewOn: collection.View.ViewOn, Pipeline: canonPipeline}
	}

	type namedIndex struct {
		name string
		raw  json.RawMessage
	}
	namedIndexes := make([]namedIndex, 0, len(collection.Indexes))
	for _, rawIdx := range collection.Indexes {
		name, canonIdx, err := mongocatalog.CanonicalizeIndexJSON(rawIdx)
		if err != nil {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("collection %s index: %w", collection.ObjectRef, err)
		}
		namedIndexes = append(namedIndexes, namedIndex{name: name, raw: canonIdx})
	}
	sort.Slice(namedIndexes, func(i, j int) bool { return namedIndexes[i].name < namedIndexes[j].name })
	for i := 1; i < len(namedIndexes); i++ {
		if namedIndexes[i-1].name == namedIndexes[i].name {
			return CollectionEvidence{}, nil, "", ComponentHashes{}, fmt.Errorf("collection %s has duplicate index name %q", collection.ObjectRef, namedIndexes[i].name)
		}
	}
	collection.Indexes = make([]json.RawMessage, len(namedIndexes))
	for i, item := range namedIndexes {
		collection.Indexes[i] = item.raw
	}

	data, err := marshalCanonical(collection)
	if err != nil {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, err
	}
	hashes, err := collectionComponentHashes(collection)
	if err != nil {
		return CollectionEvidence{}, nil, "", ComponentHashes{}, err
	}
	return collection, data, sha256Hex(data), hashes, nil
}

func collectionComponentHashes(collection CollectionEvidence) (ComponentHashes, error) {
	optionsData, err := marshalCanonical(collection.Options)
	if err != nil {
		return ComponentHashes{}, err
	}
	var validatorValue any
	if len(collection.Validator) > 0 {
		validatorValue = collection.Validator
	}
	validatorData, err := marshalCanonical(validatorValue)
	if err != nil {
		return ComponentHashes{}, err
	}
	indexesData, err := marshalCanonical(collection.Indexes)
	if err != nil {
		return ComponentHashes{}, err
	}
	viewData, err := marshalCanonical(collection.View)
	if err != nil {
		return ComponentHashes{}, err
	}
	return ComponentHashes{
		Options:   sha256Hex(optionsData),
		Validator: sha256Hex(validatorData),
		Indexes:   sha256Hex(indexesData),
		View:      sha256Hex(viewData),
	}, nil
}

// BuildCollectionSnapshot builds a canonical Snapshot and content-addressed
// per-collection Evidence JSON map for one MongoDB source.
func BuildCollectionSnapshot(manifest SourceManifest, collections []CollectionEvidence) (Snapshot, map[string][]byte, error) {
	manifest.Namespaces = sortedCopy(manifest.Namespaces)
	records := make([]SnapshotTable, 0, len(collections))
	files := make(map[string][]byte, len(collections))
	seen := map[string]struct{}{}
	for _, collection := range collections {
		canonical, data, digest, components, err := CanonicalCollection(collection)
		if err != nil {
			return Snapshot{}, nil, err
		}
		if canonical.SourceID != manifest.SourceID || canonical.Engine != manifest.Engine || canonical.Database != manifest.Database {
			return Snapshot{}, nil, fmt.Errorf("collection %s does not belong to source manifest", canonical.ObjectRef)
		}
		if _, exists := seen[canonical.ObjectRef]; exists {
			return Snapshot{}, nil, fmt.Errorf("duplicate collection identity %s", canonical.ObjectRef)
		}
		seen[canonical.ObjectRef] = struct{}{}
		ref := manifest.SourceID + "/collections/" + digest + ".json"
		records = append(records, SnapshotTable{ObjectRef: canonical.ObjectRef, TableEvidenceSHA256: digest, ComponentHashes: components, EvidenceRef: ref})
		files[canonical.ObjectRef] = data
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ObjectRef < records[j].ObjectRef })
	state := "present"
	if len(records) == 0 {
		state = "present_empty"
	}
	snapshot := Snapshot{
		Version: SnapshotVersion, EvidenceVersion: CollectionEvidenceVersion, SourceID: manifest.SourceID,
		Engine: manifest.Engine, Database: manifest.Database, Namespaces: manifest.Namespaces,
		IncludeNamespaces: sortedCopy(manifest.IncludeNamespaces), ExcludeNamespaces: sortedCopy(manifest.ExcludeNamespaces),
		IncludeTables: sortedCopy(manifest.IncludeTables), ExcludeTables: sortedCopy(manifest.ExcludeTables),
		CaseSemantics: manifest.CaseSemantics, State: state, Tables: records, BusinessDataRead: false,
	}
	identityBytes, err := snapshotIdentityBytes(snapshot)
	if err != nil {
		return Snapshot{}, nil, err
	}
	snapshot.SourceSnapshotSHA256 = sha256Hex(identityBytes)
	return snapshot, files, nil
}

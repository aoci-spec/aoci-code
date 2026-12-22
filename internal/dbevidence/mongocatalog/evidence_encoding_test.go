package mongocatalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

var fixtureVersions = []string{"7.0.48", "8.0.38"}

type evidenceFixture struct {
	ServerVersion string        `bson:"serverVersion"`
	Collections   []observation `bson:"collections"`
	TTLIndexAfter bson.Raw      `bson:"ttlIndexAfter"`
}

func readEvidenceFixture(t *testing.T, version string) evidenceFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/catalog-" + version + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture evidenceFixture
	if err := bson.UnmarshalExtJSON(data, true, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.ServerVersion != version || len(fixture.Collections) != 4 {
		t.Fatalf("unexpected catalog fixture: MongoDB %s, %d collections", fixture.ServerVersion, len(fixture.Collections))
	}
	return fixture
}

func TestEncodeEvidenceMongoDBGolden(t *testing.T) {
	data, err := os.ReadFile("testdata/catalog.golden.hex")
	if err != nil {
		t.Fatal(err)
	}
	want, err := hex.DecodeString(strings.Join(strings.Fields(string(data)), ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range fixtureVersions {
		t.Run(version, func(t *testing.T) {
			fixture := readEvidenceFixture(t, version)
			got := evidenceBytes(t, fixture.Collections)
			if !bytes.Equal(got, want) {
				t.Fatalf("canonical BSON differs from the golden bytes; SHA-256 %x", sha256.Sum256(got))
			}
			t.Logf("catalog SHA-256 %x", sha256.Sum256(got))
		})
	}
}

func TestEncodeEvidenceMongoDBFingerprintChanges(t *testing.T) {
	for _, version := range fixtureVersions {
		t.Run(version, func(t *testing.T) {
			fixture := readEvidenceFixture(t, version)
			baseline := sha256.Sum256(evidenceBytes(t, fixture.Collections))
			cases := []struct {
				name   string
				change func(*testing.T, []observation)
				differ bool
			}{
				{
					name: "reordered catalog lists and option fields",
					change: func(t *testing.T, catalog []observation) {
						slices.Reverse(catalog)
						order := evidenceCollection(t, catalog, "orders")
						slices.Reverse(order.Indexes)
						index := evidenceIndex(t, order, "tenant_created")
						*index = evidenceBSON(t, reverseFields(t, *index))
						view := evidenceCollection(t, catalog, "orders_view")
						view.Metadata = replaceField(t, view.Metadata,
							reverseFields(t, view.Metadata.Lookup("options").Document()), "options")
					},
				},
				{
					name: "collection and backing bucket UUIDs",
					change: func(t *testing.T, catalog []observation) {
						uuid := bson.Binary{Subtype: 4, Data: bytes.Repeat([]byte{0xff}, 16)}
						order := evidenceCollection(t, catalog, "orders")
						order.Metadata = replaceField(t, order.Metadata, uuid, "info", "uuid")
						metrics := evidenceCollection(t, catalog, "metrics")
						typ, data, err := bson.MarshalValue(uuid)
						if err != nil {
							t.Fatal(err)
						}
						metrics.bucketUUID = bson.RawValue{Type: typ, Value: data}
					},
				},
				{
					name: "index namespace bookkeeping",
					change: func(t *testing.T, catalog []observation) {
						index := evidenceIndex(t, evidenceCollection(t, catalog, "orders"), "tenant_created")
						*index = replaceField(t, *index, "other_database.orders", "ns")
					},
				},
				{
					name: "physical storage engine options",
					change: func(t *testing.T, catalog []observation) {
						order := evidenceCollection(t, catalog, "orders")
						storage := bson.D{{Key: "wiredTiger", Value: bson.D{{Key: "configString", Value: "block_compressor=zstd"}}}}
						order.Metadata = replaceField(t, order.Metadata, storage, "options", "storageEngine")
						index := evidenceIndex(t, order, "tenant_created")
						*index = replaceField(t, *index, storage, "storageEngine")
					},
				},
				{
					name: "compound index key order",
					change: func(t *testing.T, catalog []observation) {
						index := evidenceIndex(t, evidenceCollection(t, catalog, "orders"), "tenant_created")
						*index = replaceField(t, *index, reverseFields(t, index.Lookup("key").Document()), "key")
					},
					differ: true,
				},
				{
					name: "index collation strength",
					change: func(t *testing.T, catalog []observation) {
						index := evidenceIndex(t, evidenceCollection(t, catalog, "orders"), "tenant_created")
						*index = replaceField(t, *index, int32(3), "collation", "strength")
					},
					differ: true,
				},
				{
					name: "validator Int64 becomes Int32",
					change: func(t *testing.T, catalog []observation) {
						order := evidenceCollection(t, catalog, "orders")
						order.Metadata = replaceField(t, order.Metadata, int32(1),
							"options", "validator", "$jsonSchema", "properties", "quantity", "minimum")
					},
					differ: true,
				},
				{
					name: "validator Decimal128 threshold",
					change: func(t *testing.T, catalog []observation) {
						decimal, err := bson.ParseDecimal128("19.9901")
						if err != nil {
							t.Fatal(err)
						}
						order := evidenceCollection(t, catalog, "orders")
						order.Metadata = replaceField(t, order.Metadata, decimal,
							"options", "validator", "$jsonSchema", "properties", "amount", "maximum")
					},
					differ: true,
				},
				{
					name: "view pipeline order",
					change: func(t *testing.T, catalog []observation) {
						view := evidenceCollection(t, catalog, "orders_view")
						stages, err := view.Metadata.Lookup("options", "pipeline").Array().Values()
						if err != nil || len(stages) != 2 {
							t.Fatal("fixture must have a two-stage pipeline")
						}
						view.Metadata = replaceField(t, view.Metadata, bson.A{stages[1], stages[0]}, "options", "pipeline")
					},
					differ: true,
				},
			}
			for _, test := range cases {
				t.Run(test.name, func(t *testing.T) {
					catalog := cloneEvidenceCatalog(fixture.Collections)
					test.change(t, catalog)
					digest := sha256.Sum256(evidenceBytes(t, catalog))
					if (digest != baseline) != test.differ {
						t.Fatalf("SHA-256 changed=%t, want %t", digest != baseline, test.differ)
					}
				})
			}
			t.Run("real TTL change affects only its collection", func(t *testing.T) {
				catalog := cloneEvidenceCatalog(fixture.Collections)
				index := evidenceIndex(t, evidenceCollection(t, catalog, "events"), "expiration")
				if (*index).Lookup("expireAfterSeconds").Int32() != 3600 ||
					fixture.TTLIndexAfter.Lookup("expireAfterSeconds").Int32() != 7200 {
					t.Fatal("fixture must contain the before and after index TTL")
				}
				*index = fixture.TTLIndexAfter
				after := sha256.Sum256(evidenceBytes(t, catalog))
				if after == baseline {
					t.Fatal("the TTL change did not affect the catalog fingerprint")
				}
				t.Logf("after TTL change SHA-256 %x", after)
				for i, collection := range catalog {
					unchanged := bytes.Equal(evidenceBytes(t, catalog[i:i+1]), evidenceBytes(t, fixture.Collections[i:i+1]))
					if unchanged != (collection.Name != "events") {
						t.Fatalf("unexpected encoded change for %s", collection.Name)
					}
				}
			})
		})
	}
}

func TestEncodeEvidenceRejectsAmbiguousMetadata(t *testing.T) {
	fixture := readEvidenceFixture(t, fixtureVersions[0])
	order := *evidenceCollection(t, fixture.Collections, "orders")
	t.Run("duplicate names", func(t *testing.T) {
		if encoded, err := encodeEvidence([]observation{order, order}); err == nil || encoded != nil {
			t.Fatal("duplicate collection names were encoded")
		}
		duplicateIndex := order
		duplicateIndex.Indexes = append(slices.Clone(order.Indexes), order.Indexes[0])
		if encoded, err := encodeEvidence([]observation{duplicateIndex}); err == nil || encoded != nil {
			t.Fatal("duplicate index names were encoded")
		}
	})
	t.Run("missing options", func(t *testing.T) {
		incomplete := order
		incomplete.Metadata = evidenceBSON(t, bson.D{{Key: "name", Value: order.Name}, {Key: "type", Value: order.Kind}})
		if encoded, err := encodeEvidence([]observation{incomplete}); err == nil || encoded != nil {
			t.Fatal("name-only catalog metadata was encoded")
		}
	})
	t.Run("duplicate option", func(t *testing.T) {
		duplicate := order
		duplicate.Metadata = replaceField(t, order.Metadata, bson.D{
			{Key: "capped", Value: true}, {Key: "capped", Value: false},
		}, "options")
		if encoded, err := encodeEvidence([]observation{duplicate}); err == nil || encoded != nil {
			t.Fatal("duplicate BSON option names were encoded")
		}
	})
	t.Run("duplicate metadata field", func(t *testing.T) {
		duplicate := order
		fields := reverseFields(t, order.Metadata)
		fields = append(fields, bson.E{Key: "options", Value: bson.D{}})
		duplicate.Metadata = evidenceBSON(t, fields)
		if encoded, err := encodeEvidence([]observation{duplicate}); err == nil || encoded != nil {
			t.Fatal("duplicate metadata fields were encoded")
		}
	})
}

func evidenceBytes(t *testing.T, catalog []observation) bson.Raw {
	t.Helper()
	data, err := encodeEvidence(catalog)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func cloneEvidenceCatalog(catalog []observation) []observation {
	result := slices.Clone(catalog)
	for i := range result {
		result[i].Indexes = slices.Clone(result[i].Indexes)
	}
	return result
}

func evidenceCollection(t *testing.T, catalog []observation, name string) *observation {
	t.Helper()
	for i := range catalog {
		if catalog[i].Name == name {
			return &catalog[i]
		}
	}
	t.Fatalf("fixture collection %q not found", name)
	return nil
}

func evidenceIndex(t *testing.T, collection *observation, name string) *bson.Raw {
	t.Helper()
	for i := range collection.Indexes {
		if collection.Indexes[i].Lookup("name").StringValue() == name {
			return &collection.Indexes[i]
		}
	}
	t.Fatalf("fixture index %q not found", name)
	return nil
}

func reverseFields(t *testing.T, document bson.Raw) bson.D {
	t.Helper()
	elements, err := document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	fields := make(bson.D, 0, len(elements))
	for i := len(elements) - 1; i >= 0; i-- {
		fields = append(fields, bson.E{Key: elements[i].Key(), Value: elements[i].Value()})
	}
	return fields
}

func replaceField(t *testing.T, document bson.Raw, value any, path ...string) bson.Raw {
	t.Helper()
	elements, err := document.Elements()
	if err != nil {
		t.Fatal(err)
	}
	fields := make(bson.D, 0, len(elements)+1)
	found := false
	for _, element := range elements {
		var field any = element.Value()
		if element.Key() == path[0] {
			found = true
			field = value
			if len(path) > 1 {
				field = replaceField(t, element.Value().Document(), value, path[1:]...)
			}
		}
		fields = append(fields, bson.E{Key: element.Key(), Value: field})
	}
	if !found {
		if len(path) > 1 {
			t.Fatalf("fixture BSON path %v not found", path)
		}
		fields = append(fields, bson.E{Key: path[0], Value: value})
	}
	return evidenceBSON(t, fields)
}

func evidenceBSON(t *testing.T, document bson.D) bson.Raw {
	t.Helper()
	data, err := bson.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCollectionIdentity(t *testing.T) {
	item := func(name string) observation {
		return observation{Name: name, Kind: "collection", Metadata: evidenceBSON(t, bson.D{
			{Key: "name", Value: name}, {Key: "type", Value: "collection"}, {Key: "options", Value: bson.D{}},
		})}
	}
	for _, name := range []string{"", "system.users", ".", "..", " orders", "orders ", "a\nb"} {
		if data, err := encodeEvidence([]observation{item(name)}); err == nil || data != nil {
			t.Fatalf("accepted %q", name)
		}
	}
	// The escaped slash sorts before a hyphen, unlike the raw slash.
	raw := evidenceBytes(t, []observation{item("a-b"), item("a/b")})
	if raw.Lookup("collections", "0", "name").StringValue() != "a/b" {
		t.Fatal("expected canonical path order")
	}
}

func TestProjectCollectionsRejectsAmbiguousExtendedJSON(t *testing.T) {
	for _, name := range []string{"orders", "orders_view"} {
		t.Run(name, func(t *testing.T) {
			catalog := readEvidenceFixture(t, fixtureVersions[0]).Collections
			item := evidenceCollection(t, catalog, name)
			project := func(value any) ([]Collection, error) {
				literal := bson.D{{Key: "$literal", Value: value}}
				if item.Kind == "view" {
					stage := bson.D{{Key: "$project", Value: bson.D{{Key: "price", Value: literal}}}}
					item.Metadata = replaceField(t, item.Metadata, bson.A{stage}, "options", "pipeline")
				} else {
					eq := bson.D{{Key: "$eq", Value: bson.A{"$price", literal}}}
					item.Metadata = replaceField(t, item.Metadata, bson.D{{Key: "$expr", Value: eq}}, "options", "validator")
				}
				return projectCollections(catalog)
			}
			// Canonical Extended JSON normalizes NaN payload bits without changing type.
			if _, err := project(math.Float64frombits(0x7ff8000000000000)); err != nil {
				t.Fatal(err)
			}
			if _, err := project(int64(42)); err != nil {
				t.Fatal(err)
			}
			// This literal document has the same Extended JSON as the int64 above.
			got, err := project(bson.D{{Key: "$numberLong", Value: "42"}})
			if e, ok := err.(*Error); !ok || e.Code != "unsupported_catalog_feature" || e.Object != name || got != nil {
				t.Fatalf("ambiguous literal returned %d collections and error %+v", len(got), err)
			}
		})
	}
}

func TestProjectCollectionsMatches70And80AndRoundTrips(t *testing.T) {
	first, err := projectCollections(readEvidenceFixture(t, fixtureVersions[0]).Collections)
	if err != nil {
		t.Fatal(err)
	}
	second, err := projectCollections(readEvidenceFixture(t, fixtureVersions[1]).Collections)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("unexpected projected counts: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if first[i].Name != second[i].Name || first[i].Kind != second[i].Kind ||
			!bytes.Equal(first[i].Options, second[i].Options) ||
			!bytes.Equal(first[i].Validator, second[i].Validator) ||
			(first[i].View == nil) != (second[i].View == nil) ||
			len(first[i].Indexes) != len(second[i].Indexes) {
			t.Fatalf("projected collection %s differs across MongoDB 7.0 and 8.0", first[i].Name)
		}
		if first[i].View != nil && (first[i].View.ViewOn != second[i].View.ViewOn || !bytes.Equal(first[i].View.Pipeline, second[i].View.Pipeline)) {
			t.Fatalf("projected view %s differs across MongoDB 7.0 and 8.0", first[i].Name)
		}
		canonOpts, err := CanonicalizeOptionsJSON(first[i].Options)
		if err != nil || !bytes.Equal(canonOpts, first[i].Options) {
			t.Fatalf("options round-trip mismatch for %s: %v", first[i].Name, err)
		}
		if len(first[i].Validator) > 0 {
			canonVal, err := CanonicalizeValidatorJSON(first[i].Validator)
			if err != nil || !bytes.Equal(canonVal, first[i].Validator) {
				t.Fatalf("validator round-trip mismatch for %s: %v", first[i].Name, err)
			}
			if !bytes.Contains(canonVal, []byte(`"$numberLong":"1"`)) || !bytes.Contains(canonVal, []byte(`"$numberDecimal":"19.9900"`)) {
				t.Fatalf("validator lost BSON scalar types: %s", canonVal)
			}
		}
		if first[i].View != nil {
			canonPipe, err := CanonicalizePipelineJSON(first[i].View.Pipeline)
			if err != nil || !bytes.Equal(canonPipe, first[i].View.Pipeline) {
				t.Fatalf("pipeline round-trip mismatch for %s: %v", first[i].Name, err)
			}
		}
		for idxPos, rawIdx := range first[i].Indexes {
			if !bytes.Equal(rawIdx, second[i].Indexes[idxPos]) {
				t.Fatalf("index %d differs for %s", idxPos, first[i].Name)
			}
			name, canonIdx, err := CanonicalizeIndexJSON(rawIdx)
			if err != nil || name == "" || !bytes.Equal(canonIdx, rawIdx) {
				t.Fatalf("index round-trip mismatch for %s[%d]: %v", first[i].Name, idxPos, err)
			}
		}
	}
	// Verify view vs collection separation and rejection of disallowed keys.
	if first[3].Kind != "view" || first[3].View == nil || first[3].View.ViewOn != "orders" || len(first[3].Indexes) != 0 {
		t.Fatalf("unexpected view projection: %+v", first[3])
	}
	if _, err := CanonicalizeOptionsJSON([]byte(`{"validator":{}}`)); err == nil {
		t.Fatal("accepted validator inside general options")
	}
	if _, err := CanonicalizeValidatorJSON([]byte(`{}`)); err == nil {
		t.Fatal("accepted empty validator object")
	}
	if _, err := CanonicalizeValidatorJSON([]byte(`{"capped":true}`)); err == nil {
		t.Fatal("accepted non-validator key in validator object")
	}
	if _, _, err := CanonicalizeIndexJSON([]byte(`{"name":"x","key":{"a":{"$numberInt":"1"}},"ns":"db.x"}`)); err == nil {
		t.Fatal("accepted disallowed ns field in index")
	}
}

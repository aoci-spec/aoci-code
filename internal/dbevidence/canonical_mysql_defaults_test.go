package dbevidence

import (
	"os"
	"reflect"
	"testing"
)

func TestCanonicalMySQLDefaultValuesPreserveCatalogBytes(t *testing.T) {
	for _, value := range []string{"  active  ", "\t", "first\r\nsecond", "", "active", "CURRENT_TIMESTAMP"} {
		t.Run(value, func(t *testing.T) {
			table := fixtureTable("users")
			table.Engine = EngineMySQL
			table.Columns[0].DefaultExpression = &value
			canonical, data, digest, components, err := CanonicalTable(table)
			if err != nil {
				t.Fatal(err)
			}
			got := canonical.Columns[0].DefaultExpression
			if got == nil {
				t.Fatal("catalog default disappeared during canonicalization")
			}
			if *got != value {
				t.Fatalf("catalog default changed during canonicalization: got %q, want %q", *got, value)
			}
			var decoded TableEvidence
			if err := decodeStrict(data, &decoded); err != nil {
				t.Fatal(err)
			}
			_, again, againDigest, againComponents, err := CanonicalTable(decoded)
			if err != nil || !reflect.DeepEqual(data, again) || digest != againDigest || components != againComponents {
				t.Fatalf("MySQL default evidence is not canonical after reload: %v", err)
			}
		})
	}
}

func TestCanonicalMySQLDefaultKeepsExistingEvidence(t *testing.T) {
	for _, path := range []string{"testdata/real/mysql_accounts.json", "testdata/real/mysql57_accounts.json"} {
		t.Run(path, func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var table TableEvidence
			if err := decodeStrict(data, &table); err != nil {
				t.Fatal(err)
			}
			_, again, digest, _, err := CanonicalTable(table)
			if err != nil || !reflect.DeepEqual(data, again) || digest != sha256Hex(data) {
				t.Fatalf("existing MySQL evidence bytes changed: %v", err)
			}
		})
	}
}

func TestCanonicalSQLiteDefaultStillNormalizesSQLLayout(t *testing.T) {
	table := fixtureTable("users")
	table.Engine = EngineSQLite
	value := "  1\r\n+ 2  "
	table.Columns[0].DefaultExpression = &value
	canonical, _, _, _, err := CanonicalTable(table)
	if err != nil {
		t.Fatal(err)
	}
	if got := canonical.Columns[0].DefaultExpression; got == nil || *got != "1\n+ 2" {
		t.Fatalf("SQLite default normalization changed: %+v", canonical.Columns[0])
	}
}

func TestCanonicalMySQLDefaultWhitespaceChangesFingerprint(t *testing.T) {
	for _, pair := range [][2]string{{" active ", "active"}, {"first\r\nsecond", "first\nsecond"}, {"\t", ""}} {
		t.Run(pair[0], func(t *testing.T) {
			var digests [2]string
			var components [2]ComponentHashes
			for i, value := range pair {
				table := fixtureTable("users")
				table.Engine = EngineMySQL
				table.Columns[0].DefaultExpression = &value
				_, _, digest, hashes, err := CanonicalTable(table)
				if err != nil {
					t.Fatal(err)
				}
				digests[i], components[i] = digest, hashes
			}
			if digests[0] == digests[1] || !reflect.DeepEqual(changedComponents(components[0], components[1]), []string{"columns"}) {
				t.Fatalf("distinct MySQL default values collapsed: %q and %q", pair[0], pair[1])
			}
		})
	}
}

func TestCanonicalMySQLExpressionsPreserveLineEndings(t *testing.T) {
	for _, tc := range []struct {
		name      string
		component string
		set       func(*TableEvidence, string)
		get       func(TableEvidence) string
	}{
		{
			name:      "generation_expression",
			component: "columns",
			set: func(table *TableEvidence, value string) {
				table.Columns[2].Generated = "stored"
				table.Columns[2].GenerationExpression = "  " + value + "  "
			},
			get: func(table TableEvidence) string { return table.Columns[2].GenerationExpression },
		},
		{
			name:      "check_expression",
			component: "checks",
			set: func(table *TableEvidence, value string) {
				table.Checks = []CheckConstraint{{Name: "c_expr", Expression: "  " + value + "  "}}
			},
			get: func(table TableEvidence) string { return table.Checks[0].Expression },
		},
		{
			name:      "index_expression",
			component: "indexes",
			set: func(table *TableEvidence, value string) {
				table.Indexes[0].Elements[0] = IndexElement{Position: 1, Expression: stringPointer("  " + value + "  ")}
			},
			get: func(table TableEvidence) string { return *table.Indexes[0].Elements[0].Expression },
		},
		{
			name:      "partition_expression",
			component: "partition",
			set: func(table *TableEvidence, value string) {
				table.Partition = &Partition{
					Partitioned: true, Method: "hash", Expression: "  " + value + "  ",
					Definitions: []PartitionDefinition{{Name: "p0", Ordinal: 1}},
				}
			},
			get: func(table TableEvidence) string { return table.Partition.Expression },
		},
		{
			name:      "partition_description",
			component: "partition",
			set: func(table *TableEvidence, value string) {
				table.Partition = &Partition{
					Partitioned: true, Method: "list columns", Expression: "`name`",
					Definitions: []PartitionDefinition{{Name: "p0", Ordinal: 1, Description: "  " + value + "  "}},
				}
			},
			get: func(table TableEvidence) string { return table.Partition.Definitions[0].Description },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seenDigests := map[string]bool{}
			seenComponents := map[ComponentHashes]bool{}
			for _, newline := range []string{"\n", "\r\n", "\r\r\n"} {
				expr := "concat(`name`, 'a" + newline + "b')"
				table := fixtureTable("users")
				table.Engine = EngineMySQL
				tc.set(&table, expr)
				canonical, data, digest, hashes, err := CanonicalTable(table)
				if err != nil {
					t.Fatal(err)
				}
				if got := tc.get(canonical); got != expr {
					t.Fatalf("%s for %q = %q, want %q", tc.name, newline, got, expr)
				}
				if seenDigests[digest] || seenComponents[hashes] {
					t.Fatalf("%s for %q collided with another line ending", tc.name, newline)
				}
				seenDigests[digest], seenComponents[hashes] = true, true

				var decoded TableEvidence
				if err := decodeStrict(data, &decoded); err != nil {
					t.Fatal(err)
				}
				_, again, againDigest, againHashes, err := CanonicalTable(decoded)
				if err != nil || !reflect.DeepEqual(data, again) || againDigest != digest || againHashes != hashes {
					t.Fatalf("%s for %q changed on reload: %v", tc.name, newline, err)
				}

				manifest := fixtureManifest()
				manifest.Engine = EngineMySQL
				manifest.Database = table.Database
				manifest.Namespaces = []string{table.Namespace}
				snapshot, files, err := BuildSnapshot(manifest, []TableEvidence{table})
				if err != nil {
					t.Fatal(err)
				}
				root := t.TempDir()
				if err := WriteSnapshot(root, manifest, snapshot, files); err != nil {
					t.Fatal(err)
				}
				_, loaded, exists, err := LoadSnapshot(root, manifest.SourceID)
				if err != nil || !exists || loaded.SourceSnapshotSHA256 != snapshot.SourceSnapshotSHA256 {
					t.Fatalf("%s for %q failed WriteSnapshot/LoadSnapshot round-trip: exists=%t err=%v", tc.name, newline, exists, err)
				}
			}
		})
	}
}

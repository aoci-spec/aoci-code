package dbevidence

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCanonicalObjectRefPreservesCaseAndEscapesSegments(t *testing.T) {
	ref, err := CanonicalObjectRef("primary", "Sales/北", `Order Items`)
	if err != nil {
		t.Fatal(err)
	}
	if ref != "database://primary/Sales%2F%E5%8C%97/Order%20Items" {
		t.Fatalf("unexpected canonical ref %q", ref)
	}
}

func TestCanonicalTableIsOrderAndLineEndingIndependent(t *testing.T) {
	first := fixtureTable("users")
	first.UniqueConstraints = []KeyConstraint{
		{Name: "users_email_key", Columns: []string{"email"}},
		{Name: "users_name_key", Columns: []string{"name"}},
	}
	first.Checks = []CheckConstraint{{Name: "z_check", Expression: "CHECK (name <> ''\r\n)"}, {Name: "a_check", Expression: "CHECK (id > 0)"}}
	second := first
	second.Columns = append([]Column{}, first.Columns...)
	second.Columns[0], second.Columns[1] = second.Columns[1], second.Columns[0]
	second.UniqueConstraints = []KeyConstraint{first.UniqueConstraints[1], first.UniqueConstraints[0]}
	second.Checks = []CheckConstraint{first.Checks[1], first.Checks[0]}
	_, firstBytes, firstHash, _, err := CanonicalTable(first)
	if err != nil {
		t.Fatal(err)
	}
	_, secondBytes, secondHash, _, err := CanonicalTable(second)
	if err != nil {
		t.Fatal(err)
	}
	if firstHash != secondHash || string(firstBytes) != string(secondBytes) {
		t.Fatalf("canonicalization drifted\nfirst=%s\nsecond=%s", firstBytes, secondBytes)
	}
	if strings.Contains(string(firstBytes), "\r") {
		t.Fatal("canonical evidence retained CR bytes")
	}
}

func TestSnapshotOneTableChangeKeepsUnrelatedFingerprint(t *testing.T) {
	manifest := fixtureManifest()
	users := fixtureTable("users")
	orders := fixtureTable("orders")
	first, _, err := BuildSnapshot(manifest, []TableEvidence{orders, users})
	if err != nil {
		t.Fatal(err)
	}
	changedUsers := users
	changedUsers.Columns = append([]Column{}, users.Columns...)
	changedUsers.Columns[1].Nullable = !changedUsers.Columns[1].Nullable
	second, _, err := BuildSnapshot(manifest, []TableEvidence{changedUsers, orders})
	if err != nil {
		t.Fatal(err)
	}
	if first.SourceSnapshotSHA256 == second.SourceSnapshotSHA256 {
		t.Fatal("source snapshot did not change")
	}
	firstHashes := snapshotHashes(first)
	secondHashes := snapshotHashes(second)
	if firstHashes[orders.ObjectRef] != secondHashes[orders.ObjectRef] {
		t.Fatal("unrelated table fingerprint changed")
	}
	if firstHashes[users.ObjectRef] == secondHashes[users.ObjectRef] {
		t.Fatal("changed table fingerprint stayed equal")
	}
}

func TestSnapshotIgnoresServerAuditVersionAndInputOrder(t *testing.T) {
	firstManifest := fixtureManifest()
	firstManifest.ServerVersion = "18.1"
	secondManifest := fixtureManifest()
	secondManifest.ServerVersion = "18.9"
	users := fixtureTable("users")
	orders := fixtureTable("orders")
	first, firstFiles, err := BuildSnapshot(firstManifest, []TableEvidence{users, orders})
	if err != nil {
		t.Fatal(err)
	}
	second, secondFiles, err := BuildSnapshot(secondManifest, []TableEvidence{orders, users})
	if err != nil {
		t.Fatal(err)
	}
	firstBytes, _ := CanonicalJSON(first)
	secondBytes, _ := CanonicalJSON(second)
	if first.SourceSnapshotSHA256 != second.SourceSnapshotSHA256 || string(firstBytes) != string(secondBytes) {
		t.Fatal("server audit version or input order changed the canonical snapshot")
	}
	for objectRef, firstFile := range firstFiles {
		if string(firstFile) != string(secondFiles[objectRef]) {
			t.Fatalf("repeated evidence bytes changed for %s", objectRef)
		}
	}
}

func TestSnapshotBindsSelectionRulesWithoutChangingTableFingerprint(t *testing.T) {
	table := fixtureTable("users")
	first, _, err := BuildSnapshot(fixtureManifest(), []TableEvidence{table})
	if err != nil {
		t.Fatal(err)
	}
	changedManifest := fixtureManifest()
	changedManifest.IncludeTables = []string{"u*"}
	second, _, err := BuildSnapshot(changedManifest, []TableEvidence{table})
	if err != nil {
		t.Fatal(err)
	}
	if first.SourceSnapshotSHA256 == second.SourceSnapshotSHA256 {
		t.Fatal("source selection rule was not bound by the snapshot")
	}
	if first.Tables[0].TableEvidenceSHA256 != second.Tables[0].TableEvidenceSHA256 {
		t.Fatal("source selection rule polluted the table fingerprint")
	}
}

func TestEmptySnapshotDiffersFromAbsent(t *testing.T) {
	snapshot, files, err := BuildSnapshot(fixtureManifest(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.State != "present_empty" || snapshot.SourceSnapshotSHA256 == "" || len(files) != 0 {
		t.Fatalf("bad empty snapshot: %+v files=%d", snapshot, len(files))
	}
}

func TestCanonicalKnownCrossPlatformSHA(t *testing.T) {
	_, _, digest, _, err := CanonicalTable(fixtureTable("users"))
	if err != nil {
		t.Fatal(err)
	}
	const expected = "a277fcf2ee772c84aae2076bfd46bbfba39f3d140d8d76f487f1e372dd33cfbb"
	if digest != expected {
		t.Fatalf("canonical SHA changed: got %s want %s", digest, expected)
	}
}

func TestCanonicalEvidenceRejectsInvalidUTF8(t *testing.T) {
	table := fixtureTable("users")
	table.Columns[0].NativeType = string([]byte{0xff})
	if _, _, _, _, err := CanonicalTable(table); err == nil {
		t.Fatal("invalid UTF-8 was silently rewritten")
	}
}

func TestCanonicalScaleFixtures(t *testing.T) {
	for _, count := range []int{1, 100, 1000, 10000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			tables := make([]TableEvidence, 0, count)
			for index := 0; index < count; index++ {
				table := fixtureTable(fmt.Sprintf("table_%05d", index))
				tables = append(tables, table)
			}
			var before, after runtime.MemStats
			tableFingerprintStarted := time.Now()
			if _, _, _, _, err := CanonicalTable(tables[0]); err != nil {
				t.Fatal(err)
			}
			tableFingerprintDuration := time.Since(tableFingerprintStarted)
			runtime.ReadMemStats(&before)
			started := time.Now()
			snapshot, _, err := BuildSnapshot(fixtureManifest(), tables)
			duration := time.Since(started)
			runtime.ReadMemStats(&after)
			if err != nil || len(snapshot.Tables) != count {
				t.Fatalf("count=%d err=%v snapshot=%d", count, err, len(snapshot.Tables))
			}
			snapshotHashStarted := time.Now()
			identity, err := snapshotIdentityBytes(snapshot)
			if err != nil || sha256Hex(identity) != snapshot.SourceSnapshotSHA256 {
				t.Fatalf("snapshot hash verification failed: %v", err)
			}
			snapshotHashDuration := time.Since(snapshotHashStarted)
			t.Logf("tables=%d canonicalize_and_snapshot=%s allocated_bytes=%d table_fingerprint=%s source_snapshot_hash=%s snapshot_sha=%s", count, duration, after.TotalAlloc-before.TotalAlloc, tableFingerprintDuration, snapshotHashDuration, snapshot.SourceSnapshotSHA256)
		})
	}
}

func fixtureManifest() SourceManifest {
	return SourceManifest{
		Version: SourceManifestVersion, SourceID: "primary", Engine: EnginePostgreSQL,
		Database: "app", Namespaces: []string{"public"}, IncludeNamespaces: []string{},
		ExcludeNamespaces: []string{}, IncludeTables: []string{}, ExcludeTables: []string{},
		CaseSemantics:    CaseSemantics{IdentifierCase: "preserve_quoted_fold_unquoted_lower"},
		BusinessDataRead: false,
	}
}

func fixtureTable(name string) TableEvidence {
	ref, _ := CanonicalObjectRef("primary", "public", name)
	defaultValue := "nextval('sequence'::regclass)"
	return TableEvidence{
		Version: EvidenceVersion, ObjectRef: ref, Engine: EnginePostgreSQL,
		SourceID: "primary", Database: "app", Namespace: "public", Name: name, Kind: "base_table",
		Columns: []Column{
			{Ordinal: 1, Name: "id", NativeType: "bigint", CanonicalType: "bigint", Nullable: false, DefaultExpression: &defaultValue, Identity: "BY DEFAULT"},
			{Ordinal: 2, Name: "email", NativeType: "text", CanonicalType: "text", Nullable: false},
			{Ordinal: 3, Name: "name", NativeType: "text", CanonicalType: "text", Nullable: true},
		},
		PrimaryKey:        &KeyConstraint{Name: name + "_pkey", Columns: []string{"id"}},
		UniqueConstraints: []KeyConstraint{}, ForeignKeys: []ForeignKey{}, Checks: []CheckConstraint{},
		Indexes: []Index{{Name: name + "_email_idx", Unique: false, Method: "btree", Elements: []IndexElement{{Position: 1, Column: stringPointer("email")}}}},
	}
}

func stringPointer(value string) *string { return &value }

func boolPointer(value bool) *bool { return &value }

func TestSQLiteDefaultPreservesQuotedTokens(t *testing.T) {
	for _, quoted := range []string{"'a''--\r\r\nb'", "\"a\"\"/*\r\nb\"", "`a``\r\nb`", "[a'\r\nb]"} {
		value := "  " + quoted + "\r\r\n|| 'x'  "
		want := quoted + "\n|| 'x'"
		if got := normalizeSQLiteDefault(value); got != want || normalizeSQLiteDefault(got) != want {
			t.Errorf("normalizeSQLiteDefault(%q) = %q, want stable %q", value, got, want)
		}
	}
}

func snapshotHashes(snapshot Snapshot) map[string]string {
	result := map[string]string{}
	for _, table := range snapshot.Tables {
		result[table.ObjectRef] = table.TableEvidenceSHA256
	}
	return result
}

func TestCanonicalPostgreSQLGenerationExpressionLiteralLineEndings(t *testing.T) {
	assertCanonicalGenerationExpressionKeepsLineEndings(t, EnginePostgreSQL)
}

// The openGauss collector reads generated columns through pg_get_expr too.
func TestCanonicalOpenGaussGenerationExpressionLiteralLineEndings(t *testing.T) {
	assertCanonicalGenerationExpressionKeepsLineEndings(t, EngineOpenGauss)
}

func assertCanonicalGenerationExpressionKeepsLineEndings(t *testing.T, engine Engine) {
	t.Helper()
	var lfDigest, lfColumns string
	for _, newline := range []string{"\n", "\r\n", "\r\r\n"} {
		input := fixtureTable("users")
		input.Engine = engine
		expr := "(email || 'first" + newline + "second'::text)"
		input.Columns[2].Generated = "ALWAYS"
		input.Columns[2].GenerationExpression = "  " + expr + "  "
		table, data, digest, hashes, err := CanonicalTable(input)
		if err != nil {
			t.Fatal(err)
		}
		if got := table.Columns[2].GenerationExpression; got != expr {
			t.Errorf("generation expression = %q, want %q", got, expr)
		}
		if newline == "\n" {
			lfDigest, lfColumns = digest, hashes.Columns
		} else if digest == lfDigest || hashes.Columns == lfColumns {
			t.Errorf("generation expression with %q shares an LF fingerprint", newline)
		}
		var reloaded TableEvidence
		if err := decodeStrict(data, &reloaded); err != nil {
			t.Fatal(err)
		}
		_, again, againDigest, againHashes, err := CanonicalTable(reloaded)
		if err != nil || string(again) != string(data) || againDigest != digest || againHashes != hashes {
			t.Errorf("reloading generation expression with %q changed Evidence: %v", newline, err)
		}
	}
}

func TestCanonicalPostgreSQLDefaultPreservesInternalBytes(t *testing.T) {
	assertCanonicalDefaultPreservesInternalBytes(t, EnginePostgreSQL)
}

func TestCanonicalOpenGaussDefaultPreservesInternalBytes(t *testing.T) {
	assertCanonicalDefaultPreservesInternalBytes(t, EngineOpenGauss)
}

func assertCanonicalDefaultPreservesInternalBytes(t *testing.T, engine Engine) {
	t.Helper()
	makeEvidence := func(value string) (string, ComponentHashes) {
		t.Helper()
		input := fixtureTable("users")
		input.Engine = engine
		input.Columns[0].DefaultExpression = &value
		table, data, digest, hashes, err := CanonicalTable(input)
		if err != nil {
			t.Fatal(err)
		}
		got := table.Columns[0].DefaultExpression
		if got == nil {
			t.Fatal("catalog default disappeared")
		}
		if *got != strings.TrimSpace(value) {
			t.Fatalf("canonical default = %q, want %q", *got, strings.TrimSpace(value))
		}
		var reloaded TableEvidence
		if err := decodeStrict(data, &reloaded); err != nil {
			t.Fatal(err)
		}
		_, again, againDigest, againHashes, err := CanonicalTable(reloaded)
		if err != nil || string(again) != string(data) || againDigest != digest || againHashes != hashes {
			t.Fatalf("reloading %s Evidence changed its encoding: %v", engine, err)
		}
		return digest, hashes
	}

	// LF and CRLF in a deparsed string literal produce different data.
	lf, lfHashes := makeEvidence("  'one''two\nthree'::text  ")
	crlf, crlfHashes := makeEvidence("  'one''two\r\nthree'::text  ")
	if lf == crlf || lfHashes.Columns == crlfHashes.Columns {
		t.Fatal("different defaults share an Evidence fingerprint")
	}
}

func TestCanonicalIndexAndPartitionLiteralLineEndings(t *testing.T) {
	predicate := func(table *TableEvidence, literal string) {
		table.Indexes[0].Predicate = "email = " + literal
	}
	for _, tc := range []struct {
		engine Engine
		name   string
		set    func(*TableEvidence, string)
	}{
		{EnginePostgreSQL, "predicate", predicate},
		{EngineOpenGauss, "predicate", predicate},
		{EnginePostgreSQL, "index expression", func(table *TableEvidence, literal string) {
			table.Indexes[0].Elements[0] = IndexElement{Position: 1, Expression: stringPointer("email || " + literal)}
		}},
		{EnginePostgreSQL, "partition key", func(table *TableEvidence, literal string) {
			table.Partition = &Partition{Partitioned: true, Method: "list", Expression: "LIST ((email || " + literal + "))"}
		}},
		{EnginePostgreSQL, "partition bound", func(table *TableEvidence, literal string) {
			table.Partition = &Partition{ParentObject: "database://primary/public/parent", Bound: "FOR VALUES IN (" + literal + ")"}
		}},
	} {
		t.Run(string(tc.engine)+"/"+tc.name, func(t *testing.T) {
			seen := make(map[ComponentHashes]bool)
			for _, literal := range []string{"'a\nb'", "'a\r\nb'", "'a\r\r\nb'"} {
				table := fixtureTable("users")
				table.Engine = tc.engine
				tc.set(&table, literal)
				_, data, digest, hashes, err := CanonicalTable(table)
				if err != nil {
					t.Fatal(err)
				}
				if seen[hashes] {
					t.Errorf("literal %q shares a component fingerprint with another line ending", literal)
				}
				seen[hashes] = true
				var reloaded TableEvidence
				if err := decodeStrict(data, &reloaded); err != nil {
					t.Fatal(err)
				}
				_, again, againDigest, againHashes, err := CanonicalTable(reloaded)
				if err != nil || string(again) != string(data) || againDigest != digest || againHashes != hashes {
					t.Errorf("Evidence for %q changed on reload: %v", literal, err)
				}
			}
		})
	}
}

func TestNormalizeCatalogTextIdempotentOnCRRuns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{"crlf", "a\r\nb", "a\nb"},
		{"double_cr_lf", "a\r\r\nb", "a\nb"},
		{"triple_cr_lf", "a\r\r\r\nb", "a\nb"},
		{"lone_cr", "a\rb", "a\rb"},
		{"double_lone_cr", "a\r\rb", "a\r\rb"},
		{"mixed_lone_cr_and_crlf_run", "  a\rb\r\r\nc\rd  ", "a\rb\nc\rd"},
		{"surrounding_cr_lf", "\r\r\n a \r\r\n", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			once := normalizeCatalogText(tc.input)
			if once != tc.want {
				t.Fatalf("normalizeCatalogText(%q) = %q, want %q", tc.input, once, tc.want)
			}
			twice := normalizeCatalogText(once)
			if twice != once {
				t.Fatalf("normalizeCatalogText not idempotent: once=%q twice=%q", once, twice)
			}

			// Verify full CanonicalTable + WriteSnapshot + LoadSnapshot round-trip
			// through a field canonicalized by normalizeCatalogText (NativeType).
			manifest := fixtureManifest()
			table := fixtureTable("users")
			table.Columns[2].NativeType = "text " + tc.input
			snapshot, files, err := BuildSnapshot(manifest, []TableEvidence{table})
			if err != nil {
				t.Fatalf("BuildSnapshot failed: %v", err)
			}
			root := t.TempDir()
			if err := WriteSnapshot(root, manifest, snapshot, files); err != nil {
				t.Fatalf("WriteSnapshot failed: %v", err)
			}
			_, loaded, exists, err := LoadSnapshot(root, manifest.SourceID)
			if err != nil || !exists {
				t.Fatalf("LoadSnapshot rejected written evidence for %q: exists=%t err=%v", tc.input, exists, err)
			}
			if loaded.SourceSnapshotSHA256 != snapshot.SourceSnapshotSHA256 {
				t.Fatalf("reloaded snapshot SHA mismatch: got %s want %s", loaded.SourceSnapshotSHA256, snapshot.SourceSnapshotSHA256)
			}
		})
	}
}

func TestCanonicalRejectsInvalidNullsNotDistinctAndNullsFirst(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*TableEvidence)
	}{
		{
			name: "nulls_not_distinct_non_unique_pg",
			mutate: func(table *TableEvidence) {
				table.Indexes[0].Unique = false
				table.Indexes[0].NullsNotDistinct = true
			},
		},
		{
			name: "nulls_not_distinct_mysql",
			mutate: func(table *TableEvidence) {
				table.Engine = EngineMySQL
				table.Indexes[0].Unique = true
				table.Indexes[0].NullsNotDistinct = true
			},
		},
		{
			name: "nulls_not_distinct_opengauss",
			mutate: func(table *TableEvidence) {
				table.Engine = EngineOpenGauss
				table.Indexes[0].Unique = true
				table.Indexes[0].NullsNotDistinct = true
			},
		},
		{
			name: "nulls_not_distinct_sqlite",
			mutate: func(table *TableEvidence) {
				table.Engine = EngineSQLite
				table.Indexes[0].Unique = true
				table.Indexes[0].NullsNotDistinct = true
			},
		},
		{
			name: "nulls_first_mysql",
			mutate: func(table *TableEvidence) {
				table.Engine = EngineMySQL
				table.Indexes[0].Elements[0].NullsFirst = boolPointer(true)
			},
		},
		{
			name: "nulls_first_opengauss",
			mutate: func(table *TableEvidence) {
				table.Engine = EngineOpenGauss
				table.Indexes[0].Elements[0].NullsFirst = boolPointer(true)
			},
		},
		{
			name: "nulls_first_sqlite",
			mutate: func(table *TableEvidence) {
				table.Engine = EngineSQLite
				table.Indexes[0].Elements[0].Descending = true
				table.Indexes[0].Elements[0].NullsFirst = boolPointer(false)
			},
		},
		{
			name: "nulls_first_included_true",
			mutate: func(table *TableEvidence) {
				table.Indexes[0].Elements[0].Included = true
				table.Indexes[0].Elements[0].NullsFirst = boolPointer(true)
			},
		},
		{
			name: "nulls_first_included_false",
			mutate: func(table *TableEvidence) {
				table.Indexes[0].Elements[0].Included = true
				table.Indexes[0].Elements[0].Descending = true
				table.Indexes[0].Elements[0].NullsFirst = boolPointer(false)
			},
		},
		{
			name: "nulls_first_default_asc",
			mutate: func(table *TableEvidence) {
				table.Indexes[0].Elements[0].Descending = false
				table.Indexes[0].Elements[0].NullsFirst = boolPointer(false)
			},
		},
		{
			name: "nulls_first_default_desc",
			mutate: func(table *TableEvidence) {
				table.Indexes[0].Elements[0].Descending = true
				table.Indexes[0].Elements[0].NullsFirst = boolPointer(true)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := fixtureTable("users")
			tc.mutate(&table)
			if _, _, _, _, err := CanonicalTable(table); err == nil {
				t.Fatalf("%s: expected CanonicalTable to reject invalid NULL index metadata", tc.name)
			}
		})
	}
}

package collect

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"reflect"
	"testing"
)

func TestPostgreSQLCollectorPreservesIndexDirections(t *testing.T) {
	registerMockCatalogDriver.Do(func() { sql.Register("aoci_mock_catalog", mockCatalogDriver{}) })
	activeMockCatalogState = &mockCatalogState{
		engine: dbevidence.EnginePostgreSQL,
		postgresIndexRows: [][]driver.Value{
			{"public", "users", "mixed", false, false, "btree", int64(2), "email", nil, false, "", true, false, true, true, true, true},
			{"public", "users", "mixed", false, false, "btree", int64(1), "id", nil, false, "", false, false, false, true, true, true},
			{"public", "users", "mixed", false, false, "btree", int64(3), "name", nil, true, "", false, false, nil, true, true, true},
			{"public", "users", "expression", false, false, "btree", int64(1), nil, "lower(email)", false, "", true, false, true, true, true, true},
			{"public", "users", "unordered", false, false, "hash", int64(1), "id", nil, false, "", false, false, false, true, true, true},
		},
	}
	database, err := sql.Open("aoci_mock_catalog", "test-only")
	if err != nil {
		t.Fatal(err)
	}
	collector := newCollectorForTest(func(string) string { return "test-only" }, func(string, string) (*sql.DB, error) {
		return database, nil
	})
	source := dbevidence.SourceConfig{SourceID: "primary", Engine: dbevidence.EnginePostgreSQL, Database: "app", Namespaces: []string{"public"}, CredentialEnv: "AOCI_DB_PRIMARY_DSN", Enabled: true}
	_, snapshot, files, err := collector.Snapshot(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	var table dbevidence.TableEvidence
	if err := decodeStrict(files[snapshot.Tables[0].ObjectRef], &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Indexes) != 3 {
		t.Fatalf("indexes lost: %+v", table.Indexes)
	}
	want := []dbevidence.Index{
		{Name: "expression", Method: "btree", Elements: []dbevidence.IndexElement{{Position: 1, Expression: stringPointer("lower(email)"), Descending: true}}},
		{Name: "mixed", Method: "btree", Elements: []dbevidence.IndexElement{
			{Position: 1, Column: stringPointer("id")},
			{Position: 2, Column: stringPointer("email"), Descending: true},
			{Position: 3, Column: stringPointer("name"), Included: true},
		}},
		{Name: "unordered", Method: "hash", Elements: []dbevidence.IndexElement{{Position: 1, Column: stringPointer("id")}}},
	}
	if !reflect.DeepEqual(table.Indexes, want) {
		t.Fatalf("index directions or positions lost: got %+v, want %+v", table.Indexes, want)
	}
}

// PostgreSQL accepts NULLS NOT DISTINCT on a non-unique index and keeps
// indnullsnotdistinct set, although the mode has no effect there. Evidence
// records it only for unique indexes, so such an index must neither fail
// canonicalization nor change the index fingerprint.
func TestPostgreSQLCollectorIgnoresNullsNotDistinctOnNonUniqueIndex(t *testing.T) {
	registerMockCatalogDriver.Do(func() { sql.Register("aoci_mock_catalog", mockCatalogDriver{}) })
	activeMockCatalogState = &mockCatalogState{
		engine: dbevidence.EnginePostgreSQL,
		postgresIndexRows: [][]driver.Value{
			{"public", "users", "plain", false, false, "btree", int64(1), "email", nil, false, "", false, true, false, true, true, true},
			{"public", "users", "uk", true, false, "btree", int64(1), "email", nil, false, "", false, true, false, true, true, true},
		},
	}
	database, err := sql.Open("aoci_mock_catalog", "test-only")
	if err != nil {
		t.Fatal(err)
	}
	collector := newCollectorForTest(func(string) string { return "test-only" }, func(string, string) (*sql.DB, error) {
		return database, nil
	})
	source := dbevidence.SourceConfig{SourceID: "primary", Engine: dbevidence.EnginePostgreSQL, Database: "app", Namespaces: []string{"public"}, CredentialEnv: "AOCI_DB_PRIMARY_DSN", Enabled: true}
	_, snapshot, files, err := collector.Snapshot(context.Background(), source)
	if err != nil {
		t.Fatalf("a non-unique NULLS NOT DISTINCT index must not fail the snapshot: %v", err)
	}
	var table dbevidence.TableEvidence
	if err := decodeStrict(files[snapshot.Tables[0].ObjectRef], &table); err != nil {
		t.Fatal(err)
	}
	want := []dbevidence.Index{
		{Name: "plain", Method: "btree", Elements: []dbevidence.IndexElement{{Position: 1, Column: stringPointer("email")}}},
		{Name: "uk", Unique: true, NullsNotDistinct: true, Method: "btree", Elements: []dbevidence.IndexElement{{Position: 1, Column: stringPointer("email")}}},
	}
	if !reflect.DeepEqual(table.Indexes, want) {
		t.Fatalf("NULLS NOT DISTINCT mapping: got %+v, want %+v", table.Indexes, want)
	}
}

func boolPointer(value bool) *bool { return &value }

func TestPostgreSQLCollectorNullsNotDistinctAndNullsFirstRoundTrip(t *testing.T) {
	registerMockCatalogDriver.Do(func() { sql.Register("aoci_mock_catalog", mockCatalogDriver{}) })
	activeMockCatalogState = &mockCatalogState{
		engine: dbevidence.EnginePostgreSQL,
		postgresIndexRows: [][]driver.Value{
			{"public", "users", "custom_uk", true, false, "btree", int64(1), "email", nil, false, "", false, true, true, true, true, true},
			{"public", "users", "custom_uk", true, false, "btree", int64(2), "id", nil, false, "", true, true, false, true, true, true},
			{"public", "users", "custom_uk", true, false, "btree", int64(3), "name", nil, true, "", false, true, nil, true, true, true},
			{"public", "users", "expr_desc_last", false, false, "btree", int64(1), nil, "lower(email)", false, "", true, false, false, true, true, true},
			{"public", "users", "defaults", false, false, "btree", int64(1), "id", nil, false, "", false, false, false, true, true, true},
			{"public", "users", "defaults", false, false, "btree", int64(2), "email", nil, false, "", true, false, true, true, true, true},
			{"public", "users", "hash_idx", false, false, "hash", int64(1), "id", nil, false, "", false, false, false, true, true, true},
		},
	}
	database, err := sql.Open("aoci_mock_catalog", "test-only")
	if err != nil {
		t.Fatal(err)
	}
	collector := newCollectorForTest(func(string) string { return "test-only" }, func(string, string) (*sql.DB, error) {
		return database, nil
	})
	source := dbevidence.SourceConfig{SourceID: "primary", Engine: dbevidence.EnginePostgreSQL, Database: "app", Namespaces: []string{"public"}, CredentialEnv: "AOCI_DB_PRIMARY_DSN", Enabled: true}
	manifest, snapshot, files, err := collector.Snapshot(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	raw := files[snapshot.Tables[0].ObjectRef]
	var table dbevidence.TableEvidence
	if err := decodeStrict(raw, &table); err != nil {
		t.Fatal(err)
	}
	want := []dbevidence.Index{
		{
			Name: "custom_uk", Unique: true, NullsNotDistinct: true, Method: "btree",
			Elements: []dbevidence.IndexElement{
				{Position: 1, Column: stringPointer("email"), NullsFirst: boolPointer(true)},
				{Position: 2, Column: stringPointer("id"), Descending: true, NullsFirst: boolPointer(false)},
				{Position: 3, Column: stringPointer("name"), Included: true},
			},
		},
		{
			Name: "defaults", Method: "btree",
			Elements: []dbevidence.IndexElement{
				{Position: 1, Column: stringPointer("id")},
				{Position: 2, Column: stringPointer("email"), Descending: true},
			},
		},
		{
			Name: "expr_desc_last", Method: "btree",
			Elements: []dbevidence.IndexElement{
				{Position: 1, Expression: stringPointer("lower(email)"), Descending: true, NullsFirst: boolPointer(false)},
			},
		},
		{
			Name: "hash_idx", Method: "hash",
			Elements: []dbevidence.IndexElement{
				{Position: 1, Column: stringPointer("id")},
			},
		},
	}
	if !reflect.DeepEqual(table.Indexes, want) {
		t.Fatalf("unexpected PostgreSQL index mapping:\ngot  %+v\nwant %+v", table.Indexes, want)
	}

	root := t.TempDir()
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	_, loaded, exists, err := dbevidence.LoadSnapshot(root, source.SourceID)
	if err != nil || !exists || loaded.SourceSnapshotSHA256 != snapshot.SourceSnapshotSHA256 {
		t.Fatalf("snapshot round-trip failed: exists=%t err=%v", exists, err)
	}
	_, reloadedData, reloadedDigest, baseHashes, err := dbevidence.CanonicalTable(table)
	if err != nil || !reflect.DeepEqual(reloadedData, raw) || reloadedDigest != snapshot.Tables[0].TableEvidenceSHA256 {
		t.Fatalf("canonical round-trip drifted: err=%v", err)
	}

	withoutNullsNotDistinct := table
	withoutNullsNotDistinct.Indexes = append([]dbevidence.Index{}, table.Indexes...)
	withoutNullsNotDistinct.Indexes[0].NullsNotDistinct = false
	_, _, _, toggledUniqueHashes, err := dbevidence.CanonicalTable(withoutNullsNotDistinct)
	if err != nil || toggledUniqueHashes.Indexes == baseHashes.Indexes {
		t.Fatalf("clearing nulls_not_distinct did not change index component hash: err=%v", err)
	}

	withoutNullsFirst := table
	withoutNullsFirst.Indexes = append([]dbevidence.Index{}, table.Indexes...)
	withoutNullsFirst.Indexes[0].Elements = append([]dbevidence.IndexElement{}, table.Indexes[0].Elements...)
	withoutNullsFirst.Indexes[0].Elements[0].NullsFirst = nil
	_, _, _, toggledOrderHashes, err := dbevidence.CanonicalTable(withoutNullsFirst)
	if err != nil || toggledOrderHashes.Indexes == baseHashes.Indexes {
		t.Fatalf("clearing nulls_first did not change index component hash: err=%v", err)
	}
}

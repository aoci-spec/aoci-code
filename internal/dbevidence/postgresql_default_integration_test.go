//go:build integration

package dbevidence

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
)

func TestPostgreSQLRealCatalogCollectionAndDriftDefaultLiteralLineEndings(t *testing.T) {
	adminDSN := postgresqlAdminDSN(t)
	password := randomCredential(t)
	readerDSN := postgresqlUserDSN(t, adminDSN, "aoci_default_reader", password)
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	execIntegrationSQL(t, admin, []string{
		`CREATE SCHEMA aoci_default_test`,
		`CREATE ROLE aoci_default_reader LOGIN PASSWORD '` + password + `'`,
		`CREATE TABLE aoci_default_test.messages (body text DEFAULT E'first\nsecond')`,
		`GRANT USAGE ON SCHEMA aoci_default_test TO aoci_default_reader`,
		`GRANT SELECT ON aoci_default_test.messages TO aoci_default_reader`,
	})
	defer execIntegrationSQL(t, admin, []string{
		`DROP SCHEMA aoci_default_test CASCADE`,
		`DROP ROLE aoci_default_reader`,
	})
	t.Setenv("AOCI_TEST_POSTGRES_DEFAULT_DSN", readerDSN)
	source := SourceConfig{SourceID: "pgdefault", Engine: EnginePostgreSQL, Database: "postgres", Namespaces: []string{"aoci_default_test"}, CredentialEnv: "AOCI_TEST_POSTGRES_DEFAULT_DSN", Enabled: true}
	ctx := context.Background()
	collector := NewCollector()
	manifest, before, files, err := collector.Snapshot(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	baseline, baselineBytes := acceptRealSnapshot(t, root, manifest, before, files)
	execIntegrationSQL(t, admin, []string{
		`ALTER TABLE aoci_default_test.messages ALTER COLUMN body SET DEFAULT E'first\r\nsecond'`,
	})

	nextManifest, after, files, err := collector.Snapshot(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	report := CompareSnapshot(after, baseline, true)
	if report.Summary != (DriftSummary{Changed: 1}) || report.SourceIdentityChanged || after.SourceSnapshotSHA256 == before.SourceSnapshotSHA256 {
		t.Fatalf("changing the default literal did not register as drift: %+v", report)
	}
	if got := report.Items[0].ChangedComponents; !reflect.DeepEqual(got, []string{"columns"}) {
		t.Fatalf("unexpected changed components: %v", got)
	}
	var table TableEvidence
	if err := decodeStrict(files["database://pgdefault/aoci_default_test/messages"], &table); err != nil {
		t.Fatal(err)
	}
	if got := table.Columns[0].DefaultExpression; got == nil || *got != "'first\r\nsecond'::text" {
		t.Fatalf("Evidence lost the default's catalog bytes: %+v", table.Columns[0])
	}
	if err := WriteSnapshot(root, nextManifest, after, files); err != nil {
		t.Fatal(err)
	}
	_, loaded, exists, err := LoadSnapshot(root, source.SourceID)
	if err != nil || !exists || loaded.SourceSnapshotSHA256 != after.SourceSnapshotSHA256 {
		t.Fatalf("corrected Evidence did not round-trip: exists=%t err=%v", exists, err)
	}
	assertBaselineUnchanged(t, root, baselineBytes)
}

func TestPostgreSQLRealCatalogCollectionAndDriftTemporalDefaults(t *testing.T) {
	adminDSN := postgresqlAdminDSN(t)
	password := randomCredential(t)
	readerDSN := postgresqlUserDSN(t, adminDSN, "aoci_time_reader", password)
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	execIntegrationSQL(t, admin, []string{
		`CREATE SCHEMA aoci_time_test`,
		`CREATE ROLE aoci_time_reader LOGIN PASSWORD '` + password + `'`,
		`CREATE TABLE aoci_time_test.events (
			starts_at timestamptz DEFAULT TIMESTAMPTZ '2026-02-15 12:00:00+00',
			event_date date DEFAULT DATE '2026-02-15',
			duration interval DEFAULT INTERVAL '2 days 3 hours')`,
		`GRANT USAGE ON SCHEMA aoci_time_test TO aoci_time_reader`,
		`GRANT SELECT ON aoci_time_test.events TO aoci_time_reader`,
		`ALTER ROLE aoci_time_reader SET TimeZone TO 'UTC'`,
		`ALTER ROLE aoci_time_reader SET DateStyle TO 'ISO, MDY'`,
		`ALTER ROLE aoci_time_reader SET IntervalStyle TO 'postgres'`,
	})
	defer execIntegrationSQL(t, admin, []string{
		`DROP SCHEMA aoci_time_test CASCADE`,
		`DROP ROLE aoci_time_reader`,
	})
	t.Setenv("AOCI_TEST_POSTGRES_TIME_DSN", readerDSN)
	source := SourceConfig{SourceID: "pgtime", Engine: EnginePostgreSQL, Database: "postgres", Namespaces: []string{"aoci_time_test"}, CredentialEnv: "AOCI_TEST_POSTGRES_TIME_DSN", Enabled: true}
	collector := NewCollector()
	capture := func() (Snapshot, map[string][]byte) {
		t.Helper()
		_, snapshot, files, err := collector.Snapshot(context.Background(), source)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot, files
	}
	first, files := capture()
	execIntegrationSQL(t, admin, []string{
		`ALTER ROLE aoci_time_reader SET TimeZone TO 'Asia/Shanghai'`,
		`ALTER ROLE aoci_time_reader SET DateStyle TO 'SQL, DMY'`,
		`ALTER ROLE aoci_time_reader SET IntervalStyle TO 'iso_8601'`,
	})
	repeated, repeatedFiles := capture()
	assertRepeatedSnapshotBytes(t, first, files, repeated, repeatedFiles)

	execIntegrationSQL(t, admin, []string{
		`ALTER TABLE aoci_time_test.events ALTER COLUMN starts_at SET DEFAULT TIMESTAMPTZ '2026-02-15 12:00:01+00'`,
	})
	changed, _ := capture()
	if changed.SourceSnapshotSHA256 == first.SourceSnapshotSHA256 {
		t.Fatal("changing the timestamp default by one second did not change the snapshot")
	}
}

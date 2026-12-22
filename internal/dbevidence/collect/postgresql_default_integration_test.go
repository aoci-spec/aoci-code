//go:build integration

package collect

import (
	"context"
	"database/sql"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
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
	source := dbevidence.SourceConfig{SourceID: "pgdefault", Engine: dbevidence.EnginePostgreSQL, Database: "postgres", Namespaces: []string{"aoci_default_test"}, CredentialEnv: "AOCI_TEST_POSTGRES_DEFAULT_DSN", Enabled: true}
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
	report := dbevidence.CompareSnapshot(after, baseline, true)
	if report.Summary != (dbevidence.DriftSummary{Changed: 1}) || report.SourceIdentityChanged || after.SourceSnapshotSHA256 == before.SourceSnapshotSHA256 {
		t.Fatalf("changing the default literal did not register as drift: %+v", report)
	}
	if got := report.Items[0].ChangedComponents; !reflect.DeepEqual(got, []string{"columns"}) {
		t.Fatalf("unexpected changed components: %v", got)
	}
	var table dbevidence.TableEvidence
	if err := decodeStrict(files["database://pgdefault/aoci_default_test/messages"], &table); err != nil {
		t.Fatal(err)
	}
	if got := table.Columns[0].DefaultExpression; got == nil || *got != "'first\r\nsecond'::text" {
		t.Fatalf("Evidence lost the default's catalog bytes: %+v", table.Columns[0])
	}
	if err := dbevidence.WriteSnapshot(root, nextManifest, after, files); err != nil {
		t.Fatal(err)
	}
	_, loaded, exists, err := dbevidence.LoadSnapshot(root, source.SourceID)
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
	source := dbevidence.SourceConfig{SourceID: "pgtime", Engine: dbevidence.EnginePostgreSQL, Database: "postgres", Namespaces: []string{"aoci_time_test"}, CredentialEnv: "AOCI_TEST_POSTGRES_TIME_DSN", Enabled: true}
	collector := NewCollector()
	capture := func() (dbevidence.Snapshot, map[string][]byte) {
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

func TestPostgreSQLRealCatalogCollectionAndDriftSessionRenderingSettings(t *testing.T) {
	adminDSN := postgresqlAdminDSN(t)
	password := randomCredential(t)
	readerDSN := postgresqlUserDSN(t, adminDSN, "aoci_render_reader", password)
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	execIntegrationSQL(t, admin, []string{
		`CREATE SCHEMA aoci_render_test`,
		`CREATE ROLE aoci_render_reader LOGIN PASSWORD '` + password + `'`,
		`CREATE TABLE aoci_render_test.items (
			payload bytea DEFAULT E'\\xdeadbeef'::bytea,
			ratio double precision DEFAULT '0.12345678901234567'::double precision,
			path text DEFAULT E'a\\b',
			label text NOT NULL DEFAULT 'demo',
			price money DEFAULT '1234.56'::money,
			CONSTRAINT items_label_check CHECK (lower(label) <> ''))`,
		`CREATE INDEX items_label_lower_idx ON aoci_render_test.items ((lower(label)))`,
		`GRANT USAGE ON SCHEMA aoci_render_test TO aoci_render_reader`,
		`GRANT SELECT ON aoci_render_test.items TO aoci_render_reader`,
		`ALTER ROLE aoci_render_reader SET bytea_output TO 'hex'`,
		`ALTER ROLE aoci_render_reader SET extra_float_digits TO '1'`,
		`ALTER ROLE aoci_render_reader SET standard_conforming_strings TO 'on'`,
		`ALTER ROLE aoci_render_reader SET quote_all_identifiers TO 'off'`,
		`ALTER ROLE aoci_render_reader SET lc_monetary TO 'C'`,
	})
	defer execIntegrationSQL(t, admin, []string{
		`DROP SCHEMA aoci_render_test CASCADE`,
		`DROP ROLE aoci_render_reader`,
	})
	t.Setenv("AOCI_TEST_POSTGRES_RENDER_DSN", readerDSN)
	source := dbevidence.SourceConfig{SourceID: "pgrender", Engine: dbevidence.EnginePostgreSQL, Database: "postgres", Namespaces: []string{"aoci_render_test"}, CredentialEnv: "AOCI_TEST_POSTGRES_RENDER_DSN", Enabled: true}
	collector := NewCollector()
	capture := func() (dbevidence.Snapshot, map[string][]byte) {
		t.Helper()
		_, snapshot, files, err := collector.Snapshot(context.Background(), source)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot, files
	}
	first, files := capture()
	var table dbevidence.TableEvidence
	if err := decodeStrict(files["database://pgrender/aoci_render_test/items"], &table); err != nil {
		t.Fatal(err)
	}
	wantDefaults := map[string]string{
		"payload": `'\xdeadbeef'::bytea`,
		"ratio":   `'0.12345678901234566'::double precision`,
		"path":    `'a\b'::text`,
		"price":   `'$1,234.56'::money`,
	}
	for _, column := range table.Columns {
		if want, ok := wantDefaults[column.Name]; ok {
			if column.DefaultExpression == nil || *column.DefaultExpression != want {
				got := "<nil>"
				if column.DefaultExpression != nil {
					got = *column.DefaultExpression
				}
				t.Fatalf("column %s default = %q, want %q", column.Name, got, want)
			}
		}
	}
	if len(table.Indexes) != 1 || len(table.Indexes[0].Elements) != 1 || table.Indexes[0].Elements[0].Expression == nil || *table.Indexes[0].Elements[0].Expression != "lower(label)" {
		t.Fatalf("unexpected index expression rendering: %+v", table.Indexes)
	}
	if len(table.Checks) != 1 || table.Checks[0].Expression != `CHECK (lower(label) <> ''::text)` {
		t.Fatalf("unexpected check expression rendering: %+v", table.Checks)
	}

	nonCMonetary := postgresqlNonCMonetaryLocale(t, admin)
	execIntegrationSQL(t, admin, []string{
		`ALTER ROLE aoci_render_reader SET bytea_output TO 'escape'`,
		`ALTER ROLE aoci_render_reader SET extra_float_digits TO '-3'`,
		`ALTER ROLE aoci_render_reader SET standard_conforming_strings TO 'off'`,
		`ALTER ROLE aoci_render_reader SET quote_all_identifiers TO 'on'`,
		`ALTER ROLE aoci_render_reader SET lc_monetary TO '` + nonCMonetary + `'`,
	})
	repeated, repeatedFiles := capture()
	assertRepeatedSnapshotBytes(t, first, files, repeated, repeatedFiles)
	assertPostgreSQLReadOnlyPinnedSettings(t, readerDSN)

	execIntegrationSQL(t, admin, []string{
		`ALTER TABLE aoci_render_test.items ALTER COLUMN price SET DEFAULT '1234.57'::money`,
	})
	changed, _ := capture()
	if changed.SourceSnapshotSHA256 == first.SourceSnapshotSHA256 {
		t.Fatal("changing the money default did not change the snapshot")
	}
}

func postgresqlNonCMonetaryLocale(t *testing.T, admin *sql.DB) string {
	t.Helper()
	ctx := context.Background()
	for _, locale := range []string{"de_DE.utf8", "fr_FR.utf8", "en_GB.utf8", "zh_CN.utf8", "ja_JP.utf8", "en_US.utf8"} {
		tx, err := admin.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		var applied string
		err = tx.QueryRowContext(ctx, `SELECT pg_catalog.set_config('lc_monetary', $1, true)`, locale).Scan(&applied)
		_ = tx.Rollback()
		if err == nil {
			return locale
		}
	}
	t.Fatal("no non-C lc_monetary locale available on PostgreSQL server")
	return ""
}

func assertPostgreSQLReadOnlyPinnedSettings(t *testing.T, readerDSN string) {
	t.Helper()
	ctx := context.Background()
	reader, err := sql.Open("pgx", readerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var version, db string
	if err := tx.QueryRowContext(ctx, postgresFactsSQL).Scan(&version, &db); err != nil {
		t.Fatalf("postgresFactsSQL failed in read-only tx: %v", err)
	}
	for name, want := range map[string]string{
		"bytea_output":                "hex",
		"extra_float_digits":          "1",
		"standard_conforming_strings": "on",
		"quote_all_identifiers":       "off",
		"lc_monetary":                 "C",
	} {
		var got string
		if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.current_setting($1)`, name).Scan(&got); err != nil {
			t.Fatalf("reading %s failed: %v", name, err)
		}
		if got != want {
			t.Fatalf("read-only transaction setting %s = %q, want %q", name, got, want)
		}
	}
}

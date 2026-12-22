//go:build integration

package collect

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"reflect"
	"testing"
)

func TestPostgreSQLRealCatalogCollectionAndDriftUniqueNulls(t *testing.T) {
	const role = "aoci_nulls_reader"
	adminDSN := postgresqlAdminDSN(t)
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	var version int
	if err := admin.QueryRow("SELECT current_setting('server_version_num')::integer").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version < 150000 {
		t.Skip("NULLS NOT DISTINCT requires PostgreSQL 15 or newer")
	}

	password := randomCredential(t)
	execIntegrationSQL(t, admin, []string{
		`CREATE SCHEMA aoci_nulls_test`,
		`CREATE ROLE aoci_nulls_reader LOGIN PASSWORD '` + password + `'`,
		`CREATE TABLE aoci_nulls_test.contacts (tenant integer, email text, CONSTRAINT uk UNIQUE (tenant, email))`,
		`CREATE TABLE aoci_nulls_test.members (tenant integer, email text, note text, active boolean)`,
		`CREATE UNIQUE INDEX ix ON aoci_nulls_test.members (tenant, email) INCLUDE (note) WHERE active`,
		`CREATE TABLE aoci_nulls_test.tags (label text)`,
		`CREATE INDEX px ON aoci_nulls_test.tags (label)`,
		`GRANT USAGE ON SCHEMA aoci_nulls_test TO aoci_nulls_reader`,
		`GRANT SELECT ON ALL TABLES IN SCHEMA aoci_nulls_test TO aoci_nulls_reader`,
	})
	defer execIntegrationSQL(t, admin, []string{
		`DROP SCHEMA aoci_nulls_test CASCADE`,
		`DROP ROLE aoci_nulls_reader`,
	})

	const env = "AOCI_TEST_POSTGRES_NULLS_DSN"
	t.Setenv(env, postgresqlUserDSN(t, adminDSN, role, password))
	source := dbevidence.SourceConfig{
		SourceID: "pgnulls", Engine: dbevidence.EnginePostgreSQL, Database: "postgres",
		Namespaces: []string{"aoci_nulls_test"}, CredentialEnv: env, Enabled: true,
	}
	collector := NewCollector()
	capture := func(t *testing.T) (dbevidence.SourceManifest, dbevidence.Snapshot, map[string][]byte) {
		t.Helper()
		manifest, snapshot, files, err := collector.Snapshot(context.Background(), source)
		if err != nil {
			t.Fatal(err)
		}
		return manifest, snapshot, files
	}

	root := t.TempDir()
	manifest, first, files := capture(t)
	baseline, baselineBytes := acceptRealSnapshot(t, root, manifest, first, files)

	for _, tc := range []struct {
		table string
		drop  string
		add   string
	}{
		{
			"contacts",
			`ALTER TABLE aoci_nulls_test.contacts DROP CONSTRAINT uk`,
			`ALTER TABLE aoci_nulls_test.contacts ADD CONSTRAINT uk UNIQUE %s (tenant, email)`,
		},
		{
			"members",
			`DROP INDEX aoci_nulls_test.ix`,
			`CREATE UNIQUE INDEX ix ON aoci_nulls_test.members (tenant, email) INCLUDE (note) %s WHERE active`,
		},
	} {
		t.Run(tc.table, func(t *testing.T) {
			setMode := func(mode string) {
				t.Helper()
				execIntegrationSQL(t, admin, []string{tc.drop, fmt.Sprintf(tc.add, mode)})
			}
			setMode("NULLS DISTINCT")
			_, explicit, explicitFiles := capture(t)
			assertRepeatedSnapshotBytes(t, first, files, explicit, explicitFiles)

			setMode("NULLS NOT DISTINCT")
			manifest, updated, updatedFiles := capture(t)
			object := "database://pgnulls/aoci_nulls_test/" + tc.table
			report := dbevidence.CompareSnapshot(updated, baseline, true)
			if report.Summary != (dbevidence.DriftSummary{Changed: 1, Unchanged: 2}) || report.SourceIdentityChanged {
				t.Fatalf("expected one index change: %+v", report)
			}
			for _, item := range report.Items {
				if item.Status == "changed" && (item.ObjectRef != object || !reflect.DeepEqual(item.ChangedComponents, []string{"indexes"})) {
					t.Fatalf("unexpected drift: %+v", item)
				}
			}
			assertEvidenceContains(t, map[string][]byte{object: updatedFiles[object]}, `"nulls_not_distinct": true`)
			if err := dbevidence.WriteSnapshot(root, manifest, updated, updatedFiles); err != nil {
				t.Fatal(err)
			}
			_, loaded, exists, err := dbevidence.LoadSnapshot(root, source.SourceID)
			if err != nil || !exists || loaded.SourceSnapshotSHA256 != updated.SourceSnapshotSHA256 {
				t.Fatalf("reloading NULLS NOT DISTINCT snapshot: exists=%t, err=%v", exists, err)
			}

			setMode("")
			_, restored, restoredFiles := capture(t)
			assertRepeatedSnapshotBytes(t, first, files, restored, restoredFiles)
			assertBaselineUnchanged(t, root, baselineBytes)
		})
	}

	// PostgreSQL accepts NULLS NOT DISTINCT on a non-unique index and sets
	// indnullsnotdistinct, but the mode has no effect there. The capture must
	// succeed and stay byte-identical to the baseline.
	t.Run("non-unique", func(t *testing.T) {
		execIntegrationSQL(t, admin, []string{
			`DROP INDEX aoci_nulls_test.px`,
			`CREATE INDEX px ON aoci_nulls_test.tags (label) NULLS NOT DISTINCT`,
		})
		_, plain, plainFiles := capture(t)
		assertRepeatedSnapshotBytes(t, first, files, plain, plainFiles)
		assertBaselineUnchanged(t, root, baselineBytes)
	})
}

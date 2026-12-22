//go:build integration

package collect

import (
	"context"
	"database/sql"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"reflect"
	"strings"
	"testing"
)

func TestPostgreSQLRealCatalogCollectionAndDriftCheckLiteralLineEndings(t *testing.T) {
	adminDSN := postgresqlAdminDSN(t)
	password := randomCredential(t)
	readerDSN := postgresqlUserDSN(t, adminDSN, "aoci_check_reader", password)
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	execIntegrationSQL(t, admin, []string{
		`CREATE SCHEMA aoci_check_test`,
		`CREATE ROLE aoci_check_reader LOGIN PASSWORD '` + password + `'`,
		`CREATE TABLE aoci_check_test.messages (body text CONSTRAINT messages_body_check CHECK (body = E'first\nsecond'))`,
		`GRANT USAGE ON SCHEMA aoci_check_test TO aoci_check_reader`,
		`GRANT SELECT ON aoci_check_test.messages TO aoci_check_reader`,
	})
	defer execIntegrationSQL(t, admin, []string{
		`DROP SCHEMA aoci_check_test CASCADE`,
		`DROP ROLE aoci_check_reader`,
	})
	const credentialEnv = "AOCI_TEST_POSTGRES_CHECK_DSN"
	t.Setenv(credentialEnv, readerDSN)
	source := dbevidence.SourceConfig{SourceID: "pgcheck", Engine: dbevidence.EnginePostgreSQL, Database: "postgres", Namespaces: []string{"aoci_check_test"}, CredentialEnv: credentialEnv, Enabled: true}
	collector := NewCollector()
	ctx := context.Background()
	manifest, lf, files, err := collector.Snapshot(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	baseline, baselineBytes := acceptRealSnapshot(t, root, manifest, lf, files)
	for _, tc := range []struct {
		name, sqlLiteral, literal string
	}{
		{"crlf", `E'first\r\nsecond'`, "first\r\nsecond"},
		{"double-cr", `E'first\r\r\nsecond'`, "first\r\r\nsecond"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execIntegrationSQL(t, admin, []string{
				`ALTER TABLE aoci_check_test.messages DROP CONSTRAINT messages_body_check`,
				`ALTER TABLE aoci_check_test.messages ADD CONSTRAINT messages_body_check CHECK (body = ` + tc.sqlLiteral + `)`,
			})
			nextManifest, snapshot, files, err := collector.Snapshot(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			if err := dbevidence.WriteSnapshot(root, nextManifest, snapshot, files); err != nil {
				t.Fatalf("saving CHECK Evidence: %v", err)
			}
			_, loaded, exists, err := dbevidence.LoadSnapshot(root, source.SourceID)
			if err != nil || !exists || loaded.SourceSnapshotSHA256 != snapshot.SourceSnapshotSHA256 {
				t.Fatalf("reloading CHECK Evidence: exists=%t err=%v", exists, err)
			}
			drift := dbevidence.CompareSnapshot(snapshot, baseline, true)
			if drift.Summary != (dbevidence.DriftSummary{Changed: 1}) || drift.SourceIdentityChanged || snapshot.SourceSnapshotSHA256 == lf.SourceSnapshotSHA256 {
				t.Fatalf("changing CHECK literal line endings did not register as drift: %+v", drift)
			}
			if got := drift.Items[0].ChangedComponents; !reflect.DeepEqual(got, []string{"checks"}) {
				t.Fatalf("unexpected changed components: %v", got)
			}
			var table dbevidence.TableEvidence
			if err := decodeStrict(files["database://pgcheck/aoci_check_test/messages"], &table); err != nil {
				t.Fatal(err)
			}
			if len(table.Checks) != 1 || !strings.Contains(table.Checks[0].Expression, tc.literal) {
				t.Fatalf("Evidence lost literal bytes: %+v", table.Checks)
			}
			assertBaselineUnchanged(t, root, baselineBytes)
		})
	}
}

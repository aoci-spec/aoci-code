//go:build integration

package collect

import (
	"context"
	"database/sql"
	"errors"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"testing"
)

func TestPostgreSQLRealCatalogCollectionAndDriftIncompleteIndexes(t *testing.T) {
	adminDSN := postgresqlAdminDSN(t)
	admin, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	password := randomCredential(t)

	execIntegrationSQL(t, admin, []string{
		`CREATE SCHEMA aoci_idx_state`,
		`CREATE ROLE aoci_idx_state_reader LOGIN PASSWORD '` + password + `'`,
		`CREATE TABLE aoci_idx_state.accounts (id integer)`,
		`INSERT INTO aoci_idx_state.accounts VALUES (1), (1)`,
		`CREATE TABLE aoci_idx_state.events (id integer) PARTITION BY RANGE (id)`,
		`CREATE TABLE aoci_idx_state.events_0 PARTITION OF aoci_idx_state.events FOR VALUES FROM (0) TO (100)`,
		`CREATE INDEX events_0_idx ON aoci_idx_state.events_0 (id)`,
		`CREATE TABLE aoci_idx_state.healthy (id integer PRIMARY KEY)`,
		`GRANT USAGE ON SCHEMA aoci_idx_state TO aoci_idx_state_reader`,
		`GRANT SELECT ON ALL TABLES IN SCHEMA aoci_idx_state TO aoci_idx_state_reader`,
	})
	defer execIntegrationSQL(t, admin, []string{
		`DROP SCHEMA aoci_idx_state CASCADE`,
		`DROP ROLE aoci_idx_state_reader`,
	})
	const env = "AOCI_TEST_POSTGRES_INDEX_STATE_DSN"
	t.Setenv(env, postgresqlUserDSN(t, adminDSN, "aoci_idx_state_reader", password))
	baseSource := dbevidence.SourceConfig{
		SourceID: "pgidxstate", Engine: dbevidence.EnginePostgreSQL, Database: "postgres",
		Namespaces: []string{"aoci_idx_state"}, CredentialEnv: env, Enabled: true,
	}
	collector := NewCollector()
	ctx := context.Background()

	for _, tc := range []struct {
		name, table, index, makeIncomplete string
		expectSQLState                     string
		repair                             []string
	}{
		{
			name: "failed_concurrent_build", table: "accounts", index: "accounts_idx",
			makeIncomplete: `CREATE UNIQUE INDEX CONCURRENTLY accounts_idx ON aoci_idx_state.accounts (id)`,
			expectSQLState: "23505",
			repair: []string{
				`TRUNCATE aoci_idx_state.accounts`,
				`REINDEX INDEX aoci_idx_state.accounts_idx`,
			},
		},
		{
			name: "unattached_partition_index", table: "events", index: "events_idx",
			makeIncomplete: `CREATE INDEX events_idx ON ONLY aoci_idx_state.events (id)`,
			repair: []string{
				`ALTER INDEX aoci_idx_state.events_idx ATTACH PARTITION aoci_idx_state.events_0_idx`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := baseSource
			source.IncludeTables = []string{tc.table}
			manifest, first, files, err := collector.Snapshot(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			baseline, baselineBytes := acceptRealSnapshot(t, root, manifest, first, files)

			_, err = admin.ExecContext(ctx, tc.makeIncomplete)
			if tc.expectSQLState != "" {
				var state interface{ SQLState() string }
				if !errors.As(err, &state) || state.SQLState() != tc.expectSQLState {
					t.Fatalf("expected index build to fail with SQLSTATE %s, got %v", tc.expectSQLState, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}

			err = assertSourceErrorCode(t, collector, source, "unsupported_catalog_feature")
			var sourceErr *dbevidence.SourceError
			if !errors.As(err, &sourceErr) ||
				sourceErr.Op != "catalog_query_indexes_index_state" ||
				sourceErr.Object != "aoci_idx_state."+tc.table+" ("+tc.index+")" {
				t.Fatalf("incomplete index was not identified: %+v", sourceErr)
			}
			_, saved, exists, err := dbevidence.LoadSnapshot(root, source.SourceID)
			if err != nil || !exists || saved.SourceSnapshotSHA256 != first.SourceSnapshotSHA256 {
				t.Fatalf("incomplete index changed saved Evidence: exists=%t err=%v", exists, err)
			}
			assertBaselineUnchanged(t, root, baselineBytes)

			healthy := baseSource
			healthy.IncludeTables = []string{"healthy"}
			if _, snapshot, _, err := collector.Snapshot(ctx, healthy); err != nil || len(snapshot.Tables) != 1 {
				t.Fatalf("index on unselected table blocked collection: %v", err)
			}

			execIntegrationSQL(t, admin, tc.repair)
			_, fixed, _, err := collector.Snapshot(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			drift := dbevidence.CompareSnapshot(fixed, baseline, true)
			if drift.Summary != (dbevidence.DriftSummary{Changed: 1}) || len(drift.Items) != 1 ||
				len(drift.Items[0].ChangedComponents) != 1 || drift.Items[0].ChangedComponents[0] != "indexes" {
				t.Fatalf("expected index-only drift after repair: %+v", drift)
			}
		})
	}
}

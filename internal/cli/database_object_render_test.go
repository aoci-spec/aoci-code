package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/textassets"
	"github.com/spf13/cobra"
)

func TestDatabaseCatalogObjectOutput(t *testing.T) {
	previous := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(previous) })
	for _, locale := range []string{"en-US", "zh-CN"} {
		t.Run(locale, func(t *testing.T) {
			if err := textassets.SetActiveLocale(locale); err != nil {
				t.Fatal(err)
			}
			for _, fixture := range []struct {
				name, ddl, want string
			}{
				{"sqlite_newline", "CREATE TABLE \"audit.ix)\nfixture\" (id INTEGER PRIMARY KEY) WITHOUT ROWID", `"audit.ix)\nfixture"`},
				{"sqlite_han", "CREATE TABLE \"客户 表\" (id INTEGER PRIMARY KEY) WITHOUT ROWID", `"客户 表"`},
				{"sqlite_empty", `CREATE TABLE "" (id INTEGER PRIMARY KEY) WITHOUT ROWID`, `""`},
				{"mysql_han", "", "分区表"},
			} {
				t.Run(fixture.name, func(t *testing.T) {
					var run func(bool) (string, string, int)
					op := "catalog_query_sqlite_table_options"
					if fixture.ddl == "" {
						op = "catalog_query_partitions_mysql_subpartition"
						// The MySQL partition collector passes the raw catalog
						// table name through SourceError.Object.
						err := databaseSourceExitError(&dbevidence.SourceError{
							SourceID: "primary", Code: "unsupported_catalog_feature", Op: op, Object: fixture.want,
						})
						run = func(jsonMode bool) (string, string, int) {
							var stdout, stderr bytes.Buffer
							code := finishBufferedExecution(err, jsonMode, nil, nil, &stdout, &stderr)
							return stdout.String(), stderr.String(), code
						}
					} else {
						root := databaseCLIRepo(t)
						db, err := sql.Open("sqlite3", filepath.Join(root, "fixture.db"))
						if err != nil {
							t.Fatal(err)
						}
						_, err = db.Exec(fixture.ddl)
						_ = db.Close()
						if err != nil {
							t.Fatal(err)
						}
						cfg, err := config.LoadBase(root)
						if err != nil {
							t.Fatal(err)
						}
						cfg.Locale = locale
						cfg.DatabaseSources = []dbevidence.SourceConfig{{SourceID: "primary", Engine: dbevidence.EngineSQLite, Path: "fixture.db", Enabled: true}}
						if err := config.Save(root, cfg); err != nil {
							t.Fatal(err)
						}
						run = func(jsonMode bool) (string, string, int) {
							args := []string{"database", "snapshot", "--source", "primary"}
							if jsonMode {
								args = append(args, "--json")
							}
							return runCLI(t, root, args...)
						}
					}
					plainOut, plainErr, plainCode := run(false)
					jsonOut, jsonErr, jsonCode := run(true)
					var envelope cliJSONErrorEnvelope
					if err := json.Unmarshal([]byte(jsonOut), &envelope); err != nil || jsonErr != "" || plainOut != "" ||
						plainCode != ExitInternal || jsonCode != ExitInternal || envelope.ErrorCode != "database_unsupported_catalog_feature" {
						t.Fatalf("invalid CLI failure envelope: text=%q JSON=%q JSON stderr=%q", plainErr, jsonOut, jsonErr)
					}
					prefix := "Database source "
					if locale == "zh-CN" {
						prefix = "数据库source "
					}
					for _, message := range []string{plainErr, envelope.Message} {
						if !strings.Contains(message, prefix) || !strings.Contains(message, "operation="+op) ||
							!strings.Contains(message, "object="+fixture.want) {
							t.Errorf("missing localized template or object in %q", message)
						}
					}
					if strings.Count(plainErr, "\n") != 1 || strings.ContainsAny(envelope.Message, "\r\n") {
						t.Errorf("object split the diagnostic: text=%q JSON message=%q", plainErr, envelope.Message)
					}
				})
			}
		})
	}
}

func TestDatabaseVerifyIncompleteIndexOutput(t *testing.T) {
	previousLocale, previousJSON := textassets.ActiveLocale(), flagJSON
	t.Cleanup(func() {
		_ = textassets.SetActiveLocale(previousLocale)
		flagJSON = previousJSON
	})

	for _, localized := range []struct {
		locale   string
		guidance []string
	}{
		{"en-US", []string{
			"CREATE INDEX CONCURRENTLY, REINDEX CONCURRENTLY, or DROP INDEX CONCURRENTLY",
			"wait for it to finish and run verify again",
			"After a failed create, drop and rebuild the invalid index",
			"drop a _ccnew leftover and run REINDEX CONCURRENTLY again",
			"A _ccold leftover only needs to be dropped because the rebuild succeeded",
			"The saved snapshot and baseline were not changed",
		}},
		{"zh-CN", []string{
			"CREATE INDEX CONCURRENTLY、REINDEX CONCURRENTLY 或 DROP INDEX CONCURRENTLY",
			"请等操作完成后重新运行 verify",
			"如果并发创建失败，请删除无效索引并重建",
			"留下 _ccnew，请删除该残留索引后再次运行 REINDEX CONCURRENTLY",
			"如果留下的是 _ccold，说明重建已成功，只需删除残留索引",
			"已保存的快照和基线未改动",
		}},
	} {
		t.Run(localized.locale, func(t *testing.T) {
			if err := textassets.SetActiveLocale(localized.locale); err != nil {
				t.Fatal(err)
			}
			for _, fixture := range []struct {
				name, operation string
				engine          dbevidence.Engine
				hint            bool
			}{
				{"postgresql_incomplete_index", "catalog_query_indexes_index_state", dbevidence.EnginePostgreSQL, true},
				{"opengauss_index_state", "catalog_query_indexes_index_state", dbevidence.EngineOpenGauss, false},
				{"postgresql_database_identity", "catalog_query_facts_database_identity", dbevidence.EnginePostgreSQL, false},
			} {
				t.Run(fixture.name, func(t *testing.T) {
					source := dbevidence.SourceConfig{SourceID: "primary", Engine: fixture.engine}
					sourceErr := &dbevidence.SourceError{
						Code: "unsupported_catalog_feature", Op: fixture.operation, Object: "public.users (users_idx)",
					}
					for _, jsonMode := range []bool{false, true} {
						flagJSON = jsonMode
						var actual, generic bytes.Buffer
						cmd := &cobra.Command{}
						cmd.SetOut(&generic)
						renderDatabaseSourceFailure(cmd, source, string(dbevidence.DriftSourceUnavailable), "database_unsupported_catalog_feature", ExitDrift)
						cmd.SetOut(&actual)
						err := renderDatabaseVerifySourceUnavailable(cmd, source, sourceErr)
						if exit, ok := err.(*ExitError); !ok || exit.Code != ExitDrift {
							t.Fatalf("verify error = %v, want exit %d", err, ExitDrift)
						}
						if jsonMode || !fixture.hint {
							if actual.String() != generic.String() {
								t.Fatalf("generic output changed: got %q, want %q", &actual, &generic)
							}
							continue
						}
						if !strings.HasPrefix(actual.String(), generic.String()) {
							t.Fatalf("missing status and error code in %q", &actual)
						}
						for _, want := range append([]string{"public.users (users_idx)"}, localized.guidance...) {
							if !strings.Contains(actual.String(), want) {
								t.Errorf("missing %q in %q", want, &actual)
							}
						}
					}
				})
			}
		})
	}
}

func TestExitMessageLocaleInferenceStillHandlesUntranslatedDiagnostics(t *testing.T) {
	previous := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(previous) })
	for _, fixture := range []struct{ locale, foreign, fact string }{
		{"en-US", "无法访问 /tmp/aoci/config.json", "/tmp/aoci/config.json"},
		{"zh-CN", "permission denied for /tmp/aoci/config.json", "/tmp/aoci/config.json"},
	} {
		t.Run(fixture.locale, func(t *testing.T) {
			if err := textassets.SetActiveLocale(fixture.locale); err != nil {
				t.Fatal(err)
			}
			text := localizedCLIErrorMessage(&ExitError{Code: ExitConfig, Msg: fixture.foreign}, ExitConfig)
			if strings.Contains(text, fixture.foreign) || !strings.Contains(text, fixture.fact) ||
				!localeDiagnosticMatchesActiveLocale(text) {
				t.Fatalf("untranslated error was not localized with its facts: %q", text)
			}
		})
	}
}

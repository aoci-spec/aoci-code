package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/databasebootstrap"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/testkit"
)

func TestDatabaseSourceCLIStoresOnlyEnvironmentNameAndDoesNotConnect(t *testing.T) {
	root := databaseCLIRepo(t)
	t.Setenv("AOCI_DB_PRIMARY_DSN", "postgres://secret-user:secret-password@secret-host/app")
	args := []string{"--repo", root, "--json", "database", "source", "add",
		"--source-id", "primary", "--engine", "postgresql", "--database-name", "app",
		"--namespace", "public", "--credential-env", "AOCI_DB_PRIMARY_DSN"}
	var stdout, stderr bytes.Buffer
	if code := executeCLI(args, &stdout, &stderr); code != ExitOK {
		t.Fatalf("source add failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	configBytes, err := os.ReadFile(config.FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"secret-user", "secret-password", "secret-host", "postgres://"} {
		if strings.Contains(string(configBytes), forbidden) || strings.Contains(stdout.String()+stderr.String(), forbidden) {
			t.Fatalf("source add leaked %q", forbidden)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := executeCLI([]string{"--repo", root, "--json", "database", "source", "list"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("source list failed: %d %s", code, stderr.String())
	}
	var listed struct {
		Sources         []dbevidence.SourceConfig `json:"sources"`
		CredentialSaved bool                      `json:"credential_saved"`
		NetworkAccessed bool                      `json:"network_accessed"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sources) != 1 || listed.CredentialSaved || listed.NetworkAccessed || listed.Sources[0].CredentialEnv != "AOCI_DB_PRIMARY_DSN" {
		t.Fatalf("bad source list: %+v", listed)
	}
}

func TestDatabaseSourceCLIDefaultsCredentialReferenceAndReportsAccessPlan(t *testing.T) {
	root := databaseCLIRepo(t)
	var stdout, stderr bytes.Buffer
	args := []string{"--repo", root, "--json", "database", "source", "add",
		"--source-id", "orders-read", "--engine", "postgresql", "--database-name", "app", "--namespace", "public"}
	if code := executeCLI(args, &stdout, &stderr); code != ExitOK {
		t.Fatalf("source add failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	cfg, err := config.LoadBase(root)
	if err != nil || len(cfg.DatabaseSources) != 1 || cfg.DatabaseSources[0].CredentialEnv != "AOCI_DB_ORDERS_READ_DSN" {
		t.Fatalf("default access reference was not saved: cfg=%#v err=%v", cfg, err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := executeCLI([]string{"--repo", root, "--json", "database", "source", "access", "--source", "orders-read"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("access preflight failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var plan dbevidence.AccessPlan
	if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Status != dbevidence.AccessStatusActionRequired || plan.NetworkAccessed || plan.CredentialSaved || plan.BusinessDataRead {
		t.Fatalf("unexpected access plan: %#v", plan)
	}
	wantExample := dbevidence.ConnectionStringExample(dbevidence.EnginePostgreSQL)
	if plan.ConnectionStringExample != wantExample || !strings.Contains(plan.ActionHint, wantExample) || !strings.Contains(plan.ActionHint, "AOCI_DB_ORDERS_READ_DSN") {
		t.Fatalf("action_required JSON plan missing format example/hint: %#v", plan)
	}
}

func TestDatabaseSourceAccessIncludesLocalizedFormatHintWithoutLeakingSecrets(t *testing.T) {
	engines := []struct {
		engine    dbevidence.Engine
		sourceID  string
		envName   string
		namespace string
		secret    string
	}{
		{dbevidence.EnginePostgreSQL, "pg-main", "AOCI_DB_PG_MAIN_DSN", "public", "postgres://secret-pg-user:secret-pg-pass@secret-pg-host:5432/app"},
		{dbevidence.EngineMySQL, "mysql-main", "AOCI_DB_MYSQL_MAIN_DSN", "app", "secret-my-user:secret-my-pass@tcp(secret-my-host:3306)/app"},
		{dbevidence.EngineOpenGauss, "og-main", "AOCI_DB_OG_MAIN_DSN", "public", "opengauss://secret-og-user:secret-og-pass@secret-og-host:5432/app?sslmode=verify-full"},
	}

	for _, locale := range []struct {
		code       string
		hintMarker string
	}{
		{"en-US", "outside AOCI using this format"},
		{"zh-CN", "格式样例"},
	} {
		t.Run(locale.code, func(t *testing.T) {
			root := databaseCLIRepo(t)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Locale = locale.code
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			for _, tc := range engines {
				var stdout, stderr bytes.Buffer
				addArgs := []string{"--repo", root, "--json", "database", "source", "add",
					"--source-id", tc.sourceID, "--engine", string(tc.engine),
					"--database-name", "app", "--namespace", tc.namespace,
					"--credential-env", tc.envName}
				if code := executeCLI(addArgs, &stdout, &stderr); code != ExitOK {
					t.Fatalf("add %s: code=%d stderr=%s", tc.sourceID, code, stderr.String())
				}

				wantExample := dbevidence.ConnectionStringExample(tc.engine)

				for _, state := range []struct {
					name string
					set  bool
					val  string
				}{
					{"unset", false, ""},
					{"empty", true, ""},
					{"whitespace_only", true, " \t\n "},
				} {
					if state.set {
						t.Setenv(tc.envName, state.val)
					} else {
						prev, existed := os.LookupEnv(tc.envName)
						_ = os.Unsetenv(tc.envName)
						t.Cleanup(func() {
							if existed {
								_ = os.Setenv(tc.envName, prev)
							}
						})
					}

					// Human output on action_required
					stdout.Reset()
					stderr.Reset()
					if code := executeCLI([]string{"--repo", root, "database", "source", "access", "--source", tc.sourceID}, &stdout, &stderr); code != ExitOK {
						t.Fatalf("human access %s (%s): code=%d stderr=%s", tc.sourceID, state.name, code, stderr.String())
					}
					humanOut := stdout.String()
					if !strings.Contains(humanOut, locale.hintMarker) || !strings.Contains(humanOut, tc.envName) || !strings.Contains(humanOut, wantExample) {
						t.Fatalf("%s human access (%s) missing localized format hint for %s:\n%s", locale.code, state.name, tc.engine, humanOut)
					}

					// JSON output on action_required
					stdout.Reset()
					stderr.Reset()
					if code := executeCLI([]string{"--repo", root, "--json", "database", "source", "access", "--source", tc.sourceID}, &stdout, &stderr); code != ExitOK {
						t.Fatalf("json access %s (%s): code=%d stderr=%s", tc.sourceID, state.name, code, stderr.String())
					}
					var plan dbevidence.AccessPlan
					if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil {
						t.Fatalf("decode access json: %v\n%s", err, stdout.String())
					}
					if plan.Status != dbevidence.AccessStatusActionRequired ||
						plan.ConnectionStringExample != wantExample ||
						!strings.Contains(plan.ActionHint, locale.hintMarker) ||
						!strings.Contains(plan.ActionHint, tc.envName) ||
						!strings.Contains(plan.ActionHint, wantExample) {
						t.Fatalf("%s json access (%s) missing format hint for %s: %#v", locale.code, state.name, tc.engine, plan)
					}
				}

				// When credential is set: ready, no hint, and never leak the secret value.
				t.Setenv(tc.envName, tc.secret)
				for _, jsonMode := range []bool{false, true} {
					stdout.Reset()
					stderr.Reset()
					args := []string{"--repo", root}
					if jsonMode {
						args = append(args, "--json")
					}
					args = append(args, "database", "source", "access", "--source", tc.sourceID)
					if code := executeCLI(args, &stdout, &stderr); code != ExitOK {
						t.Fatalf("ready access %s (json=%t): code=%d stderr=%s", tc.sourceID, jsonMode, code, stderr.String())
					}
					combined := stdout.String() + stderr.String()
					for _, secretPart := range []string{tc.secret, "secret-pg-", "secret-my-", "secret-og-"} {
						if strings.Contains(combined, secretPart) {
							t.Fatalf("ready access leaked %q:\n%s", secretPart, combined)
						}
					}
					if jsonMode {
						var readyPlan dbevidence.AccessPlan
						if err := json.Unmarshal(stdout.Bytes(), &readyPlan); err != nil {
							t.Fatal(err)
						}
						if readyPlan.Status != dbevidence.AccessStatusReady || readyPlan.ConnectionStringExample != "" || readyPlan.ActionHint != "" {
							t.Fatalf("ready json plan must not include action_required hint: %#v", readyPlan)
						}
					} else if strings.Contains(stdout.String(), wantExample) {
						t.Fatalf("ready human output should not print action_required format hint:\n%s", stdout.String())
					}
				}
			}
		})
	}
}

func TestDatabaseSourceCLIAcceptsCanonicalOpenGaussEngine(t *testing.T) {
	root := databaseCLIRepo(t)
	var stdout, stderr bytes.Buffer
	args := []string{"--repo", root, "--json", "database", "source", "add",
		"--source-id", "warehouse", "--engine", "opengauss", "--database-name", "analytics"}
	if code := executeCLI(args, &stdout, &stderr); code != ExitOK {
		t.Fatalf("openGauss source add failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.DatabaseSources) != 1 || cfg.DatabaseSources[0].Engine != dbevidence.EngineOpenGauss ||
		len(cfg.DatabaseSources[0].Namespaces) != 1 || cfg.DatabaseSources[0].Namespaces[0] != "public" {
		t.Fatalf("canonical openGauss source was not stored: %+v", cfg.DatabaseSources)
	}
}

func TestDatabaseSourceCLIStoresSQLitePathWithoutCredentials(t *testing.T) {
	root := databaseCLIRepo(t)
	var stdout, stderr bytes.Buffer
	add := []string{"--repo", root, "--json", "database", "source", "add",
		"--source-id", "local", "--engine", "sqlite", "--path", "data/app.db"}
	if code := executeCLI(add, &stdout, &stderr); code != ExitOK {
		t.Fatalf("SQLite source add failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	cfg, err := config.LoadBase(root)
	if err != nil || len(cfg.DatabaseSources) != 1 || cfg.DatabaseSources[0].Path != "data/app.db" ||
		cfg.DatabaseSources[0].CredentialEnv != "" || cfg.DatabaseSources[0].Database != "" {
		t.Fatalf("bad SQLite source: cfg=%+v err=%v", cfg, err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := executeCLI([]string{"--repo", root, "--json", "database", "source", "list"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("SQLite source list failed: code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"path": "data/app.db"`) || strings.Contains(stdout.String(), `"credential_env"`) {
		t.Fatalf("SQLite source list exposed server-only configuration: %s", stdout.String())
	}
	for _, command := range []string{"access", "inspect"} {
		stdout.Reset()
		stderr.Reset()
		args := []string{"--repo", root, "--json", "database", "source", command, "--source", "local"}
		want := ExitInternal
		if command == "access" {
			want = ExitOK
		}
		if code := executeCLI(args, &stdout, &stderr); code != want {
			t.Fatalf("SQLite %s: code=%d stdout=%s stderr=%s", command, code, stdout.String(), stderr.String())
		}
	}
	for _, command := range []string{"snapshot", "verify"} {
		stdout.Reset()
		stderr.Reset()
		args := []string{"--repo", root, "--json", "database", command, "--source", "local"}
		want := ExitInternal
		if command == "verify" {
			want = ExitDrift
		}
		if code := executeCLI(args, &stdout, &stderr); code != want || !strings.Contains(stdout.String()+stderr.String(), "database_connection_failed") {
			t.Fatalf("SQLite %s did not report the missing file: code=%d stdout=%s stderr=%s", command, code, stdout.String(), stderr.String())
		}
	}
}

func TestSQLiteCLIInspectSnapshotBaselineAndDrift(t *testing.T) {
	root := databaseCLIRepo(t)
	db, err := sql.Open("sqlite3", filepath.Join(root, "explicit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO users(name) VALUES ('business_row_sentinel');`); err != nil {
		t.Fatal(err)
	}
	run := func(want int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		if code := executeCLI(append([]string{"--repo", root, "--json", "database"}, args...), &out, &stderr); code != want {
			t.Fatalf("%v: code=%d want=%d stdout=%s stderr=%s", args, code, want, out.String(), stderr.String())
		}
		return out.String()
	}
	run(ExitOK, "source", "add", "--source-id", "local", "--engine", "sqlite", "--path", "explicit.db")
	var access dbevidence.AccessPlan
	if err := json.Unmarshal([]byte(run(ExitOK, "source", "access", "--source", "local")), &access); err != nil || access.Provider != "file" || access.Reference != "explicit.db" {
		t.Fatalf("file access: %+v %v", access, err)
	}
	var inspection dbevidence.Inspection
	if err := json.Unmarshal([]byte(run(ExitOK, "source", "inspect", "--source", "local")), &inspection); err != nil || inspection.VisibleTables != 1 {
		t.Fatalf("inspect: %+v %v", inspection, err)
	}
	var snapshot databaseSnapshotResult
	if err := json.Unmarshal([]byte(run(ExitOK, "snapshot", "--source", "local")), &snapshot); err != nil {
		t.Fatal(err)
	}
	run(ExitDrift, "verify", "--source", "local")
	run(ExitOK, "baseline", "accept", "--source", "local", "--snapshot-sha", snapshot.SourceSnapshotSHA256)
	run(ExitOK, "verify", "--source", "local")
	if _, err := db.Exec(`ALTER TABLE users ADD COLUMN email TEXT`); err != nil {
		t.Fatal(err)
	}
	var drift dbevidence.DriftReport
	if err := json.Unmarshal([]byte(run(ExitDrift, "verify", "--source", "local")), &drift); err != nil || drift.Summary.Changed != 1 || drift.BusinessDataRead {
		t.Fatalf("drift: %+v %v", drift, err)
	}

	// A symlinked Evidence Baseline is refused for what it is, not as a
	// snapshot mismatch, and re-accepting cannot repair it (rv100).
	if runtime.GOOS != "windows" {
		var fresh databaseSnapshotResult
		if err := json.Unmarshal([]byte(run(ExitOK, "snapshot", "--source", "local")), &fresh); err != nil {
			t.Fatal(err)
		}
		baselinePath := dbevidence.BaselinePath(root)
		if err := os.Rename(baselinePath, baselinePath+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Base(baselinePath)+".real", baselinePath); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code := executeCLI([]string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "local", "--snapshot-sha", fresh.SourceSnapshotSHA256}, &out, &stderr)
		if code != ExitInvalid || !strings.Contains(out.String()+stderr.String(), "database_evidence_baseline_invalid") ||
			strings.Contains(out.String()+stderr.String(), "database_snapshot_binding_mismatch") {
			t.Fatalf("symlinked Baseline accept: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
		if err := os.Remove(baselinePath); err != nil {
			t.Fatal(err)
		}
		run(ExitOK, "baseline", "accept", "--source", "local", "--snapshot-sha", fresh.SourceSnapshotSHA256)
	}
}

func TestDatabaseBaselineAcceptMapsLockAndWriteFailuresDistinctFromBindingMismatch(t *testing.T) {
	setup := func(t *testing.T) (string, string) {
		t.Helper()
		root := databaseCLIRepo(t)
		db, err := sql.Open("sqlite3", filepath.Join(root, "app.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY)`)
		closeErr := db.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("create sqlite db: exec=%v close=%v", err, closeErr)
		}
		var out, stderr bytes.Buffer
		if code := executeCLI([]string{"--repo", root, "--json", "database", "source", "add", "--source-id", "local", "--engine", "sqlite", "--path", "app.db"}, &out, &stderr); code != ExitOK {
			t.Fatalf("source add failed: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
		out.Reset()
		stderr.Reset()
		if code := executeCLI([]string{"--repo", root, "--json", "database", "snapshot", "--source", "local"}, &out, &stderr); code != ExitOK {
			t.Fatalf("snapshot failed: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
		var snap databaseSnapshotResult
		if err := json.Unmarshal(out.Bytes(), &snap); err != nil {
			t.Fatalf("decode snapshot: %v\n%s", err, out.String())
		}
		return root, snap.SourceSnapshotSHA256
	}

	t.Run("genuine_sha_mismatch_stays_binding_mismatch", func(t *testing.T) {
		root, _ := setup(t)
		var out, stderr bytes.Buffer
		code := executeCLI([]string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "local", "--snapshot-sha", strings.Repeat("0", 64)}, &out, &stderr)
		combined := out.String() + stderr.String()
		if code != ExitInvalid || !strings.Contains(combined, "database_snapshot_binding_mismatch") ||
			strings.Contains(combined, "database_evidence_write_failed") {
			t.Fatalf("genuine SHA mismatch: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
	})

	t.Run("held_index_lock_reports_write_failed", func(t *testing.T) {
		root, snapSHA := setup(t)
		lock, err := afs.AcquireIndexLock(root)
		if err != nil {
			t.Fatal(err)
		}
		released := false
		t.Cleanup(func() {
			if !released {
				_ = lock.Release()
			}
		})

		var out, stderr bytes.Buffer
		code := executeCLI([]string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "local", "--snapshot-sha", snapSHA}, &out, &stderr)
		combined := out.String() + stderr.String()
		if code != ExitInternal || !strings.Contains(combined, "database_evidence_write_failed") ||
			strings.Contains(combined, "database_snapshot_binding_mismatch") {
			t.Fatalf("lock conflict accept: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
		if _, statErr := os.Stat(dbevidence.BaselinePath(root)); !os.IsNotExist(statErr) {
			t.Fatalf("lock-failed accept must not create Baseline: statErr=%v", statErr)
		}

		if err := lock.Release(); err != nil {
			t.Fatal(err)
		}
		released = true

		out.Reset()
		stderr.Reset()
		if code := executeCLI([]string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "local", "--snapshot-sha", snapSHA}, &out, &stderr); code != ExitOK {
			t.Fatalf("accept after releasing lock failed: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
	})

	t.Run("readonly_aoci_dir_reports_write_failed", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX directory chmod 0555 does not block writes on Windows")
		}
		if os.Geteuid() == 0 {
			t.Skip("root ignores directory mode 0555")
		}
		root, snapSHA := setup(t)
		aociDir := filepath.Join(root, ".aoci")
		if err := os.Chmod(aociDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(aociDir, 0o755) })

		var out, stderr bytes.Buffer
		code := executeCLI([]string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "local", "--snapshot-sha", snapSHA}, &out, &stderr)
		combined := out.String() + stderr.String()
		if code != ExitInternal || !strings.Contains(combined, "database_evidence_write_failed") ||
			strings.Contains(combined, "database_snapshot_binding_mismatch") {
			t.Fatalf("read-only .aoci dir accept: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}

		if err := os.Chmod(aociDir, 0o755); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		stderr.Reset()
		if code := executeCLI([]string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "local", "--snapshot-sha", snapSHA}, &out, &stderr); code != ExitOK {
			t.Fatalf("accept after restoring directory permissions failed: code=%d stdout=%s stderr=%s", code, out.String(), stderr.String())
		}
	})
}

func TestDatabaseCLIRejectsSnapshotAfterSourceReplacement(t *testing.T) {
	root := databaseCLIRepo(t)
	for _, name := range []string{"old.db", "new.db"} {
		db, err := sql.Open("sqlite3", filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY)`)
		closeErr := db.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("create %s: exec=%v close=%v", name, err, closeErr)
		}
	}

	run := func(want int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := executeCLI(append([]string{"--repo", root, "--json", "database"}, args...), &out, &stderr)
		if code != want {
			t.Fatalf("%v: code=%d want=%d stdout=%s stderr=%s", args, code, want, out.String(), stderr.String())
		}
		if want == ExitInvalid && !strings.Contains(out.String()+stderr.String(), "database_snapshot_selection_mismatch") {
			t.Fatalf("%v: missing selection mismatch error: stdout=%s stderr=%s", args, out.String(), stderr.String())
		}
		return out.String()
	}
	snapshotSHA := func() string {
		t.Helper()
		var snapshot databaseSnapshotResult
		err := json.Unmarshal([]byte(run(ExitOK, "snapshot", "--source", "local")), &snapshot)
		if err != nil || snapshot.SourceSnapshotSHA256 == "" {
			t.Fatalf("snapshot: %+v %v", snapshot, err)
		}
		return snapshot.SourceSnapshotSHA256
	}

	run(ExitOK, "source", "add", "--source-id", "local", "--engine", "sqlite", "--path", "old.db")
	oldSHA := snapshotSHA()
	run(ExitOK, "source", "add", "--source-id", "local", "--engine", "sqlite", "--path", "new.db", "--replace")
	run(ExitInvalid, "inventory", "--source", "local")
	run(ExitInvalid, "evidence", "bundle", "--source", "local", "--object", "database://local/main/users")
	run(ExitInvalid, "baseline", "accept", "--source", "local", "--snapshot-sha", oldSHA)
	if _, err := os.Stat(dbevidence.BaselinePath(root)); !os.IsNotExist(err) {
		t.Fatalf("rejected acceptance created a baseline: %v", err)
	}

	newSHA := snapshotSHA()
	run(ExitOK, "baseline", "accept", "--source", "local", "--snapshot-sha", newSHA)
	run(ExitOK, "inventory", "--source", "local")
	run(ExitOK, "evidence", "bundle", "--source", "local", "--object", "database://local/main/users")
}

func TestDatabaseSourceCLIStillRequiresServerDatabaseName(t *testing.T) {
	for _, extra := range [][]string{nil, {"--path", "data/app.db"}} {
		root := databaseCLIRepo(t)
		args := []string{"--repo", root, "--json", "database", "source", "add",
			"--source-id", "primary", "--engine", "postgresql"}
		args = append(args, extra...)
		var stdout, stderr bytes.Buffer
		if code := executeCLI(args, &stdout, &stderr); code != ExitConfig {
			t.Fatalf("server source without database name was accepted: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		cfg, err := config.LoadBase(root)
		if err != nil || len(cfg.DatabaseSources) != 0 {
			t.Fatalf("rejected source changed configuration: cfg=%+v err=%v", cfg, err)
		}
	}
}

func TestDatabaseSourceCLIRejectsUnknownAndOpenGaussAliases(t *testing.T) {
	for _, engine := range []string{"openGauss", "gaussdb", "open_gauss", "og", "postgres", "unknown"} {
		t.Run(engine, func(t *testing.T) {
			root := databaseCLIRepo(t)
			var stdout, stderr bytes.Buffer
			args := []string{"--repo", root, "--json", "database", "source", "add",
				"--source-id", "warehouse", "--engine", engine, "--database-name", "analytics"}
			if code := executeCLI(args, &stdout, &stderr); code != ExitConfig {
				t.Fatalf("engine %q was accepted: code=%d stdout=%s stderr=%s", engine, code, stdout.String(), stderr.String())
			}
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.DatabaseSources) != 0 {
				t.Fatalf("rejected engine %q changed configuration: %+v", engine, cfg.DatabaseSources)
			}
		})
	}
}

func TestDatabaseSourceCLIInvalidInputIsRedacted(t *testing.T) {
	root := databaseCLIRepo(t)
	secret := "postgres://secret-user:secret-password@secret-host/app"
	args := []string{"--repo", root, "--json", "database", "source", "add",
		"--source-id", secret, "--engine", "postgresql", "--database-name", "app",
		"--credential-env", secret}
	var stdout, stderr bytes.Buffer
	if code := executeCLI(args, &stdout, &stderr); code != ExitConfig {
		t.Fatalf("invalid source code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), secret) || strings.Contains(stdout.String()+stderr.String(), "secret-password") {
		t.Fatalf("invalid input leaked a credential-shaped value: stdout=%s stderr=%s", stdout.String(), stderr.String())
	}
}

func TestDatabaseVerifyReportsSourceUnavailableWithoutLeakingDSN(t *testing.T) {
	root := databaseCLIRepo(t)
	configureDatabaseCLISource(t, root)
	secret := "host=secret-host user=secret-user password=secret-password invalid-token"
	t.Setenv("AOCI_DB_PRIMARY_DSN", secret)
	var stdout, stderr bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "--json", "database", "verify", "--source", "primary"}, &stdout, &stderr); code != ExitDrift {
		t.Fatalf("verify code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var report dbevidence.DriftReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.SourceStatus != string(dbevidence.DriftSourceUnavailable) || report.BusinessDataRead || report.ErrorCode == "" {
		t.Fatalf("bad source unavailable report: %+v", report)
	}
	for _, forbidden := range []string{secret, "secret-host", "secret-user", "secret-password"} {
		if strings.Contains(stdout.String()+stderr.String(), forbidden) {
			t.Fatalf("verify leaked %q", forbidden)
		}
	}
}

func TestDatabaseBaselineCLIRequiresExplicitSnapshotBinding(t *testing.T) {
	root := databaseCLIRepo(t)
	configureDatabaseCLISource(t, root)
	manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	wrong := []string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "primary", "--snapshot-sha", strings.Repeat("0", 64)}
	if code := executeCLI(wrong, &stdout, &stderr); code != ExitInvalid {
		t.Fatalf("wrong binding code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(dbevidence.BaselinePath(root)); !os.IsNotExist(err) {
		t.Fatalf("wrong binding wrote Baseline: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	accept := []string{"--repo", root, "--json", "database", "baseline", "accept", "--source", "primary", "--snapshot-sha", snapshot.SourceSnapshotSHA256}
	if code := executeCLI(accept, &stdout, &stderr); code != ExitOK {
		t.Fatalf("accept failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	before, err := os.ReadFile(dbevidence.BaselinePath(root))
	if err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := executeCLI([]string{"--repo", root, "--json", "database", "inventory", "--source", "primary"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("inventory failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	after, _ := os.ReadFile(dbevidence.BaselinePath(root))
	if !bytes.Equal(before, after) {
		t.Fatal("inventory advanced the evidence Baseline")
	}
}

func TestAutoBaselineAcceptanceBootstrapsDatabaseWithoutMigrationOrCodeRewrite(t *testing.T) {
	root := databaseCLIRepo(t)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetAutomationMode(config.AutomationModeAuto); err != nil {
		t.Fatal(err)
	}
	cfg.DatabaseSources = []dbevidence.SourceConfig{{
		SourceID: "primary", Engine: dbevidence.EnginePostgreSQL, Database: "app",
		Namespaces: []string{"public"}, CredentialEnv: "AOCI_DB_PRIMARY_DSN", Enabled: true,
	}}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	rootText := cognition.RootManifestMarker + "\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: cli database bootstrap fixture\n#Global-Invariants: deterministic fixture\n" +
		"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=- state=enabled\n" +
		"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta state=enabled\n"
	metaText := cognition.MetaVolumeMarker + "\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n" +
		"#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n#Object-Kinds: code=file database=table\n" +
		"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n" +
		"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"
	codeText := cognition.CodeVolumeMarker + "\n===Go sources" + filepath.ToSlash(root) + "/===\nmain.go[CD7S]: F:run the CLI fixture | R:- | A:main | S:Execution remains deterministic\n"
	for rel, content := range map[string]string{"aoci.txt": rootText, "aoci.meta.txt": metaText, "aoci.code.txt": codeText, "main.go": "package main\n"} {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	codeBefore, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	state := baseline.NewBaseline(nil)
	for _, rel := range []string{"main.go", "aoci.code.txt"} {
		fingerprint, err := baseline.HashFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		state.Files[rel] = fingerprint
	}
	if err := baseline.Save(root, state); err != nil {
		t.Fatal(err)
	}
	manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	stdout := mustCLI(t, root, "--json", "database", "baseline", "accept", "--source", "primary", "--snapshot-sha", snapshot.SourceSnapshotSHA256)
	var result struct {
		DatabaseBootstrap *databasebootstrap.Result `json:"database_bootstrap"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.DatabaseBootstrap == nil || !result.DatabaseBootstrap.DatabaseReady || result.DatabaseBootstrap.DatabaseEntryCount != 0 {
		t.Fatalf("Database Bootstrap result missing: %s", stdout)
	}
	codeAfter, _ := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if !bytes.Equal(codeBefore, codeAfter) {
		t.Fatal("Database Bootstrap rewrote Code Cognition")
	}
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set.Volumes[cognition.ScopeDatabase] == nil {
		t.Fatalf("Database Cognition was not activated: set=%#v err=%v", set, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(root, ".aoci", "transactions", "migration-*.json")); len(matches) != 0 {
		t.Fatalf("Database Bootstrap entered Migration: %v", matches)
	}
}

func TestDatabaseEvidenceBundleContainsFactsButNoSemanticCandidate(t *testing.T) {
	root := databaseCLIRepo(t)
	configureDatabaseCLISource(t, root)
	manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	objectRef := snapshot.Tables[0].ObjectRef
	indexText := "#AOCI-CLI Complete Index\n===Root/" + filepath.ToSlash(root) + "/===\n" +
		"main.go[CRT9T]: F:run fixture | R:" + objectRef + " | A:main | S:-\n"
	if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(indexText), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"--repo", root, "--json", "database", "evidence", "bundle", "--source", "primary", "--object", objectRef}
	if code := executeCLI(args, &stdout, &stderr); code != ExitOK {
		t.Fatalf("bundle failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var bundle dbevidence.EvidenceBundle
	if err := json.Unmarshal(stdout.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	if bundle.SemanticCandidateIncluded || bundle.ReadyFor != "model_authored_table_fras" || len(bundle.CodeEvidenceRefs) != 1 || bundle.CodeEvidenceRefs[0] != "main.go" {
		t.Fatalf("bad evidence bundle: %+v", bundle)
	}
	for _, forbidden := range []string{`"tags"`, `"suggested_f"`, `"suggested_r"`, `"suggested_a"`, `"suggested_s"`} {
		if strings.Contains(stdout.String(), forbidden) {
			t.Fatalf("bundle contained generated semantic field %s", forbidden)
		}
	}

	// Omitting --source infers the source ID from a canonical database:// ref.
	stdout.Reset()
	stderr.Reset()
	inferredArgs := []string{"--repo", root, "--json", "database", "evidence", "bundle", "--object", objectRef}
	if code := executeCLI(inferredArgs, &stdout, &stderr); code != ExitOK {
		t.Fatalf("bundle without --source failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var inferred dbevidence.EvidenceBundle
	if err := json.Unmarshal(stdout.Bytes(), &inferred); err != nil {
		t.Fatal(err)
	}
	if inferred.TableEvidenceSHA256 != bundle.TableEvidenceSHA256 || inferred.ObjectRef != objectRef {
		t.Fatalf("inferred bundle mismatch: got=%+v want=%+v", inferred, bundle)
	}

	// Omitting --source with a non-canonical --object still fails with database_source_required.
	stdout.Reset()
	stderr.Reset()
	invalidArgs := []string{"--repo", root, "--json", "database", "evidence", "bundle", "--object", "not-a-canonical-ref"}
	if code := executeCLI(invalidArgs, &stdout, &stderr); code != ExitConfig || !strings.Contains(stdout.String(), "database_source_required") {
		t.Fatalf("expected database_source_required, got code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}

func TestDatabaseHelpFollowsBothOfficialLocales(t *testing.T) {
	for _, test := range []struct {
		locale string
		want   string
	}{
		{"en-US", "Explicit database schema evidence workflows with read-only database access"},
		{"zh-CN", "显式的数据库Schema证据工作流(对数据库只读)"},
	} {
		t.Run(test.locale, func(t *testing.T) {
			root := databaseCLIRepo(t)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Locale = test.locale
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := executeCLI([]string{"--repo", root, "database", "--help"}, &stdout, &stderr); code != ExitOK {
				t.Fatalf("help failed: code=%d stderr=%s", code, stderr.String())
			}
			if !strings.Contains(stdout.String(), test.want) {
				t.Fatalf("database help is not localized for %s: %s", test.locale, stdout.String())
			}
		})
	}
}

func TestDatabaseBootstrapErrorKeepsOuterCodeAndAddsSafeDiagnostic(t *testing.T) {
	for _, locale := range []string{"en-US", "zh-CN"} {
		t.Run(locale, func(t *testing.T) {
			root := databaseCLIRepo(t)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Locale = locale
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := executeCLI([]string{"--repo", root, "--json", "database", "cognition", "bootstrap"}, &stdout, &stderr)
			if code != ExitInvalid || stderr.Len() != 0 {
				t.Fatalf("bootstrap error transport changed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
			}
			var envelope struct {
				ErrorCode string                       `json:"error_code"`
				Message   string                       `json:"message"`
				Details   databasebootstrap.Diagnostic `json:"details"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.ErrorCode != "database_bootstrap_stopped" ||
				envelope.Details.CauseCode != "database_bootstrap_layout_invalid" ||
				envelope.Details.SafeNextAction != "review_database_cognition_findings" {
				t.Fatalf("bootstrap diagnostic missing: %#v", envelope)
			}
			for _, token := range []string{envelope.Details.CauseCode, envelope.Details.SafeNextAction} {
				if !strings.Contains(envelope.Message, token) {
					t.Fatalf("localized message omitted %q: %s", token, envelope.Message)
				}
			}
		})
	}
}

func TestDatabaseSourceErrorShowsPlainCatalogObject(t *testing.T) {
	const op = "catalog_query_sqlite_table_options"
	const object = "accounts"
	err := databaseSourceExitError(&dbevidence.SourceError{
		SourceID: "ogtemp", Code: "unsupported_catalog_feature", Op: op, Object: object,
	})
	exit, ok := err.(*ExitError)
	if !ok || exit.Code != ExitInternal || exit.MachineCode != "database_unsupported_catalog_feature" ||
		!strings.Contains(exit.Msg, "operation="+op) || !strings.Contains(exit.Msg, "object="+object) {
		t.Fatalf("CLI error must display the catalog operation and object: %v", err)
	}
}

func TestDatabaseCredentialMissingGuidanceIsSafeAndLocalized(t *testing.T) {
	tests := []struct {
		locale string
		want   []string
	}{
		{locale: "en-US", want: []string{"outside the Agent conversation", "Host's inherited environment", "relaunch the Host only if", "Never paste the credential value"}},
		{locale: "zh-CN", want: []string{"Agent对话", "Host的继承环境", "仅当当前Host无法刷新", "不要把凭据值粘贴"}},
	}
	for _, test := range tests {
		t.Run(test.locale, func(t *testing.T) {
			root := databaseCLIRepo(t)
			configureDatabaseCLISource(t, root)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Locale = test.locale
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AOCI_DB_PRIMARY_DSN", "")
			var stdout, stderr bytes.Buffer
			code := executeCLI([]string{"--repo", root, "--json", "database", "source", "inspect", "--source", "primary"}, &stdout, &stderr)
			if code != ExitConfig || stderr.Len() != 0 {
				t.Fatalf("missing credential transport changed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
			}
			var envelope struct {
				ErrorCode string `json:"error_code"`
				Message   string `json:"message"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.ErrorCode != "database_credential_env_missing" {
				t.Fatalf("wrong missing credential code: %#v", envelope)
			}
			for _, want := range test.want {
				if !strings.Contains(envelope.Message, want) {
					t.Fatalf("credential guidance omitted %q: %s", want, envelope.Message)
				}
			}
			for _, forbidden := range []string{"postgres://", "password=", "secret-value"} {
				if strings.Contains(stdout.String()+stderr.String(), forbidden) {
					t.Fatalf("credential guidance leaked %q", forbidden)
				}
			}
		})
	}
}

func TestDatabaseCognitionStatusIsOfflineAndNoConfigurationHasNoDebt(t *testing.T) {
	root := databaseCLIRepo(t)
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	indexText := "#AOCI-CLI Complete Index\n===Root/" + filepath.ToSlash(root) + "/===\nmain.go[CRT9T]: F:run fixture | R:- | A:main | S:-\n"
	if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(indexText), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "--json", "database", "cognition", "status"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("status failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var report struct {
		ConfiguredSources int  `json:"configured_sources"`
		CognitionCurrent  bool `json:"cognition_current"`
		NetworkAccessed   bool `json:"network_accessed"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.ConfiguredSources != 0 || !report.CognitionCurrent || report.NetworkAccessed {
		t.Fatalf("no-config status created debt or network access: %+v", report)
	}
}

func TestDatabaseCognitionStatusUsesSharedBootstrapAction(t *testing.T) {
	root := scopeActivationFixture(t)
	configureDatabaseCLISource(t, root)
	manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
		t.Fatal(err)
	}
	testkit.WriteFile(t, root, "main.go", "package main\n\nfunc main() {}\n")
	const action = "call_no_argument_aoci_maintain_for_current_machine_batch"
	out := mustCLI(t, root, "--json", "database", "cognition", "status")
	var report struct {
		NextAction         string `json:"next_action"`
		EvidenceTableCount int    `json:"evidence_table_count"`
		ConfiguredSources  int    `json:"configured_sources"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.NextAction != action || report.EvidenceTableCount != 1 || report.ConfiguredSources != 1 {
		t.Errorf("unexpected assessment: %+v", report)
	}
	if human := mustCLI(t, root, "database", "cognition", "status"); !strings.Contains(human, action) {
		t.Errorf("human status did not use the shared action: %s", human)
	}
}

func TestDatabaseAcceptanceDefersToSharedAction(t *testing.T) {
	for _, test := range []struct {
		name, action, instruction string
	}{
		{"missing_evidence", "snapshot_or_repair_evidence", "backup"},
		{"before_scan", "scan_to_establish_baseline", "aoci scan"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := scopeActivationFixture(t)
			configureDatabaseCLISource(t, root)
			if test.name == "before_scan" {
				if err := os.Remove(filepath.Join(root, ".aoci", "baseline.json")); err != nil {
					t.Fatal(err)
				}
			} else {
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				other := cfg.DatabaseSources[0]
				other.SourceID = "backup"
				cfg.DatabaseSources = append(cfg.DatabaseSources, other)
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				testkit.WriteFile(t, root, "main.go", "package main\n\nfunc main() {}\n")
			}
			manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
			if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
				t.Fatal(err)
			}
			accept := []string{"database", "baseline", "accept", "--source", "primary", "--snapshot-sha", snapshot.SourceSnapshotSHA256}
			out := mustCLI(t, root, append([]string{"--json"}, accept...)...)
			var report struct {
				Deferred databasebootstrap.Diagnostic `json:"database_bootstrap_deferred"`
			}
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err)
			}
			if report.Deferred.SafeNextAction != test.action {
				t.Errorf("accept did not name %s: %s", test.action, out)
			}
			if human := mustCLI(t, root, accept...); !strings.Contains(human, test.instruction) {
				t.Errorf("accept did not name %q: %s", test.instruction, human)
			}
		})
	}
}

func TestBootstrapRefusesUnbaselinedFormalCodeForBothEntrypoints(t *testing.T) {
	for _, mode := range []string{"explicit", "auto_accept"} {
		t.Run(mode, func(t *testing.T) {
			root := scopeActivationFixture(t)
			configureDatabaseCLISource(t, root)
			manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
			if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
				t.Fatal(err)
			}
			if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
				t.Fatal(err)
			}
			code, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
			if err != nil {
				t.Fatal(err)
			}
			testkit.WriteFile(t, root, "aoci.code.txt", strings.Replace(string(code), "run the deterministic CLI fixture", "run the edited CLI fixture", 1))
			before := map[string][]byte{}
			for _, path := range []string{"aoci.txt", "aoci.code.txt", "aoci.meta.txt", ".aoci/baseline.json"} {
				before[path], err = os.ReadFile(filepath.Join(root, path))
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "explicit" {
				out, _, status := runCLI(t, root, "--json", "database", "cognition", "bootstrap")
				if status != ExitInvalid || !strings.Contains(out, "database_bootstrap_code_governance_not_ready") {
					t.Errorf("explicit Bootstrap should stop: %d %s", status, out)
				}
			} else {
				out := mustCLI(t, root, "--json", "database", "baseline", "accept", "--source", "primary", "--snapshot-sha", snapshot.SourceSnapshotSHA256)
				if !strings.Contains(out, `"database_bootstrap_deferred"`) || !strings.Contains(out, "restore_formal_assets_from_one_commit") {
					t.Errorf("auto Bootstrap should defer to formal restore: %s", out)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); !os.IsNotExist(err) {
				t.Errorf("Bootstrap wrote a Database Volume: %v", err)
			}
			for path, contents := range before {
				after, err := os.ReadFile(filepath.Join(root, path))
				if err != nil || !bytes.Equal(after, contents) {
					t.Errorf("Bootstrap changed %s: %v", path, err)
				}
			}
		})
	}
}

// An accept that wrote its Evidence stays a success when the Code Baseline
// does not parse (a merge left conflict markers): Bootstrap is deferred to the
// restore governance names, never reported as a failed accept (rv87 N1).
func TestAutoAcceptDefersToRestoreWhenCodeBaselineIsUnreadable(t *testing.T) {
	root := scopeActivationFixture(t)
	configureDatabaseCLISource(t, root)
	manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	// Commit the aligned state so the restore the deferral names has a commit
	// to restore the formal assets from.
	testkit.InitGit(t, root)
	testkit.Commit(t, root, "aligned")
	testkit.WriteFile(t, root, ".aoci/baseline.json", "<<<<<<< ours\n")
	out, _, status := runCLI(t, root, "--json", "database", "baseline", "accept", "--source", "primary", "--snapshot-sha", snapshot.SourceSnapshotSHA256)
	if status != 0 {
		t.Fatalf("accept failed although its Evidence was written: %d %s", status, out)
	}
	var report struct {
		AcceptedTables int                           `json:"accepted_tables"`
		Deferred       *databasebootstrap.Diagnostic `json:"database_bootstrap_deferred"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.AcceptedTables != len(snapshot.Tables) || report.Deferred == nil ||
		report.Deferred.SafeNextAction != "restore_formal_assets_from_one_commit" {
		t.Errorf("accept did not defer to the formal restore: %s", out)
	}
	assertEvidenceAccepted(t, root, snapshot.SourceSnapshotSHA256)
	if _, err := os.Stat(filepath.Join(root, "aoci.database.txt")); !os.IsNotExist(err) {
		t.Errorf("Bootstrap wrote a Database Volume over an unreadable Baseline: %v", err)
	}
}

// A Baseline governance cannot read and cannot restore (here a directory in
// its place) stops the accept's Bootstrap as the hard error it is, and the
// failure still names the persisted Evidence (rv88).
func TestAutoAcceptReportsPersistedEvidenceWhenBootstrapStops(t *testing.T) {
	for _, mode := range []string{"baseline_is_directory"} {
		t.Run(mode, func(t *testing.T) {
			root := scopeActivationFixture(t)
			configureDatabaseCLISource(t, root)
			manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
			if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
				t.Fatal(err)
			}
			baselinePath := filepath.Join(root, ".aoci", "baseline.json")
			if err := os.Remove(baselinePath); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(baselinePath, 0o755); err != nil {
				t.Fatal(err)
			}
			out, _, status := runCLI(t, root, "--json", "database", "baseline", "accept", "--source", "primary", "--snapshot-sha", snapshot.SourceSnapshotSHA256)
			if status == 0 || strings.Contains(out, "restore_formal_assets_from_one_commit") {
				t.Errorf("an unrestorable Baseline must stop Bootstrap without a git restore: %d %s", status, out)
			}
			var failure struct {
				Details struct {
					SourceID    string `json:"accepted_source_id"`
					SnapshotSHA string `json:"accepted_source_snapshot_sha256"`
					Tables      int    `json:"accepted_tables"`
					BaselineRef string `json:"accepted_baseline_ref"`
				} `json:"details"`
			}
			if err := json.Unmarshal([]byte(out), &failure); err != nil || failure.Details.SnapshotSHA != snapshot.SourceSnapshotSHA256 ||
				failure.Details.Tables != len(snapshot.Tables) ||
				failure.Details.SourceID != "primary" || failure.Details.BaselineRef != ".aoci/database-baseline.json" {
				t.Errorf("the failure does not name the persisted Evidence: %s", out)
			}
			assertEvidenceAccepted(t, root, snapshot.SourceSnapshotSHA256)
		})
	}
}

func assertEvidenceAccepted(t *testing.T, root, snapshotSHA string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".aoci", "database-baseline.json"))
	if err != nil || !strings.Contains(string(data), snapshotSHA) {
		t.Errorf("the Evidence Baseline does not record %s: %v", snapshotSHA, err)
	}
}

func TestDatabaseCognitionHumanStatusShowsSourceBlocker(t *testing.T) {
	root := databaseCLIRepo(t)
	configureDatabaseCLISource(t, root)
	rootText := cognition.RootManifestMarker + "\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n" +
		"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=-\n" +
		"#Volume: id=database kind=database path=aoci.database.txt format=table-fras-v2 depends=meta\n"
	metaText := cognition.MetaVolumeMarker + "\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n" +
		"#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n#Object-Kinds: code=file database=table\n" +
		"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n" +
		"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"
	for name, text := range map[string]string{
		"aoci.txt": rootText, "aoci.meta.txt": metaText, "aoci.database.txt": cognition.DatabaseMarker + "\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "database", "cognition", "status"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("status failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	output := stdout.String()
	for _, want := range []string{"blocking_sources=1", "source_id=primary", "state=evidence_unavailable", "error_code=database_snapshot_missing", "network_accessed=false"} {
		if !strings.Contains(output, want) {
			t.Fatalf("human status hid source blocker %q: %s", want, output)
		}
	}
}

func databaseCLIRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	initCLITestGitRepository(t, root)
	cfg := config.DefaultConfig()
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte("#AOCI-CLI Complete Index\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func configureDatabaseCLISource(t *testing.T, root string) {
	t.Helper()
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DatabaseSources = []dbevidence.SourceConfig{{
		SourceID: "primary", Engine: dbevidence.EnginePostgreSQL, Database: "app",
		Namespaces: []string{"public"}, CredentialEnv: "AOCI_DB_PRIMARY_DSN", Enabled: true,
	}}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
}

func databaseCLIFixtureSnapshot(t *testing.T) (dbevidence.SourceManifest, dbevidence.Snapshot, map[string][]byte) {
	t.Helper()
	manifest := dbevidence.SourceManifest{
		Version: dbevidence.SourceManifestVersion, SourceID: "primary", Engine: dbevidence.EnginePostgreSQL,
		Database: "app", Namespaces: []string{"public"}, IncludeNamespaces: []string{},
		ExcludeNamespaces: []string{}, IncludeTables: []string{}, ExcludeTables: []string{},
		CaseSemantics: dbevidence.CaseSemantics{IdentifierCase: "preserve_quoted_fold_unquoted_lower"}, BusinessDataRead: false,
	}
	objectRef, _ := dbevidence.CanonicalObjectRef("primary", "public", "users")
	table := dbevidence.TableEvidence{
		Version: dbevidence.EvidenceVersion, ObjectRef: objectRef, Engine: dbevidence.EnginePostgreSQL,
		SourceID: "primary", Database: "app", Namespace: "public", Name: "users", Kind: "base_table",
		Columns:           []dbevidence.Column{{Ordinal: 1, Name: "id", NativeType: "bigint", CanonicalType: "bigint", Nullable: false}},
		UniqueConstraints: []dbevidence.KeyConstraint{}, ForeignKeys: []dbevidence.ForeignKey{}, Checks: []dbevidence.CheckConstraint{}, Indexes: []dbevidence.Index{},
	}
	snapshot, files, err := dbevidence.BuildSnapshot(manifest, []dbevidence.TableEvidence{table})
	if err != nil {
		t.Fatal(err)
	}
	return manifest, snapshot, files
}

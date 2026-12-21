package dbevidence

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	opengauss "gitcode.com/opengauss/openGauss-connector-go-pq"
	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	mongoOptions "go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestAccessPlanIsRedactedAndDoesNotOpenNetwork(t *testing.T) {
	source := SourceConfig{SourceID: "primary", Engine: EnginePostgreSQL, Database: "app",
		Namespaces: []string{"public"}, CredentialEnv: "AOCI_DB_PRIMARY_DSN", Enabled: true}
	secret := "postgres://secret-user:secret-password@secret-host/app"
	plan, err := InspectAccess(context.Background(), source, NewEnvironmentCredentialProvider(func(name string) string {
		if name != source.CredentialEnv {
			t.Fatalf("unexpected reference %q", name)
		}
		return secret
	}))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Version != AccessPlanVersion || plan.Status != AccessStatusReady ||
		plan.NextAction != AccessActionInspectSource || plan.NetworkAccessed || plan.CredentialSaved || plan.BusinessDataRead {
		t.Fatalf("unexpected access plan: %#v", plan)
	}
	encoded, _ := CanonicalJSON(plan)
	for _, forbidden := range []string{secret, "secret-user", "secret-password", "secret-host"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("access plan leaked %q", forbidden)
		}
	}
}

func TestAccessPlanReturnsOneActionWhenCredentialIsUnavailable(t *testing.T) {
	source := SourceConfig{SourceID: "primary", Engine: EngineMySQL, Database: "app",
		CredentialEnv: DefaultCredentialEnv("primary"), Enabled: true}
	plan, err := InspectAccess(context.Background(), source, NewEnvironmentCredentialProvider(func(string) string { return "" }))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != AccessStatusActionRequired || plan.NextAction != AccessActionProvideReadOnly ||
		plan.Reference != "AOCI_DB_PRIMARY_DSN" || plan.ConnectionStringExample != ConnectionStringExample(EngineMySQL) {
		t.Fatalf("unexpected missing-access plan: %#v", plan)
	}
}

func TestAccessPlanAttachesFormatExampleOnlyWhenActionRequired(t *testing.T) {
	for _, engine := range []Engine{EnginePostgreSQL, EngineMySQL, EngineOpenGauss} {
		source := SourceConfig{
			SourceID:      "primary",
			Engine:        engine,
			Database:      "app",
			CredentialEnv: DefaultCredentialEnv("primary"),
			Enabled:       true,
		}
		for _, emptyCase := range []struct {
			name string
			set  bool
			val  string
		}{
			{"unset", false, ""},
			{"empty", true, ""},
			{"whitespace_only", true, " \t\r\n "},
		} {
			t.Run(string(engine)+"/"+emptyCase.name, func(t *testing.T) {
				if emptyCase.set {
					t.Setenv(source.CredentialEnv, emptyCase.val)
				} else {
					prev, existed := os.LookupEnv(source.CredentialEnv)
					_ = os.Unsetenv(source.CredentialEnv)
					t.Cleanup(func() {
						if existed {
							_ = os.Setenv(source.CredentialEnv, prev)
						}
					})
				}
				missing, err := InspectAccess(context.Background(), source, nil)
				if err != nil {
					t.Fatalf("%s %s: %v", engine, emptyCase.name, err)
				}
				if missing.Status != AccessStatusActionRequired || missing.ConnectionStringExample != ConnectionStringExample(engine) {
					t.Fatalf("%s %s plan = %#v, want example %q", engine, emptyCase.name, missing, ConnectionStringExample(engine))
				}
			})
		}

		ready, err := InspectAccess(context.Background(), source, NewEnvironmentCredentialProvider(func(string) string { return "secret-dsn" }))
		if err != nil {
			t.Fatalf("%s ready: %v", engine, err)
		}
		if ready.Status != AccessStatusReady || ready.ConnectionStringExample != "" {
			t.Fatalf("%s ready plan must omit format example: %#v", engine, ready)
		}

		source.Enabled = false
		disabled, err := InspectAccess(context.Background(), source, NewEnvironmentCredentialProvider(func(string) string { return "" }))
		if err != nil {
			t.Fatalf("%s disabled: %v", engine, err)
		}
		if disabled.Status != AccessStatusSourceDisabled || disabled.ConnectionStringExample != "" {
			t.Fatalf("%s disabled plan must omit format example: %#v", engine, disabled)
		}
	}

	sqlitePlan, err := InspectAccess(context.Background(), SourceConfig{
		SourceID: "local", Engine: EngineSQLite, Path: "data/app.db", Enabled: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sqlitePlan.ConnectionStringExample != "" {
		t.Fatalf("sqlite plan must omit server format example: %#v", sqlitePlan)
	}
}

func TestDefaultCredentialEnvIsDeterministic(t *testing.T) {
	if got := DefaultCredentialEnv("orders-read"); got != "AOCI_DB_ORDERS_READ_DSN" {
		t.Fatalf("unexpected default reference: %s", got)
	}
}

func TestConnectionStringExamplesAreDriverVerifiedAndDocumented(t *testing.T) {
	for _, engine := range []Engine{EngineSQLite, Engine("")} {
		if got := ConnectionStringExample(engine); got != "" {
			t.Fatalf("engine %q must not publish a server DSN example, got %q", engine, got)
		}
	}

	docsBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", "database-evidence.md"))
	if err != nil {
		t.Fatalf("read docs/database-evidence.md: %v", err)
	}
	docsText := string(docsBytes)

	replacePlaceholders := func(example, port string) string {
		replacer := strings.NewReplacer(
			"<user>", "reader",
			"<password>", "placeholder",
			"<host>", "db.example.test",
			"<port>", port,
			"<database>", "app",
			"<authdb>", "app",
		)
		return replacer.Replace(example)
	}

	cases := []struct {
		engine Engine
		port   string
		parse  func(string) error
	}{
		{
			engine: EnginePostgreSQL,
			port:   "5432",
			parse: func(dsn string) error {
				_, err := pgx.ParseConfig(dsn)
				return err
			},
		},
		{
			engine: EngineMySQL,
			port:   "3306",
			parse: func(dsn string) error {
				_, err := mysqlDriver.ParseDSN(dsn)
				return err
			},
		},
		{
			engine: EngineOpenGauss,
			port:   "5432",
			parse: func(dsn string) error {
				_, err := opengauss.ParseConfigStrict(dsn)
				return err
			},
		},
		{
			engine: EngineMongoDB,
			port:   "27017",
			parse: func(dsn string) error {
				return mongoOptions.Client().ApplyURI(dsn).Validate()
			},
		},
	}

	for _, tc := range cases {
		example := ConnectionStringExample(tc.engine)
		if example == "" {
			t.Fatalf("missing connection string example for %s", tc.engine)
		}
		for _, placeholder := range []string{"<user>", "<password>", "<host>", "<port>", "<database>"} {
			if !strings.Contains(example, placeholder) {
				t.Fatalf("%s example %q missing placeholder %s", tc.engine, example, placeholder)
			}
		}
		if err := tc.parse(replacePlaceholders(example, tc.port)); err != nil {
			t.Fatalf("%s example %q was rejected by its driver parser: %v", tc.engine, example, err)
		}
		if !strings.Contains(docsText, example) {
			t.Fatalf("docs/database-evidence.md does not contain canonical %s example %q", tc.engine, example)
		}
	}

	const targetAnchor = "connection-string-formats"
	if !markdownHasAnchor(docsText, targetAnchor) {
		t.Fatalf("docs/database-evidence.md is missing the heading for anchor #%s", targetAnchor)
	}

	targetPattern := regexp.MustCompile(`https://github\.com/aoci-spec/aoci-code/blob/([^/\s)\]]+)/docs/database-evidence\.md#` + regexp.QuoteMeta(targetAnchor))
	anyBlobPattern := regexp.MustCompile(`https://github\.com/aoci-spec/aoci-code/blob/([^/\s)\]]+)/`)
	for _, readme := range []string{"README.md", "README.zh-CN.md"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", readme))
		if err != nil {
			t.Fatalf("read %s: %v", readme, err)
		}
		text := string(raw)
		targetMatch := targetPattern.FindStringSubmatch(text)
		if targetMatch == nil {
			t.Fatalf("%s does not link to docs/database-evidence.md#%s", readme, targetAnchor)
		}
		linkTag := targetMatch[1]
		if linkTag == "main" {
			t.Fatalf("%s links to docs/database-evidence.md#%s on moving branch main instead of the README release tag", readme, targetAnchor)
		}
		allTags := anyBlobPattern.FindAllStringSubmatch(text, -1)
		if len(allTags) < 2 {
			t.Fatalf("%s has too few blob links (%d) to verify release-tag consistency", readme, len(allTags))
		}
		for _, match := range allTags {
			if match[1] != linkTag {
				t.Fatalf("%s database-evidence link uses tag %q, disagreeing with sibling blob link tag %q", readme, linkTag, match[1])
			}
		}
	}
	specBytes, err := os.ReadFile(filepath.Join("..", "..", "spec", "public", "aoci-database-evidence-v1.txt"))
	if err != nil {
		t.Fatalf("read spec/public/aoci-database-evidence-v1.txt: %v", err)
	}
	specText := string(specBytes)
	for _, token := range []string{
		AccessPlanVersion,
		"connection_string_example",
		"action_hint",
		"status=action_required",
		"status=ready",
		"unset or empty after trimming leading and trailing whitespace",
	} {
		if !strings.Contains(specText, token) {
			t.Fatalf("spec/public/aoci-database-evidence-v1.txt is missing %q", token)
		}
	}
}

func markdownHasAnchor(doc, anchor string) bool {
	heading := regexp.MustCompile(`(?m)^#{1,6}\s+(.+?)\s*$`)
	nonSlug := regexp.MustCompile(`[^a-z0-9\- ]+`)
	for _, match := range heading.FindAllStringSubmatch(doc, -1) {
		slug := strings.ToLower(strings.TrimSpace(match[1]))
		slug = nonSlug.ReplaceAllString(slug, "")
		slug = strings.ReplaceAll(slug, " ", "-")
		if slug == anchor {
			return true
		}
	}
	return false
}

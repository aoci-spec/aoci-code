package databasebootstrap

import (
	"errors"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// SQLite can feed a Database Volume only after its Evidence has been accepted.
func TestBootstrapRequiresSQLiteEvidence(t *testing.T) {
	root := codeOnlyFixture(t)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DatabaseSources = append(cfg.DatabaseSources, dbevidence.SourceConfig{SourceID: "local", Engine: dbevidence.EngineSQLite,
		Path: "data/app.db", Namespaces: []string{"main"}, Enabled: true})
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	preview, err := Prepare(root, time.Unix(1_700_000_000, 0))
	if !errors.Is(err, ErrNotReady) || preview != nil {
		t.Fatalf("Bootstrap ignored missing SQLite Evidence: %#v %v", preview, err)
	}
	if next := Diagnose(err).SafeNextAction; next != machinecontract.DatabaseCognitionActionSnapshotOrRepair {
		t.Fatalf("without Evidence Bootstrap must route to snapshot, got %s", next)
	}
}

// MongoDB can feed a Database Volume only after its Collection Evidence is accepted.
func TestBootstrapRequiresMongoDBEvidence(t *testing.T) {
	root := codeOnlyFixture(t)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DatabaseSources = []dbevidence.SourceConfig{{SourceID: "app", Engine: dbevidence.EngineMongoDB,
		Database: "app", CredentialEnv: "AOCI_DB_APP_URI", Enabled: true}}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	preview, err := Prepare(root, time.Unix(1_700_000_000, 0))
	if !errors.Is(err, ErrNotReady) || preview != nil {
		t.Fatalf("Bootstrap ignored missing MongoDB Evidence: %#v %v", preview, err)
	}
	if next := Diagnose(err).SafeNextAction; next != machinecontract.DatabaseCognitionActionSnapshotOrRepair {
		t.Fatalf("without MongoDB Evidence Bootstrap must route to snapshot, got %s", next)
	}
}

// Disabled sources leave nothing to collect: Bootstrap is not required.
func TestBootstrapIsNotRequiredWithoutAnEnabledCollectableSource(t *testing.T) {
	root := codeOnlyFixture(t)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DatabaseSources = []dbevidence.SourceConfig{
		{SourceID: "app", Engine: dbevidence.EngineMongoDB, Database: "app", CredentialEnv: "AOCI_DB_APP_URI", Enabled: false},
		{SourceID: "local", Engine: dbevidence.EngineSQLite, Path: "data/app.db", Namespaces: []string{"main"}, Enabled: false},
	}
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	preview, err := Prepare(root, time.Unix(1_700_000_000, 0))
	if preview != nil || err == nil || err.Error() != "database_bootstrap_not_required" {
		t.Fatalf("Bootstrap asked for work with no enabled collectable source: %#v %v", preview, err)
	}
	if next := Diagnose(err).SafeNextAction; next != machinecontract.DatabaseCognitionActionNoActionRequired {
		t.Fatalf("disabled sources must not require Bootstrap, got %s", next)
	}
}

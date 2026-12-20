package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigWriteGenerationGuardFailsClosedOnIncompatibleFutureSchema(t *testing.T) {
	root := t.TempDir()
	aociDir := filepath.Join(root, ".aoci")
	if err := os.MkdirAll(aociDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate a future v9.9.9 config that changed a known field's JSON type
	// while setting min_aoci_version. An older binary's Save must fail closed
	// and never overwrite the future configuration (T5-04).
	futureConfig := []byte("{\n  \"min_aoci_version\": \"v9.9.9\",\n  \"overview_delivery\": \"future-string-schema\"\n}\n")
	cfgPath := filepath.Join(aociDir, "config.json")
	if err := os.WriteFile(cfgPath, futureConfig, 0o644); err != nil {
		t.Fatal(err)
	}

	err := Save(root, DefaultConfig())
	if !errors.Is(err, ErrRepositoryGenerationUnsupported) {
		t.Fatalf("Save on future incompatible config must fail closed with ErrRepositoryGenerationUnsupported, got: %v", err)
	}
	after, readErr := os.ReadFile(cfgPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != string(futureConfig) {
		t.Fatalf("future config was overwritten:\ngot:\n%s\nwant:\n%s", after, futureConfig)
	}
}

func TestParseReleaseVersionRejectsMaxIntRC(t *testing.T) {
	if _, ok := ParseRequiredReleaseVersion("v0.2.4-rc9223372036854775807"); ok {
		t.Fatal("rc == math.MaxInt must be rejected so it cannot collide with final release sentinel")
	}
	if _, ok := ParseRequiredReleaseVersion("v0.2.4-rc1"); !ok {
		t.Fatal("valid rc1 must parse")
	}
}

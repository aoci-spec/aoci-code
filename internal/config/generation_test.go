package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/buildinfo"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestReleaseVersionOrderingMatchesUpgradeAxis(t *testing.T) {
	ordered := []string{
		"0.1.0-rc7",
		"0.1.0-rc20",
		"0.1.0",
		"0.1.1",
		"0.2.0-rc1",
		"0.2.0-rc9",
		"0.2.0-rc10",
		"0.2.0",
		"0.2.1-rc1",
		"0.2.1",
		"0.3.0-rc1",
		"0.3.0",
		"1.0.0",
	}
	for i := 0; i < len(ordered)-1; i++ {
		a, okA := ParseRequiredReleaseVersion(ordered[i])
		b, okB := ParseRequiredReleaseVersion(ordered[i+1])
		if !okA || !okB {
			t.Fatalf("failed to parse %q or %q", ordered[i], ordered[i+1])
		}
		if cmp := CompareReleaseVersions(a, b); cmp >= 0 {
			t.Fatalf("expected %s < %s, got cmp=%d", ordered[i], ordered[i+1], cmp)
		}
		if cmp := CompareReleaseVersions(b, a); cmp <= 0 {
			t.Fatalf("expected %s > %s, got cmp=%d", ordered[i+1], ordered[i], cmp)
		}
	}

	// Leading v is optional and equivalent.
	v1, ok1 := ParseRequiredReleaseVersion("0.2.0-rc9")
	v2, ok2 := ParseRequiredReleaseVersion("v0.2.0-rc9")
	if !ok1 || !ok2 || CompareReleaseVersions(v1, v2) != 0 {
		t.Fatalf("v-prefix equivalence failed: %+v vs %+v", v1, v2)
	}

	// Source builds compare by their base tag.
	src, okSrc := ParseCurrentBinaryVersion("v0.2.0-rc9-31-g3d54d62-dirty")
	if !okSrc || CompareReleaseVersions(src, v1) != 0 {
		t.Fatalf("git-describe source build should match base tag v0.2.0-rc9, got %+v ok=%v", src, okSrc)
	}
	if _, ok := ParseRequiredReleaseVersion("v0.2.0-rc9-31-g3d54d62"); ok {
		t.Fatal("min_aoci_version requirement must reject git-describe suffix")
	}
	if _, ok := ParseCurrentBinaryVersion("dev"); ok {
		t.Fatal("dev must not parse as a release version")
	}
}

func TestCheckGenerationGuardReadOnlyOutcomesAndZeroWrites(t *testing.T) {
	t.Run("absent_config_and_absent_field_allow", func(t *testing.T) {
		root := t.TempDir()
		check, err := CheckGenerationGuardReadOnly(root, "v0.2.0")
		if err != nil || check.Status != GenerationStatusAbsent || check.Blocked() {
			t.Fatalf("missing config must allow: check=%+v err=%v", check, err)
		}
		if err := Save(root, DefaultConfig()); err != nil {
			t.Fatal(err)
		}
		check, err = CheckGenerationGuardReadOnly(root, "v0.2.0")
		if err != nil || check.Status != GenerationStatusAbsent || check.Blocked() {
			t.Fatalf("absent min_aoci_version must allow: check=%+v err=%v", check, err)
		}
	})

	t.Run("satisfied_and_source_build_and_dev_and_blocked", func(t *testing.T) {
		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		raw := []byte(`{"version":2,"locale":"en-US","min_aoci_version":"0.3.0"}` + "\n")
		_ = os.WriteFile(FilePath(root), raw, 0o644)

		for _, tc := range []struct {
			cur    string
			status GenerationStatus
			block  bool
		}{
			{"v0.2.0", GenerationStatusBlocked, true},
			{"v0.2.0-rc9-31-g3d54d62", GenerationStatusBlocked, true},
			{"v0.3.0-rc1", GenerationStatusBlocked, true},
			{"v0.3.0-rc1-4-gabcdef0", GenerationStatusBlocked, true},
			{"v0.3.0", GenerationStatusSatisfied, false},
			{"v0.3.0-5-gabcdef0", GenerationStatusSatisfied, false},
			{"v0.3.0-5-gabcdef0-dirty", GenerationStatusSatisfied, false},
			{"v0.4.0-rc1", GenerationStatusSatisfied, false},
			{"dev", GenerationStatusCurrentUnparseable, true},
		} {
			check, err := CheckGenerationGuardReadOnly(root, tc.cur)
			if err != nil {
				t.Fatalf("cur=%s unexpected err: %v", tc.cur, err)
			}
			if check.Status != tc.status || check.Blocked() != tc.block {
				t.Fatalf("cur=%s got %+v, want status=%s blocked=%v", tc.cur, check, tc.status, tc.block)
			}
		}

		// Dev build git-describe comparison against an rc requirement:
		// v0.2.0-rc9-3-gabcdef0 compares as v0.2.0-rc9 (satisfies rc9, blocked by rc10 and 0.2.0).
		rcReq := []byte(`{"version":2,"locale":"en-US","min_aoci_version":"v0.2.0-rc10"}` + "\n")
		rcRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(rcRoot, DirName), 0o755)
		_ = os.WriteFile(FilePath(rcRoot), rcReq, 0o644)
		for _, tc := range []struct {
			cur   string
			block bool
		}{
			{"v0.2.0-rc9-12-g1234abc", true},
			{"v0.2.0-rc10-0-g1234abc", false},
			{"v0.2.0-rc10-5-g1234abc-dirty", false},
			{"v0.2.0", false},
			{"dev", true},
		} {
			check, err := CheckGenerationGuardReadOnly(rcRoot, tc.cur)
			if err != nil || check.Blocked() != tc.block {
				t.Fatalf("rc10 req cur=%s: got check=%+v err=%v want blocked=%v", tc.cur, check, err, tc.block)
			}
		}

		// Read-only check must not alter disk bytes.
		after, _ := os.ReadFile(FilePath(root))
		if !bytes.Equal(raw, after) {
			t.Fatal("CheckGenerationGuardReadOnly modified config.json")
		}
	})

	t.Run("invalid_requirement_fails_closed_even_on_dev", func(t *testing.T) {
		for _, body := range []string{
			`{"version":2,"locale":"en-US","min_aoci_version":"not-a-version"}`,
			`{"version":2,"locale":"en-US","min_aoci_version":""}`,
			`{"version":2,"locale":"en-US","min_aoci_version":123}`,
			`{"version":2,"locale":"en-US","min_aoci_version":null}`,
		} {
			root := t.TempDir()
			_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
			_ = os.WriteFile(FilePath(root), []byte(body), 0o644)
			check, err := CheckGenerationGuardReadOnly(root, "dev")
			if err != nil {
				t.Fatalf("body=%s unexpected err: %v", body, err)
			}
			if check.Status != GenerationStatusInvalidRequirement || !check.Blocked() {
				t.Fatalf("invalid requirement must fail closed: body=%s check=%+v", body, check)
			}
			errMsg := (&GenerationGuardError{Check: check}).Error()
			if !strings.Contains(errMsg, "min_aoci_version") || !strings.Contains(errMsg, "vMAJOR.MINOR.PATCH") {
				t.Fatalf("invalid requirement error must name field and expected format, got: %s", errMsg)
			}
		}
	})

	t.Run("min_aoci_version_excluded_from_json_marshal_and_local_override", func(t *testing.T) {
		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		_ = os.WriteFile(FilePath(root), []byte(`{"version":2,"locale":"en-US","min_aoci_version":"0.3.0"}`+"\n"), 0o644)
		_ = os.WriteFile(LocalFilePath(root), []byte(`{"min_aoci_version":"0.1.0"}`+"\n"), 0o644)

		cfg, err := LoadReadOnly(root)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MinAOCIVersion != "0.3.0" {
			t.Fatalf("local config must not override min_aoci_version, got %q", cfg.MinAOCIVersion)
		}
		encoded, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(encoded, []byte("min_aoci_version")) {
			t.Fatalf("min_aoci_version must not appear in json.Marshal(cfg) / overviewConfigIdentity: %s", encoded)
		}
		if err := SaveLocal(root, cfg); err != nil {
			t.Fatal(err)
		}
		localAfter, _ := os.ReadFile(LocalFilePath(root))
		if bytes.Contains(localAfter, []byte("min_aoci_version")) {
			t.Fatalf("SaveLocal must strip team-owned min_aoci_version: %s", localAfter)
		}
	})

	t.Run("direct_save_enforces_guard_closing_toctou_window", func(t *testing.T) {
		prev := buildinfo.Version
		buildinfo.Version = "v0.2.0"
		t.Cleanup(func() { buildinfo.Version = prev })

		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		orig := []byte(`{"version":2,"locale":"en-US","min_aoci_version":"0.3.0"}` + "\n")
		_ = os.WriteFile(FilePath(root), orig, 0o644)

		err := Save(root, DefaultConfig())
		if !errors.Is(err, ErrRepositoryGenerationUnsupported) {
			t.Fatalf("Save over higher-generation config.json must fail closed, got %v", err)
		}
		after, _ := os.ReadFile(FilePath(root))
		if !bytes.Equal(orig, after) {
			t.Fatal("blocked Save modified config.json")
		}
	})

	t.Run("case_variant_min_aoci_version_key_enforced", func(t *testing.T) {
		for _, key := range []string{"Min_AOCI_Version", "MIN_AOCI_VERSION", "min_Aoci_Version"} {
			root := t.TempDir()
			_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
			raw := []byte(`{"version":2,"locale":"en-US","` + key + `":"0.3.0"}` + "\n")
			_ = os.WriteFile(FilePath(root), raw, 0o644)

			check, err := CheckGenerationGuardReadOnly(root, "v0.2.0")
			if err != nil {
				t.Fatalf("key=%s unexpected err: %v", key, err)
			}
			if check.Status != GenerationStatusBlocked || !check.Blocked() || check.Required != "0.3.0" {
				t.Fatalf("key=%s must be recognized as min_aoci_version, got %+v", key, check)
			}
		}
	})

	t.Run("save_to_path_cas_enforces_guard", func(t *testing.T) {
		prev := buildinfo.Version
		buildinfo.Version = "v0.2.0"
		t.Cleanup(func() { buildinfo.Version = prev })

		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		orig := []byte(`{"version":2,"locale":"en-US","min_aoci_version":"0.3.0"}` + "\n")
		target := FilePath(root)
		_ = os.WriteFile(target, orig, 0o644)
		sum := sha256.Sum256(orig)

		err := saveToPathCAS(target, DefaultConfig(), hex.EncodeToString(sum[:]))
		if !errors.Is(err, ErrRepositoryGenerationUnsupported) {
			t.Fatalf("saveToPathCAS over higher-gen config must fail closed, got %v", err)
		}
		after, _ := os.ReadFile(target)
		if !bytes.Equal(orig, after) {
			t.Fatal("blocked saveToPathCAS modified config.json")
		}
	})

	t.Run("load_skips_legacy_locale_backfill_when_guard_blocked", func(t *testing.T) {
		prev := buildinfo.Version
		buildinfo.Version = "v0.2.0"
		t.Cleanup(func() { buildinfo.Version = prev })

		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		orig := []byte(`{"version":1,"min_aoci_version":"0.3.0"}` + "\n")
		target := FilePath(root)
		_ = os.WriteFile(target, orig, 0o644)

		cfg, err := Load(root)
		if err != nil {
			t.Fatalf("Load on higher-gen config without locale must not fail on backfill: %v", err)
		}
		if cfg.Locale != textassets.LegacyLocale {
			t.Fatalf("expected legacy locale %q in memory, got %q", textassets.LegacyLocale, cfg.Locale)
		}
		after, _ := os.ReadFile(target)
		if !bytes.Equal(orig, after) {
			t.Fatal("Load wrote back to config.json while generation guard was blocked")
		}
	})
}

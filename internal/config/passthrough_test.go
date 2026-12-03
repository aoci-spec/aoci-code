package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
)

func TestMarshalBaseAndSaveWithoutUnknownKeysMatchLegacyJSONByteForByte(t *testing.T) {
	t.Run("fresh_init_shape", func(t *testing.T) {
		root := t.TempDir()
		cfg := DefaultConfig()
		cfg.SetNewProjectArtifactExclusions()
		if err := cfg.SetNewProjectGovernance(machinecontract.ScopeProfileProduction); err != nil {
			t.Fatal(err)
		}
		cfg.Automation = &AutomationConfig{Mode: AutomationModeAuto}
		assertMatchesStdlibMarshalIndent(t, root, cfg)
	})

	t.Run("legacy_minimal_shape", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, DirName), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(FilePath(root), []byte(`{"version":1,"index_path":"aoci.txt"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		assertMatchesStdlibMarshalIndent(t, root, cfg)
	})

	t.Run("managed_scope_and_budget_and_database_sources", func(t *testing.T) {
		root := t.TempDir()
		cfg := DefaultConfig()
		if err := cfg.SetNewProjectGovernance(machinecontract.ScopeProfileProduction); err != nil {
			t.Fatal(err)
		}
		cfg.DatabaseSources = []dbevidence.SourceConfig{
			{
				SourceID:   "primary",
				Engine:     dbevidence.EngineSQLite,
				Path:       "db/app.sqlite",
				Namespaces: []string{"main"},
				Enabled:    true,
			},
		}
		assertMatchesStdlibMarshalIndent(t, root, cfg)
	})
}

func assertMatchesStdlibMarshalIndent(t *testing.T, root string, cfg *Config) {
	t.Helper()
	gotMarshal, err := MarshalBase(cfg)
	if err != nil {
		t.Fatalf("MarshalBase failed: %v", err)
	}
	want, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if !bytes.Equal(gotMarshal, want) {
		t.Fatalf("MarshalBase differs from stdlib MarshalIndent:\ngot:\n%s\nwant:\n%s", gotMarshal, want)
	}
	if err := Save(root, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	disk, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(disk, want) {
		t.Fatalf("Save bytes differ from stdlib MarshalIndent:\ngot:\n%s\nwant:\n%s", disk, want)
	}
}

func TestUnknownTopLevelFieldsRoundTripVerbatimAndIdempotent(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	// Plant unsorted unknown top-level keys with non-alphabetical nested keys
	// and exact numeric representation (1.0, 1e5) to verify raw value preservation.
	initial := `{
  "version": 2,
  "locale": "en-US",
  "z_future_obj": {"z_first": 1.0, "a_second": [true, null, "raw"]},
  "a_future_num": 1e5,
  "m_future_flag": false
}
`
	if err := os.WriteFile(FilePath(root), []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg1, err := LoadBase(root)
	if err != nil {
		t.Fatalf("LoadBase #1 failed: %v", err)
	}
	if err := Save(root, cfg1); err != nil {
		t.Fatalf("Save #1 failed: %v", err)
	}
	bytes1, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	marshal1, err := MarshalBase(cfg1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes1, marshal1) {
		t.Fatalf("MarshalBase must match Save byte-for-byte with unknown keys")
	}

	// Verify deterministic sorted order after known fields and verbatim raw values.
	text1 := string(bytes1)
	idxAI := strings.Index(text1, `"ai":`)
	idxA := strings.Index(text1, `"a_future_num": 1e5`)
	idxM := strings.Index(text1, `"m_future_flag": false`)
	idxZ := strings.Index(text1, `"z_future_obj": {"z_first": 1.0, "a_second": [true, null, "raw"]}`)
	if idxAI < 0 || idxA < 0 || idxM < 0 || idxZ < 0 {
		t.Fatalf("expected verbatim unknown keys missing from saved config:\n%s", text1)
	}
	if !(idxAI < idxA && idxA < idxM && idxM < idxZ) {
		t.Fatalf("unknown top-level keys must be emitted in deterministic sorted order after known fields:\n%s", text1)
	}

	// Second LoadBase + Save must be byte-for-byte identical (idempotent).
	cfg2, err := LoadBase(root)
	if err != nil {
		t.Fatalf("LoadBase #2 failed: %v", err)
	}
	if err := Save(root, cfg2); err != nil {
		t.Fatalf("Save #2 failed: %v", err)
	}
	bytes2, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes1, bytes2) {
		t.Fatalf("second save was not idempotent:\nsave1:\n%s\nsave2:\n%s", bytes1, bytes2)
	}
}

func TestLegacyLocaleAutoMaterializationPreservesUnknownTopLevelKeys(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-locale config (no "locale" key) with an unknown top-level key.
	if err := os.WriteFile(FilePath(root), []byte(`{"version":1,"index_path":"aoci.txt","future_field":{"k":"v"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadBase(root)
	if err != nil {
		t.Fatalf("LoadBase failed: %v", err)
	}
	if cfg.Locale != "zh-CN" {
		t.Fatalf("expected legacy zh-CN locale, got %q", cfg.Locale)
	}
	disk, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(disk), `"future_field": {"k":"v"}`) {
		t.Fatalf("legacy locale auto-materialization dropped unknown top-level key:\n%s", disk)
	}
}

func TestNestedUnknownKeysBoundary(t *testing.T) {
	// Documents the intentional scope boundary: unknown keys inside nested
	// domain structs (such as managed_scope) are not preserved because those
	// structs are normalized and hashed into domain PolicyIdentities; only
	// top-level keys of .aoci/config.json are passed through verbatim.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{
  "version": 2,
  "locale": "en-US",
  "managed_scope": {
    "version": "managed-scope-policy/v2",
    "profile": "production",
    "observe_change_policy": "review_required",
    "approval_mode": "auto",
    "approval_thresholds": {"entry_removal_count": 5, "entry_removal_percent": 10},
    "rules": [],
    "future_nested_key": true
  },
  "future_top_level_key": true
}
`
	if err := os.WriteFile(FilePath(root), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	disk, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(disk), `"future_top_level_key": true`) {
		t.Fatalf("top-level unknown key must be preserved:\n%s", disk)
	}
	if strings.Contains(string(disk), `"future_nested_key"`) {
		t.Fatalf("unexpected nested unknown key retention:\n%s", disk)
	}
}

func TestUnknownTopLevelFieldsDoNotEnterIdentities(t *testing.T) {
	rootClean := t.TempDir()
	rootExtra := t.TempDir()
	for _, r := range []string{rootClean, rootExtra} {
		if err := os.MkdirAll(filepath.Join(r, DirName), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(r, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r, "pkg", "a.go"), []byte("package pkg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	base := DefaultConfig()
	if err := base.SetNewProjectGovernance(machinecontract.ScopeProfileProduction); err != nil {
		t.Fatal(err)
	}
	if err := Save(rootClean, base); err != nil {
		t.Fatal(err)
	}
	rawClean, err := os.ReadFile(FilePath(rootClean))
	if err != nil {
		t.Fatal(err)
	}
	// Inject an unknown top-level key into rootExtra's config.json.
	withExtra := bytes.Replace(rawClean, []byte("\n}\n"), []byte(",\n  \"future_policy_hint\": {\"k\": 1}\n}\n"), 1)
	if err := os.WriteFile(FilePath(rootExtra), withExtra, 0o644); err != nil {
		t.Fatal(err)
	}

	cfgClean, err := LoadReadOnly(rootClean)
	if err != nil {
		t.Fatal(err)
	}
	cfgExtra, err := LoadReadOnly(rootExtra)
	if err != nil {
		t.Fatal(err)
	}

	// encoding/json.Marshal(cfg) backs overviewConfigIdentity and must ignore unknown keys.
	jClean, err := json.Marshal(cfgClean)
	if err != nil {
		t.Fatal(err)
	}
	jExtra, err := json.Marshal(cfgExtra)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(jClean, jExtra) {
		t.Fatalf("json.Marshal(cfg) must not include unknown top-level keys:\nclean=%s\nextra=%s", jClean, jExtra)
	}

	evalClean, err := managedscope.Build(rootClean, cfgClean.EffectiveManagedScope(), managedscope.BuildOptions{
		WalkOptions: cfgClean.WalkOptions(), CurationExclude: cfgClean.CurationExclude,
	})
	if err != nil {
		t.Fatal(err)
	}
	evalExtra, err := managedscope.Build(rootExtra, cfgExtra.EffectiveManagedScope(), managedscope.BuildOptions{
		WalkOptions: cfgExtra.WalkOptions(), CurationExclude: cfgExtra.CurationExclude,
	})
	if err != nil {
		t.Fatal(err)
	}
	if evalClean.PolicyIdentity != evalExtra.PolicyIdentity {
		t.Fatalf("managedscope PolicyIdentity changed with unknown key: %s vs %s", evalClean.PolicyIdentity, evalExtra.PolicyIdentity)
	}

	budgetClean, err := cognitionbudget.Identity(cfgClean.EffectiveCognitionBudget())
	if err != nil {
		t.Fatal(err)
	}
	budgetExtra, err := cognitionbudget.Identity(cfgExtra.EffectiveCognitionBudget())
	if err != nil {
		t.Fatal(err)
	}
	if budgetClean != budgetExtra {
		t.Fatalf("cognitionbudget Identity changed with unknown key: %s vs %s", budgetClean, budgetExtra)
	}
}

func TestCASMutationsPreserveUnknownTopLevelKeys(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	if err := cfg.SetNewProjectGovernance(machinecontract.ScopeProfileProduction); err != nil {
		t.Fatal(err)
	}
	if err := Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	withExtra := bytes.Replace(raw, []byte("\n}\n"), []byte(",\n  \"future_team_flag\": {\"order\": [3, 1, 2]}\n}\n"), 1)
	if err := os.WriteFile(FilePath(root), withExtra, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := MutateManagedScope(root, func(p *managedscope.Policy) error {
		p.Rules = append(p.Rules, managedscope.Rule{
			RuleID: "r-extra", Action: machinecontract.ScopeRoleObserve,
			PatternKind: machinecontract.ScopePatternDirectory, Pattern: "generated",
			Reason: "test", Source: machinecontract.ScopeRuleUser, CreatedBy: "test", Order: 100, Enabled: true,
		})
		return nil
	}); err != nil {
		t.Fatalf("MutateManagedScope failed: %v", err)
	}
	if err := MutateCognitionBudget(root, func(p *cognitionbudget.Policy) error {
		p.Mode = machinecontract.BudgetModeObserve
		return nil
	}); err != nil {
		t.Fatalf("MutateCognitionBudget failed: %v", err)
	}
	if err := MutateSafeInventoryHighRiskOptIn(root, func(paths []string) ([]string, error) {
		return append(paths, ".env.local"), nil
	}); err != nil {
		t.Fatalf("MutateSafeInventoryHighRiskOptIn failed: %v", err)
	}

	after, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), `"future_team_flag": {"order": [3, 1, 2]}`) {
		t.Fatalf("CAS mutations dropped unknown top-level key:\n%s", after)
	}
}

func TestTeamConfigRejectsMaliciousInputsAndLeavesLocalBehaviorUnchanged(t *testing.T) {
	t.Run("duplicate_key_rejected", func(t *testing.T) {
		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		_ = os.WriteFile(FilePath(root), []byte(`{"locale":"en-US","future":1,"future":2}`), 0o644)
		if _, err := LoadBase(root); err == nil {
			t.Fatal("duplicate top-level key must be rejected")
		}
	})

	t.Run("case_colliding_keys_rejected", func(t *testing.T) {
		for _, body := range []string{
			`{"locale":"en-US","Locale":"zh-CN"}`,
			`{"locale":"en-US","future_key":1,"Future_Key":2}`,
		} {
			root := t.TempDir()
			_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
			_ = os.WriteFile(FilePath(root), []byte(body), 0o644)
			if _, err := LoadBase(root); err == nil {
				t.Fatalf("case-colliding keys must be rejected: %s", body)
			}
		}
	})

	t.Run("case_variant_of_known_key_not_duplicated", func(t *testing.T) {
		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		_ = os.WriteFile(FilePath(root), []byte(`{"Locale":"en-US"}`), 0o644)
		cfg, err := LoadBase(root)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out, err := MarshalBase(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), `"Locale"`) {
			t.Fatalf("known key with different casing must not be duplicated into unknown keys:\n%s", out)
		}
	})

	t.Run("non_object_and_trailing_tokens_rejected", func(t *testing.T) {
		for _, body := range []string{`null`, `[]`, `"text"`, `{"locale":"en-US"}{"extra":1}`} {
			root := t.TempDir()
			_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
			_ = os.WriteFile(FilePath(root), []byte(body), 0o644)
			if _, err := LoadBase(root); err == nil {
				t.Fatalf("malformed top-level JSON must be rejected: %s", body)
			}
		}
	})

	t.Run("oversized_team_config_rejected", func(t *testing.T) {
		root := t.TempDir()
		_ = os.MkdirAll(filepath.Join(root, DirName), 0o755)
		huge := `{"locale":"en-US","blob":"` + strings.Repeat("a", maxTeamConfigBytes+64) + `"}`
		_ = os.WriteFile(FilePath(root), []byte(huge), 0o644)
		if _, err := LoadBase(root); err == nil {
			t.Fatal("oversized team config must be rejected")
		}
	})

	t.Run("local_config_behavior_unchanged", func(t *testing.T) {
		root := t.TempDir()
		cfg := DefaultConfig()
		if err := Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(LocalFilePath(root), []byte(`{"local_custom":123,"ai":{"enabled":true,"base_url":"http://127.0.0.1:11434"}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		loaded, err := Load(root)
		if err != nil {
			t.Fatal(err)
		}
		if !loaded.AI.Enabled || loaded.AI.BaseURL != "http://127.0.0.1:11434" {
			t.Fatalf("local AI override must still work: %+v", loaded.AI)
		}
		base, err := LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := Save(root, base); err != nil {
			t.Fatal(err)
		}
		teamBytes, err := os.ReadFile(FilePath(root))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(teamBytes), "local_custom") {
			t.Fatalf("local config key must never leak into team config:\n%s", teamBytes)
		}
		if err := SaveLocal(root, loaded); err != nil {
			t.Fatal(err)
		}
		localBytes, err := os.ReadFile(LocalFilePath(root))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(localBytes), `"local_custom": 123`) {
			t.Fatalf("SaveLocal must preserve existing local unknown keys:\n%s", localBytes)
		}
	})
}

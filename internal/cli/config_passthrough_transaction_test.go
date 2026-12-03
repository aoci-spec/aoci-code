package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestTransactionsAndConfigSetPreserveUnknownTopLevelKeys(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte("package pkg\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "b.go"), []byte("package pkg\nfunc B() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errs bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "init"}, &out, &errs); code != ExitOK {
		t.Fatalf("init failed (%d): %s %s", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
		t.Fatalf("scan failed (%d): %s %s", code, out.String(), errs.String())
	}

	// Inject unknown keys at the top level and inside every nested object layer.
	cfgPath := config.FilePath(root)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	const (
		sentinelTop        = `"future_generation_meta": {"z": 2.0, "a": "keep"}`
		sentinelDelivery   = `"future_delivery_opt": "stream"`
		sentinelScope      = `"future_scope_opt": true`
		sentinelThresholds = `"future_threshold_opt": 42`
		sentinelBudget     = `"future_budget_opt": "strict"`
		sentinelWholeIndex = `"future_whole_opt": 150000`
		sentinelAutomation = `"future_auto_opt": 1.0`
		sentinelAI         = `"future_ai_opt": "v2"`
	)
	replaceOnce := func(src []byte, oldStr, newStr string) []byte {
		t.Helper()
		if !bytes.Contains(src, []byte(oldStr)) {
			t.Fatalf("test setup did not find %q in config.json:\n%s", oldStr, src)
		}
		return bytes.Replace(src, []byte(oldStr), []byte(newStr), 1)
	}
	injected := replaceOnce(raw, `"chunk_tokens": 7000`, `"chunk_tokens": 7000, `+sentinelDelivery)
	injected = replaceOnce(injected, `"approval_mode": "inherit"`, `"approval_mode": "inherit", `+sentinelScope)
	injected = replaceOnce(injected, `"entry_removal_percent": 25`, `"entry_removal_percent": 25, `+sentinelThresholds)
	injected = replaceOnce(injected, `"mode": "enforce"`, `"mode": "enforce", `+sentinelBudget)
	injected = replaceOnce(injected, `"max_tokens": 400000`, `"max_tokens": 400000, `+sentinelWholeIndex)
	injected = replaceOnce(injected, `"mode": "auto"`, `"mode": "auto", `+sentinelAutomation)
	injected = replaceOnce(injected, `"prompt_snapshot": "redacted"`, `"prompt_snapshot": "redacted", `+sentinelAI)
	injected = replaceOnce(injected, "\n}\n", ",\n  "+sentinelTop+"\n}\n")
	if err := os.WriteFile(cfgPath, injected, 0o644); err != nil {
		t.Fatal(err)
	}
	allSentinels := []string{
		sentinelTop, sentinelDelivery, sentinelScope, sentinelThresholds,
		sentinelBudget, sentinelWholeIndex, sentinelAutomation, sentinelAI,
	}
	assertAllSentinels := func(stage string) {
		t.Helper()
		for _, s := range allSentinels {
			assertTeamConfigContains(t, cfgPath, s)
		}
		// Verify save->reload->save is byte-idempotent after each CLI mutation.
		cfgLoaded, loadErr := config.LoadBase(root)
		if loadErr != nil {
			t.Fatalf("%s: LoadBase failed: %v", stage, loadErr)
		}
		beforeBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.Save(root, cfgLoaded); err != nil {
			t.Fatalf("%s: idempotent Save failed: %v", stage, err)
		}
		afterBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(beforeBytes, afterBytes) {
			t.Fatalf("%s: config round-trip was not byte-identical:\nbefore:\n%s\nafter:\n%s", stage, beforeBytes, afterBytes)
		}
	}

	// 1) Ordinary config set preserves top-level and all nested unknown keys.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "config", "set", "hook_strict", "true"}, &out, &errs); code != ExitOK {
		t.Fatalf("config set hook_strict failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertAllSentinels("config set hook_strict")

	// 1b) Nested field config set preserves sibling unknown keys in the same object.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "config", "set", "overview_delivery.chunk_tokens", "10000"}, &out, &errs); code != ExitOK {
		t.Fatalf("config set overview_delivery.chunk_tokens failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertAllSentinels("config set overview_delivery.chunk_tokens")

	// 2) Locale switch transaction (MarshalBase postimage + CAS) preserves all unknown keys.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "config", "set", "locale", "zh-CN"}, &out, &errs); code != ExitOK {
		t.Fatalf("locale switch transaction failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertAllSentinels("locale switch")

	// 3) Scope rule mutation (MutateManagedScope CAS) + Scope Change activation
	// (ConfigPostimage preimage/postimage check) both succeed and keep all unknown keys.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{
		"--repo", root, "scope", "rule", "add", "obs-docs",
		"--action", "observe", "--pattern-kind", "directory", "--pattern", "docs", "--reason", "test",
	}, &out, &errs); code != ExitOK {
		t.Fatalf("scope rule add failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertAllSentinels("scope rule add")

	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "activate"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope activate failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertAllSentinels("scope activate")
}

func assertTeamConfigContains(t *testing.T, cfgPath, want string) {
	t.Helper()
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), want) {
		t.Fatalf("team config lost unknown key %q:\n%s", want, data)
	}
}

// TestKnownObjectRemovalDropsNestedUnknownKeys pins the documented contract
// that explicitly removing or clearing an optional parent object drops unknown
// keys nested under that object rather than keeping an empty object, while
// preserving unrelated unknown keys elsewhere in .aoci/config.json.
func TestKnownObjectRemovalDropsNestedUnknownKeys(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte("package pkg\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errs bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "init"}, &out, &errs); code != ExitOK {
		t.Fatalf("init failed (%d): %s %s", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
		t.Fatalf("scan failed (%d): %s %s", code, out.String(), errs.String())
	}

	cfgPath := config.FilePath(root)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	const (
		keepTop    = `"future_keep_top": 7`
		dropAuto   = `"future_auto": "dropped_with_automation"`
		dropMig    = `"future_mig": "dropped_with_locale_migration"`
		migSnippet = `"locale_migration": {"version": 2, "from_locale": "zh-CN", "to_locale": "en-US", "header_pending": true, "header_total": 1, "entry_paths": [], "entry_total": 0, "governance_entry_paths": [], "governance_entry_total": 0, "curation_paths": [], "curation_total": 0, "managed_index_text_pending": false, "managed_index_text_total": 0, "agents_managed_block_pending": false, "agents_managed_block_total": 0, ` + dropMig + `}`
	)
	injected := bytes.Replace(raw, []byte(`"mode": "auto"`), []byte(`"mode": "auto", `+dropAuto), 1)
	injected = bytes.Replace(injected, []byte("\n}\n"), []byte(",\n  "+migSnippet+",\n  "+keepTop+"\n}\n"), 1)
	if err := os.WriteFile(cfgPath, injected, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1) config set automation_mode manual sets cfg.Automation = nil -> drops automation.future_auto,
	// while keeping top-level and locale_migration unknown keys.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "config", "set", "automation_mode", "manual"}, &out, &errs); code != ExitOK {
		t.Fatalf("config set automation_mode manual failed (%d): %s %s", code, out.String(), errs.String())
	}
	afterManual, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(afterManual, []byte(`"automation"`)) || bytes.Contains(afterManual, []byte(`future_auto`)) {
		t.Fatalf("clearing automation must remove automation object and its nested unknown key:\n%s", afterManual)
	}
	assertTeamConfigContains(t, cfgPath, keepTop)
	assertTeamConfigContains(t, cfgPath, dropMig)

	// 2) config set locale en-US (matching cfg.Locale and locale_migration.to_locale)
	// runs locale_switch_transaction.go which sets cfg.LocaleMigration = nil ->
	// drops locale_migration.future_mig while preserving unrelated top-level unknown keys.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "config", "set", "locale", "en-US"}, &out, &errs); code != ExitOK {
		t.Fatalf("config set locale en-US failed (%d): %s %s", code, out.String(), errs.String())
	}
	afterLocale, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(afterLocale, []byte(`"locale_migration"`)) || bytes.Contains(afterLocale, []byte(`future_mig`)) {
		t.Fatalf("locale switch clearing locale_migration must drop its nested unknown key:\n%s", afterLocale)
	}
	assertTeamConfigContains(t, cfgPath, keepTop)
}

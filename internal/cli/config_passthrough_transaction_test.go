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

	// Inject an unknown top-level key directly into .aoci/config.json.
	cfgPath := config.FilePath(root)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	const sentinelLine = `"future_generation_meta": {"z": 2.0, "a": "keep"}`
	injected := bytes.Replace(raw, []byte("\n}\n"), []byte(",\n  "+sentinelLine+"\n}\n"), 1)
	if err := os.WriteFile(cfgPath, injected, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1) Ordinary config set preserves unknown top-level key.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "config", "set", "hook_strict", "true"}, &out, &errs); code != ExitOK {
		t.Fatalf("config set hook_strict failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertTeamConfigContains(t, cfgPath, sentinelLine)

	// 2) Locale switch transaction (MarshalBase postimage + CAS) preserves unknown top-level key.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "config", "set", "locale", "zh-CN"}, &out, &errs); code != ExitOK {
		t.Fatalf("locale switch transaction failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertTeamConfigContains(t, cfgPath, sentinelLine)

	// 3) Scope rule mutation (MutateManagedScope CAS) + Scope Change activation
	// (ConfigPostimage preimage/postimage check) both succeed and keep unknown key.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{
		"--repo", root, "scope", "rule", "add", "obs-docs",
		"--action", "observe", "--pattern-kind", "directory", "--pattern", "docs", "--reason", "test",
	}, &out, &errs); code != ExitOK {
		t.Fatalf("scope rule add failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertTeamConfigContains(t, cfgPath, sentinelLine)

	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "activate"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope activate failed (%d): %s %s", code, out.String(), errs.String())
	}
	assertTeamConfigContains(t, cfgPath, sentinelLine)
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

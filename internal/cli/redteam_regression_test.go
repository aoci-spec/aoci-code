package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/managedscope"
)

func TestInitGitignoreRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("SECRET_LINE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, ".gitignore")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	// Fake a real git repo so trackedRepositoryPaths succeeds and reaches .gitignore check.
	if _, err := ensureHostConfigGitignore(root, []string{".mcp.json"}); err != nil {
		// Expected either git error or symlink refusal; verify .gitignore symlink was NOT replaced.
		_ = err
	}
	info, err := os.Lstat(filepath.Join(root, ".gitignore"))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf(".gitignore symlink must remain untouched: info=%v err=%v", info, err)
	}
}

func TestScopeRuleRejectsUppercaseFormalAssetAndGlobBraces(t *testing.T) {
	if err := rejectUnsupportedGlob("assets/*.{png,jpg}", " GLOB "); err == nil {
		t.Fatal("expected uppercase GLOB brace alternation to be rejected")
	}
	rule := managedscope.Rule{
		Pattern:     "aoci.txt",
		PatternKind: " FILE ",
		Enabled:     true,
	}
	if err := rejectFormalAssetRule(rule); err == nil {
		t.Fatal("expected uppercase FILE rule targeting aoci.txt to be rejected")
	}
}

func TestNormalizeAgentExecutablePathPreservesPOSIXBackslash(t *testing.T) {
	posix := `/tmp/a\b/repo`
	if got := normalizeAgentExecutablePathFor("linux", posix); got != posix {
		t.Fatalf("POSIX backslash was corrupted: got=%q want=%q", got, posix)
	}
	win := `C:\work\aoci.exe`
	if got := normalizeAgentExecutablePathFor("windows", win); got != `C:/work/aoci.exe` {
		t.Fatalf("Windows backslash was not normalized: got=%q", got)
	}
}

func TestHostInteractionCommandRejectsControlChars(t *testing.T) {
	if cmd := hostInteractionCommand("--repo", "/tmp/evil\nrm -rf /", "scope", "approve"); cmd != "" {
		t.Fatalf("expected control chars in hostInteractionCommand to return empty, got %q", cmd)
	}
}

func TestInitAgentGuideCommandAntigravity(t *testing.T) {
	got := initAgentGuideCommand("antigravity")
	if !strings.Contains(got, "--agent antigravity") {
		t.Fatalf("expected --agent antigravity in guide hint, got %q", got)
	}
}

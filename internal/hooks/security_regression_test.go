package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureAgentsBlockRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	outsideDir := t.TempDir()
	secretPath := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("TOP_SECRET_CREDENTIAL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretPath, filepath.Join(root, "AGENTS.md")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, _, err := EnsureAgentsBlockWithBackup(root); err == nil {
		t.Fatal("expected symlinked AGENTS.md to fail closed")
	}
	if _, err := os.Stat(filepath.Join(root, ".aoci", "backups")); !os.IsNotExist(err) {
		t.Fatalf("expected no backup written for symlinked AGENTS.md, err=%v", err)
	}
	info, err := os.Lstat(filepath.Join(root, "AGENTS.md"))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("AGENTS.md symlink should remain untouched: info=%v err=%v", info, err)
	}
}

func TestJSONNullHostConfigsDoNotPanicOrWrite(t *testing.T) {
	t.Run("claude_mcp_null", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte("null\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallClaudeMCP(root); err == nil {
			t.Fatal("expected JSON null .mcp.json to fail closed without panicking")
		}
	})
	t.Run("claude_settings_null", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".claude", "settings.json"), []byte("null\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallClaudeHook(root); err == nil {
			t.Fatal("expected JSON null .claude/settings.json to fail closed without panicking")
		}
	})
	t.Run("antigravity_mcp_null_zero_write", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, ".agents", "plugins", "aoci")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "mcp_config.json"), []byte("null\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallAntigravityMCP(root); err == nil {
			t.Fatal("expected JSON null mcp_config.json to fail closed")
		}
		if _, err := os.Stat(filepath.Join(dir, "plugin.json")); !os.IsNotExist(err) {
			t.Fatalf("expected zero-write failure (no plugin.json created), stat err=%v", err)
		}
	})
	t.Run("non_object_mcpServers_refused", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(`{"mcpServers":"bad"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallClaudeMCP(root); err == nil {
			t.Fatal("expected non-object mcpServers to fail closed")
		}
	})
}

func TestReadRegularUnderRootRefusesSymlinkedParentDir(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	targetDir := filepath.Join(outside, "plugins", "aoci")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "plugin.json"), []byte(`{"name":"aoci"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "mcp_config.json"), []byte(`{"mcpServers":{"aoci":{"command":"/usr/bin/aoci"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".agents")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if IsAntigravityMCPInstalled(root) {
		t.Fatal("symlinked .agents parent directory must not report installed")
	}
	bindings, _ := InspectHostBinaryBindings(root)
	foundNonRegular := false
	for _, b := range bindings {
		if b.Agent == "antigravity" && b.NonRegularFile {
			foundNonRegular = true
		}
	}
	if !foundNonRegular {
		t.Fatalf("expected InspectHostBinaryBindings to flag non-regular antigravity config, got %+v", bindings)
	}
}

func TestValidateCodexCompactionRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "config.toml")
	if err := os.WriteFile(secret, []byte("# secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".codex")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	err := ValidateCodexCompactionInstall(root)
	if err == nil || !strings.Contains(err.Error(), ".codex") {
		t.Fatalf("expected symlink refusal for .codex, got %v", err)
	}
}

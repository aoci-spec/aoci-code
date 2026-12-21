package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureAgentsBlockPreservesCRLFIdempotently(t *testing.T) {
	root := t.TempDir()
	// First create with LF, then simulate Windows core.autocrlf converting file to CRLF.
	if _, err := EnsureAgentsBlock(root); err != nil {
		t.Fatalf("initial EnsureAgentsBlock: %v", err)
	}
	agentsPath := filepath.Join(root, "AGENTS.md")
	lfBytes, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	crlfBytes := strings.ReplaceAll(string(lfBytes), "\n", "\r\n")
	if err := os.WriteFile(agentsPath, []byte(crlfBytes), 0o644); err != nil {
		t.Fatal(err)
	}

	// Second call must recognize the CRLF block as current and write zero backups (T6-01).
	_, backupRel, err := EnsureAgentsBlockWithBackup(root)
	if err != nil {
		t.Fatalf("second EnsureAgentsBlockWithBackup: %v", err)
	}
	if backupRel != "" {
		t.Fatalf("expected idempotent no-backup on CRLF AGENTS.md, got backup %q", backupRel)
	}
	after, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != crlfBytes {
		t.Fatalf("CRLF AGENTS.md bytes were modified unnecessarily")
	}
}

func TestInstallClaudeHookIdempotentScriptWrite(t *testing.T) {
	root := t.TempDir()
	if _, err := InstallClaudeHook(root); err != nil {
		t.Fatalf("first InstallClaudeHook: %v", err)
	}
	if _, err := InstallClaudeHook(root); err != nil {
		t.Fatalf("second InstallClaudeHook: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".aoci", "hooks"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".backup.") {
			t.Fatalf("idempotent InstallClaudeHook created unexpected backup %q (T6-04)", entry.Name())
		}
	}
}

func TestCodexTOMLMultilineStringDoesNotSpoofTable(t *testing.T) {
	toml := "note = \"\"\"\n[mcp_servers.aoci]\ncommand = \"fake\"\n\"\"\"\n"
	if hasCodexTable(toml) {
		t.Fatal("hasCodexTable misidentified [mcp_servers.aoci] inside a multiline TOML string (T6-05)")
	}
	if cmd, ok := parseCodexMCPCommand([]byte(toml)); ok || cmd != "" {
		t.Fatalf("parseCodexMCPCommand read command from multiline string: ok=%v cmd=%q", ok, cmd)
	}
}

func TestMCPServersFileHasAOCIRejectsNullAndEmptyObject(t *testing.T) {
	for _, body := range []string{
		`{"mcpServers":{"aoci":null}}`,
		`{"mcpServers":{"aoci":{}}}`,
		`{"mcpServers":{"aoci":{"command":"   "}}}`,
		`{"mcpServers":{"aoci":"not-an-object"}}`,
	} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".mcp.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if IsClaudeMCPInstalled(root) {
			t.Fatalf("IsClaudeMCPInstalled returned true for invalid entry %s (T6-08)", body)
		}
	}
}

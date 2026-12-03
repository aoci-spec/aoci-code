package hooks

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInspectHostBinaryBindingsNormalizesSymlinksAndNeverExecutes(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "current")
	linkDir := filepath.Join(dir, "link")
	hostileDir := filepath.Join(dir, "hostile")
	for _, d := range []string{realDir, linkDir, hostileDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	realBin := filepath.Join(realDir, "aoci")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\necho real\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkBin := filepath.Join(linkDir, "aoci")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(realBin, linkBin); err != nil {
			t.Fatal(err)
		}
	} else {
		linkBin = realBin
	}

	// Hostile executable named aoci that would create a sentinel file if executed.
	sentinel := filepath.Join(dir, "executed.sentinel")
	hostileBin := filepath.Join(hostileDir, "aoci")
	if err := os.WriteFile(hostileBin, []byte("#!/bin/sh\ntouch '"+sentinel+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	prevExec := currentExecutablePath
	currentExecutablePath = func() (string, error) { return realBin, nil }
	t.Cleanup(func() { currentExecutablePath = prevExec })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".pi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	// .mcp.json points to symlink of current binary -> MUST match after EvalSymlinks.
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"`+toSlash(linkBin)+`","args":["mcp"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// .pi/mcp.json points to hostile aoci binary -> MUST mismatch AND NEVER execute.
	if err := os.WriteFile(filepath.Join(root, ".pi", "mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"`+toSlash(hostileBin)+`","args":["mcp"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// .codex/config.toml points to bare "aoci" -> MUST mismatch (not absolute pinned binary).
	if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"),
		[]byte("[mcp_servers.aoci]\ncommand = \"aoci\"\nargs = [\"mcp\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// opencode.json points to Windows aoci.exe path -> MUST mismatch.
	if err := os.WriteFile(filepath.Join(root, "opencode.json"),
		[]byte(`{"$schema":"https://opencode.ai/config.json","mcp":{"aoci":{"type":"local","command":["C:\\opt\\old\\AOCI.EXE","mcp"],"enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	bindings, current := InspectHostBinaryBindings(root)
	if current == "" {
		t.Fatal("expected normalized current executable path")
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("SECURITY VIOLATION: InspectHostBinaryBindings executed configured command (sentinel exists: %v)", err)
	}
	if len(bindings) != 4 {
		t.Fatalf("expected 4 host bindings, got %d: %+v", len(bindings), bindings)
	}
	byConfig := map[string]HostBinaryBinding{}
	for _, b := range bindings {
		byConfig[b.ConfigRel] = b
	}
	if !byConfig[".mcp.json"].MatchesCurrent {
		t.Fatalf(".mcp.json symlink to current binary should match: %+v", byConfig[".mcp.json"])
	}
	for _, rel := range []string{".pi/mcp.json", ".codex/config.toml", "opencode.json"} {
		if byConfig[rel].MatchesCurrent {
			t.Fatalf("%s should report mismatch: %+v", rel, byConfig[rel])
		}
	}
}

func TestInspectHostBinaryBindingsIgnoresWrappersAndNonAOCICommands(t *testing.T) {
	dir := t.TempDir()
	realBin := filepath.Join(dir, "aoci")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\necho real\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExec := currentExecutablePath
	currentExecutablePath = func() (string, error) { return realBin, nil }
	t.Cleanup(func() { currentExecutablePath = prevExec })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".pi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Documented WSL wrapper (wsl.exe), custom shell wrapper, env launcher, and Node wrapper must all be ignored.
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"wsl.exe","args":["--cd","/repo","--","/usr/local/bin/aoci","mcp"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".pi", "mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"/repo/tools/aoci-wrapper.sh","args":["mcp"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"),
		[]byte("[mcp_servers.aoci]\ncommand = \"C:\\\\Windows\\\\System32\\\\wsl.exe\"\nargs = [\"aoci\", \"mcp\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "opencode.json"),
		[]byte(`{"$schema":"https://opencode.ai/config.json","mcp":{"aoci":{"type":"local","command":["/usr/bin/env","aoci","mcp"],"enabled":true}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	bindings, _ := InspectHostBinaryBindings(root)
	if len(bindings) != 0 {
		t.Fatalf("wrapper / non-aoci commands must not produce host binary warnings, got %+v", bindings)
	}
}

func TestAgentsBlockMatchesCurrentTemplateAndLegacyBackups(t *testing.T) {
	root := t.TempDir()
	if _, err := EnsureAgentsBlock(root); err != nil {
		t.Fatal(err)
	}
	present, matches, err := AgentsBlockMatchesCurrentTemplate(root)
	if err != nil || !present || !matches {
		t.Fatalf("freshly rendered AGENTS.md must match template: present=%v matches=%v err=%v", present, matches, err)
	}

	// CRLF checkout must still match.
	raw, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	crlf := strings.ReplaceAll(string(raw), "\n", "\r\n")
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(crlf), 0o644); err != nil {
		t.Fatal(err)
	}
	present, matches, err = AgentsBlockMatchesCurrentTemplate(root)
	if err != nil || !present || !matches {
		t.Fatalf("CRLF AGENTS.md must match template: present=%v matches=%v err=%v", present, matches, err)
	}

	// Older/modified managed block must report drift.
	oldBlock := "<!-- aoci:begin -->\nOld 0.1.0-rc20 template\n<!-- aoci:end -->\n"
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(oldBlock), 0o644); err != nil {
		t.Fatal(err)
	}
	present, matches, err = AgentsBlockMatchesCurrentTemplate(root)
	if err != nil || !present || matches {
		t.Fatalf("outdated AGENTS.md block must mismatch: present=%v matches=%v err=%v", present, matches, err)
	}

	// Legacy root backup files.
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md.backup.20261203_000000.abc"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	backups := LegacyRootAgentsBackups(root)
	if len(backups) != 1 || backups[0] != "AGENTS.md.backup.20261203_000000.abc" {
		t.Fatalf("expected 1 legacy root backup, got %v", backups)
	}
}

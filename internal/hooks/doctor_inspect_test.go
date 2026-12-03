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

// D06, D08, D15, D20, S7a, S7b, S7e: hard link match, missing end marker
// detection + single-run repair, non-aoci MCP tables ignored, relative flag,
// and symlinked host config skipped without reading.
func TestDoctorInspectTrackDMutationsAndS7Defenses(t *testing.T) {
	dir := t.TempDir()
	realBin := filepath.Join(dir, "aoci")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\necho real\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExec := currentExecutablePath
	currentExecutablePath = func() (string, error) { return realBin, nil }
	t.Cleanup(func() { currentExecutablePath = prevExec })

	// D06: hard link to the running binary must match via os.SameFile.
	t.Run("D06_hard_link_matches_current", func(t *testing.T) {
		hardLink := filepath.Join(dir, "aoci-hardlink-dir", "aoci")
		if err := os.MkdirAll(filepath.Dir(hardLink), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(realBin, hardLink); err != nil {
			t.Skipf("hard link unsupported on this filesystem: %v", err)
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
			[]byte(`{"mcpServers":{"aoci":{"command":"`+toSlash(hardLink)+`","args":["mcp"]}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		bindings, _ := InspectHostBinaryBindings(root)
		if len(bindings) != 1 || !bindings[0].MatchesCurrent {
			t.Fatalf("D06: hard link to running binary must match: %+v", bindings)
		}
	})

	// D15 + D20: non-aoci server entries in .mcp.json and .codex/config.toml must be ignored.
	t.Run("D15_D20_ignore_other_servers_and_tables", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".codex"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
			[]byte(`{"mcpServers":{"other":{"command":"/opt/other/aoci","args":["mcp"]}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"),
			[]byte("[mcp_servers.other]\ncommand = \"/opt/other/aoci\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		bindings, _ := InspectHostBinaryBindings(root)
		if len(bindings) != 0 {
			t.Fatalf("D15/D20: non-aoci servers/tables must be ignored, got %+v", bindings)
		}
	})

	// S7a: bare/relative commands set IsRelative=true; absolute paths set IsRelative=false.
	t.Run("S7a_relative_flag", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".pi"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
			[]byte(`{"mcpServers":{"aoci":{"command":"aoci","args":["mcp"]}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".pi", "mcp.json"),
			[]byte(`{"mcpServers":{"aoci":{"command":"./bin/aoci","args":["mcp"]}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		bindings, _ := InspectHostBinaryBindings(root)
		if len(bindings) != 2 {
			t.Fatalf("expected 2 bindings, got %+v", bindings)
		}
		for _, b := range bindings {
			if b.MatchesCurrent || !b.IsRelative {
				t.Fatalf("S7a: relative/bare command %q must set IsRelative=true, MatchesCurrent=false: %+v", b.ConfiguredCommand, b)
			}
		}
	})

	// D08 + S7b: missing end marker reads as drift and one EnsureAgentsBlock repairs it completely.
	t.Run("D08_S7b_missing_end_marker_repaired_in_one_run", func(t *testing.T) {
		root := t.TempDir()
		prefix := "# Project Rules\n\nKeep me.\n\n"
		if err := os.WriteFile(filepath.Join(root, "AGENTS.md"),
			[]byte(prefix+"<!-- aoci:begin -->\nTruncated managed block without end marker\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		present, matches, err := AgentsBlockMatchesCurrentTemplate(root)
		if err != nil || !present || matches {
			t.Fatalf("D08: missing end marker must report present=true, matches=false, got present=%v matches=%v err=%v", present, matches, err)
		}
		if _, err := EnsureAgentsBlock(root); err != nil {
			t.Fatalf("S7b: single EnsureAgentsBlock repair failed: %v", err)
		}
		present, matches, err = AgentsBlockMatchesCurrentTemplate(root)
		if err != nil || !present || !matches {
			t.Fatalf("S7b: one EnsureAgentsBlock must repair missing end marker completely: present=%v matches=%v err=%v", present, matches, err)
		}
		after, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(after), prefix) || strings.Count(string(after), agentsBegin) != 1 || strings.Count(string(after), agentsEnd) != 1 {
			t.Fatalf("S7b: repaired AGENTS.md must preserve prefix and hold exactly one managed block:\n%s", after)
		}
	})

	// S7e: symlinked host config is reported as NonRegularFile and never read.
	if runtime.GOOS != "windows" {
		t.Run("S7e_symlinked_host_config_not_read", func(t *testing.T) {
			root := t.TempDir()
			secret := filepath.Join(t.TempDir(), "secret.json")
			if err := os.WriteFile(secret, []byte(`{"mcpServers":{"aoci":{"command":"/secret/leaked/aoci","args":["mcp"]}}}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(secret, filepath.Join(root, ".mcp.json")); err != nil {
				t.Fatal(err)
			}
			if IsClaudeMCPInstalled(root) {
				t.Fatal("S7e: symlinked .mcp.json must not be read by IsClaudeMCPInstalled")
			}
			bindings, _ := InspectHostBinaryBindings(root)
			if len(bindings) != 1 || !bindings[0].NonRegularFile || bindings[0].ConfiguredCommand != "" {
				t.Fatalf("S7e: symlinked .mcp.json must report NonRegularFile without reading target: %+v", bindings)
			}
		})
	}
}

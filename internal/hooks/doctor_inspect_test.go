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

	// N46: Windows drive-letter paths (both slash styles) must be recognized as absolute, never relative.
	t.Run("N46_windows_drive_paths_not_relative", func(t *testing.T) {
		for _, winCmd := range []string{`C:\tools\aoci.exe`, `D:/bin/aoci.exe`, `\\server\share\aoci.exe`} {
			if !isAbsoluteCommandPath(winCmd) {
				t.Fatalf("N46: expected %q to be recognized as absolute", winCmd)
			}
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
			[]byte(`{"mcpServers":{"aoci":{"command":"C:/tools/aoci.exe","args":["mcp"]}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		bindings, _ := InspectHostBinaryBindings(root)
		if len(bindings) != 1 || bindings[0].IsRelative {
			t.Fatalf("N46: Windows drive path must set IsRelative=false, got %+v", bindings)
		}
	})

	// Must-Fix 4 (D08): missing end marker is reported as AgentsBlockMissingEndMarker;
	// EnsureAgentsBlock MUST NOT delete user text after <!-- aoci:begin -->; after the
	// user adds <!-- aoci:end --> and runs EnsureAgentsBlock, the block matches and user
	// text outside the markers survives byte-for-byte.
	t.Run("D08_missing_end_marker_preserves_user_text_and_clears_after_user_fix", func(t *testing.T) {
		root := t.TempDir()
		prefix := "# Project Rules\n\nKeep prefix.\n\n"
		userNotes := "\n## User Notes Below\nMust survive byte-for-byte!\n"
		initial := prefix + "<!-- aoci:begin -->\nOutdated block without end marker\n" + userNotes
		if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}
		status, err := InspectAgentsBlock(root)
		if err != nil || status != AgentsBlockMissingEndMarker {
			t.Fatalf("D08: missing end marker must report AgentsBlockMissingEndMarker, got status=%v err=%v", status, err)
		}
		// Running EnsureAgentsBlock before the user adds <!-- aoci:end --> must fail closed
		// (zero writes, no appended second block that would swallow userNotes on a later run).
		if _, err := EnsureAgentsBlock(root); err == nil {
			t.Fatalf("T6-01: EnsureAgentsBlock must fail closed when <!-- aoci:end --> is missing")
		}
		afterNoEnd, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
		if err != nil {
			t.Fatal(err)
		}
		if string(afterNoEnd) != initial {
			t.Fatalf("T6-01: EnsureAgentsBlock modified AGENTS.md despite missing end marker:\n%s", afterNoEnd)
		}

		// Now follow doctor's instruction: restore file, add <!-- aoci:end --> before userNotes, run EnsureAgentsBlock.
		repairedByUser := prefix + "<!-- aoci:begin -->\nOutdated block\n<!-- aoci:end -->\n" + userNotes
		if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(repairedByUser), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureAgentsBlock(root); err != nil {
			t.Fatalf("EnsureAgentsBlock after user fix failed: %v", err)
		}
		status, err = InspectAgentsBlock(root)
		if err != nil || status != AgentsBlockCurrent {
			t.Fatalf("after adding end marker and running init, status must be AgentsBlockCurrent, got %v err=%v", status, err)
		}
		finalBytes, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(finalBytes), prefix) || !strings.HasSuffix(string(finalBytes), "\n"+userNotes) {
			t.Fatalf("user text outside markers was not preserved byte-for-byte:\n%s", finalBytes)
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

	t.Run("unpaired_end_marker_and_reversed_markers", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			content string
		}{
			{
				name:    "stray_end_only",
				content: "# Project Rules\n\n<!-- aoci:end -->\n",
			},
			{
				name:    "end_before_begin",
				content: "<!-- aoci:end -->\n# Middle\n<!-- aoci:begin -->\n<!-- aoci:end -->\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(tc.content), 0o644); err != nil {
					t.Fatal(err)
				}
				status, err := InspectAgentsBlock(root)
				if err != nil || status != AgentsBlockMissingEndMarker {
					t.Fatalf("%s: got status=%v err=%v, want AgentsBlockMissingEndMarker", tc.name, status, err)
				}
			})
		}
	})
}

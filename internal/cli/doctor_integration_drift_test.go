package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/hooks"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestDoctorWarnsOnVolumesIntegrationDriftAndEscapesAndQuotes(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	parent := t.TempDir()
	root := filepath.Join(parent, "repo's dir")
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

	// Clean repository before drift: doctor reports all checks passed with zero warnings.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
		t.Fatalf("clean doctor failed (%d): %s %s", code, out.String(), errs.String())
	}
	if strings.Contains(out.String(), "[!]") {
		t.Fatalf("clean repo doctor should have zero warnings:\n%s", out.String())
	}

	// Plant all 3 drift classes:
	// 1) Host configs pointing to different binary paths (including control chars to verify terminal escaping).
	if err := os.MkdirAll(filepath.Join(root, ".pi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
		[]byte("{\"mcpServers\":{\"aoci\":{\"command\":\"/opt/old\\u001b[31m\\u202e/aoci\",\"args\":[\"mcp\"]}}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".pi", "mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"aoci","args":["mcp"]}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"),
		[]byte("[mcp_servers.aoci]\ncommand = \"/opt/old-codex/aoci\"\nargs = [\"mcp\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "opencode.json"),
		[]byte(`{"$schema":"https://opencode.ai/config.json","mcp":{"aoci":{"type":"local","command":["/opt/old-oc/aoci","mcp"],"enabled":true}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2) AGENTS.md managed block with missing end marker + user notes below (Must-Fix 4).
	userNotesBelow := "\n## User Notes Below\nKeep these exact bytes.\n"
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"),
		[]byte("<!-- aoci:begin -->\nOutdated block missing end marker\n"+userNotesBelow), 0o644); err != nil {
		t.Fatal(err)
	}
	// 3) Legacy root AGENTS.md.backup.* leftover with control & bidi chars (D21 + S7d).
	badBackup := "AGENTS.md.backup.\x1b[31m\u202e20261203"
	if err := os.WriteFile(filepath.Join(root, badBackup), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := config.FilePath(root)
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfgMap map[string]any
	if err := json.Unmarshal(rawCfg, &cfgMap); err != nil {
		t.Fatal(err)
	}

	_, currentBin := hooks.InspectHostBinaryBindings(root)
	if currentBin == "" {
		t.Fatal("expected non-empty normalized current binary path")
	}

	// M2 + D19: printed init remedy must use shell-quoted absolute currentBin and single-quote-escaped root.
	wantInitCmd := quoteShellArg(currentBin) + " --repo " + quoteShellArg(root) + " init"
	wantEscapedRootSeg := `repo'"'"'s dir`
	for _, tc := range []struct {
		locale   string
		summary  string
		update   string
		relative string
	}{
		{textassets.DefaultLocale, "warning(s) require attention", "update the aoci server's command in", "is not an absolute path; the host resolves it via its own PATH"},
		{textassets.LegacyLocale, "项警告需要留意", "aoci 服务的 command 更新为", "不是绝对路径，宿主会按它自己的 PATH 解析"},
	} {
		cfgMap["locale"] = tc.locale
		b, err := json.MarshalIndent(cfgMap, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}

		out.Reset()
		errs.Reset()
		code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs)
		if code != ExitOK {
			t.Fatalf("doctor (%s) with warnings should exit 0, got %d:\n%s\n%s", tc.locale, code, out.String(), errs.String())
		}
		got := out.String()
		if strings.Contains(got, "\x1b") || strings.Contains(got, "\u202e") {
			t.Fatalf("doctor (%s) leaked raw ESC or bidi U+202E control byte:\n%q", tc.locale, got)
		}
		if strings.Contains(got, "init --agent") {
			t.Fatalf("doctor (%s) must not recommend init --agent (which skips existing aoci entries):\n%s", tc.locale, got)
		}
		if strings.Contains(got, " aoci --repo ") {
			t.Fatalf("M2: doctor (%s) must not print bare 'aoci --repo' remedy:\n%s", tc.locale, got)
		}
		for _, want := range []string{
			"[!]",
			".mcp.json",
			".pi/mcp.json",
			".codex/config.toml",
			"opencode.json",
			"--version",
			tc.update,
			tc.relative,
			currentBin,
			wantInitCmd,
			wantEscapedRootSeg,
			`AGENTS.md.backup.\x1b[31m\u202e20261203`,
			tc.summary,
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("doctor (%s) output missing %q:\n%s", tc.locale, want, got)
			}
		}
	}

	// S7c: dropping sensitive_name_rules triggers cheap read-only scope policy alignment warning pointing to quoted absolute verify command.
	origSensitive := cfgMap["sensitive_name_rules"]
	delete(cfgMap, "sensitive_name_rules")
	mutated, _ := json.MarshalIndent(cfgMap, "", "  ")
	if err := os.WriteFile(cfgPath, append(mutated, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	wantVerifyCmd := quoteShellArg(currentBin) + " --repo " + quoteShellArg(root) + " verify"
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
		t.Fatalf("doctor with policy drift failed (%d): %s %s", code, out.String(), errs.String())
	}
	if !strings.Contains(out.String(), wantVerifyCmd) || !strings.Contains(out.String(), "Baseline") {
		t.Fatalf("S7c: doctor must warn on config/Baseline policy identity mismatch and point to %q:\n%s", wantVerifyCmd, out.String())
	}
	// Restore sensitive_name_rules.
	cfgMap["sensitive_name_rules"] = origSensitive
	restored, _ := json.MarshalIndent(cfgMap, "", "  ")
	if err := os.WriteFile(cfgPath, append(restored, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	// Follow every piece of printed guidance and verify every warning clears on re-running doctor:
	// 1) Update each host config's aoci command to the printed current binary path.
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"`+currentBin+`","args":["mcp"]}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".pi", "mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"`+currentBin+`","args":["mcp"]}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"),
		[]byte("[mcp_servers.aoci]\ncommand = \""+currentBin+"\"\nargs = [\"mcp\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "opencode.json"),
		[]byte(`{"$schema":"https://opencode.ai/config.json","mcp":{"aoci":{"type":"local","command":["`+currentBin+`","mcp"],"enabled":true}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 2) Follow doctor's missing-end-marker guidance: add <!-- aoci:end --> before userNotesBelow, then run init.
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"),
		[]byte("<!-- aoci:begin -->\nOutdated block missing end marker\n<!-- aoci:end -->\n"+userNotesBelow), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "init"}, &out, &errs); code != ExitOK {
		t.Fatalf("remediation init failed (%d): %s %s", code, out.String(), errs.String())
	}
	agentsAfter, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(agentsAfter), "\n"+userNotesBelow) {
		t.Fatalf("Must-Fix 4: user notes outside markers must survive byte-for-byte after remediation:\n%s", agentsAfter)
	}
	// 3) Remove the legacy root-level AGENTS.md.backup.* file.
	if err := os.Remove(filepath.Join(root, badBackup)); err != nil {
		t.Fatal(err)
	}

	// Re-run doctor: all warnings must now be cleared.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
		t.Fatalf("post-remediation doctor failed (%d): %s %s", code, out.String(), errs.String())
	}
	if strings.Contains(out.String(), "[!]") {
		t.Fatalf("following printed guidance must clear every doctor warning:\n%s", out.String())
	}
	if present, matches, err := hooks.AgentsBlockMatchesCurrentTemplate(root); err != nil || !present || !matches {
		t.Fatalf("AGENTS.md managed block must match current template after init remediation: present=%v matches=%v err=%v", present, matches, err)
	}
}

func TestDoctorIgnoresNonAOCIWrapperCommands(t *testing.T) {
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

	if err := os.MkdirAll(filepath.Join(root, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".mcp.json"),
		[]byte(`{"mcpServers":{"aoci":{"command":"wsl.exe","args":["--cd","/repo","--","/usr/local/bin/aoci","mcp"]}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".codex", "config.toml"),
		[]byte("[mcp_servers.aoci]\ncommand = \"/repo/tools/my-aoci-wrapper.sh\"\nargs = [\"mcp\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
		t.Fatalf("doctor failed (%d): %s %s", code, out.String(), errs.String())
	}
	if strings.Contains(out.String(), "[!]") {
		t.Fatalf("wsl.exe and custom wrapper scripts must not trigger doctor warnings:\n%s", out.String())
	}
}

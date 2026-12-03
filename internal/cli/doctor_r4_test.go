package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/hooks"
	"github.com/aoci-spec/aoci-code/textassets"
)

func unquoteShellCommandWithPOSIXSh(t *testing.T, cmd string) []string {
	t.Helper()
	// Use real /bin/sh word-splitting on the printed command to prove the printed
	// quoting yields the exact argv (including raw U+200C bytes).
	out, err := exec.Command("/bin/sh", "-c", "set -- "+cmd+`; for a in "$@"; do printf '%s\0' "$a"; done`).Output()
	if err != nil {
		t.Fatalf("sh failed to parse printed command %q: %v", cmd, err)
	}
	parts := bytes.Split(out, []byte{0})
	var argv []string
	for _, p := range parts {
		if len(p) > 0 {
			argv = append(argv, string(p))
		}
	}
	return argv
}

// Must-Fix 3: a repository whose root contains U+200C (ZWNJ) must keep raw bytes
// in every remediation command printed by doctor, and executing each printed
// command literally succeeds without "repository root not found".
func TestDoctorRemediationCommandsPreserveZWNJAndExecuteLiterally(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh shell quoting check runs on Unix")
	}
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	root := filepath.Join(t.TempDir(), "u1-پروژه\u200cها")
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte("package pkg\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "init", "--locale", "en-US"}, &out, &errs); code != ExitOK {
		t.Fatalf("init failed (%d): %s %s", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
		t.Fatalf("scan failed (%d): %s %s", code, out.String(), errs.String())
	}

	// Trigger both init remedy (AGENTS.md drift) and verify remedy (policy drift).
	agentsPath := filepath.Join(root, "AGENTS.md")
	agentsRaw, err := os.ReadFile(agentsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentsPath, []byte(strings.Replace(string(agentsRaw), "aoci_maintain", "aoci_maintain_old", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := config.FilePath(root)
	cfgRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfgMap map[string]any
	if err := json.Unmarshal(cfgRaw, &cfgMap); err != nil {
		t.Fatal(err)
	}
	delete(cfgMap, "sensitive_name_rules")
	mutCfg, _ := json.MarshalIndent(cfgMap, "", "  ")
	if err := os.WriteFile(cfgPath, append(mutCfg, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
		t.Fatalf("doctor failed (%d): %s %s", code, out.String(), errs.String())
	}
	got := out.String()
	if strings.Contains(got, `\u200c`) || strings.Contains(got, `\u200C`) {
		t.Fatalf("Must-Fix 3: doctor must not escape U+200C (ZWNJ) in output:\n%s", got)
	}

	// Extract both printed commands (init and verify) and execute each literally through sh word-splitting.
	reCmd := regexp.MustCompile(`'[^']+' --repo '[^']+' (?:init|verify)`)
	cmds := reCmd.FindAllString(got, -1)
	if len(cmds) < 2 {
		t.Fatalf("expected both init and verify remediation commands in doctor output, found %v:\n%s", cmds, got)
	}
	sawInit, sawVerify := false, false
	for _, cmdStr := range cmds {
		argv := unquoteShellCommandWithPOSIXSh(t, cmdStr)
		if len(argv) < 4 || argv[1] != "--repo" || argv[2] != root {
			t.Fatalf("Must-Fix 3: shell-parsed --repo %q != raw root %q (cmd=%q)", argv, root, cmdStr)
		}
		out.Reset()
		errs.Reset()
		code := executeCLI(argv[1:], &out, &errs)
		if strings.Contains(out.String()+errs.String(), "repository root not found") || strings.Contains(out.String()+errs.String(), "无法定位仓库根") {
			t.Fatalf("Must-Fix 3: executing printed command %q failed to find repository root: rc=%d out=%s err=%s", cmdStr, code, out.String(), errs.String())
		}
		switch argv[3] {
		case "init":
			sawInit = true
			if code != ExitOK {
				t.Fatalf("printed init command failed (%d): %s %s", code, out.String(), errs.String())
			}
		case "verify":
			sawVerify = true
			// verify finds the repo and reports drift (exit 1) rather than config/not-found (exit 3).
			if code != ExitOK && code != ExitDrift {
				t.Fatalf("printed verify command returned unexpected exit %d: %s %s", code, out.String(), errs.String())
			}
		}
	}
	if !sawInit || !sawVerify {
		t.Fatalf("expected both init (%v) and verify (%v) commands executed", sawInit, sawVerify)
	}
}

// Kills N38, N40, N41, N45 and verifies Should-Fix doctor wording & deduplication.
func TestDoctorTrackDSurvivorsN38N40N41N45AndShouldFixes(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	initScannedRepo := func(t *testing.T, locale string) (string, string) {
		t.Helper()
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte("package pkg\nfunc A() int { return 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		if code := executeCLI([]string{"--repo", root, "init", "--locale", locale}, &out, &errs); code != ExitOK {
			t.Fatalf("init failed: %d %s %s", code, out.String(), errs.String())
		}
		out.Reset()
		errs.Reset()
		if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
			t.Fatalf("scan failed: %d %s %s", code, out.String(), errs.String())
		}
		_, curBin := hooks.InspectHostBinaryBindings(root)
		return root, curBin
	}

	// N38 + Should-Fix: symlinked .mcp.json warns with remediation and does NOT also report Claude/Qoder MCP as "not configured".
	if runtime.GOOS != "windows" {
		t.Run("N38_symlinked_config_warns_with_remedy_and_no_duplicate_not_configured", func(t *testing.T) {
			root, curBin := initScannedRepo(t, textassets.DefaultLocale)
			secret := filepath.Join(t.TempDir(), "secret.json")
			if err := os.WriteFile(secret, []byte(`{}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(secret, filepath.Join(root, ".mcp.json")); err != nil {
				t.Fatal(err)
			}
			var out, errs bytes.Buffer
			if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
				t.Fatalf("doctor failed: %d %s %s", code, out.String(), errs.String())
			}
			got := out.String()
			wantRemedy := quoteShellArg(curBin) + " --repo " + quoteShellArg(root) + " init --agent claude"
			if !strings.Contains(got, "[!] Host binary binding (.mcp.json)") || !strings.Contains(got, wantRemedy) {
				t.Fatalf("N38: symlinked .mcp.json must warn with remediation %q:\n%s", wantRemedy, got)
			}
			if strings.Contains(got, "Claude MCP (.mcp.json): not configured") || strings.Contains(got, "Qoder CLI MCP (.mcp.json") {
				t.Fatalf("skipped symlinked .mcp.json must not ALSO be reported as not configured:\n%s", got)
			}
		})
	}

	// N40 + Should-Fix: budget-only difference warns with absolute verify command and does NOT say "policy identity".
	t.Run("N40_budget_only_mismatch_avoids_policy_identity_wording", func(t *testing.T) {
		for _, tc := range []struct {
			locale       string
			wantBudget   string
			forbidPolicy string
		}{
			{textassets.DefaultLocale, "cognition budget", "policy identity"},
			{textassets.LegacyLocale, "认知预算", "策略身份"},
		} {
			t.Run(tc.locale, func(t *testing.T) {
				root, curBin := initScannedRepo(t, tc.locale)
				var out, errs bytes.Buffer
				if code := executeCLI([]string{
					"--repo", root, "scope", "budget", "set",
					"--target-tokens", "50000", "--warning-tokens", "80000", "--max-tokens", "100000",
				}, &out, &errs); code != ExitOK {
					t.Fatalf("scope budget set failed: %d %s %s", code, out.String(), errs.String())
				}

				out.Reset()
				errs.Reset()
				if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
					t.Fatalf("doctor failed: %d %s %s", code, out.String(), errs.String())
				}
				got := out.String()
				wantVerify := quoteShellArg(curBin) + " --repo " + quoteShellArg(root) + " verify"
				if !strings.Contains(got, "[!]") || !strings.Contains(got, tc.wantBudget) || !strings.Contains(got, wantVerify) {
					t.Fatalf("N40: budget-only mismatch must warn with %q and %q:\n%s", tc.wantBudget, wantVerify, got)
				}
				// Check the warning line itself does not say "policy identity".
				for _, line := range strings.Split(got, "\n") {
					if strings.HasPrefix(line, "[!]") && strings.Contains(line, tc.wantBudget) && strings.Contains(line, tc.forbidPolicy) {
						t.Fatalf("budget-only mismatch line must not mention %q: %s", tc.forbidPolicy, line)
					}
				}
			})
		}
	})

	// N41: pre-budget Baseline with empty BudgetPolicyIdentity must NOT trigger a warning.
	t.Run("N41_empty_budget_policy_identity_in_baseline_not_flagged", func(t *testing.T) {
		root, _ := initScannedRepo(t, textassets.DefaultLocale)
		blPath := filepath.Join(root, ".aoci", "baseline.json")
		raw, err := os.ReadFile(blPath)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		ms, ok := doc["managed_scope"].(map[string]any)
		if !ok {
			t.Fatalf("missing managed_scope in baseline.json")
		}
		delete(ms, "budget_policy_identity")
		delete(ms, "budget_policy")
		outJSON, _ := json.MarshalIndent(doc, "", "  ")
		if err := os.WriteFile(blPath, append(outJSON, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
			t.Fatalf("doctor failed: %d %s %s", code, out.String(), errs.String())
		}
		if strings.Contains(out.String(), "[!]") {
			t.Fatalf("N41: pre-budget Baseline (empty BudgetPolicyIdentity) must not trigger warning:\n%s", out.String())
		}
	})

	// N45: aligned repo with curation_exclude must NOT trigger false policy mismatch in doctor.
	t.Run("N45_aligned_curation_exclude_has_no_false_policy_warning", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte("package pkg\nfunc A() int { return 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "pkg", "gen.go"), []byte("package pkg\nfunc Gen() int { return 2 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var out, errs bytes.Buffer
		if code := executeCLI([]string{"--repo", root, "init", "--locale", "en-US"}, &out, &errs); code != ExitOK {
			t.Fatalf("init failed: %d %s %s", code, out.String(), errs.String())
		}
		// Add curation_exclude before first scan so Baseline records policy identity WITH curation exclusion.
		cfgPath := config.FilePath(root)
		raw, _ := os.ReadFile(cfgPath)
		var cfgMap map[string]any
		_ = json.Unmarshal(raw, &cfgMap)
		cfgMap["curation_exclude"] = []string{"pkg/gen.go"}
		b, _ := json.MarshalIndent(cfgMap, "", "  ")
		_ = os.WriteFile(cfgPath, append(b, '\n'), 0o644)

		out.Reset()
		errs.Reset()
		if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
			t.Fatalf("scan failed: %d %s %s", code, out.String(), errs.String())
		}
		out.Reset()
		errs.Reset()
		if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != ExitOK {
			t.Fatalf("doctor failed: %d %s %s", code, out.String(), errs.String())
		}
		if strings.Contains(out.String(), "[!]") {
			t.Fatalf("N45: aligned repo with curation_exclude must have zero doctor warnings:\n%s", out.String())
		}
	})
}

// Kills N23, N24, N25: real CLI update-entry and remove-entry hitting a lock timeout
// carry RawLockErr from mcptools and print the CLI retry hint (never telling a CLI user
// to call MCP aoci_maintain).
func TestCLIUpdateAndRemoveEntryLockTimeoutUseCLIRetryHint(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	root := t.TempDir()
	srcPath := filepath.Join(root, "main.go")
	srcBytes := []byte("package main\nfunc main() {}\n")
	if err := os.WriteFile(srcPath, srcBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "init", "--locale", "en-US"}, &out, &errs); code != ExitOK {
		t.Fatalf("init failed: %d %s %s", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
		t.Fatalf("scan failed: %d %s %s", code, out.String(), errs.String())
	}
	// Populate aoci.code.txt with main.go and preserve ManagedScope in Baseline so remove-entry reaches commit lock.
	volPath := filepath.Join(root, "aoci.code.txt")
	volContent := cognition.CodeVolumeMarker + "\n===Go sources" + filepath.ToSlash(root) + "/===\n" +
		"main.go[CD9S]: F:main entry | R:- | A:main | S:Keep deterministic\n"
	if err := os.WriteFile(volPath, []byte(volContent), 0o644); err != nil {
		t.Fatal(err)
	}
	blState, exists, err := baseline.Load(root)
	if err != nil || !exists {
		t.Fatalf("load baseline: exists=%v err=%v", exists, err)
	}
	volFP, err := baseline.HashFile(volPath)
	if err != nil {
		t.Fatal(err)
	}
	blState.Files["aoci.code.txt"] = volFP
	if err := baseline.Save(root, blState); err != nil {
		t.Fatal(err)
	}

	// Plant a stale directory lock so AcquireIndexLock fails immediately (<5ms) with StaleDirNoCAS.
	lockDir := filepath.Join(root, ".aoci", "lock")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lockDir, old, old); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(srcBytes)
	srcSHA := hex.EncodeToString(sum[:])

	// N23 + N24: update-entry under held lock uses CLI hint ("retry this command"), never aoci_maintain.
	out.Reset()
	errs.Reset()
	code := executeCLI([]string{
		"--repo", root, "update-entry",
		"--path", "main.go",
		"--entry", "main.go[CD9S]: F:updated main entry | R:- | A:main | S:Keep deterministic",
		"--source-sha256", srcSHA,
	}, &out, &errs)
	combinedUpdate := out.String() + errs.String()
	if code == ExitOK {
		t.Fatalf("update-entry must fail under held stale dir lock")
	}
	if !strings.Contains(combinedUpdate, "retrying this command") || strings.Contains(combinedUpdate, "aoci_maintain") {
		t.Fatalf("N23/N24: CLI update-entry lock timeout must use CLI hint ('retrying this command') and never mention aoci_maintain:\n%s", combinedUpdate)
	}

	// N23 + N25: delete main.go so it is a real orphan, then remove-entry under held lock uses CLI hint ("retrying this command"), never aoci_maintain.
	if err := os.Remove(srcPath); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	code = executeCLI([]string{"--repo", root, "remove-entry", "--path", "main.go"}, &out, &errs)
	combinedRemove := out.String() + errs.String()
	if code == ExitOK {
		t.Fatalf("remove-entry must fail under held stale dir lock")
	}
	if !strings.Contains(combinedRemove, "retrying this command") || strings.Contains(combinedRemove, "aoci_maintain") {
		t.Fatalf("N23/N25: CLI remove-entry lock timeout must use CLI hint ('retrying this command') and never mention aoci_maintain:\n%s", combinedRemove)
	}
}

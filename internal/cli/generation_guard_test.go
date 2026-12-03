package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/buildinfo"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/hooks"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
	"github.com/spf13/cobra"
)

func TestEveryRegisteredCLICommandIsClassifiedForGenerationGuard(t *testing.T) {
	root := newRootCmd()
	seen := map[string]bool{}
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.Run != nil || cmd.RunE != nil {
			path := cmd.CommandPath()
			seen[path] = true
			inRead := cliReadOnlyCommands[path]
			inMut := cliMutatingCommands[path]
			if inRead && inMut {
				t.Errorf("command %q is listed in both cliReadOnlyCommands and cliMutatingCommands", path)
			}
			if !inRead && !inMut {
				t.Errorf("command %q is not classified for generation guard", path)
			}
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(root)

	for path := range cliReadOnlyCommands {
		if !seen[path] && path != "aoci" && path != "aoci help" {
			t.Errorf("stale entry in cliReadOnlyCommands: %q", path)
		}
	}
	for path := range cliMutatingCommands {
		if !seen[path] {
			t.Errorf("stale entry in cliMutatingCommands: %q", path)
		}
	}
}

func snapshotRepoTree(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		sum := sha256.Sum256(data)
		snap[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotRepoTree failed: %v", err)
	}
	return snap
}

func assertRepoTreeUnchanged(t *testing.T, root string, before map[string]string, label string) {
	t.Helper()
	after := snapshotRepoTree(t, root)
	if len(before) != len(after) {
		t.Fatalf("%s modified file set: before=%d after=%d", label, len(before), len(after))
	}
	for rel, hash := range before {
		if after[rel] != hash {
			t.Fatalf("%s mutated %s (zero writes required)", label, rel)
		}
	}
}

func TestCLIGenerationGuardBlocksAllMutatingAndRecoveryCommandsWithZeroWrites(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })
	prevVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = prevVersion })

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

	// Stamp min_aoci_version: "0.3.0" in .aoci/config.json and pin binary to v0.2.0.
	cfgPath := config.FilePath(root)
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	stamped := bytes.Replace(rawCfg, []byte("\n}\n"), []byte(",\n  \"min_aoci_version\": \"0.3.0\"\n}\n"), 1)
	if err := os.WriteFile(cfgPath, stamped, 0o644); err != nil {
		t.Fatal(err)
	}

	buildinfo.Version = "v0.2.0"
	before := snapshotRepoTree(t, root)

	mutatingInvocations := [][]string{
		{"init"},
		{"init", "--agent", "claude"},
		{"scan"},
		{"config", "set", "hook_strict", "true"},
		{"update-entry", "--path", "pkg/a.go", "--entry", "x"},
		{"remove-entry", "--path", "pkg/a.go"},
		{"index", "relocate"},
		{"scope", "approval-mode", "review"},
		{"scope", "observe-policy", "informational"},
		{"scope", "budget", "set", "--mode", "observe"},
		{"scope", "rule", "add", "r1", "--action", "observe", "--pattern-kind", "directory", "--pattern", "docs", "--reason", "r"},
		{"scope", "rule", "update", "r1", "--reason", "r"},
		{"scope", "rule", "remove", "r1"},
		{"scope", "rule", "reset", "production"},
		{"scope", "safety", "opt-in", ".env"},
		{"scope", "safety", "remove", ".env"},
		{"scope", "safety", "approve"},
		{"scope", "approve"},
		{"scope", "authorize"},
		{"scope", "apply"},
		{"scope", "activate"},
		{"scope", "acknowledge"},
		{"scope", "resume"},
		{"scope", "rollback"},
		{"database", "source", "add"},
		{"database", "snapshot", "--source", "db1"},
		{"database", "verify", "--source", "db1"},
		{"database", "baseline", "accept", "--source", "db1", "--snapshot-sha", "abc"},
		{"database", "cognition", "bootstrap"},
		{"database", "cognition", "bootstrap", "resume"},
		{"database", "cognition", "bootstrap", "rollback"},
		{"cognition", "onboard", "start"},
		{"cognition", "onboard", "next"},
		{"cognition", "onboard", "resume"},
		{"cognition", "onboard", "prepare"},
		{"cognition", "onboard", "apply"},
		{"cognition", "onboard", "abort"},
		{"cognition", "bootstrap", "prepare"},
		{"cognition", "bootstrap", "approve"},
		{"cognition", "bootstrap", "apply"},
		{"cognition", "bootstrap", "resume"},
		{"cognition", "bootstrap", "rollback"},
		{"cognition", "migration", "prepare"},
		{"cognition", "migration", "approve"},
		{"cognition", "migration", "apply"},
		{"cognition", "migration", "resume"},
		{"cognition", "migration", "rollback"},
		{"cognition", "migration", "reversal", "prepare"},
		{"cognition", "migration", "reversal", "approve"},
		{"cognition", "migration", "reversal", "apply"},
		{"cognition", "migration", "reversal", "resume"},
	}

	for _, inv := range mutatingInvocations {
		args := append([]string{"--repo", root, "--json"}, inv...)
		out.Reset()
		errs.Reset()
		code := executeCLI(args, &out, &errs)
		if code != ExitConfig {
			t.Fatalf("%v: expected ExitConfig (%d), got %d\nstdout=%s\nstderr=%s", inv, ExitConfig, code, out.String(), errs.String())
		}
		var env cliJSONErrorEnvelope
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("%v: invalid JSON envelope: %v\nstdout=%s", inv, err, out.String())
		}
		if env.ErrorCode != machinecontract.StatusRepositoryGenerationUnsupported {
			t.Fatalf("%v: expected error_code=%s, got %+v", inv, machinecontract.StatusRepositoryGenerationUnsupported, env)
		}
		for _, want := range []string{"0.3.0", "v0.2.0", "--version", "docs/install.md"} {
			if !strings.Contains(env.Message, want) {
				t.Fatalf("%v: refusal message missing %q: %q", inv, want, env.Message)
			}
		}
		if strings.Contains(env.Message, `"aoci --version"`) {
			t.Fatalf("%v: refusal message must use resolved executable path, not bare aoci: %q", inv, env.Message)
		}
		assertRepoTreeUnchanged(t, root, before, strings.Join(inv, " "))
	}

	// Read-only commands MUST continue to work and write nothing;
	// status and verify MUST surface the low-version notice in both JSON and human output.
	for _, ro := range [][]string{
		{"status", "--json"},
		{"status"},
		{"config", "list", "--json"},
		{"scope", "status", "--json"},
		{"capabilities", "--json"},
	} {
		args := append([]string{"--repo", root}, ro...)
		out.Reset()
		errs.Reset()
		if code := executeCLI(args, &out, &errs); code != ExitOK {
			t.Fatalf("read-only %v failed (%d): %s %s", ro, code, out.String(), errs.String())
		}
		if ro[0] == "status" {
			if !strings.Contains(out.String(), "0.3.0") || !strings.Contains(out.String(), "v0.2.0") {
				t.Fatalf("read-only %v must surface low-version notice:\n%s", ro, out.String())
			}
		}
		assertRepoTreeUnchanged(t, root, before, "ro:"+strings.Join(ro, " "))
	}
	for _, verifyArgs := range [][]string{{"verify", "--json"}, {"verify"}} {
		out.Reset()
		errs.Reset()
		code := executeCLI(append([]string{"--repo", root}, verifyArgs...), &out, &errs)
		if code != ExitOK && code != ExitDrift {
			t.Fatalf("read-only %v must not be blocked by generation guard (got %d): %s %s", verifyArgs, code, out.String(), errs.String())
		}
		if !strings.Contains(out.String(), "0.3.0") || !strings.Contains(out.String(), "v0.2.0") {
			t.Fatalf("read-only %v must surface low-version notice:\n%s", verifyArgs, out.String())
		}
	}
	before = snapshotRepoTree(t, root)

	// Guide reports blocked upgrade stage with zero writes.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "index", "agent", "guide", "--agent", "codex", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("index agent guide failed (%d): %s %s", code, out.String(), errs.String())
	}
	var guide map[string]any
	if err := json.Unmarshal(out.Bytes(), &guide); err != nil {
		t.Fatalf("invalid guide JSON: %v\n%s", err, out.String())
	}
	if guide["stage"] != machinecontract.StatusRepositoryGenerationUnsupported || guide["next_action"] != machinecontract.MaintainActionUpgradeAOCIBinary {
		t.Fatalf("unexpected blocked guide: %+v", guide)
	}
	assertRepoTreeUnchanged(t, root, before, "index agent guide")

	// Doctor reports all generation guard states accurately (error level + absolute executable path, no dev bypass).
	// Use hooks.InspectHostBinaryBindings so path normalization (EvalSymlinks + forward slashes)
	// matches doctor on Linux, macOS (/var -> /private/var), and Windows (C:/...).
	_, exePath := hooks.InspectHostBinaryBindings(root)
	if exePath == "" || !filepath.IsAbs(filepath.FromSlash(exePath)) {
		t.Fatalf("expected absolute normalized executable path from hooks.InspectHostBinaryBindings, got %q", exePath)
	}
	for _, tc := range []struct {
		ver      string
		wantCode int
		wantSub  string
		wantExe  bool
	}{
		{"v0.2.0", 1, "[✗] Repository generation (min_aoci_version): requires 0.3.0, but running binary is v0.2.0", true},
		{"v0.2.0-rc10-4-gabcdef0", 1, "[✗] Repository generation (min_aoci_version): requires 0.3.0, but running binary is v0.2.0-rc10-4-gabcdef0", true},
		{"v0.3.0", ExitOK, "[✓] Repository generation (min_aoci_version): requires 0.3.0, running binary is v0.3.0", false},
		{"v0.3.0-2-gabcdef0", ExitOK, "[✓] Repository generation (min_aoci_version): requires 0.3.0, running binary is v0.3.0-2-gabcdef0", false},
		{"dev", 1, "[✗] Repository generation (min_aoci_version): requires 0.3.0, but running binary reports unparseable version \"dev\"", true},
	} {
		buildinfo.Version = tc.ver
		out.Reset()
		errs.Reset()
		code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs)
		if code != tc.wantCode {
			t.Fatalf("doctor (ver=%s) got exit %d, want %d:\n%s", tc.ver, code, tc.wantCode, out.String())
		}
		if !strings.Contains(out.String(), tc.wantSub) {
			t.Fatalf("doctor (ver=%s) missing %q:\n%s", tc.ver, tc.wantSub, out.String())
		}
		if tc.wantExe {
			if !strings.Contains(out.String(), exePath) || !strings.Contains(out.String(), "--version") {
				t.Fatalf("doctor (ver=%s) must use absolute executable path %q in upgrade guidance:\n%s", tc.ver, exePath, out.String())
			}
			if strings.Contains(out.String(), `"aoci --version"`) {
				t.Fatalf("doctor (ver=%s) must not use bare aoci in upgrade guidance:\n%s", tc.ver, out.String())
			}
		}
		assertRepoTreeUnchanged(t, root, before, "doctor:"+tc.ver)
	}

	// Invalid min_aoci_version fails closed on writes naming field + expected format, and reports error in doctor.
	badCfg := bytes.Replace(stamped, []byte(`"min_aoci_version": "0.3.0"`), []byte(`"min_aoci_version": "not-a-semver"`), 1)
	if err := os.WriteFile(cfgPath, badCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	beforeInvalid := snapshotRepoTree(t, root)
	buildinfo.Version = "v0.3.0"
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "--json", "config", "set", "hook_strict", "true"}, &out, &errs); code != ExitConfig {
		t.Fatalf("invalid min_aoci_version must fail closed with ExitConfig, got %d: %s %s", code, out.String(), errs.String())
	}
	if !strings.Contains(out.String(), "min_aoci_version") || !strings.Contains(out.String(), "vMAJOR.MINOR.PATCH") {
		t.Fatalf("invalid min_aoci_version error must name field and expected format:\n%s", out.String())
	}
	assertRepoTreeUnchanged(t, root, beforeInvalid, "invalid config set")
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "doctor"}, &out, &errs); code != 1 {
		t.Fatalf("doctor on invalid min_aoci_version must exit 1, got %d:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "[✗]") || !strings.Contains(out.String(), "vMAJOR.MINOR.PATCH") || !strings.Contains(out.String(), exePath) {
		t.Fatalf("doctor on invalid min_aoci_version missing error/format/abs-path:\n%s", out.String())
	}
	if err := os.WriteFile(cfgPath, stamped, 0o644); err != nil {
		t.Fatal(err)
	}

	// Pending transaction receipt on higher-gen repo: recovery command must STILL
	// be blocked by generation guard rather than resumed by an older binary.
	buildinfo.Version = "v0.2.0"
	txnDir := filepath.Join(root, ".aoci", "transactions")
	if err := os.MkdirAll(txnDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(txnDir, "pending-future.json"), []byte(`{"operation":"scope_change"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	beforePending := snapshotRepoTree(t, root)
	out.Reset()
	errs.Reset()
	code := executeCLI([]string{"--repo", root, "--json", "scope", "resume"}, &out, &errs)
	if code != ExitConfig || !strings.Contains(out.String(), machinecontract.StatusRepositoryGenerationUnsupported) {
		t.Fatalf("pending-txn scope resume must stop on generation guard, got code=%d out=%s err=%s", code, out.String(), errs.String())
	}
	assertRepoTreeUnchanged(t, root, beforePending, "pending-txn scope resume")
}

func TestCLIGenerationGuardReadOnlyCommandsSucceedWhenLocaleKeyAbsent(t *testing.T) {
	prevLocale := textassets.ActiveLocale()
	prevVer := buildinfo.Version
	t.Cleanup(func() {
		textassets.SetActiveLocale(prevLocale)
		buildinfo.Version = prevVer
	})
	textassets.SetActiveLocale(textassets.DefaultLocale)
	buildinfo.Version = "v0.3.0"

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

	// Remove "locale" from config.json and set min_aoci_version higher than running binary.
	cfgPath := config.FilePath(root)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfgMap map[string]any
	if err := json.Unmarshal(raw, &cfgMap); err != nil {
		t.Fatal(err)
	}
	delete(cfgMap, "locale")
	cfgMap["min_aoci_version"] = "0.3.0"
	stamped, err := json.MarshalIndent(cfgMap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(stamped, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	buildinfo.Version = "v0.2.0"
	origCfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotRepoTree(t, root)

	for _, tc := range []struct {
		args       []string
		allowDrift bool
		wantNotice bool
		writesLog  bool
	}{
		{[]string{"status", "--json"}, false, true, false},
		{[]string{"config", "get", "hook_strict"}, false, false, false},
		{[]string{"config", "list"}, false, false, false},
		{[]string{"scope", "show"}, false, false, false},
		{[]string{"index", "header", "show"}, false, false, true},
		{[]string{"verify", "--json"}, true, true, true},
	} {
		out.Reset()
		errs.Reset()
		code := executeCLI(append([]string{"--repo", root}, tc.args...), &out, &errs)
		combined := out.String() + errs.String()
		if code != ExitOK && !(tc.allowDrift && code == ExitDrift) {
			t.Fatalf("read-only %v failed on locale-less higher-gen config (code=%d): %s", tc.args, code, combined)
		}
		if strings.Contains(combined, "materialize legacy project locale") || strings.Contains(combined, machinecontract.StatusRepositoryGenerationUnsupported) {
			t.Fatalf("read-only %v must not hit generation guard backfill error: %s", tc.args, combined)
		}
		if tc.wantNotice && (!strings.Contains(out.String(), "generation_notice") || !strings.Contains(out.String(), "0.3.0")) {
			t.Fatalf("read-only %v must surface generation_notice:\n%s", tc.args, out.String())
		}
		afterCfgBytes, readErr := os.ReadFile(cfgPath)
		if readErr != nil || !bytes.Equal(origCfgBytes, afterCfgBytes) {
			t.Fatalf("read-only %v mutated .aoci/config.json (err=%v)", tc.args, readErr)
		}
		if !tc.writesLog {
			assertRepoTreeUnchanged(t, root, before, "locale-less:"+strings.Join(tc.args, " "))
		}
	}
}

func TestCLIConfigDuplicateAndOversizeErrorsPreserveReasonInBothLocales(t *testing.T) {
	prevLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(prevLocale) })

	for _, tc := range []struct {
		locale     string
		wantDup    string
		wantTooBig string
	}{
		{textassets.DefaultLocale, "duplicate key", "4 MiB"},
		{textassets.LegacyLocale, "重复键", "超过 4 MiB"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			textassets.SetActiveLocale(tc.locale)

			rootDup := t.TempDir()
			_ = os.MkdirAll(filepath.Join(rootDup, ".aoci"), 0o755)
			_ = os.WriteFile(config.FilePath(rootDup), []byte(`{"locale":"`+tc.locale+`","foo":1,"FOO":2}`+"\n"), 0o644)
			var out, errs bytes.Buffer
			code := executeCLI([]string{"--repo", rootDup, "--json", "config", "list"}, &out, &errs)
			if code != ExitConfig {
				t.Fatalf("expected ExitConfig on duplicate key, got %d: %s %s", code, out.String(), errs.String())
			}
			combined := out.String() + errs.String()
			if !strings.Contains(combined, tc.wantDup) || !strings.Contains(combined, "FOO") {
				t.Fatalf("locale=%s duplicate key error was generalized:\n%s", tc.locale, combined)
			}

			rootBig := t.TempDir()
			_ = os.MkdirAll(filepath.Join(rootBig, ".aoci"), 0o755)
			_ = os.WriteFile(config.FilePath(rootBig), []byte(`{"locale":"`+tc.locale+`","blob":"`+strings.Repeat("a", (4<<20)+64)+`"}`), 0o644)
			out.Reset()
			errs.Reset()
			code = executeCLI([]string{"--repo", rootBig, "--json", "config", "list"}, &out, &errs)
			if code != ExitConfig {
				t.Fatalf("expected ExitConfig on >4 MiB config, got %d: %s %s", code, out.String(), errs.String())
			}
			combined = out.String() + errs.String()
			if !strings.Contains(combined, tc.wantTooBig) {
				t.Fatalf("locale=%s oversize error was generalized:\n%s", tc.locale, combined)
			}
		})
	}
}

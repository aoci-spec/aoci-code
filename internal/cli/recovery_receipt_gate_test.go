package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/textassets"
)

// An MCP write receipt left under .aoci/transactions keeps the read-only
// surfaces open, refuses writes, and the Guide names both the file and the
// tool that closes it. Until v0.1.0-rc15 the CLI ignored such receipts while
// Overview refused on them, and nothing told the operator which file (#74).
func TestMCPWriteReceiptsKeepReadOnlyCommandsOpenAndGuideNamesTheClosure(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := executeCLI(append([]string{"--repo", root}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, out, errs := run("init", "--locale", "en-US"); code != ExitOK {
		t.Fatalf("init: %d %s %s", code, out, errs)
	}
	if code, out, errs := run("scan", "--quiet"); code != ExitOK {
		t.Fatalf("scan: %d %s %s", code, out, errs)
	}
	directory := filepath.Join(root, ".aoci", "transactions")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "remove-deadbeef.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, out, errs := run("verify", "--json")
	var report struct {
		Governance struct {
			RecoveryPending bool     `json:"recovery_pending"`
			Files           []string `json:"pending_transaction_files"`
		} `json:"governance"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("verify must stay available and answer JSON: %v\n%s\n%s", err, out, errs)
	}
	if !report.Governance.RecoveryPending || strings.Join(report.Governance.Files, ",") != "remove-deadbeef.json" {
		t.Fatalf("verify must name the receipt: %+v", report.Governance)
	}

	if code, out, errs := run("--json", "scan"); code != ExitInvalid || !strings.Contains(out+errs, "cognition_recovery_pending") ||
		!strings.Contains(out+errs, "remove-deadbeef.json") {
		t.Fatalf("a write must wait for the receipt and say which one: %d %s %s", code, out, errs)
	}

	_, out, errs = run("index", "agent", "guide", "--agent", "codex", "--json")
	var guide struct {
		Complete bool `json:"complete"`
		Stop     *struct {
			AffectedAsset  string `json:"affected_asset"`
			RuleCode       string `json:"rule_code"`
			SafeNextAction string `json:"safe_next_action"`
		} `json:"stop"`
	}
	if err := json.Unmarshal([]byte(out), &guide); err != nil {
		t.Fatalf("guide must stay available and answer JSON: %v\n%s\n%s", err, out, errs)
	}
	if guide.Complete || guide.Stop == nil || guide.Stop.RuleCode != "recovery_pending" ||
		guide.Stop.AffectedAsset != ".aoci/transactions/remove-deadbeef.json" ||
		!strings.Contains(guide.Stop.SafeNextAction, "aoci_remove_entry") {
		t.Fatalf("guide must name the receipt and its closure: %+v", guide.Stop)
	}

	// The read-only surfaces and the human closure stay open; a foreign file
	// is listed beside the receipt, each with its own closure.
	for _, args := range [][]string{{"--json", "check"}, {"--json", "status"}, {"--json", "scope", "status"},
		{"--json", "remove-entry", "--path", "main.go"}} {
		if _, out, errs := run(args...); strings.Contains(out+errs, "cognition_recovery_pending") {
			t.Fatalf("%v must not be gated: %s %s", args, out, errs)
		}
	}
	if err := os.WriteFile(filepath.Join(directory, "note.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, out, errs = run("verify", "--json")
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("verify: %v\n%s\n%s", err, out, errs)
	}
	if strings.Join(report.Governance.Files, ",") != "note.json,remove-deadbeef.json" {
		t.Fatalf("verify must list every receipt: %+v", report.Governance)
	}
	_, out, _ = run("index", "agent", "guide", "--agent", "codex", "--json")
	guide.Stop = nil
	if err := json.Unmarshal([]byte(out), &guide); err != nil || guide.Stop == nil ||
		!strings.Contains(guide.Stop.SafeNextAction, "note.json") || !strings.Contains(guide.Stop.SafeNextAction, "by hand") ||
		!strings.Contains(guide.Stop.SafeNextAction, "aoci_remove_entry") {
		t.Fatalf("guide must name both receipts with their closures: err=%v stop=%+v", err, guide.Stop)
	}
}

// A superseded optimization receipt can leave Maintain blocked even after
// the original batch returns write_conflict (#257).
func TestEntriesReceiptGuideLimitsReplay(t *testing.T) {
	for _, tc := range []struct {
		locale, replay, stop string
	}{
		{"en-US", "original complete batch", "stop retrying"},
		{"zh-CN", "原始完整批次", "停止重试"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			root := t.TempDir()
			mustCLI(t, root, "init", "--locale", tc.locale)
			mustCLI(t, root, "scan", "--quiet")
			dir := filepath.Join(root, ".aoci", "transactions")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			const file = "entries-deadbeef.json"
			if err := os.WriteFile(filepath.Join(dir, file), []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			guide := volumeGuideJSON(t, root)
			if guide.NextAction != "blocked" || guide.Stop == nil || guide.Stop.RuleCode != "recovery_pending" {
				t.Fatalf("expected a pending receipt stop, got %+v", guide.Stop)
			}
			for _, want := range []string{file, tc.replay, "aoci_update_entry", "write_conflict", tc.stop, "docs/troubleshooting.md"} {
				if !strings.Contains(guide.Stop.SafeNextAction, want) {
					t.Errorf("recovery guidance missing %q in %q", want, guide.Stop.SafeNextAction)
				}
			}
		})
	}
}

// Every receipt kind, and a kind nobody wrote, resolves to a closure that
// names the file; a missing catalogue key would surface as a text-asset error.
func TestRecoveryPendingActionNamesEveryKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"database-bootstrap", "bootstrap", "migration", "reversal", "scope", "remove", "entries", "header", "unknown", "never-written"} {
		action := recoveryPendingAction(kind, kind+"-x.json")
		if !strings.Contains(action, kind+"-x.json") || strings.Contains(action, "text_asset_error") {
			t.Fatalf("%s: %q", kind, action)
		}
	}
}

// With receipts of several kinds pending, only the commands every kind allows
// run: a layout receipt beside a remove receipt keeps verify closed.
func TestRecoveryGateTakesTheNarrowestKind(t *testing.T) {
	if !recoveryGateAllows("remove", "aoci verify") || recoveryGateAllows("bootstrap", "aoci verify") ||
		!recoveryGateAllows("bootstrap", "aoci index agent guide") || !recoveryGateAllows("remove", "aoci remove-entry") ||
		recoveryGateAllows("entries", "aoci remove-entry") || !recoveryGateAllows("entries", "aoci update-entry") ||
		!recoveryGateAllows("header", "aoci index header show") || recoveryGateAllows("header", "aoci update-entry") ||
		recoveryGateAllows("unknown", "aoci scan") || !recoveryGateAllows("unknown", "aoci check") {
		t.Fatal("per-kind allowances changed")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := executeCLI(append([]string{"--repo", root}, args...), &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	if code, out := run("--quiet", "init", "--locale", "en-US"); code != ExitOK {
		t.Fatalf("init: %d %s", code, out)
	}
	directory := filepath.Join(root, ".aoci", "transactions")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"remove-deadbeef.json", "bootstrap-1.json"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := run("--json", "verify"); code != ExitInvalid || !strings.Contains(out, "cognition_recovery_pending") {
		t.Fatalf("a layout receipt beside a remove receipt must keep verify closed: %d %s", code, out)
	}
}

// Receiptless .aoci-cas.{intent,swap} files beside formal assets or
// .aoci/baseline.json must stay strictly read-only on verify/check/status/guide,
// classify settleable vs unsettleable leftovers accurately (pointing
// next_action at no-argument aoci_maintain only when settleable, and keeping
// next_action=blocked without looping for swap-only or target==new+unrelated-swap
// leftovers), format accurate atomic-write guidance in both en-US and zh-CN
// (never claiming the file is a foreign receipt under .aoci/transactions and
// never advising "restore the asset from Git"), and preserve receipt-mode
// guidance when a real transaction receipt exists beside it.
func TestReceiptlessPendingAtomicWriteGuideAndReadOnlySurfaces(t *testing.T) {
	for _, tc := range []struct {
		locale          string
		wantInAction    string
		forbidInAction  string
		forbidGitAdvice string
		forbidInCause   string
		wantInHumanNext string
	}{
		{
			locale:          "en-US",
			wantInAction:    "aoci_maintain",
			forbidInAction:  "not a receipt AOCI writes",
			forbidGitAdvice: "restore the asset from Git",
			forbidInCause:   "unfinished transaction receipts exist under .aoci/transactions",
			wantInHumanNext: "aoci_maintain",
		},
		{
			locale:          "zh-CN",
			wantInAction:    "aoci_maintain",
			forbidInAction:  "不是 AOCI 写出的收据",
			forbidGitAdvice: "用 Git 恢复目标资产",
			forbidInCause:   ".aoci/transactions 下存在未完成的事务收据",
			wantInHumanNext: "aoci_maintain",
		},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) (int, string, string) {
				var stdout, stderr bytes.Buffer
				code := executeCLI(append([]string{"--repo", root}, args...), &stdout, &stderr)
				return code, stdout.String(), stderr.String()
			}
			if code, out, errs := run("init", "--locale", tc.locale); code != ExitOK {
				t.Fatalf("init: %d %s %s", code, out, errs)
			}
			if code, out, errs := run("scan", "--quiet"); code != ExitOK {
				t.Fatalf("scan: %d %s %s", code, out, errs)
			}

			// 1. Settleable receiptless intent-only leftover -> next_action points at Maintain.
			intent := filepath.Join(root, "aoci.code.txt.aoci-cas.intent")
			if err := os.WriteFile(intent, []byte(`{"target":"aoci.code.txt","expected_sha256":"`+strings.Repeat("a", 64)+`","new_sha256":"`+strings.Repeat("b", 64)+`"}`), 0o644); err != nil {
				t.Fatal(err)
			}

			code, out, errs := run("verify", "--json")
			if code != ExitDrift {
				t.Fatalf("verify exit = %d, want %d: %s %s", code, ExitDrift, out, errs)
			}
			var verifyRep struct {
				GovernanceAligned bool `json:"governance_aligned"`
				Governance        struct {
					RecoveryPending    bool   `json:"recovery_pending"`
					NextRequiredAction string `json:"next_required_action"`
				} `json:"governance"`
			}
			if err := json.Unmarshal([]byte(out), &verifyRep); err != nil {
				t.Fatalf("verify json: %v\n%s", err, out)
			}
			if verifyRep.GovernanceAligned || !verifyRep.Governance.RecoveryPending ||
				verifyRep.Governance.NextRequiredAction != "call_no_argument_aoci_maintain_for_current_machine_batch" {
				t.Fatalf("settleable verify governance mismatch: %+v", verifyRep)
			}
			_, verifyHuman, _ := run("verify")
			if !strings.Contains(verifyHuman, tc.wantInHumanNext) {
				t.Fatalf("settleable verify human output must mention %q:\n%s", tc.wantInHumanNext, verifyHuman)
			}

			code, out, errs = run("check", "--json")
			if code != ExitDrift {
				t.Fatalf("check exit = %d, want %d: %s %s", code, ExitDrift, out, errs)
			}
			var checkRep struct {
				OK         bool   `json:"ok"`
				NextAction string `json:"next_action"`
			}
			if err := json.Unmarshal([]byte(out), &checkRep); err != nil {
				t.Fatalf("check json: %v\n%s", err, out)
			}
			if checkRep.OK || checkRep.NextAction != "call_no_argument_aoci_maintain_for_current_machine_batch" {
				t.Fatalf("settleable check report mismatch: %+v", checkRep)
			}

			_, out, _ = run("status", "--json")
			var statusRep struct {
				Governance *struct {
					Aligned    bool   `json:"aligned"`
					NextAction string `json:"next_action"`
				} `json:"governance"`
			}
			if err := json.Unmarshal([]byte(out), &statusRep); err != nil {
				t.Fatalf("status json: %v\n%s", err, out)
			}
			if statusRep.Governance == nil || statusRep.Governance.Aligned ||
				statusRep.Governance.NextAction != "call_no_argument_aoci_maintain_for_current_machine_batch" {
				t.Fatalf("settleable status governance mismatch: %+v", statusRep.Governance)
			}

			_, out, errs = run("index", "agent", "guide", "--agent", "claude-code", "--json")
			var guide struct {
				Complete   bool   `json:"complete"`
				NextAction string `json:"next_action"`
				Stop       *struct {
					AffectedAsset  string `json:"affected_asset"`
					Field          string `json:"field"`
					RuleCode       string `json:"rule_code"`
					Expected       string `json:"expected"`
					Cause          string `json:"cause"`
					SafeNextAction string `json:"safe_next_action"`
				} `json:"stop"`
			}
			if err := json.Unmarshal([]byte(out), &guide); err != nil {
				t.Fatalf("settleable guide json: %v\n%s\n%s", err, out, errs)
			}
			if guide.Complete || guide.NextAction != "call_no_argument_aoci_maintain_for_current_machine_batch" || guide.Stop == nil {
				t.Fatalf("settleable guide mismatch: %+v", guide)
			}
			if guide.Stop.RuleCode != "recovery_pending" || guide.Stop.Field != "atomic_exchange" ||
				guide.Stop.Expected != "no_pending_atomic_write" || guide.Stop.AffectedAsset != "aoci.code.txt.aoci-cas.intent" {
				t.Fatalf("settleable guide stop fields mismatch: %+v", guide.Stop)
			}
			if !strings.Contains(guide.Stop.SafeNextAction, tc.wantInAction) ||
				strings.Contains(guide.Stop.SafeNextAction, tc.forbidInAction) ||
				strings.Contains(guide.Stop.SafeNextAction, tc.forbidGitAdvice) ||
				strings.Contains(guide.Stop.Cause, tc.forbidInCause) {
				t.Fatalf("settleable guide stop wording mismatch: %+v", guide.Stop)
			}
			if _, err := os.Lstat(intent); err != nil {
				t.Fatalf("read-only CLI commands must not delete %s: %v", intent, err)
			}
			if err := os.Remove(intent); err != nil {
				t.Fatal(err)
			}

			// 2. Unsettleable swap-only leftover -> verify/check/status/guide must stay blocked (no loop!).
			swap := filepath.Join(root, "aoci.code.txt.aoci-cas.swap")
			if err := os.WriteFile(swap, []byte("swap bytes\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, out, _ = run("verify", "--json")
			verifyRep = struct {
				GovernanceAligned bool `json:"governance_aligned"`
				Governance        struct {
					RecoveryPending    bool   `json:"recovery_pending"`
					NextRequiredAction string `json:"next_required_action"`
				} `json:"governance"`
			}{}
			if err := json.Unmarshal([]byte(out), &verifyRep); err != nil || !verifyRep.Governance.RecoveryPending || verifyRep.Governance.NextRequiredAction != "blocked" {
				t.Fatalf("unsettleable verify must stay blocked without looping: err=%v rep=%+v", err, verifyRep)
			}
			_, verifyHumanManual, _ := run("verify")
			if !strings.Contains(verifyHumanManual, "index agent guide") {
				t.Fatalf("unsettleable verify human output must point to index agent guide:\n%s", verifyHumanManual)
			}
			// T15: human verify and status must use the dedicated manual next-step sentence,
			// not the generic receipt recovery sentence.
			wantManualNext := "cannot be auto-settled"
			if tc.locale == textassets.LegacyLocale {
				wantManualNext = "无法自动结清"
			}
			if !strings.Contains(verifyHumanManual, wantManualNext) {
				t.Fatalf("T15: unsettleable verify human output missing manual next step %q:\n%s", wantManualNext, verifyHumanManual)
			}
			_, checkHumanManual, _ := run("check")
			if !strings.Contains(checkHumanManual, wantManualNext) {
				t.Fatalf("T15: unsettleable check human output missing manual next step %q:\n%s", wantManualNext, checkHumanManual)
			}
			_, out, _ = run("check", "--json")
			checkRep = struct {
				OK         bool   `json:"ok"`
				NextAction string `json:"next_action"`
			}{}
			if err := json.Unmarshal([]byte(out), &checkRep); err != nil || checkRep.OK || checkRep.NextAction != "blocked" {
				t.Fatalf("unsettleable check must stay blocked without looping: err=%v rep=%+v", err, checkRep)
			}
			_, out, _ = run("index", "agent", "guide", "--agent", "claude-code", "--json")
			guide.Stop = nil
			var guideWithInstr struct {
				Complete     bool     `json:"complete"`
				NextAction   string   `json:"next_action"`
				Instructions []string `json:"instructions"`
				Stop         *struct {
					AffectedAsset  string `json:"affected_asset"`
					Field          string `json:"field"`
					RuleCode       string `json:"rule_code"`
					Expected       string `json:"expected"`
					Cause          string `json:"cause"`
					SafeNextAction string `json:"safe_next_action"`
				} `json:"stop"`
			}
			if err := json.Unmarshal([]byte(out), &guideWithInstr); err != nil || guideWithInstr.Stop == nil {
				t.Fatalf("unsettleable guide json: %v\n%s", err, out)
			}
			if guideWithInstr.NextAction != "blocked" || guideWithInstr.Stop.Field != "atomic_exchange" ||
				guideWithInstr.Stop.AffectedAsset != "aoci.code.txt.aoci-cas.swap" {
				t.Fatalf("unsettleable guide must stay blocked with atomic_exchange stop: %+v %+v", guideWithInstr, guideWithInstr.Stop)
			}
			// T14: unsettleable Guide wording must use the manual-removal text, not the auto-settle text.
			wantManualGuide := "cannot settle without changing asset bytes"
			forbidAutoGuide := "to remove provable exchange files"
			if tc.locale == textassets.LegacyLocale {
				wantManualGuide = "不可自动结清"
				forbidAutoGuide = "删除可证明的交换文件"
			}
			if !strings.Contains(guideWithInstr.Stop.SafeNextAction, wantManualGuide) ||
				strings.Contains(guideWithInstr.Stop.SafeNextAction, forbidAutoGuide) ||
				!strings.Contains(guideWithInstr.Stop.SafeNextAction, tc.wantInAction) ||
				strings.Contains(guideWithInstr.Stop.SafeNextAction, tc.forbidInAction) ||
				strings.Contains(guideWithInstr.Stop.SafeNextAction, tc.forbidGitAdvice) ||
				strings.Contains(guideWithInstr.Stop.Cause, tc.forbidInCause) {
				t.Fatalf("T14: unsettleable guide stop wording mismatch: %+v", guideWithInstr.Stop)
			}
			if _, err := os.Lstat(swap); err != nil {
				t.Fatalf("read-only CLI commands must not delete %s: %v", swap, err)
			}

			// 2b. Mixed state: settleable aoci.txt.aoci-cas.intent + unsettleable aoci.code.txt.aoci-cas.swap.
			// Overall next_action stays blocked, while Guide distinguishes per-file settleable vs manual wording.
			rootRaw, err := os.ReadFile(filepath.Join(root, "aoci.txt"))
			if err != nil {
				t.Fatal(err)
			}
			rootSum := sha256.Sum256(rootRaw)
			rootIntentBytes, _ := json.Marshal(map[string]string{
				"target":          "aoci.txt",
				"expected_sha256": hex.EncodeToString(rootSum[:]),
				"new_sha256":      strings.Repeat("b", 64),
			})
			rootIntent := filepath.Join(root, "aoci.txt.aoci-cas.intent")
			if err := os.WriteFile(rootIntent, rootIntentBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			_, out, _ = run("index", "agent", "guide", "--agent", "claude-code", "--json")
			guideWithInstr = struct {
				Complete     bool     `json:"complete"`
				NextAction   string   `json:"next_action"`
				Instructions []string `json:"instructions"`
				Stop         *struct {
					AffectedAsset  string `json:"affected_asset"`
					Field          string `json:"field"`
					RuleCode       string `json:"rule_code"`
					Expected       string `json:"expected"`
					Cause          string `json:"cause"`
					SafeNextAction string `json:"safe_next_action"`
				} `json:"stop"`
			}{}
			if err := json.Unmarshal([]byte(out), &guideWithInstr); err != nil || guideWithInstr.Stop == nil {
				t.Fatalf("mixed guide json: %v\n%s", err, out)
			}
			if guideWithInstr.NextAction != "blocked" {
				t.Fatalf("mixed state guide must stay blocked, got %q", guideWithInstr.NextAction)
			}
			var sawSettleableRoot, sawManualCode bool
			for _, line := range guideWithInstr.Instructions {
				if strings.HasPrefix(line, "aoci.txt.aoci-cas.intent") && strings.Contains(line, forbidAutoGuide) && !strings.Contains(line, wantManualGuide) {
					sawSettleableRoot = true
				}
				if strings.HasPrefix(line, "aoci.code.txt.aoci-cas.swap") && strings.Contains(line, wantManualGuide) && !strings.Contains(line, forbidAutoGuide) {
					sawManualCode = true
				}
			}
			if !sawSettleableRoot || !sawManualCode {
				t.Fatalf("mixed-state guide must distinguish settleable vs manual per file: root=%v code=%v instructions=%#v",
					sawSettleableRoot, sawManualCode, guideWithInstr.Instructions)
			}
			_ = os.Remove(rootIntent)

			// 3. Once a real receipt exists under .aoci/transactions, receipt-mode guidance wins.
			txDir := filepath.Join(root, ".aoci", "transactions")
			if err := os.MkdirAll(txDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(txDir, "remove-deadbeef.json"), []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, out, _ = run("index", "agent", "guide", "--agent", "claude-code", "--json")
			guide.Stop = nil
			if err := json.Unmarshal([]byte(out), &guide); err != nil || guide.Stop == nil {
				t.Fatalf("guide with receipt json: %v\n%s", err, out)
			}
			if guide.NextAction != "blocked" || guide.Stop.Field != "transactions" ||
				guide.Stop.AffectedAsset != ".aoci/transactions/remove-deadbeef.json" {
				t.Fatalf("receipt beside atomic write must preserve receipt stop: %+v %+v", guide, guide.Stop)
			}
		})
	}
}

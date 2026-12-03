package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/engine"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestUnevaluatedCodeDriftConsistentAcrossVerifyScopeGuideEngineAndHuman(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(root, "pkg", "a.go")
	if err := os.WriteFile(srcPath, []byte("package pkg\nfunc A() int { return 1 }\n"), 0o644); err != nil {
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

	// Mutate source AND drop sensitive_name_rules to induce scope_change_required while real stale exists.
	if err := os.WriteFile(srcPath, []byte("package pkg\nfunc A() int { return 2 }\n"), 0o644); err != nil {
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
	origRules := cfgMap["sensitive_name_rules"]
	delete(cfgMap, "sensitive_name_rules")
	mutatedCfg, err := json.MarshalIndent(cfgMap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(mutatedCfg, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. verify --json
	out.Reset()
	errs.Reset()
	code := executeCLI([]string{"--repo", root, "verify", "--json"}, &out, &errs)
	if code != ExitDrift {
		t.Fatalf("verify --json expected exit %d, got %d: %s %s", ExitDrift, code, out.String(), errs.String())
	}
	var verifyDoc struct {
		Governance json.RawMessage `json:"governance"`
	}
	if err := json.Unmarshal(out.Bytes(), &verifyDoc); err != nil {
		t.Fatalf("verify --json decode: %v\n%s", err, out.String())
	}
	var verifyGov map[string]any
	if err := json.Unmarshal(verifyDoc.Governance, &verifyGov); err != nil {
		t.Fatal(err)
	}
	if verifyGov["code_drift_status"] != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		verifyGov["code_drift_status_reason"] != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("verify governance missing unevaluated drift status: %v", verifyGov)
	}

	// 2. engine.Governance().Facts matches verify --json byte-for-byte (compact JSON) and projects fields.
	repo, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	engGov, err := repo.Governance()
	if err != nil {
		t.Fatal(err)
	}
	if engGov.CodeDriftStatus != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		engGov.CodeDriftStatusReason != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("engine Governance projection mismatch: %+v", engGov)
	}
	var compactVerify bytes.Buffer
	if err := json.Compact(&compactVerify, verifyDoc.Governance); err != nil {
		t.Fatal(err)
	}
	if string(engGov.Facts) != compactVerify.String() {
		t.Fatalf("engine Governance.Facts differs from verify --json governance:\nengine=%s\nverify=%s", engGov.Facts, compactVerify.String())
	}

	// 3. scope status --json
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "status", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope status --json failed (%d): %s %s", code, out.String(), errs.String())
	}
	var scopeDoc map[string]any
	if err := json.Unmarshal(out.Bytes(), &scopeDoc); err != nil {
		t.Fatal(err)
	}
	if scopeDoc["code_drift_status"] != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		scopeDoc["code_drift_status_reason"] != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("scope status --json missing unevaluated drift status: %v", scopeDoc)
	}

	// 4. index agent guide --agent claude --json
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "index", "agent", "guide", "--agent", "claude", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("guide --json failed (%d): %s %s", code, out.String(), errs.String())
	}
	var guideDoc struct {
		Governance map[string]any `json:"governance"`
	}
	if err := json.Unmarshal(out.Bytes(), &guideDoc); err != nil {
		t.Fatal(err)
	}
	if guideDoc.Governance["code_drift_status"] != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		guideDoc.Governance["code_drift_status_reason"] != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("guide governance missing unevaluated drift status: %v", guideDoc.Governance)
	}

	// 4a. status --json (S5) carries code_drift_status & code_drift_status_reason.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "status", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("status --json failed (%d): %s %s", code, out.String(), errs.String())
	}
	var statusDoc struct {
		Governance map[string]any `json:"governance"`
	}
	if err := json.Unmarshal(out.Bytes(), &statusDoc); err != nil {
		t.Fatalf("status --json decode: %v\n%s", err, out.String())
	}
	if statusDoc.Governance["code_drift_status"] != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		statusDoc.Governance["code_drift_status_reason"] != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("S5: status --json governance missing unevaluated drift status: %v", statusDoc.Governance)
	}

	// 4b. MCP aoci_maintain governance carries the same unevaluated drift status.
	session, err := repo.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	maintainRes, err := session.Call(context.Background(), "aoci_maintain", nil)
	if err != nil {
		t.Fatal(err)
	}
	var maintainDoc struct {
		Governance map[string]any `json:"governance"`
	}
	if err := json.Unmarshal([]byte(maintainRes.Text), &maintainDoc); err != nil {
		t.Fatalf("maintain decode: %v\n%s", err, maintainRes.Text)
	}
	if maintainDoc.Governance["code_drift_status"] != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		maintainDoc.Governance["code_drift_status_reason"] != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("maintain governance missing unevaluated drift status: %v", maintainDoc.Governance)
	}

	// 5. Human output on verify and scope status in both en-US and zh-CN
	origLocale := cfgMap["locale"]
	for _, tc := range []struct {
		locale string
		want   string
	}{
		{textassets.DefaultLocale, "not evaluated due to blocker (scope_change_required)"},
		{textassets.LegacyLocale, "因阻断未评估（scope_change_required）"},
	} {
		cfgMap["locale"] = tc.locale
		locBytes, err := json.MarshalIndent(cfgMap, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, append(locBytes, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		errs.Reset()
		_ = executeCLI([]string{"--repo", root, "verify"}, &out, &errs)
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("verify human (%s) missing unevaluated drift note %q:\n%s", tc.locale, tc.want, out.String())
		}
		out.Reset()
		errs.Reset()
		_ = executeCLI([]string{"--repo", root, "scope", "status"}, &out, &errs)
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("scope status human (%s) missing unevaluated drift note %q:\n%s", tc.locale, tc.want, out.String())
		}
		// C07: human status summary prints the unevaluated drift caveat.
		out.Reset()
		errs.Reset()
		_ = executeCLI([]string{"--repo", root, "status"}, &out, &errs)
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("C07: status human (%s) missing unevaluated drift note %q:\n%s", tc.locale, tc.want, out.String())
		}
		// S5: one-line human Guide prints the unevaluated drift caveat.
		out.Reset()
		errs.Reset()
		_ = executeCLI([]string{"--repo", root, "index", "agent", "guide", "--agent", "claude"}, &out, &errs)
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("S5: guide human (%s) missing unevaluated drift note %q:\n%s", tc.locale, tc.want, out.String())
		}
	}
	cfgMap["locale"] = origLocale

	// 6. Restore sensitive_name_rules: immediately returns to evaluated across verify, status --json, and scope status --json (C11).
	cfgMap["sensitive_name_rules"] = origRules
	restoredCfg, err := json.MarshalIndent(cfgMap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(restoredCfg, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	_ = executeCLI([]string{"--repo", root, "verify", "--json"}, &out, &errs)
	if err := json.Unmarshal(out.Bytes(), &verifyDoc); err != nil {
		t.Fatal(err)
	}
	verifyGov = nil
	if err := json.Unmarshal(verifyDoc.Governance, &verifyGov); err != nil {
		t.Fatal(err)
	}
	if verifyGov["code_drift_status"] != machinecontract.CodeDriftStatusEvaluated {
		t.Fatalf("restored verify governance expected evaluated, got %v", verifyGov["code_drift_status"])
	}
	if _, hasReason := verifyGov["code_drift_status_reason"]; hasReason {
		t.Fatalf("evaluated governance must omit code_drift_status_reason, got %v", verifyGov["code_drift_status_reason"])
	}
	// C11: scope status --json on evaluated Volumes repo reports code_drift_status=evaluated.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "status", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("restored scope status --json failed (%d): %s %s", code, out.String(), errs.String())
	}
	scopeDoc = nil
	if err := json.Unmarshal(out.Bytes(), &scopeDoc); err != nil {
		t.Fatal(err)
	}
	if scopeDoc["code_drift_status"] != machinecontract.CodeDriftStatusEvaluated {
		t.Fatalf("C11: evaluated scope status expected code_drift_status=evaluated, got %v", scopeDoc["code_drift_status"])
	}
	if _, hasReason := scopeDoc["code_drift_status_reason"]; hasReason {
		t.Fatalf("C11: evaluated scope status must omit code_drift_status_reason, got %v", scopeDoc["code_drift_status_reason"])
	}
	// S5: evaluated status --json reports code_drift_status=evaluated with no reason.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "status", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("restored status --json failed (%d): %s %s", code, out.String(), errs.String())
	}
	statusDoc.Governance = nil
	if err := json.Unmarshal(out.Bytes(), &statusDoc); err != nil {
		t.Fatal(err)
	}
	if statusDoc.Governance["code_drift_status"] != machinecontract.CodeDriftStatusEvaluated {
		t.Fatalf("S5: evaluated status --json expected evaluated, got %v", statusDoc.Governance["code_drift_status"])
	}

	// 7. S5 + C09 + C10: scope status unifies unevaluated reason across budget mismatch, missing baseline, and unreadable index.
	// 7a. Budget mismatch -> scope_change_required (not budget_change_required).
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "budget", "set", "--max-tokens", "500000"}, &out, &errs); code != ExitOK {
		t.Fatalf("budget set failed (%d): %s %s", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "status", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("budget mismatch scope status failed (%d): %s %s", code, out.String(), errs.String())
	}
	scopeDoc = nil
	if err := json.Unmarshal(out.Bytes(), &scopeDoc); err != nil {
		t.Fatal(err)
	}
	if scopeDoc["code_drift_status"] != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		scopeDoc["code_drift_status_reason"] != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("S5/C09: budget mismatch scope status must report scope_change_required, got %v", scopeDoc)
	}

	// 7b. Missing baseline -> no active Baseline to compare, so code_drift_status and reason are omitted (Refs #244).
	if err := os.Remove(filepath.Join(root, ".aoci", "baseline.json")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "status", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("missing baseline scope status failed (%d): %s %s", code, out.String(), errs.String())
	}
	scopeDoc = nil
	if err := json.Unmarshal(out.Bytes(), &scopeDoc); err != nil {
		t.Fatal(err)
	}
	if _, hasStatus := scopeDoc["code_drift_status"]; hasStatus {
		t.Fatalf("missing baseline scope status must omit code_drift_status, got %v", scopeDoc["code_drift_status"])
	}
	if _, hasReason := scopeDoc["code_drift_status_reason"]; hasReason {
		t.Fatalf("missing baseline scope status must omit code_drift_status_reason, got %v", scopeDoc["code_drift_status_reason"])
	}

	// 7c. Unreadable index with aligned baseline -> code_drift_unavailable.
	if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
		t.Fatalf("rescan failed (%d): %s %s", code, out.String(), errs.String())
	}
	if err := os.Remove(filepath.Join(root, "aoci.txt")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "status", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("unreadable index scope status failed (%d): %s %s", code, out.String(), errs.String())
	}
	scopeDoc = nil
	if err := json.Unmarshal(out.Bytes(), &scopeDoc); err != nil {
		t.Fatal(err)
	}
	if scopeDoc["code_drift_status"] != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker ||
		scopeDoc["code_drift_status_reason"] != machinecontract.CodeDriftReasonUnavailable {
		t.Fatalf("S5: unreadable index scope status must report code_drift_unavailable, got %v", scopeDoc)
	}
}

func TestNoActiveBaselineOmitsCodeDriftStatusAcrossAllSurfaces(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	for _, tc := range []struct {
		name      string
		afterScan bool
	}{
		{name: "init_before_scan", afterScan: false},
		{name: "baseline_deleted_after_scan", afterScan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var out, errs bytes.Buffer
			if code := executeCLI([]string{"--repo", root, "init"}, &out, &errs); code != ExitOK {
				t.Fatalf("init failed (%d): %s %s", code, out.String(), errs.String())
			}
			if tc.afterScan {
				out.Reset()
				errs.Reset()
				if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
					t.Fatalf("scan failed (%d): %s %s", code, out.String(), errs.String())
				}
				if err := os.Remove(filepath.Join(root, ".aoci", "baseline.json")); err != nil {
					t.Fatal(err)
				}
			}

			assertOmitted := func(surface string, m map[string]any) {
				t.Helper()
				if v, ok := m["code_drift_status"]; ok {
					t.Fatalf("%s (%s): expected code_drift_status omitted without active Baseline, got %v", surface, tc.name, v)
				}
				if v, ok := m["code_drift_status_reason"]; ok {
					t.Fatalf("%s (%s): expected code_drift_status_reason omitted without active Baseline, got %v", surface, tc.name, v)
				}
			}

			// 1. verify --json
			out.Reset()
			errs.Reset()
			if code := executeCLI([]string{"--repo", root, "verify", "--json"}, &out, &errs); code != ExitDrift {
				t.Fatalf("verify --json expected exit %d, got %d: %s %s", ExitDrift, code, out.String(), errs.String())
			}
			var verifyDoc struct {
				Governance json.RawMessage `json:"governance"`
			}
			if err := json.Unmarshal(out.Bytes(), &verifyDoc); err != nil {
				t.Fatal(err)
			}
			var verifyGov map[string]any
			if err := json.Unmarshal(verifyDoc.Governance, &verifyGov); err != nil {
				t.Fatal(err)
			}
			assertOmitted("verify --json", verifyGov)

			// 2. check --json
			out.Reset()
			errs.Reset()
			if code := executeCLI([]string{"--repo", root, "check", "--json"}, &out, &errs); code != ExitDrift {
				t.Fatalf("check --json expected exit %d, got %d: %s %s", ExitDrift, code, out.String(), errs.String())
			}
			var checkDoc struct {
				Governance map[string]any `json:"governance"`
			}
			if err := json.Unmarshal(out.Bytes(), &checkDoc); err != nil {
				t.Fatal(err)
			}
			assertOmitted("check --json", checkDoc.Governance)

			// 3. scope status --json
			out.Reset()
			errs.Reset()
			if code := executeCLI([]string{"--repo", root, "scope", "status", "--json"}, &out, &errs); code != ExitOK {
				t.Fatalf("scope status --json failed (%d): %s %s", code, out.String(), errs.String())
			}
			var scopeDoc map[string]any
			if err := json.Unmarshal(out.Bytes(), &scopeDoc); err != nil {
				t.Fatal(err)
			}
			assertOmitted("scope status --json", scopeDoc)
			if scopeDoc["stage"] != "scope_change_required" {
				t.Fatalf("scope status expected stage=scope_change_required, got %v", scopeDoc["stage"])
			}
			if _, hasDrift := scopeDoc["drift"]; hasDrift {
				t.Fatalf("scope status expected drift omitted, got %v", scopeDoc["drift"])
			}

			// 4. status --json (omits governance when Baseline is absent)
			out.Reset()
			errs.Reset()
			if code := executeCLI([]string{"--repo", root, "status", "--json"}, &out, &errs); code != ExitOK {
				t.Fatalf("status --json failed (%d): %s %s", code, out.String(), errs.String())
			}
			var statusDoc map[string]any
			if err := json.Unmarshal(out.Bytes(), &statusDoc); err != nil {
				t.Fatal(err)
			}
			if _, hasGov := statusDoc["governance"]; hasGov {
				t.Fatalf("status --json expected governance omitted when Baseline is absent, got %v", statusDoc["governance"])
			}

			// 5. guide --json and human guide
			out.Reset()
			errs.Reset()
			if code := executeCLI([]string{"--repo", root, "index", "agent", "guide", "--agent", "claude", "--json"}, &out, &errs); code != ExitOK {
				t.Fatalf("guide --json failed (%d): %s %s", code, out.String(), errs.String())
			}
			var guideDoc struct {
				Governance map[string]any `json:"governance"`
			}
			if err := json.Unmarshal(out.Bytes(), &guideDoc); err != nil {
				t.Fatal(err)
			}
			assertOmitted("guide --json", guideDoc.Governance)

			out.Reset()
			errs.Reset()
			if code := executeCLI([]string{"--repo", root, "index", "agent", "guide", "--agent", "claude"}, &out, &errs); code != ExitOK {
				t.Fatalf("guide human failed (%d): %s %s", code, out.String(), errs.String())
			}
			if strings.Contains(out.String(), "not evaluated") || strings.Contains(out.String(), "未评估") {
				t.Fatalf("guide human must not print unevaluated drift caveat without active Baseline:\n%s", out.String())
			}

			// 6. engine.Governance().Facts byte-for-byte identical to verify --json governance
			repo, err := engine.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			engGov, err := repo.Governance()
			if err != nil {
				t.Fatal(err)
			}
			if engGov.CodeDriftStatus != "" || engGov.CodeDriftStatusReason != "" {
				t.Fatalf("engine Governance expected empty drift status/reason without active Baseline, got status=%q reason=%q",
					engGov.CodeDriftStatus, engGov.CodeDriftStatusReason)
			}
			var compactVerify bytes.Buffer
			if err := json.Compact(&compactVerify, verifyDoc.Governance); err != nil {
				t.Fatal(err)
			}
			if string(engGov.Facts) != compactVerify.String() {
				t.Fatalf("engine Governance.Facts differs from verify --json governance:\nengine=%s\nverify=%s", engGov.Facts, compactVerify.String())
			}

			// 7. MCP aoci_maintain governance
			session, err := repo.Connect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			maintainRes, err := session.Call(context.Background(), "aoci_maintain", nil)
			if err != nil {
				t.Fatal(err)
			}
			var maintainDoc struct {
				Governance map[string]any `json:"governance"`
			}
			if err := json.Unmarshal([]byte(maintainRes.Text), &maintainDoc); err != nil {
				t.Fatalf("maintain decode: %v\n%s", err, maintainRes.Text)
			}
			assertOmitted("aoci_maintain", maintainDoc.Governance)
		})
	}
}

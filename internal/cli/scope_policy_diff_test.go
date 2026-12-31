package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

func TestScopeChangeRequiredSurfacesFieldLevelPolicyDiffAcrossSurfaces(t *testing.T) {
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

	// Drop sensitive_name_rules (exact #240 scenario) to trigger scope_change_required.
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	origSNR := cfg.SensitiveNameRules
	cfg.SensitiveNameRules = ""
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}

	// 1. aoci scope status --json exposes structured policy_diff.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "--json", "scope", "status"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope status --json failed (%d): %s %s", code, out.String(), errs.String())
	}
	var scopeDoc struct {
		Stage      string                   `json:"stage"`
		PolicyDiff *managedstate.PolicyDiff `json:"policy_diff"`
	}
	if err := json.Unmarshal(out.Bytes(), &scopeDoc); err != nil {
		t.Fatalf("decode scope status: %v\n%s", err, out.String())
	}
	if scopeDoc.Stage != "scope_change_required" || scopeDoc.PolicyDiff == nil ||
		len(scopeDoc.PolicyDiff.Fields) != 1 || scopeDoc.PolicyDiff.Fields[0].Field != "sensitive_name_rules" ||
		!scopeDoc.PolicyDiff.Fields[0].Proven {
		t.Fatalf("scope status --json missing proven sensitive_name_rules policy_diff: %+v", scopeDoc)
	}

	// 2. aoci scope status human output includes the field diff summary.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "status"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope status human failed (%d): %s %s", code, out.String(), errs.String())
	}
	if !strings.Contains(out.String(), "sensitive_name_rules") {
		t.Fatalf("scope status human output must name sensitive_name_rules diff, got:\n%s", out.String())
	}

	// 3. aoci verify --json and aoci check --json expose governance.managed_scope.policy_diff and finding cause.
	for _, sub := range []string{"verify", "check"} {
		out.Reset()
		errs.Reset()
		_ = executeCLI([]string{"--repo", root, "--json", sub}, &out, &errs)
		var doc struct {
			Governance *volumegovernance.Facts `json:"governance"`
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("decode %s --json: %v\n%s", sub, err, out.String())
		}
		if doc.Governance == nil || doc.Governance.ManagedScope.PolicyDiff == nil ||
			len(doc.Governance.ManagedScope.PolicyDiff.Fields) != 1 ||
			doc.Governance.ManagedScope.PolicyDiff.Fields[0].Field != "sensitive_name_rules" {
			t.Fatalf("%s --json missing policy_diff: %+v", sub, doc.Governance)
		}
		foundCause := false
		for _, f := range doc.Governance.Findings {
			if f.Code == "scope_change_required" && strings.Contains(f.Cause, "sensitive_name_rules") {
				foundCause = true
			}
		}
		if !foundCause {
			t.Fatalf("%s --json scope_change_required finding missing policy diff cause: %+v", sub, doc.Governance.Findings)
		}
	}

	// 4. Restoring sensitive_name_rules immediately clears policy_diff without needing a Scope Change transaction.
	cfg.SensitiveNameRules = origSNR
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "--json", "scope", "status"}, &out, &errs); code != ExitOK {
		t.Fatalf("restored scope status failed (%d): %s %s", code, out.String(), errs.String())
	}
	var restored struct {
		Stage      string                   `json:"stage"`
		PolicyDiff *managedstate.PolicyDiff `json:"policy_diff"`
	}
	if err := json.Unmarshal(out.Bytes(), &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Stage == "scope_change_required" || restored.PolicyDiff != nil {
		t.Fatalf("restoring sensitive_name_rules must clear scope_change_required and policy_diff: %+v", restored)
	}
}

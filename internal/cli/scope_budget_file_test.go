package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestScopeBudgetPolicyFileRequiresEOF(t *testing.T) {
	for _, tc := range []struct {
		name    string
		suffix  string
		invalid bool
	}{
		{name: "one value"},
		{name: "trailing whitespace", suffix: " \t\r\n"},
		{name: "second value", suffix: "\n{}", invalid: true},
		{name: "trailing garbage", suffix: "\nextra", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.DefaultConfig()
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			configPath := config.FilePath(root)
			before, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			policy := cfg.EffectiveCognitionBudget()
			policy.WholeIndex.TargetTokens--
			payload, err := json.Marshal(policy)
			if err != nil {
				t.Fatal(err)
			}
			policyPath := filepath.Join(root, "policy.json")
			if err := os.WriteFile(policyPath, append(payload, tc.suffix...), 0o644); err != nil {
				t.Fatal(err)
			}

			stdout, stderr, code := runCLI(t, root, "scope", "budget", "set", "--policy-file", policyPath, "--json")
			if tc.invalid {
				var failure cliJSONErrorEnvelope
				if err := json.Unmarshal([]byte(stdout), &failure); err != nil || code != ExitInvalid ||
					failure.OK || failure.ErrorCode != "managed_scope_invalid" ||
					!strings.Contains(failure.Message, "cognition_budget_policy_invalid") {
					t.Errorf("expected a policy error: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
				}
				after, err := os.ReadFile(configPath)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(before, after) {
					t.Fatal("invalid policy changed config.json")
				}
				return
			}

			if code != ExitOK {
				t.Fatalf("valid policy: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			updated, err := config.LoadReadOnly(root)
			if err != nil {
				t.Fatal(err)
			}
			if got := updated.EffectiveCognitionBudget().WholeIndex.TargetTokens; got != policy.WholeIndex.TargetTokens {
				t.Fatalf("saved target = %d, want %d", got, policy.WholeIndex.TargetTokens)
			}
		})
	}
}

func TestScopeBudgetPolicyFileRejectsV2LegacyKeysAndKeepsPartialV1(t *testing.T) {
	baseV2, err := json.Marshal(cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce))
	if err != nil {
		t.Fatal(err)
	}
	var baseObj map[string]json.RawMessage
	if err := json.Unmarshal(baseV2, &baseObj); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, key, val string }{
		{"r_empty", "r", "[]"},
		{"s_empty", "s", "[]"},
		{"r_null", "r", "null"},
		{"s_null", "s", "null"},
		{"s_unicode_long_s_empty", "\u017f", "[]"},
		{"s_unicode_long_s_null", "\u017f", "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.DefaultConfig()
			v2 := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
			cfg.CognitionBudget = &v2
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(config.FilePath(root))
			if err != nil {
				t.Fatal(err)
			}
			obj := map[string]json.RawMessage{}
			for k, v := range baseObj {
				obj[k] = v
			}
			obj[tc.key] = json.RawMessage(tc.val)
			payload, err := json.Marshal(obj)
			if err != nil {
				t.Fatal(err)
			}
			policyPath := filepath.Join(root, "bad-v2.json")
			if err := os.WriteFile(policyPath, payload, 0o644); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, code := runCLI(t, root, "scope", "budget", "set", "--policy-file", policyPath, "--json")
			if code != ExitInvalid || !strings.Contains(stdout, "cognition_budget_v2_legacy_bands_unsupported") {
				t.Fatalf("v2 --policy-file with %s=%s must fail with exit %d and legacy_bands_unsupported: code=%d stdout=%q stderr=%q",
					tc.key, tc.val, ExitInvalid, code, stdout, stderr)
			}
			after, err := os.ReadFile(config.FilePath(root))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("rejected v2 policy file modified config.json")
			}
		})
	}

	t.Run("partial_v1_recursive_overlay_matches_v020", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			payload     string
			wantMode    string
			wantTarget  int
			wantWarning int
			wantMax     int
		}{
			{"mode_only", `{"mode":"observe"}`, machinecontract.BudgetModeObserve, 175000, 300000, 400000},
			{"nested_whole_index_max_only", `{"whole_index":{"max_tokens":500000}}`, machinecontract.BudgetModeEnforce, 175000, 300000, 500000},
			{"version_null_and_mode", `{"version":null,"mode":"observe"}`, machinecontract.BudgetModeObserve, 175000, 300000, 400000},
			{"version_empty_and_mode", `{"version":"","mode":"observe"}`, machinecontract.BudgetModeObserve, 175000, 300000, 400000},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				cfg := config.DefaultConfig()
				v1 := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
				v1.WholeIndex.TargetTokens = 175000
				cfg.CognitionBudget = &v1
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				policyPath := filepath.Join(root, "partial-v1.json")
				if err := os.WriteFile(policyPath, []byte(tc.payload), 0o644); err != nil {
					t.Fatal(err)
				}
				stdout, stderr, code := runCLI(t, root, "scope", "budget", "set", "--policy-file", policyPath, "--json")
				if code != ExitOK {
					t.Fatalf("%s must succeed: code=%d stdout=%q stderr=%q", tc.name, code, stdout, stderr)
				}
				updated, err := config.LoadReadOnly(root)
				if err != nil {
					t.Fatal(err)
				}
				got := updated.EffectiveCognitionBudget()
				if got.Version != machinecontract.CognitionBudgetPolicyV1 ||
					got.Mode != tc.wantMode ||
					got.WholeIndex.TargetTokens != tc.wantTarget ||
					got.WholeIndex.WarningTokens != tc.wantWarning ||
					got.WholeIndex.MaxTokens != tc.wantMax ||
					len(got.R) != len(v1.R) || len(got.S) != len(v1.S) {
					t.Fatalf("%s unexpected merged v1 policy: %+v", tc.name, got)
				}
			})
		}
	})

	t.Run("rejects_duplicate_case_colliding_keys_and_oversized_file", func(t *testing.T) {
		root := t.TempDir()
		cfg := config.DefaultConfig()
		v2 := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
		cfg.CognitionBudget = &v2
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(config.FilePath(root))
		if err != nil {
			t.Fatal(err)
		}
		dupPayload := strings.TrimSuffix(string(baseV2), "}") + `,"Mode":"observe"}`
		dupPath := filepath.Join(root, "dup.json")
		if err := os.WriteFile(dupPath, []byte(dupPayload), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code := runCLI(t, root, "scope", "budget", "set", "--policy-file", dupPath, "--json")
		if code != ExitInvalid || !strings.Contains(stdout, "cognition_budget_policy_invalid") {
			t.Fatalf("case-colliding duplicate key must fail: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		bigPath := filepath.Join(root, "huge.json")
		huge := []byte(`{"mode":"observe","pad":"` + strings.Repeat("a", cognitionbudget.MaxPolicyFileBytes) + `"}`)
		if err := os.WriteFile(bigPath, huge, 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code = runCLI(t, root, "scope", "budget", "set", "--policy-file", bigPath, "--json")
		if code != ExitInvalid || !strings.Contains(stdout, "exceeds maximum size") {
			t.Fatalf("oversized policy file must fail: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		after, err := os.ReadFile(config.FilePath(root))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatal("rejected policy files modified config.json")
		}
	})
}

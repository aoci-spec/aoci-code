package managedstate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
)

// PolicyFieldDiff describes one desired-vs-active policy or budget field
// difference surfaced when governance blocks on scope_change_required (#240).
type PolicyFieldDiff struct {
	Field   string `json:"field"`
	Desired string `json:"desired,omitempty"`
	Active  string `json:"active,omitempty"`
	Status  string `json:"status"`
	Proven  bool   `json:"proven"`
}

// PolicyDiff summarizes why the desired team configuration diverges from the
// active Managed Scope Baseline receipt. Every field entry is derived strictly
// from persisted Baseline fields or exact SHA-256 identity counterfactuals;
// when multiple unpersisted policy fields or custom rules diverge at once,
// the diff reports an explicit unproven policy_identity divergence rather than
// guessing.
type PolicyDiff struct {
	PolicyAligned         bool              `json:"policy_aligned"`
	BudgetAligned         bool              `json:"budget_aligned"`
	DesiredPolicyIdentity string            `json:"desired_policy_identity,omitempty"`
	ActivePolicyIdentity  string            `json:"active_policy_identity,omitempty"`
	DesiredBudgetIdentity string            `json:"desired_budget_identity,omitempty"`
	ActiveBudgetIdentity  string            `json:"active_budget_identity,omitempty"`
	Fields                []PolicyFieldDiff `json:"fields"`
	Summary               string            `json:"summary,omitempty"`
}

// BuildPolicyDiff constructs a deterministic desired-vs-active policy diff
// when Scope Change is required against an existing Baseline. It returns nil
// when both policy and budget are aligned or when no Baseline exists yet.
func BuildPolicyDiff(
	cfg *config.Config,
	value *baseline.Baseline,
	desiredPolicyID, activePolicyID, desiredBudgetID, activeBudgetID string,
	curationExclude []string,
) *PolicyDiff {
	if cfg == nil || value == nil {
		return nil
	}
	policyAligned := activePolicyID != "" && activePolicyID == desiredPolicyID
	budgetAligned := activeBudgetID == "" || activeBudgetID == desiredBudgetID
	if policyAligned && budgetAligned {
		return nil
	}

	diff := &PolicyDiff{
		PolicyAligned:         policyAligned,
		BudgetAligned:         budgetAligned,
		DesiredPolicyIdentity: desiredPolicyID,
		ActivePolicyIdentity:  activePolicyID,
		DesiredBudgetIdentity: desiredBudgetID,
		ActiveBudgetIdentity:  activeBudgetID,
		Fields:                []PolicyFieldDiff{},
	}

	if value.ManagedScope == nil {
		diff.Fields = append(diff.Fields, PolicyFieldDiff{
			Field:   "managed_scope",
			Desired: "configured",
			Active:  "absent",
			Status:  "added_in_desired",
			Proven:  true,
		})
		diff.Summary = formatPolicyDiffSummary(diff.Fields)
		return diff
	}

	if !policyAligned {
		diff.Fields = append(diff.Fields, diffPolicyFields(cfg, value.ManagedScope, desiredPolicyID, activePolicyID, curationExclude)...)
	}
	if !budgetAligned {
		diff.Fields = append(diff.Fields, diffBudgetFields(cfg.EffectiveCognitionBudget(), value.ManagedScope.BudgetPolicy, desiredBudgetID, activeBudgetID)...)
	}
	diff.Summary = formatPolicyDiffSummary(diff.Fields)
	return diff
}

func diffPolicyFields(
	cfg *config.Config,
	active *baseline.ManagedScopeState,
	desiredPolicyID, activePolicyID string,
	curationExclude []string,
) []PolicyFieldDiff {
	fields := []PolicyFieldDiff{}
	desiredPolicy := cfg.EffectiveManagedScope()
	seenField := map[string]bool{}
	addField := func(item PolicyFieldDiff) {
		if seenField[item.Field] {
			return
		}
		seenField[item.Field] = true
		fields = append(fields, item)
	}

	if active.ObserveChangePolicy != "" && desiredPolicy.ObserveChangePolicy != active.ObserveChangePolicy {
		addField(PolicyFieldDiff{
			Field:   "managed_scope.observe_change_policy",
			Desired: desiredPolicy.ObserveChangePolicy,
			Active:  active.ObserveChangePolicy,
			Status:  "changed",
			Proven:  true,
		})
	}
	desiredHighRisk := len(cfg.SafeInventoryHighRiskOptIn) > 0
	activeHighRisk := active.HighRiskApprovalDigest != ""
	if desiredHighRisk != activeHighRisk {
		status := "added_in_desired"
		desiredLabel, activeLabel := "configured", "absent"
		if !desiredHighRisk {
			status = "missing_in_desired"
			desiredLabel, activeLabel = "absent", "configured"
		}
		addField(PolicyFieldDiff{
			Field:   "safe_inventory_high_risk_opt_in",
			Desired: desiredLabel,
			Active:  activeLabel,
			Status:  status,
			Proven:  true,
		})
	}

	// Single-field SHA-256 counterfactual probes: if reverting exactly one known
	// policy or Safe Inventory input reproduces activePolicyID byte for byte,
	// we have cryptographic proof of the exact field that diverged.
	if activePolicyID != "" {
		if probed, ok := probeSinglePolicyFieldDiff(cfg, desiredPolicy, active, activePolicyID, curationExclude); ok {
			addField(probed)
		}
	}

	if len(fields) == 0 {
		addField(PolicyFieldDiff{
			Field:   "managed_scope.policy",
			Desired: shortIdentity(desiredPolicyID),
			Active:  shortIdentity(activePolicyID),
			Status:  "diverged",
			Proven:  false,
		})
	}
	return fields
}

func probeSinglePolicyFieldDiff(
	cfg *config.Config,
	desiredPolicy managedscope.Policy,
	active *baseline.ManagedScopeState,
	activePolicyID string,
	curationExclude []string,
) (PolicyFieldDiff, bool) {
	baseWalk := cfg.WalkOptions()
	matches := func(policy managedscope.Policy, walk afs.WalkOptions, curated []string) bool {
		id, err := managedscope.DesiredPolicyIdentity(policy, managedscope.BuildOptions{
			WalkOptions:     walk,
			CurationExclude: curated,
		})
		return err == nil && id == activePolicyID
	}

	// 1. sensitive_name_rules (v1 <-> v2), including missing field falling back to v1.
	desiredSNR := afs.NormalizeSensitiveNameRules(baseWalk.SensitiveNameRules)
	otherSNR := afs.SensitiveNameRulesV2
	if desiredSNR == afs.SensitiveNameRulesV2 {
		otherSNR = afs.SensitiveNameRulesV1
	}
	walk := baseWalk
	walk.SensitiveNameRules = otherSNR
	if matches(desiredPolicy, walk, curationExclude) {
		status := "changed"
		desiredLabel := desiredSNR
		if strings.TrimSpace(cfg.SensitiveNameRules) == "" && otherSNR == afs.SensitiveNameRulesV2 {
			status = "missing_in_desired"
			desiredLabel = desiredSNR + " (absent)"
		}
		return PolicyFieldDiff{
			Field:   "sensitive_name_rules",
			Desired: desiredLabel,
			Active:  otherSNR,
			Status:  status,
			Proven:  true,
		}, true
	}

	// 2. recurse_submodules (false <-> true).
	walk = baseWalk
	walk.RecurseSubmodules = !baseWalk.RecurseSubmodules
	if matches(desiredPolicy, walk, curationExclude) {
		return PolicyFieldDiff{
			Field:   "recurse_submodules",
			Desired: fmt.Sprintf("%t", baseWalk.RecurseSubmodules),
			Active:  fmt.Sprintf("%t", walk.RecurseSubmodules),
			Status:  "changed",
			Proven:  true,
		}, true
	}

	// 3. exclude_root_dirs (absent <-> new-project defaults).
	walk = baseWalk
	if len(baseWalk.ExcludeRootDirs) > 0 {
		walk.ExcludeRootDirs = nil
		if matches(desiredPolicy, walk, curationExclude) {
			return PolicyFieldDiff{
				Field:   "exclude_root_dirs",
				Desired: fmt.Sprintf("%d dir(s)", len(baseWalk.ExcludeRootDirs)),
				Active:  "absent",
				Status:  "added_in_desired",
				Proven:  true,
			}, true
		}
	} else {
		walk.ExcludeRootDirs = config.NewProjectRootExcludeDirs()
		if matches(desiredPolicy, walk, curationExclude) {
			return PolicyFieldDiff{
				Field:   "exclude_root_dirs",
				Desired: "absent",
				Active:  fmt.Sprintf("%d default dir(s)", len(walk.ExcludeRootDirs)),
				Status:  "missing_in_desired",
				Proven:  true,
			}, true
		}
	}

	// 4. exclude_dirs (custom/empty <-> defaultExcludeDirs) and artifact split swap.
	for _, candidate := range []struct {
		name  string
		dirs  []string
		roots []string
		field string
		label string
	}{
		{"legacy_defaults", config.DefaultExcludeDirs(), baseWalk.ExcludeRootDirs, "exclude_dirs", fmt.Sprintf("%d default dir(s)", len(config.DefaultExcludeDirs()))},
		{"empty_exclude_dirs", nil, baseWalk.ExcludeRootDirs, "exclude_dirs", "empty"},
		{"legacy_artifact_split", config.DefaultExcludeDirs(), nil, "exclude_dirs/exclude_root_dirs", "legacy_defaults"},
	} {
		walk = baseWalk
		walk.ExcludeDirs = candidate.dirs
		walk.ExcludeRootDirs = candidate.roots
		if matches(desiredPolicy, walk, curationExclude) {
			return PolicyFieldDiff{
				Field:   candidate.field,
				Desired: fmt.Sprintf("exclude_dirs=%d,exclude_root_dirs=%d", len(baseWalk.ExcludeDirs), len(baseWalk.ExcludeRootDirs)),
				Active:  candidate.label,
				Status:  "changed",
				Proven:  true,
			}, true
		}
	}

	// 5. managed_scope.observe_change_policy (when directly persisted value matches).
	if active.ObserveChangePolicy != "" && active.ObserveChangePolicy != desiredPolicy.ObserveChangePolicy {
		policy := desiredPolicy
		policy.ObserveChangePolicy = active.ObserveChangePolicy
		if matches(policy, baseWalk, curationExclude) {
			return PolicyFieldDiff{
				Field:   "managed_scope.observe_change_policy",
				Desired: desiredPolicy.ObserveChangePolicy,
				Active:  active.ObserveChangePolicy,
				Status:  "changed",
				Proven:  true,
			}, true
		}
	}

	// 6. managed_scope.profile.
	for _, profile := range machinecontract.ScopeProfiles() {
		if profile == desiredPolicy.Profile {
			continue
		}
		policy := desiredPolicy
		policy.Profile = profile
		if matches(policy, baseWalk, curationExclude) {
			return PolicyFieldDiff{
				Field:   "managed_scope.profile",
				Desired: desiredPolicy.Profile,
				Active:  profile,
				Status:  "changed",
				Proven:  true,
			}, true
		}
	}

	// 7. managed_scope.approval_mode.
	for _, mode := range machinecontract.ScopeApprovalModes() {
		if mode == desiredPolicy.ApprovalMode {
			continue
		}
		policy := desiredPolicy
		policy.ApprovalMode = mode
		if matches(policy, baseWalk, curationExclude) {
			return PolicyFieldDiff{
				Field:   "managed_scope.approval_mode",
				Desired: desiredPolicy.ApprovalMode,
				Active:  mode,
				Status:  "changed",
				Proven:  true,
			}, true
		}
	}

	// 8. managed_scope.approval_thresholds (reverted to default).
	defaultThresholds := managedscope.DefaultApprovalThresholds()
	if desiredPolicy.ApprovalThresholds != defaultThresholds {
		policy := desiredPolicy
		policy.ApprovalThresholds = defaultThresholds
		if matches(policy, baseWalk, curationExclude) {
			return PolicyFieldDiff{
				Field:   "managed_scope.approval_thresholds",
				Desired: fmt.Sprintf("count=%d,percent=%d", desiredPolicy.ApprovalThresholds.EntryRemovalCount, desiredPolicy.ApprovalThresholds.EntryRemovalPercent),
				Active:  fmt.Sprintf("count=%d,percent=%d", defaultThresholds.EntryRemovalCount, defaultThresholds.EntryRemovalPercent),
				Status:  "changed",
				Proven:  true,
			}, true
		}
	}

	// 9. curation_exclude (non-empty desired vs empty active).
	if len(curationExclude) > 0 && matches(desiredPolicy, baseWalk, nil) {
		return PolicyFieldDiff{
			Field:   "curation_exclude",
			Desired: fmt.Sprintf("%d path(s)", len(curationExclude)),
			Active:  "empty",
			Status:  "added_in_desired",
			Proven:  true,
		}, true
	}

	// 10. managed_scope.rules (user rules added/removed or starter rules toggled).
	nonUserRules := make([]managedscope.Rule, 0, len(desiredPolicy.Rules))
	for _, rule := range desiredPolicy.Rules {
		if rule.Source != machinecontract.ScopeRuleUser {
			nonUserRules = append(nonUserRules, rule)
		}
	}
	starterRules := managedscope.StarterRules(desiredPolicy.Profile)
	for _, candidate := range []struct {
		rules  []managedscope.Rule
		active string
	}{
		{nonUserRules, fmt.Sprintf("%d rule(s) (no user rules)", len(nonUserRules))},
		{starterRules, fmt.Sprintf("%d starter rule(s)", len(starterRules))},
		{[]managedscope.Rule{}, "0 rules"},
	} {
		if len(candidate.rules) == len(desiredPolicy.Rules) {
			continue
		}
		policy := desiredPolicy
		policy.Rules = candidate.rules
		if matches(policy, baseWalk, curationExclude) {
			return PolicyFieldDiff{
				Field:   "managed_scope.rules",
				Desired: fmt.Sprintf("%d rule(s)", len(desiredPolicy.Rules)),
				Active:  candidate.active,
				Status:  "changed",
				Proven:  true,
			}, true
		}
	}

	return PolicyFieldDiff{}, false
}

func diffBudgetFields(
	desiredRaw cognitionbudget.Policy,
	activeRaw *cognitionbudget.Policy,
	desiredBudgetID, activeBudgetID string,
) []PolicyFieldDiff {
	desired, err := cognitionbudget.Normalize(desiredRaw)
	if err != nil {
		return []PolicyFieldDiff{{
			Field:   "cognition_budget",
			Desired: shortIdentity(desiredBudgetID),
			Active:  shortIdentity(activeBudgetID),
			Status:  "diverged",
			Proven:  false,
		}}
	}
	if activeRaw == nil {
		return []PolicyFieldDiff{{
			Field:   "cognition_budget",
			Desired: desired.Version,
			Active:  "absent",
			Status:  "added_in_desired",
			Proven:  true,
		}}
	}
	active, err := cognitionbudget.Normalize(*activeRaw)
	if err != nil {
		return []PolicyFieldDiff{{
			Field:   "cognition_budget",
			Desired: shortIdentity(desiredBudgetID),
			Active:  shortIdentity(activeBudgetID),
			Status:  "diverged",
			Proven:  false,
		}}
	}

	fields := []PolicyFieldDiff{}
	if desired.Version != active.Version {
		fields = append(fields, PolicyFieldDiff{
			Field:   "cognition_budget.version",
			Desired: desired.Version,
			Active:  active.Version,
			Status:  "changed",
			Proven:  true,
		})
	}
	if desired.Mode != active.Mode {
		fields = append(fields, PolicyFieldDiff{
			Field:   "cognition_budget.mode",
			Desired: desired.Mode,
			Active:  active.Mode,
			Status:  "changed",
			Proven:  true,
		})
	}
	if desired.WholeIndex.TargetTokens != active.WholeIndex.TargetTokens {
		fields = append(fields, PolicyFieldDiff{
			Field:   "cognition_budget.target_tokens",
			Desired: fmt.Sprintf("%d", desired.WholeIndex.TargetTokens),
			Active:  fmt.Sprintf("%d", active.WholeIndex.TargetTokens),
			Status:  "changed",
			Proven:  true,
		})
	}
	if desired.WholeIndex.WarningTokens != active.WholeIndex.WarningTokens {
		fields = append(fields, PolicyFieldDiff{
			Field:   "cognition_budget.warning_tokens",
			Desired: fmt.Sprintf("%d", desired.WholeIndex.WarningTokens),
			Active:  fmt.Sprintf("%d", active.WholeIndex.WarningTokens),
			Status:  "changed",
			Proven:  true,
		})
	}
	if desired.WholeIndex.MaxTokens != active.WholeIndex.MaxTokens {
		fields = append(fields, PolicyFieldDiff{
			Field:   "cognition_budget.max_tokens",
			Desired: fmt.Sprintf("%d", desired.WholeIndex.MaxTokens),
			Active:  fmt.Sprintf("%d", active.WholeIndex.MaxTokens),
			Status:  "changed",
			Proven:  true,
		})
	}
	if desired.Version == active.Version {
		if desired.IsV2() {
			var df, af cognitionbudget.FieldLimitsPolicy
			if desired.Fields != nil {
				df = *desired.Fields
			}
			if active.Fields != nil {
				af = *active.Fields
			}
			if !reflect.DeepEqual(df.F, af.F) {
				fields = append(fields, PolicyFieldDiff{
					Field:   "cognition_budget.fields.f",
					Desired: compactJSON(df.F),
					Active:  compactJSON(af.F),
					Status:  "changed",
					Proven:  true,
				})
			}
			if !reflect.DeepEqual(df.R, af.R) {
				fields = append(fields, PolicyFieldDiff{
					Field:   "cognition_budget.fields.r",
					Desired: compactJSON(df.R),
					Active:  compactJSON(af.R),
					Status:  "changed",
					Proven:  true,
				})
			}
			if !reflect.DeepEqual(df.S, af.S) {
				fields = append(fields, PolicyFieldDiff{
					Field:   "cognition_budget.fields.s",
					Desired: compactJSON(df.S),
					Active:  compactJSON(af.S),
					Status:  "changed",
					Proven:  true,
				})
			}
		} else {
			if !slices.Equal(desired.R, active.R) {
				fields = append(fields, PolicyFieldDiff{
					Field:   "cognition_budget.r",
					Desired: compactJSON(desired.R),
					Active:  compactJSON(active.R),
					Status:  "changed",
					Proven:  true,
				})
			}
			if !slices.Equal(desired.S, active.S) {
				fields = append(fields, PolicyFieldDiff{
					Field:   "cognition_budget.s",
					Desired: compactJSON(desired.S),
					Active:  compactJSON(active.S),
					Status:  "changed",
					Proven:  true,
				})
			}
		}
	}
	if len(fields) == 0 {
		fields = append(fields, PolicyFieldDiff{
			Field:   "cognition_budget",
			Desired: shortIdentity(desiredBudgetID),
			Active:  shortIdentity(activeBudgetID),
			Status:  "diverged",
			Proven:  false,
		})
	}
	return fields
}

func formatPolicyDiffSummary(fields []PolicyFieldDiff) string {
	if len(fields) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fields))
	for _, item := range fields {
		parts = append(parts, fmt.Sprintf("%s (desired=%s, active=%s)", item.Field, item.Desired, item.Active))
	}
	return strings.Join(parts, "; ")
}

func shortIdentity(digest string) string {
	if len(digest) > 12 {
		return digest[:12]
	}
	if digest == "" {
		return "absent"
	}
	return digest
}

func compactJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(raw)
}

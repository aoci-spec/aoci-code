package managedscope

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

type BuildOptions struct {
	WalkOptions     fs.WalkOptions
	HighRiskOptIn   []string
	CurationExclude []string
}

// DesiredPolicyIdentity computes the exact applied policy identity for policy
// and options without walking the repository tree. Doctor uses this cheap
// read-only check to detect configuration/Baseline policy drift.
func DesiredPolicyIdentity(policy Policy, options BuildOptions) (string, error) {
	normalized, err := Normalize(policy)
	if err != nil {
		return "", err
	}
	baseIdentity, err := Identity(normalized)
	if err != nil {
		return "", err
	}
	walkOptions := options.WalkOptions
	if len(options.HighRiskOptIn) > 0 {
		walkOptions.HighRiskOptIn = append([]string{}, options.HighRiskOptIn...)
	}
	walkOptions.IncludeIgnoredCandidates = true
	curated := make(map[string]bool, len(options.CurationExclude))
	for _, rel := range options.CurationExclude {
		clean, normalizeErr := fs.NormalizeRelPath(rel)
		if normalizeErr != nil {
			return "", fmt.Errorf("managed_scope_curation_path_invalid")
		}
		curated[clean] = true
	}
	curatedPaths := make([]string, 0, len(curated))
	for rel := range curated {
		curatedPaths = append(curatedPaths, rel)
	}
	sort.Strings(curatedPaths)
	return evaluationIdentity(baseIdentity, fs.SafeInventoryRulesIdentity(walkOptions), curatedPaths), nil
}

func Build(repositoryRoot string, policy Policy, options BuildOptions) (*Evaluation, error) {
	normalized, err := Normalize(policy)
	if err != nil {
		return nil, err
	}
	baseIdentity, err := Identity(normalized)
	if err != nil {
		return nil, err
	}
	walkOptions := options.WalkOptions
	if len(options.HighRiskOptIn) > 0 {
		walkOptions.HighRiskOptIn = append([]string{}, options.HighRiskOptIn...)
	}
	walkOptions.IncludeIgnoredCandidates = true
	// The policy evaluated here, not the caller's configured one, decides
	// which submodules are excluded whole: a Scope Change preview evaluates
	// its proposed policy.
	walkOptions.PruneSubmodule = SubmodulePruner(normalized)
	inventory, err := fs.BuildSafeInventory(repositoryRoot, walkOptions)
	if err != nil {
		return nil, err
	}
	ignored := make(map[string]bool, len(inventory.IgnoredPaths))
	for _, rel := range inventory.IgnoredPaths {
		ignored[rel] = true
	}
	tracked := make(map[string]bool, len(inventory.TrackedPaths))
	for _, rel := range inventory.TrackedPaths {
		tracked[rel] = true
	}
	curated := make(map[string]bool, len(options.CurationExclude))
	for _, rel := range options.CurationExclude {
		clean, normalizeErr := fs.NormalizeRelPath(rel)
		if normalizeErr != nil {
			return nil, fmt.Errorf("managed_scope_curation_path_invalid")
		}
		curated[clean] = true
	}
	curatedPaths := make([]string, 0, len(curated))
	for rel := range curated {
		curatedPaths = append(curatedPaths, rel)
	}
	sort.Strings(curatedPaths)
	identity := evaluationIdentity(baseIdentity, inventory.Summary.RulesIdentity, curatedPaths)
	optedIn := make(map[string]bool, len(walkOptions.HighRiskOptIn))
	for _, rel := range walkOptions.HighRiskOptIn {
		if clean, normalizeErr := fs.NormalizeRelPath(rel); normalizeErr == nil {
			optedIn[clean] = true
		}
	}
	layout := cognition.RootLayout(repositoryRoot)
	memoKey := ""
	if !processMemoDisabled() {
		if key, keyErr := evaluationMemoKey(normalized, walkOptions, layout, curatedPaths, inventory); keyErr == nil {
			memoKey = key
			if memoized, ok := lookupEvaluationMemo(repositoryRoot, memoKey); ok {
				return memoized, nil
			}
		}
	}
	result := &Evaluation{Version: machinecontract.ManagedScopeEvaluationV2, PolicyIdentity: identity,
		SafeInventory: inventory.Summary, Index: []PathEvaluation{}, Observe: []PathEvaluation{}, Exclude: []PathEvaluation{}}
	formalPinned := layout == cognition.LayoutVolumesV1
	for _, rel := range inventory.ManagedCandidates {
		evaluation := evaluateTrackedPath(normalized, rel, tracked[rel], ignored[rel], curated[rel], formalPinned)
		if optedIn[rel] {
			evaluation.SafetyStatus = "high_risk_exact_opt_in"
			evaluation.Reason = "approved high-risk exact opt-in; " + evaluation.Reason
		}
		appendEvaluation(result, evaluation)
	}
	for _, excluded := range inventory.Exclusions {
		evaluation := PathEvaluation{Version: machinecontract.ManagedScopeEvaluationV2, Path: excluded.PathSummary,
			Role: machinecontract.ScopeRoleExclude, RuleSource: machinecontract.ScopeRuleSafety, RulePriority: sourcePriority(machinecontract.ScopeRuleSafety),
			SafetyStatus: excluded.Category, GitStatus: gitStatus(excluded.GitTracked, excluded.Category == fs.SafetyIgnored),
			ReadsContent: false, EntersWholeIndex: false, EntersObserveFingerprint: false,
			Reason: excluded.RuleSource + ":" + excluded.Category}
		appendEvaluation(result, evaluation)
		result.SafetyExcluded++
	}
	sortEvaluations(result.Index)
	sortEvaluations(result.Observe)
	sortEvaluations(result.Exclude)
	result.IndexCount, result.ObserveCount, result.ExcludeCount = len(result.Index), len(result.Observe), len(result.Exclude)
	result.RequiredHumanReview = inventory.Summary.RequiredHumanReview
	if memoKey != "" {
		storeEvaluationMemo(repositoryRoot, memoKey, result)
	}
	return result, nil
}

// evaluationIdentity keeps the v2 raw preimage, in which the case bit is fixed to "true".
// This is not decoration: every receipt identity established on a case-sensitive filesystem therefore holds as it is, with no
// migration at all; only receipts historically recorded with "false" need one governance Scope Change.
func evaluationIdentity(policyIdentity, inventoryRulesIdentity string, curated []string) string {
	hash := sha256.New()
	for _, value := range append([]string{"managed-scope-applied-identity/v2", policyIdentity, inventoryRulesIdentity, "true"}, curated...) {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// EvaluatePath judges one path that the inventory may not hold yet; layout is
// the repository's cognition.RootLayout, because the formal-asset pin below
// exists only under Volumes v1.
func EvaluatePath(policy Policy, layout, rel string, gitIgnored, curationExcluded bool) PathEvaluation {
	return evaluateTrackedPath(policy, rel, false, gitIgnored, curationExcluded, layout == cognition.LayoutVolumesV1)
}

func evaluateTrackedPath(policy Policy, rel string, gitTracked, gitIgnored, curationExcluded, formalPinned bool) PathEvaluation {
	role := machinecontract.ScopeRoleIndex
	reason := "default production role"
	priority := 100
	source := "default"
	if policy.Profile == machinecontract.ScopeProfileCustom {
		role, reason = machinecontract.ScopeRoleExclude, "custom profile requires an explicit matching rule"
	}
	if gitIgnored {
		role, reason, priority, source = machinecontract.ScopeRoleExclude, "Git ignored path", 150, "git_ignored"
	}
	// The Root and its Volumes are formal cognition assets, owned by their
	// lifecycle transactions: no rule may give one the observe or exclude
	// role, because a Baseline that carries a Volume as Observe evidence or
	// drops it has nothing left to govern the Volume with (#158). A git-hidden
	// one keeps the exclude role above, so scan still refuses to publish a
	// Baseline that omits it. The pin is a Volumes v1 fact: under the Legacy
	// layout aoci.txt is the index itself, an ordinary rule-governed candidate
	// whose Entry Maintain never plans, so pinning it there would demand an
	// Entry no command can author.
	if _, formal := cognition.FormalAssetOwner(rel); formalPinned && formal && !gitIgnored {
		return PathEvaluation{Version: machinecontract.ManagedScopeEvaluationV2, Path: rel, Role: machinecontract.ScopeRoleIndex,
			RuleSource: machinecontract.ScopeRuleBuiltin, RulePriority: sourcePriority(machinecontract.ScopeRuleBuiltin),
			SafetyStatus: "safe_inventory_allowed", GitStatus: gitStatus(gitTracked, gitIgnored),
			ReadsContent: true, EntersWholeIndex: true, EntersObserveFingerprint: false,
			Reason: "formal cognition asset: Managed Scope rules do not apply"}
	}
	var winner *Rule
	rules := append(profileRules(policy.Profile), policy.Rules...)
	if curationExcluded {
		rules = append(rules, Rule{RuleID: "curation-exact-" + safeRuleSuffix(rel), Action: machinecontract.ScopeRoleExclude,
			Pattern: rel, PatternKind: machinecontract.ScopePatternFile, Reason: "exact Curation exclusion", Source: machinecontract.ScopeRuleCuration,
			CreatedBy: "curation", Order: 0, Enabled: true})
	}
	for index := range rules {
		rule := rules[index]
		if !Match(rule, rel) {
			continue
		}
		candidatePriority := sourcePriority(rule.Source)
		if candidatePriority < priority || (candidatePriority == priority && winner != nil && rule.Order < winner.Order) {
			continue
		}
		copyRule := rule
		winner = &copyRule
		role, reason, source, priority = rule.Action, rule.Reason, rule.Source, candidatePriority
	}
	safety := "safe_inventory_allowed"
	result := PathEvaluation{Version: machinecontract.ManagedScopeEvaluationV2, Path: rel, Role: role, MatchedRule: winner,
		RuleSource: source, RulePriority: priority, SafetyStatus: safety, GitStatus: gitStatus(gitTracked, gitIgnored),
		ReadsContent: role != machinecontract.ScopeRoleExclude, EntersWholeIndex: role == machinecontract.ScopeRoleIndex,
		EntersObserveFingerprint: role == machinecontract.ScopeRoleObserve, Reason: reason}
	return result
}

func profileRules(profile string) []Rule {
	if profile == machinecontract.ScopeProfileCustom {
		return []Rule{}
	}
	if profile == machinecontract.ScopeProfileFull {
		return []Rule{{RuleID: "profile-full-index", Action: machinecontract.ScopeRoleIndex, Pattern: "**", PatternKind: machinecontract.ScopePatternGlob,
			Reason: "full profile indexes every Safe Inventory candidate", Source: machinecontract.ScopeRuleProfile,
			CreatedBy: "aoci-profile", Order: 1, Enabled: true}}
	}
	rules := []Rule{}
	order := 1
	add := func(id, action, pattern, reason string) {
		rules = append(rules, Rule{RuleID: id, Action: action, Pattern: pattern, PatternKind: machinecontract.ScopePatternGlob,
			Reason: reason, Source: machinecontract.ScopeRuleProfile, CreatedBy: "aoci-profile", Order: order, Enabled: true})
		order++
	}
	for _, item := range []struct{ id, pattern string }{
		{"profile-production-go-tests", "**/*_test.go"}, {"profile-production-tests", "tests/**"},
		{"profile-production-test-dir", "**/tests/**"}, {"profile-production-integration-tests", "integration-tests/**"},
		{"profile-production-test-scripts", "**/*_test.sh"}, {"profile-production-python-test-prefix", "**/test_*.py"},
		{"profile-production-shell-test-prefix", "**/test-*.sh"}, {"profile-production-shell-test-suffix", "**/*-test.sh"},
		{"profile-production-python-test-suffix", "**/*_test.py"}, {"profile-production-js-tests", "**/*.test.js"},
		{"profile-production-ts-tests", "**/*.test.ts"}, {"profile-production-js-specs", "**/*.spec.js"},
		{"profile-production-ts-specs", "**/*.spec.ts"}, {"profile-production-jsx-tests", "**/*.test.jsx"},
		{"profile-production-tsx-tests", "**/*.test.tsx"}, {"profile-production-powershell-tests", "**/*_test.ps1"},
		{"profile-production-windows-tests", "**/*_test.cmd"}, {"profile-production-blackbox-tests", "**/*blackbox_test*"},
	} {
		add(item.id, machinecontract.ScopeRoleObserve, item.pattern, "production profile observes test responsibilities")
	}
	for _, item := range []struct{ id, pattern string }{
		{"profile-production-testdata", "testdata/**"}, {"profile-production-nested-testdata", "**/testdata/**"},
		{"profile-production-fixtures", "fixtures/**"}, {"profile-production-nested-fixtures", "**/fixtures/**"},
		{"profile-production-golden", "golden/**"}, {"profile-production-nested-golden", "**/golden/**"},
		{"profile-production-snapshots", "snapshots/**"}, {"profile-production-nested-snapshots", "**/snapshots/**"},
		{"profile-production-golden-files", "**/*.golden"}, {"profile-production-snapshot-files", "**/*.snap"},
	} {
		add(item.id, machinecontract.ScopeRoleExclude, item.pattern, "production profile excludes test data and generated comparison bodies")
	}
	return rules
}

func appendEvaluation(result *Evaluation, evaluation PathEvaluation) {
	switch evaluation.Role {
	case machinecontract.ScopeRoleIndex:
		result.Index = append(result.Index, evaluation)
	case machinecontract.ScopeRoleObserve:
		result.Observe = append(result.Observe, evaluation)
	default:
		result.Exclude = append(result.Exclude, evaluation)
	}
}

func sortEvaluations(values []PathEvaluation) {
	sort.Slice(values, func(i, j int) bool { return values[i].Path < values[j].Path })
}

func gitStatus(tracked, ignored bool) string {
	if ignored {
		return "ignored"
	}
	if tracked {
		return "tracked"
	}
	return "untracked_or_non_git"
}

func safeRuleSuffix(value string) string {
	result := ""
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			result += string(r)
		} else {
			result += "-"
		}
	}
	if len(result) > 96 {
		result = result[:96]
	}
	return result
}

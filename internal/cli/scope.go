package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
	"github.com/aoci-spec/aoci-code/internal/scopechange"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
	"github.com/spf13/cobra"
)

type scopePolicyStatus struct {
	Version               string                   `json:"version"`
	RepositoryRoot        string                   `json:"repository_root"`
	Stage                 string                   `json:"stage"`
	DesiredPolicyIdentity string                   `json:"desired_policy_identity"`
	ActivePolicyIdentity  string                   `json:"active_policy_identity,omitempty"`
	PolicyIdentityAligned bool                     `json:"policy_identity_aligned"`
	DesiredBudgetIdentity string                   `json:"desired_budget_identity"`
	ActiveBudgetIdentity  string                   `json:"active_budget_identity,omitempty"`
	BudgetIdentityAligned bool                     `json:"budget_identity_aligned"`
	PolicyDiff            *managedstate.PolicyDiff `json:"policy_diff,omitempty"`
	Policy                managedscope.Policy      `json:"policy"`
	Evaluation            *managedscope.Evaluation `json:"evaluation"`
	// Drift is the one Code drift projection Verify, Check, the Guide,
	// Maintain, and the post-Apply inspector read (volumegovernance.CodeDrift):
	// under Volumes, held sources are listed as skipped or curation_excluded
	// and never counted as authoring targets, exactly as verify counts them.
	Drift                 *volumegovernance.Drift     `json:"drift,omitempty"`
	CodeDriftStatus       string                      `json:"code_drift_status,omitempty"`
	CodeDriftStatusReason string                      `json:"code_drift_status_reason,omitempty"`
	DriftWarnings         []string                    `json:"drift_warnings,omitempty"`
	Budget                *cognitionbudget.Report     `json:"budget,omitempty"`
	IndexCount            int                         `json:"index_count"`
	ObserveCount          int                         `json:"observe_count"`
	ExcludeCount          int                         `json:"exclude_count"`
	ObservedPendingReview int                         `json:"observed_pending_review"`
	AuthoringTargets      int                         `json:"authoring_targets"`
	RequiresHumanReview   int                         `json:"requires_human_review"`
	AppliedManagedScope   *baseline.ManagedScopeState `json:"applied_managed_scope,omitempty"`
	ObserveChangePolicy   string                      `json:"observe_change_policy"`
	GitUntrackedPaths     []string                    `json:"git_untracked_paths,omitempty"`
}

func init() {
	registerCommand(newScopeCmd())
}

func newScopeCmd() *cobra.Command {
	command := &cobra.Command{Use: "scope", Short: cliMessage("cli.short.scope")}
	command.AddCommand(newScopeShowCmd(), newScopeExplainCmd(), newScopeRuleCmd(), newScopeSafetyCmd(), newScopePlanCmd(), newScopePreviewCmd(),
		newScopeBudgetCmd(), newScopeObservePolicyCmd(), newScopeApprovalModeCmd(), newScopeApproveCmd(), newScopeAuthorizeCmd(), newScopeApplyCmd(), newScopeStatusCmd(),
		newScopeResumeCmd(), newScopeRollbackCmd(), newScopeAcknowledgeCmd(), newScopeActivateCmd())
	groupCommands(command, scopeCommandGroups)
	return command
}

func newScopeApprovalModeCmd() *cobra.Command {
	return &cobra.Command{Use: "approval-mode <inherit|auto|review>", Short: cliMessage("cli.short.scope_approval_mode"),
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			err = config.MutateManagedScope(root, func(policy *managedscope.Policy) error {
				policy.ApprovalMode = args[0]
				return nil
			})
			if err != nil {
				return managedScopeExitError(err)
			}
			return writeScopeRuleMutation(cmd, "approval-mode", "updated")
		}}
}

func newScopeBudgetCmd() *cobra.Command {
	command := &cobra.Command{Use: "budget", Short: cliMessage("cli.short.scope_budget")}
	command.AddCommand(&cobra.Command{Use: "show", Short: cliMessage("cli.short.scope_budget_show"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		cfg, err := config.LoadReadOnly(root)
		if err != nil {
			return managedScopeExitError(err)
		}
		return writePlannerJSON(cmd, cfg.EffectiveCognitionBudget())
	}}, newScopeBudgetSetCmd())
	return command
}

func newScopeBudgetSetCmd() *cobra.Command {
	var mode, policyFile string
	var target, warning, maximum int
	command := &cobra.Command{Use: "set", Short: cliMessage("cli.short.scope_budget_set"), RunE: func(cmd *cobra.Command, _ []string) error {
		if cmd.Flags().Changed("policy-file") {
			for _, flag := range []string{"mode", "target-tokens", "warning-tokens", "max-tokens"} {
				if cmd.Flags().Changed(flag) {
					return managedScopeExitError(fmt.Errorf("cognition_budget_policy_file_flag_conflict: --policy-file cannot be combined with --%s", flag))
				}
			}
		}
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		err = config.MutateCognitionBudget(root, func(policy *cognitionbudget.Policy) error {
			if policyFile != "" {
				data, readErr := readBoundedPolicyInput(policyFile, cognitionbudget.MaxPolicyFileBytes)
				if readErr != nil {
					return readErr
				}
				updated, applyErr := cognitionbudget.ApplyStrictPolicyJSON(data, *policy)
				if applyErr != nil {
					return applyErr
				}
				*policy = updated
				return nil
			}
			if mode != "" {
				policy.Mode = mode
			}
			if cmd.Flags().Changed("target-tokens") {
				policy.WholeIndex.TargetTokens = target
			}
			if cmd.Flags().Changed("warning-tokens") {
				policy.WholeIndex.WarningTokens = warning
			}
			if cmd.Flags().Changed("max-tokens") {
				policy.WholeIndex.MaxTokens = maximum
			}
			return nil
		})
		if err != nil {
			return managedScopeExitError(err)
		}
		return writeScopeRuleMutation(cmd, "cognition-budget", "updated")
	}}
	command.Flags().StringVar(&mode, "mode", "", cliMessage("scope.flag.budget_mode"))
	command.Flags().IntVar(&target, "target-tokens", 0, cliMessage("scope.flag.target_tokens"))
	command.Flags().IntVar(&warning, "warning-tokens", 0, cliMessage("scope.flag.warning_tokens"))
	command.Flags().IntVar(&maximum, "max-tokens", 0, cliMessage("scope.flag.max_tokens"))
	command.Flags().StringVar(&policyFile, "policy-file", "", cliMessage("scope.flag.policy_file"))
	return command
}

func readBoundedPolicyInput(path string, maxBytes int64) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("planner_input_path_missing")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("planner_input_unavailable")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("planner_input_not_regular")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("planner_input_unavailable")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("planner_input_unavailable")
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("cognition_budget_policy_invalid: policy file exceeds maximum size (%d bytes)", maxBytes)
	}
	return data, nil
}

func newScopeObservePolicyCmd() *cobra.Command {
	return &cobra.Command{Use: "observe-policy <review_required|informational>", Short: cliMessage("cli.short.scope_observe_policy"),
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			err = config.MutateManagedScope(root, func(policy *managedscope.Policy) error {
				policy.ObserveChangePolicy = args[0]
				return nil
			})
			if err != nil {
				return managedScopeExitError(err)
			}
			return writeScopeRuleMutation(cmd, "observe-change-policy", "updated")
		}}
}

func newScopeShowCmd() *cobra.Command {
	return &cobra.Command{Use: "show", Short: cliMessage("cli.short.scope_show"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		status, err := buildScopePolicyStatus(root, false)
		if err != nil {
			return managedScopeExitError(err)
		}
		if flagJSON {
			return writePlannerJSON(cmd, status)
		}
		fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.show_summary", status.Policy.Profile, status.DesiredPolicyIdentity,
			status.ActivePolicyIdentity, status.PolicyIdentityAligned, status.IndexCount, status.ObserveCount, status.ExcludeCount))
		return nil
	}}
}

func newScopeExplainCmd() *cobra.Command {
	return &cobra.Command{Use: "explain <path>", Short: cliMessage("cli.short.scope_explain"), Args: oneArgument("explain <path>"),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			cfg, err := config.LoadReadOnly(root)
			if err != nil {
				return managedScopeExitError(err)
			}
			rel, err := afs.NormalizeRelPath(args[0])
			if err != nil {
				return managedScopeExitError(fmt.Errorf("managed_scope_path_invalid"))
			}
			curationExclude, curationErr := managedScopeCurationExclusions(root, cfg)
			if curationErr != nil {
				return managedScopeExitError(curationErr)
			}
			walkOptions := cfg.WalkOptions()
			evaluation, err := managedscope.Build(root, cfg.EffectiveManagedScope(), managedscope.BuildOptions{
				WalkOptions: walkOptions, CurationExclude: curationExclude})
			if err != nil {
				return managedScopeExitError(err)
			}
			item, found := findScopeEvaluation(evaluation, rel)
			if !found {
				if parent := submoduleParent(rel, evaluation.Exclude); parent != "" {
					// A path at or under a gitlink belongs to another repository; the
					// superproject never lists it, so explain names the boundary (#107).
					item = explainSafetyExclusion(rel, afs.SafetyUnsafe, "git_submodule", "future_or_absent")
				} else if folded, found := foldedScopeExclusion(rel, evaluation.Exclude); found {
					item = folded
				} else if category, source := afs.BuiltInSafetyCategory(rel, walkOptions.SensitiveNameRules); category != "" {
					item = explainSafetyExclusion(rel, category, source, "future_or_absent")
				} else {
					ignored, _ := afs.PathIgnoredByGit(root, rel)
					artifactSource, artifact := afs.IgnoredArtifactSource(rel, walkOptions)
					if ignored && artifact {
						item = explainSafetyExclusion(rel, afs.SafetyConfigured, artifactSource, "untracked_or_non_git")
					} else if source, excluded := afs.ConfiguredExclusionSource(rel, walkOptions); excluded {
						item = explainSafetyExclusion(rel, afs.SafetyConfigured, source, "future_or_absent")
					} else {
						curated := containsScopePath(cfg.CurationExclude, rel)
						item = managedscope.EvaluatePath(cfg.EffectiveManagedScope(), cognition.RootLayout(root), rel, ignored, curated)
						if !ignored {
							item.GitStatus = "future_or_absent"
						}
					}
				}
			}
			if flagJSON {
				return writePlannerJSON(cmd, item)
			}
			matched := "-"
			if item.MatchedRule != nil {
				matched = item.MatchedRule.RuleID
			}
			fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.explain_summary", item.Path, item.Role, matched,
				item.RuleSource, item.RulePriority, item.SafetyStatus, item.ReadsContent, item.EntersWholeIndex,
				item.EntersObserveFingerprint, item.Reason))
			if strings.HasPrefix(item.Reason, "git_submodule:") {
				fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.explain_submodule_hint"))
			}
			return nil
		}}
}

func explainSafetyExclusion(rel, category, source, gitStatus string) managedscope.PathEvaluation {
	return managedscope.PathEvaluation{Version: machinecontract.ManagedScopeEvaluationV2, Path: rel,
		Role: machinecontract.ScopeRoleExclude, RuleSource: machinecontract.ScopeRuleSafety,
		RulePriority: 700, SafetyStatus: category, GitStatus: gitStatus, Reason: source + ":" + category}
}

// A folded Safe Inventory directory represents all descendants.
func foldedScopeExclusion(rel string, exclusions []managedscope.PathEvaluation) (managedscope.PathEvaluation, bool) {
	for _, item := range exclusions {
		if item.RuleSource == machinecontract.ScopeRuleSafety && strings.HasSuffix(item.Path, "/") &&
			(strings.HasPrefix(rel, item.Path) || rel == strings.TrimSuffix(item.Path, "/")) {
			item.Path = rel
			return item, true
		}
	}
	return managedscope.PathEvaluation{}, false
}

// submoduleParent returns the gitlink that rel is or sits under, from the
// evaluation's safety exclusions, or "" when there is none.
func submoduleParent(rel string, items []managedscope.PathEvaluation) string {
	for _, item := range items {
		if !strings.HasPrefix(item.Reason, "git_submodule:") {
			continue
		}
		if rel == item.Path || strings.HasPrefix(rel, item.Path+"/") {
			return item.Path
		}
	}
	return ""
}

func newScopeRuleCmd() *cobra.Command {
	command := &cobra.Command{Use: "rule", Short: cliMessage("cli.short.scope_rule")}
	command.AddCommand(newScopeRuleListCmd(), newScopeRuleAddCmd(), newScopeRuleUpdateCmd(), newScopeRuleRemoveCmd(), newScopeRuleResetCmd())
	return command
}

func newScopeRuleListCmd() *cobra.Command {
	return &cobra.Command{Use: "list", Short: cliMessage("cli.short.scope_rule_list"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		cfg, err := config.LoadReadOnly(root)
		if err != nil {
			return managedScopeExitError(err)
		}
		policy := cfg.EffectiveManagedScope()
		if flagJSON {
			return writePlannerJSON(cmd, policy.Rules)
		}
		for _, rule := range policy.Rules {
			fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.rule_line", rule.RuleID, rule.Action, rule.PatternKind,
				rule.Pattern, rule.Source, rule.Order, rule.Enabled, rule.DecisionBasis, rule.Reason))
		}
		return nil
	}}
}

type scopeRuleFlags struct {
	action, pattern, kind, reason, decisionBasis, createdBy string
	patterns                                                []string
	order                                                   int
	enabled                                                 bool
}

func bindScopeRuleFlags(command *cobra.Command, flags *scopeRuleFlags, update bool) {
	command.Flags().StringVar(&flags.action, "action", "", cliMessage("scope.flag.action"))
	if update {
		command.Flags().StringVar(&flags.pattern, "pattern", "", cliMessage("scope.flag.pattern"))
	} else {
		command.Flags().StringArrayVar(&flags.patterns, "pattern", nil, cliMessage("scope.flag.add_pattern"))
	}
	command.Flags().StringVar(&flags.kind, "pattern-kind", "glob", cliMessage("scope.flag.pattern_kind"))
	command.Flags().StringVar(&flags.reason, "reason", "", cliMessage("scope.flag.reason"))
	command.Flags().StringVar(&flags.decisionBasis, "decision-basis", "", cliMessage("scope.flag.decision_basis"))
	command.Flags().StringVar(&flags.createdBy, "created-by", "human", cliMessage("scope.flag.created_by"))
	command.Flags().IntVar(&flags.order, "order", 0, cliMessage("scope.flag.order"))
	command.Flags().BoolVar(&flags.enabled, "enabled", true, cliMessage("scope.flag.enabled"))
	if !update {
		_ = command.MarkFlagRequired("action")
		_ = command.MarkFlagRequired("pattern")
		_ = command.MarkFlagRequired("reason")
	}
}

func newScopeRuleAddCmd() *cobra.Command {
	var flags scopeRuleFlags
	command := &cobra.Command{Use: "add <rule-id>", Short: cliMessage("cli.short.scope_rule_add"), Args: oneArgument("rule add <rule-id>"),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			rule := managedscope.Rule{RuleID: args[0], Action: flags.action, PatternKind: flags.kind,
				Reason: flags.reason, DecisionBasis: flags.decisionBasis, Source: machinecontract.ScopeRuleUser, CreatedBy: flags.createdBy, Order: flags.order, Enabled: flags.enabled}
			if len(flags.patterns) > 1 {
				return addInitialScopeRules(cmd, root, rule, flags.patterns)
			}
			if len(flags.patterns) == 1 {
				rule.Pattern = flags.patterns[0]
			}
			if err := rejectUnsupportedGlob(rule.Pattern, rule.PatternKind); err != nil {
				return managedScopeExitError(err)
			}
			if err := rejectFormalAssetRule(rule); err != nil {
				return managedScopeExitError(err)
			}
			err = config.MutateManagedScope(root, func(policy *managedscope.Policy) error {
				for _, existing := range policy.Rules {
					if existing.RuleID == rule.RuleID {
						return fmt.Errorf("managed_scope_rule_exists")
					}
				}
				policy.Rules = append(policy.Rules, rule)
				return nil
			})
			if err != nil {
				return managedScopeExitError(err)
			}
			return writeScopeRuleMutation(cmd, args[0], "added")
		}}
	bindScopeRuleFlags(command, &flags, false)
	return command
}

func newScopeRuleUpdateCmd() *cobra.Command {
	var flags scopeRuleFlags
	command := &cobra.Command{Use: "update <rule-id>", Short: cliMessage("cli.short.scope_rule_update"), Args: oneArgument("rule update <rule-id>"),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			err = config.MutateManagedScope(root, func(policy *managedscope.Policy) error {
				for index := range policy.Rules {
					rule := &policy.Rules[index]
					if rule.RuleID != args[0] {
						continue
					}
					if cmd.Flags().Changed("action") {
						rule.Action = flags.action
					}
					if cmd.Flags().Changed("pattern") {
						rule.Pattern = flags.pattern
					}
					if cmd.Flags().Changed("pattern-kind") {
						rule.PatternKind = flags.kind
					}
					if cmd.Flags().Changed("reason") {
						rule.Reason = flags.reason
					}
					if cmd.Flags().Changed("decision-basis") {
						rule.DecisionBasis = flags.decisionBasis
					}
					if cmd.Flags().Changed("created-by") {
						rule.CreatedBy = flags.createdBy
					}
					if cmd.Flags().Changed("order") {
						rule.Order = flags.order
					}
					if cmd.Flags().Changed("enabled") {
						rule.Enabled = flags.enabled
					}
					// A rule that already names a formal asset may be switched off
					// here; only an enabled result is refused, so the way out of
					// the rc22 state is never blocked by the check that prevents it.
					if rule.Enabled {
						if err := rejectFormalAssetRule(*rule); err != nil {
							return err
						}
					}
					if err := rejectUnsupportedGlob(rule.Pattern, rule.PatternKind); err != nil {
						return err
					}
					return nil
				}
				return fmt.Errorf("managed_scope_rule_not_found")
			})
			if err != nil {
				return managedScopeExitError(err)
			}
			return writeScopeRuleMutation(cmd, args[0], "updated")
		}}
	bindScopeRuleFlags(command, &flags, true)
	return command
}

func newScopeRuleRemoveCmd() *cobra.Command {
	return &cobra.Command{Use: "remove <rule-id> [<rule-id>...]", Short: cliMessage("cli.short.scope_rule_remove"),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return errors.New(cliMessage("scope.rule_remove_id_required"))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			err = config.MutateManagedScope(root, func(policy *managedscope.Policy) error {
				// Rebuild the request set for each CAS attempt.
				requested := make(map[string]bool, len(args))
				for _, id := range args {
					if _, duplicate := requested[id]; duplicate {
						return fmt.Errorf("managed_scope_rule_id_duplicate: %q", id)
					}
					requested[id] = false
				}
				retained := make([]managedscope.Rule, 0, len(policy.Rules))
				for _, rule := range policy.Rules {
					if _, remove := requested[rule.RuleID]; remove {
						requested[rule.RuleID] = true
					} else {
						retained = append(retained, rule)
					}
				}
				for _, id := range args {
					if !requested[id] {
						if len(args) == 1 {
							return fmt.Errorf("managed_scope_rule_not_found")
						}
						return fmt.Errorf("managed_scope_rule_not_found: %q", id)
					}
				}
				policy.Rules = retained
				return nil
			})
			if err != nil {
				return managedScopeExitError(err)
			}
			return writeScopeRuleMutation(cmd, args[0], "removed", args[1:]...)
		}}
}

func newScopeRuleResetCmd() *cobra.Command {
	return &cobra.Command{Use: "reset <production|full|custom>", Short: cliMessage("cli.short.scope_rule_reset"), Args: oneArgument("rule reset <production|full|custom>"),
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			err = config.MutateManagedScope(root, func(policy *managedscope.Policy) error {
				*policy = managedscope.DefaultPolicy(args[0])
				return nil
			})
			if err != nil {
				return managedScopeExitError(err)
			}
			return writeScopeRuleMutation(cmd, args[0], "reset")
		}}
}

func writeScopeRuleMutation(cmd *cobra.Command, ruleID, operation string, additionalRuleIDs ...string) error {
	ruleIDs := append([]string{ruleID}, additionalRuleIDs...)
	if flagJSON {
		result := map[string]any{"version": machinecontract.ManagedScopePolicyV2, "status": "scope_refresh_required",
			"operation": operation, "baseline_advanced": false, "index_changed": false}
		if len(ruleIDs) == 1 {
			result["rule_id"] = ruleIDs[0]
		} else {
			result["rule_ids"] = ruleIDs
		}
		return writePlannerJSON(cmd, result)
	}
	for _, id := range ruleIDs {
		fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.rule_mutation", id, operation))
	}
	return nil
}

func newScopePlanCmd() *cobra.Command    { return newScopePlannerCmd(false) }
func newScopePreviewCmd() *cobra.Command { return newScopePlannerCmd(true) }

func newScopePlannerCmd(previewMode bool) *cobra.Command {
	var candidateFile, safetyApprovalFile, preparedAt string
	use, short := "plan", cliMessage("cli.short.scope_plan")
	if previewMode {
		use, short = "preview", cliMessage("cli.short.scope_preview")
	}
	command := &cobra.Command{Use: use, Short: short, RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		if candidateFile != "" || safetyApprovalFile != "" {
			candidates := &scopechange.CandidateSet{Version: machinecontract.ManagedScopeCandidateSetV1,
				Entries: []scopechange.EntryCandidate{}, Dispositions: []scopechange.EntryDisposition{}}
			if candidateFile != "" {
				data, readErr := readPlannerInput(candidateFile)
				if readErr != nil {
					return managedScopeExitError(readErr)
				}
				candidates, err = scopechange.DecodeCandidateSet(data)
				if err != nil {
					return managedScopeExitError(err)
				}
			}
			if safetyApprovalFile != "" {
				data, readErr := readRegularBoundedFile(safetyApprovalFile, 4<<20)
				if readErr != nil {
					return managedScopeExitError(readErr)
				}
				candidates.SafetyApproval, err = scopechange.DecodeSafetyApproval(data)
				if err != nil {
					return managedScopeExitError(err)
				}
			}
			if preparedAt == "" {
				preparedAt = time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
			}
			preview, buildErr := scopechange.Build(root, preparedAt, *candidates)
			if buildErr != nil {
				return managedScopeExitError(buildErr)
			}
			if previewMode {
				return writePlannerJSON(cmd, preview)
			}
			return writePlannerJSON(cmd, preview.Plan)
		}
		status, err := buildScopePolicyStatus(root, true)
		if err != nil {
			return managedScopeExitError(err)
		}
		if flagJSON {
			return writePlannerJSON(cmd, status)
		}
		fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.preview_summary", status.Stage, status.IndexCount,
			status.ObserveCount, status.ExcludeCount, status.AuthoringTargets, status.RequiresHumanReview))
		return nil
	}}
	command.Flags().StringVar(&candidateFile, "candidate-file", "", cliMessage("scope.flag.candidate_file"))
	command.Flags().StringVar(&safetyApprovalFile, "safety-approval-file", "", cliMessage("scope.flag.safety_approval_file"))
	command.Flags().StringVar(&preparedAt, "prepared-at", "", cliMessage("scope.flag.prepared_at"))
	return command
}

func newScopeSafetyCmd() *cobra.Command {
	command := &cobra.Command{Use: "safety", Short: cliMessage("cli.short.scope_safety")}
	command.AddCommand(
		&cobra.Command{Use: "list", Short: cliMessage("cli.short.scope_safety_list"), RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			cfg, err := config.LoadReadOnly(root)
			if err != nil {
				return managedScopeExitError(err)
			}
			if flagJSON {
				return writePlannerJSON(cmd, cfg.SafeInventoryHighRiskOptIn)
			}
			for _, path := range cfg.SafeInventoryHighRiskOptIn {
				fmt.Fprintln(cmd.OutOrStdout(), path)
			}
			return nil
		}},
		newScopeSafetyMutationCmd(true), newScopeSafetyMutationCmd(false), newScopeSafetyApproveCmd(),
	)
	return command
}

func newScopeSafetyMutationCmd(add bool) *cobra.Command {
	use, key := "remove <path>", "removed"
	short := cliMessage("cli.short.scope_safety_remove")
	if add {
		use, key = "opt-in <path>", "added"
		short = cliMessage("cli.short.scope_safety_opt_in")
	}
	return &cobra.Command{Use: use, Short: short,
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			root, err := resolveRepoRoot()
			if err != nil {
				return managedScopeExitError(err)
			}
			err = config.MutateSafeInventoryHighRiskOptIn(root, func(paths []string) ([]string, error) {
				if add {
					return append(paths, args[0]), nil
				}
				// Stored paths are normalized, so ./x or a backslash spelling
				// names the same entry (audit G4-19).
				wanted := args[0]
				if clean, normalizeErr := afs.NormalizeRelPath(args[0]); normalizeErr == nil {
					wanted = clean
				}
				result := []string{}
				found := false
				for _, path := range paths {
					stored := path
					if clean, normalizeErr := afs.NormalizeRelPath(path); normalizeErr == nil {
						stored = clean
					}
					if stored == wanted {
						found = true
						continue
					}
					result = append(result, path)
				}
				if !found {
					return nil, fmt.Errorf("safe_inventory_high_risk_opt_in_not_found")
				}
				return result, nil
			})
			if err != nil {
				return managedScopeExitError(err)
			}
			return writeScopeRuleMutation(cmd, args[0], key)
		}}
}

func newScopeSafetyApproveCmd() *cobra.Command {
	var actor, outFile string
	command := &cobra.Command{Use: "approve", Short: cliMessage("cli.short.scope_safety_approve"), RunE: func(cmd *cobra.Command, _ []string) error {
		if err := validatePlannerOutput(outFile); err != nil {
			return managedScopeExitError(err)
		}
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		cfg, err := config.LoadReadOnly(root)
		if err != nil {
			return managedScopeExitError(err)
		}
		if len(cfg.SafeInventoryHighRiskOptIn) == 0 {
			return managedScopeExitError(fmt.Errorf("managed_scope_high_risk_opt_in_empty"))
		}
		curationExclude, err := managedScopeCurationExclusions(root, cfg)
		if err != nil {
			return managedScopeExitError(err)
		}
		evaluation, err := managedscope.Build(root, cfg.EffectiveManagedScope(), managedscope.BuildOptions{
			WalkOptions: cfg.WalkOptions(), CurationExclude: curationExclude})
		if err != nil {
			return managedScopeExitError(err)
		}
		exact := hostInteractionCommand("scope", "safety", "approve", "--actor", actor, "--json")
		if err := requireHumanConfirmation(cmd, humanConfirmation{
			Prompt:       cliMessage("scope.safety_approval_prompt", strings.Join(cfg.SafeInventoryHighRiskOptIn, ",")),
			ExactCommand: exact, Digest: evaluation.PolicyIdentity,
			SafeSummary: fmt.Sprintf("exact_paths=%d", len(cfg.SafeInventoryHighRiskOptIn)), ResumeAction: "high risk content read"}); err != nil {
			return managedScopeExitError(err)
		}
		approval, err := scopechange.NewSafetyApproval(evaluation.PolicyIdentity, cfg.SafeInventoryHighRiskOptIn, actor,
			time.Now().UTC().Truncate(time.Second).Format(time.RFC3339))
		if err != nil {
			return managedScopeExitError(err)
		}
		return writePlannerArtifact(cmd, approval, outFile)
	}}
	command.Flags().StringVar(&actor, "actor", defaultApprovalActor, cliMessage("cognition.bootstrap.flag.actor"))
	command.Flags().StringVar(&outFile, "out-file", "", cliMessage("scope.flag.safety_out_file"))
	return command
}

func newScopeStatusCmd() *cobra.Command {
	var transaction string
	var failOnUntracked bool
	command := &cobra.Command{Use: "status", Short: cliMessage("cli.short.scope_status"), RunE: func(cmd *cobra.Command, _ []string) error {
		if cmd.Flags().Changed("transaction") && cmd.Flags().Changed("fail-on-untracked") {
			return &ExitError{Code: ExitInvalid, MachineCode: "scope_status_flags_conflict", Msg: cliMessage("scope.status_flags_conflict")}
		}
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		if transaction != "" {
			status, inspectErr := scopechange.Inspect(root, transaction)
			if inspectErr != nil {
				return managedScopeExitError(inspectErr)
			}
			return writePlannerJSON(cmd, status)
		}
		cacheWrites := baseline.FingerprintCacheWritesEnabled()
		baseline.SetFingerprintCacheWrites(false)
		defer baseline.SetFingerprintCacheWrites(cacheWrites)
		status, err := buildScopePolicyStatus(root, true)
		if err != nil {
			return managedScopeExitError(err)
		}
		status.GitUntrackedPaths = scopeGitUntrackedPaths(root, status.Evaluation)
		if flagJSON {
			if err := writePlannerJSON(cmd, status); err != nil {
				return err
			}
		} else {
			fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.status_summary", status.Stage, status.PolicyIdentityAligned,
				status.ObservedPendingReview, status.DesiredPolicyIdentity))
			if status.CodeDriftStatus == machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker {
				fmt.Fprintln(cmd.OutOrStdout(), cliMessage("governance.volumes_drift_not_evaluated", status.CodeDriftStatusReason))
			}
			if status.PolicyDiff != nil && status.PolicyDiff.Summary != "" {
				fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.status_policy_diff", status.PolicyDiff.Summary))
			}
			if len(status.GitUntrackedPaths) > 0 {
				shown := make([]string, 0, len(status.GitUntrackedPaths))
				for _, path := range status.GitUntrackedPaths {
					shown = append(shown, afs.EscapeControlChars(path))
				}
				paths := strings.Join(shown, ", ")
				if failOnUntracked {
					fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.git_untracked_check_failed", paths))
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.git_untracked_warning", paths))
				}
			}
		}
		if failOnUntracked && len(status.GitUntrackedPaths) > 0 {
			return &ExitError{Code: ExitDrift}
		}
		return nil
	}}
	command.Flags().StringVar(&transaction, "transaction", "", cliMessage("scope.flag.transaction"))
	command.Flags().BoolVar(&failOnUntracked, "fail-on-untracked", false, cliMessage("scope.flag.fail_on_untracked"))
	return command
}

func newScopeApproveCmd() *cobra.Command {
	var previewFile, actor, outFile string
	command := &cobra.Command{Use: "approve", Short: cliMessage("cli.short.scope_approve"), RunE: func(cmd *cobra.Command, _ []string) error {
		if err := validatePlannerOutput(outFile); err != nil {
			return managedScopeExitError(err)
		}
		data, err := readPlannerInput(previewFile)
		if err != nil {
			return managedScopeExitError(err)
		}
		preview, err := scopechange.DecodePreview(data)
		if err != nil {
			return managedScopeExitError(err)
		}
		if !preview.Plan.InteractionRequired {
			return managedScopeExitError(fmt.Errorf("managed_scope_approval_not_required"))
		}
		exact := hostInteractionCommand("scope", "approve", "--preview-file", previewFile, "--actor", actor, "--json")
		effect := managedScopeApprovalEffect(preview)
		var dialog *hostDialogRequest
		if root, rootErr := resolveRepoRoot(); rootErr == nil && scopechange.HostDialogEligible(preview) {
			dialog = scopeChangeDialogRequest(root, previewFile)
		}
		if err := requireHumanConfirmation(cmd, humanConfirmation{
			Prompt:       cliMessage("scope.approval_prompt", effect, preview.Plan.PlanID),
			ExactCommand: exact, Digest: preview.Plan.PlanID,
			SafeSummary: fmt.Sprintf("entry_removals=%d", len(preview.Plan.EntryRemoves)), ResumeAction: "managed scope apply",
			NotApproved: cliMessage("cli.approval.next.scope_change"), Dialog: dialog}); err != nil {
			return managedScopeExitError(err)
		}
		approval, err := scopechange.NewApproval(preview, actor, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339))
		if err != nil {
			return managedScopeExitError(err)
		}
		return writePlannerArtifact(cmd, approval, outFile)
	}}
	command.Flags().StringVar(&previewFile, "preview-file", "", cliMessage("scope.flag.preview_file"))
	command.Flags().StringVar(&actor, "actor", defaultApprovalActor, cliMessage("cognition.bootstrap.flag.actor"))
	command.Flags().StringVar(&outFile, "out-file", "", cliMessage("scope.flag.out_file"))
	_ = command.MarkFlagRequired("preview-file")
	return command
}

func newScopeAuthorizeCmd() *cobra.Command {
	var previewFile string
	command := &cobra.Command{Use: "authorize", Short: cliMessage("cli.short.scope_authorize"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		data, err := readPlannerInput(previewFile)
		if err != nil {
			return managedScopeExitError(err)
		}
		preview, err := scopechange.DecodePreview(data)
		if err != nil {
			return managedScopeExitError(err)
		}
		receipt, err := scopechange.NewPolicyBoundApproval(root, preview, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339))
		if err != nil {
			return managedScopeExitError(err)
		}
		return writePlannerJSON(cmd, receipt)
	}}
	command.Flags().StringVar(&previewFile, "preview-file", "", cliMessage("scope.flag.preview_file"))
	_ = command.MarkFlagRequired("preview-file")
	return command
}

func newScopeApplyCmd() *cobra.Command {
	var previewFile, approvalFile, authorizationFile string
	command := &cobra.Command{Use: "apply", Short: cliMessage("cli.short.scope_apply"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		data, err := readPlannerInput(previewFile)
		if err != nil {
			return managedScopeExitError(err)
		}
		preview, err := scopechange.DecodePreview(data)
		if err != nil {
			return managedScopeExitError(err)
		}
		var approval *scopechange.Approval
		var policyBound *scopechange.PolicyBoundApproval
		if approvalFile != "" {
			approvalBytes, readErr := readRegularBoundedFile(approvalFile, 4<<20)
			if readErr != nil {
				return managedScopeExitError(readErr)
			}
			approval, err = scopechange.DecodeApproval(approvalBytes)
			if err != nil {
				return managedScopeExitError(err)
			}
		}
		if authorizationFile != "" {
			authorizationBytes, readErr := readRegularBoundedFile(authorizationFile, 4<<20)
			if readErr != nil {
				return managedScopeExitError(readErr)
			}
			policyBound, err = scopechange.DecodePolicyBoundApproval(authorizationBytes)
			if err != nil {
				return managedScopeExitError(err)
			}
		}
		result, err := scopechange.ApplyAuthorized(root, preview, approval, policyBound)
		if err != nil {
			return managedScopeExitError(err)
		}
		return writeScopeChangeResult(cmd, root, result)
	}}
	command.Flags().StringVar(&previewFile, "preview-file", "", cliMessage("scope.flag.preview_file"))
	command.Flags().StringVar(&approvalFile, "approval-file", "", cliMessage("scope.flag.approval_file"))
	command.Flags().StringVar(&authorizationFile, "authorization-file", "", cliMessage("scope.flag.authorization_file"))
	_ = command.MarkFlagRequired("preview-file")
	return command
}

func newScopeResumeCmd() *cobra.Command {
	var transaction string
	command := &cobra.Command{Use: "resume", Short: cliMessage("cli.short.scope_resume"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		result, err := scopechange.Resume(root, transaction)
		if err != nil {
			return managedScopeExitError(err)
		}
		return writeScopeChangeResult(cmd, root, result)
	}}
	command.Flags().StringVar(&transaction, "transaction", "", cliMessage("scope.flag.transaction"))
	_ = command.MarkFlagRequired("transaction")
	return command
}

func newScopeRollbackCmd() *cobra.Command {
	var transaction string
	command := &cobra.Command{Use: "rollback", Short: cliMessage("cli.short.scope_rollback"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		result, err := scopechange.Rollback(root, transaction)
		if err != nil {
			return managedScopeExitError(err)
		}
		return writeScopeChangeResult(cmd, root, result)
	}}
	command.Flags().StringVar(&transaction, "transaction", "", cliMessage("scope.flag.transaction"))
	_ = command.MarkFlagRequired("transaction")
	return command
}

func newScopeAcknowledgeCmd() *cobra.Command {
	var reviewer string
	command := &cobra.Command{Use: "acknowledge", Short: cliMessage("cli.short.scope_acknowledge"), RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := resolveRepoRoot()
		if err != nil {
			return managedScopeExitError(err)
		}
		status, err := buildScopePolicyStatus(root, true)
		if err != nil {
			return managedScopeExitError(err)
		}
		if !status.PolicyIdentityAligned || status.Drift == nil || status.ObservedPendingReview == 0 {
			return managedScopeExitError(fmt.Errorf("observed_evidence_review_not_pending"))
		}
		paths := append([]string{}, status.Drift.ObservedNew...)
		paths = append(paths, status.Drift.ObservedChanged...)
		paths = append(paths, status.Drift.ObservedRemoved...)
		sort.Strings(paths)
		candidates := scopechange.CandidateSet{Version: machinecontract.ManagedScopeCandidateSetV1,
			Entries: []scopechange.EntryCandidate{}, Dispositions: []scopechange.EntryDisposition{},
			ObserveReview: &scopechange.ObserveReview{Paths: paths, ReviewStatus: scopechange.ReviewStatusReviewed, Reviewer: reviewer}}
		preparedAt := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
		preview, err := scopechange.Build(root, preparedAt, candidates)
		if err != nil {
			return managedScopeExitError(err)
		}
		// A review or high-risk posture needs a person: pause with a saved
		// preview, as scope activate does; Apply without an approval could
		// only fail (audit G4-14).
		if preview.Plan.InteractionRequired {
			return pauseScopeActivation(cmd, root, preview)
		}
		result, err := scopechange.Apply(root, preview, nil)
		if err != nil {
			return managedScopeExitError(err)
		}
		return writeScopeChangeResult(cmd, root, result)
	}}
	command.Flags().StringVar(&reviewer, "reviewed-by", "", cliMessage("scope.flag.reviewed_by"))
	_ = command.MarkFlagRequired("reviewed-by")
	return command
}

func writeScopeChangeResult(cmd *cobra.Command, root string, result *scopechange.Result) error {
	if flagJSON {
		return writePlannerJSON(cmd, result)
	}
	fmt.Fprintln(cmd.OutOrStdout(), cliMessage("scope.apply_summary", result.Status, result.TransactionID,
		result.IndexSHA256, result.BaselineSHA256))
	if result.Status == "applied" {
		writeScopeApplyOrphans(cmd.OutOrStdout(), root)
	}
	return nil
}

// writeScopeApplyOrphans names the Entries a role change just orphaned. A
// person who approved "1 file losing Index coverage" saw the file leave the
// Index, not that its Entry stays behind until someone removes it: the
// 2026-11-01 walk-through applied exactly that change and found verify,
// check, and Maintain blocked on an orphan nobody had mentioned. The Entry is
// not retired here because retiring cognition takes a reviewed candidate set;
// this only says what the next command is.
func writeScopeApplyOrphans(out io.Writer, root string) {
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil || set == nil || set.LayoutMode != cognition.LayoutVolumesV1 {
		return
	}
	facts, err := volumegovernance.Assess(root, cfg, set)
	if err != nil || len(facts.CodeDrift.Orphan) == 0 {
		return
	}
	if len(facts.CodeDrift.Orphan) == 1 {
		fmt.Fprintln(out, cliMessage("scope.apply_orphans_one", facts.CodeDrift.Orphan[0], facts.CodeDrift.Orphan[0]))
		return
	}
	fmt.Fprintln(out, cliMessage("scope.apply_orphans", len(facts.CodeDrift.Orphan), strings.Join(facts.CodeDrift.Orphan, ", ")))
}

// oneArgument is cobra.ExactArgs(1) with an error that names the argument.
// The stock "accepts 1 arg(s), received 0" told the walk-through user nothing
// about what scope rule add was missing.
func oneArgument(use string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != 1 {
			return errors.New(cliMessage("cli.one_argument_required", use))
		}
		return nil
	}
}

func buildScopePolicyStatus(root string, includeDrift bool) (*scopePolicyStatus, error) {
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return nil, err
	}
	policy := cfg.EffectiveManagedScope()
	curationExclude, err := managedScopeCurationExclusions(root, cfg)
	if err != nil {
		return nil, err
	}
	evaluation, err := managedscope.Build(root, policy, managedscope.BuildOptions{WalkOptions: cfg.WalkOptions(), CurationExclude: curationExclude})
	if err != nil {
		return nil, err
	}
	desired := evaluation.PolicyIdentity
	desiredBudget, err := cognitionbudget.Identity(cfg.EffectiveCognitionBudget())
	if err != nil {
		return nil, err
	}
	status := &scopePolicyStatus{Version: machinecontract.ManagedScopeStatusV2, RepositoryRoot: root, Stage: "aligned", DesiredPolicyIdentity: desired,
		DesiredBudgetIdentity: desiredBudget,
		Policy:                policy, Evaluation: evaluation, IndexCount: evaluation.IndexCount, ObserveCount: evaluation.ObserveCount,
		ExcludeCount: evaluation.ExcludeCount, RequiresHumanReview: evaluation.RequiredHumanReview,
		ObserveChangePolicy: policy.ObserveChangePolicy}
	currentBaseline, exists, err := baseline.Load(root)
	if err != nil {
		return nil, err
	}
	if exists {
		status.AppliedManagedScope = currentBaseline.ManagedScope
		if currentBaseline.ManagedScope == nil {
			status.ActivePolicyIdentity, _ = managedscope.Identity(managedscope.LegacyPolicy())
		} else {
			status.ActivePolicyIdentity = currentBaseline.ManagedScope.PolicyIdentity
			status.ActiveBudgetIdentity = currentBaseline.ManagedScope.BudgetPolicyIdentity
		}
	}
	status.PolicyIdentityAligned = exists && status.ActivePolicyIdentity == desired
	status.BudgetIdentityAligned = exists && (status.ActiveBudgetIdentity == "" || status.ActiveBudgetIdentity == desiredBudget)
	if !status.PolicyIdentityAligned || !status.BudgetIdentityAligned {
		status.Stage = "scope_change_required"
		if exists {
			status.PolicyDiff = managedstate.BuildPolicyDiff(cfg, currentBaseline,
				desired, status.ActivePolicyIdentity, desiredBudget, status.ActiveBudgetIdentity, curationExclude)
		}
	}
	raw, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(cfg.IndexPath)))
	if readErr == nil {
		status.Budget, err = buildScopeStatusBudget(root, cfg, raw)
		if err != nil {
			return nil, err
		}
	}
	if !includeDrift || !status.PolicyIdentityAligned || !status.BudgetIdentityAligned || !exists || readErr != nil {
		// Before the first Baseline there is no active identity to compare.
		if includeDrift && exists && status.ActivePolicyIdentity != "" {
			status.CodeDriftStatus = machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker
			switch {
			case !status.PolicyIdentityAligned || !status.BudgetIdentityAligned:
				status.CodeDriftStatusReason = machinecontract.CodeDriftReasonScopeChangeRequired
			default:
				status.CodeDriftStatusReason = machinecontract.CodeDriftReasonUnavailable
			}
		}
		return status, nil
	}
	highRiskApproved := currentBaseline.ManagedScope != nil && currentBaseline.ManagedScope.HighRiskApprovalDigest != ""
	snapshot, err := managedscope.Snapshot(root, evaluation, managedscope.SnapshotOptions{HighRiskContentApproved: highRiskApproved})
	if err != nil {
		return nil, err
	}
	document, _ := index.Parse(string(raw))
	index.ResolveRelPaths(document, root)
	if layout, layoutErr := cognition.DetectLayout(raw); layoutErr != nil {
		return nil, layoutErr
	} else if layout == cognition.LayoutVolumesV1 {
		set, loadErr := cognition.Load(root, cfg.IndexPath)
		if loadErr != nil {
			return nil, loadErr
		}
		if _, guardErr := scopechange.FormalCognitionBaselineGuards(root, cfg.IndexPath, currentBaseline, cfg.LineEndingTolerance); guardErr != nil {
			return nil, guardErr
		}
		code := set.Volumes[cognition.ScopeCode]
		if code == nil || code.State != cognition.AssetPresent || code.Document == nil {
			return nil, fmt.Errorf("managed_scope_code_volume_unavailable")
		}
		// The same projection governance reads, over the same state it would
		// load: the evaluation, this snapshot, and the active Baseline.
		drift, detected, driftErr := volumegovernance.CodeDrift(root, cfg, code.Document,
			&managedstate.State{Evaluation: evaluation, Snapshot: snapshot, Baseline: currentBaseline})
		if driftErr != nil {
			return nil, driftErr
		}
		status.Drift, status.DriftWarnings = &drift, detected.Warnings
		status.CodeDriftStatus = machinecontract.CodeDriftStatusEvaluated
	} else {
		// Legacy keeps its raw lists: it never classified held sources and is
		// read-only on this line.
		detected := baseline.DetectManagedScope(root, document, currentBaseline, snapshot, cfg.WalkOptions(), cfg.LineEndingTolerance)
		drift := volumegovernance.DriftOf(detected)
		status.Drift, status.DriftWarnings = &drift, detected.Warnings
		status.CodeDriftStatus = machinecontract.CodeDriftStatusEvaluated
	}
	status.ObservedPendingReview = len(status.Drift.ObservedNew) + len(status.Drift.ObservedChanged) + len(status.Drift.ObservedRemoved)
	status.AuthoringTargets = len(status.Drift.Missing)
	if status.ObservedPendingReview > 0 && policy.ObserveChangePolicy == machinecontract.ObserveChangeReviewRequired {
		status.Stage = "observed_evidence_review_required"
	} else if status.Budget != nil && len(status.Budget.Violations) > 0 {
		status.Stage = "budget_exceeded"
	} else if status.AuthoringTargets > 0 || len(status.Drift.Stale) > 0 || len(status.Drift.Orphan) > 0 || len(status.Drift.Unbaselined) > 0 {
		// An orphan or an unbaselined Entry is Code drift Maintain clears, as
		// Verify counts it; reading aligned over it disagreed (audit G4-09).
		status.Stage = "authoring_required"
	}
	return status, nil
}

// buildScopeStatusBudget measures the budget the operator is actually governed
// by. Under Volumes v1 cfg.IndexPath is the Root pointer — a few hundred bytes
// naming the other assets — so measuring it alone reported 101 tokens and 0
// Entries for a repository whose real index is 58166 tokens over 476 objects.
// That is the number `aoci scope status` shows, and it is the command every
// blocked budget path hands the operator, so it told them their index was empty
// at the exact moment they were being refused over it.
//
// Legacy repositories keep the single-asset measurement unchanged. Under Volumes
// v1 the per-field costs and per-Entry violations come from the object Volume,
// where the Entries are, and the Whole-Index total is rebound to the complete
// declared asset set.
func buildScopeStatusBudget(root string, cfg *config.Config, raw []byte) (*cognitionbudget.Report, error) {
	return scopechange.BuildBudgetReport(root, cfg, raw, cfg.EffectiveCognitionBudget())
}

func findScopeEvaluation(evaluation *managedscope.Evaluation, rel string) (managedscope.PathEvaluation, bool) {
	for _, group := range [][]managedscope.PathEvaluation{evaluation.Index, evaluation.Observe, evaluation.Exclude} {
		index := sort.Search(len(group), func(i int) bool { return group[i].Path >= rel })
		if index < len(group) && group[index].Path == rel {
			return group[index], true
		}
	}
	return managedscope.PathEvaluation{}, false
}

func containsScopePath(values []string, rel string) bool {
	for _, value := range values {
		if strings.TrimPrefix(filepath.ToSlash(value), "./") == rel {
			return true
		}
	}
	return false
}

func managedScopeCurationExclusions(root string, cfg *config.Config) ([]string, error) {
	value, exists, err := baseline.Load(root)
	if err != nil {
		return nil, err
	}
	if !exists {
		value = nil
	}
	return managedstate.CurationExclusions(root, cfg, value)
}

// rejectUnsupportedGlob refuses brace alternation in a glob rule. The glob
// compiler rejects character classes but treats "{" as a literal, so a rule such
// as assets/*.{png,jpg} was accepted and matched nothing, and the operator
// learned that only from Maintain still listing the files. Loading stays
// permissive on purpose: a persisted brace rule keeps loading, and keeps
// matching nothing, so no repository is wedged; only new or edited rules are
// refused, with the two spellings that work.
func rejectUnsupportedGlob(pattern, kind string) error {
	if strings.ToLower(strings.TrimSpace(kind)) == machinecontract.ScopePatternGlob && strings.ContainsAny(pattern, "{}") {
		return fmt.Errorf("glob_brace_alternation_not_supported: write one rule per extension, or a directory rule")
	}
	return nil
}

// rejectFormalAssetRule refuses a file rule that names the Root or a Volume.
// Evaluation never applies a rule to a formal asset, so a broad glob is left
// alone; an exact rule can only mean a misunderstanding, and the refusal says
// which asset it would have reached (#158).
func rejectFormalAssetRule(rule managedscope.Rule) error {
	normKind := strings.ToLower(strings.TrimSpace(rule.PatternKind))
	if normKind != machinecontract.ScopePatternFile {
		return nil
	}
	pattern, err := managedscope.NormalizePattern(rule.Pattern, normKind)
	if err != nil {
		return nil
	}
	if _, formal := cognition.FormalAssetOwner(pattern); formal {
		return fmt.Errorf("managed_scope_rule_targets_formal_asset: %s", pattern)
	}
	return nil
}

func managedScopeExitError(err error) error {
	var interaction *hostInteractionError
	if errors.As(err, &interaction) {
		return interactionExitError(interaction)
	}
	message := cliMessage("scope.error", err.Error())
	if strings.HasPrefix(err.Error(), "managed_scope_formal_volume_baseline_drift:") {
		message += "\n" + cliMessage("scope.formal_volume_baseline_drift_hint")
	}
	return &ExitError{Code: ExitInvalid, MachineCode: "managed_scope_invalid", Msg: message, Err: err}
}

// managedScopeApprovalEffect renders the consequences scopechange.ApprovalEffects
// selects, so the terminal prompt and the host dialog name the same effects.
func managedScopeApprovalEffect(preview *scopechange.Preview) string {
	return scopechange.ApprovalEffectSummary(preview)
}

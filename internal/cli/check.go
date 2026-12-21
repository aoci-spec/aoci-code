// aoci check: the aggregate pre-commit entry.
//
// check answers "does the current governance state allow a commit"; it does not redefine the physical facts.
//
// Blocking:
//   - ActionableMissing, including effective IncludedMissing;
//   - PendingCurationMissing;
//   - Stale;
//   - Unbaselined;
//   - dict;
//   - format;
//   - unfinished Entries or Curation draft batches.
//
// Shown but not blocking:
//   - RawMissing itself;
//   - CurationExcludedMissing;
//   - non-Pending SkippedMissing;
//   - Orphan;
//   - LineEndingOnly;
//   - the S quota;
//   - the E band;
//   - tagparse;
//   - StaleCurationDecisions themselves do not count as Issues again, since their paths have entered Actionable or Pending.
//
// Human-readable reading:
//   - RawMissing means only the raw physical fact "on disk, no Entry in the formal index";
//   - ActionableMissing and PendingCurationMissing are the Missing paths that still need governance;
//   - the compatibility machine fields missing and pending_curation are still kept by Score,
//     and new consumers prefer raw_missing and pending_curation_missing;
//   - the Ledger's exit_code and report.OK use the same verdict.
package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/indexgen"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
	"github.com/spf13/cobra"
)

// writeEScale prints the informational E scale audit: how many Code Entries
// carry a scale letter the source's line count contradicts, a short sample,
// and where to correct them. It never changes the exit code (#103).
func writeEScale(out io.Writer, facts volumegovernance.EScaleFacts) {
	if facts.Checked == 0 {
		return
	}
	fmt.Fprintln(out, cliMessage("check.e_scale", facts.Mismatched, facts.Checked))
	for i, item := range facts.Items {
		if i == 5 {
			break
		}
		fmt.Fprintln(out, cliMessage("check.e_scale_item", item.Path, item.Actual, item.FileLines, strings.Join(item.Expected, "/")))
	}
	if facts.Mismatched > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_e_scale"))
	}
}

// writeSCoverage prints the S coverage line and, when the machine hint rule
// fires, the one hint that points the operator at a cognition_optimization
// pass. Both are operator information: neither enters issues nor moves the
// exit code, and the Legacy Report and the Volumes budget facts feed it the
// same four figures.
func writeSCoverage(out io.Writer, bands []cognitionbudget.SCoverageBand, highEntries, highAbsent, highPercent int, legacy bool) {
	fmt.Fprintln(out, cliMessage("check.s_coverage", machinecontract.HighImportanceMinC, highEntries-highAbsent,
		highEntries, highPercent, cognitionbudget.FormatSCoverageBands(bands)))
	if !cognitionbudget.HighImportanceSAbsentHint(highEntries, highPercent) {
		return
	}
	// A Legacy layout cannot run the optimization the hint names: every write
	// tool answers legacy_read_only_migrate_required there, so the hint points
	// past the migration instead of at a command that refuses.
	if legacy {
		fmt.Fprintln(out, cliMessage("check.hint_s_coverage_legacy", highPercent, machinecontract.HighImportanceMinC,
			machinecontract.HighImportanceSAbsentHintPercent))
		return
	}
	fmt.Fprintln(out, cliMessage("check.hint_s_coverage", highPercent, machinecontract.HighImportanceMinC,
		machinecontract.HighImportanceSAbsentHintPercent))
}

type checkReport struct {
	OK              bool                    `json:"ok"`
	Issues          []string                `json:"issues"`
	Score           *indexgen.Score         `json:"score"`
	LocaleMigration localeMigrationCoverage `json:"locale_migration"`
}

type volumeCheckReport struct {
	EScale            *volumegovernance.EScaleFacts `json:"e_scale,omitempty"`
	OK                bool                          `json:"ok"`
	ExitCode          int                           `json:"exit_code"`
	StructureValid    bool                          `json:"structure_valid"`
	GovernanceAligned bool                          `json:"governance_aligned"`
	Findings          []volumegovernance.Finding    `json:"findings"`
	NextAction        string                        `json:"next_action"`
	Governance        *volumegovernance.Facts       `json:"governance"`
}

func dimByName(score *indexgen.Score, name string) indexgen.Dimension {
	for _, dimension := range score.Dimensions {
		if dimension.Name == name {
			return dimension
		}
	}

	return indexgen.Dimension{Name: name}
}

func init() {
	registerCommand(newCheckCmd())
}

func newCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: checkShortHelp(),
		Long:  checkLongHelp(),
		RunE:  runCheckCommand,
	}
}

func runCheckCommand(
	cmd *cobra.Command,
	args []string,
) error {
	start := time.Now()

	repoRoot, err := resolveRepoRoot()
	if err != nil {
		return &ExitError{Code: ExitConfig, Err: err}
	}

	if buildCLIGenerationNotice(repoRoot) != nil {
		defer baseline.DisableFingerprintCacheWrites()()
	}
	cfg, err := config.LoadReadOnly(repoRoot)
	if err != nil {
		return &ExitError{Code: ExitConfig, Err: err}
	}
	set, cognitionErr := cognition.Load(repoRoot, cfg.IndexPath)
	if cognitionErr != nil {
		return &ExitError{Code: ExitConfig, Err: cognitionErr}
	}
	if set.LayoutMode == cognition.LayoutVolumesV1 {
		return runVolumeCheck(cmd, repoRoot, cfg, set, start)
	}

	doc, _, err := loadIndexForCLI(cmd, repoRoot, cfg)
	if err != nil {
		return &ExitError{Code: ExitConfig, Err: err}
	}

	score, err := indexgen.BuildScore(repoRoot, cfg, doc)
	if err != nil {
		return &ExitError{Code: ExitInternal, Err: err}
	}

	// Legacy draft runs ended with the Legacy authoring surfaces (0.2.0); the
	// report keeps both fields, always empty, so its JSON shape is unchanged.

	formatDimension := dimByName(score, "format")
	dictDimension := dimByName(score, "dict")
	sQuotaDimension := dimByName(score, "squota")
	eScaleDimension := dimByName(score, "escale")
	tagParseDimension := dimByName(score, "tagparse")
	agentDimension := dimByName(score, "agent_ready")

	actionableDrift := score.Drift.ActionableMissing +
		score.Drift.PendingCurationMissing +
		score.Drift.Stale +
		score.Drift.Unbaselined +
		score.ManagedScope.ObservedPendingReview

	issues := []string{}
	if score.ManagedScope.ScopeChangeRequired {
		issues = append(issues, cliMessage("check.issue_scope_change", score.ManagedScope.PolicyIdentity, score.ManagedScope.ActivePolicyIdentity))
	}
	if score.ManagedScope.ObservedPendingReview > 0 {
		issues = append(issues, cliMessage("check.issue_observed_review", score.ManagedScope.ObservedPendingReview))
	}
	if score.CognitionBudget != nil && score.CognitionBudget.Mode == "enforce" && len(score.CognitionBudget.Violations) > 0 {
		issues = append(issues, cliMessage("check.issue_cognition_budget", len(score.CognitionBudget.Violations)))
	}
	localeCoverage := buildLocaleMigrationCoverage(cfg)
	if localeCoverage.Active {
		issues = append(issues, cliMessage(
			"check.issue_locale_migration",
			localeCoverage.FromLocale,
			localeCoverage.ToLocale,
			len(localeCoverage.Unresolved),
		))
	}

	if score.Drift.ActionableMissing+score.Drift.Stale > 0 {
		issues = append(
			issues,
			cliMessage(
				"check.issue_entries",
				score.Drift.ActionableMissing,
				score.Drift.Stale,
			),
		)
	}

	if score.Drift.PendingCurationMissing > 0 {
		issues = append(
			issues,
			cliMessage(
				"check.issue_pending",
				score.Drift.PendingCurationMissing,
			),
		)
	}

	if score.Drift.Unbaselined > 0 {
		issues = append(
			issues,
			cliMessage(
				"check.issue_unbaselined",
				score.Drift.Unbaselined,
			),
		)
	}

	if dictDimension.Bad > 0 {
		issues = append(
			issues,
			cliMessage(
				"check.issue_dict",
				dictDimension.Bad,
			),
		)
	}

	if formatDimension.Bad > 0 {
		issues = append(
			issues,
			cliMessage(
				"check.issue_format",
				formatDimension.Bad,
			),
		)
	}

	report := &checkReport{
		OK:              len(issues) == 0,
		Issues:          issues,
		Score:           score,
		LocaleMigration: localeCoverage,
	}

	exitCode := ExitOK
	if !report.OK {
		exitCode = ExitDrift
	}

	passed := report.OK
	if buildCLIGenerationNotice(repoRoot) == nil {
		ledger.Append(
			repoRoot,
			cfg.LedgerEnabled,
			ledger.Event{
				Op:            "check",
				Source:        ledger.SourceHuman,
				PathsCount:    score.DiskCount,
				DurationMs:    time.Since(start).Milliseconds(),
				DriftWarned:   actionableDrift > 0,
				WarningsCount: len(issues),
				ExitCode:      &exitCode,
				CheckPassed:   &passed,
			},
		)
	}

	out := cmd.OutOrStdout()

	if flagJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")

		if err := encoder.Encode(report); err != nil {
			return &ExitError{Code: ExitInternal, Err: err}
		}

		if exitCode != ExitOK {
			return &ExitError{Code: exitCode}
		}

		return nil
	}

	fmt.Fprintln(out, cliMessage("check.start", time.Now().UTC().Format(time.RFC3339)))
	fmt.Fprintln(out, cliMessage("legacy.read_only_hint"))

	if report.OK {
		fmt.Fprintln(out, cliMessage("check.ok"))
	} else {
		fmt.Fprintln(out, cliMessage("check.failed", len(issues)))

		for position, issue := range issues {
			fmt.Fprintf(out, "  %d. %s\n", position+1, issue)
		}
	}

	fmt.Fprintln(out, "──────────────────────────────")

	fmt.Fprintln(out, cliMessage(
		"check.detail",
		score.DiskCount,
		score.EntryCount,
		score.Drift.RawMissing,
		score.Drift.ActionableMissing,
		score.Drift.IncludedMissing,
		score.Drift.CurationExcludedMissing,
		score.Drift.SkippedMissing,
		score.Drift.PendingCurationMissing,
		score.Drift.StaleCurationDecisions,
		score.Drift.Orphan,
		score.Drift.Stale,
		score.Drift.Unbaselined,
		score.Drift.LineEndingOnly,
		sQuotaDimension.Bad,
		eScaleDimension.Bad,
		tagParseDimension.Bad,
		agentDimension.Bad == 0,
		score.IndexTokens,
	))

	if score.Drift.IncludedMissing > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_included", score.Drift.IncludedMissing))
	}

	if score.Drift.CurationExcludedMissing > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_excluded", score.Drift.CurationExcludedMissing))
	}

	nonPendingSkipped := score.Drift.SkippedMissing -
		score.Drift.PendingCurationMissing

	if nonPendingSkipped > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_skipped", nonPendingSkipped))
	}

	if score.Drift.PendingCurationMissing > 0 {
		fmt.Fprintln(out, cliMessage(
			"check.hint_pending",
			score.Drift.PendingCurationMissing,
			score.Drift.PendingCurationMissing,
		))
	}

	if score.Drift.StaleCurationDecisions > 0 {
		fmt.Fprintln(
			out,
			cliMessage("check.hint_stale_curation"),
		)
	}

	if score.Drift.Orphan > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_orphan"))
	}

	if score.Drift.LineEndingOnly > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_line_endings", score.Drift.LineEndingOnly))
	}

	if sQuotaDimension.Bad > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_squota"))
	}

	if budget := score.CognitionBudget; budget != nil {
		writeSCoverage(out, budget.SCoverage, budget.HighImportanceEntries, budget.HighImportanceSAbsent, budget.HighImportanceSAbsentPercent, true)
	}

	if eScaleDimension.Bad > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_escale"))
	}

	if tagParseDimension.Bad > 0 {
		fmt.Fprintln(out, cliMessage("check.hint_tagparse"))
	}

	if exitCode != ExitOK {
		return &ExitError{Code: exitCode}
	}

	return nil
}

func runVolumeCheck(cmd *cobra.Command, root string, cfg *config.Config, set *cognition.Set, start time.Time) error {
	facts, err := volumegovernance.Assess(root, cfg, set)
	if err != nil {
		return &ExitError{Code: ExitInvalid, Err: err}
	}
	exitCode := ExitOK
	if !facts.GovernanceAligned {
		exitCode = ExitDrift
	}
	escale := volumegovernance.AssessEScale(root, set)
	report := volumeCheckReport{OK: exitCode == ExitOK, ExitCode: exitCode,
		StructureValid: facts.StructureValid, GovernanceAligned: facts.GovernanceAligned,
		Findings: append([]volumegovernance.Finding{}, facts.Findings...), NextAction: facts.NextRequiredAction,
		Governance: facts, EScale: &escale}
	// result says the check ran; check_passed is its verdict (#150).
	passed := report.OK
	if buildCLIGenerationNotice(root) == nil {
		ledger.Append(root, cfg.LedgerEnabled, ledger.Event{Op: "check", Source: ledger.SourceHuman,
			PathsCount: facts.CodeSourceCount, DurationMs: time.Since(start).Milliseconds(),
			DriftWarned: !report.OK, WarningsCount: len(report.Findings), ExitCode: &exitCode,
			GovernanceResult: facts.Result, NextAction: facts.NextRequiredAction, CheckPassed: &passed})
	}
	if flagJSON {
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return &ExitError{Code: ExitInternal, Err: err}
		}
	} else if report.OK {
		fmt.Fprintln(cmd.OutOrStdout(), cliMessage("check.ok"))
	} else {
		fmt.Fprint(cmd.OutOrStdout(), cliMessage("check.volumes_drift", facts.Result, len(report.Findings)))
		writeVolumeGovernanceFindings(cmd.OutOrStdout(), facts)
	}
	if !flagJSON && facts.Code.Enabled {
		writeSCoverage(cmd.OutOrStdout(), facts.Budget.SCoverage, facts.Budget.HighImportanceEntries,
			facts.Budget.HighImportanceSAbsent, facts.Budget.HighImportanceSAbsentPercent, false)
	}
	if !flagJSON && facts.Code.Enabled {
		writeEScale(cmd.OutOrStdout(), escale)
	}
	if exitCode != ExitOK {
		return &ExitError{Code: exitCode}
	}
	return nil
}

// Package volumegovernance computes the deterministic, read-only governance
// facts shared by Volumes-aware Verify, Check, Guide, and Maintain. It owns no
// semantic authoring, authorization, Baseline advancement, or repair.
package volumegovernance

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/businesssource"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/curation"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
)

const Version = "volumes-governance-facts/v1"

const (
	ResultAligned           = "aligned"
	ResultAuthoringRequired = "authoring_required"
	ResultEvidenceRequired  = "evidence_required"
	ResultBlocked           = "blocked"
)

type AssetState struct {
	Enabled     bool   `json:"enabled"`
	Applicable  bool   `json:"applicable"`
	DomainState string `json:"domain_state"`
	AssetState  string `json:"asset_state"`
	Path        string `json:"path,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	ObjectCount int    `json:"object_count"`
}

type Drift struct {
	Missing         []string `json:"missing"`
	Orphan          []string `json:"orphan"`
	Stale           []string `json:"stale"`
	Unbaselined     []string `json:"unbaselined"`
	LineEndingOnly  []string `json:"line_ending_only"`
	ObservedNew     []string `json:"observed_new"`
	ObservedChanged []string `json:"observed_changed"`
	ObservedRemoved []string `json:"observed_removed"`
	// Skipped holds index-role files that have no Entry and whose bytes carry
	// nothing a model can read into semantics: empty, binary, above the read
	// limit, or unreadable. CurationExcluded holds index-role files without an
	// Entry that the team's curation policy or a valid decision keeps out.
	// Neither is authoring debt: they are reported, never planned, never block,
	// and a moved fingerprint on one of them binds nothing.
	Skipped          []string `json:"skipped"`
	CurationExcluded []string `json:"curation_excluded"`
}

const (
	// FindingCodeSkipped marks an index-role file without an Entry whose bytes a
	// model cannot read into semantics; Cause carries the profile reason
	// (empty, binary, oversize, or unreadable:...).
	FindingCodeSkipped = "code_skipped"
	// FindingCodeCurationExcluded marks an index-role file without an Entry that
	// curation policy keeps out; Cause names the policy source.
	FindingCodeCurationExcluded = "code_curation_excluded"
	// FindingCodeDatabaseEngineNotImplemented names a declared database source
	// whose engine has no collector yet; nothing waits for its Evidence.
	FindingCodeDatabaseEngineNotImplemented = "database_source_engine_not_implemented"
)

// Informational reports whether a finding code describes a fact that neither
// blocks nor creates authoring debt. finalize names these explicitly because
// its default arm means blocked, and Guide leaves them out of the targets it
// promises a model can execute.
func Informational(code string) bool {
	switch code {
	case "code_volume_line_ending_only", "database_volume_line_ending_only",
		"root_volume_line_ending_only", "meta_volume_line_ending_only",
		"root_volume_baseline_drift", "meta_volume_baseline_drift",
		FindingCodeSkipped, FindingCodeCurationExcluded, FindingCodeDatabaseEngineNotImplemented:
		return true
	}
	return false
}

// CodeAuthoringWork is the Code authoring work one Maintain round can plan:
// the paths Maintain issues as candidates, each once and in issue order.
// Maintain builds its candidates and its batch total from this one value and
// Guide reports the same total, so the two cannot disagree. Before it existed
// each added the drift lists on its own, which counted a fresh file twice and
// counted curation-excluded files that no candidate would ever carry, so
// remaining never reached zero.
type CodeAuthoringWork struct {
	Targets []string
}

// IsStructuralFRASFinding reports whether code is one of the v1 structural
// FRAS field-length governance findings (F/R/S rune limits).
func IsStructuralFRASFinding(code string) bool {
	switch code {
	case machinecontract.FindingCodeFRASFTooLong,
		machinecontract.FindingCodeFRASRTooLong,
		machinecontract.FindingCodeFRASSTooLong:
		return true
	}
	return false
}

// CodeAuthoringWorkForFacts derives the Code authoring work from drift plus
// any existing non-orphan Code Entry flagged with a structural FRAS length
// violation so Maintain and Guide plan its repair in the same batch flow.
func CodeAuthoringWorkForFacts(set *cognition.Set, facts *Facts) CodeAuthoringWork {
	if facts == nil {
		return CodeAuthoringWork{}
	}
	work := CodeAuthoringWorkFor(set, facts.CodeDrift)
	if set == nil {
		return work
	}
	codeAsset := set.Volumes[cognition.ScopeCode]
	if codeAsset == nil {
		return work
	}
	entries := map[string]bool{}
	for _, object := range codeAsset.Objects {
		entries[object.CanonicalRef] = true
	}
	orphans := map[string]bool{}
	for _, rel := range facts.CodeDrift.Orphan {
		orphans[rel] = true
	}
	seen := map[string]bool{}
	for _, path := range work.Targets {
		seen[path] = true
	}
	extra := []string{}
	for _, finding := range facts.Findings {
		if finding.Domain != cognition.ScopeCode || !IsStructuralFRASFinding(finding.Code) {
			continue
		}
		if !entries[finding.Target] {
			continue
		}
		rel := strings.TrimPrefix(finding.Target, "code:")
		if rel == "" || orphans[rel] || seen[rel] {
			continue
		}
		seen[rel] = true
		extra = append(extra, rel)
	}
	sort.Strings(extra)
	work.Targets = append(work.Targets, extra...)
	return work
}

// DatabaseStructuralFRASRefs returns the sorted canonical object references of
// current-evidence Database Entries that carry a structural FRAS length finding
// and are not already in missing/stale/unbaselined drift, so Maintain and Guide
// can include them for repair.
func DatabaseStructuralFRASRefs(facts *Facts) []string {
	if facts == nil {
		return nil
	}
	currentItems := map[string]bool{}
	for _, item := range facts.DatabaseCognition.Items {
		if item.State == machinecontract.DatabaseCognitionCurrent {
			currentItems[item.ObjectRef] = true
		}
	}
	seen := map[string]bool{}
	refs := []string{}
	for _, finding := range facts.Findings {
		if finding.Domain != cognition.ScopeDatabase || !IsStructuralFRASFinding(finding.Code) {
			continue
		}
		if !currentItems[finding.Target] || seen[finding.Target] {
			continue
		}
		seen[finding.Target] = true
		refs = append(refs, finding.Target)
	}
	// Under cognition-budget-policy/v2 enforce, per-field limits are reported
	// through Budget.Violations rather than AssessStructuralFRASFindings.
	// Surface over-limit Database Entries here only under enforce mode so
	// observe mode stays aligned with Verify/Check (T1-02).
	if facts.Budget.Mode == machinecontract.BudgetModeEnforce {
		for _, violation := range facts.Budget.Violations {
			if !cognition.IsCanonicalDatabaseRef(violation.Path) {
				continue
			}
			if !currentItems[violation.Path] || seen[violation.Path] {
				continue
			}
			seen[violation.Path] = true
			refs = append(refs, violation.Path)
		}
	}
	sort.Strings(refs)
	return refs
}

// CodeAuthoringWorkFor derives the work from the drift lists in Maintain's
// own order: Missing paths are created; Stale and Unbaselined paths are
// updated only when the Code Volume already carries their Entry (a fresh file
// sits in Unbaselined too and is covered by its Missing create). The lists
// come from Assess, which already holds skipped and curation-excluded files
// out of them, so this never plans what Verify does not count and never
// counts what it cannot plan. Files the planner later cannot hash are the
// only thing this count cannot see.
func CodeAuthoringWorkFor(set *cognition.Set, drift Drift) CodeAuthoringWork {
	entries := map[string]bool{}
	if set != nil {
		if asset := set.Volumes[cognition.ScopeCode]; asset != nil {
			for _, object := range asset.Objects {
				entries[object.CanonicalRef] = true
			}
		}
	}
	seen := map[string]bool{}
	targets := make([]string, 0, len(drift.Missing)+len(drift.Stale)+len(drift.Unbaselined))
	for _, path := range drift.Missing {
		if !seen[path] {
			seen[path] = true
			targets = append(targets, path)
		}
	}
	for _, path := range append(append([]string{}, drift.Stale...), drift.Unbaselined...) {
		if entries["code:"+path] && !seen[path] {
			seen[path] = true
			targets = append(targets, path)
		}
	}
	return CodeAuthoringWork{Targets: targets}
}

// heldSources is the one classification of the index-role files that have no
// Entry: which a model can author, and which carry nothing it can read (empty,
// binary, above the read limit, unreadable) or are kept out by the team's
// curation policy or a valid decision. Verify, Check, Guide, and Maintain all
// read it from the Facts, so no consumer can count a held file as authoring
// debt that another never plans. Until v0.1.0-rc14 Verify reported every raw
// Missing file while Maintain withheld the held ones behind a decision that
// Volumes v1 has no path to make, so a repository holding one image could not
// reach aligned in auto mode.
type heldSources struct {
	actionable []string
	skipped    []curation.SkippedMissing
	excluded   []curation.ExcludedMissing
	held       map[string]bool
}

// ClassifyCodeDrift is the one projection of a raw Code drift detection into
// governance debt: held sources (empty, binary, oversize, or curation-excluded
// index files) leave Missing, Stale, and Unbaselined and are reported as
// Skipped and CurationExcluded instead. Assess and the post-Apply alignment
// inspector both consume it, so a write can never be judged unaligned over a
// file Verify would never count as debt (#90).
func ClassifyCodeDrift(root string, cfg *config.Config, detected *baseline.DetectResult) Drift {
	drift, _ := classifyCodeDrift(root, cfg, detected)
	return drift
}

// CodeDrift is the one Code drift projection of a Volumes repository: the
// formal cognition assets leave the snapshot and the Baseline
// (cognition.BusinessScope), the Code Volume's Entries are detected against
// what remains with the team's walk options and line-ending policy, and
// held sources (empty, binary, oversize, unreadable, curation-excluded) are
// split out of Missing as informational. Verify, Check, the Guide, Maintain,
// Overview, the post-Apply inspector, and scope status all read this one
// function, so no two of them can disagree about a tree (#158, #90). The
// raw DetectResult comes back beside the Drift for callers that report its
// warnings. The state is read, never changed.
func CodeDrift(root string, cfg *config.Config, document *index.Document, managed *managedstate.State) (Drift, *baseline.DetectResult, error) {
	drift, detected, _, err := codeDrift(root, cfg, document, managed)
	return drift, detected, err
}

// assessCodeDrift is a package hook only so tests can exercise the fail-closed
// code_drift_unavailable guard directly.
var assessCodeDrift = codeDrift

func codeDrift(root string, cfg *config.Config, document *index.Document, managed *managedstate.State) (Drift, *baseline.DetectResult, heldSources, error) {
	if managed == nil {
		return Drift{}, nil, heldSources{}, fmt.Errorf("managed_state_required")
	}
	projected := *managed
	projected.Snapshot, projected.Baseline = cognition.BusinessScope(managed.Snapshot, managed.Baseline)
	detected, err := managedstate.Detect(root, cfg, document, &projected)
	if err != nil {
		return Drift{}, nil, heldSources{}, err
	}
	drift, held := classifyCodeDrift(root, cfg, detected)
	return drift, detected, held, nil
}

// DriftOf copies a raw DetectResult into the Drift shape without
// classifying held sources, for the Legacy readers that never did.
func DriftOf(detected *baseline.DetectResult) Drift {
	if detected == nil {
		return Drift{}
	}
	return Drift{Missing: append([]string{}, detected.Missing...), Orphan: append([]string{}, detected.Orphan...),
		Stale: append([]string{}, detected.Stale...), Unbaselined: append([]string{}, detected.Unbaselined...),
		LineEndingOnly: detected.LineEndingOnly, ObservedNew: detected.ObservedNew,
		ObservedChanged: detected.ObservedChanged, ObservedRemoved: detected.ObservedRemoved,
		Skipped: []string{}, CurationExcluded: []string{}}
}

func classifyCodeDrift(root string, cfg *config.Config, detected *baseline.DetectResult) (Drift, heldSources) {
	held := classifyHeldSources(root, cfg, detected.Missing)
	return Drift{Missing: held.actionable, Orphan: append([]string{}, detected.Orphan...),
		Stale: held.without(detected.Stale), Unbaselined: held.without(detected.Unbaselined),
		LineEndingOnly: detected.LineEndingOnly, ObservedNew: detected.ObservedNew,
		ObservedChanged: detected.ObservedChanged, ObservedRemoved: detected.ObservedRemoved,
		Skipped: held.skippedPaths(), CurationExcluded: held.excludedPaths()}, held
}

func classifyHeldSources(root string, cfg *config.Config, missing []string) heldSources {
	result := heldSources{actionable: append([]string{}, missing...), held: map[string]bool{}}
	classification, _, _, err := curation.BuildClassification(root, cfg, missing)
	if err != nil {
		// Without a readable curation asset every Missing path stays actionable,
		// as Maintain always planned it.
		return result
	}
	result.actionable = append([]string{}, classification.Actionable...)
	result.skipped = classification.Skipped
	result.excluded = classification.CurationExcluded
	for _, item := range classification.Skipped {
		result.held[item.Path] = true
	}
	for _, item := range classification.CurationExcluded {
		result.held[item.Path] = true
	}
	return result
}

// without drops held paths from a drift list: a held file has no Entry, so a
// fingerprint that moved binds nothing and no authoring could ever clear it.
func (h heldSources) without(paths []string) []string {
	kept := make([]string, 0, len(paths))
	for _, path := range paths {
		if !h.held[path] {
			kept = append(kept, path)
		}
	}
	return kept
}

func (h heldSources) skippedPaths() []string {
	paths := make([]string, 0, len(h.skipped))
	for _, item := range h.skipped {
		paths = append(paths, item.Path)
	}
	return paths
}

func (h heldSources) excludedPaths() []string {
	paths := make([]string, 0, len(h.excluded))
	for _, item := range h.excluded {
		paths = append(paths, item.Path)
	}
	return paths
}

type ManagedScopeFacts struct {
	Aligned               bool                     `json:"aligned"`
	ScopeChangeRequired   bool                     `json:"scope_change_required"`
	PolicyIdentity        string                   `json:"policy_identity,omitempty"`
	ActivePolicyIdentity  string                   `json:"active_policy_identity,omitempty"`
	PolicyDiff            *managedstate.PolicyDiff `json:"policy_diff,omitempty"`
	IndexCount            int                      `json:"index_count"`
	ObserveCount          int                      `json:"observe_count"`
	ExcludeCount          int                      `json:"exclude_count"`
	ObservedPendingReview int                      `json:"observed_pending_review"`
}

type BudgetFacts struct {
	Version          string                             `json:"version,omitempty"`
	Mode             string                             `json:"mode"`
	Status           string                             `json:"status"`
	WholeIndexTokens int                                `json:"whole_index_tokens"`
	TargetTokens     int                                `json:"target_tokens"`
	WarningTokens    int                                `json:"warning_tokens"`
	MaxTokens        int                                `json:"max_tokens"`
	R                []cognitionbudget.FieldBand        `json:"r,omitempty"`
	S                []cognitionbudget.FieldBand        `json:"s,omitempty"`
	Fields           *cognitionbudget.FieldLimitsPolicy `json:"fields,omitempty"`
	Violations       []cognitionbudget.Violation        `json:"violations"`
	// SCoverage and the three high-importance figures are the same S-presence
	// facts cognitionbudget.Report carries for a Legacy index, measured here
	// over the Code Volume: the population a cognition_optimization pass
	// reviews. They are a few integers per band and stay outside the transport
	// bounding lists.
	SCoverage                    []cognitionbudget.SCoverageBand `json:"s_coverage"`
	HighImportanceEntries        int                             `json:"high_importance_entries"`
	HighImportanceSAbsent        int                             `json:"high_importance_s_absent"`
	HighImportanceSAbsentPercent int                             `json:"high_importance_s_absent_percent"`
}

type Finding struct {
	Code             string `json:"code"`
	Domain           string `json:"domain,omitempty"`
	Target           string `json:"target,omitempty"`
	Cause            string `json:"cause,omitempty"`
	ExpectedOwner    string `json:"expected_owner,omitempty"`
	ActualOwner      string `json:"actual_owner,omitempty"`
	AffectedPath     string `json:"affected_path,omitempty"`
	SafeRepairAction string `json:"safe_repair_action,omitempty"`
}

type DatabaseEvidenceFacts struct {
	State           string `json:"state"`
	Configured      int    `json:"configured_sources"`
	Accepted        int    `json:"accepted_sources"`
	BaselineCurrent bool   `json:"baseline_current"`
}

type Facts struct {
	BaselineSHA256          string                 `json:"-"` // Exact Baseline bytes used by this assessment.
	AutomationMode          string                 `json:"-"` // Assessed team automation mode; drives AutoBootstrapDatabaseOnMaintain.
	Version                 string                 `json:"version"`
	Layout                  string                 `json:"layout"`
	EnabledDomains          []string               `json:"enabled_domains"`
	StructureValid          bool                   `json:"structure_valid"`
	GovernanceAligned       bool                   `json:"governance_aligned"`
	CompositeIdentity       string                 `json:"composite_identity"`
	Root                    AssetState             `json:"root"`
	Meta                    AssetState             `json:"meta"`
	Code                    AssetState             `json:"code"`
	Database                AssetState             `json:"database"`
	CodeSourceCount         int                    `json:"code_source_count"`
	CodeEntryCount          int                    `json:"code_entry_count"`
	DatabaseEntryCount      int                    `json:"database_entry_count"`
	DatabaseBindingCount    int                    `json:"database_binding_count"`
	CodeDrift               Drift                  `json:"code_drift"`
	CodeDriftStatus         string                 `json:"code_drift_status,omitempty"`
	CodeDriftStatusReason   string                 `json:"code_drift_status_reason,omitempty"`
	ManagedScope            ManagedScopeFacts      `json:"managed_scope"`
	Budget                  BudgetFacts            `json:"budget"`
	DatabaseCognition       dbcognition.Assessment `json:"database_cognition"`
	DatabaseEvidence        DatabaseEvidenceFacts  `json:"database_evidence"`
	RelationFindings        []cognition.Finding    `json:"relation_findings"`
	PendingTransactions     int                    `json:"pending_transactions"`
	PendingTransactionFiles []string               `json:"pending_transaction_files,omitempty"`
	RecoveryPending         bool                   `json:"recovery_pending"`
	ThirdPartyConflict      bool                   `json:"third_party_conflict"`
	NetworkAccessed         bool                   `json:"network_accessed"`
	BusinessSourceSHA256    string                 `json:"business_source_sha256,omitempty"`
	Result                  string                 `json:"result"`
	AffectedDomains         []string               `json:"affected_domains"`
	NextRequiredAction      string                 `json:"next_required_action"`
	Findings                []Finding              `json:"findings"`
	// ListTruncation is present only on a transport projection produced by
	// BoundListsForTransport: it names every enumeration that was cut to the
	// leading sample and carries the complete counts. Verify, Check, and Guide
	// never set it; their lists stay complete.
	ListTruncation *ListTruncation `json:"list_truncation,omitempty"`
	// ObservedEvidence is the Observe evidence waiting for review, each item
	// with its current digest, and ObservedReviewDigest binds the whole list
	// (#151). They stay out of the governance JSON: Maintain publishes them as
	// observe_review, and the observe_review intent recomputes and compares,
	// so a review confirms exactly the bytes it was shown.
	ObservedEvidence     []ObservedEvidence `json:"-"`
	ObservedReviewDigest string             `json:"-"`
	// receiptlessAtomicWriteAllSettleable is true when at least one guarded
	// asset has pending exchange files and every such asset can be settled
	// without changing its bytes.
	receiptlessAtomicWriteAllSettleable      bool
	receiptlessAtomicWriteSettleableTargets  map[string]bool
	receiptlessAtomicWriteOversizeTargets    map[string]bool
	receiptlessAtomicWriteOversizeCompanions map[string]bool
}

// CodeReadyForDatabaseBootstrap is shared by governance routing and the
// Bootstrap preflight. Database Evidence does not establish Code readiness.
func (facts *Facts) CodeReadyForDatabaseBootstrap() bool {
	drift := facts.CodeDrift
	return facts.StructureValid && !facts.RecoveryPending &&
		facts.Code.AssetState == cognition.AssetPresent &&
		facts.CodeDriftStatus != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker &&
		facts.CodeDriftStatus != machinecontract.CodeDriftStatusNotApplicable &&
		facts.ManagedScope.Aligned && facts.ManagedScope.ObservedPendingReview == 0 &&
		len(drift.Missing)+len(drift.Orphan)+len(drift.Stale)+len(drift.Unbaselined) == 0 &&
		!slices.ContainsFunc(facts.Findings, func(finding Finding) bool {
			return finding.Code == "code_volume_unbaselined" ||
				finding.Code == "root_locale_mismatch" ||
				finding.Code == "cognition_budget_exceeded" ||
				finding.Code == "cognition_budget_policy_invalid" ||
				(finding.Domain == cognition.ScopeCode && IsStructuralFRASFinding(finding.Code))
		})
}

// DatabaseCognitionReport keeps the domain's counts and alignment. When it
// owes work, its next action must respect the shared governance decision.
func (facts *Facts) DatabaseCognitionReport() dbcognition.Assessment {
	report := facts.DatabaseCognition
	if !report.CognitionCurrent {
		report.NextAction = facts.NextRequiredAction
	}
	return report
}

// AutoBootstrapDatabaseOnMaintain reports whether the next no-argument
// aoci_maintain will run Database Cognition Bootstrap automatically instead of
// requiring the operator to run the CLI bootstrap command. Every governance
// outlet (finalize, DatabaseEvidenceRemediation, TerminalProof, next_commands,
// Guide, CLI render, UI, and Maintain itself) reads this one predicate.
func (facts *Facts) AutoBootstrapDatabaseOnMaintain() bool {
	if facts == nil {
		return false
	}
	return facts.AutomationMode == config.AutomationModeAuto &&
		facts.Layout == cognition.LayoutVolumesV1 &&
		facts.Result == ResultEvidenceRequired &&
		!facts.Database.Enabled &&
		(facts.Database.AssetState == "" || facts.Database.AssetState == cognition.AssetAbsent) &&
		facts.DatabaseCognition.NextAction == machinecontract.DatabaseCognitionActionBootstrapVolume &&
		facts.CodeReadyForDatabaseBootstrap()
}

// DatabaseEvidenceRemediation describes the next CLI operation for an Evidence
// stop. Only sources with missing or invalid Evidence need a snapshot. When
// AutoBootstrapDatabaseOnMaintain holds, no CLI command is owed because the
// next no-argument Maintain runs Bootstrap itself.
func (facts *Facts) DatabaseEvidenceRemediation() (bootstrap bool, snapshotSources []string) {
	if facts == nil || facts.Result != ResultEvidenceRequired || facts.AutoBootstrapDatabaseOnMaintain() {
		return false, nil
	}
	if facts.NextRequiredAction == machinecontract.DatabaseCognitionActionBootstrapVolume {
		return true, nil
	}
	for _, source := range facts.DatabaseCognition.Sources {
		if source.State == machinecontract.DatabaseCognitionEvidenceUnavailable || source.State == machinecontract.DatabaseCognitionEvidenceInvalid {
			snapshotSources = append(snapshotSources, source.SourceID)
		}
	}
	return false, snapshotSources
}

// ObservedEvidence is one Observe source whose bytes moved since the active
// Baseline. SHA256 is the current raw digest, empty for a removed file.
type ObservedEvidence struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	SHA256 string `json:"sha256,omitempty"`
}

const (
	ObservedChangeNew     = "new"
	ObservedChangeChanged = "changed"
	ObservedChangeRemoved = "removed"
)

// ObservedReviewDigest binds a complete pending-evidence list: every path, how
// it moved, and its current bytes. Empty when nothing waits for review.
func ObservedReviewDigest(evidence []ObservedEvidence) string {
	if len(evidence) == 0 {
		return ""
	}
	ordered := append([]ObservedEvidence{}, evidence...)
	sort.Slice(ordered, func(left, right int) bool {
		if ordered[left].Path != ordered[right].Path {
			return ordered[left].Path < ordered[right].Path
		}
		return ordered[left].Change < ordered[right].Change
	})
	hash := sha256.New()
	hash.Write([]byte("observed-review/v1\n"))
	for _, item := range ordered {
		hash.Write([]byte(item.Change + "\t" + item.Path + "\t" + item.SHA256 + "\n"))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func observedEvidence(drift Drift, snapshot map[string]baseline.Fingerprint) []ObservedEvidence {
	evidence := []ObservedEvidence{}
	for _, group := range []struct {
		change string
		paths  []string
	}{{ObservedChangeNew, drift.ObservedNew}, {ObservedChangeChanged, drift.ObservedChanged}, {ObservedChangeRemoved, drift.ObservedRemoved}} {
		for _, path := range group.paths {
			item := ObservedEvidence{Path: path, Change: group.change}
			if group.change != ObservedChangeRemoved {
				item.SHA256 = snapshot[path].SHA256
			}
			evidence = append(evidence, item)
		}
	}
	sort.Slice(evidence, func(left, right int) bool { return evidence[left].Path < evidence[right].Path })
	return evidence
}

// ListTruncation reports the sample bound applied to per-item enumerations
// and the full count of every list that exceeded it.
type ListTruncation struct {
	Limit  int            `json:"limit"`
	Totals map[string]int `json:"totals"`
}

// BoundListsForTransport returns a copy of facts whose per-item enumerations
// keep at most limit leading items, recording each cut list's complete count
// in ListTruncation. Findings, drift lists, relation findings, and Database
// cognition items are situational awareness in a Maintain response; the
// actionable set is the candidate list, and the complete enumerations remain
// available from Verify and Check. Counts and every scalar fact are unchanged,
// so the projection never alters a governance decision.
func BoundListsForTransport(facts *Facts, limit int) *Facts {
	if facts == nil || limit < 0 {
		return facts
	}
	bounded := *facts
	totals := map[string]int{}
	cutStrings := func(name string, values []string) []string {
		if len(values) <= limit {
			return values
		}
		totals[name] = len(values)
		return append([]string{}, values[:limit]...)
	}
	bounded.CodeDrift = Drift{
		Missing:          cutStrings("code_drift.missing", facts.CodeDrift.Missing),
		Orphan:           cutStrings("code_drift.orphan", facts.CodeDrift.Orphan),
		Stale:            cutStrings("code_drift.stale", facts.CodeDrift.Stale),
		Unbaselined:      cutStrings("code_drift.unbaselined", facts.CodeDrift.Unbaselined),
		LineEndingOnly:   cutStrings("code_drift.line_ending_only", facts.CodeDrift.LineEndingOnly),
		ObservedNew:      cutStrings("code_drift.observed_new", facts.CodeDrift.ObservedNew),
		ObservedChanged:  cutStrings("code_drift.observed_changed", facts.CodeDrift.ObservedChanged),
		ObservedRemoved:  cutStrings("code_drift.observed_removed", facts.CodeDrift.ObservedRemoved),
		Skipped:          cutStrings("code_drift.skipped", facts.CodeDrift.Skipped),
		CurationExcluded: cutStrings("code_drift.curation_excluded", facts.CodeDrift.CurationExcluded),
	}
	bounded.PendingTransactionFiles = cutStrings("pending_transaction_files", facts.PendingTransactionFiles)
	if len(facts.Budget.Violations) > limit {
		// One violation per Entry over its band: a migrated index in observe
		// mode can carry hundreds, each with its path, and none of them feeds
		// a Maintain decision the candidates do not already carry.
		totals["budget.violations"] = len(facts.Budget.Violations)
		bounded.Budget.Violations = append([]cognitionbudget.Violation{}, facts.Budget.Violations[:limit]...)
	}
	if len(facts.Findings) > limit {
		totals["findings"] = len(facts.Findings)
		bounded.Findings = append([]Finding{}, facts.Findings[:limit]...)
	}
	if len(facts.RelationFindings) > limit {
		totals["relation_findings"] = len(facts.RelationFindings)
		bounded.RelationFindings = append([]cognition.Finding{}, facts.RelationFindings[:limit]...)
	}
	// Current database items are dropped from the transport copy entirely, not
	// merely bounded. A current item feeds no Maintain decision — candidates are
	// built from the unbounded facts before this projection runs, and current
	// state produces none — yet each one carries its complete Entry text plus
	// evidence and binding hashes. A 52-table repository with every table
	// current paid twenty full entries of dead weight per Maintain and answered
	// one call with 53 KB, which a real host spilled to disk. The Summary keeps
	// the current count; Verify and Check keep the full enumeration.
	actionableItems := make([]dbcognition.Item, 0, len(facts.DatabaseCognition.Items))
	for _, item := range facts.DatabaseCognition.Items {
		if item.State == machinecontract.DatabaseCognitionCurrent {
			continue
		}
		actionableItems = append(actionableItems, item)
	}
	if len(actionableItems) < len(facts.DatabaseCognition.Items) || len(actionableItems) > limit {
		totals["database_cognition.items"] = len(facts.DatabaseCognition.Items)
	}
	if len(actionableItems) > limit {
		actionableItems = actionableItems[:limit]
	}
	if len(actionableItems) != len(facts.DatabaseCognition.Items) {
		bounded.DatabaseCognition.Items = actionableItems
	}
	if len(totals) > 0 {
		bounded.ListTruncation = &ListTruncation{Limit: limit, Totals: totals}
	}
	return &bounded
}

// Assess consumes an already validated CognitionSet and current local
// governance authorities. The result is deterministic for the same formal
// bytes, Baseline, configuration, Curation, and saved Database Evidence.
func Assess(root string, cfg *config.Config, set *cognition.Set) (*Facts, error) {
	return assess(root, cfg, set, nil, "", nil)
}

// AssessWithSnapshot returns the same governance verdict and the Code source
// snapshot that actually determined it. It does not rescan or relax a check.
// The caller may reuse the verdict only while all of its inputs remain equal.
func AssessWithSnapshot(root string, cfg *config.Config, set *cognition.Set) (*Facts, *managedstate.State, error) {
	var snapshot *managedstate.State
	facts, err := assess(root, cfg, set, nil, "", &snapshot)
	return facts, snapshot, err
}

// AssessWithManagedState evaluates the same governance verdict while reusing a
// caller-validated Code managed state from the same locked commit/alignment
// sequence. When the preloaded state does not match the live Baseline's policy
// or budget bindings, it falls back transparently to managedstate.LoadFromBaseline.
func AssessWithManagedState(root string, cfg *config.Config, set *cognition.Set, preloaded *managedstate.State, precomputedBusinessSourceSHA string) (*Facts, error) {
	return assess(root, cfg, set, preloaded, precomputedBusinessSourceSHA, nil)
}

func canRebindPreloadedManagedState(preloaded *managedstate.State, loadedBaseline *baseline.Baseline) bool {
	if preloaded == nil || loadedBaseline == nil || preloaded.Legacy || preloaded.ScopeChangeRequired ||
		preloaded.Evaluation == nil || preloaded.Baseline == nil ||
		preloaded.Baseline.ManagedScope == nil || loadedBaseline.ManagedScope == nil {
		return false
	}
	return preloaded.Baseline.ManagedScope.PolicyIdentity == loadedBaseline.ManagedScope.PolicyIdentity &&
		preloaded.Baseline.ManagedScope.BudgetPolicyIdentity == loadedBaseline.ManagedScope.BudgetPolicyIdentity &&
		preloaded.Baseline.ManagedScope.HighRiskApprovalDigest == loadedBaseline.ManagedScope.HighRiskApprovalDigest
}

// BaselineRestoreError binds the restore command to the malformed Baseline
// that prompted it. Maintain rechecks the digest under the index lock.
type BaselineRestoreError struct {
	BaselineSHA256 string
	Command        string
	cause          error
}

func (err *BaselineRestoreError) Error() string {
	return fmt.Sprintf("volumes_governance_baseline_invalid: %v; %s: %s", err.cause, machinecontract.MaintainActionRestoreFormalAssets, err.Command)
}

func (err *BaselineRestoreError) Unwrap() error { return err.cause }

func assess(root string, cfg *config.Config, set *cognition.Set, preloaded *managedstate.State, precomputedBusinessSourceSHA string, snapshot **managedstate.State) (*Facts, error) {
	if cfg == nil || set == nil || set.LayoutMode != cognition.LayoutVolumesV1 {
		return nil, fmt.Errorf("volumes_governance_input_invalid")
	}
	facts := &Facts{
		AutomationMode: cfg.EffectiveAutomationMode(),
		Version:        Version, Layout: set.LayoutMode, StructureValid: len(set.Errors) == 0,
		CompositeIdentity: set.CompositeIdentity, EnabledDomains: []string{},
		CodeDrift: emptyDrift(), CodeDriftStatus: machinecontract.CodeDriftStatusNotApplicable, RelationFindings: append([]cognition.Finding{}, set.Warnings...),
		Findings: []Finding{}, AffectedDomains: []string{}, NetworkAccessed: false,
		Root: assetFacts(&set.Root, true), Meta: assetFacts(&set.Meta, true),
		Code: absentAsset("aoci.code.txt"), Database: absentAsset("aoci.database.txt"),
		ManagedScope: ManagedScopeFacts{Aligned: true},
	}

	loadedBaseline, exists, digest, err := baseline.LoadWithDigest(root)
	if err != nil {
		// A Baseline that does not parse is most often one a merge left with
		// conflict markers, the moment its way out is needed most: the same
		// restore that repairs a drifted Volume overwrites it.
		paths := []string{facts.Root.Path, facts.Meta.Path}
		for _, scope := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
			if asset := enabledAsset(set, scope); asset != nil {
				paths = append(paths, asset.Descriptor.Path)
			}
		}
		// Never beside a pending receipt: its Recovery comes first, and the
		// restore would overwrite the bytes it resumes from.
		pending, pendingErr := cognitiontxn.Pending(root)
		if command := restoreCommand(root, append(paths, ".aoci/baseline.json")); digest != "" && command != "" && pendingErr == nil && len(pending) == 0 {
			return nil, &BaselineRestoreError{BaselineSHA256: digest, Command: command, cause: err}
		}
		return nil, fmt.Errorf("volumes_governance_baseline_invalid: %w", err)
	}
	facts.BaselineSHA256 = digest
	state := loadedBaseline
	if !exists || state == nil {
		state = baseline.NewBaseline(nil)
		facts.Findings = append(facts.Findings, Finding{Code: "baseline_missing"})
	}

	// Root and Meta are checked here because nothing else did. Their drift was
	// invisible to Guide and Verify while internal/scopechange/plan.go refused
	// every Scope Change over it, so two authorities described the same
	// repository differently and only one of them named a file.
	assessFormalAsset(root, cfg, state, set.Root.Descriptor.Path, "root", facts)
	assessFormalAsset(root, cfg, state, set.Meta.Descriptor.Path, "meta", facts)
	assessRootLocale(cfg, set, facts)

	// The Code drift and the formal asset checks share one Baseline read.
	// The business-source manifest below reuses the resulting managed state.
	var managed *managedstate.State
	reusedPreloaded := false
	if asset := enabledAsset(set, cognition.ScopeCode); asset != nil {
		facts.EnabledDomains = append(facts.EnabledDomains, cognition.ScopeCode)
		facts.Code = assetFacts(asset, true)
		facts.CodeEntryCount = asset.ObjectCount
		if canRebindPreloadedManagedState(preloaded, loadedBaseline) {
			rebound := *preloaded
			rebound.Baseline = loadedBaseline
			managed = &rebound
			reusedPreloaded = true
		} else {
			managed, err = managedstate.LoadFromBaseline(root, cfg, loadedBaseline)
			if err != nil {
				managed = nil
			}
		}
		assessCode(root, cfg, set, state, facts, managed)
		if snapshot != nil {
			*snapshot = managed
		}
	}
	if asset := enabledAsset(set, cognition.ScopeDatabase); asset != nil {
		facts.EnabledDomains = append(facts.EnabledDomains, cognition.ScopeDatabase)
		facts.Database = assetFacts(asset, true)
		facts.DatabaseEntryCount = asset.ObjectCount
		facts.DatabaseCognition = dbcognition.Assess(root, cfg.DatabaseSources, set, state)
		if state.DatabaseCognition != nil {
			facts.DatabaseBindingCount = len(state.DatabaseCognition.Entries)
		}
		assessDatabase(root, cfg, facts)
		switch matched, lineEndingOnly := baselineMatches(root, cfg, state, asset.Descriptor.Path); {
		case matched && lineEndingOnly:
			facts.Findings = append(facts.Findings, Finding{
				Code: "database_volume_line_ending_only", Domain: cognition.ScopeDatabase, Target: asset.Descriptor.Path,
				Cause:            "line_ending_rewrite",
				SafeRepairAction: "restore LF line endings in this Volume, or set \"* text=auto eol=lf\" in .gitattributes and check the file out again",
			})
		case !matched:
			cause, action := volumeUnbaselined(root, asset.Descriptor.Path, state)
			facts.Findings = append(facts.Findings, Finding{
				Code: "database_volume_unbaselined", Domain: cognition.ScopeDatabase, Target: asset.Descriptor.Path,
				Cause: cause, SafeRepairAction: action,
			})
		}
	} else {
		facts.DatabaseCognition = dbcognition.Assess(root, cfg.DatabaseSources, set, state)
		facts.DatabaseEvidence.State = "not_applicable"
		assessDeclaredSourcesWithoutVolume(facts, cfg)
	}

	// A manifest failure used to collapse into one generic blocker no matter what
	// caused it, which was worst for the most common cause: a Managed Scope policy
	// that no longer matches its receipt already reports scope_change_required, and
	// naming it a second time as a business-source failure sent operators to look
	// in a subsystem that was working. The derived report is dropped, and every
	// other cause now carries the exact machine token instead of being erased.
	if reusedPreloaded && precomputedBusinessSourceSHA != "" {
		facts.BusinessSourceSHA256 = precomputedBusinessSourceSHA
	} else {
		var manifest *businesssource.Manifest
		var manifestErr error
		if managed != nil {
			manifest, manifestErr = businesssource.BuildFromState(root, cfg, managed, "")
		} else {
			manifest, manifestErr = businesssource.Build(root, "")
		}
		switch {
		case manifestErr == nil:
			facts.BusinessSourceSHA256 = manifest.AggregateSHA256
		case errors.Is(manifestErr, businesssource.ErrScopeChangeRequired):
		default:
			facts.Findings = append(facts.Findings, Finding{
				Code:  "business_source_manifest_invalid",
				Cause: businessSourceCause(manifestErr),
			})
		}
	}

	facts.Budget = AssessProjectedBudget(cfg, set)
	if len(facts.Budget.Violations) > 0 && facts.Budget.Violations[0].Code == "cognition_budget_policy_invalid" {
		// An invalid budget policy fails closed regardless of Mode (T1-08).
		facts.Findings = append(facts.Findings, Finding{
			Code: "cognition_budget_policy_invalid",
		})
	} else if facts.Budget.Mode == machinecontract.BudgetModeEnforce && len(facts.Budget.Violations) > 0 {
		// The code alone left the operator to guess. Only Entry fields over their
		// C band reach here, and the bands are a project-owned policy, so both
		// levers are named: re-author the named Entries, or raise the band
		// through the governed transaction.
		facts.Findings = append(facts.Findings, Finding{
			Code:             "cognition_budget_exceeded",
			Cause:            budgetExceededCause(facts.Budget),
			SafeRepairAction: budgetExceededRepairAction(facts.Budget),
		})
	}
	facts.Findings = append(facts.Findings, AssessStructuralFRASFindings(cfg, set)...)

	// The one pending-receipt detection every consumer shares; see
	// cognitiontxn.Pending. Each receipt is its own finding so the Guide can
	// name the file and the closure that fits its kind.
	pending, pendingErr := cognitiontxn.Pending(root)
	if pendingErr != nil {
		facts.Findings = append(facts.Findings, Finding{Code: "pending_transaction_state_invalid"})
	} else {
		facts.PendingTransactions = len(pending)
		facts.RecoveryPending = len(pending) > 0
		for _, receipt := range pending {
			facts.PendingTransactionFiles = append(facts.PendingTransactionFiles, receipt.Filename)
			facts.Findings = append(facts.Findings, Finding{Code: "recovery_pending", Target: receipt.Filename, Cause: receipt.Operation})
		}
	}
	assessPendingAtomicExchanges(root, set, facts)

	for _, finding := range facts.RelationFindings {
		facts.Findings = append(facts.Findings, Finding{Code: finding.Code, Domain: finding.AssetID})
	}
	finalize(facts)
	return facts, nil
}

// GuardedAtomicWritePaths returns the deduplicated repository-relative paths
// whose AtomicWriteCAS exchange files (.aoci-cas.intent and .aoci-cas.swap)
// guard cognition delivery, governance alignment, and receiptless settlement.
func GuardedAtomicWritePaths(set *cognition.Set) []string {
	paths := []string{}
	seen := map[string]bool{}
	add := func(rel string) {
		if rel == "" || seen[rel] {
			return
		}
		seen[rel] = true
		paths = append(paths, rel)
	}
	if set != nil {
		add(set.Root.Descriptor.Path)
		add(set.Meta.Descriptor.Path)
		if set.LayoutMode == cognition.LayoutVolumesV1 {
			for _, id := range set.DeclaredOrder {
				if asset := set.Volumes[id]; asset != nil {
					add(asset.Descriptor.Path)
				}
			}
		}
	}
	add(".aoci/baseline.json")
	return paths
}

// HasOnlyReceiptlessAtomicWritePending reports that recovery_pending is caused
// solely by unsettled .aoci-cas.{intent,swap} exchange files beside guarded
// assets with no pending transaction receipt under .aoci/transactions.
func (facts *Facts) HasOnlyReceiptlessAtomicWritePending() bool {
	if facts == nil || !facts.RecoveryPending || facts.PendingTransactions > 0 || len(facts.PendingTransactionFiles) > 0 {
		return false
	}
	found := false
	for _, finding := range facts.Findings {
		if finding.Code != "recovery_pending" {
			continue
		}
		if finding.Cause != "pending_atomic_write" {
			return false
		}
		found = true
	}
	return found
}

// HasOnlySettleableReceiptlessAtomicWritePending reports that
// HasOnlyReceiptlessAtomicWritePending holds and every pending guarded asset
// can be settled by ordinary Maintain without modifying any asset's bytes.
func (facts *Facts) HasOnlySettleableReceiptlessAtomicWritePending() bool {
	return facts.HasOnlyReceiptlessAtomicWritePending() && facts.receiptlessAtomicWriteAllSettleable
}

// IsReceiptlessAtomicWriteTargetSettleable reports whether a specific
// pending_atomic_write finding target (e.g. "aoci.code.txt.aoci-cas.intent")
// can be settled by ordinary Maintain without modifying its asset's bytes.
func (facts *Facts) IsReceiptlessAtomicWriteTargetSettleable(target string) bool {
	if facts == nil || !facts.HasOnlyReceiptlessAtomicWritePending() {
		return false
	}
	return facts.receiptlessAtomicWriteSettleableTargets[target]
}

// IsReceiptlessAtomicWriteTargetOversize reports whether a specific
// pending_atomic_write finding target itself exceeded the automatic-settlement
// size limit (distinct from both unprovable and normal-sized companions).
func (facts *Facts) IsReceiptlessAtomicWriteTargetOversize(target string) bool {
	if facts == nil || !facts.HasOnlyReceiptlessAtomicWritePending() {
		return false
	}
	return facts.receiptlessAtomicWriteOversizeTargets[target]
}

// IsReceiptlessAtomicWriteTargetOversizeCompanion reports whether a specific
// pending_atomic_write finding target is a normal-sized exchange file paired
// with an oversize sibling on the same guarded asset.
func (facts *Facts) IsReceiptlessAtomicWriteTargetOversizeCompanion(target string) bool {
	if facts == nil || !facts.HasOnlyReceiptlessAtomicWritePending() {
		return false
	}
	return facts.receiptlessAtomicWriteOversizeCompanions[target]
}

// HasOversizeReceiptlessAtomicWritePending reports that at least one pending
// receiptless exchange target exceeded the automatic-settlement size limit.
func (facts *Facts) HasOversizeReceiptlessAtomicWritePending() bool {
	return facts != nil && facts.HasOnlyReceiptlessAtomicWritePending() && len(facts.receiptlessAtomicWriteOversizeTargets) > 0
}

// assessPendingAtomicExchanges mirrors transaction_guard.go on the read-only
// governance surfaces (verify, status, Maintain, Guide): a cut AtomicWriteCAS
// exchange (.aoci-cas.intent, .aoci-cas.swap, .aoci-cas.swap.capture, or
// .aoci-cas.swap.exchange-backup beside any formal asset or .aoci/baseline.json)
// must surface as recovery_pending even when no receipt remains under
// .aoci/transactions, without writing anything on read-only paths.
func assessPendingAtomicExchanges(root string, set *cognition.Set, facts *Facts) {
	anyPending := false
	allSettleable := true
	settleableTargets := map[string]bool{}
	oversizeTargets := map[string]bool{}
	oversizeCompanions := map[string]bool{}
	for _, rel := range GuardedAtomicWritePaths(set) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		relTargets := make([]string, 0, 4)
		for _, suffix := range afs.AtomicCASExchangeSuffixes() {
			if _, statErr := os.Lstat(full + suffix); statErr == nil {
				target := rel + suffix
				relTargets = append(relTargets, target)
				facts.RecoveryPending = true
				facts.Findings = append(facts.Findings, Finding{
					Code:   "recovery_pending",
					Target: target,
					Cause:  "pending_atomic_write",
				})
			} else if !os.IsNotExist(statErr) {
				allSettleable = false
				facts.Findings = append(facts.Findings, Finding{Code: "pending_transaction_state_invalid"})
			}
		}
		if len(relTargets) > 0 {
			anyPending = true
			reason, _, oversizeSuffixes := afs.InspectAtomicWriteCASDetailWithoutContentChange(full)
			switch reason {
			case afs.AtomicCASSettleOK:
				for _, target := range relTargets {
					settleableTargets[target] = true
				}
			case afs.AtomicCASSettleOversize:
				allSettleable = false
				perAssetOversize := map[string]bool{}
				for _, suffix := range oversizeSuffixes {
					target := rel + suffix
					oversizeTargets[target] = true
					perAssetOversize[target] = true
				}
				for _, target := range relTargets {
					if !perAssetOversize[target] {
						oversizeCompanions[target] = true
					}
				}
			default:
				allSettleable = false
			}
		}
	}
	facts.receiptlessAtomicWriteAllSettleable = anyPending && allSettleable
	if len(settleableTargets) > 0 {
		facts.receiptlessAtomicWriteSettleableTargets = settleableTargets
	}
	if len(oversizeTargets) > 0 {
		facts.receiptlessAtomicWriteOversizeTargets = oversizeTargets
	}
	if len(oversizeCompanions) > 0 {
		facts.receiptlessAtomicWriteOversizeCompanions = oversizeCompanions
	}
}

// assessRootLocale reports a Root whose #Locale line disagrees with the
// configured project Locale. The authoring contract, the Guide, and every
// Host read the configured Locale while readers of the formal bytes see the
// Root's, so the two must name one language. The switch transaction keeps
// them together; a hand edit of either file is what produces this finding,
// and the one safe repair is the same transaction, run with the configured
// Locale (Root follows configuration) or the Root's (configuration follows
// Root).
func assessRootLocale(cfg *config.Config, set *cognition.Set, facts *Facts) {
	if len(set.Root.Raw) == 0 || strings.TrimSpace(cfg.Locale) == "" {
		return
	}
	rootLocale, explicit, err := index.DetectLocale(string(set.Root.Raw))
	if err != nil || !explicit || rootLocale == cfg.Locale {
		return
	}
	facts.Findings = append(facts.Findings, Finding{
		Code:             "root_locale_mismatch",
		Target:           set.Root.Descriptor.Path,
		Cause:            "config_locale_differs_from_root_locale",
		SafeRepairAction: "aoci config set locale " + cfg.Locale + " (Root follows configuration) or aoci config set locale " + rootLocale + " (configuration follows Root): one transaction over Root, configuration, and Baseline",
	})
}

func enabledAsset(set *cognition.Set, id string) *cognition.Asset {
	asset := set.Volumes[id]
	if asset == nil || asset.Descriptor.State == machinecontract.CognitionVolumeDisabled {
		return nil
	}
	return asset
}

func assetFacts(asset *cognition.Asset, applicable bool) AssetState {
	if asset == nil {
		return AssetState{AssetState: cognition.AssetAbsent, Applicable: applicable}
	}
	return AssetState{Enabled: true, Applicable: applicable, DomainState: "enabled", AssetState: asset.State,
		Path: asset.Descriptor.Path, SHA256: asset.SHA256, ObjectCount: asset.ObjectCount}
}

func absentAsset(path string) AssetState {
	return AssetState{Enabled: false, Applicable: false, DomainState: "not_applicable", AssetState: cognition.AssetAbsent, Path: path}
}

func emptyDrift() Drift {
	return Drift{Missing: []string{}, Orphan: []string{}, Stale: []string{}, Unbaselined: []string{},
		LineEndingOnly: []string{}, ObservedNew: []string{}, ObservedChanged: []string{}, ObservedRemoved: []string{},
		Skipped: []string{}, CurationExcluded: []string{}}
}

func assessCode(root string, cfg *config.Config, set *cognition.Set, baselineState *baseline.Baseline, facts *Facts, managed *managedstate.State) {
	asset := set.Volumes[cognition.ScopeCode]
	ownershipConflicts := map[string]cognition.OwnershipConflict{}
	ownershipOrphans := []string{}
	for _, conflict := range cognition.OwnershipConflicts(set) {
		if conflict.ActualOwner != cognition.OwnerCode {
			continue
		}
		ownershipConflicts[conflict.Path] = conflict
		ownershipOrphans = append(ownershipOrphans, conflict.Path)
		facts.Findings = append(facts.Findings, Finding{
			Code: "code_orphan", Domain: cognition.ScopeCode, Target: conflict.Path,
			Cause: "volume_ownership_conflict", ExpectedOwner: conflict.ExpectedOwner,
			ActualOwner: conflict.ActualOwner, AffectedPath: conflict.Path,
			SafeRepairAction: "aoci_remove_entry path=" + conflict.ObjectRef,
		})
	}
	ownershipOrphans = sortedUnique(ownershipOrphans)
	facts.CodeDrift.Orphan = ownershipOrphans
	if managed == nil {
		facts.ManagedScope.Aligned = false
		facts.CodeDriftStatus = machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker
		facts.CodeDriftStatusReason = machinecontract.CodeDriftReasonManagedScopeInvalid
		facts.Findings = append(facts.Findings, Finding{Code: "managed_scope_invalid", Domain: cognition.ScopeCode})
		return
	}
	facts.ManagedScope = ManagedScopeFacts{Aligned: !managed.ScopeChangeRequired,
		ScopeChangeRequired: managed.ScopeChangeRequired, PolicyIdentity: managed.DesiredPolicyIdentity,
		ActivePolicyIdentity: managed.ActivePolicyIdentity, PolicyDiff: managed.PolicyDiff}
	if managed.Evaluation != nil {
		facts.ManagedScope.IndexCount = managed.Evaluation.IndexCount
		facts.ManagedScope.ObserveCount = managed.Evaluation.ObserveCount
		facts.ManagedScope.ExcludeCount = managed.Evaluation.ExcludeCount
		for _, item := range managed.Evaluation.Index {
			if _, formal := cognition.FormalAssetOwner(item.Path); !formal && cognition.ExpectedOwner(item.Path) == cognition.OwnerCode {
				facts.CodeSourceCount++
			}
		}
	}
	if managed.ScopeChangeRequired {
		// Before the first Baseline there is no active identity to compare;
		// omit code_drift_status and reason so pre-Baseline JSON stays unchanged.
		if managed.Baseline != nil {
			facts.CodeDriftStatus = machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker
			facts.CodeDriftStatusReason = machinecontract.CodeDriftReasonScopeChangeRequired
		} else {
			facts.CodeDriftStatus = ""
			facts.CodeDriftStatusReason = ""
		}
		cause := ""
		if managed.PolicyDiff != nil {
			cause = managed.PolicyDiff.Summary
		}
		facts.Findings = append(facts.Findings, Finding{Code: "scope_change_required", Domain: cognition.ScopeCode, Cause: cause})
		// A Scope Change guards the bytes of every formal asset, so a Volume
		// that left its Baseline record is still named here: activation would
		// refuse over it, and the restore comes first.
		appendCodeVolumeBaselineFinding(root, cfg, baselineState, asset.Descriptor.Path, facts)
		return
	}
	// Formal assets leave both the snapshot and the Baseline here, through the
	// projection Scope status and the Scope Change Plan use, so a Volume's own
	// Baseline record can never read as removed Observe evidence (#158).
	drift, detected, held, err := assessCodeDrift(root, cfg, asset.Document, managed)
	if err != nil {
		facts.CodeDriftStatus = machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker
		facts.CodeDriftStatusReason = machinecontract.CodeDriftReasonUnavailable
		facts.Findings = append(facts.Findings, Finding{Code: "code_drift_unavailable", Domain: cognition.ScopeCode})
		return
	}
	projectedSnapshot, _ := cognition.BusinessScope(managed.Snapshot, managed.Baseline)
	orphans := sortedUnique(append(append([]string{}, drift.Orphan...), ownershipOrphans...))
	drift.Orphan = orphans
	facts.CodeDrift = drift
	facts.CodeDriftStatus = machinecontract.CodeDriftStatusEvaluated
	facts.CodeDriftStatusReason = ""
	if managed.Evaluation == nil {
		facts.CodeSourceCount = len(projectedSnapshot)
	}
	if cfg.EffectiveManagedScope().ObserveChangePolicy == machinecontract.ObserveChangeReviewRequired {
		facts.ManagedScope.ObservedPendingReview = len(detected.ObservedNew) + len(detected.ObservedChanged) + len(detected.ObservedRemoved)
		facts.ObservedEvidence = observedEvidence(drift, projectedSnapshot)
		facts.ObservedReviewDigest = ObservedReviewDigest(facts.ObservedEvidence)
	}
	for _, item := range []struct {
		code string
		set  []string
	}{{"code_missing", facts.CodeDrift.Missing}, {"code_stale", facts.CodeDrift.Stale}, {"code_unbaselined", facts.CodeDrift.Unbaselined}} {
		for _, target := range item.set {
			facts.Findings = append(facts.Findings, Finding{Code: item.code, Domain: cognition.ScopeCode, Target: target})
		}
	}
	for _, item := range held.skipped {
		cause := item.Reason
		if strings.HasPrefix(cause, curation.ProfileReasonUnreadablePrefix) {
			// The profile's reason embeds the OS error with its absolute path;
			// the finding names the kind and the operator looks at the file.
			cause = "unreadable"
		}
		facts.Findings = append(facts.Findings, Finding{Code: FindingCodeSkipped, Domain: cognition.ScopeCode, Target: item.Path, Cause: cause})
	}
	for _, item := range held.excluded {
		facts.Findings = append(facts.Findings, Finding{Code: FindingCodeCurationExcluded, Domain: cognition.ScopeCode, Target: item.Path, Cause: item.Source})
	}
	for _, target := range orphans {
		if _, ownershipConflict := ownershipConflicts[target]; ownershipConflict {
			continue
		}
		facts.Findings = append(facts.Findings, Finding{Code: "code_orphan", Domain: cognition.ScopeCode, Target: target})
	}
	if facts.ManagedScope.ObservedPendingReview > 0 {
		facts.Findings = append(facts.Findings, Finding{Code: "observed_pending", Domain: cognition.ScopeCode})
	}
	appendCodeVolumeBaselineFinding(root, cfg, baselineState, asset.Descriptor.Path, facts)
}

// appendCodeVolumeBaselineFinding compares the Code Volume's bytes with its
// Baseline record and names the difference.
func appendCodeVolumeBaselineFinding(root string, cfg *config.Config, baselineState *baseline.Baseline, rel string, facts *Facts) {
	switch matched, lineEndingOnly := baselineMatches(root, cfg, baselineState, rel); {
	case matched && lineEndingOnly:
		// Equivalent under the team's own tolerance, so it neither blocks nor
		// creates authoring debt. It is still reported, because the raw bytes did
		// move and a Scope Change will refuse until they are restored.
		facts.Findings = append(facts.Findings, Finding{
			Code: "code_volume_line_ending_only", Domain: cognition.ScopeCode, Target: rel,
			Cause:            "line_ending_rewrite",
			SafeRepairAction: "restore LF line endings in this Volume, or set \"* text=auto eol=lf\" in .gitattributes and check the file out again",
		})
	case !matched:
		cause, action := volumeUnbaselined(root, rel, baselineState)
		facts.Findings = append(facts.Findings, Finding{
			Code: "code_volume_unbaselined", Domain: cognition.ScopeCode, Target: rel,
			Cause: cause, SafeRepairAction: action,
		})
	}
}

// businessSourceCause keeps the stable machine token a manifest failure already
// carries, and nothing after it.
//
// Every error the builder returns starts with a business_source_* token and may
// append a path or a wrapped error. The token is what tells an operator which
// subsystem to look at; the remainder can name a repository path, so it stays
// out of a governance fact.
func businessSourceCause(err error) string {
	if err == nil {
		return ""
	}
	token := err.Error()
	if separator := strings.IndexAny(token, ": "); separator > 0 {
		token = token[:separator]
	}
	if !strings.HasPrefix(token, "business_source_") {
		return "business_source_unavailable"
	}
	return token
}

// assessFormalAsset reports Root and Meta drift with the same vocabulary the
// Code and Database Volumes use, so one repository cannot be aligned according
// to Guide and drifted according to Scope.
func assessFormalAsset(
	root string,
	cfg *config.Config,
	state *baseline.Baseline,
	rel string,
	kind string,
	facts *Facts,
) {
	if strings.TrimSpace(rel) == "" || state == nil {
		return
	}
	// Only a record that exists and no longer matches is reported. That is the
	// exact condition internal/scopechange/plan.go refuses a Scope Change over,
	// and matching it is the whole point: a repository must not be aligned
	// according to Guide and drifted according to Scope. An absent binding is
	// skipped there too, and several legal layouts never bind Root or Meta.
	if _, recorded := state.Files[rel]; !recorded {
		return
	}
	// Both outcomes are informational. The defect being fixed is invisibility,
	// not insufficient blocking: internal/scopechange/plan.go refuses a Scope
	// Change over this drift while Verify and Guide said nothing, so one
	// repository had two authorities and only one of them named a file. Guide now
	// names it too. Turning it into a stop instead would invent a new hard state
	// in flows that legitimately reach it, and no domain is attributed because
	// Root and Meta belong to none.
	switch matched, lineEndingOnly := baselineMatches(root, cfg, state, rel); {
	case matched && lineEndingOnly:
		facts.Findings = append(facts.Findings, Finding{
			Code: kind + "_volume_line_ending_only", Target: rel,
			Cause:            "line_ending_rewrite",
			SafeRepairAction: "restore LF line endings in this Volume, or set \"* text=auto eol=lf\" in .gitattributes and check the file out again",
		})
	case !matched:
		// Root and Meta carry no Entry bound to a source, so restoring the one
		// file is the repair; restoring .aoci/baseline.json with it would drop
		// the bindings of every Entry written since that commit. A Scope Change
		// refuses this drift except for the one Root state an older Database
		// Bootstrap left: its Database descriptor beside a Database Volume that
		// still matches its record. Restoring that Root would undeclare the
		// Database Volume, so only the Root names the Scope Change, and only
		// for that state.
		action := "this Volume's bytes changed after the Baseline was established; restore them"
		if kind == "root" {
			action += ", unless the only change is the Database descriptor an older Database Bootstrap added while the Database Volume still matches its record, which the governed Scope Change flow reconciles instead"
		}
		facts.Findings = append(facts.Findings, Finding{
			Code: kind + "_volume_baseline_drift", Target: rel,
			SafeRepairAction: action,
		})
	}
}

// volumeUnbaselinedRepairAction names why the Volume is not in the Baseline, so
// the operator never has to read source to find out.
//
// The two causes need opposite fixes and nothing else distinguishes them: a
// Volume absent from the Baseline was hidden from Git when the Baseline was
// built, while a Volume present but mismatched has had its bytes rewritten.
//
// A mismatched object Volume is restored together with the Root, every other
// Volume, and .aoci/baseline.json from one commit, never alone. The Baseline
// records every formal asset and the sources their Entries bind, so they only
// vouch for each other as one set: after a merge, restoring a Code Volume
// alone matched its own record while the Baseline still bound the other
// branch's sources, so an Entry that branch had re-authored reverted to older
// text and Maintain reported it aligned; restoring the Volume and the Baseline
// alone left another Volume, changed after that commit, mismatched in turn.
// Restored as one set, every source or table that commit's Entries do not
// describe comes back from Maintain. The configuration stays as merged: when
// it moved after that commit, or Observe evidence changed since, Maintain
// first names the Scope Change, Locale switch, or Observe review the restored
// Baseline needs.
func volumeUnbaselinedRepairAction(root, rel string, state *baseline.Baseline) string {
	_, action := volumeUnbaselined(root, rel, state)
	return action
}

// CauseVolumeChangedAfterBaseline is the cause of a *_volume_unbaselined
// finding whose Volume the Baseline records with other bytes: the one case
// the restore-from-one-commit repair applies to.
const CauseVolumeChangedAfterBaseline = "changed_after_baseline"

// volumeUnbaselined answers the cause token and the repair sentence together,
// so the two can never name different causes.
func volumeUnbaselined(root, rel string, state *baseline.Baseline) (string, string) {
	if state != nil {
		if _, recorded := state.Files[rel]; recorded {
			return CauseVolumeChangedAfterBaseline, "this Volume's bytes changed after the Baseline was established, for example by a merge; restore the Root, every Volume, and .aoci/baseline.json together from one commit, then run aoci_maintain: after any Scope Change, Locale switch, or Observe review it names first, it returns every source or table that commit's Entries do not describe; a conflicted .aoci/database-baseline.json is resolved separately, to either side's whole file, and the snapshot and accept Maintain names next rebind it to the database as it is now"
		}
	}
	if ignored, _ := afs.PathIgnoredByGit(root, rel); ignored {
		return "hidden_from_git", "this Volume is hidden from Git, so scan never recorded it; remove the ignore rule covering it and run scan again"
	}
	return "no_baseline_record", "this Volume has no Baseline record; run scan on a repository where the Volume is visible to Git"
}

// RestoreSet lists what the restore-from-one-commit repair restores together
// when a recorded object Volume no longer matches its Baseline record: the
// Root, the Meta, every enabled object Volume, and the Baseline. It is empty
// when no finding calls for that repair.
func (facts *Facts) RestoreSet() []string {
	if facts == nil {
		return nil
	}
	needed := false
	for _, finding := range facts.Findings {
		if strings.HasSuffix(finding.Code, "_volume_unbaselined") && finding.Cause == CauseVolumeChangedAfterBaseline {
			needed = true
		}
	}
	if !needed {
		return nil
	}
	paths := []string{}
	for index, asset := range []AssetState{facts.Root, facts.Meta, facts.Code, facts.Database} {
		// A domain the Root does not enable has a registered path and no file.
		if index >= 2 && !asset.Enabled {
			continue
		}
		if asset.Path != "" && !slices.Contains(paths, asset.Path) {
			paths = append(paths, asset.Path)
		}
	}
	return append(paths, ".aoci/baseline.json")
}

// RestoreCommand spells the restore as one git command bound to the
// repository root, so it reaches that repository from any directory:
// `git -C <root> checkout {commit} -- <RestoreSet>`. It is empty when nothing
// calls for the restore or a path cannot be quoted for the Host's shell.
func (facts *Facts) RestoreCommand(root string) string {
	return restoreCommand(root, facts.RestoreSet())
}

func restoreCommand(root string, paths []string) string {
	if len(paths) == 0 || root == "" {
		return ""
	}
	command := "git -C"
	for index, argument := range append([]string{root}, paths...) {
		quoted, ok := quoteShellArgument(argument)
		if !ok {
			return ""
		}
		if index == 1 {
			command += " " + machinecontract.RemediationGitRestoreFormalAssets
		}
		command += " " + quoted
	}
	return command
}

// quoteShellArgument quotes one argument for the Host's shell: double quotes
// on Windows (compatible with both cmd.exe and PowerShell while rejecting any
// metacharacter that either shell interprets inside double quotes), POSIX
// single quotes elsewhere.
func quoteShellArgument(argument string) (string, bool) {
	if strings.ContainsAny(argument, "\x00\r\n") {
		return "", false
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(argument, "\"`$%!") {
			return "", false
		}
		return `"` + argument + `"`, true
	}
	return "'" + strings.ReplaceAll(argument, "'", `'"'"'`) + "'", true
}

func assessDatabase(root string, cfg *config.Config, facts *Facts) {
	assessment := facts.DatabaseCognition
	facts.DatabaseEvidence.Configured = len(cfg.DatabaseSources)
	if len(cfg.DatabaseSources) == 0 {
		facts.DatabaseEvidence.State = ResultEvidenceRequired
		facts.Findings = append(facts.Findings, Finding{Code: "database_evidence_required", Domain: cognition.ScopeDatabase})
		return
	}
	// Only declarations AOCI cannot collect from, and no Database Entry to
	// keep current: there is no Evidence to accept, so none is owed.
	collectable := false
	for _, source := range cfg.DatabaseSources {
		if source.Enabled && dbevidence.EngineCollectable(source.Engine) {
			collectable = true
		}
	}
	if !collectable && assessment.CognitionEntryCount == 0 {
		facts.DatabaseEvidence.State = "not_applicable"
		for _, source := range assessment.Sources {
			if source.State == machinecontract.DatabaseCognitionEngineNotImplemented {
				facts.Findings = append(facts.Findings, Finding{Code: FindingCodeDatabaseEngineNotImplemented, Domain: cognition.ScopeDatabase, Target: source.SourceID})
			}
		}
		return
	}
	evidenceBaseline, baselineExists, baselineErr := dbevidence.LoadBaseline(root)
	if baselineErr != nil {
		facts.DatabaseEvidence.State = "invalid"
		facts.Findings = append(facts.Findings, Finding{Code: "database_evidence_invalid", Domain: cognition.ScopeDatabase})
	} else if !baselineExists {
		facts.DatabaseEvidence.State = ResultEvidenceRequired
		appendDatabaseSourceFindings(facts, cfg.DatabaseSources, "database_evidence_baseline_required")
	} else {
		accepted := map[string]string{}
		for _, source := range evidenceBaseline.Sources {
			accepted[source.SourceID] = source.SourceSnapshotSHA256
		}
		current := true
		for _, source := range cfg.DatabaseSources {
			if !source.Enabled || !dbevidence.EngineCollectable(source.Engine) {
				continue
			}
			manifest, snapshot, exists, err := dbevidence.LoadSnapshot(root, source.SourceID)
			// A snapshot taken under another selection is not current Evidence,
			// as dbcognition judges it; the subfield said current while the
			// verdict did not (audit G2-08).
			if err != nil || !exists || accepted[source.SourceID] != snapshot.SourceSnapshotSHA256 ||
				!dbevidence.SourceConfigMatchesManifest(source, manifest) {
				current = false
				facts.Findings = append(facts.Findings, Finding{Code: "database_evidence_baseline_stale", Domain: cognition.ScopeDatabase, Target: source.SourceID})
				continue
			}
			facts.DatabaseEvidence.Accepted++
		}
		facts.DatabaseEvidence.BaselineCurrent = current
		if current {
			facts.DatabaseEvidence.State = machinecontract.DatabaseCognitionCurrent
		} else {
			facts.DatabaseEvidence.State = ResultEvidenceRequired
		}
	}
	for _, source := range assessment.Sources {
		switch source.State {
		case machinecontract.DatabaseCognitionCurrent, machinecontract.DatabaseCognitionSourceDisabled:
			// Any formal Entry under a disabled source is reported below.
		case machinecontract.DatabaseCognitionEngineNotImplemented:
			facts.Findings = append(facts.Findings, Finding{Code: FindingCodeDatabaseEngineNotImplemented, Domain: cognition.ScopeDatabase, Target: source.SourceID})
		default:
			facts.Findings = append(facts.Findings, Finding{Code: source.State, Domain: cognition.ScopeDatabase, Target: source.SourceID})
		}
	}
	for _, item := range assessment.Items {
		if item.State != machinecontract.DatabaseCognitionCurrent {
			facts.Findings = append(facts.Findings, Finding{Code: "database_" + item.State, Domain: cognition.ScopeDatabase, Target: item.ObjectRef})
		}
	}
}

// assessDeclaredSourcesWithoutVolume makes an enabled, collectable source
// count before its Database Volume exists. Until 0.2.0 the absent-Volume
// branch assessed no sources at all, so a repository could declare a source,
// never snapshot it, and stay aligned: the 2026-11-01 walk-through declared a
// SQLite file and verify, check, Maintain, and Guide all said aligned while
// database cognition status alone said snapshot_or_repair_evidence. The
// contract routes an absent Volume to snapshot_or_repair_evidence without
// accepted Evidence and to bootstrap_database_cognition with it; finalize
// admits bootstrap after Code governance permits it. A disabled source
// governs nothing here, and a declaration whose
// engine has no collector stays informational, as in the present-Volume path.
func assessDeclaredSourcesWithoutVolume(facts *Facts, cfg *config.Config) {
	assessment := facts.DatabaseCognition
	facts.DatabaseEvidence.Configured = len(cfg.DatabaseSources)
	if assessment.CognitionCurrent {
		return
	}
	facts.DatabaseEvidence.State = ResultEvidenceRequired
	for _, source := range assessment.Sources {
		switch source.State {
		case machinecontract.DatabaseCognitionCurrent:
			facts.DatabaseEvidence.Accepted++
		case machinecontract.DatabaseCognitionSourceDisabled:
		case machinecontract.DatabaseCognitionEngineNotImplemented:
			facts.Findings = append(facts.Findings, Finding{Code: FindingCodeDatabaseEngineNotImplemented, Domain: cognition.ScopeDatabase, Target: source.SourceID})
		default:
			facts.Findings = append(facts.Findings, Finding{Code: source.State, Domain: cognition.ScopeDatabase, Target: source.SourceID, Cause: source.ErrorCode})
		}
	}
	if assessment.NextAction == machinecontract.DatabaseCognitionActionBootstrapVolume {
		// Every collectable source is accepted and current; what is owed is
		// the Volume, not Evidence. The subfield said evidence_required with
		// accepted_sources=1 beside it, which the 2026-11-30 host build read
		// as the accept not having taken (the verdict above is unchanged).
		facts.DatabaseEvidence.State = machinecontract.DatabaseCognitionCurrent
		facts.DatabaseEvidence.BaselineCurrent = true
		facts.Findings = append(facts.Findings, Finding{Code: "database_evidence_bootstrap_required", Domain: cognition.ScopeDatabase})
	}
}

func appendDatabaseSourceFindings(facts *Facts, sources []dbevidence.SourceConfig, code string) {
	added := false
	for _, source := range sources {
		if !source.Enabled || !dbevidence.EngineCollectable(source.Engine) {
			continue
		}
		facts.Findings = append(facts.Findings, Finding{Code: code, Domain: cognition.ScopeDatabase, Target: source.SourceID})
		added = true
	}
	if !added {
		facts.Findings = append(facts.Findings, Finding{Code: code, Domain: cognition.ScopeDatabase})
	}
}

// budgetExceededCause states how many Entry fields exceed their band, with the
// Whole-Index numbers beside them, so an operator does not have to re-derive
// them from a separate command to know what refused them.
func budgetExceededCause(budget BudgetFacts) string {
	return fmt.Sprintf("entry_field_budget_exceeded=%d;whole_index_tokens=%d;max_tokens=%d",
		len(budget.Violations), budget.WholeIndexTokens, budget.MaxTokens)
}

// budgetExceededRepairAction hands back both levers in the order a repository
// should consider them. Raising a band is a governed change, so the sequence
// names the Scope Change it actually requires rather than only the edit command.
func budgetExceededRepairAction(budget BudgetFacts) string {
	return "re-author the named Entries within their C band (or switch to observe, compress oversized Entries with cognition_optimization, and re-enable enforce), " +
		"or raise the band: save what aoci scope budget show prints, with that band's limit raised, as .aoci/budget-policy.json, " +
		"run aoci scope budget set --policy-file .aoci/budget-policy.json, " +
		"then activate it through the same governed Scope Change sequence"
}

// AssessStructuralFRASFindings reports structural FRAS v2 field-length
// violations against the repository's current effective policy.
//
// Loading (cognition.Load) guards only fixed readability ceilings so existing
// indices remain loadable across policy transitions. Governance enforces the
// active policy's structural limits here:
//   - Under cognition-budget-policy/v1 (both enforce and observe, preserving
//     v0.2.0 semantics): F <= 160 runes, R <= 360 runes, and S <= LimitForC(Meta).
//   - Under cognition-budget-policy/v2: F/R/S rune and UTF-8 byte limits are
//     already evaluated by AssessProjectedBudget, so this check emits nothing
//     and never double-counts.
func AssessStructuralFRASFindings(cfg *config.Config, set *cognition.Set) []Finding {
	if cfg == nil || set == nil {
		return nil
	}
	policy, err := cognitionbudget.Normalize(cfg.EffectiveCognitionBudget())
	if err != nil || policy.IsV2() {
		return nil
	}
	limits := machinecontract.ObjectFRASV2Limits()
	quota := index.ExtractSQuotaThresholds(string(set.Meta.Raw))
	findings := []Finding{}
	for _, id := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
		asset := enabledAsset(set, id)
		if asset == nil {
			continue
		}
		for _, object := range asset.Objects {
			entry := object.Entry
			if entry == nil {
				continue
			}
			if actual := utf8.RuneCountInString(entry.F); actual > limits.FMaxRunes {
				findings = append(findings, Finding{
					Code:             machinecontract.FindingCodeFRASFTooLong,
					Domain:           id,
					Target:           object.CanonicalRef,
					Cause:            fmt.Sprintf("rune_count=%d;max_runes=%d", actual, limits.FMaxRunes),
					SafeRepairAction: "re-author the Entry within the Volumes v1 F limit via aoci_maintain and aoci_update_entry",
				})
			}
			if actual := utf8.RuneCountInString(entry.R); actual > limits.RMaxRunes {
				findings = append(findings, Finding{
					Code:             machinecontract.FindingCodeFRASRTooLong,
					Domain:           id,
					Target:           object.CanonicalRef,
					Cause:            fmt.Sprintf("rune_count=%d;max_runes=%d", actual, limits.RMaxRunes),
					SafeRepairAction: "re-author the Entry within the Volumes v1 R limit via aoci_maintain and aoci_update_entry",
				})
			}
			if importance := structuralEntryImportance(entry); importance > 0 {
				maxS, _ := quota.LimitForC(importance)
				if actual := utf8.RuneCountInString(entry.S); actual > maxS {
					findings = append(findings, Finding{
						Code:             machinecontract.FindingCodeFRASSTooLong,
						Domain:           id,
						Target:           object.CanonicalRef,
						Cause:            fmt.Sprintf("c=%d;rune_count=%d;max_runes=%d", importance, actual, maxS),
						SafeRepairAction: "re-author the Entry within the Volumes v1 S quota via aoci_maintain and aoci_update_entry",
					})
				}
			}
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Domain != findings[j].Domain {
			return findings[i].Domain < findings[j].Domain
		}
		if findings[i].Target != findings[j].Target {
			return findings[i].Target < findings[j].Target
		}
		return findings[i].Code < findings[j].Code
	})
	return findings
}

func structuralEntryImportance(entry *index.Entry) int {
	if entry == nil {
		return 0
	}
	if value := entry.TagsParsed["C"]; len(value) == 1 && value[0] >= '1' && value[0] <= '9' {
		return int(value[0] - '0')
	}
	return 0
}

// AssessProjectedBudget applies the same deterministic Volume budget facts to
// an in-memory projected CognitionSet before any formal write.
func AssessProjectedBudget(cfg *config.Config, set *cognition.Set) BudgetFacts {
	policy, err := cognitionbudget.Normalize(cfg.EffectiveCognitionBudget())
	if err != nil {
		return BudgetFacts{Status: machinecontract.BudgetStatusExceeded,
			Violations: []cognitionbudget.Violation{{Code: "cognition_budget_policy_invalid"}},
			SCoverage:  []cognitionbudget.SCoverageBand{}}
	}
	bytes := len(set.Root.Raw) + len(set.Meta.Raw)
	violations := []cognitionbudget.Violation{}
	coverage := cognitionbudget.NewSCoverageTallyForPolicy(policy)
	// The Meta rune quota floors the S token limit for the projected set.
	quota := index.ExtractSQuotaThresholds(string(set.Meta.Raw))
	for _, id := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
		asset := enabledAsset(set, id)
		if asset == nil {
			continue
		}
		bytes += len(asset.Raw)
		for _, object := range asset.Objects {
			for _, violation := range cognitionbudget.ValidateEntryWithSQuota(object.CanonicalLine, policy, quota) {
				violation.Path = object.CanonicalRef
				violations = append(violations, violation)
			}
			if id == cognition.ScopeCode {
				coverage.Add(object.Entry)
			}
		}
	}
	// The Whole-Index size names the status only; it is never a violation.
	tokens := bytes / 3
	status := machinecontract.BudgetStatusHealthy
	switch {
	case tokens > policy.WholeIndex.MaxTokens:
		status = machinecontract.BudgetStatusExceeded
	case tokens >= policy.WholeIndex.WarningTokens:
		status = machinecontract.BudgetStatusWarning
	case tokens > policy.WholeIndex.TargetTokens:
		status = machinecontract.BudgetStatusNearBudget
	}
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].Path != violations[j].Path {
			return violations[i].Path < violations[j].Path
		}
		return violations[i].Field < violations[j].Field
	})
	facts := BudgetFacts{Version: policy.Version, Mode: policy.Mode, Status: status, WholeIndexTokens: tokens,
		TargetTokens: policy.WholeIndex.TargetTokens, WarningTokens: policy.WholeIndex.WarningTokens,
		MaxTokens: policy.WholeIndex.MaxTokens, Violations: violations,
		SCoverage: coverage.Bands, HighImportanceEntries: coverage.HighImportanceEntries,
		HighImportanceSAbsent:        coverage.HighImportanceSAbsent,
		HighImportanceSAbsentPercent: coverage.HighImportanceSAbsentPercent()}
	if policy.IsV2() {
		facts.Fields = cognitionbudget.Clone(policy).Fields
	} else {
		facts.R = append([]cognitionbudget.FieldBand{}, policy.R...)
		facts.S = cognitionbudget.EffectiveSFieldBands(policy.S, quota)
	}
	return facts
}

// baselineMatches judges a formal Volume against its Baseline record through
// baseline.EquivalentFingerprints, which its own doc comment declares the single
// entry point for fingerprint equivalence.
//
// This used to compare raw SHA-256 directly, which made it the one consumer in
// the repository that bypassed that entry point — and therefore the one place
// that ignored line_ending_tolerance, a setting that defaults to true. A Windows
// checkout under the default core.autocrlf rewrites every line ending, so the
// volume that governs the whole repository was hard-blocked by a difference the
// team policy already calls equivalent, while ordinary business sources under
// the identical rewrite stayed authorable.
func baselineMatches(
	root string,
	cfg *config.Config,
	state *baseline.Baseline,
	rel string,
) (
	matched bool,
	lineEndingOnly bool,
) {
	if state == nil {
		return false, false
	}
	stored, ok := state.Files[rel]
	if !ok {
		return false, false
	}
	current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return false, false
	}
	return baseline.EquivalentFingerprints(stored, current, cfg.LineEndingTolerance)
}

func sortedUnique(values []string) []string {
	sort.Strings(values)
	result := values[:0]
	for _, value := range values {
		if len(result) == 0 || result[len(result)-1] != value {
			result = append(result, value)
		}
	}
	return result
}

// BlockingRemediation selects the finding and action for the shared governance stop.
func (facts *Facts) BlockingRemediation() (string, string) {
	// Observe review is the blocker only when the facts chose it: finalize
	// names it solely when no harder blocking finding exists, so a pending
	// review beside a budget or scope stop never offers the acknowledge
	// shortcut (#162).
	if facts != nil && facts.NextRequiredAction == machinecontract.ActionReviewObservedEvidence {
		return "observed_pending", machinecontract.ActionReviewObservedEvidence
	}
	codes := map[string]bool{}
	if facts != nil {
		for _, finding := range facts.Findings {
			codes[finding.Code] = true
		}
	}
	for _, step := range []struct{ code, action string }{
		{"recovery_pending", machinecontract.MaintainActionClosePendingRecovery},
		{"baseline_missing", machinecontract.MaintainActionScanToEstablishBaseline},
	} {
		if codes[step.code] {
			return step.code, step.action
		}
	}
	// A Volume a merge left unlike its Baseline record: authoring findings
	// usually precede it in the list, and none of them is the blocker. It
	// comes before a Scope Change and the budget: activation refuses over the
	// drifted bytes, and a budget read from a mixed index says nothing.
	if facts != nil && len(facts.RestoreSet()) > 0 {
		for _, finding := range facts.Findings {
			if strings.HasSuffix(finding.Code, "_volume_unbaselined") && finding.Cause == CauseVolumeChangedAfterBaseline {
				return finding.Code, machinecontract.MaintainActionRestoreFormalAssets
			}
		}
	}
	for _, step := range []struct{ code, action string }{
		{"scope_change_required", machinecontract.MaintainActionActivateScopeChange},
		{"cognition_budget_exceeded", machinecontract.MaintainActionResolveCognitionBudget},
	} {
		if codes[step.code] {
			return step.code, step.action
		}
	}
	if facts != nil && len(facts.Findings) > 0 {
		dbAuthorable := databaseAuthorableSet(facts)
		for _, finding := range facts.Findings {
			if isBlockingFinding(finding, dbAuthorable) {
				return finding.Code, machinecontract.MaintainActionResolveBlocker
			}
		}
		return facts.Findings[0].Code, machinecontract.MaintainActionResolveBlocker
	}
	return "", machinecontract.MaintainActionResolveBlocker
}

func databaseAuthorableSet(facts *Facts) map[string]bool {
	dbAuthorable := map[string]bool{}
	if facts == nil {
		return dbAuthorable
	}
	for _, item := range facts.DatabaseCognition.Items {
		switch item.State {
		case machinecontract.DatabaseCognitionCurrent,
			machinecontract.DatabaseCognitionMissing,
			machinecontract.DatabaseCognitionStale,
			machinecontract.DatabaseCognitionUnbaselined:
			dbAuthorable[item.ObjectRef] = true
		}
	}
	return dbAuthorable
}

func isEvidenceFinding(code string) bool {
	return strings.HasPrefix(code, "database_evidence") ||
		strings.Contains(code, "evidence_unavailable") ||
		strings.Contains(code, "evidence_invalid")
}

func isAuthoringFinding(finding Finding, dbAuthorable map[string]bool) bool {
	return finding.Code == "code_missing" || finding.Code == "code_stale" || finding.Code == "code_unbaselined" || finding.Code == "code_orphan" ||
		strings.HasPrefix(finding.Code, "database_missing") || strings.HasPrefix(finding.Code, "database_stale") || strings.HasPrefix(finding.Code, "database_unbaselined") ||
		strings.HasPrefix(finding.Code, "database_cognition_missing") || strings.HasPrefix(finding.Code, "database_cognition_stale") || strings.HasPrefix(finding.Code, "database_cognition_unbaselined") ||
		(IsStructuralFRASFinding(finding.Code) && (finding.Domain == cognition.ScopeCode || dbAuthorable[finding.Target]))
}

func isBlockingFinding(finding Finding, dbAuthorable map[string]bool) bool {
	if Informational(finding.Code) || finding.Code == "observed_pending" || isEvidenceFinding(finding.Code) || isAuthoringFinding(finding, dbAuthorable) {
		return false
	}
	return true
}

func finalize(facts *Facts) {
	blocked, otherBlocked, evidence, authoring := false, false, false, false
	observedPending := false
	domains := map[string]bool{}
	dbAuthorable := databaseAuthorableSet(facts)
	for _, finding := range facts.Findings {
		if finding.Domain != "" && !Informational(finding.Code) {
			domains[finding.Domain] = true
		}
		switch {
		// Informational findings must be named explicitly. The default arm below
		// means blocked, so a new code that nobody classifies silently becomes a
		// hard stop — which is exactly how code_volume_unbaselined wedged
		// repositories over a difference the tolerance policy calls equivalent.
		case Informational(finding.Code):
		case finding.Code == "observed_pending":
			observedPending = true
		case isEvidenceFinding(finding.Code):
			evidence = true
		// A Code orphan is cleared in the same aoci_update_entry batch as the
		// authoring work (removals), so it is authoring, not a stop; a Database
		// orphan still goes through aoci_remove_entry and stays blocked below.
		case isAuthoringFinding(finding, dbAuthorable):
			authoring = true
		default:
			blocked = true
			if finding.Code != "recovery_pending" || finding.Cause != "pending_atomic_write" {
				otherBlocked = true
			}
		}
	}
	facts.AffectedDomains = []string{}
	for _, domain := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
		if domains[domain] {
			facts.AffectedDomains = append(facts.AffectedDomains, domain)
		}
	}
	switch {
	case blocked:
		facts.Result, facts.NextRequiredAction = ResultBlocked, ResultBlocked
		if !otherBlocked && facts.HasOnlySettleableReceiptlessAtomicWritePending() {
			facts.NextRequiredAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
		}
	case observedPending:
		facts.Result, facts.NextRequiredAction = ResultBlocked, machinecontract.ActionReviewObservedEvidence
	// Evidence collection can run independently. Publishing a Database Volume
	// binds the Code preimage, so an accepted snapshot waits for Code authoring.
	case evidence && !(facts.DatabaseCognition.NextAction == machinecontract.DatabaseCognitionActionBootstrapVolume &&
		authoring && !facts.CodeReadyForDatabaseBootstrap()):
		facts.Result = ResultEvidenceRequired
		if facts.AutoBootstrapDatabaseOnMaintain() {
			facts.NextRequiredAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
		} else {
			facts.NextRequiredAction = facts.DatabaseCognition.NextAction
			if facts.NextRequiredAction == "" || facts.NextRequiredAction == machinecontract.DatabaseCognitionActionNoActionRequired {
				facts.NextRequiredAction = machinecontract.DatabaseCognitionActionSnapshotOrRepair
			}
		}
	case authoring:
		facts.Result, facts.NextRequiredAction = ResultAuthoringRequired, machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
	default:
		facts.Result, facts.NextRequiredAction = ResultAligned, "none"
	}
	facts.GovernanceAligned = facts.StructureValid && facts.Result == ResultAligned
}

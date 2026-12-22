package scopechange

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/curation"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
)

func Build(repositoryRoot, preparedAt string, candidates CandidateSet) (*Preview, error) {
	root, err := filepath.Abs(repositoryRoot)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_repository_invalid")
	}
	parsedTime, err := time.Parse(time.RFC3339, preparedAt)
	if err != nil || parsedTime.Location() != time.UTC {
		return nil, fmt.Errorf("managed_scope_prepared_at_invalid")
	}
	pending, err := cognitiontxn.Pending(root)
	if err != nil || len(pending) != 0 {
		return nil, fmt.Errorf("managed_scope_other_transaction_pending")
	}
	candidates, err = normalizeCandidateSet(candidates)
	if err != nil {
		return nil, err
	}
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_configuration_invalid: %w", err)
	}
	authorizationPolicy, authorizationPolicyIdentity, err := resolveApplyAuthorizationPolicy(cfg)
	if err != nil {
		return nil, err
	}
	configBytes, err := os.ReadFile(config.FilePath(root))
	if err != nil {
		return nil, fmt.Errorf("managed_scope_configuration_preimage_unavailable")
	}
	oldBaseline, exists, err := baseline.Load(root)
	if err != nil || !exists {
		return nil, fmt.Errorf("managed_scope_baseline_preimage_unavailable")
	}
	baselinePath := filepath.Join(root, ".aoci", "baseline.json")
	baselineBytes, err := os.ReadFile(baselinePath)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_baseline_preimage_unavailable")
	}
	curationDocument, curationExists, _, err := curation.Load(root)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_curation_invalid")
	}
	curationBytes := []byte(nil)
	if curationExists {
		curationBytes, err = os.ReadFile(curation.FilePath(root))
		if err != nil {
			return nil, fmt.Errorf("managed_scope_curation_preimage_unavailable")
		}
	}
	curationPostBytes := append([]byte{}, curationBytes...)
	curationPostDocument := curationDocument
	if candidates.Curation != nil {
		if !curationExists {
			return nil, fmt.Errorf("managed_scope_curation_preimage_unavailable")
		}
		curationPostDocument, err = curation.NormalizeDocument(candidates.Curation, true)
		if err != nil {
			return nil, fmt.Errorf("managed_scope_curation_candidate_invalid: %w", err)
		}
		curationPostBytes, err = json.MarshalIndent(curationPostDocument, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("managed_scope_curation_candidate_invalid")
		}
		curationPostBytes = append(curationPostBytes, '\n')
	}
	curationExclude := curation.ActiveExclusions(root, cfg.CurationExclude, curationPostDocument, oldBaseline)
	policy := cfg.EffectiveManagedScope()
	budgetPolicy := cfg.EffectiveCognitionBudget()
	budgetIdentity, err := cognitionbudget.Identity(budgetPolicy)
	if err != nil {
		return nil, err
	}
	evaluation, err := managedscope.Build(root, policy, managedscope.BuildOptions{
		WalkOptions: cfg.WalkOptions(), CurationExclude: curationExclude,
	})
	if err != nil {
		return nil, fmt.Errorf("managed_scope_inventory_failed: %w", err)
	}
	evaluation = transactionRelevantEvaluation(evaluation, oldBaseline)
	policyIdentity := evaluation.PolicyIdentity
	if err := validateSafetyApproval(policyIdentity, cfg.SafeInventoryHighRiskOptIn, candidates.SafetyApproval); err != nil {
		return nil, err
	}
	desiredSnapshot, err := managedscope.Snapshot(root, evaluation, managedscope.SnapshotOptions{
		HighRiskContentApproved: len(cfg.SafeInventoryHighRiskOptIn) == 0 || candidates.SafetyApproval != nil,
	})
	if err != nil {
		return nil, err
	}
	// The source guard binds the live Plan preimage, independently from the
	// projected Baseline. Observe-only acknowledgement intentionally preserves
	// indexed cognition debt in that Baseline, so it is not a source snapshot.
	sourceGuard := cloneFingerprints(desiredSnapshot)
	formalVolumeGuards, err := FormalCognitionBaselineGuards(root, cfg.IndexPath, oldBaseline, cfg.LineEndingTolerance)
	if err != nil {
		return nil, err
	}
	// Managed Scope owns business-source fingerprints. Enabled Cognition
	// Volumes are formal assets owned by their lifecycle transactions, even
	// though both are carried by the compatible Baseline v1 Files map. Preserve
	// those formal fingerprints and guard their live bytes without treating the
	// assets as business scope members.
	for path, fingerprint := range formalVolumeGuards {
		desiredSnapshot[path] = fingerprint
		sourceGuard[path] = fingerprint
	}
	indexPath := filepath.Join(root, filepath.FromSlash(cfg.IndexPath))
	indexBytes, err := os.ReadFile(indexPath)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_index_preimage_unavailable")
	}
	document, warnings := index.Parse(string(indexBytes))
	index.ResolveRelPaths(document, root)
	if len(warnings) != 0 {
		return nil, fmt.Errorf("managed_scope_index_parse_warnings")
	}
	entries, err := entriesByPath(document)
	if err != nil {
		return nil, err
	}
	layout, layoutErr := cognition.DetectLayout(indexBytes)
	if layoutErr != nil {
		return nil, fmt.Errorf("managed_scope_index_layout_invalid")
	}
	// The Entries the index holds now: a Volumes Root carries none, so the
	// count is the Code and Database Volumes'. Zero means nothing has been
	// authored yet that a narrower scope could take away.
	authoredEntries := len(entries)
	if layout == cognition.LayoutVolumesV1 {
		set, loadErr := cognition.Load(root, cfg.IndexPath)
		if loadErr != nil {
			return nil, fmt.Errorf("managed_scope_cognition_layout_invalid: %w", loadErr)
		}
		authoredEntries = 0
		for _, volumeID := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
			if asset := set.Volumes[volumeID]; asset != nil {
				authoredEntries += asset.ObjectCount
			}
		}
	}
	if layout == cognition.LayoutVolumesV1 {
		// The candidate channel edits the document at cfg.IndexPath. Under
		// Volumes v1 that document is the Root manifest, which carries no
		// Entries: an Entry candidate would be inserted into the manifest, a
		// disposition would match nothing and vanish, a header candidate would
		// rewrite the manifest. Entries of a Volumes repository are authored
		// only through Maintain, so a set that carries any of the three is
		// refused before anything is projected.
		if err := rejectVolumesEntryCandidates(candidates); err != nil {
			return nil, err
		}
	}
	desiredRoles := evaluationRoles(evaluation)
	for path := range formalVolumeGuards {
		delete(desiredRoles, path)
	}
	if err := validateSourcesPresent(root, oldBaseline, desiredRoles); err != nil {
		return nil, err
	}
	oldRoles := baselineRolesExcept(oldBaseline, formalVolumeGuards)
	// Observe review covers business evidence: the formal assets' Baseline
	// records are guards, and status and governance strip them through the
	// same projection, so the three can only ever name the same paths.
	activeBusiness := oldBaseline
	if layout == cognition.LayoutVolumesV1 {
		_, activeBusiness = cognition.BusinessScope(nil, oldBaseline)
	}
	if policy.ObserveChangePolicy == machinecontract.ObserveChangeReviewRequired {
		changes := observedEvidenceChanges(activeBusiness, desiredSnapshot, desiredRoles, vanishedPaths(evaluation),
			activePolicyIdentity(oldBaseline) == policyIdentity, cfg.LineEndingTolerance)
		if len(changes) != 0 {
			if candidates.ObserveReview == nil || candidates.ObserveReview.ReviewStatus != ReviewStatusReviewed ||
				candidates.ObserveReview.Reviewer == "" || !equalSortedPaths(candidates.ObserveReview.Paths, changes) {
				return nil, &ObservedEvidenceReviewRequiredError{Paths: append([]string{}, changes...)}
			}
		}
	}
	observeReviewOnly := isObserveReviewOnly(candidates) && activePolicyIdentity(oldBaseline) == policyIdentity &&
		(activeBudgetIdentity(oldBaseline) == "" || activeBudgetIdentity(oldBaseline) == budgetIdentity)
	if observeReviewOnly {
		// Acknowledge only the reviewed Observe evidence. Concurrent Index drift
		// and new authoring targets remain bound to their previous Baseline state
		// so the ordinary Entry maintenance path must still resolve them.
		desiredSnapshot, desiredRoles = observeOnlyProjection(oldBaseline, desiredSnapshot, desiredRoles)
		for path := range formalVolumeGuards {
			delete(desiredRoles, path)
		}
	}
	plan := Plan{Version: machinecontract.ManagedScopeChangePlanV2,
		RepositoryRootIdentity: repositoryIdentity(root), OldPolicyIdentity: activePolicyIdentity(oldBaseline),
		NewPolicyIdentity: policyIdentity, OldBudgetPolicyIdentity: activeBudgetIdentity(oldBaseline),
		NewBudgetPolicyIdentity: budgetIdentity, IndexAdded: []ScopeObject{}, IndexRemoved: []ScopeObject{},
		ObserveAdded: []ScopeObject{}, ObserveRemoved: []ScopeObject{}, ExcludeAdded: []ScopeObject{},
		ExcludeRemoved: []ScopeObject{}, Preserved: []ScopeObject{}, RoleChanges: []RoleChange{},
		CoverageReductions: []CoverageReduction{},
		EntryCreates:       []EntryChange{}, EntryRemoves: []EntryChange{}, EntryUpdates: []EntryChange{},
		RetentionReview: []EntryDisposition{}, BaselineAdded: []ScopeObject{}, BaselineRemoved: []ScopeObject{},
		ObserveFingerprintAdded: []ScopeObject{}, ObserveFingerprintRemoved: []ScopeObject{},
		AuthorizationPolicy: authorizationPolicy, AuthorizationPolicyIdentity: authorizationPolicyIdentity,
		WriteSet:          []string{cfg.IndexPath, ".aoci/config.json", ".aoci/baseline.json", ".aoci/ledger.jsonl"},
		GuardSet:          []string{cfg.IndexPath, ".aoci/config.json", ".aoci/baseline.json", ".aoci/curation.json", "safe_inventory", "source_sha256"},
		RecoveryDirection: "preimage_or_partial_to_complete_postimage_or_exact_rollback", PreparedAt: preparedAt,
		NetworkAccessed: false}
	if curationExists && !bytes.Equal(curationBytes, curationPostBytes) {
		plan.WriteSet = append(plan.WriteSet, ".aoci/curation.json")
	}
	evaluationsByPath := managedScopeEvaluationsByPath(evaluation)
	allPaths := unionRolePaths(oldRoles, desiredRoles)
	for _, rel := range allPaths {
		oldRole, hadOld := oldRoles[rel]
		newRole, hasNew := desiredRoles[rel]
		if !hasNew {
			newRole = machinecontract.ScopeRoleExclude
		}
		if !hadOld {
			oldRole = machinecontract.ScopeRoleExclude
		}
		sha := ""
		if fp, ok := desiredSnapshot[rel]; ok {
			sha = fp.SHA256
		} else if fp, ok := oldBaseline.Files[rel]; ok {
			sha = fp.SHA256
		}
		object := ScopeObject{Path: rel, Role: newRole, SourceSHA256: sha}
		if oldRole == newRole {
			plan.Preserved = append(plan.Preserved, object)
			continue
		}
		plan.RoleChanges = append(plan.RoleChanges, RoleChange{Path: rel, OldRole: oldRole, NewRole: newRole, SourceSHA256: sha})
		if oldRole == machinecontract.ScopeRoleIndex && newRole != machinecontract.ScopeRoleIndex {
			basis, ruleID := machinecontract.ScopeDecisionUnspecified, ""
			if item := evaluationsByPath[rel]; item != nil && item.MatchedRule != nil {
				ruleID = item.MatchedRule.RuleID
				if item.MatchedRule.DecisionBasis != "" {
					basis = item.MatchedRule.DecisionBasis
				}
			}
			_, inInventory := evaluationsByPath[rel]
			state := coverageAuthoringState(rel, entries, oldBaseline, desiredSnapshot, inInventory, cfg.LineEndingTolerance)
			// An absent source has neither an Entry nor bytes left to lose, so
			// retiring its stale Baseline record is bookkeeping rather than a
			// coverage reduction. A transport-constraint basis still reports,
			// because that basis is never an admissible reduction reason.
			// Before any Entry is written there is no cognition a narrower
			// scope could lose: a source still waiting for its first Entry is
			// what the first build will write, not coverage it already has
			// (scipy first build, B4). Once the index holds an Entry, an
			// unauthored source leaving it is a reduction again.
			firstBuild := authoredEntries == 0 && state == "missing"
			if (state != "current" && state != "absent" && !firstBuild) || basis == machinecontract.ScopeDecisionTransportConstraint {
				plan.CoverageReductions = append(plan.CoverageReductions, CoverageReduction{Path: rel, OldRole: oldRole,
					NewRole: newRole, AuthoringState: state, DecisionBasis: basis, RuleID: ruleID})
			}
		}
		appendRoleDelta(&plan, rel, oldRole, newRole, sha)
	}
	entryCandidateByPath, err := candidateMap(candidates.Entries)
	if err != nil {
		return nil, err
	}
	dispositionByPath, err := dispositionMap(candidates.Dispositions)
	if err != nil {
		return nil, err
	}
	projected := string(indexBytes)
	staleRetained := map[string]baseline.Fingerprint{}
	for _, rel := range sortedFingerprintPaths(desiredSnapshot) {
		fingerprint := desiredSnapshot[rel]
		if desiredRoles[rel] != machinecontract.ScopeRoleIndex {
			continue
		}
		oldFingerprint, existed := oldBaseline.Files[rel]
		oldRole := ""
		if existed {
			oldRole = baseline.EffectiveRole(oldFingerprint)
		}
		_, authored := entryCandidateByPath[rel]
		if oldRole != machinecontract.ScopeRoleIndex && !authored && !(layout == cognition.LayoutVolumesV1 && entries[rel] == nil) {
			return nil, fmt.Errorf("managed_scope_authoring_candidate_required: %s", rel)
		}
		if oldRole == machinecontract.ScopeRoleIndex && !authored {
			// Publishing a postimage Baseline over a genuinely changed source would
			// stamp new bytes onto an Entry describing the old ones, so that still
			// fails closed. A line-ending-only rewrite carries the same semantics
			// the Entry already describes, and the ordinary governance path counts
			// it as aligned; blocking it here left the repository with no move that
			// clears the block.
			equal, lineEndingOnly := baseline.EquivalentFingerprints(oldFingerprint, fingerprint, cfg.LineEndingTolerance)
			if !equal {
				if layout != cognition.LayoutVolumesV1 {
					return nil, fmt.Errorf("managed_scope_index_source_stale: %s", rel)
				}
				// Volumes v1 cannot take the candidate that clears this block
				// (see rejectVolumesEntryCandidates), and Maintain is the path
				// that re-describes a changed source there. So the postimage
				// Baseline keeps the fingerprint the Entry was bound to: after
				// Apply the source is still Stale, Maintain still plans it, and
				// no Entry describing old bytes is stamped with new ones. The
				// retention is reported, not silent.
				staleRetained[rel] = oldFingerprint
				plan.SourceStaleRetained = append(plan.SourceStaleRetained, ScopeObject{
					Path: rel, Role: machinecontract.ScopeRoleIndex, SourceSHA256: oldFingerprint.SHA256})
				continue
			}
			if lineEndingOnly {
				plan.SourceLineEndingOnly = append(plan.SourceLineEndingOnly, ScopeObject{
					Path: rel, Role: machinecontract.ScopeRoleIndex, SourceSHA256: fingerprint.SHA256})
			}
		}
	}
	// Every plan object for a retained path carries the digest the postimage
	// Baseline will hold, so an approver reads one digest per path; the live
	// digest the plan was minted against stays in the envelope's source_guard.
	for index := range plan.Preserved {
		if fingerprint, retained := staleRetained[plan.Preserved[index].Path]; retained {
			plan.Preserved[index].SourceSHA256 = fingerprint.SHA256
		}
	}
	removalPaths := []string{}
	for _, rel := range sortedEntryPaths(entries) {
		entry := entries[rel]
		if desiredRoles[rel] == machinecontract.ScopeRoleIndex {
			continue
		}
		removalPaths = append(removalPaths, rel)
		disposition, ok := dispositionByPath[rel]
		if !ok {
			return nil, fmt.Errorf("scope_entry_disposition_required: %s", rel)
		}
		if err := validateDisposition(disposition, entry, desiredRoles[rel], entries, entryCandidateByPath, candidates.Header); err != nil {
			return nil, err
		}
		plan.RetentionReview = append(plan.RetentionReview, disposition)
		plan.EntryRemoves = append(plan.EntryRemoves, EntryChange{Path: rel, Action: "remove", BeforeSHA256: entrySHA(entry.FullLine)})
	}
	sort.Strings(removalPaths)
	for _, rel := range removalPaths {
		entry := entries[rel]
		projected, err = index.RemoveEntryForPath(projected, root, rel, entry.FullLine)
		if err != nil {
			return nil, fmt.Errorf("managed_scope_entry_remove_failed: %s", rel)
		}
	}
	for _, rel := range sortedCandidatePaths(entryCandidateByPath) {
		candidate := entryCandidateByPath[rel]
		if desiredRoles[rel] != machinecontract.ScopeRoleIndex {
			return nil, fmt.Errorf("managed_scope_candidate_target_not_index: %s", rel)
		}
		fingerprint, ok := desiredSnapshot[rel]
		if !ok || fingerprint.SHA256 != candidate.SourceSHA256 {
			return nil, fmt.Errorf("managed_scope_candidate_source_digest_mismatch: %s (source_sha256 must be the SHA-256 of the live source bytes)", rel)
		}
		if err := validateEntryCandidate(root, candidate, budgetPolicy); err != nil {
			return nil, err
		}
		current, exists := entries[rel]
		if exists {
			if candidate.CurrentEntrySHA256 == "" || candidate.CurrentEntrySHA256 != entrySHA(current.FullLine) {
				return nil, fmt.Errorf("managed_scope_candidate_entry_preimage_mismatch: %s (current_entry_sha256 must be the SHA-256 of the Entry line the index holds now)", rel)
			}
			projected, err = index.ReplaceEntryForPath(projected, root, rel, current.FullLine, candidate.NewEntry)
			if err != nil {
				return nil, fmt.Errorf("managed_scope_entry_update_failed: %s", rel)
			}
			plan.EntryUpdates = append(plan.EntryUpdates, EntryChange{Path: rel, Action: "update",
				BeforeSHA256: entrySHA(current.FullLine), AfterSHA256: entrySHA(candidate.NewEntry)})
		} else {
			if candidate.CurrentEntrySHA256 != "" {
				return nil, fmt.Errorf("managed_scope_candidate_unexpected_entry_preimage: %s (the path has no Entry yet, so current_entry_sha256 must be omitted)", rel)
			}
			projected, err = index.InsertEntry(projected, rel, candidate.NewEntry, root)
			if errors.Is(err, index.ErrDirectoryUnspellable) {
				return nil, fmt.Errorf("managed_scope_entry_directory_unspellable: %s (no section header reads back to this directory; rename it so that no path segment begins or ends with whitespace, or keep the path out of the index role)", rel)
			}
			if err != nil {
				return nil, fmt.Errorf("managed_scope_entry_create_failed: %s", rel)
			}
			plan.EntryCreates = append(plan.EntryCreates, EntryChange{Path: rel, Action: "create", AfterSHA256: entrySHA(candidate.NewEntry)})
		}
	}
	for _, rel := range sortedRolePaths(desiredRoles) {
		if desiredRoles[rel] != machinecontract.ScopeRoleIndex {
			continue
		}
		if _, existed := entries[rel]; existed {
			continue
		}
		// A freshly scanned onboarding skeleton can already govern a stable
		// source as index before the model authors its Entry. An observe-only
		// acknowledgement must preserve that existing authoring debt instead
		// of widening its write set. Role additions and stale index sources are
		// rejected by the source-bound checks above and still require candidates.
		if oldRoles[rel] == machinecontract.ScopeRoleIndex {
			continue
		}
		if _, supplied := entryCandidateByPath[rel]; !supplied && layout != cognition.LayoutVolumesV1 {
			return nil, fmt.Errorf("managed_scope_authoring_candidate_required: %s", rel)
		}
	}
	if candidates.Header != nil {
		currentHeader, _ := index.ExtractHeader(projected)
		if digestBytes([]byte(currentHeader)) != candidates.Header.CurrentHeaderSHA256 || candidates.Header.ReviewStatus != ReviewStatusReviewed {
			return nil, fmt.Errorf("managed_scope_header_candidate_preimage_mismatch")
		}
		projected, err = index.ReplaceHeader(projected, candidates.Header.NewHeader)
		if err != nil {
			return nil, fmt.Errorf("managed_scope_header_candidate_invalid")
		}
	}
	projectedBytes := []byte(projected)
	beforeReport, err := BuildBudgetReport(root, cfg, indexBytes, budgetPolicy)
	if err != nil {
		return nil, err
	}
	// Under Volumes the projection cannot change an Entry (Entry candidates
	// are refused above), so current and projected are the same measured
	// Volume; the bands are still checked against every written Entry.
	measured, wholeBytes, volumesBudget := BudgetMeasure(root, cfg, indexBytes)
	projectedMeasured := projectedBytes
	if volumesBudget {
		projectedMeasured = measured
	}
	projection, err := cognitionbudget.ValidateProjected(root, measured, projectedMeasured, budgetPolicy)
	if err != nil {
		return nil, err
	}
	if volumesBudget {
		// The projection cannot change an Entry, so its verdict is the
		// report's, which carries the Meta quota and the Database Volume.
		projection.Violations = append([]cognitionbudget.Violation{}, beforeReport.Violations...)
		projection.Allowed = projection.Mode != machinecontract.BudgetModeEnforce || len(projection.Violations) == 0
		projection.CurrentTokens = cognitionbudget.EstimateTokensOfSize(wholeBytes)
		projection.ProjectedWholeIndexTokens = cognitionbudget.EstimateTokensOfSize(wholeBytes - len(indexBytes) + len(projectedBytes))
		projection.BatchDeltaTokens = projection.ProjectedWholeIndexTokens - projection.CurrentTokens
	}
	budgetBlocked := len(projection.Violations) > 0
	if budgetPolicy.IsV2() {
		// Under v2, observe mode allows activating a policy over existing
		// violations so the operator can compress them via cognition_optimization
		// before switching to enforce. v1 preserves its exact v0.2.0 refusal.
		budgetBlocked = !projection.Allowed
	}
	if budgetBlocked {
		if budgetPolicy.IsV2() {
			return nil, fmt.Errorf("cognition_budget_exceeded: current=%d projected=%d target=%d warning=%d max=%d delta=%d violations=%d suggested=%v; switch budget mode to observe (aoci scope budget set --mode observe && aoci scope activate), compress oversized entries via cognition_optimization, then re-enable enforce",
				projection.CurrentTokens, projection.ProjectedWholeIndexTokens, projection.TargetTokens,
				projection.WarningTokens, projection.MaxTokens, projection.BatchDeltaTokens, len(projection.Violations), projection.SuggestedCompression)
		}
		return nil, fmt.Errorf("cognition_budget_exceeded: current=%d projected=%d target=%d warning=%d max=%d delta=%d violations=%d suggested=%v",
			projection.CurrentTokens, projection.ProjectedWholeIndexTokens, projection.TargetTokens,
			projection.WarningTokens, projection.MaxTokens, projection.BatchDeltaTokens, len(projection.Violations), projection.SuggestedCompression)
	}
	plan.WholeIndexBefore = *beforeReport
	afterReport, err := BuildBudgetReport(root, cfg, projectedBytes, budgetPolicy)
	if err != nil {
		return nil, err
	}
	plan.WholeIndexAfter = *afterReport
	highRiskApprovalDigest := safetyApprovalDigest(candidates.SafetyApproval)
	if observeReviewOnly && oldBaseline.ManagedScope != nil {
		highRiskApprovalDigest = oldBaseline.ManagedScope.HighRiskApprovalDigest
	}
	postBaseline := baseline.Baseline{Version: oldBaseline.Version, CreatedAt: oldBaseline.CreatedAt,
		UpdatedAt: preparedAt, Files: cloneFingerprints(desiredSnapshot), ManagedScope: &baseline.ManagedScopeState{
			Version: machinecontract.ManagedScopeBaselineV1, PolicyIdentity: policyIdentity,
			ObserveChangePolicy: policy.ObserveChangePolicy, BudgetPolicyIdentity: budgetIdentity,
			BudgetPolicy:           cloneBudgetPolicy(budgetPolicy),
			ApplyAuthorizationMode: authorizationPolicy.EffectiveMode,
			HighRiskApprovalDigest: highRiskApprovalDigest},
		DatabaseCognition: cloneDatabaseBindings(oldBaseline.DatabaseCognition)}
	for rel, fingerprint := range staleRetained {
		postBaseline.Files[rel] = fingerprint
	}
	if _, indexed := postBaseline.Files[cfg.IndexPath]; indexed {
		fingerprint := baseline.HashBytes(cfg.IndexPath, projectedBytes)
		fingerprint.Role = machinecontract.ScopeRoleIndex
		postBaseline.Files[cfg.IndexPath] = fingerprint
	}
	// A Plan that moves no formal byte keeps the Baseline's, updated_at
	// included, as a Baseline save does (#173). Re-stamping it made an aligned
	// activation look like work once the clock passed a second, so the review
	// posture saved a preview and asked for approval on an aligned repository.
	// A Plan that changes the index or Curation keeps the PreparedAt stamp, so
	// a preview an earlier release built and approved rebuilds to the same
	// envelope after an upgrade.
	if oldBaseline.UpdatedAt != "" && len(baselineBytes) > 0 &&
		bytes.Equal(indexBytes, projectedBytes) && bytes.Equal(curationBytes, curationPostBytes) {
		unchanged := postBaseline
		unchanged.UpdatedAt = oldBaseline.UpdatedAt
		if same, marshalErr := baseline.MarshalExact(&unchanged); marshalErr == nil && bytes.Equal(same, baselineBytes) {
			postBaseline.UpdatedAt = oldBaseline.UpdatedAt
		}
	}
	baselinePostBytes, err := baseline.MarshalExact(&postBaseline)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_baseline_postimage_invalid: %w", err)
	}
	plan.BaselineAdded, plan.BaselineRemoved, plan.ObserveFingerprintAdded, plan.ObserveFingerprintRemoved = baselineDeltas(oldBaseline.Files, postBaseline.Files)
	oldQuota, newQuota := effectiveScopeSQuotas(root, cfg, indexBytes, projectedBytes)
	plan.Risk = buildRisk(plan, cfg, oldBaseline, oldQuota, newQuota)
	// The auto branch answers from the same blocker set Apply and authorize
	// consult, so the Preview those blockers read is assembled here; its Plan
	// copy is refreshed below once InteractionRequired and the identities exist.
	preview := &Preview{Version: machinecontract.ManagedScopeChangePreviewV2,
		EnvelopeVersion: machinecontract.ManagedScopeChangeEnvelopeV2, Plan: plan, CandidateSet: candidates,
		Evaluation: *evaluation, SourceGuard: sourceGuard, IndexPostimage: formalImage(cfg.IndexPath, indexBytes, projectedBytes),
		ConfigPostimage:   formalImage(".aoci/config.json", configBytes, configBytes),
		BaselinePostimage: formalImage(".aoci/baseline.json", baselineBytes, baselinePostBytes), Baseline: postBaseline,
		CurationExclusions: append([]string{}, curationExclude...), NetworkAccessed: false}
	if curationExists {
		image := formalImage(".aoci/curation.json", curationBytes, curationPostBytes)
		preview.CurationPostimage = &image
	}
	switch plan.AuthorizationPolicy.EffectiveMode {
	case machinecontract.ApplyAuthorizationReview:
		plan.InteractionRequired = true
	case machinecontract.ApplyAuthorizationLegacy:
		plan.InteractionRequired = len(plan.EntryRemoves) > 0 || plan.Risk.LargeReduction || plan.Risk.HighRiskOptIn ||
			plan.Risk.BudgetPolicyChange || plan.Risk.BudgetRelaxation || plan.Risk.ApprovalPolicyRelaxation
	case machinecontract.ApplyAuthorizationAuto:
		// A relaxation of the receipted posture must never ratify itself, which is
		// why autoAuthorizationBlockers refuses it. But refusing is only half the
		// contract: the Spec's pattern is that a blocked fact is handed to
		// independent review, not to a dead end. Without this the weaker desired
		// mode would also decide that no reviewer is needed, so the block would
		// have no approver and auto would become unreachable once left.
		//
		// Reported on rc5: this held only for the posture relaxation. A cognition
		// coverage reduction planned under effective auto reported
		// interaction_required=false, so scope approve answered
		// managed_scope_approval_not_required while apply and authorize stayed
		// blocked - the change had no approver and the repository was stuck. The
		// answer is derived from the blocker set now, never re-enumerated.
		plan.InteractionRequired, err = interactionRequiredForAuto(preview, cfg)
		if err != nil {
			return nil, err
		}
	case machinecontract.ApplyAuthorizationOff:
		plan.InteractionRequired = false
	default:
		return nil, fmt.Errorf("managed_scope_apply_authorization_policy_invalid")
	}
	plan.PlanID, err = planIdentity(plan)
	if err != nil {
		return nil, err
	}
	if plan.InteractionRequired {
		plan.ConfirmationPhrase = "APPLY MANAGED SCOPE " + plan.PlanID
	}
	preview.Plan = plan
	physicalIdentities := []string{}
	for _, image := range formalImages(preview) {
		physicalIdentities = append(physicalIdentities, image.Path, image.PreimageSHA256, image.PostimageSHA256)
	}
	preview.PhysicalDiffSHA256 = digestStrings(physicalIdentities)
	preview.SemanticDiffSHA256, _ = digestJSON(candidates)
	preview.RiskDiffSHA256, _ = digestJSON(plan.Risk)
	preview.PreviewID, err = previewIdentity(*preview)
	if err != nil {
		return nil, err
	}
	preview.EnvelopeDigest = preview.PreviewID
	return preview, nil
}

func normalizeCandidateSet(value CandidateSet) (CandidateSet, error) {
	if value.Version == "" {
		value.Version = machinecontract.ManagedScopeCandidateSetV1
	}
	if value.Version != machinecontract.ManagedScopeCandidateSetV1 {
		return CandidateSet{}, fmt.Errorf("managed_scope_candidate_set_version_unsupported")
	}
	if value.Entries == nil {
		value.Entries = []EntryCandidate{}
	}
	if value.Dispositions == nil {
		value.Dispositions = []EntryDisposition{}
	}
	if value.Curation != nil {
		normalized, err := curation.NormalizeDocument(value.Curation, true)
		if err != nil {
			return CandidateSet{}, fmt.Errorf("managed_scope_curation_candidate_invalid: %w", err)
		}
		value.Curation = normalized
	}
	if value.ObserveReview != nil {
		value.ObserveReview.Paths = append([]string{}, value.ObserveReview.Paths...)
		sort.Strings(value.ObserveReview.Paths)
		value.ObserveReview.Paths = deduplicate(value.ObserveReview.Paths)
	}
	if value.SafetyApproval != nil {
		value.SafetyApproval.ExactPaths = append([]string{}, value.SafetyApproval.ExactPaths...)
		sort.Strings(value.SafetyApproval.ExactPaths)
		value.SafetyApproval.ExactPaths = deduplicate(value.SafetyApproval.ExactPaths)
	}
	sort.Slice(value.Entries, func(i, j int) bool { return value.Entries[i].Path < value.Entries[j].Path })
	sort.Slice(value.Dispositions, func(i, j int) bool { return value.Dispositions[i].SourcePath < value.Dispositions[j].SourcePath })
	return value, nil
}

func entriesByPath(document *index.Document) (map[string]*index.Entry, error) {
	result := map[string]*index.Entry{}
	for _, section := range document.Sections {
		for _, entry := range section.Entries {
			if entry.RelPath == "" {
				return nil, fmt.Errorf("managed_scope_entry_path_unresolved")
			}
			if _, exists := result[entry.RelPath]; exists {
				return nil, fmt.Errorf("managed_scope_entry_path_duplicate: %s", entry.RelPath)
			}
			result[entry.RelPath] = entry
		}
	}
	return result, nil
}

func evaluationRoles(evaluation *managedscope.Evaluation) map[string]string {
	result := map[string]string{}
	for _, group := range [][]managedscope.PathEvaluation{evaluation.Index, evaluation.Observe, evaluation.Exclude} {
		for _, item := range group {
			result[item.Path] = item.Role
		}
	}
	return result
}

// transactionRelevantEvaluation removes new untracked hard-excluded runtime
// names from the formal envelope. Exclude means no drift: lock files, logs, or
// caches appearing during Apply cannot invalidate a Scope transaction. A
// safety-excluded path remains present when it was governed before or is Git
// tracked, because removing an existing Entry/fingerprint or explaining a new
// tracked sensitive path is a real formal change.
func transactionRelevantEvaluation(value *managedscope.Evaluation, active *baseline.Baseline) *managedscope.Evaluation {
	if value == nil {
		return nil
	}
	result := *value
	result.Index = append([]managedscope.PathEvaluation{}, value.Index...)
	result.Observe = append([]managedscope.PathEvaluation{}, value.Observe...)
	result.Exclude = make([]managedscope.PathEvaluation, 0, len(value.Exclude))
	for _, item := range value.Exclude {
		previouslyGoverned := false
		if active != nil {
			_, previouslyGoverned = active.Files[item.Path]
		}
		// A path that was never governed and is not Git-tracked is not part of
		// the formal Scope Change when the desired policy already excludes it
		// (#101 / P0-4): built-in safety exclusions, Git-ignored files, and
		// untracked files inside policy-excluded trees (locks, caches, local
		// exports) appearing between preview and Apply must not invalidate the
		// approved replay envelope with managed_scope_replay_mismatch.
		if !previouslyGoverned && item.GitStatus != "tracked" {
			continue
		}
		result.Exclude = append(result.Exclude, item)
	}
	result.IndexCount, result.ObserveCount, result.ExcludeCount = len(result.Index), len(result.Observe), len(result.Exclude)
	result.SafetyExcluded = 0
	summary := value.SafeInventory
	summary.Ignored = 0
	summary.NonignoredUntracked = 0
	summary.BuiltinSensitiveExcluded, summary.RuntimeExcluded, summary.GeneratedExcluded = 0, 0, 0
	summary.ConfiguredExcluded, summary.CurationExcluded, summary.UnsafeFilesystemExcluded = 0, 0, 0
	for _, item := range result.Exclude {
		if item.RuleSource != machinecontract.ScopeRuleSafety {
			continue
		}
		result.SafetyExcluded++
		switch item.SafetyStatus {
		case afs.SafetySensitive:
			summary.BuiltinSensitiveExcluded++
		case afs.SafetyRuntime:
			summary.RuntimeExcluded++
		case afs.SafetyGenerated:
			summary.GeneratedExcluded++
		case afs.SafetyConfigured:
			summary.ConfiguredExcluded++
		case afs.SafetyUnsafe:
			summary.UnsafeFilesystemExcluded++
		}
	}
	// The candidate count and the selection identity are recomputed from the
	// paths kept above for the same reason: the raw inventory counts every
	// Git-ignored candidate, so a new ignored file moved both.
	selected := []string{}
	for _, group := range [][]managedscope.PathEvaluation{result.Index, result.Observe, result.Exclude} {
		for _, item := range group {
			if item.RuleSource != machinecontract.ScopeRuleSafety {
				selected = append(selected, item.Path)
			}
		}
	}
	summary.FinalManagedCandidates = len(selected)
	summary.InclusionExclusionIdentity = afs.ManagedSelectionIdentity(summary.RulesIdentity, selected)
	result.SafeInventory = summary
	return &result
}

func baselineRoles(value *baseline.Baseline) map[string]string {
	result := map[string]string{}
	if value != nil {
		for path, fingerprint := range value.Files {
			result[path] = baseline.EffectiveRole(fingerprint)
		}
	}
	return result
}

func baselineRolesExcept(value *baseline.Baseline, excluded map[string]baseline.Fingerprint) map[string]string {
	result := baselineRoles(value)
	for path := range excluded {
		delete(result, path)
	}
	return result
}

// FormalCognitionBaselineGuards returns only formal Cognition fingerprints that
// already belong to the active Baseline. It never enrolls a new formal asset:
// Bootstrap, Migration, or Database Bootstrap remain the sole lifecycle
// owners. A stored fingerprint must still match the live asset so Scope Change
// cannot preserve stale formal state or hide a concurrent Volume update.
//
// Database Bootstrap versions before the Root/Baseline binding fix advanced the
// live Root by one canonical Database descriptor while leaving the old Root
// fingerprint in Baseline. That historical state is accepted only when removing
// that exact descriptor reconstructs the stored Root bytes and the declared
// Database Volume itself is already present and Baseline-current. The Scope
// transaction then advances only the Root fingerprint; arbitrary Root drift
// still fails closed.
func FormalCognitionBaselineGuards(root, indexPath string, active *baseline.Baseline, tolerateLineEndings bool) (map[string]baseline.Fingerprint, error) {
	result := map[string]baseline.Fingerprint{}
	if active == nil {
		return result, nil
	}
	set, err := cognition.Load(root, indexPath)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_cognition_layout_invalid: %w", err)
	}
	if set.LayoutMode != cognition.LayoutVolumesV1 {
		return result, nil
	}
	for _, id := range set.DeclaredOrder {
		asset := set.Volumes[id]
		if asset == nil || asset.State != cognition.AssetPresent {
			continue
		}
		stored, exists := active.Files[asset.Descriptor.Path]
		if !exists {
			continue
		}
		current, hashErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(asset.Descriptor.Path)))
		if hashErr != nil {
			return nil, fmt.Errorf("managed_scope_formal_volume_baseline_drift: %s", asset.Descriptor.Path)
		}
		// A Volume rewritten only in its line endings is the difference team
		// policy already calls equivalent, so it is not Baseline drift here
		// either. EquivalentFingerprints is the single entry point for that
		// judgement and degrades to raw SHA when either side lacks a
		// normalized digest.
		if equal, _ := baseline.EquivalentFingerprints(stored, current, tolerateLineEndings); !equal {
			return nil, fmt.Errorf("managed_scope_formal_volume_baseline_drift: %s", asset.Descriptor.Path)
		}
		// A Volume's record is a guard, never Observe evidence, so the role it
		// carries is index however it was recorded; a rule once could record
		// observe there (#158), and the next Apply writes the role back.
		stored.Role = machinecontract.ScopeRoleIndex
		result[asset.Descriptor.Path] = stored
	}
	storedRoot, rootManaged := active.Files[indexPath]
	if !rootManaged {
		return result, nil
	}
	currentRoot, hashErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(indexPath)))
	if hashErr != nil {
		return nil, fmt.Errorf("managed_scope_formal_volume_baseline_drift: %s", indexPath)
	}
	if equal, _ := baseline.EquivalentFingerprints(storedRoot, currentRoot, tolerateLineEndings); equal {
		storedRoot.Role = machinecontract.ScopeRoleIndex
		result[indexPath] = storedRoot
		return result, nil
	}
	if !legacyDatabaseBootstrapRootAdvance(set, active, indexPath, storedRoot) {
		return nil, fmt.Errorf("managed_scope_formal_volume_baseline_drift: %s", indexPath)
	}
	currentRoot.Role = machinecontract.ScopeRoleIndex
	result[indexPath] = currentRoot
	return result, nil
}

func legacyDatabaseBootstrapRootAdvance(set *cognition.Set, active *baseline.Baseline, indexPath string, storedRoot baseline.Fingerprint) bool {
	if set == nil || active == nil || set.LayoutMode != cognition.LayoutVolumesV1 || set.Root.State != cognition.AssetPresent {
		return false
	}
	database := set.Volumes[cognition.ScopeDatabase]
	if database == nil || database.State != cognition.AssetPresent || database.Descriptor.ID != cognition.ScopeDatabase ||
		database.Descriptor.Kind != cognition.ScopeDatabase || database.Descriptor.Path != "aoci.database.txt" ||
		database.Descriptor.FormatVersion != "table-fras-v2" || database.Descriptor.State != machinecontract.CognitionVolumeEnabled ||
		len(database.Descriptor.DependsOn) != 1 || database.Descriptor.DependsOn[0] != cognition.ScopeMeta {
		return false
	}
	databaseBaseline, exists := active.Files[database.Descriptor.Path]
	if !exists || databaseBaseline.SHA256 != database.SHA256 {
		return false
	}
	separator := "\n"
	if bytes.Contains(set.Root.Raw, []byte("\r\n")) {
		separator = "\r\n"
	}
	descriptor := "#Volume: id=database kind=database path=aoci.database.txt format=table-fras-v2 depends=meta state=enabled"
	parts := bytes.Split(set.Root.Raw, []byte(separator))
	descriptorIndex := -1
	for index, part := range parts {
		if string(part) != descriptor {
			continue
		}
		if descriptorIndex >= 0 {
			return false
		}
		descriptorIndex = index
	}
	if descriptorIndex < 0 {
		return false
	}
	preimageParts := append([][]byte{}, parts[:descriptorIndex]...)
	preimageParts = append(preimageParts, parts[descriptorIndex+1:]...)
	preimage := bytes.Join(preimageParts, []byte(separator))
	if baseline.HashBytes(indexPath, preimage).SHA256 != storedRoot.SHA256 {
		return false
	}
	replayed, err := replayLegacyDatabaseDescriptor(preimage)
	return err == nil && bytes.Equal(replayed, set.Root.Raw)
}

// replayLegacyDatabaseDescriptor intentionally mirrors the historical
// Database Bootstrap insertion algorithm. Compatibility is granted only when
// that exact transition reproduces the live Root bytes; moving the canonical
// line elsewhere is not treated as an old transaction postimage.
func replayLegacyDatabaseDescriptor(root []byte) ([]byte, error) {
	text := string(root)
	const descriptor = "#Volume: id=database kind=database path=aoci.database.txt format=table-fras-v2 depends=meta state=enabled"
	if strings.Contains(text, "id=database") || strings.Contains(text, descriptor) {
		return nil, errors.New("database descriptor conflict")
	}
	separator := "\n"
	if strings.Contains(text, "\r\n") {
		separator = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	insert := -1
	for index, line := range lines {
		if strings.HasPrefix(line, "#Volume:") {
			insert = index + 1
		}
	}
	if insert < 0 {
		return nil, errors.New("root descriptors missing")
	}
	lines = append(lines, "")
	copy(lines[insert+1:], lines[insert:])
	lines[insert] = descriptor
	return []byte(strings.Join(lines, separator)), nil
}

func validateSourcesPresent(root string, active *baseline.Baseline, desired map[string]string) error {
	for rel := range active.Files {
		if _, exists := desired[rel]; exists {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); errors.Is(err, os.ErrNotExist) {
			// A missing previously indexed source is a valid index-to-exclude
			// transition. The mandatory Entry disposition and human-approved
			// transaction below preserve its semantic and governance boundary.
			continue
		} else if err != nil {
			return fmt.Errorf("managed_scope_source_unreadable: %s", rel)
		}
	}
	return nil
}

// vanishedPaths names the governed paths the Safe Inventory could not find on
// disk. They are still evaluated -- Git still tracks them -- so they remain in
// the role map and would otherwise be indistinguishable from a deliberate
// exclusion.
func vanishedPaths(evaluation *managedscope.Evaluation) map[string]bool {
	result := map[string]bool{}
	if evaluation == nil {
		return result
	}
	for _, item := range evaluation.Exclude {
		if item.SafetyStatus == afs.SafetyUnsafe {
			result[item.Path] = true
		}
	}
	return result
}

// ObservedEvidenceReviewRequiredError is Build's refusal when the plan moves
// Observe evidence nobody has reviewed. Its text is the machine token every
// caller matched before it carried the paths; the paths let a caller that may
// record the review (scope activate --reviewed-by) resubmit the same plan with
// the review the planner computed, never one it guessed.
type ObservedEvidenceReviewRequiredError struct {
	Paths []string
}

func (e *ObservedEvidenceReviewRequiredError) Error() string {
	return "observed_evidence_review_required"
}

func observedEvidenceChanges(active *baseline.Baseline, desired map[string]baseline.Fingerprint, roles map[string]string, vanished map[string]bool, policyAligned bool, tolerateLineEndings bool) []string {
	changes := []string{}
	for path, fingerprint := range desired {
		if roles[path] != machinecontract.ScopeRoleObserve {
			continue
		}
		old, exists := active.Files[path]
		if exists && baseline.EffectiveRole(old) == machinecontract.ScopeRoleObserve {
			// Observe watches a fingerprint, and team policy already decides which
			// differences count. Ordinary drift detection routes this same question
			// through EquivalentFingerprints, so a line-ending rewrite must not
			// become review debt only when a Scope Change happens to look.
			if equal, _ := baseline.EquivalentFingerprints(old, fingerprint, tolerateLineEndings); !equal {
				changes = append(changes, path)
			}
			continue
		}
		// A new observe path is evidence drift only while the active policy is
		// unchanged. During a policy transition it is an explicit Scope Add and
		// its initial fingerprint is reviewed as part of that Plan.
		if policyAligned {
			changes = append(changes, path)
		}
	}
	for path, old := range active.Files {
		if baseline.EffectiveRole(old) != machinecontract.ScopeRoleObserve {
			continue
		}
		// Presence in roles is what separates "reclassified by policy" from
		// "gone": a deliberate Observe-to-Exclude transition keeps the path in
		// roles and is reviewed by the Plan itself, while a vanished path is not
		// there at all. A file deleted from the worktree but still tracked by Git
		// fell between those two: the Safe Inventory evaluates it as an unsafe
		// filesystem object, so it stayed in roles and read as reclassified. It is
		// gone, and status always said so -- the two lists could then never match
		// and scope acknowledge refused forever, naming neither path. An aligned
		// policy can also retain an old Observe fingerprint for a now-excluded
		// path; status reports that as removed, so review must cover it too.
		_, governed := roles[path]
		if !governed || vanished[path] || (policyAligned && roles[path] == machinecontract.ScopeRoleExclude) {
			changes = append(changes, path)
		}
	}
	sort.Strings(changes)
	return deduplicate(changes)
}

func observeOnlyProjection(
	active *baseline.Baseline,
	desired map[string]baseline.Fingerprint,
	roles map[string]string,
) (map[string]baseline.Fingerprint, map[string]string) {
	projected := cloneFingerprints(active.Files)
	projectedRoles := baselineRoles(active)
	for path, fingerprint := range desired {
		if roles[path] != machinecontract.ScopeRoleObserve {
			continue
		}
		projected[path] = fingerprint
		projectedRoles[path] = machinecontract.ScopeRoleObserve
	}
	for path, fingerprint := range active.Files {
		if baseline.EffectiveRole(fingerprint) == machinecontract.ScopeRoleObserve &&
			roles[path] != machinecontract.ScopeRoleObserve {
			delete(projected, path)
			delete(projectedRoles, path)
		}
	}
	return projected, projectedRoles
}

func isObserveReviewOnly(candidates CandidateSet) bool {
	return candidates.ObserveReview != nil && len(candidates.Entries) == 0 &&
		len(candidates.Dispositions) == 0 && candidates.Header == nil && candidates.Curation == nil &&
		candidates.SafetyApproval == nil
}

func equalSortedPaths(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func unionRolePaths(left, right map[string]string) []string {
	seen := map[string]bool{}
	for path := range left {
		seen[path] = true
	}
	for path := range right {
		seen[path] = true
	}
	result := make([]string, 0, len(seen))
	for path := range seen {
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func appendRoleDelta(plan *Plan, rel, oldRole, newRole, sha string) {
	oldObject := ScopeObject{Path: rel, Role: oldRole, SourceSHA256: sha}
	newObject := ScopeObject{Path: rel, Role: newRole, SourceSHA256: sha}
	switch oldRole {
	case machinecontract.ScopeRoleIndex:
		plan.IndexRemoved = append(plan.IndexRemoved, oldObject)
	case machinecontract.ScopeRoleObserve:
		plan.ObserveRemoved = append(plan.ObserveRemoved, oldObject)
	case machinecontract.ScopeRoleExclude:
		plan.ExcludeRemoved = append(plan.ExcludeRemoved, oldObject)
	}
	switch newRole {
	case machinecontract.ScopeRoleIndex:
		plan.IndexAdded = append(plan.IndexAdded, newObject)
	case machinecontract.ScopeRoleObserve:
		plan.ObserveAdded = append(plan.ObserveAdded, newObject)
	case machinecontract.ScopeRoleExclude:
		plan.ExcludeAdded = append(plan.ExcludeAdded, newObject)
	}
}

// rejectVolumesEntryCandidates refuses the parts of a candidate set that only a
// Legacy index document can consume. The refusal names what was carried and the
// path that does author Entries, so the rule is learned from the error rather
// than from this package.
func rejectVolumesEntryCandidates(candidates CandidateSet) error {
	carried := []string{}
	if n := len(candidates.Entries); n != 0 {
		carried = append(carried, fmt.Sprintf("%d entries", n))
	}
	if n := len(candidates.Dispositions); n != 0 {
		carried = append(carried, fmt.Sprintf("%d dispositions", n))
	}
	if candidates.Header != nil {
		carried = append(carried, "a header candidate")
	}
	if len(carried) == 0 {
		return nil
	}
	return fmt.Errorf("managed_scope_volumes_entry_candidates_unsupported: %s "+
		"(cognition-volumes/v1 authors Entries only through aoci_maintain and aoci_update_entry; "+
		"submit the policy change with entries [] and dispositions [] and no header, "+
		"then let Maintain resolve the sources it reports)", strings.Join(carried, ", "))
}

func candidateMap(values []EntryCandidate) (map[string]EntryCandidate, error) {
	result := map[string]EntryCandidate{}
	ids := map[string]bool{}
	for position, value := range values {
		if reason := entryCandidateDefect(value, ids); reason != "" {
			return nil, fmt.Errorf("managed_scope_entry_candidate_invalid: %s (entries[%d]: %s)", value.Path, position, reason)
		}
		if _, exists := result[value.Path]; exists {
			return nil, fmt.Errorf("managed_scope_entry_candidate_duplicate: %s (entries[%d]: path repeats an earlier candidate)", value.Path, position)
		}
		ids[value.CandidateID] = true
		result[value.Path] = value
	}
	return result, nil
}

// entryCandidateDefect names the first binding field that disqualifies a
// candidate, in the words of the JSON contract, so a rejected set can be
// repaired without reading the validator.
func entryCandidateDefect(value EntryCandidate, ids map[string]bool) string {
	if value.Path == "" {
		return "path is empty"
	}
	if rel, err := afs.NormalizeRelPath(value.Path); err != nil || rel != value.Path {
		return "path must be the normalized repository-relative path with forward slashes"
	}
	if value.CandidateID == "" {
		return "candidate_id is empty; every candidate needs a non-empty candidate_id that is unique within the set"
	}
	if ids[value.CandidateID] {
		return "candidate_id repeats an earlier candidate; candidate_id must be unique within the set"
	}
	if value.ReviewStatus != ReviewStatusReviewed {
		return fmt.Sprintf("review_status must be %q", ReviewStatusReviewed)
	}
	return ""
}

func dispositionMap(values []EntryDisposition) (map[string]EntryDisposition, error) {
	result := map[string]EntryDisposition{}
	for position, value := range values {
		if reason := dispositionDefect(value); reason != "" {
			return nil, fmt.Errorf("scope_entry_disposition_invalid: %s (dispositions[%d]: %s)", value.SourcePath, position, reason)
		}
		if _, exists := result[value.SourcePath]; exists {
			return nil, fmt.Errorf("scope_entry_disposition_duplicate: %s (dispositions[%d]: source_path repeats an earlier disposition)", value.SourcePath, position)
		}
		result[value.SourcePath] = value
	}
	return result, nil
}

// dispositionDefect names the first binding field that disqualifies a
// disposition, in the words of the JSON contract.
func dispositionDefect(value EntryDisposition) string {
	if value.Version != machinecontract.ScopeEntryDispositionV1 {
		return fmt.Sprintf("version must be %q", machinecontract.ScopeEntryDispositionV1)
	}
	if value.SourcePath == "" {
		return "source_path is empty"
	}
	if value.CurrentEntrySHA256 == "" {
		return "current_entry_sha256 is empty; it must be the SHA-256 of the current Entry line"
	}
	if value.UniqueSemantics == nil {
		return "unique_semantics must be present; an empty list is allowed, an omitted field is not"
	}
	if value.ReviewStatus != ReviewStatusReviewed {
		return fmt.Sprintf("review_status must be %q", ReviewStatusReviewed)
	}
	if value.Reviewer == "" {
		return "reviewer is empty"
	}
	return ""
}

func validateDisposition(value EntryDisposition, current *index.Entry, targetRole string,
	entries map[string]*index.Entry, candidates map[string]EntryCandidate, header *HeaderCandidate) error {
	if current == nil || value.CurrentEntrySHA256 != entrySHA(current.FullLine) || value.TargetRole != targetRole {
		return fmt.Errorf("scope_entry_disposition_binding_invalid: %s", value.SourcePath)
	}
	switch value.Disposition {
	case DispositionNoUniqueSemantics:
		if len(value.UniqueSemantics) != 0 || value.TargetEntry != "" {
			return fmt.Errorf("scope_entry_disposition_invalid: %s (disposition %q must carry no unique_semantics and no target_entry)",
				value.SourcePath, value.Disposition)
		}
	case DispositionTransferEntry, DispositionTransferSpec:
		if value.TargetEntry == "" || entries[value.TargetEntry] == nil {
			return fmt.Errorf("scope_entry_disposition_target_missing: %s", value.SourcePath)
		}
		if _, updated := candidates[value.TargetEntry]; !updated || len(value.UniqueSemantics) == 0 {
			return fmt.Errorf("scope_entry_disposition_transfer_candidate_required: %s", value.SourcePath)
		}
	case DispositionTransferHeader:
		if header == nil || header.ReviewStatus != ReviewStatusReviewed || len(value.UniqueSemantics) == 0 {
			return fmt.Errorf("scope_entry_disposition_header_candidate_required: %s", value.SourcePath)
		}
	case DispositionExplicitDrop:
		if len(value.UniqueSemantics) == 0 {
			return fmt.Errorf("scope_entry_disposition_drop_reason_required: %s", value.SourcePath)
		}
	case DispositionRetainIndex:
		return fmt.Errorf("scope_entry_disposition_requires_policy_revision: %s", value.SourcePath)
	default:
		return fmt.Errorf("scope_entry_disposition_kind_invalid: %s", value.SourcePath)
	}
	return nil
}

func validateEntryCandidate(root string, value EntryCandidate, policy cognitionbudget.Policy) error {
	line := index.StripFences(value.NewEntry)
	if line != value.NewEntry || index.HasError(index.ValidateEntryLine(value.Path, value.NewEntry)) {
		return fmt.Errorf("managed_scope_entry_candidate_format_invalid: %s", value.Path)
	}
	violations := cognitionbudget.ValidateEntry(value.NewEntry, policy)
	if len(violations) != 0 {
		return fmt.Errorf("entry_field_budget_exceeded: %s", value.Path)
	}
	for _, violation := range index.ValidateEntryRelations(root, value.Path, value.NewEntry) {
		if violation.Level == index.LevelError {
			return fmt.Errorf("managed_scope_entry_candidate_relation_invalid: %s", value.Path)
		}
	}
	return nil
}

func sortedCandidatePaths(values map[string]EntryCandidate) []string {
	result := make([]string, 0, len(values))
	for path := range values {
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func sortedEntryPaths(values map[string]*index.Entry) []string {
	result := make([]string, 0, len(values))
	for path := range values {
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func sortedFingerprintPaths(values map[string]baseline.Fingerprint) []string {
	result := make([]string, 0, len(values))
	for path := range values {
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func sortedRolePaths(values map[string]string) []string {
	result := make([]string, 0, len(values))
	for path := range values {
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func baselineDeltas(before, after map[string]baseline.Fingerprint) (added, removed, observeAdded, observeRemoved []ScopeObject) {
	added, removed, observeAdded, observeRemoved = []ScopeObject{}, []ScopeObject{}, []ScopeObject{}, []ScopeObject{}
	for _, path := range unionFingerprintPaths(before, after) {
		old, hadOld := before[path]
		newValue, hasNew := after[path]
		if !hadOld && hasNew {
			added = append(added, ScopeObject{Path: path, Role: baseline.EffectiveRole(newValue), SourceSHA256: newValue.SHA256})
		}
		if hadOld && !hasNew {
			removed = append(removed, ScopeObject{Path: path, Role: baseline.EffectiveRole(old), SourceSHA256: old.SHA256})
		}
		oldObserve := hadOld && baseline.EffectiveRole(old) == machinecontract.ScopeRoleObserve
		newObserve := hasNew && baseline.EffectiveRole(newValue) == machinecontract.ScopeRoleObserve
		if !oldObserve && newObserve {
			observeAdded = append(observeAdded, ScopeObject{Path: path, Role: machinecontract.ScopeRoleObserve, SourceSHA256: newValue.SHA256})
		}
		if oldObserve && !newObserve {
			observeRemoved = append(observeRemoved, ScopeObject{Path: path, Role: machinecontract.ScopeRoleObserve, SourceSHA256: old.SHA256})
		}
	}
	return
}

func unionFingerprintPaths(left, right map[string]baseline.Fingerprint) []string {
	seen := map[string]bool{}
	for path := range left {
		seen[path] = true
	}
	for path := range right {
		seen[path] = true
	}
	result := make([]string, 0, len(seen))
	for path := range seen {
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func managedScopeEvaluationsByPath(evaluation *managedscope.Evaluation) map[string]*managedscope.PathEvaluation {
	result := map[string]*managedscope.PathEvaluation{}
	if evaluation == nil {
		return result
	}
	for _, group := range [][]managedscope.PathEvaluation{evaluation.Index, evaluation.Observe, evaluation.Exclude} {
		for index := range group {
			item := group[index]
			copyItem := item
			result[item.Path] = &copyItem
		}
	}
	return result
}

// coverageAuthoringState reports how much cognition a role reduction would
// actually cost for one path.
//
// inInventory says whether the current Safe Inventory still sees the path. It
// distinguishes the two cases that both look like a missing Entry: a file that
// exists and simply has no Entry yet is real authoring debt being dropped,
// while a path that only survives as a stale Baseline record for a file already
// deleted from the tree carries no source and no Entry, so dropping it costs
// nothing. Excluded paths remain in the evaluation, so only a genuinely
// vanished file reports absent.
func coverageAuthoringState(path string, entries map[string]*index.Entry, old *baseline.Baseline, desired map[string]baseline.Fingerprint, inInventory bool, tolerateLineEndings bool) string {
	if entries[path] == nil {
		if !inInventory {
			return "absent"
		}
		return "missing"
	}
	if old == nil {
		return "unbaselined"
	}
	previous, exists := old.Files[path]
	if !exists {
		return "unbaselined"
	}
	if current, exists := desired[path]; exists {
		if equal, _ := baseline.EquivalentFingerprints(previous, current, tolerateLineEndings); !equal {
			return "stale"
		}
	}
	return "current"
}

func effectiveScopeSQuotas(root string, cfg *config.Config, beforeIndex, afterIndex []byte) (*index.SQuotaThresholds, *index.SQuotaThresholds) {
	if _, _, volumes := BudgetMeasure(root, cfg, beforeIndex); volumes {
		if set, err := cognition.Load(root, cfg.IndexPath); err == nil && set != nil {
			quota := index.ExtractSQuotaThresholds(string(set.Meta.Raw))
			return quota, quota
		}
	}
	return index.ExtractSQuotaThresholds(string(beforeIndex)), index.ExtractSQuotaThresholds(string(afterIndex))
}

func buildRisk(plan Plan, cfg *config.Config, old *baseline.Baseline, oldQuota, newQuota *index.SQuotaThresholds) Risk {
	thresholds := cfg.EffectiveManagedScope().ApprovalThresholds
	largeByPercent := plan.WholeIndexBefore.EntryCount > 0 &&
		len(plan.EntryRemoves)*100 >= plan.WholeIndexBefore.EntryCount*thresholds.EntryRemovalPercent
	risk := Risk{Level: "low", EntryRemovalCount: len(plan.EntryRemoves),
		EntryRemovalThreshold: thresholds.EntryRemovalCount, EntryRemovalPercentThreshold: thresholds.EntryRemovalPercent,
		LargeReduction: len(plan.EntryRemoves) >= thresholds.EntryRemovalCount || largeByPercent,
		HighRiskOptIn:  len(cfg.SafeInventoryHighRiskOptIn) > 0}
	if len(plan.CoverageReductions) > 0 {
		risk.CognitionCoverageReduction = true
		risk.CoverageReductionCount = len(plan.CoverageReductions)
		risk.P1++
		for _, reduction := range plan.CoverageReductions {
			if reduction.DecisionBasis == machinecontract.ScopeDecisionTransportConstraint {
				risk.TransportConstraintNotAllowed = true
				break
			}
		}
	}
	for _, item := range plan.EntryRemoves {
		if !strings.Contains(item.Path, "/") || strings.HasPrefix(item.Path, "cmd/") || strings.HasPrefix(item.Path, "internal/") {
			risk.RootOrPrimaryReduction = true
			break
		}
	}
	if old != nil && old.ManagedScope == nil {
		legacy := cognitionbudget.LegacyPolicy()
		legacyIdentity, _ := cognitionbudget.Identity(legacy)
		risk.BudgetPolicyChange = legacyIdentity != plan.NewBudgetPolicyIdentity
		risk.BudgetRelaxation = budgetRelaxedWithQuotas(legacy, cfg.EffectiveCognitionBudget(), oldQuota, newQuota)
	} else if old != nil && old.ManagedScope != nil && old.ManagedScope.BudgetPolicyIdentity != plan.NewBudgetPolicyIdentity {
		risk.BudgetPolicyChange = true
		if old.ManagedScope.BudgetPolicy == nil {
			// Older receipts carry only an identity, so direction cannot be proven.
			// Auto authorization fails closed until a reviewed migration records the
			// full applied policy.
			risk.BudgetRelaxation = true
		} else {
			risk.BudgetRelaxation = budgetRelaxedWithQuotas(*old.ManagedScope.BudgetPolicy, cfg.EffectiveCognitionBudget(), oldQuota, newQuota)
		}
	}
	risk.ApprovalPolicyRelaxation = approvalRelaxed(old, plan.AuthorizationPolicy.EffectiveMode)
	if risk.EntryRemovalCount > 0 || risk.LargeReduction || risk.RootOrPrimaryReduction || risk.HighRiskOptIn ||
		risk.BudgetPolicyChange || risk.BudgetRelaxation || risk.ApprovalPolicyRelaxation ||
		risk.CognitionCoverageReduction {
		risk.Level = "high"
	}
	return risk
}

// applyAuthorizationStrength orders the effective authorization modes, to prove the direction of a mode transition.
// off forbids Apply entirely, review requires a human confirmation, legacy confirms only on the high-risk surface, auto confirms nothing.
func applyAuthorizationStrength(mode string) int {
	switch mode {
	case machinecontract.ApplyAuthorizationOff:
		return 3
	case machinecontract.ApplyAuthorizationReview:
		return 2
	case machinecontract.ApplyAuthorizationLegacy:
		return 1
	case machinecontract.ApplyAuthorizationAuto:
		return 0
	}
	return -1
}

// approvalRelaxed judges whether this transaction is relaxing the governance posture itself.
//
// Authorization is given under the mode in effect, so "changing the mode" must be judged by the mode the previous receipt
// recorded, or the review→auto transition would approve itself under the new auto mode, lifting the team's review posture
// with nobody involved (review correction).
//
// Migration boundary (an explicit trade-off): when no managed receipt exists yet, or the receipt predates this field (left empty), the previous
// posture is unknowable and this place does not block retroactively; governance is flow control, not an operating-system boundary, and failing closed
// on every unknowable historical receipt would make the first transaction of every existing repository after an upgrade suddenly demand a human approval,
// a real cost for limited gain. The protection takes strict effect from the first receipt that recorded the mode, and the current transaction
// itself writes that field. Conversely, an unrecognizable mode in a receipt is tampering or a future format,
// the direction cannot be proven, and it fails closed.
func approvalRelaxed(old *baseline.Baseline, effectiveMode string) bool {
	if old == nil || old.ManagedScope == nil {
		return false
	}
	previous := old.ManagedScope.ApplyAuthorizationMode
	if previous == "" {
		return false
	}
	previousStrength := applyAuthorizationStrength(previous)
	currentStrength := applyAuthorizationStrength(effectiveMode)
	if previousStrength < 0 || currentStrength < 0 {
		return true
	}
	return currentStrength < previousStrength
}

func budgetRelaxed(oldPolicy, newPolicy cognitionbudget.Policy) bool {
	return budgetRelaxedWithQuotas(oldPolicy, newPolicy, nil, nil)
}

func budgetRelaxedWithQuotas(oldPolicy, newPolicy cognitionbudget.Policy, oldQuota, newQuota *index.SQuotaThresholds) bool {
	if oldPolicy.Mode == machinecontract.BudgetModeEnforce && newPolicy.Mode == machinecontract.BudgetModeObserve {
		return true
	}
	if newPolicy.WholeIndex.TargetTokens > oldPolicy.WholeIndex.TargetTokens ||
		newPolicy.WholeIndex.WarningTokens > oldPolicy.WholeIndex.WarningTokens ||
		newPolicy.WholeIndex.MaxTokens > oldPolicy.WholeIndex.MaxTokens {
		return true
	}
	if !oldPolicy.IsV2() && !newPolicy.IsV2() {
		for importance := 1; importance <= 9; importance++ {
			oldR, oldROK := cognitionbudget.LimitFor(oldPolicy.R, importance)
			newR, newROK := cognitionbudget.LimitFor(newPolicy.R, importance)
			oldS, oldSOK := cognitionbudget.LimitFor(oldPolicy.S, importance)
			newS, newSOK := cognitionbudget.LimitFor(newPolicy.S, importance)
			if !oldROK || !newROK || !oldSOK || !newSOK || newR.MaxTokens > oldR.MaxTokens || newS.MaxTokens > oldS.MaxTokens {
				return true
			}
		}
		return false
	}
	// Cross-version comparisons (v1 <-> v2) must compare each version's actual
	// effective limits: v1 honors the repository's Meta #S quota while v2
	// ignores it (handled inside EffectiveFieldLimits).
	oldEff, oldErr := cognitionbudget.EffectiveFieldLimits(oldPolicy, oldQuota)
	newEff, newErr := cognitionbudget.EffectiveFieldLimits(newPolicy, newQuota)
	if oldErr != nil || newErr != nil {
		return true
	}
	for importance := 1; importance <= 9; importance++ {
		for _, pair := range []struct {
			oldBands, newBands []cognitionbudget.FieldLimitBand
		}{
			{oldEff.F, newEff.F},
			{oldEff.R, newEff.R},
			{oldEff.S, newEff.S},
		} {
			oldB, oldOK := cognitionbudget.LimitForFieldBand(pair.oldBands, importance)
			newB, newOK := cognitionbudget.LimitForFieldBand(pair.newBands, importance)
			if !oldOK || !newOK || newB.MaxRunes > oldB.MaxRunes || newB.MaxBytes > oldB.MaxBytes {
				return true
			}
		}
	}
	return false
}

func formalImage(path string, before, after []byte) FormalImage {
	return FormalImage{Path: path, PreimageState: "present", PreimageSHA256: digestBytes(before),
		PostimageSHA256: digestBytes(after), PostimageBytes: append([]byte{}, after...)}
}

func cloneFingerprints(source map[string]baseline.Fingerprint) map[string]baseline.Fingerprint {
	result := make(map[string]baseline.Fingerprint, len(source))
	for path, value := range source {
		result[path] = value
	}
	return result
}

func cloneBudgetPolicy(source cognitionbudget.Policy) *cognitionbudget.Policy {
	result := cognitionbudget.Clone(source)
	return &result
}

func cloneDatabaseBindings(source *baseline.DatabaseCognitionBindings) *baseline.DatabaseCognitionBindings {
	if source == nil {
		return nil
	}
	result := *source
	result.Entries = append([]baseline.DatabaseCognitionBinding{}, source.Entries...)
	return &result
}

func activePolicyIdentity(value *baseline.Baseline) string {
	if value != nil && value.ManagedScope != nil {
		return value.ManagedScope.PolicyIdentity
	}
	identity, _ := managedscope.Identity(managedscope.LegacyPolicy())
	return identity
}

func safetyApprovalDigest(value *SafetyApproval) string {
	if value == nil {
		return ""
	}
	return value.ApprovalDigest
}

func validateSafetyApproval(policyIdentity string, configured []string, approval *SafetyApproval) error {
	paths := append([]string{}, configured...)
	sort.Strings(paths)
	paths = deduplicate(paths)
	if len(paths) == 0 {
		return nil
	}
	if approval == nil || approval.Version != machinecontract.ManagedScopeSafetyApprovalV1 ||
		approval.PolicyIdentity != policyIdentity || approval.Mechanism != "human_tty_exact_path_confirmation" ||
		!cognitiontxn.ValidAuditActor(approval.Actor) || !equalSortedPaths(approval.ExactPaths, paths) {
		return fmt.Errorf("managed_scope_high_risk_read_approval_required")
	}
	want, err := safetyApprovalIdentity(*approval)
	if err != nil || want != approval.ApprovalDigest {
		return fmt.Errorf("managed_scope_high_risk_read_approval_invalid")
	}
	return nil
}

func NewSafetyApproval(policyIdentity string, exactPaths []string, actor, approvedAt string) (*SafetyApproval, error) {
	parsed, err := time.Parse(time.RFC3339, approvedAt)
	paths := append([]string{}, exactPaths...)
	sort.Strings(paths)
	paths = deduplicate(paths)
	if err != nil || parsed.Location() != time.UTC || !cognitiontxn.ValidAuditActor(actor) || len(paths) == 0 || len(policyIdentity) != 64 {
		return nil, fmt.Errorf("managed_scope_safety_approval_input_invalid")
	}
	for _, path := range paths {
		if normalized, normalizeErr := afs.NormalizeRelPath(path); normalizeErr != nil || normalized != path {
			return nil, fmt.Errorf("managed_scope_safety_approval_path_invalid")
		}
	}
	approval := &SafetyApproval{Version: machinecontract.ManagedScopeSafetyApprovalV1, PolicyIdentity: policyIdentity,
		ExactPaths: paths, Actor: actor, Mechanism: "human_tty_exact_path_confirmation", ApprovedAt: approvedAt}
	approval.ApprovalDigest, err = safetyApprovalIdentity(*approval)
	return approval, err
}

func safetyApprovalIdentity(value SafetyApproval) (string, error) {
	value.ApprovalDigest = ""
	return digestJSON(value)
}

func activeBudgetIdentity(value *baseline.Baseline) string {
	if value != nil && value.ManagedScope != nil {
		return value.ManagedScope.BudgetPolicyIdentity
	}
	return ""
}

func readSafeGitFile(path string) ([]byte, error) {
	file, _, err := afs.OpenRegularFileNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, 4<<20))
}

func repositoryIdentity(root string) string {
	head, err := readSafeGitFile(filepath.Join(root, ".git", "HEAD"))
	if err != nil {
		return digestStrings([]string{"non-git", filepath.Clean(root)})
	}
	value := strings.TrimSpace(string(head))
	if strings.HasPrefix(value, "ref: ") {
		ref := strings.TrimSpace(strings.TrimPrefix(value, "ref: "))
		if normRef, normErr := afs.NormalizeRelPath(ref); normErr == nil {
			if resolved, readErr := readSafeGitFile(filepath.Join(root, ".git", filepath.FromSlash(normRef))); readErr == nil {
				value = strings.TrimSpace(string(resolved))
			} else if packed, packedErr := readSafeGitFile(filepath.Join(root, ".git", "packed-refs")); packedErr == nil {
				for _, line := range strings.Split(string(packed), "\n") {
					fields := strings.Fields(line)
					if len(fields) == 2 && fields[1] == ref {
						value = fields[0]
						break
					}
				}
			}
		}
	}
	return digestStrings([]string{"git", value})
}

func entrySHA(line string) string    { return digestBytes([]byte(strings.TrimSpace(line))) }
func digestBytes(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func digestStrings(values []string) string {
	hash := sha256.New()
	for _, value := range values {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}
func digestJSON(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return digestBytes(data), nil
}
func planIdentity(value Plan) (string, error) {
	value.PlanID, value.ConfirmationPhrase, value.PreparedAt = "", "", ""
	return digestJSON(value)
}
func previewIdentity(value Preview) (string, error) {
	value.PreviewID, value.EnvelopeDigest = "", ""
	value.Plan.PreparedAt = ""
	return digestJSON(value)
}
func deduplicate(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if len(result) == 0 || result[len(result)-1] != value {
			result = append(result, value)
		}
	}
	return result
}

func Encode(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func DecodeCandidateSet(data []byte) (*CandidateSet, error) {
	var value CandidateSet
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("managed_scope_candidate_set_invalid")
	}
	normalized, err := normalizeCandidateSet(value)
	if err != nil {
		return nil, err
	}
	return &normalized, nil
}

func DecodeSafetyApproval(data []byte) (*SafetyApproval, error) {
	var value SafetyApproval
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil || value.Version != machinecontract.ManagedScopeSafetyApprovalV1 {
		return nil, fmt.Errorf("managed_scope_safety_approval_invalid")
	}
	want, err := safetyApprovalIdentity(value)
	if err != nil || want != value.ApprovalDigest || !cognitiontxn.ValidAuditActor(value.Actor) {
		return nil, fmt.Errorf("managed_scope_safety_approval_identity_invalid")
	}
	return &value, nil
}

func DecodePreview(data []byte) (*Preview, error) {
	var value Preview
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil || value.Version != machinecontract.ManagedScopeChangePreviewV2 ||
		value.EnvelopeVersion != machinecontract.ManagedScopeChangeEnvelopeV2 {
		return nil, fmt.Errorf("managed_scope_preview_invalid")
	}
	want, err := previewIdentity(value)
	if err != nil || value.PreviewID != want || value.EnvelopeDigest != want || value.Plan.Version != machinecontract.ManagedScopeChangePlanV2 {
		return nil, fmt.Errorf("managed_scope_preview_identity_invalid")
	}
	for _, image := range formalImages(&value) {
		if image.PostimageSHA256 != digestBytes(image.PostimageBytes) {
			return nil, fmt.Errorf("managed_scope_postimage_identity_invalid: %s", image.Path)
		}
	}
	return &value, nil
}

func formalImages(value *Preview) []FormalImage {
	result := []FormalImage{value.IndexPostimage, value.ConfigPostimage}
	if value.CurationPostimage != nil {
		result = append(result, *value.CurationPostimage)
	}
	result = append(result, value.BaselinePostimage)
	return result
}

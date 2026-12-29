package mcptools

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

// codeBatchLimit is the number of Code candidates one Maintain asks the model to author: the team configuration
// code_cognition_batch_entries, or the machine default when unset. It decides how the plan is cut into batches and
// the candidate volume of a Maintain response; the wire ceiling one call may carry is still EntriesBatchMaxItems.
func codeBatchLimit(cfg *config.Config) int {
	return cfg.CodeCognitionBatchLimit()
}

var (
	// beforeVolumeBatchCommitLocked runs once the write lock is held, before
	// any locked check; tests change the repository there as a session that
	// wrote while this batch waited for the lock.
	beforeVolumeBatchCommitLocked = func(string) {}
	saveVolumeGovernanceReceipt   = saveCompletedEntriesGovernanceReceipt
	ensureVolumeLedger            = func(root string, enabled bool, event ledger.Event) error {
		if !enabled {
			return nil
		}
		return cognitiontxn.EnsureLedgerForRecovery(root, true, event)
	}
)

type cognitionVolumeWriteTarget struct {
	VolumeID   string
	Path       string
	CurrentSHA string
	PreSHA     string
	PostSHA    string
	PostRaw    []byte
}

type committedManagedSnapshot struct {
	managed              *managedstate.State
	businessSourceSHA256 string
	rootSHA256           string
	metaSHA256           string
	codeSHA256           string
	databaseSHA256       string
	baselineSHA256       string
	configSHA256         string
	curationSHA256       string
	curationExclusions   []string
	treeStateSHA256      string
	treeSkipDirs         map[string]bool
}

type cognitionVolumeBatchPlan struct {
	targets                 []cognitionVolumeWriteTarget
	unchangedGuards         []atomicBatchRecoveryGuard
	volumePaths             []string
	removedCodePaths        []string
	sourceFingerprints      map[string]baseline.Fingerprint
	recovery                *atomicBatchRecovery
	allPost                 bool
	formalWritesStarted     bool
	databaseBindings        []baseline.DatabaseCognitionBinding
	databaseReceipt         *dbcognition.Receipt
	codeReceipt             *codebatch.Receipt
	lockedReplayProven      bool
	alreadyApplied          bool
	preflightDirs           []preflightDirEntry
	lockedManaged           *managedstate.State
	lockedBusinessSourceSHA string
	lockedPrewriteValidated bool
	committedSnapshot       *committedManagedSnapshot
}

func planCognitionVolumeUpdates(
	root string,
	loaded *cognitionRepoCtx,
	normalized []normalizedAtomicItem,
	start time.Time,
	dryRun bool,
	explicit explicitVolumeBatchIDs,
) (*atomicBatchPlan, *Fail) {
	return planCognitionVolumeUpdatesMode(root, loaded, normalized, start, dryRun, explicit, false)
}

// A Code batch of creates and/or updates (no removals) needs just the formal
// identities and the desired policy for its optimistic receipt check. Both
// normal commits and Baseline-only reconciliations still assess the live tree
// and verify every target's Index role under .aoci/lock before publishing.
func deferredBatchPolicyIdentity(root string, loaded *cognitionRepoCtx, issued codebatch.Receipt) string {
	asset := loaded.set.Volumes[cognition.ScopeCode]
	if asset == nil || asset.Descriptor.State == machinecontract.CognitionVolumeDisabled ||
		loaded.bl == nil || loaded.bl.ManagedScope == nil || len(issued.Targets) == 0 {
		return ""
	}
	for _, target := range issued.Targets {
		if target.Change != cognition.ImpactChangeCreate && target.Change != cognition.ImpactChangeUpdate {
			return ""
		}
	}
	excluded, err := managedstate.CurationExclusions(root, loaded.cfg, loaded.bl)
	if err != nil {
		return ""
	}
	policy, err := managedscope.DesiredPolicyIdentity(loaded.cfg.EffectiveManagedScope(), managedscope.BuildOptions{
		WalkOptions: loaded.cfg.WalkOptions(), CurationExclude: excluded,
	})
	if err != nil || policy != loaded.bl.ManagedScope.PolicyIdentity {
		return ""
	}
	return policy
}

// deferredInventoryAdmissible says whether a Code submission may skip the
// pre-lock assessment. Lone batches and parallel siblings whose targets are
// creates and/or updates qualify; previews, locked replans, recoveries,
// Database batches, and batches carrying orphan removals keep their pre-lock
// assessment.
func deferredInventoryAdmissible(issued codebatch.Receipt, dryRun, underLock, recovering, database, codeOnly bool) bool {
	if dryRun || underLock || recovering || database || !codeOnly || len(issued.Targets) == 0 {
		return false
	}
	for _, target := range issued.Targets {
		if target.Change != cognition.ImpactChangeCreate && target.Change != cognition.ImpactChangeUpdate {
			return false
		}
	}
	return true
}

// codePathInIndexRole reports whether path still belongs to the current
// writable Index role in the already-computed managed state (no second
// inventory scan). Under recurse_submodules, a submodule that loses its .git
// entry leaves its files on disk with unchanged bytes and unchanged
// PolicyIdentity, yet the inventory drops it back to a git_submodule boundary
// so its files no longer hold the Index role.
func codePathInIndexRole(managed *managedstate.State, path string) bool {
	if managed == nil || managed.ScopeChangeRequired {
		return false
	}
	fp, ok := managed.Snapshot[path]
	if !ok {
		return false
	}
	if !managed.Legacy && fp.Role != machinecontract.ScopeRoleIndex {
		return false
	}
	return true
}

// codeTargetsInIndexRole reports whether every target of an issued Code batch
// still belongs to the current writable Index role in managed.
func codeTargetsInIndexRole(managed *managedstate.State, targets []codebatch.Target) bool {
	if managed == nil || managed.ScopeChangeRequired {
		return false
	}
	for _, target := range targets {
		if !codePathInIndexRole(managed, target.Path) {
			return false
		}
	}
	return true
}

// codeFingerprintsInIndexRole reports whether every non-removal Code source
// target of a compatibility single-entry write still holds the writable Index
// role in managed.
func codeFingerprintsInIndexRole(managed *managedstate.State, fingerprints map[string]baseline.Fingerprint) bool {
	if managed == nil || managed.ScopeChangeRequired {
		return false
	}
	for path := range fingerprints {
		if !codePathInIndexRole(managed, path) {
			return false
		}
	}
	return true
}

type preflightDirEntry struct {
	name    string
	hasGit  bool
	gitInfo os.FileInfo
}

// Capture the container's top-level directories and each direct child's .git
// Lstat identity. This distinguishes a new child or mutated child .git
// arriving during lock acquisition from a broken layout already present at
// planning time. It affects diagnostics only, never authorization.
func preflightDirectories(root string) []preflightDirEntry {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	dirs := []preflightDirEntry{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		item := preflightDirEntry{name: e.Name()}
		if info, statErr := os.Lstat(filepath.Join(root, e.Name(), ".git")); statErr == nil {
			_ = os.SameFile(info, info)
			item.hasGit = true
			item.gitInfo = info
		}
		dirs = append(dirs, item)
	}
	return dirs
}

func preflightDirectoriesEqual(before, after []preflightDirEntry) bool {
	if len(before) != len(after) {
		return false
	}
	for i := range before {
		a, b := before[i], after[i]
		if a.name != b.name || a.hasGit != b.hasGit {
			return false
		}
		if a.hasGit {
			if !os.SameFile(a.gitInfo, b.gitInfo) || a.gitInfo.Mode().Type() != b.gitInfo.Mode().Type() {
				return false
			}
			if a.gitInfo.Mode().IsRegular() && (a.gitInfo.Size() != b.gitInfo.Size() || !a.gitInfo.ModTime().Equal(b.gitInfo.ModTime())) {
				return false
			}
		}
	}
	return true
}

func planCognitionVolumeUpdatesMode(
	root string,
	loaded *cognitionRepoCtx,
	normalized []normalizedAtomicItem,
	start time.Time,
	dryRun bool,
	explicit explicitVolumeBatchIDs,
	underLock bool,
) (*atomicBatchPlan, *Fail) {
	explicitCodeBatchID := strings.ToLower(strings.TrimSpace(explicit.Code))
	explicitDatabaseBatchID := strings.ToLower(strings.TrimSpace(explicit.Database))
	if len(normalized) == 0 && explicitCodeBatchID == "" && explicitDatabaseBatchID == "" {
		return nil, &Fail{Code: errCrossVolumeWriteNotSupported, Msg: writeMessage("entry.volume.cross_write_not_supported")}
	}
	codeBatchID, databaseBatchID := explicitCodeBatchID, explicitDatabaseBatchID
	receiptMode := codeBatchID != "" || databaseBatchID != ""
	for _, item := range normalized {
		if item.candidateID == "" && item.batchID == "" {
			continue
		}
		if item.candidateID == "" || item.batchID == "" {
			kind := "candidate_id"
			if item.candidateID != "" {
				kind = "batch_id"
			}
			return nil, candidateBindingFail("candidate_batch_fields_invalid", item, kind, "the issued value", "empty")
		}
		switch {
		case item.rel != "":
			if codeBatchID != "" && codeBatchID != item.batchID {
				return nil, candidateBindingFail("code_candidate_batch_fields_invalid", item, "batch_id", codeBatchID, item.batchID)
			}
			codeBatchID = item.batchID
		case cognition.IsCanonicalDatabaseRef(item.objectRef):
			if databaseBatchID != "" && databaseBatchID != item.batchID {
				return nil, &Fail{Code: errBadArgs, Msg: "database_candidate_batch_fields_invalid"}
			}
			databaseBatchID = item.batchID
		default:
			return nil, &Fail{Code: errBadArgs, Msg: "candidate_batch_fields_invalid"}
		}
		receiptMode = true
	}
	ordered := append([]normalizedAtomicItem{}, normalized...)
	sort.Slice(ordered, func(i, j int) bool {
		return volumeItemIdentity(ordered[i]) < volumeItemIdentity(ordered[j])
	})
	var batchKey string
	var recovery *atomicBatchRecovery
	if len(ordered) > 0 {
		var recoveryErr error
		batchKey, recovery, recoveryErr = resolveBatchRecovery(root, loaded.set, ordered)
		if recoveryErr != nil && !os.IsNotExist(recoveryErr) {
			return nil, &Fail{Code: errInternal, Msg: mcpMessage("entries.recovery_receipt.invalid", localeSafeWriteDetail(recoveryErr.Error()))}
		}
	}
	var databaseReceipt *dbcognition.Receipt
	var codeReceipt *codebatch.Receipt
	var facts *volumegovernance.Facts
	lockedReplayProven := false
	var preflightDirs []preflightDirEntry
	if receiptMode {
		if len(normalized) > machinecontract.EntriesBatchMaxItems {
			return nil, &Fail{Code: errBadArgs, Msg: "cognition_candidate_batch_too_large"}
		}
		if codeBatchID != "" {
			submissions := make([]codebatch.Submission, 0, len(normalized))
			for _, item := range normalized {
				if item.rel == "" || item.remove {
					continue
				}
				switch {
				case item.candidateID == "":
					return nil, candidateBindingFail("code_candidate_batch_fields_invalid", item, "candidate_id", "the issued value", "empty")
				case item.batchID != codeBatchID:
					return nil, candidateBindingFail("code_candidate_batch_fields_invalid", item, "batch_id", codeBatchID, item.batchID)
				case !validRecoverySHA256(item.sourceSHA256):
					return nil, candidateBindingFail("code_candidate_batch_fields_invalid", item, "source_sha256",
						"64 lowercase hex characters from the issued candidate", item.sourceSHA256)
				}
				submissions = append(submissions, codebatch.Submission{CandidateIndex: item.originalCandidateIndex,
					ObjectRef: "code:" + item.rel, CandidateID: item.candidateID, SourceSHA256: item.sourceSHA256})
			}
			issued, loadErr := codebatch.LoadReceipt(root, codeBatchID)
			if loadErr == nil && (recovery == nil || recovery.archived) {
				if fail := checkOptimizationPass(root, issued); fail != nil {
					return nil, fail
				}
			}
			var policy string
			if loadErr == nil && deferredInventoryAdmissible(issued, dryRun, underLock, recovery != nil, databaseBatchID != "", len(normalized) == len(submissions)) {
				policy = deferredBatchPolicyIdentity(root, loaded, issued)
			}
			if policy != "" {
				preflightDirs = preflightDirectories(root)
			}
			var ids codebatch.ParallelIdentities
			var managed *managedstate.State
			if preflightDirs != nil {
				ids = parallelIdentities(loaded.set, policy)
			} else {
				var factsErr error
				facts, managed, factsErr = volumegovernance.AssessWithSnapshot(root, loaded.cfg, loaded.set)
				if factsErr != nil {
					return nil, &Fail{Code: errInternal, Msg: "code_candidate_governance_unavailable"}
				}
				ids = parallelIdentitiesOf(facts, loaded.set)
				if issued.LogicalPlan == "" {
					ids.CodeVolumePath, ids.CodeVolumeSHA256 = facts.Code.Path, facts.Code.SHA256
				}
			}
			allowPostimage := recovery != nil && recovery.Version == 4 && recovery.CodeBatchID == codeBatchID &&
				codeRecoveryPostimage(root, recovery)
			var receipt codebatch.Receipt
			var err error
			isParallelSibling := false
			if loadErr == nil && issued.LogicalPlan != "" {
				isParallelSibling = databaseBatchID == ""
				// A sibling of a parallel plan (L4): outside the lock, accepted when
				// the plan still holds and the current Code Volume is a state reached
				// by the plan; under the lock, ReplayProves requires the latest state.
				if underLock {
					receipt, _, err = codebatch.ValidateParallelSubmissionLatest(root, root, codeBatchID,
						ids, submissions, allowPostimage)
				} else {
					receipt, _, err = codebatch.ValidateParallelSubmission(root, root, codeBatchID,
						ids, submissions, allowPostimage)
				}
			} else {
				receipt, err = codebatch.ValidateSubmission(root, codeBatchID, ids.CompositeIdentity,
					ids.ScopePolicyIdentity, ids.CodeVolumePath, ids.CodeVolumeSHA256, submissions, allowPostimage)
			}
			if err != nil {
				if underLock && isParallelSibling && !allowPostimage && err.Error() == "code_candidate_batch_already_applied" {
					if plan, alreadyFail := planAlreadyAppliedParallelSiblingLocked(root, loaded, ordered, codeBatchID, ids, submissions, batchKey, start); plan != nil || alreadyFail != nil {
						return plan, alreadyFail
					}
				}
				var submissionErr *codebatch.SubmissionError
				if errors.As(err, &submissionErr) {
					findings := codeSubmissionRepairFindings(root, submissionErr)
					return nil, &Fail{Code: errCandidateInvalid, Msg: submissionErr.Error(),
						Findings: findings, Repairable: len(findings) > 0}
				}
				conflictKind := writeConflictNone
				parallelStale := false
				if errors.Is(err, codebatch.ErrPlanStale) || errors.Is(err, codebatch.ErrVolumePreimageStale) {
					conflictKind = writeConflictPlanStale
					parallelStale = isParallelSibling
				} else if strings.Contains(err.Error(), "code_candidate_batch_already_applied") {
					conflictKind = writeConflictPlanStale
				}
				return nil, &Fail{
					Code:                 errWriteConflict,
					Msg:                  localeSafeWriteDetail(err.Error()),
					Hint:                 writeMessage("entry.batch.hint.replan"),
					ConflictKind:         conflictKind,
					ParallelSiblingStale: parallelStale,
				}
			}
			if !allowPostimage && managed != nil && !codeTargetsInIndexRole(managed, receipt.Targets) {
				return nil, &Fail{
					Code:         errWriteConflict,
					Msg:          codebatch.ErrPlanStale.Error(),
					Hint:         writeMessage("entry.batch.hint.replan"),
					ConflictKind: writeConflictPlanStale,
				}
			}
			if isParallelSibling && underLock && !allowPostimage {
				lockedReplayProven = true
			}
			codeReceipt = &receipt
		}
		if databaseBatchID != "" {
			submissions := make([]dbcognition.Submission, 0, len(normalized))
			for _, item := range normalized {
				if item.rel != "" {
					continue
				}
				if !cognition.IsCanonicalDatabaseRef(item.objectRef) || item.sourceSHA256 != "" || item.candidateID == "" || item.batchID != databaseBatchID {
					return nil, &Fail{Code: errBadArgs, Msg: "database_candidate_batch_fields_invalid"}
				}
				submissions = append(submissions, dbcognition.Submission{ObjectRef: item.objectRef, CandidateID: item.candidateID})
			}
			receipt, err := dbcognition.ValidateSubmission(root, loaded.cfg.DatabaseSources, databaseBatchID, submissions)
			if err != nil {
				if recovery == nil || (recovery.Version != 3 && recovery.Version != 4) || recovery.DatabaseBatchID != databaseBatchID ||
					!databaseRecoveryPostimage(root, recovery) || !databaseRecoveryEvidenceCurrent(root, loaded.cfg.DatabaseSources, recovery) {
					var dbSubmissionErr *dbcognition.SubmissionError
					if errors.As(err, &dbSubmissionErr) {
						databaseAsset := loaded.set.Volumes[cognition.ScopeDatabase]
						if databaseAsset == nil || databaseAsset.Descriptor.Path != dbSubmissionErr.DatabaseVolumePath ||
							databaseAsset.SHA256 != dbSubmissionErr.DatabaseVolumeSHA256 {
							return nil, &Fail{Code: errWriteConflict, Msg: localeSafeWriteDetail("database_candidate_volume_stale"), Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
						}
						findings := databaseSubmissionRepairFindings(dbSubmissionErr)
						return nil, &Fail{Code: errCandidateInvalid, Msg: dbSubmissionErr.Error(),
							Findings: findings, Repairable: len(findings) > 0}
					}
					return nil, &Fail{Code: errWriteConflict, Msg: localeSafeWriteDetail(err.Error()), Hint: writeMessage("entry.batch.hint.replan")}
				}
			} else {
				databaseReceipt = &receipt
			}
		}
	} else if len(normalized) > machinecontract.EntriesBatchMaxItems {
		return nil, &Fail{Code: errBadArgs, Msg: "cognition_candidate_batch_too_large"}
	}
	if len(normalized) == 0 {
		return nil, &Fail{Code: errBadArgs, Msg: writeMessage("entry.batch.empty")}
	}
	// A removal is admitted only for a Code orphan the shared governance facts
	// report now: the same proof aoci_remove_entry demands, inside the batch.
	// A removal whose batch was cut after its Volume write has already
	// landed: the receipt of that write proves the postimage, the Entry is
	// gone as intended, and the same batch submitted again closes it.
	removalLanded := recovery != nil && recovery.Version == 4 && codeAssetInPostimage(root, recovery)
	landedRemovals := []normalizedAtomicItem{}
	if removalLanded {
		kept := make([]normalizedAtomicItem, 0, len(ordered))
		for _, item := range ordered {
			if item.remove && cognitionObjectByRef(loaded.set.Volumes[cognition.ScopeCode], "code:"+item.rel) == nil {
				landedRemovals = append(landedRemovals, item)
				continue
			}
			kept = append(kept, item)
		}
		ordered = kept
	}
	removalFindings := []cognition.RepairFinding{}
	for _, item := range ordered {
		if !item.remove {
			continue
		}
		if facts == nil {
			var factsErr error
			facts, factsErr = volumegovernance.Assess(root, loaded.cfg, loaded.set)
			if factsErr != nil {
				return nil, &Fail{Code: errInternal, Msg: "code_candidate_governance_unavailable"}
			}
		}
		if finding := removalRepairFinding(loaded.set, facts, item); finding != nil {
			removalFindings = append(removalFindings, *finding)
		}
	}
	if len(removalFindings) > 0 {
		return nil, &Fail{Code: errCandidateInvalid, Msg: "removal_target_not_orphan",
			Hint: writeMessage("entry.batch.hint.replan"), Findings: LocalizeRepairFindings(removalFindings), Repairable: true}
	}
	candidates := make([]cognition.ImpactCandidate, 0, len(ordered))
	volumes := map[string]bool{}
	for _, item := range ordered {
		if item.remove {
			candidates = append(candidates, cognition.ImpactCandidate{Change: cognition.ImpactChangeDelete,
				ObjectRef: "code:" + item.rel, VolumeID: cognition.ScopeCode, Path: item.rel,
				OriginalCandidateIndex: item.originalCandidateIndex})
			volumes[cognition.ScopeCode] = true
			continue
		}
		// A preview renders the proposed entry without writing, so it needs no
		// evidence binding: --help documents --source-sha256 as "required unless
		// --preview is used". A binding that is given is still checked.
		if !receiptMode && !validRecoverySHA256(item.sourceSHA256) && !(dryRun && item.sourceSHA256 == "") {
			return nil, &Fail{Code: errBadArgs, Msg: writeMessage("entry.write.mcp.source_binding_required", volumeItemIdentity(item)), Hint: writeMessage("entry.write.mcp.hint.source_binding")}
		}
		candidate := cognition.ImpactCandidate{
			Change:                 cognition.ImpactChangeUpdate,
			OriginalCandidateIndex: item.originalCandidateIndex,
		}
		switch {
		case item.rel != "":
			candidate.ObjectRef = "code:" + item.rel
			candidate.VolumeID = "code"
			candidate.Path = item.rel
			candidate.CanonicalLine = canonicalVolumeCandidateLine(item.rel, item.newEntry)
			if cognitionObjectByRef(loaded.set.Volumes["code"], candidate.ObjectRef) == nil {
				candidate.Change = cognition.ImpactChangeCreate
			}
			volumes["code"] = true
		case cognition.IsCanonicalDatabaseRef(item.objectRef):
			candidate.ObjectRef = item.objectRef
			candidate.VolumeID = "database"
			if databaseAsset := loaded.set.Volumes["database"]; databaseAsset != nil {
				candidate.Path = databaseAsset.Descriptor.Path
			}
			candidate.CanonicalLine = index.StripFences(item.newEntry)
			volumes["database"] = true
			if cognitionObjectByRef(loaded.set.Volumes["database"], item.objectRef) == nil {
				if !receiptMode {
					return nil, &Fail{Code: errBadArgs, Msg: "database_create_requires_candidate_receipt", Hint: writeMessage("entry.batch.hint.replan")}
				}
				candidate.Change = cognition.ImpactChangeCreate
			}
		default:
			return nil, &Fail{Code: errBadArgs, Msg: writeMessage("entry.batch.path_invalid", 1, item.objectRef, "object_ref must be a canonical Database table identity")}
		}
		candidates = append(candidates, candidate)
	}
	var envelope *cognitionChangeEnvelope
	var fail *Fail
	if len(candidates) == 0 && len(landedRemovals) > 0 {
		// Every item was a removal that already landed before a cut: there is
		// nothing for the impact to resolve, and the write it finishes is the
		// Code Volume the receipt names.
		envelope, fail = landedRemovalEnvelope(loaded.set, landedRemovals)
	} else {
		budgetPolicy := loaded.cfg.EffectiveCognitionBudget()
		envelope, fail = resolveCognitionChangeEnvelope(loaded.set, candidates, &budgetPolicy)
	}
	if fail == nil && len(landedRemovals) > 0 {
		keepLandedCodeParticipant(envelope)
	}
	if fail != nil {
		if receiptMode && fail.Code == errImpactResolutionFailed && strings.Contains(fail.Msg, "impact_candidate_") {
			fail.Code = errCandidateInvalid
		}
		if fail.Repairable && len(fail.Findings) > 0 {
			// The field budget is measured on each candidate below and on the
			// projection after that, both past this refusal, so a batch sent
			// back here for a form or length defect learned its budget
			// overruns only on the next submission (#168). Under v2, both gates
			// evaluate the exact same C-band table, so skip any budget finding
			// whose (CandidateIndex, Field) is already covered by a structural
			// length finding (fras_f/r/s_too_long).
			type findingSlot struct {
				candidate int
				field     string
			}
			covered := map[findingSlot]bool{}
			if loaded.cfg.EffectiveCognitionBudget().IsV2() {
				for _, existing := range fail.Findings {
					if volumegovernance.IsStructuralFRASFinding(existing.RuleCode) || volumegovernance.IsStructuralFRASFinding(existing.Code) {
						covered[findingSlot{candidate: existing.CandidateIndex, field: existing.Field}] = true
					}
				}
			}
			for _, extra := range LocalizeRepairFindings(batchBudgetRepairFindings(loaded, ordered)) {
				if covered[findingSlot{candidate: extra.CandidateIndex, field: extra.Field}] {
					continue
				}
				fail.Findings = append(fail.Findings, extra)
			}
			cognition.SortRepairFindings(fail.Findings)
		}
		return nil, fail
	}

	projected := map[string][]byte{}
	outcomes := make([]*UpdateOutcome, 0, len(ordered))
	rels := make([]string, 0, len(ordered))
	sourceFingerprints := map[string]baseline.Fingerprint{}
	databaseProjected, databaseActions, databaseFail := projectDatabaseCandidates(loaded.set.Volumes["database"], candidates)
	if databaseFail != nil {
		return nil, databaseFail
	}
	if databaseProjected != nil {
		projected["database"] = databaseProjected
	}
	var codeContext *repoCtx
	var codeEditor *index.BatchEditor
	codeEdited := false
	if volumes[cognition.ScopeCode] {
		codeContext = volumeCodeRepoContext(root, loaded)
		codeEditor = index.NewBatchEditor(codeContext.text, root)
	}
	for _, item := range landedRemovals {
		// Gone already: reported as removed, with nothing left to transform.
		outcomes = append(outcomes, &UpdateOutcome{Action: writeMessage("entry.write.action.remove"), Rel: item.rel, Removed: true})
		rels = append(rels, item.rel)
	}
	var repairs *Fail
	for itemIndex, item := range ordered {
		candidate := candidates[itemIndex]
		if item.remove {
			// The orphan's line goes by path, so a byte-identical twin in another
			// directory section stays, exactly as aoci_remove_entry removes it.
			object := cognitionObjectByRef(loaded.set.Volumes[cognition.ScopeCode], candidate.ObjectRef)
			if removeErr := codeEditor.RemoveForPath(item.rel, object.CanonicalLine); removeErr != nil {
				return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("remove.transform_failed", localeSafeWriteDetail(removeErr.Error()))}
			}
			codeEdited = true
			outcomes = append(outcomes, &UpdateOutcome{Action: writeMessage("entry.write.action.remove"), Rel: item.rel,
				Diff: renderEntryWriteDiff(object.CanonicalLine, ""), OldLine: object.CanonicalLine, Removed: true})
			rels = append(rels, item.rel)
			continue
		}
		if item.rel != "" {
			fingerprint, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(item.rel)))
			if err != nil || (fingerprint.SHA256 != item.sourceSHA256 && !(dryRun && item.sourceSHA256 == "")) {
				return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.source_conflict", "code:"+item.rel), Hint: writeMessage("entry.batch.hint.refresh_binding"), ConflictKind: writeConflictPlanStale}
			}
			sourceFingerprints[item.rel] = fingerprint
			outcome, _, itemFail := prepareUpdateEntryWithEditor(root, item.rel, item.newEntry, codeContext, codeEditor)
			if itemFail != nil {
				for index := range itemFail.Findings {
					if itemFail.Findings[index].CandidateIndex == 0 {
						itemFail.Findings[index].CandidateIndex = item.originalCandidateIndex
					}
				}
				if !itemFail.Repairable || len(itemFail.Findings) == 0 {
					return nil, itemFail
				}
				// A repairable candidate is recorded and the rest of the batch is
				// still validated against the projection without it, so one
				// repair_required response names every candidate the model has to
				// fix. Until v0.1.0-rc15 validation returned at the first one, and a
				// batch with three bad Entries cost three round trips.
				if repairs == nil {
					repairs = itemFail
				} else {
					repairs.Findings = append(repairs.Findings, itemFail.Findings...)
				}
				continue
			}
			codeEdited = true
			outcomes = append(outcomes, outcome)
			rels = append(rels, item.rel)
			continue
		}
		object := cognitionObjectByRef(loaded.set.Volumes["database"], candidate.ObjectRef)
		before := ""
		if object != nil {
			before = object.CanonicalLine
		}
		outcomes = append(outcomes, &UpdateOutcome{
			Action: databaseActions[candidate.ObjectRef], Rel: candidate.ObjectRef,
			Diff: renderEntryWriteDiff(before, candidate.CanonicalLine),
		})
		rels = append(rels, candidate.ObjectRef)
	}
	if repairs != nil {
		return nil, repairs
	}
	if codeEdited && codeEditor != nil {
		projected["code"] = []byte(codeEditor.Text())
	}

	for _, volumeID := range envelope.WriteSet {
		if projected[volumeID] == nil {
			projected[volumeID] = append([]byte{}, loaded.set.Volumes[volumeID].Raw...)
		}
		if findings := cognition.ValidateProjectedObjectVolume(loaded.set, volumeID, projected[volumeID]); len(findings) > 0 {
			code := errImpactResolutionFailed
			if receiptMode && volumeID == "database" {
				code = errCandidateInvalid
			}
			return nil, &Fail{Code: code, Msg: writeMessage("entry.volume.projected_invalid", findings[0].Code), Hint: writeMessage("entry.volume.hint.regenerate_candidate")}
		}
	}
	projectedVolumeRaw := map[string][]byte{cognition.ScopeMeta: append([]byte{}, loaded.set.Meta.Raw...)}
	for _, volumeID := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
		if asset := loaded.set.Volumes[volumeID]; asset != nil {
			projectedVolumeRaw[volumeID] = append([]byte{}, asset.Raw...)
		}
		if next := projected[volumeID]; next != nil {
			projectedVolumeRaw[volumeID] = append([]byte{}, next...)
		}
	}
	projectedSet, projectedFindings := cognition.BuildProjectedSet(root, canonicalProjectedRoot(loaded.set.Root.Raw), projectedVolumeRaw)
	if projectedSet == nil || len(projectedFindings) != 0 {
		detail := "projected_cognition_set_invalid"
		if len(projectedFindings) != 0 {
			detail = projectedFindings[0].Code
		}
		return nil, &Fail{Code: errImpactResolutionFailed, Msg: writeMessage("entry.volume.projected_invalid", detail), Hint: writeMessage("entry.volume.hint.regenerate_candidate")}
	}
	// Every Entry this batch authors must read back from the Volume it would
	// publish. The writer and the readers once disagreed about a line
	// beginning with "#": the write was reported applied, no reader saw the
	// Entry, and the next Maintain issued the same candidate again, for as
	// long as the Host kept paying for rounds. Whatever the next disagreement
	// is, it stops here, before anything is written, naming the object.
	for _, item := range ordered {
		if item.remove || item.rel == "" {
			continue
		}
		if cognitionObjectByRef(projectedSet.Volumes[cognition.ScopeCode], "code:"+item.rel) == nil {
			return nil, &Fail{Code: errImpactResolutionFailed,
				Msg:  writeMessage("entry.volume.projected_invalid", "entry_not_readable_after_write: code:"+item.rel),
				Hint: writeMessage("entry.volume.hint.regenerate_candidate")}
		}
	}
	projectedBudget := volumegovernance.AssessProjectedBudget(loaded.cfg, projectedSet)
	if projectedBudget.Mode == machinecontract.BudgetModeEnforce && len(projectedBudget.Violations) != 0 {
		// A per-entry field over its band is a candidate-repairable problem and must come back as a structured Finding; the historical
		// violations of entries outside the batch cannot be fixed by any field of this batch, so the batch-level stop stays.
		// The Whole-Index size is never a violation, so it never reaches this stop.
		// (Review correction: this place used to pass the int WholeIndexTokens to a %s template, the strict asset
		// rendering failed and triggered a writeMessage panic, and a budget violation was escalated into an unlocatable internal error.)
		findings, unmatched := budgetRepairFindings(projectedBudget.Violations, normalized)
		if len(unmatched) == 0 {
			return nil, &Fail{Code: errCandidateInvalid,
				Msg:  writeMessage("entry.write.budget_failed", "entry_field_budget_exceeded", strconv.Itoa(projectedBudget.WholeIndexTokens)),
				Hint: writeMessage("entry.write.hint.budget_reauthor"), Findings: findings, Repairable: true}
		}
		return nil, &Fail{Code: errCandidateInvalid,
			Msg:  writeMessage("entry.write.budget_failed", budgetViolationDetail(unmatched[0]), strconv.Itoa(projectedBudget.WholeIndexTokens)),
			Hint: writeMessage("entry.write.hint.budget_reauthor"), Findings: findings}
	}

	participants := make([]cognitionVolumeWriteTarget, 0, len(envelope.WriteSet))
	volumePaths := make([]string, 0, len(envelope.WriteSet))
	for _, volumeID := range envelope.WriteSet {
		asset := loaded.set.Volumes[volumeID]
		participants = append(participants, cognitionVolumeWriteTarget{
			VolumeID: volumeID, Path: asset.Descriptor.Path, CurrentSHA: asset.SHA256,
			PreSHA: asset.SHA256, PostSHA: indexTextHash(string(projected[volumeID])), PostRaw: projected[volumeID],
		})
		volumePaths = append(volumePaths, asset.Descriptor.Path)
	}
	if recovery != nil && recovery.archived {
		// An archived receipt under history/ only proves idempotent replay when
		// every participant already holds its postimage. If a revert or prior
		// remove+recreate returned a volume away from PostSHA256, walk entry
		// batch generations so we neither mistake an archived record for an
		// active in-flight recovery nor collide with the earlier immutable
		// archive under history/ when archiving the new commit.
		if !recoveryMatchesAllParticipantsPostimage(participants, recovery) {
			nextKey, nextRecovery, genErr := resolveNextEntriesBatchGeneration(root, batchKey, participants)
			if genErr != nil {
				return nil, &Fail{Code: errInternal, Msg: mcpMessage("entries.recovery_receipt.invalid", localeSafeWriteDetail(genErr.Error()))}
			}
			batchKey = nextKey
			recovery = nextRecovery
		}
	}
	if recovery != nil {
		if recovery.Version != 2 && recovery.Version != 3 && recovery.Version != 4 {
			return nil, &Fail{Code: errWriteConflict, Msg: mcpMessage("entries.recovery_receipt.postimage_mismatch")}
		}
		if fail := bindVolumeRecovery(participants, recovery); fail != nil {
			return nil, fail
		}
	}
	if databaseReceipt != nil {
		database := targetByVolume(participants, "database")
		if database == nil || database.Path != databaseReceipt.DatabaseVolumePath || database.PreSHA != databaseReceipt.DatabaseVolumeSHA256 {
			return nil, &Fail{Code: errWriteConflict, Msg: "database_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
	}
	if codeReceipt != nil {
		code := targetByVolume(participants, cognition.ScopeCode)
		// A sibling's receipt names the plan preimage; the digest it meets was
		// proven by replay above, so only a single batch compares digests here.
		if code == nil || code.Path != codeReceipt.CodeVolumePath || (codeReceipt.LogicalPlan == "" && code.PreSHA != codeReceipt.CodeVolumeSHA256) {
			return nil, &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
	}
	for itemIndex, item := range ordered {
		if item.objectRef == "" {
			continue
		}
		if item.candidateID != "" {
			continue
		}
		database := targetByVolume(participants, "database")
		expected := database.CurrentSHA
		if recovery != nil {
			expected = database.PreSHA
		}
		if item.sourceSHA256 != expected {
			return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.source_conflict", candidates[itemIndex].ObjectRef), Hint: writeMessage("entry.batch.hint.refresh_binding"), ConflictKind: writeConflictPlanStale}
		}
	}
	targets := make([]cognitionVolumeWriteTarget, 0, len(participants))
	unchangedGuards := make([]atomicBatchRecoveryGuard, 0, len(participants))
	allPost := true
	for _, participant := range participants {
		if recovery == nil && participant.PreSHA == participant.PostSHA {
			unchangedGuards = append(unchangedGuards, atomicBatchRecoveryGuard{
				VolumeID: participant.VolumeID, Path: participant.Path, SHA256: participant.PreSHA,
			})
			continue
		}
		if participant.CurrentSHA != participant.PostSHA {
			allPost = false
		}
		targets = append(targets, participant)
	}
	if recovery == nil && len(targets) > 0 {
		allPost = false
	}

	paths := loaded.paths
	primary := participants[0]
	paths.IndexPath = filepath.Join(root, filepath.FromSlash(primary.Path))
	rc := &repoCtx{cfg: loaded.cfg, paths: paths, text: string(loaded.set.Volumes[primary.VolumeID].Raw), bl: loaded.bl}
	preIdentity := cognitionVolumeTransitionIdentity(participants, false)
	postIdentity := cognitionVolumeTransitionIdentity(participants, true)
	if recovery != nil {
		preIdentity, postIdentity = recovery.PreIndexSHA256, recovery.PostIndexSHA256
	}
	databaseBindings := []baseline.DatabaseCognitionBinding{}
	if databaseReceipt != nil {
		targetByRef := map[string]dbcognition.ReceiptTarget{}
		for _, target := range databaseReceipt.Targets {
			targetByRef[target.ObjectRef] = target
		}
		for _, candidate := range candidates {
			if !cognition.IsCanonicalDatabaseRef(candidate.ObjectRef) {
				continue
			}
			target := targetByRef[candidate.ObjectRef]
			databaseBindings = append(databaseBindings, baseline.DatabaseCognitionBinding{
				ObjectRef: candidate.ObjectRef, SourceID: target.SourceID, EvidenceVersion: target.EvidenceVersion,
				TableEvidenceSHA256: target.TableEvidenceSHA256, EntrySHA256: dbcognition.EntrySHA256(candidate.CanonicalLine),
			})
		}
	}
	if recovery != nil && (recovery.Version == 3 || (recovery.Version == 4 && recovery.DatabaseBatchID != "")) {
		recoveredBindings, bindErr := databaseBindingsFromRecovery(recovery, recovery.DatabaseBatchID, databaseCandidatesOnly(candidates))
		if bindErr != nil || (len(databaseBindings) > 0 && !sameDatabaseBindings(databaseBindings, recoveredBindings)) {
			return nil, &Fail{Code: errWriteConflict, Msg: mcpMessage("entries.recovery_receipt.postimage_mismatch")}
		}
		databaseBindings = recoveredBindings
	}
	if databaseReceipt != nil && len(databaseBindings) == 0 {
		return nil, &Fail{Code: errWriteConflict, Msg: "database_candidate_binding_unavailable", Hint: writeMessage("entry.batch.hint.replan")}
	}
	if len(targets) == 0 && len(databaseBindings) > 0 {
		allPost = databaseBindingsMatch(loaded.bl, databaseBindings)
	}
	removedCodePaths := make([]string, 0, len(landedRemovals))
	for _, item := range landedRemovals {
		if item.rel != "" {
			removedCodePaths = append(removedCodePaths, item.rel)
		}
	}
	for _, item := range ordered {
		if item.remove && item.rel != "" {
			removedCodePaths = append(removedCodePaths, item.rel)
		}
	}
	return &atomicBatchPlan{
		outcomes: outcomes, rels: rels, normalizedItems: ordered, rc: rc,
		indexHash: preIdentity, finalText: postIdentity, changeEnvelope: envelope,
		volumePlan: &cognitionVolumeBatchPlan{targets: targets, unchangedGuards: unchangedGuards, volumePaths: volumePaths, removedCodePaths: removedCodePaths, sourceFingerprints: sourceFingerprints,
			recovery: recovery, allPost: allPost, databaseBindings: databaseBindings, databaseReceipt: databaseReceipt, codeReceipt: codeReceipt, lockedReplayProven: lockedReplayProven,
			preflightDirs: preflightDirs},
		batchKey: batchKey, start: start,
	}, nil
}

// rejectFreshBatchOverPendingWrite refuses, under the lock, a batch that
// resumes no receipt of its own while another batch's receipt is pending:
// that receipt is a write that was cut, not one in flight, and writing over
// its participants or moving the Baseline under it would leave it no state
// to close on. A batch resuming its own receipt goes on as before, so
// receipts that several cut writes left behind still close one by one.
func rejectFreshBatchOverPendingWrite(root string, plan *atomicBatchPlan) *Fail {
	if plan.volumePlan != nil && plan.volumePlan.recovery != nil {
		return nil
	}
	// The receipt a batch planned against must still be on record under the
	// lock: a review pass replaced while this batch waited retires its batch,
	// and that batch writes nothing.
	if plan.volumePlan != nil && plan.volumePlan.codeReceipt != nil {
		issued, err := codebatch.LoadReceipt(root, plan.volumePlan.codeReceipt.BatchID)
		if err != nil {
			return &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		if fail := checkOptimizationPass(root, issued); fail != nil {
			return fail
		}
	}
	other, err := cognitiontxn.OtherPending(root, filepath.Base(atomicBatchRecoveryPath(root, plan.batchKey)))
	if err != nil {
		return &Fail{Code: errInternal, Msg: mcpMessage("entries.recovery_receipt.invalid", localeSafeWriteDetail(err.Error()))}
	}
	if other != "" {
		return &Fail{Code: errWriteConflict, Msg: "entries_other_transaction_pending: " + other, Hint: writeMessage("entry.batch.hint.close_pending")}
	}
	return nil
}

// keepLandedCodeParticipant keeps the Code Volume a write participant when
// removals that already landed were set aside and the rest of the batch
// writes another Volume: the receipt of the cut write names Code too, and
// the recovery binds its pre and post digests.
func keepLandedCodeParticipant(envelope *cognitionChangeEnvelope) {
	for _, volumeID := range envelope.WriteSet {
		if volumeID == cognition.ScopeCode {
			return
		}
	}
	envelope.WriteSet = append(envelope.WriteSet, cognition.ScopeCode)
	sort.Strings(envelope.WriteSet)
	envelope.Volumes = append([]string{}, envelope.WriteSet...)
	envelope.Volume = strings.Join(envelope.Volumes, ",")
	guards := make([]string, 0, len(envelope.GuardSet))
	for _, guardID := range envelope.GuardSet {
		if guardID != cognition.ScopeCode {
			guards = append(guards, guardID)
		}
	}
	envelope.GuardSet = guards
	delete(envelope.guards, cognition.ScopeCode)
}

// landedRemovalEnvelope is the change envelope of a batch whose removals all
// landed before its write was cut: the Code Volume is the one write, and
// every other formal asset is a guard, as for any Code removal.
func landedRemovalEnvelope(set *cognition.Set, landed []normalizedAtomicItem) (*cognitionChangeEnvelope, *Fail) {
	code := set.Volumes[cognition.ScopeCode]
	if code == nil || code.State != cognition.AssetPresent {
		return nil, &Fail{Code: errVolumeReadOnly, Msg: writeMessage("entry.volume.target_not_supported", cognition.ScopeCode)}
	}
	guards := map[string]cognitionGuard{
		"root": {Path: set.Root.Descriptor.Path, SHA256: set.Root.SHA256},
		"meta": {Path: set.Meta.Descriptor.Path, SHA256: set.Meta.SHA256},
	}
	guardSet := []string{"meta", "root"}
	if database := set.Volumes[cognition.ScopeDatabase]; database != nil && database.State == cognition.AssetPresent {
		guards[cognition.ScopeDatabase] = cognitionGuard{Path: database.Descriptor.Path, SHA256: database.SHA256}
		guardSet = append([]string{cognition.ScopeDatabase}, guardSet...)
	}
	objects := make([]string, 0, len(landed))
	for _, item := range landed {
		objects = append(objects, "code:"+item.rel)
	}
	sort.Strings(objects)
	return &cognitionChangeEnvelope{ChangeObject: strings.Join(objects, ","), ChangeObjects: objects,
		Volume: cognition.ScopeCode, Volumes: []string{cognition.ScopeCode}, WriteSet: []string{cognition.ScopeCode},
		GuardSet: guardSet, Strategy: cognition.ImpactStrategyDependencyClosure, guards: guards}, nil
}

// revalidateRemovalsUnderLock judges every removal again under the write
// lock, on the facts as they stand: a file re-created at an orphan's path
// while the batch waited for the lock made the removal delete a live Entry
// (rv37). Zero writes when one no longer holds.
func revalidateRemovalsUnderLock(root string, plan *atomicBatchPlan) *Fail {
	removals := []normalizedAtomicItem{}
	for _, item := range plan.normalizedItems {
		if item.remove && item.rel != "" {
			removals = append(removals, item)
		}
	}
	if len(removals) == 0 {
		return nil
	}
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return fail
	}
	facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
	if err != nil {
		return &Fail{Code: errInternal, Msg: "code_candidate_governance_unavailable"}
	}
	findings := []cognition.RepairFinding{}
	for _, item := range removals {
		if finding := removalRepairFinding(loaded.set, facts, item); finding != nil {
			findings = append(findings, *finding)
		}
	}
	if len(findings) > 0 {
		return &Fail{Code: errCandidateInvalid, Msg: "removal_target_not_orphan",
			Hint: writeMessage("entry.batch.hint.replan"), Findings: LocalizeRepairFindings(findings), Repairable: true}
	}
	return nil
}

// removalRepairFinding judges one removal: the path must carry a Code Entry
// now and be an orphan the facts report. Anything else is the model's to
// repair by dropping the removal, with zero writes.
func removalRepairFinding(set *cognition.Set, facts *volumegovernance.Facts, item normalizedAtomicItem) *cognition.RepairFinding {
	finding := cognition.RepairFinding{CandidateIndex: item.originalCandidateIndex, Path: item.rel,
		CanonicalObjectIdentity: "code:" + item.rel, Domain: cognition.ScopeCode, Field: "removals[].path",
		ObjectRef: "code:" + item.rel, Expected: "an orphan listed by aoci_maintain as orphan_remove_candidates"}
	if cognitionObjectByRef(set.Volumes[cognition.ScopeCode], "code:"+item.rel) == nil {
		finding.RuleCode, finding.Code, finding.Actual = "removal_target_missing", "removal_target_missing", "no Entry for this path"
		finding.Cause = "the Code Volume holds no Entry for " + item.rel + "; drop this removal"
		return &finding
	}
	for _, orphan := range facts.CodeDrift.Orphan {
		if orphan == item.rel {
			return nil
		}
	}
	finding.RuleCode, finding.Code, finding.Actual = "removal_target_not_orphan", "removal_target_not_orphan", "the source still exists in the Index role"
	finding.Cause = item.rel + " is not an orphan; drop this removal, since only an Entry whose file is gone or left the Index role may be removed"
	return &finding
}

func codeSubmissionRepairFindings(root string, mismatch *codebatch.SubmissionError) []cognition.RepairFinding {
	if mismatch == nil {
		return nil
	}
	result := make([]cognition.RepairFinding, 0, len(mismatch.Issues)+1)
	for _, issue := range mismatch.Issues {
		if issue.CandidateIndex < 1 || issue.Path == "" || issue.ObjectRef == "" || issue.Field == "" ||
			issue.Expected == "" || issue.Actual == "" || issue.Code == "" {
			continue
		}
		result = append(result, cognition.RepairFinding{CandidateIndex: issue.CandidateIndex,
			Path: issue.Path, CanonicalObjectIdentity: issue.ObjectRef, Domain: cognition.ScopeCode,
			Field: issue.Field, RuleCode: issue.Code, Expected: issue.Expected, Actual: issue.Actual,
			Code: issue.Code, ObjectRef: issue.ObjectRef})
	}
	if mismatch.Code == "code_candidate_batch_id_mismatch" && mismatch.ExpectedBatchID != "" && mismatch.ActualBatchID != "" {
		if receipt, err := codebatch.LoadReceipt(root, mismatch.ExpectedBatchID); err == nil && len(receipt.Targets) > 0 {
			target := receipt.Targets[0]
			result = append(result, cognition.RepairFinding{CandidateIndex: 1, Path: target.Path,
				CanonicalObjectIdentity: target.ObjectRef, Domain: cognition.ScopeCode, Field: "code_batch_id",
				RuleCode: mismatch.Code,
				Expected: "code_plan.batch_id=" + mismatch.ExpectedBatchID + "; candidates[].batch_id=" + mismatch.ExpectedBatchID,
				Actual:   "code_batch_id=" + mismatch.ActualBatchID + "; authoring_batch.batch_identity is not a Code batch id",
				Code:     mismatch.Code, ObjectRef: target.ObjectRef})
		}
	}
	if (mismatch.Code == "code_candidate_batch_incomplete" || mismatch.Code == "cognition_optimization_batch_incomplete") && mismatch.ExpectedCount > 0 {
		// Message keys stay literals so the locale consumer test can see them.
		optimization := mismatch.Code == "cognition_optimization_batch_incomplete"
		cause := func(args ...any) string {
			if optimization {
				return writeMessage("entry.repair.cause.optimization_batch_incomplete", args...)
			}
			return writeMessage("entry.repair.cause.code_batch_incomplete", args...)
		}
		causeMany := func(args ...any) string {
			if optimization {
				return writeMessage("entry.repair.cause.optimization_batch_incomplete_many", args...)
			}
			return writeMessage("entry.repair.cause.code_batch_incomplete_many", args...)
		}
		const maxIncompleteMissingListed = 10
		missingCount := len(mismatch.MissingTargets)
		switch {
		case missingCount > 0 && missingCount <= maxIncompleteMissingListed:
			for _, target := range mismatch.MissingTargets {
				result = append(result, cognition.RepairFinding{
					CandidateIndex:          0,
					Path:                    target.Path,
					CanonicalObjectIdentity: target.ObjectRef,
					Domain:                  cognition.ScopeCode,
					Field:                   "entries",
					RuleCode:                mismatch.Code,
					Expected:                fmt.Sprintf("batch_entries=%d", mismatch.ExpectedCount),
					Actual:                  fmt.Sprintf("submitted_entries=%d; missing_count=%d", mismatch.ActualCount, missingCount),
					Cause:                   cause(mismatch.ExpectedCount, mismatch.ActualCount, missingCount, target.Path),
					Code:                    mismatch.Code,
					ObjectRef:               target.ObjectRef,
				})
			}
		case missingCount > maxIncompleteMissingListed:
			listedPaths := make([]string, 0, maxIncompleteMissingListed)
			listedRefs := make([]string, 0, maxIncompleteMissingListed)
			for _, target := range mismatch.MissingTargets[:maxIncompleteMissingListed] {
				listedPaths = append(listedPaths, target.Path)
				listedRefs = append(listedRefs, target.ObjectRef)
			}
			extra := missingCount - maxIncompleteMissingListed
			result = append(result, cognition.RepairFinding{
				CandidateIndex: 0,
				Domain:         cognition.ScopeCode,
				Field:          "entries",
				RuleCode:       mismatch.Code,
				Expected:       fmt.Sprintf("batch_entries=%d", mismatch.ExpectedCount),
				Actual:         fmt.Sprintf("submitted_entries=%d; missing_count=%d", mismatch.ActualCount, missingCount),
				Cause: causeMany(
					mismatch.ExpectedCount, mismatch.ActualCount, missingCount,
					maxIncompleteMissingListed, strings.Join(listedPaths, ", "), extra),
				Code:       mismatch.Code,
				Candidates: listedRefs,
			})
		}
	}
	return result
}

func databaseSubmissionRepairFindings(mismatch *dbcognition.SubmissionError) []cognition.RepairFinding {
	if mismatch == nil || mismatch.Code != "database_candidate_batch_incomplete" || mismatch.ExpectedCount <= 0 {
		return nil
	}
	const maxIncompleteMissingListed = 10
	missingCount := len(mismatch.MissingTargets)
	result := make([]cognition.RepairFinding, 0, min(missingCount, maxIncompleteMissingListed)+1)
	switch {
	case missingCount > 0 && missingCount <= maxIncompleteMissingListed:
		for _, target := range mismatch.MissingTargets {
			result = append(result, cognition.RepairFinding{
				CandidateIndex:          0,
				Path:                    target.ObjectRef,
				CanonicalObjectIdentity: target.ObjectRef,
				Domain:                  cognition.ScopeDatabase,
				Field:                   "entries",
				RuleCode:                mismatch.Code,
				Expected:                fmt.Sprintf("batch_entries=%d", mismatch.ExpectedCount),
				Actual:                  fmt.Sprintf("submitted_entries=%d; missing_count=%d", mismatch.ActualCount, missingCount),
				Cause:                   writeMessage("entry.repair.cause.database_batch_incomplete", mismatch.ExpectedCount, mismatch.ActualCount, missingCount, target.ObjectRef),
				Code:                    mismatch.Code,
				ObjectRef:               target.ObjectRef,
			})
		}
	case missingCount > maxIncompleteMissingListed:
		listedRefs := make([]string, 0, maxIncompleteMissingListed)
		for _, target := range mismatch.MissingTargets[:maxIncompleteMissingListed] {
			listedRefs = append(listedRefs, target.ObjectRef)
		}
		extra := missingCount - maxIncompleteMissingListed
		result = append(result, cognition.RepairFinding{
			CandidateIndex: 0,
			Domain:         cognition.ScopeDatabase,
			Field:          "entries",
			RuleCode:       mismatch.Code,
			Expected:       fmt.Sprintf("batch_entries=%d", mismatch.ExpectedCount),
			Actual:         fmt.Sprintf("submitted_entries=%d; missing_count=%d", mismatch.ActualCount, missingCount),
			Cause: writeMessage("entry.repair.cause.database_batch_incomplete_many",
				mismatch.ExpectedCount, mismatch.ActualCount, missingCount,
				maxIncompleteMissingListed, strings.Join(listedRefs, ", "), extra),
			Code:       mismatch.Code,
			Candidates: listedRefs,
		})
	}
	return result
}

func recoveryVolumeTargets(recovery *atomicBatchRecovery) []cognitionVolumeWriteTarget {
	if recovery == nil {
		return nil
	}
	targets := make([]cognitionVolumeWriteTarget, 0, len(recovery.Assets))
	for _, asset := range recovery.Assets {
		targets = append(targets, cognitionVolumeWriteTarget{VolumeID: asset.VolumeID, Path: asset.Path,
			PreSHA: asset.PreSHA256, PostSHA: asset.PostSHA256})
	}
	return targets
}

// budgetRepairFindings maps per-entry token budget violations into candidate-repairable structured Findings.
// AssessProjectedBudget's Violation.Path is the canonical object identity and matches this batch's candidates exactly;
// a hit produces a Finding carrying candidate_index and the exact token facts. Historical violations that hit no
// candidate of this batch go into the second return value, and the caller keeps the batch-level stop.
func budgetRepairFindings(violations []cognitionbudget.Violation, normalized []normalizedAtomicItem) ([]cognition.RepairFinding, []cognitionbudget.Violation) {
	byRef := make(map[string]normalizedAtomicItem, len(normalized))
	for _, item := range normalized {
		if item.rel != "" {
			byRef["code:"+item.rel] = item
		} else if item.objectRef != "" {
			byRef[item.objectRef] = item
		}
	}
	findings := []cognition.RepairFinding{}
	unmatched := []cognitionbudget.Violation{}
	for _, violation := range violations {
		item, matched := byRef[violation.Path]
		if violation.Code != "entry_field_budget_exceeded" || !matched {
			unmatched = append(unmatched, violation)
			continue
		}
		domain, path := cognition.ScopeCode, item.rel
		if item.rel == "" {
			domain, path = cognition.ScopeDatabase, item.objectRef
		}
		expected, actual := formatBudgetViolationExpectedActual(violation)
		findings = append(findings, cognition.RepairFinding{
			CandidateIndex: item.originalCandidateIndex, Path: path,
			CanonicalObjectIdentity: violation.Path, ObjectRef: violation.Path, Domain: domain,
			Field: violation.Field, Code: "entry_field_budget_exceeded", RuleCode: "entry_field_budget_exceeded",
			Expected: expected,
			Actual:   actual,
		})
	}
	return findings, unmatched
}

// batchBudgetRepairFindings measures every authored candidate of the batch
// against the effective field budget, so a refusal raised before the
// projection can still name each candidate's overruns.
func batchBudgetRepairFindings(loaded *cognitionRepoCtx, ordered []normalizedAtomicItem) []cognition.RepairFinding {
	policy := loaded.cfg.EffectiveCognitionBudget()
	quota := index.ExtractSQuotaThresholds(string(loaded.set.Meta.Raw))
	findings := []cognition.RepairFinding{}
	for _, item := range ordered {
		if item.remove {
			continue
		}
		path, identity, domain := item.rel, "code:"+item.rel, cognition.ScopeCode
		if item.rel == "" {
			path, identity, domain = item.objectRef, item.objectRef, cognition.ScopeDatabase
		}
		itemFindings, _, _ := entryBudgetRepairFindings(path, identity, domain, index.StripFences(item.newEntry), policy, quota)
		for position := range itemFindings {
			itemFindings[position].CandidateIndex = item.originalCandidateIndex
		}
		findings = append(findings, itemFindings...)
	}
	return findings
}

func formatBudgetViolationExpectedActual(violation cognitionbudget.Violation) (string, string) {
	if violation.Unit != "" {
		return fmt.Sprintf("max_runes=%d,max_bytes=%d", violation.MaxRunes, violation.MaxBytes),
			fmt.Sprintf("actual_runes=%d,actual_bytes=%d", violation.ActualRunes, violation.ActualBytes)
	}
	return fmt.Sprintf("max_tokens=%d", violation.Maximum),
		fmt.Sprintf("actual_tokens=%d", violation.Actual)
}

// budgetViolationDetail compresses one violation that no candidate can repair into a machine fact string (the template takes strings only).
func budgetViolationDetail(violation cognitionbudget.Violation) string {
	detail := violation.Code
	if violation.Path != "" {
		detail += " path=" + violation.Path
	}
	if violation.Field != "" {
		detail += " field=" + violation.Field
	}
	if violation.Unit != "" {
		detail += fmt.Sprintf(" actual_runes=%d max_runes=%d actual_bytes=%d max_bytes=%d",
			violation.ActualRunes, violation.MaxRunes, violation.ActualBytes, violation.MaxBytes)
	} else if violation.Maximum > 0 {
		detail += fmt.Sprintf(" actual_tokens=%d max_tokens=%d", violation.Actual, violation.Maximum)
	}
	return detail
}

// canonicalProjectedRoot upgrades only the legacy five-field descriptor form

// in memory so the strict projected-set validator can evaluate an active
// Volumes v1 layout. Root remains a Guard and is never written by this path.
func canonicalProjectedRoot(raw []byte) []byte {
	newline := "\n"
	text := string(raw)
	if strings.Contains(text, "\r\n") {
		newline = "\r\n"
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	trailing := strings.HasSuffix(text, "\n")
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for index, line := range lines {
		if !strings.HasPrefix(line, "#Volume:") {
			continue
		}
		if fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(line, "#Volume:"))); len(fields) == 5 {
			lines[index] = line + " state=enabled"
		}
	}
	result := strings.Join(lines, newline)
	if trailing {
		result += newline
	}
	return []byte(result)
}

func databaseCandidatesOnly(candidates []cognition.ImpactCandidate) []cognition.ImpactCandidate {
	result := make([]cognition.ImpactCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if cognition.IsCanonicalDatabaseRef(candidate.ObjectRef) {
			result = append(result, candidate)
		}
	}
	return result
}

func databaseBindingsFromRecovery(recovery *atomicBatchRecovery, batchID string, candidates []cognition.ImpactCandidate) ([]baseline.DatabaseCognitionBinding, error) {
	if recovery == nil || (recovery.Version != 3 && recovery.Version != 4) || recovery.DatabaseBatchID != batchID || len(recovery.DatabaseBindings) != len(candidates) {
		return nil, fmt.Errorf("database_recovery_binding_mismatch")
	}
	byRef := make(map[string]cognition.ImpactCandidate, len(candidates))
	for _, candidate := range candidates {
		if !cognition.IsCanonicalDatabaseRef(candidate.ObjectRef) {
			return nil, fmt.Errorf("database_recovery_binding_mismatch")
		}
		byRef[candidate.ObjectRef] = candidate
	}
	result := make([]baseline.DatabaseCognitionBinding, 0, len(recovery.DatabaseBindings))
	for _, binding := range recovery.DatabaseBindings {
		candidate, exists := byRef[binding.ObjectRef]
		if !exists || dbcognition.EntrySHA256(candidate.CanonicalLine) != binding.EntrySHA256 {
			return nil, fmt.Errorf("database_recovery_binding_mismatch")
		}
		result = append(result, baseline.DatabaseCognitionBinding{
			ObjectRef: binding.ObjectRef, SourceID: binding.SourceID, EvidenceVersion: binding.EvidenceVersion,
			TableEvidenceSHA256: binding.TableEvidenceSHA256, EntrySHA256: binding.EntrySHA256,
		})
	}
	return result, nil
}

func sameDatabaseBindings(left, right []baseline.DatabaseCognitionBinding) bool {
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

func databaseBindingsMatch(state *baseline.Baseline, expected []baseline.DatabaseCognitionBinding) bool {
	if len(expected) == 0 {
		return false
	}
	for _, binding := range expected {
		current, exists := baseline.FindDatabaseCognitionBinding(state, binding.ObjectRef)
		if !exists || current != binding {
			return false
		}
	}
	return true
}

func volumeItemIdentity(item normalizedAtomicItem) string {
	if item.objectRef != "" {
		return item.objectRef
	}
	return "code:" + item.rel
}

func cognitionObjectByRef(asset *cognition.Asset, ref string) *cognition.Object {
	if asset == nil {
		return nil
	}
	for index := range asset.Objects {
		if asset.Objects[index].CanonicalRef == ref {
			return &asset.Objects[index]
		}
	}
	return nil
}

func projectDatabaseCandidates(asset *cognition.Asset, candidates []cognition.ImpactCandidate) ([]byte, map[string]string, *Fail) {
	actions := map[string]string{}
	databaseCandidates := []cognition.ImpactCandidate{}
	for _, candidate := range candidates {
		if cognition.IsCanonicalDatabaseRef(candidate.ObjectRef) {
			databaseCandidates = append(databaseCandidates, candidate)
		}
	}
	if len(databaseCandidates) == 0 {
		return nil, actions, nil
	}
	if asset == nil || asset.State != cognition.AssetPresent {
		return nil, nil, &Fail{Code: errVolumeReadOnly, Msg: "database_volume_absent"}
	}
	sort.Slice(databaseCandidates, func(i, j int) bool { return databaseCandidates[i].ObjectRef < databaseCandidates[j].ObjectRef })
	newline := "\n"
	if strings.Contains(string(asset.Raw), "\r\n") {
		newline = "\r\n"
	}
	lines := strings.Split(string(asset.Raw), "\n")
	for index := range lines {
		lines[index] = strings.TrimSuffix(lines[index], "\r")
	}
	creates := map[string][]string{}
	for _, candidate := range databaseCandidates {
		object := cognitionObjectByRef(asset, candidate.ObjectRef)
		if object != nil {
			lineIndex := object.SourceLineNumber - 1
			if lineIndex < 0 || lineIndex >= len(lines) || lines[lineIndex] != object.CanonicalLine {
				return nil, nil, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.impact_failed", "projected_object_preimage_changed")}
			}
			lines[lineIndex] = candidate.CanonicalLine
			actions[candidate.ObjectRef] = writeMessage("entry.write.action.replace")
			continue
		}
		namespace := strings.TrimSuffix(candidate.ObjectRef, "/"+databaseObjectName(candidate.ObjectRef))
		creates[namespace] = append(creates[namespace], candidate.CanonicalLine)
		actions[candidate.ObjectRef] = writeMessage("entry.write.action.insert")
	}
	namespaces := make([]string, 0, len(creates))
	for namespace := range creates {
		namespaces = append(namespaces, namespace)
		sort.Strings(creates[namespace])
	}
	sort.Strings(namespaces)
	for _, namespace := range namespaces {
		headerIndex := -1
		for index, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "===") && strings.HasSuffix(trimmed, "/"+namespace+"/===") {
				headerIndex = index
				break
			}
		}
		if headerIndex < 0 {
			if len(lines) > 0 && lines[len(lines)-1] == "" {
				lines = lines[:len(lines)-1]
			}
			if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
				lines = append(lines, "")
			}
			description := strings.TrimPrefix(namespace, "database://")
			lines = append(lines, "==="+description+"/"+namespace+"/===")
			lines = append(lines, creates[namespace]...)
			lines = append(lines, "")
			continue
		}
		insertAt := len(lines)
		for index := headerIndex + 1; index < len(lines); index++ {
			if strings.HasPrefix(strings.TrimSpace(lines[index]), "===") {
				insertAt = index
				break
			}
		}
		for insertAt > headerIndex+1 && strings.TrimSpace(lines[insertAt-1]) == "" {
			insertAt--
		}
		addition := append([]string{}, creates[namespace]...)
		lines = append(lines[:insertAt], append(addition, lines[insertAt:]...)...)
	}
	return []byte(strings.Join(lines, newline)), actions, nil
}

func databaseObjectName(ref string) string {
	if index := strings.LastIndexByte(ref, '/'); index >= 0 {
		return ref[index+1:]
	}
	return ref
}

func bindVolumeRecovery(participants []cognitionVolumeWriteTarget, recovery *atomicBatchRecovery) *Fail {
	if len(recovery.Assets) == 0 || len(recovery.Assets) > len(participants) {
		return &Fail{Code: errWriteConflict, Msg: mcpMessage("entries.recovery_receipt.postimage_mismatch")}
	}
	seen := map[string]bool{}
	for _, recoveryAsset := range recovery.Assets {
		participant := targetByPath(participants, recoveryAsset.Path)
		if participant == nil || participant.VolumeID != recoveryAsset.VolumeID || participant.PostSHA != recoveryAsset.PostSHA256 ||
			(participant.CurrentSHA != recoveryAsset.PreSHA256 && participant.CurrentSHA != recoveryAsset.PostSHA256) {
			return &Fail{Code: errWriteConflict, Msg: mcpMessage("entries.recovery_receipt.postimage_mismatch")}
		}
		participant.PreSHA = recoveryAsset.PreSHA256
		participant.PostSHA = recoveryAsset.PostSHA256
		seen[participant.Path] = true
	}
	for index := range participants {
		participant := &participants[index]
		if seen[participant.Path] {
			continue
		}
		if participant.CurrentSHA != participant.PostSHA {
			return &Fail{Code: errWriteConflict, Msg: mcpMessage("entries.recovery_receipt.postimage_mismatch")}
		}
	}
	return nil
}

func targetByVolume(targets []cognitionVolumeWriteTarget, volumeID string) *cognitionVolumeWriteTarget {
	for index := range targets {
		if targets[index].VolumeID == volumeID {
			return &targets[index]
		}
	}
	return nil
}

func targetByPath(targets []cognitionVolumeWriteTarget, path string) *cognitionVolumeWriteTarget {
	for index := range targets {
		if targets[index].Path == path {
			return &targets[index]
		}
	}
	return nil
}

// codeRecoveryPostimage judges only whether the Code volume already sits at the postimage of this recovery receipt,
// symmetric with databaseRecoveryPostimage.
//
// A cross-volume batch writes Code first and Database second; interrupted between the two volume writes, only Code reaches
// the postimage. This place used to apply the criterion "every asset at the postimage", which a partial state never satisfies,
// so a resubmission of the same batch stuck on code_candidate_plan_stale, and rollback, maintain, and reads were blocked at once,
// leaving only manual handling of .aoci/transactions (review correction). The commit loop already skips volumes at the
// postimage, so a per-volume judgement lets the resubmission go on and finish the remaining volumes.
func codeAssetInPostimage(root string, recovery *atomicBatchRecovery) bool {
	if recovery == nil || recovery.Version != 4 {
		return false
	}
	for _, asset := range recovery.Assets {
		if asset.VolumeID != "code" {
			continue
		}
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(asset.Path)))
		return err == nil && current.SHA256 == asset.PostSHA256
	}
	return false
}

func databaseAssetInPostimage(root string, recovery *atomicBatchRecovery) bool {
	if recovery == nil || (recovery.Version != 3 && recovery.Version != 4) {
		return false
	}
	for _, asset := range recovery.Assets {
		if asset.VolumeID != "database" {
			continue
		}
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(asset.Path)))
		return err == nil && current.SHA256 == asset.PostSHA256
	}
	return false
}

func recoveryGuardMatchesVolume(root string, recovery *atomicBatchRecovery, volumeID string) (found bool, matches bool) {
	if recovery == nil {
		return false, false
	}
	for _, guard := range recovery.Guards {
		if guard.VolumeID != volumeID {
			continue
		}
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(guard.Path)))
		return true, err == nil && current.SHA256 == guard.SHA256
	}
	return false, false
}

func codeRecoveryPostimage(root string, recovery *atomicBatchRecovery) bool {
	if recovery == nil || recovery.Version != 4 {
		return false
	}
	for _, asset := range recovery.Assets {
		if asset.VolumeID == "code" {
			return codeAssetInPostimage(root, recovery)
		}
	}
	// Mixed batch where Code Volume bytes were unchanged and only Database
	// changed: once Database reaches its proven postimage, CompositeIdentity has
	// moved while Code Volume remains at its unchanged preimage (guarded in
	// recovery.Guards or, for legacy rc6 receipts, in the issued Code receipt).
	if recovery.CodeBatchID == "" || !databaseAssetInPostimage(root, recovery) {
		return false
	}
	if found, matches := recoveryGuardMatchesVolume(root, recovery, "code"); found {
		return matches
	}
	receipt, err := codebatch.LoadReceipt(root, recovery.CodeBatchID)
	if err != nil {
		return false
	}
	current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(receipt.CodeVolumePath)))
	return err == nil && current.SHA256 == receipt.CodeVolumeSHA256
}

func databaseRecoveryPostimage(root string, recovery *atomicBatchRecovery) bool {
	if recovery == nil || (recovery.Version != 3 && recovery.Version != 4) {
		return false
	}
	for _, asset := range recovery.Assets {
		if asset.VolumeID == "database" {
			return databaseAssetInPostimage(root, recovery)
		}
	}
	if recovery.Version != 4 || recovery.DatabaseBatchID == "" || !codeAssetInPostimage(root, recovery) {
		return false
	}
	if found, matches := recoveryGuardMatchesVolume(root, recovery, "database"); found {
		return matches
	}
	receipt, err := dbcognition.LoadReceipt(root, recovery.DatabaseBatchID)
	if err != nil {
		return false
	}
	current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(receipt.DatabaseVolumePath)))
	return err == nil && current.SHA256 == receipt.DatabaseVolumeSHA256
}

func databaseRecoveryEvidenceCurrent(root string, sources []dbevidence.SourceConfig, recovery *atomicBatchRecovery) bool {
	if recovery == nil || len(recovery.DatabaseBindings) == 0 {
		return false
	}
	evidenceBaseline, exists, err := dbevidence.LoadBaseline(root)
	if err != nil || !exists {
		return false
	}
	accepted := map[string]string{}
	for _, source := range evidenceBaseline.Sources {
		accepted[source.SourceID] = source.SourceSnapshotSHA256
	}
	configured := map[string]dbevidence.SourceConfig{}
	for _, source := range sources {
		if source.Enabled {
			configured[source.SourceID] = source
		}
	}
	type sourceEvidence struct {
		snapshot dbevidence.Snapshot
		valid    bool
	}
	loaded := map[string]sourceEvidence{}
	for _, binding := range recovery.DatabaseBindings {
		current, seen := loaded[binding.SourceID]
		if !seen {
			source, configuredSource := configured[binding.SourceID]
			manifest, snapshot, snapshotExists, loadErr := dbevidence.LoadSnapshot(root, binding.SourceID)
			current = sourceEvidence{snapshot: snapshot, valid: configuredSource && loadErr == nil && snapshotExists &&
				dbevidence.SourceConfigMatchesManifest(source, manifest) && accepted[binding.SourceID] == snapshot.SourceSnapshotSHA256}
			loaded[binding.SourceID] = current
		}
		if !current.valid || current.snapshot.EvidenceVersion != binding.EvidenceVersion {
			return false
		}
		matched := false
		for _, table := range current.snapshot.Tables {
			if table.ObjectRef == binding.ObjectRef && table.TableEvidenceSHA256 == binding.TableEvidenceSHA256 {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func cognitionVolumeTransitionIdentity(targets []cognitionVolumeWriteTarget, post bool) string {
	hash := sha256.New()
	_, _ = hash.Write([]byte("cognition-volume-transition/v1"))
	for _, target := range targets {
		value := target.PreSHA
		if post {
			value = target.PostSHA
		}
		for _, field := range []string{target.VolumeID, target.Path, value} {
			var length [8]byte
			binary.BigEndian.PutUint64(length[:], uint64(len(field)))
			_, _ = hash.Write(length[:])
			_, _ = hash.Write([]byte(field))
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func commitCognitionVolumeBatchLocked(root, source string, plan *atomicBatchPlan, retainRecovery bool) (string, bool, *Fail) {
	beforeVolumeBatchCommitLocked(root)
	volumePlan := plan.volumePlan
	if fail := rejectFreshBatchOverPendingWrite(root, plan); fail != nil {
		return "", false, fail
	}
	if guardID := recoveryGuardMismatch(root, volumePlan.recovery); guardID != "" {
		return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.guard_stale", guardID), Hint: writeMessage("entry.batch.hint.replan")}
	}
	if guardID, _ := externalGuardMismatch(root, plan.changeEnvelope); guardID != "" {
		return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.guard_stale", guardID), Hint: writeMessage("entry.batch.hint.replan")}
	}
	if volumePlan.alreadyApplied {
		return "", true, nil
	}
	baselineState, exists, err := baseline.Load(root)
	if err != nil {
		return "", false, &Fail{Code: errInternal, Msg: writeMessage("entry.batch.baseline_read_failed", localeSafeWriteDetail(err.Error())), Hint: writeMessage("entry.batch.hint.baseline_read")}
	}
	if !exists || baselineState == nil {
		baselineState = baseline.NewBaseline(nil)
	}
	if fail := reprojectParallelSiblingUnderLock(root, plan); fail != nil {
		return "", false, fail
	}
	if volumePlan.alreadyApplied {
		return "", true, nil
	}
	if managed, businessSHA, fail := validateVolumePlanPrewriteWithSnapshot(root, volumePlan); fail != nil {
		return "", false, fail
	} else {
		volumePlan.lockedManaged = managed
		volumePlan.lockedBusinessSourceSHA = businessSHA
		volumePlan.lockedPrewriteValidated = true
	}
	if guardID, _ := externalGuardMismatch(root, plan.changeEnvelope); guardID != "" {
		return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.guard_stale", guardID), Hint: writeMessage("entry.batch.hint.replan")}
	}
	if volumePlan.recovery == nil {
		if fail := revalidateRemovalsUnderLock(root, plan); fail != nil {
			return "", false, fail
		}
	}

	resumingReceipt := volumePlan.recovery != nil
	if volumePlan.recovery == nil && len(volumePlan.targets) > 0 {
		baselineStateName, baselineSHA, baselineErr := volumeRecoveryBaselinePreimage(root)
		if baselineErr != nil {
			return "", false, &Fail{Code: errInternal, Msg: writeMessage("entry.batch.baseline_read_failed", localeSafeWriteDetail(baselineErr.Error()))}
		}
		recovery := atomicBatchRecovery{Version: 4, BatchKey: plan.batchKey, PreIndexSHA256: plan.indexHash, PostIndexSHA256: plan.finalText,
			BaselinePreState: baselineStateName, BaselinePreSHA: baselineSHA}
		for _, target := range volumePlan.targets {
			preimage, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(target.Path)))
			if readErr != nil || governanceBytesSHA256(preimage) != target.PreSHA {
				return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.target_conflict", target.VolumeID), Hint: writeMessage("entry.batch.hint.replan")}
			}
			recovery.Assets = append(recovery.Assets, atomicBatchRecoveryAsset{VolumeID: target.VolumeID, Path: target.Path,
				PreSHA256: target.PreSHA, PostSHA256: target.PostSHA, Preimage: preimage})
		}
		guardsByVolume := map[string]atomicBatchRecoveryGuard{}
		for guardID, guard := range plan.changeEnvelope.guards {
			guardsByVolume[guardID] = atomicBatchRecoveryGuard{VolumeID: guardID, Path: guard.Path, SHA256: guard.SHA256}
		}
		for _, guard := range volumePlan.unchangedGuards {
			guardsByVolume[guard.VolumeID] = guard
		}
		guardIDs := make([]string, 0, len(guardsByVolume))
		for guardID := range guardsByVolume {
			guardIDs = append(guardIDs, guardID)
		}
		sort.Strings(guardIDs)
		for _, guardID := range guardIDs {
			recovery.Guards = append(recovery.Guards, guardsByVolume[guardID])
		}
		if len(volumePlan.databaseBindings) > 0 && volumePlan.databaseReceipt != nil {
			recovery.DatabaseBatchID = volumePlan.databaseReceipt.BatchID
			for _, binding := range volumePlan.databaseBindings {
				recovery.DatabaseBindings = append(recovery.DatabaseBindings, atomicBatchRecoveryDatabaseBinding{
					ObjectRef: binding.ObjectRef, SourceID: binding.SourceID, EvidenceVersion: binding.EvidenceVersion,
					TableEvidenceSHA256: binding.TableEvidenceSHA256, EntrySHA256: binding.EntrySHA256,
				})
			}
		}
		if volumePlan.codeReceipt != nil {
			recovery.CodeBatchID = volumePlan.codeReceipt.BatchID
		}
		if err := saveValidatedAtomicBatchRecovery(root, recovery); err != nil {
			return "", false, &Fail{Code: errInternal, Msg: writeMessage("entry.batch.recovery_save_failed", localeSafeWriteDetail(err.Error()))}
		}
		volumePlan.recovery = &recovery
	}
	for _, target := range volumePlan.targets {
		targetAbs := filepath.Join(root, filepath.FromSlash(target.Path))
		if resumingReceipt {
			if settleErr := afs.SettlePendingAtomicWriteCAS(targetAbs); settleErr != nil {
				return writeMessage("entry.volume.recovery_required"), false, nil
			}
		} else {
			if _, settleErr := afs.SettlePendingAtomicWriteCASDeleteOnly(targetAbs); settleErr != nil {
				if !volumePlan.formalWritesStarted {
					_ = cleanupAtomicBatchRecovery(root, plan.batchKey)
					return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.pending_atomic_write", target.Path), Hint: writeMessage("entry.batch.hint.pending_atomic_write"), ConflictKind: writeConflictPendingAtomicWrite}
				}
				return writeMessage("entry.volume.recovery_required"), false, nil
			}
		}
		current, err := baseline.HashFile(targetAbs)
		if err == nil && current.SHA256 == target.PostSHA {
			if volumePlan.recovery != nil {
				volumePlan.formalWritesStarted = true
			}
			continue
		}
		writeErr := writeAtomicIndex(filepath.Join(root, filepath.FromSlash(target.Path)), target.PostRaw, target.PreSHA)
		if writeErr != nil {
			states := inspectVolumeTargetStates(root, volumePlan.targets)
			if states == "preimage" {
				_ = cleanupAtomicBatchRecovery(root, plan.batchKey)
				code := errInternal
				if errors.Is(writeErr, afs.ErrAtomicCASConflict) {
					code = errWriteConflict
				}
				detail := afs.AtomicCASFailureFacts(writeErr)
				if detail == "" {
					detail = localeSafeWriteDetail(writeErr.Error())
				} else {
					detail = writeMessage("entry.write.cas_failure_facts", detail)
				}
				return "", false, &Fail{Code: code, Msg: writeMessage("entry.batch.index_write_failed", detail), Hint: writeMessage("entry.write.hint.disk_permissions")}
			}
			volumePlan.formalWritesStarted = true
			return writeMessage("entry.volume.recovery_required"), false, nil
		}
		volumePlan.formalWritesStarted = true
	}
	if inspectVolumeTargetStates(root, volumePlan.targets) != "postimage" {
		return writeMessage("entry.volume.recovery_required"), false, nil
	}
	if guardID, _ := externalGuardMismatch(root, plan.changeEnvelope); guardID != "" {
		return writeMessage("entry.volume.guard_changed_after_write", guardID), false, nil
	}

	complete, baselineWritten, note := advanceCognitionVolumeBaseline(root, baselineState, plan)
	volumePlan.formalWritesStarted = volumePlan.formalWritesStarted || baselineWritten
	if !complete {
		return note, false, nil
	}
	if volumePlan.recovery != nil {
		if _, err := saveVolumeGovernanceReceipt(root, plan, volumePlan.recovery); err != nil {
			return mcpMessage("entries.governance_receipt.persist_failed", localeSafeWriteDetail(err.Error())), false, nil
		}
	}
	if note := recordParallelSiblingApplied(root, plan); note != "" {
		return note, false, nil
	}
	ledgerEvent := ledger.Event{Op: "update_entries_batch", PathsCount: len(plan.rels), DurationMs: time.Since(plan.start).Milliseconds(), Source: source,
		Result: ledger.ResultOK, AppliedCount: len(plan.rels), RecoveryTransactionID: plan.batchKey,
		FormalWritesStarted: ledgerFlag(true), BatchID: plannedBatchID(plan)}
	if err := ensureVolumeLedger(root, plan.rc.cfg.LedgerEnabled, ledgerEvent); err != nil {
		return "entries_ledger_persist_failed", false, nil
	}
	if !retainRecovery && volumePlan.recovery != nil {
		if _, _, err := archiveAtomicBatchRecoveryByKey(root, plan.batchKey); err != nil {
			return writeMessage("entry.batch.recovery_cleanup_completed_failed", localeSafeWriteDetail(err.Error())), false, nil
		}
	}
	volumePlan.committedSnapshot = captureCommittedManagedSnapshot(root, plan)
	return note, true, nil
}

// plannedBatchID is the machine batch a write consumed, the batch_id its
// Maintain recorded, so the Ledger joins the two (#150).
func plannedBatchID(plan *atomicBatchPlan) string {
	for _, item := range plan.normalizedItems {
		if item.batchID != "" {
			return item.batchID
		}
	}
	return ""
}

func validateVolumePlanPrewrite(root string, volumePlan *cognitionVolumeBatchPlan) *Fail {
	_, _, fail := validateVolumePlanPrewriteWithSnapshot(root, volumePlan)
	return fail
}

func validateVolumePlanPrewriteWithSnapshot(root string, volumePlan *cognitionVolumeBatchPlan) (*managedstate.State, string, *Fail) {
	var lockedManaged *managedstate.State
	var lockedBusinessSourceSHA string
	if volumePlan.codeReceipt != nil {
		// The same criterion as allowPostimage before the commit: ask only whether the Code volume itself has reached this recovery's
		// postimage. After a cross-volume partial write the Composite and Code volume SHAs have necessarily changed, and an all-asset
		// criterion would misjudge a recoverable resubmission as a stale receipt.
		recoveredPostimage := volumePlan.recovery != nil && volumePlan.recovery.Version == 4 &&
			volumePlan.recovery.CodeBatchID == volumePlan.codeReceipt.BatchID &&
			codeRecoveryPostimage(root, volumePlan.recovery)
		if !recoveredPostimage {
			cfg, err := config.LoadReadOnly(root)
			if err != nil {
				return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_configuration_changed"}
			}
			set, loadErr := cognition.Load(root, cfg.IndexPath)
			if loadErr != nil {
				return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_cognition_changed"}
			}
			facts, managed, factsErr := volumegovernance.AssessWithSnapshot(root, cfg, set)
			if factsErr != nil {
				return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
			}
			if volumePlan.preflightDirs != nil && facts.CodeDriftStatusReason == machinecontract.CodeDriftReasonManagedScopeInvalid {
				if dirs := preflightDirectories(root); dirs != nil && preflightDirectoriesEqual(volumePlan.preflightDirs, dirs) {
					return nil, "", &Fail{Code: errWriteConflict, Msg: codebatch.ErrPlanStale.Error(), Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
				}
			}
			if volumePlan.codeReceipt.LogicalPlan != "" {
				// A sibling: the plan must still hold around the Code Volume, whose
				// current bytes the reprojection above proved by replay.
				parallel, planErr := codebatch.LoadParallelPlan(root)
				if planErr != nil || parallel == nil || parallel.LogicalPlan != volumePlan.codeReceipt.LogicalPlan ||
					!parallel.PlanHolds(parallelIdentitiesOf(facts, set)) {
					return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
				}
			} else if facts.CompositeIdentity != volumePlan.codeReceipt.CompositeIdentity ||
				facts.ManagedScope.PolicyIdentity != volumePlan.codeReceipt.ScopePolicyIdentity ||
				facts.Code.Path != volumePlan.codeReceipt.CodeVolumePath || facts.Code.SHA256 != volumePlan.codeReceipt.CodeVolumeSHA256 {
				return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
			}
			if !codeTargetsInIndexRole(managed, volumePlan.codeReceipt.Targets) {
				return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
			}
			lockedManaged = managed
			lockedBusinessSourceSHA = facts.BusinessSourceSHA256
		}
	} else if len(volumePlan.sourceFingerprints) > 0 {
		// Compatibility single-entry writes (MCP path+new_entry+source_sha256 and
		// CLI update-entry) have no issued Code receipt, so verify under the lock
		// that every Code target still holds the writable Index role. A resumed
		// write whose Code postimage has already landed finishes reconciliation.
		recoveredPostimage := volumePlan.recovery != nil && volumePlan.recovery.Version == 4 &&
			codeRecoveryPostimage(root, volumePlan.recovery)
		if !recoveredPostimage {
			cfg, err := config.LoadReadOnly(root)
			if err != nil {
				return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_configuration_changed"}
			}
			managed, managedErr := managedstate.Load(root, cfg)
			if managedErr != nil || !codeFingerprintsInIndexRole(managed, volumePlan.sourceFingerprints) {
				return nil, "", &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
			}
			lockedManaged = managed
		}
	}
	if fail := validateVolumePlanSourcesAndTargets(root, volumePlan); fail != nil {
		return nil, "", fail
	}
	return lockedManaged, lockedBusinessSourceSHA, nil
}

func validateVolumePlanPostBaseline(root string, volumePlan *cognitionVolumeBatchPlan) *Fail {
	if volumePlan != nil && volumePlan.lockedPrewriteValidated {
		return validateVolumePlanSourcesAndTargets(root, volumePlan)
	}
	return validateVolumePlanPrewrite(root, volumePlan)
}

func validateVolumePlanSourcesAndTargets(root string, volumePlan *cognitionVolumeBatchPlan) *Fail {
	if volumePlan.databaseReceipt != nil {
		cfg, err := config.LoadReadOnly(root)
		if err != nil {
			return &Fail{Code: errWriteConflict, Msg: "database_candidate_configuration_changed"}
		}
		submissions := make([]dbcognition.Submission, 0, len(volumePlan.databaseReceipt.Targets))
		for _, target := range volumePlan.databaseReceipt.Targets {
			submissions = append(submissions, dbcognition.Submission{ObjectRef: target.ObjectRef, CandidateID: target.CandidateID})
		}
		current, validateErr := dbcognition.ValidateSubmission(root, cfg.DatabaseSources, volumePlan.databaseReceipt.BatchID, submissions)
		if validateErr != nil || current.DatabaseVolumePath != volumePlan.databaseReceipt.DatabaseVolumePath || current.DatabaseVolumeSHA256 != volumePlan.databaseReceipt.DatabaseVolumeSHA256 {
			return &Fail{Code: errWriteConflict, Msg: "database_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
	}
	for rel, expected := range volumePlan.sourceFingerprints {
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || current.SHA256 != expected.SHA256 {
			return &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.prewrite_source_conflict", rel), Hint: writeMessage("entry.batch.hint.refresh_binding"), ConflictKind: writeConflictPlanStale}
		}
	}
	for _, target := range volumePlan.targets {
		targetAbs := filepath.Join(root, filepath.FromSlash(target.Path))
		if volumePlan.recovery != nil {
			if settleErr := afs.SettlePendingAtomicWriteCAS(targetAbs); settleErr != nil {
				return &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.prewrite_source_conflict", target.Path), Hint: writeMessage("entry.batch.hint.refresh_binding"), ConflictKind: writeConflictPlanStale}
			}
		} else {
			if _, settleErr := afs.SettlePendingAtomicWriteCASDeleteOnly(targetAbs); settleErr != nil {
				return &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.pending_atomic_write", target.Path), Hint: writeMessage("entry.batch.hint.pending_atomic_write"), ConflictKind: writeConflictPendingAtomicWrite}
			}
		}
		current, err := baseline.HashFile(targetAbs)
		allowProvenPostimage := volumePlan.recovery != nil && current.SHA256 == target.PostSHA
		if err != nil || (current.SHA256 != target.PreSHA && !allowProvenPostimage) {
			return &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.target_conflict", target.VolumeID), Hint: writeMessage("entry.batch.hint.replan")}
		}
	}
	if volumePlan.recovery == nil {
		baselineAbs := filepath.Join(root, ".aoci", "baseline.json")
		if _, settleErr := afs.SettlePendingAtomicWriteCASDeleteOnly(baselineAbs); settleErr != nil {
			return &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.pending_atomic_write", ".aoci/baseline.json"), Hint: writeMessage("entry.batch.hint.pending_atomic_write"), ConflictKind: writeConflictPendingAtomicWrite}
		}
	}
	return nil
}

func volumeAssetSHA256(set *cognition.Set, scope string) string {
	if set == nil {
		return ""
	}
	asset := set.Volumes[scope]
	if asset == nil {
		return ""
	}
	return asset.SHA256
}

func optionalRegularFileSHA256(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", true
		}
		return "", false
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return governanceBytesSHA256(data), true
}

func committedVolumeSHA256(plan *atomicBatchPlan, volumeID string) string {
	if plan == nil || plan.volumePlan == nil {
		return ""
	}
	if target := targetByVolume(plan.volumePlan.targets, volumeID); target != nil && target.PostSHA != "" {
		return target.PostSHA
	}
	for _, guard := range plan.volumePlan.unchangedGuards {
		if guard.VolumeID == volumeID && guard.SHA256 != "" {
			return guard.SHA256
		}
	}
	if plan.changeEnvelope != nil {
		if guard, ok := plan.changeEnvelope.guards[volumeID]; ok && guard.SHA256 != "" {
			return guard.SHA256
		}
	}
	return ""
}

func captureCommittedManagedSnapshot(root string, plan *atomicBatchPlan) *committedManagedSnapshot {
	if plan == nil || plan.volumePlan == nil || plan.rc == nil || plan.rc.cfg == nil {
		return nil
	}
	managed := plan.volumePlan.lockedManaged
	if managed == nil || managed.Legacy || managed.ScopeChangeRequired || managed.Evaluation == nil {
		return nil
	}
	rootSHA := committedVolumeSHA256(plan, "root")
	metaSHA := committedVolumeSHA256(plan, cognition.ScopeMeta)
	codeSHA := committedVolumeSHA256(plan, cognition.ScopeCode)
	databaseSHA := committedVolumeSHA256(plan, cognition.ScopeDatabase)
	if rootSHA == "" || metaSHA == "" || codeSHA == "" {
		return nil
	}
	bl, exists, baselineDigest, err := baseline.LoadWithDigest(root)
	if err != nil || !exists || bl == nil || baselineDigest == "" {
		return nil
	}
	configSHA, ok := optionalRegularFileSHA256(plan.rc.paths.ConfigPath)
	if !ok {
		return nil
	}
	curationSHA, ok := optionalRegularFileSHA256(plan.rc.paths.CurationPath)
	if !ok {
		return nil
	}
	excluded, err := managedstate.CurationExclusions(root, plan.rc.cfg, bl)
	if err != nil {
		return nil
	}
	skipDirs := buildAlignmentTreeSkipDirs(plan.rc.cfg, managed.Snapshot)
	treeStateSHA256, ok := snapshotRepoTreeDigest(root, skipDirs)
	if !ok {
		return nil
	}
	return &committedManagedSnapshot{
		managed:              managed,
		businessSourceSHA256: plan.volumePlan.lockedBusinessSourceSHA,
		rootSHA256:           rootSHA,
		metaSHA256:           metaSHA,
		codeSHA256:           codeSHA,
		databaseSHA256:       databaseSHA,
		baselineSHA256:       baselineDigest,
		configSHA256:         configSHA,
		curationSHA256:       curationSHA,
		curationExclusions:   excluded,
		treeStateSHA256:      treeStateSHA256,
		treeSkipDirs:         skipDirs,
	}
}

func inspectVolumeTargetStates(root string, targets []cognitionVolumeWriteTarget) string {
	pre, post := true, true
	for _, target := range targets {
		if afs.SettlePendingAtomicWriteCAS(filepath.Join(root, filepath.FromSlash(target.Path))) != nil {
			return "unknown"
		}
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(target.Path)))
		if err != nil {
			return "unknown"
		}
		pre = pre && current.SHA256 == target.PreSHA
		post = post && current.SHA256 == target.PostSHA
		if current.SHA256 != target.PreSHA && current.SHA256 != target.PostSHA {
			return "unknown"
		}
	}
	if post {
		return "postimage"
	}
	if pre {
		return "preimage"
	}
	return "partial"
}

func volumeRecoveryBaselinePreimage(root string) (string, string, error) {
	path := filepath.Join(root, ".aoci", "baseline.json")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "absent", "", nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("baseline_preimage_unsafe")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	return "present", governanceBytesSHA256(data), nil
}

func recoveryGuardMismatch(root string, recovery *atomicBatchRecovery) string {
	if recovery == nil || recovery.Version != 4 {
		return ""
	}
	assets := map[string]atomicBatchRecoveryAsset{}
	for _, asset := range recovery.Assets {
		assets[asset.Path] = asset
	}
	for _, guard := range recovery.Guards {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(guard.Path)))
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return guard.VolumeID
		}
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(guard.Path)))
		if err != nil {
			return guard.VolumeID
		}
		if asset, written := assets[guard.Path]; written {
			if current.SHA256 != asset.PreSHA256 && current.SHA256 != asset.PostSHA256 {
				return guard.VolumeID
			}
			continue
		}
		if current.SHA256 != guard.SHA256 {
			return guard.VolumeID
		}
	}
	return ""
}

// expectedBaselineVolumeFingerprint returns the planned postimage or Guard
// SHA-256 that a Volume file in volumePaths must match before its fingerprint
// is recorded into .aoci/baseline.json.
func expectedBaselineVolumeFingerprint(volumePlan *cognitionVolumeBatchPlan, rel string) (string, string, bool) {
	if volumePlan == nil {
		return "", "", false
	}
	for _, target := range volumePlan.targets {
		if target.Path == rel && target.PostSHA != "" {
			return target.PostSHA, target.VolumeID, true
		}
	}
	for _, guard := range volumePlan.unchangedGuards {
		if guard.Path == rel && guard.SHA256 != "" {
			return guard.SHA256, guard.VolumeID, true
		}
	}
	if volumePlan.recovery != nil {
		for _, asset := range volumePlan.recovery.Assets {
			if asset.Path == rel && asset.PostSHA256 != "" {
				return asset.PostSHA256, asset.VolumeID, true
			}
		}
		for _, guard := range volumePlan.recovery.Guards {
			if guard.Path == rel && guard.SHA256 != "" {
				return guard.SHA256, guard.VolumeID, true
			}
		}
	}
	return "", "", false
}

// advanceCognitionVolumeBaseline records the sources and Volumes a batch
// wrote. Under Managed Scope every fingerprint keeps its index role: HashFile
// knows nothing about roles, and until v0.1.0-rc15 this path wrote roleless
// fingerprints over the ones scan had stamped, so a Baseline that scan and a
// batch had both touched described the same file two ways.
func advanceCognitionVolumeBaseline(root string, state *baseline.Baseline, plan *atomicBatchPlan) (bool, bool, string) {
	if guardID := recoveryGuardMismatch(root, plan.volumePlan.recovery); guardID != "" {
		return false, false, writeMessage("entry.volume.guard_changed_after_write", guardID)
	}
	if guardID, _ := externalGuardMismatch(root, plan.changeEnvelope); guardID != "" {
		return false, false, writeMessage("entry.volume.guard_changed_after_write", guardID)
	}
	for rel, fingerprint := range plan.volumePlan.sourceFingerprints {
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || current.SHA256 != fingerprint.SHA256 {
			return false, false, writeMessage("entry.batch.source_drift", rel)
		}
		baseline.UpdateOne(state, rel, asManagedIndexFingerprint(state, fingerprint))
	}
	volumePathSet := make(map[string]bool, len(plan.volumePlan.volumePaths))
	for _, rel := range plan.volumePlan.volumePaths {
		volumePathSet[rel] = true
	}
	for _, rel := range plan.volumePlan.removedCodePaths {
		if rel == "" || volumePathSet[rel] {
			continue
		}
		if _, updated := plan.volumePlan.sourceFingerprints[rel]; updated {
			continue
		}
		if before, exists := state.Files[rel]; exists && baseline.EffectiveRole(before) == machinecontract.ScopeRoleIndex {
			baseline.RemoveOne(state, rel)
		}
	}
	for _, rel := range plan.volumePlan.volumePaths {
		expectedSHA, volumeID, ok := expectedBaselineVolumeFingerprint(plan.volumePlan, rel)
		if !ok {
			return false, false, writeMessage("entry.batch.postimage_unconfirmed")
		}
		targetPath := filepath.Join(root, filepath.FromSlash(rel))
		info, statErr := os.Lstat(targetPath)
		if statErr != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return false, false, writeMessage("entry.volume.guard_changed_after_write", volumeID)
		}
		fingerprint, err := baseline.HashFile(targetPath)
		if err != nil {
			return false, false, writeMessage("entry.batch.postimage_unconfirmed")
		}
		if fingerprint.SHA256 != expectedSHA {
			return false, false, writeMessage("entry.volume.guard_changed_after_write", volumeID)
		}
		baseline.UpdateOne(state, rel, asManagedIndexFingerprint(state, fingerprint))
	}
	for _, binding := range plan.volumePlan.databaseBindings {
		if err := baseline.UpdateDatabaseCognitionBinding(state, binding); err != nil {
			return false, false, "database_cognition_binding_invalid"
		}
	}
	beforeState, beforeSHA, beforeErr := volumeRecoveryBaselinePreimage(root)
	if err := saveAtomicBaseline(root, state); err != nil {
		return false, false, writeMessage("entry.batch.baseline_save_failed", localeSafeWriteDetail(err.Error()))
	}
	afterState, afterSHA, afterErr := volumeRecoveryBaselinePreimage(root)
	baselinePublished := beforeErr != nil || afterErr != nil || beforeState != afterState || beforeSHA != afterSHA
	if fail := validateVolumePlanPostBaseline(root, plan.volumePlan); fail != nil {
		return false, baselinePublished, writeMessage("entry.volume.recovery_required")
	}
	for _, target := range plan.volumePlan.targets {
		current, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(target.Path)))
		if err != nil || current.SHA256 != target.PostSHA {
			return false, baselinePublished, writeMessage("entry.volume.recovery_required")
		}
	}
	// Both forward Apply and Recovery reach this point under the index lock.
	// The verified Code work has ended even if other governance debt remains
	// or the caller is the human CLI and never asks for an MCP terminal proof.
	codebatch.RetireSoloBuildTargets(root, plan.rels)
	return true, baselinePublished, writeMessage("entry.volume.baseline_advanced", len(plan.rels), strings.Join(plan.changeEnvelope.WriteSet, ","))
}

// captureLockedRestoreStatus evaluates under .aoci/lock whether a zero-write
// stop reflects an out-of-band formal-asset/Baseline mismatch, so
// handleMCPUpdateBatchReviewed never runs an unlocked BuildTerminalProof that
// could misdiagnose another writer's in-flight commit.
func captureLockedRestoreStatus(root string, fail *Fail) {
	if fail == nil || fail.FormalWritesStarted || fail.GlobalStop != nil || fail.Repairable ||
		fail.Code == errBadArgs || fail.Code == errPathUnsafe || fail.Code == errCandidateInvalid {
		return
	}
	fail.LockedAssessed = true
	if _, facts := BuildTerminalProof(root); facts != nil {
		if _, action := blockingFinding(facts, nil); action == machinecontract.MaintainActionRestoreFormalAssets {
			fail.LockedRestoreBlocked = true
			fail.LockedRestoreCommands = blockedNextCommands(root, facts, nil)
		}
	}
}

func reconcileCognitionVolumeBatch(root, source string, plan *atomicBatchPlan, retainRecovery bool) (string, bool, *Fail) {
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		if errors.Is(err, afs.ErrLockTimeout) {
			return "", false, lockTimeoutFail(err)
		}
		return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.reconcile_lock_failed", localeSafeWriteDetail(err.Error()))}
	}
	defer lock.Release()
	note, complete, fail := reconcileCognitionVolumeBatchLocked(root, source, plan, retainRecovery)
	if fail != nil {
		captureLockedRestoreStatus(root, fail)
	}
	return note, complete, fail
}

func reconcileCognitionVolumeBatchLocked(root, source string, plan *atomicBatchPlan, retainRecovery bool) (string, bool, *Fail) {
	beforeVolumeBatchCommitLocked(root)
	if fail := rejectFreshBatchOverPendingWrite(root, plan); fail != nil {
		return "", false, fail
	}
	if guardID := recoveryGuardMismatch(root, plan.volumePlan.recovery); guardID != "" {
		return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.guard_stale", guardID)}
	}
	if guardID, _ := externalGuardMismatch(root, plan.changeEnvelope); guardID != "" {
		return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.volume.guard_stale", guardID)}
	}
	if inspectVolumeTargetStates(root, plan.volumePlan.targets) != "postimage" {
		return "", false, &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.reconcile_postimage_changed")}
	}
	state, exists, err := baseline.Load(root)
	if err != nil {
		return "", false, &Fail{Code: errInternal, Msg: writeMessage("entry.batch.reconcile_baseline_read_failed", localeSafeWriteDetail(err.Error()))}
	}
	if !exists || state == nil {
		state = baseline.NewBaseline(nil)
	}
	// A sibling that only rebinds its sources writes no Volume, yet it moves
	// the Baseline: it too must meet the plan's latest state, or a Volume put
	// back to an earlier one would be bound to sources it never described.
	if receipt := plan.volumePlan.codeReceipt; receipt != nil && receipt.LogicalPlan != "" && plan.volumePlan.recovery == nil {
		parallel, planErr := codebatch.LoadParallelPlan(root)
		if planErr != nil || parallel == nil || parallel.LogicalPlan != receipt.LogicalPlan {
			return "", false, &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		current, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(parallel.CodeVolumePath)))
		if readErr != nil {
			return "", false, &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		currentSHA := codebatch.BytesSHA256(current)
		if !plan.volumePlan.lockedReplayProven {
			if proven, replayErr := codebatch.ReplayProves(root, root, parallel, currentSHA); replayErr != nil || !proven {
				return "", false, &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
			}
		}
		if already, alreadyFail := checkParallelSiblingAlreadyAppliedLocked(root, parallel, current, plan); alreadyFail != nil {
			return "", false, alreadyFail
		} else if already {
			return "", true, nil
		}
		for index := range plan.volumePlan.unchangedGuards {
			if plan.volumePlan.unchangedGuards[index].VolumeID == cognition.ScopeCode &&
				plan.volumePlan.unchangedGuards[index].Path == parallel.CodeVolumePath {
				plan.volumePlan.unchangedGuards[index].SHA256 = currentSHA
			}
		}
	}
	// A Baseline-only publication (every target already at its postimage, as
	// when a resubmitted Entry is unchanged) must pass the same locked prewrite
	// check as a commit: the managed scope can break while the batch waits for
	// the lock, and the Baseline must not bind sources a broken scope no longer
	// governs. A recovery replay is proven by its own receipt instead.
	if plan.volumePlan.recovery == nil && (plan.volumePlan.codeReceipt != nil || len(plan.volumePlan.sourceFingerprints) > 0) {
		if managed, businessSHA, fail := validateVolumePlanPrewriteWithSnapshot(root, plan.volumePlan); fail != nil {
			return "", false, fail
		} else {
			plan.volumePlan.lockedManaged = managed
			plan.volumePlan.lockedBusinessSourceSHA = businessSHA
			plan.volumePlan.lockedPrewriteValidated = true
		}
	}
	priorPostimage := plan.volumePlan.recovery != nil && len(plan.volumePlan.targets) > 0
	complete, baselinePublished, note := advanceCognitionVolumeBaseline(root, state, plan)
	if !complete {
		plan.volumePlan.formalWritesStarted = priorPostimage || baselinePublished
		return note, false, nil
	}
	plan.volumePlan.formalWritesStarted = baselinePublished
	if plan.volumePlan.recovery != nil {
		if _, err := saveVolumeGovernanceReceipt(root, plan, plan.volumePlan.recovery); err != nil {
			return "", false, &Fail{Code: errInternal, Msg: mcpMessage("entries.recovery_receipt.governance_persist_failed", localeSafeWriteDetail(err.Error())), FormalWritesStarted: priorPostimage || baselinePublished}
		}
	}
	// A sibling whose Entries were already in place applied all the same: a
	// wave that only rebinds its sources, or a write a crash cut before its
	// record. Without the record the plan holds it outstanding for ever.
	if code := targetByVolume(plan.volumePlan.targets, cognition.ScopeCode); (code == nil || code.PreSHA == code.PostSHA) &&
		plan.volumePlan.recovery == nil && !parallelSiblingRecorded(root, plan) {
		if note := recordZeroWriteSiblingApplied(root, plan); note != "" {
			plan.volumePlan.formalWritesStarted = priorPostimage || baselinePublished
			return note, false, nil
		}
	} else if plan.volumePlan.recovery != nil {
		if note := recordRecoveredParallelSiblingApplied(root, plan); note != "" {
			plan.volumePlan.formalWritesStarted = priorPostimage || baselinePublished
			return note, false, nil
		}
	}
	// The Entries were already in place; formal_writes_started reflects whether
	// this call actually published new Baseline bytes (#150).
	ledgerEvent := ledger.Event{Op: "update_entries_batch_recover", PathsCount: len(plan.rels), DurationMs: time.Since(plan.start).Milliseconds(), Source: source,
		Result: ledger.ResultOK, RecoveredCount: len(plan.rels), DuplicateApplies: 1, RecoveryTransactionID: plan.batchKey,
		FormalWritesStarted: ledgerFlag(baselinePublished), BatchID: plannedBatchID(plan)}
	if err := ensureVolumeLedger(root, plan.rc.cfg.LedgerEnabled, ledgerEvent); err != nil {
		plan.volumePlan.formalWritesStarted = priorPostimage || baselinePublished
		return "entries_ledger_persist_failed", false, nil
	}
	if plan.volumePlan.recovery != nil && !retainRecovery {
		if _, _, err := archiveAtomicBatchRecoveryByKey(root, plan.batchKey); err != nil {
			plan.volumePlan.formalWritesStarted = priorPostimage || baselinePublished
			return writeMessage("entry.batch.recovery_cleanup_failed", localeSafeWriteDetail(err.Error())), false, nil
		}
	}
	plan.volumePlan.committedSnapshot = captureCommittedManagedSnapshot(root, plan)
	return note, true, nil
}

// candidateBindingFail turns a pre-receipt binding defect into the same shaped
// Repair Finding the receipt validators emit, so the model learns which
// candidate and which field to fix. The bare bad_args this replaced named
// nothing: a cheap model that had mistyped one candidate_id received the same
// rejection for every resubmission and gave up. kind is candidate_id,
// batch_id, or source_sha256; the field name and rule code follow the
// candidate's domain, because a database batch binds through the top-level
// batch_id while a Code batch binds through code_batch_id. The finding stays
// a machine binding fact and is repairable without any formal write.
func candidateBindingFail(msg string, item normalizedAtomicItem, kind, expected, actual string) *Fail {
	identity, domain, prefix := item.objectRef, cognition.ScopeDatabase, "database_candidate_"
	if item.rel != "" {
		identity, domain, prefix = "code:"+item.rel, cognition.ScopeCode, "code_candidate_"
	}
	field := kind
	if kind == "batch_id" && domain == cognition.ScopeCode {
		field = "code_batch_id"
	}
	rule := prefix + strings.TrimPrefix(kind, "candidate_") + "_mismatch"
	if kind == "candidate_id" {
		rule = prefix + "id_mismatch"
	}
	finding := cognition.RepairFinding{CandidateIndex: item.originalCandidateIndex, Path: item.rel,
		CanonicalObjectIdentity: identity, Domain: domain, Field: field, RuleCode: rule,
		Expected: field + "=" + expected, Actual: field + "=" + actual, Code: rule, ObjectRef: identity}
	return &Fail{Code: errBadArgs, Msg: msg, Findings: LocalizeRepairFindings([]cognition.RepairFinding{finding}), Repairable: true}
}

// reprojectParallelSiblingUnderLock lets a sibling of a parallel plan apply
// after another sibling landed first (L4). Planned against the Volume it
// loaded, the batch meets a different Volume under the lock; when the plan
// preimage plus the applied siblings replay to those bytes, the batch's
// Entry writes are projected again onto them, and the write goes on with
// the new pre and post digests. Any other difference is a foreign change
// and fails closed with the replan hint.
func reprojectParallelSiblingUnderLock(root string, plan *atomicBatchPlan) *Fail {
	volumePlan := plan.volumePlan
	if volumePlan == nil || volumePlan.codeReceipt == nil || volumePlan.codeReceipt.LogicalPlan == "" || volumePlan.recovery != nil {
		return nil
	}
	code := targetByVolume(volumePlan.targets, cognition.ScopeCode)
	if code == nil {
		parallel, planErr := codebatch.LoadParallelPlan(root)
		if planErr != nil || parallel == nil || parallel.LogicalPlan != volumePlan.codeReceipt.LogicalPlan {
			return &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		current, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(parallel.CodeVolumePath)))
		if readErr != nil {
			return &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		currentSHA := codebatch.BytesSHA256(current)
		if proven, replayErr := codebatch.ReplayProves(root, root, parallel, currentSHA); replayErr != nil || !proven {
			return &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		// Refresh Code Volume guard digests to the replay-proven current bytes
		// so a mixed zero-write Code + Database commit does not trip
		// guard_changed_after_write after writing aoci.database.txt.
		for index := range volumePlan.unchangedGuards {
			if volumePlan.unchangedGuards[index].VolumeID == cognition.ScopeCode {
				volumePlan.unchangedGuards[index].SHA256 = currentSHA
			}
		}
		if plan.changeEnvelope != nil && plan.changeEnvelope.guards != nil {
			if guard, exists := plan.changeEnvelope.guards[cognition.ScopeCode]; exists {
				guard.SHA256 = currentSHA
				plan.changeEnvelope.guards[cognition.ScopeCode] = guard
			}
		}
		_, alreadyFail := checkParallelSiblingAlreadyAppliedLocked(root, parallel, current, plan)
		return alreadyFail
	}
	current, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(code.Path)))
	if readErr != nil {
		return &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
	}
	currentSHA := codebatch.BytesSHA256(current)
	if volumePlan.lockedReplayProven && currentSHA == code.PreSHA {
		return nil
	}
	// Planning accepted any state the plan has been in; here, under the
	// lock, the bytes on disk must be the plan's latest state, the preimage
	// plus every applied sibling, even when they are the bytes this batch
	// was planned against. A Volume put back to an earlier state of the
	// plan is a foreign change like any other.
	parallel, planErr := codebatch.LoadParallelPlan(root)
	if planErr != nil || parallel == nil || parallel.LogicalPlan != volumePlan.codeReceipt.LogicalPlan {
		return &Fail{Code: errWriteConflict, Msg: "code_candidate_receipt_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
	}
	if proven, replayErr := codebatch.ReplayProves(root, root, parallel, currentSHA); replayErr != nil || !proven {
		return &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
	}
	if already, alreadyFail := checkParallelSiblingAlreadyAppliedLocked(root, parallel, current, plan); alreadyFail != nil || already {
		return alreadyFail
	}
	if currentSHA == code.PreSHA {
		return nil
	}
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return fail
	}
	if loaded.set.LayoutMode != cognition.LayoutVolumesV1 || loaded.set.Volumes[cognition.ScopeCode] == nil ||
		loaded.set.Volumes[cognition.ScopeCode].SHA256 != currentSHA {
		return &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
	}
	codeContext := volumeCodeRepoContext(root, loaded)
	codeEditor := index.NewBatchEditor(codeContext.text, root)
	outcomes := map[string]*UpdateOutcome{}
	for _, item := range plan.normalizedItems {
		if item.rel == "" {
			continue
		}
		if item.remove {
			// The orphan goes as planning removed it, by path, from the
			// Volume as it now stands.
			object := cognitionObjectByRef(loaded.set.Volumes[cognition.ScopeCode], "code:"+item.rel)
			if object == nil {
				return &Fail{Code: errWriteConflict, Msg: "code_candidate_volume_preimage_stale", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
			}
			if removeErr := codeEditor.RemoveForPath(item.rel, object.CanonicalLine); removeErr != nil {
				return &Fail{Code: errWriteConflict, Msg: writeMessage("remove.transform_failed", localeSafeWriteDetail(removeErr.Error()))}
			}
			outcomes[item.rel] = &UpdateOutcome{Action: writeMessage("entry.write.action.remove"), Rel: item.rel,
				OldLine: object.CanonicalLine, Removed: true}
			continue
		}
		outcome, _, itemFail := prepareUpdateEntryWithEditor(root, item.rel, item.newEntry, codeContext, codeEditor)
		if itemFail != nil {
			return itemFail
		}
		outcomes[item.rel] = outcome
	}
	nextText := codeEditor.Text()
	if findings := cognition.ValidateProjectedObjectVolume(loaded.set, cognition.ScopeCode, []byte(nextText)); len(findings) > 0 {
		return &Fail{Code: errImpactResolutionFailed, Msg: writeMessage("entry.volume.projected_invalid", findings[0].Code), Hint: writeMessage("entry.volume.hint.regenerate_candidate")}
	}
	projectedVolumeRaw := map[string][]byte{cognition.ScopeMeta: append([]byte{}, loaded.set.Meta.Raw...), cognition.ScopeCode: []byte(nextText)}
	if asset := loaded.set.Volumes[cognition.ScopeDatabase]; asset != nil {
		projectedVolumeRaw[cognition.ScopeDatabase] = append([]byte{}, asset.Raw...)
	}
	projectedSet, projectedFindings := cognition.BuildProjectedSet(root, canonicalProjectedRoot(loaded.set.Root.Raw), projectedVolumeRaw)
	if projectedSet == nil || len(projectedFindings) != 0 {
		detail := "projected_cognition_set_invalid"
		if len(projectedFindings) != 0 {
			detail = projectedFindings[0].Code
		}
		return &Fail{Code: errImpactResolutionFailed, Msg: writeMessage("entry.volume.projected_invalid", detail), Hint: writeMessage("entry.volume.hint.regenerate_candidate")}
	}
	if budget := volumegovernance.AssessProjectedBudget(loaded.cfg, projectedSet); budget.Mode == machinecontract.BudgetModeEnforce && len(budget.Violations) != 0 {
		return &Fail{Code: errCandidateInvalid, Msg: writeMessage("entry.write.budget_failed", budgetViolationDetail(budget.Violations[0]), strconv.Itoa(budget.WholeIndexTokens)),
			Hint: writeMessage("entry.write.hint.budget_reauthor")}
	}
	code.CurrentSHA, code.PreSHA, code.PostRaw, code.PostSHA = currentSHA, currentSHA, []byte(nextText), indexTextHash(nextText)
	for position := range plan.outcomes {
		if replacement, ok := outcomes[plan.outcomes[position].Rel]; ok {
			plan.outcomes[position] = replacement
		}
	}
	plan.indexHash = cognitionVolumeTransitionIdentity(volumePlan.targets, false)
	plan.finalText = cognitionVolumeTransitionIdentity(volumePlan.targets, true)
	return nil
}

// parallelSiblingRecorded reports a sibling whose applied record is already
// on file: a repeat of an applied batch records nothing again.
func parallelSiblingRecorded(root string, plan *atomicBatchPlan) bool {
	volumePlan := plan.volumePlan
	if volumePlan == nil || volumePlan.codeReceipt == nil || volumePlan.codeReceipt.LogicalPlan == "" {
		return false
	}
	parallel, err := codebatch.LoadParallelPlan(root)
	return err == nil && parallel != nil && codebatch.AppliedBatchIDs(root, parallel)[volumePlan.codeReceipt.BatchID]
}

// recordZeroWriteSiblingApplied records a sibling that changed no Volume
// byte, with no operation and the digest the Volume has. A write a crash cut
// before its record is not this case: its operations are not known here, so
// it leaves no record, the replay then no longer reproduces the Volume, and
// the plan is replanned from the bytes on disk as after any foreign change.
func recordZeroWriteSiblingApplied(root string, plan *atomicBatchPlan) string {
	volumePlan := plan.volumePlan
	if volumePlan == nil || volumePlan.codeReceipt == nil || volumePlan.codeReceipt.LogicalPlan == "" {
		return ""
	}
	parallel, err := codebatch.LoadParallelPlan(root)
	if err != nil || parallel == nil || parallel.LogicalPlan != volumePlan.codeReceipt.LogicalPlan {
		return ""
	}
	current, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(parallel.CodeVolumePath)))
	if readErr != nil {
		return "code_parallel_applied_persist_failed"
	}
	currentSHA := codebatch.BytesSHA256(current)
	if proven, replayErr := codebatch.ReplayProves(root, root, parallel, currentSHA); replayErr != nil || !proven {
		return ""
	}
	applied, loadErr := codebatch.LoadApplied(root, parallel)
	if loadErr != nil {
		return "code_parallel_applied_unreadable"
	}
	receipt := codebatch.AppliedReceipt{Version: codebatch.AppliedReceiptVersion, LogicalPlan: parallel.LogicalPlan,
		BatchID: volumePlan.codeReceipt.BatchID, Order: len(applied) + 1, PreSHA256: currentSHA, PostSHA256: currentSHA,
		Operations: []codebatch.AppliedOperation{}}
	if saveErr := codebatch.SaveApplied(root, receipt); saveErr != nil {
		return "code_parallel_applied_persist_failed"
	}
	return ""
}

// recordParallelSiblingApplied leaves the applied record of a sibling: its
// place in the apply order, the Code Volume digests around it, and the
// Entry writes as the editor made them, which a later sibling's Apply
// replays. A plan no longer on record means the sibling applied as a single
// batch, and nothing is recorded.
func recordParallelSiblingApplied(root string, plan *atomicBatchPlan) string {
	volumePlan := plan.volumePlan
	if volumePlan == nil || volumePlan.codeReceipt == nil || volumePlan.codeReceipt.LogicalPlan == "" {
		return ""
	}
	parallel, err := codebatch.LoadParallelPlan(root)
	if err != nil || parallel == nil || parallel.LogicalPlan != volumePlan.codeReceipt.LogicalPlan {
		return ""
	}
	code := targetByVolume(volumePlan.targets, cognition.ScopeCode)
	if code == nil {
		return ""
	}
	preSHA, postSHA := code.PreSHA, code.PostSHA
	applied, loadErr := codebatch.LoadApplied(root, parallel)
	if loadErr != nil {
		return "code_parallel_applied_unreadable"
	}
	operations := []codebatch.AppliedOperation{}
	for _, outcome := range plan.outcomes {
		if outcome == nil {
			continue
		}
		if outcome.Removed {
			operations = append(operations, codebatch.AppliedOperation{Path: outcome.Rel, Change: cognition.ImpactChangeDelete, OldEntry: outcome.OldLine})
			continue
		}
		if outcome.NewLine == "" {
			continue
		}
		operation := codebatch.AppliedOperation{Path: outcome.Rel, Change: cognition.ImpactChangeCreate, NewEntry: outcome.NewLine}
		if outcome.OldLine != "" {
			operation.Change, operation.OldEntry = cognition.ImpactChangeUpdate, outcome.OldLine
		}
		operations = append(operations, operation)
	}
	receipt := codebatch.AppliedReceipt{Version: codebatch.AppliedReceiptVersion, LogicalPlan: parallel.LogicalPlan,
		BatchID: volumePlan.codeReceipt.BatchID, Order: len(applied) + 1, PreSHA256: preSHA, PostSHA256: postSHA, Operations: operations}
	for _, earlier := range applied {
		if earlier.BatchID == receipt.BatchID {
			// An idempotent replay of this Apply keeps its original place.
			receipt.Order = earlier.Order
		}
	}
	if saveErr := codebatch.SaveApplied(root, receipt); saveErr != nil {
		return "code_parallel_applied_persist_failed"
	}
	return ""
}

// recordRecoveredParallelSiblingApplied verifies any existing applied sibling
// receipt—or restores a missing one—during reconcile recovery of a crash that
// happened after publishing the Code Volume postimage. When an active logical
// plan still owns this sibling and its Code Volume path, it checks:
//  1. the recovery receipt's Code asset matches the Code target and on-disk
//     postimage digest,
//  2. LoadApplied succeeds (blocking archival if any applied receipt path is
//     occupied by a directory, unreadable, corrupt, or has an invalid Order);
//     if this batch already has a receipt, its PreSHA256, PostSHA256, and full
//     replay from planPreimage must match recoveryAsset.PostSHA256, and
//  3. if this batch's receipt is missing, planPreimage + existing applied
//     receipts replay to recoveryAsset.PreSHA256 and appending the sibling's
//     reconstructed operations replays byte-for-byte to recoveryAsset.PostSHA256.
//
// If the active logical plan no longer owns this sibling or the plan preimage
// is absent, it writes no applied record and returns "" so proven recovery
// still closes without fabricating an unreplayable receipt. Any unreadable,
// invalid, or unpersistable applied receipt returns its machine note so
// recovery keeps the Intent active for retry.
func recordRecoveredParallelSiblingApplied(root string, plan *atomicBatchPlan) string {
	volumePlan := plan.volumePlan
	if volumePlan == nil || volumePlan.recovery == nil || volumePlan.codeReceipt == nil ||
		volumePlan.codeReceipt.LogicalPlan == "" ||
		volumePlan.databaseReceipt != nil || len(volumePlan.databaseBindings) > 0 {
		return ""
	}
	parallel, err := codebatch.LoadParallelPlan(root)
	if err != nil || parallel == nil ||
		parallel.LogicalPlan != volumePlan.codeReceipt.LogicalPlan ||
		!parallel.HasSibling(volumePlan.codeReceipt.BatchID) {
		return ""
	}
	code := targetByVolume(volumePlan.targets, cognition.ScopeCode)
	if code == nil || code.Path != parallel.CodeVolumePath || code.PreSHA == "" || code.PostSHA == "" {
		return ""
	}
	var recoveryAsset *atomicBatchRecoveryAsset
	for i := range volumePlan.recovery.Assets {
		asset := &volumePlan.recovery.Assets[i]
		if asset.VolumeID == cognition.ScopeCode && asset.Path == parallel.CodeVolumePath {
			recoveryAsset = asset
			break
		}
	}
	if recoveryAsset == nil || len(recoveryAsset.Preimage) == 0 ||
		recoveryAsset.PreSHA256 != code.PreSHA || recoveryAsset.PostSHA256 != code.PostSHA ||
		codebatch.BytesSHA256(recoveryAsset.Preimage) != recoveryAsset.PreSHA256 {
		return ""
	}
	current, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(parallel.CodeVolumePath)))
	if readErr != nil || codebatch.BytesSHA256(current) != recoveryAsset.PostSHA256 {
		return ""
	}
	applied, loadErr := codebatch.LoadApplied(root, parallel)
	if loadErr != nil {
		return "code_parallel_applied_unreadable"
	}
	existingIndex := -1
	for idx, earlier := range applied {
		if earlier.BatchID == volumePlan.codeReceipt.BatchID {
			if earlier.PreSHA256 != recoveryAsset.PreSHA256 || earlier.PostSHA256 != recoveryAsset.PostSHA256 {
				return "code_parallel_applied_invalid"
			}
			existingIndex = idx
			break
		}
	}
	planPreimage, preErr := codebatch.LoadPreimage(root, parallel)
	if preErr != nil {
		return ""
	}
	if existingIndex >= 0 {
		replayedPrefix, replayErr := codebatch.Replay(root, planPreimage, applied[:existingIndex+1])
		if replayErr != nil || codebatch.BytesSHA256(replayedPrefix) != recoveryAsset.PostSHA256 {
			return "code_parallel_applied_invalid"
		}
		if existingIndex < len(applied)-1 {
			replayedAll, allErr := codebatch.Replay(root, planPreimage, applied)
			if allErr != nil || codebatch.BytesSHA256(replayedAll) != recoveryAsset.PostSHA256 {
				return "code_parallel_applied_invalid"
			}
		}
		return ""
	}
	if len(applied) == 0 {
		if parallel.PreimageSHA256 != recoveryAsset.PreSHA256 || codebatch.BytesSHA256(planPreimage) != recoveryAsset.PreSHA256 {
			return ""
		}
	} else {
		if applied[len(applied)-1].PostSHA256 != recoveryAsset.PreSHA256 {
			return ""
		}
		replayedPre, replayErr := codebatch.Replay(root, planPreimage, applied)
		if replayErr != nil || codebatch.BytesSHA256(replayedPre) != recoveryAsset.PreSHA256 {
			return ""
		}
	}
	preDoc, _ := index.Parse(string(recoveryAsset.Preimage))
	if preDoc == nil {
		return ""
	}
	index.ResolveRelPaths(preDoc, root)
	sortedOutcomes := make([]*UpdateOutcome, 0, len(plan.outcomes))
	for _, outcome := range plan.outcomes {
		if outcome != nil && outcome.Rel != "" {
			sortedOutcomes = append(sortedOutcomes, outcome)
		}
	}
	sort.Slice(sortedOutcomes, func(i, j int) bool {
		return sortedOutcomes[i].Rel < sortedOutcomes[j].Rel
	})
	operations := make([]codebatch.AppliedOperation, 0, len(sortedOutcomes))
	for _, outcome := range sortedOutcomes {
		oldEntry := index.FindEntry(preDoc, outcome.Rel)
		if outcome.Removed {
			if oldEntry == nil {
				return ""
			}
			operations = append(operations, codebatch.AppliedOperation{
				Path: outcome.Rel, Change: cognition.ImpactChangeDelete, OldEntry: oldEntry.FullLine,
			})
			continue
		}
		if outcome.NewLine == "" {
			return ""
		}
		if oldEntry == nil {
			operations = append(operations, codebatch.AppliedOperation{
				Path: outcome.Rel, Change: cognition.ImpactChangeCreate, NewEntry: outcome.NewLine,
			})
		} else {
			operations = append(operations, codebatch.AppliedOperation{
				Path: outcome.Rel, Change: cognition.ImpactChangeUpdate, OldEntry: oldEntry.FullLine, NewEntry: outcome.NewLine,
			})
		}
	}
	receipt := codebatch.AppliedReceipt{
		Version:     codebatch.AppliedReceiptVersion,
		LogicalPlan: parallel.LogicalPlan,
		BatchID:     volumePlan.codeReceipt.BatchID,
		Order:       len(applied) + 1,
		PreSHA256:   recoveryAsset.PreSHA256,
		PostSHA256:  recoveryAsset.PostSHA256,
		Operations:  operations,
	}
	chain := append(append([]codebatch.AppliedReceipt(nil), applied...), receipt)
	replayedPost, replayErr := codebatch.Replay(root, planPreimage, chain)
	if replayErr != nil || codebatch.BytesSHA256(replayedPost) != recoveryAsset.PostSHA256 {
		return ""
	}
	if saveErr := codebatch.SaveApplied(root, receipt); saveErr != nil {
		return "code_parallel_applied_persist_failed"
	}
	return ""
}

func findAppliedSiblingReceipt(root string, parallel *codebatch.ParallelPlan, batchID string) (*codebatch.AppliedReceipt, *Fail) {
	applied, err := codebatch.LoadApplied(root, parallel)
	if err != nil {
		return nil, &Fail{
			Code:         errWriteConflict,
			Msg:          "code_parallel_applied_unreadable",
			Hint:         writeMessage("entry.batch.hint.replan"),
			ConflictKind: writeConflictPlanStale,
		}
	}
	for i := range applied {
		if applied[i].BatchID == batchID {
			receipt := applied[i]
			return &receipt, nil
		}
	}
	return nil, nil
}

// parallelAppliedMatchesOutcomes reports whether a concurrent submission for an
// already-applied sibling batch ID carries the exact same normalized Entry
// mutations (or identical zero-write rebind) as the recorded applied receipt.
func parallelAppliedMatchesOutcomes(
	root string,
	currentCode []byte,
	earlier codebatch.AppliedReceipt,
	normalized []normalizedAtomicItem,
	outcomes []*UpdateOutcome,
	hasDatabase bool,
) bool {
	if hasDatabase || len(normalized) == 0 {
		return false
	}
	codeItems := make(map[string]normalizedAtomicItem, len(normalized))
	for _, item := range normalized {
		if item.rel == "" {
			return false
		}
		codeItems[item.rel] = item
	}
	codeOutcomes := make(map[string]*UpdateOutcome, len(codeItems))
	for _, outcome := range outcomes {
		if outcome == nil {
			continue
		}
		if _, ok := codeItems[outcome.Rel]; !ok {
			return false
		}
		if _, dup := codeOutcomes[outcome.Rel]; dup {
			return false
		}
		codeOutcomes[outcome.Rel] = outcome
	}
	if len(codeOutcomes) != len(codeItems) {
		return false
	}
	if len(earlier.Operations) == 0 {
		// The earlier commit was a zero-write rebind: every item kept the
		// existing Code Volume entry untouched with no removals.
		doc, _ := index.Parse(string(currentCode))
		if doc == nil {
			return false
		}
		index.ResolveRelPaths(doc, root)
		for rel, outcome := range codeOutcomes {
			if outcome.Removed || outcome.NewLine == "" {
				return false
			}
			existing := index.FindEntry(doc, rel)
			if existing == nil || existing.FullLine != outcome.NewLine {
				return false
			}
		}
		return true
	}
	opsByPath := make(map[string]codebatch.AppliedOperation, len(earlier.Operations))
	for _, op := range earlier.Operations {
		if _, dup := opsByPath[op.Path]; dup {
			return false
		}
		opsByPath[op.Path] = op
	}
	if len(opsByPath) != len(codeOutcomes) {
		return false
	}
	for rel, outcome := range codeOutcomes {
		op, ok := opsByPath[rel]
		if !ok {
			return false
		}
		if outcome.Removed {
			if op.Change != cognition.ImpactChangeDelete {
				return false
			}
			continue
		}
		if op.Change != cognition.ImpactChangeCreate && op.Change != cognition.ImpactChangeUpdate {
			return false
		}
		if outcome.NewLine == "" || op.NewEntry != outcome.NewLine {
			return false
		}
	}
	return true
}

// checkParallelSiblingAlreadyAppliedLocked rechecks under .aoci/lock whether
// this parallel sibling batch ID was already applied by another session while
// this call waited for the lock. An exact duplicate reports (true, nil) so the
// caller returns idempotently with zero formal writes; any different content
// fails closed with zero writes and a stale-plan replan hint.
func checkParallelSiblingAlreadyAppliedLocked(
	root string,
	parallel *codebatch.ParallelPlan,
	currentCode []byte,
	plan *atomicBatchPlan,
) (bool, *Fail) {
	volumePlan := plan.volumePlan
	if volumePlan == nil || volumePlan.codeReceipt == nil || volumePlan.codeReceipt.LogicalPlan == "" || volumePlan.recovery != nil {
		return false, nil
	}
	earlier, fail := findAppliedSiblingReceipt(root, parallel, volumePlan.codeReceipt.BatchID)
	if fail != nil {
		return false, fail
	}
	if earlier == nil {
		return false, nil
	}
	hasDatabase := volumePlan.databaseReceipt != nil || len(volumePlan.databaseBindings) > 0
	if parallelAppliedMatchesOutcomes(root, currentCode, *earlier, plan.normalizedItems, plan.outcomes, hasDatabase) {
		volumePlan.alreadyApplied = true
		return true, nil
	}
	return false, &Fail{
		Code:         errWriteConflict,
		Msg:          "code_candidate_batch_already_applied",
		Hint:         writeMessage("entry.batch.hint.replan"),
		ConflictKind: writeConflictPlanStale,
	}
}

// planAlreadyAppliedParallelSiblingLocked handles a sibling batch that raced
// another session's mid-commit window, entered applyParallelSiblingUnderLock,
// and met its own applied record under .aoci/lock. When the submission still
// matches the issued targets and carries the exact same normalized Entries as
// the applied record, it returns an idempotent zero-write plan; any different
// content fails closed with code_candidate_batch_already_applied.
func planAlreadyAppliedParallelSiblingLocked(
	root string,
	loaded *cognitionRepoCtx,
	ordered []normalizedAtomicItem,
	codeBatchID string,
	ids codebatch.ParallelIdentities,
	submissions []codebatch.Submission,
	batchKey string,
	start time.Time,
) (*atomicBatchPlan, *Fail) {
	if loaded == nil || loaded.set == nil {
		return nil, nil
	}
	codeAsset := loaded.set.Volumes[cognition.ScopeCode]
	if codeAsset == nil {
		return nil, nil
	}
	receipt, parallel, matchErr := codebatch.ValidateParallelSubmissionLatest(root, root, codeBatchID, ids, submissions, true)
	if matchErr != nil || parallel == nil {
		return nil, nil
	}
	earlier, fail := findAppliedSiblingReceipt(root, parallel, codeBatchID)
	if fail != nil || earlier == nil {
		return nil, fail
	}
	codeContext := volumeCodeRepoContext(root, loaded)
	codeEditor := index.NewBatchEditor(codeContext.text, root)
	outcomes := make([]*UpdateOutcome, 0, len(ordered))
	rels := make([]string, 0, len(ordered))
	for _, item := range ordered {
		if item.rel == "" {
			return nil, &Fail{Code: errWriteConflict, Msg: "code_candidate_batch_already_applied", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		if item.remove {
			outcomes = append(outcomes, &UpdateOutcome{Action: writeMessage("entry.write.action.remove"), Rel: item.rel, Removed: true})
			rels = append(rels, item.rel)
			continue
		}
		outcome, _, itemFail := prepareUpdateEntryWithEditor(root, item.rel, item.newEntry, codeContext, codeEditor)
		if itemFail != nil {
			return nil, &Fail{Code: errWriteConflict, Msg: "code_candidate_batch_already_applied", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		outcomes = append(outcomes, outcome)
		rels = append(rels, item.rel)
	}
	if !parallelAppliedMatchesOutcomes(root, codeAsset.Raw, *earlier, ordered, outcomes, false) {
		return nil, &Fail{Code: errWriteConflict, Msg: "code_candidate_batch_already_applied", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
	}
	guards := map[string]cognitionGuard{}
	if loaded.set.Root.Descriptor.Path != "" && loaded.set.Root.SHA256 != "" {
		guards["root"] = cognitionGuard{Path: loaded.set.Root.Descriptor.Path, SHA256: loaded.set.Root.SHA256}
	}
	if loaded.set.Meta.Descriptor.Path != "" && loaded.set.Meta.SHA256 != "" {
		guards[cognition.ScopeMeta] = cognitionGuard{Path: loaded.set.Meta.Descriptor.Path, SHA256: loaded.set.Meta.SHA256}
	}
	if dbAsset := loaded.set.Volumes[cognition.ScopeDatabase]; dbAsset != nil && dbAsset.Descriptor.Path != "" && dbAsset.SHA256 != "" {
		guards[cognition.ScopeDatabase] = cognitionGuard{Path: dbAsset.Descriptor.Path, SHA256: dbAsset.SHA256}
	}
	envelope := &cognitionChangeEnvelope{
		Volume:   cognition.ScopeCode,
		Volumes:  []string{cognition.ScopeCode},
		WriteSet: []string{cognition.ScopeCode},
		guards:   guards,
	}
	participants := []cognitionVolumeWriteTarget{{
		VolumeID: cognition.ScopeCode, Path: codeAsset.Descriptor.Path,
		CurrentSHA: codeAsset.SHA256, PreSHA: codeAsset.SHA256, PostSHA: codeAsset.SHA256,
	}}
	paths := loaded.paths
	paths.IndexPath = filepath.Join(root, filepath.FromSlash(codeAsset.Descriptor.Path))
	rc := &repoCtx{cfg: loaded.cfg, paths: paths, text: string(codeAsset.Raw), bl: loaded.bl}
	identity := cognitionVolumeTransitionIdentity(participants, false)
	return &atomicBatchPlan{
		outcomes: outcomes, rels: rels, normalizedItems: ordered, rc: rc,
		indexHash: identity, finalText: identity, changeEnvelope: envelope,
		volumePlan: &cognitionVolumeBatchPlan{
			volumePaths:    []string{codeAsset.Descriptor.Path},
			codeReceipt:    &receipt,
			alreadyApplied: true,
		},
		batchKey: batchKey, start: start,
	}, nil
}

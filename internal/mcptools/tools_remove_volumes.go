package mcptools

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

var writeRemoveBaselineCAS = afs.AtomicWriteCAS

func planVolumeRemoveEntry(root, objectRef string, _ bool) (*removePlan, *Fail) {
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return nil, fail
	}
	if loaded.set.LayoutMode != cognition.LayoutVolumesV1 {
		return nil, &Fail{Code: errBadArgs, Msg: writeMessage("remove.path_invalid", "canonical Volume identity requires a Volumes layout")}
	}
	volumeID := cognition.ScopeDatabase
	if strings.HasPrefix(objectRef, "code:") {
		volumeID = cognition.ScopeCode
		path := strings.TrimPrefix(objectRef, "code:")
		if normalized, err := afs.NormalizeRelPath(path); err != nil || normalized != path {
			return nil, &Fail{Code: errPathUnsafe, Msg: writeMessage("remove.path_invalid", "invalid canonical Code identity")}
		}
	}
	asset := loaded.set.Volumes[volumeID]
	if asset == nil || asset.State != cognition.AssetPresent {
		return nil, &Fail{Code: errBadArgs, Msg: "remove_volume_unavailable"}
	}
	recovery, recoveryErr := loadRemoveRecovery(root, objectRef)
	if recoveryErr != nil && !os.IsNotExist(recoveryErr) {
		return nil, &Fail{Code: errInternal, Msg: writeMessage("remove.recovery_read_failed", localeSafeWriteDetail(recoveryErr.Error()))}
	}
	var staleReceipt *removeRecovery
	if recovery != nil {
		if !recovery.VolumeMode || recovery.ObjectRef != objectRef || recovery.VolumeID != volumeID ||
			recovery.VolumePath != asset.Descriptor.Path || recovery.VolumePostimage == "" {
			return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("remove.recovery_invalid")}
		}
		current := asset.SHA256
		object := cognitionObjectByRef(asset, objectRef)
		switch current {
		case recovery.PreIndexSHA256, recovery.PostIndexSHA256:
			plan := volumeRemovePlanFromRecovery(root, loaded, asset, recovery)
			plan.resumingReceipt = true
			if guardFail := validateVolumeRemoveGuards(root, plan, true); guardFail != nil {
				return nil, guardFail
			}
			if current == recovery.PreIndexSHA256 {
				if object == nil || object.CanonicalLine != recovery.RemovedLine {
					return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("remove.recovery_entry_reappeared")}
				}
				facts, orphanFail := proveVolumeOrphan(root, loaded, objectRef, volumeID)
				if orphanFail != nil {
					return nil, orphanFail
				}
				if recovery.OwnershipRepair {
					finding, proofFail := proveVolumeOwnershipRepair(root, loaded.set, facts, objectRef, volumeID)
					if proofFail != nil || finding == nil || finding.ExpectedOwner != recovery.PreservedOwner {
						if proofFail != nil {
							return nil, proofFail
						}
						return nil, &Fail{Code: errWriteConflict, Msg: "remove_ownership_repair_proof_changed"}
					}
				}
			} else {
				if object != nil {
					return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("remove.recovery_postimage_drift")}
				}
				plan.alreadyApplied = true
			}
			return plan, nil
		default:
			// The Volume has moved past this receipt: later transactions committed
			// against the Volume as it then was, so neither the receipt's preimage
			// nor its guards can hold again. Until v0.1.0-rc15 every retry stopped
			// here with recovery_postimage_drift while the receipt kept full
			// cognition delivery blocked (#74). The receipt is judged by its object.
			if object == nil {
				// The object is gone, so the removal's postcondition holds and only
				// the receipt is unfinished: the commit closes it as superseded,
				// writing nothing but the Ledger line and the completion marker.
				plan := volumeRemovePlanFromRecovery(root, loaded, asset, recovery)
				plan.superseded = true
				plan.staleReceipt = recovery
				plan.out.Superseded = true
				return plan, nil
			}
			if recovery.Completed || object.CanonicalLine != recovery.RemovedLine {
				// The object came back after a completed removal, or with
				// different text than the receipt recorded: the decision that
				// receipt carried no longer describes this object, so a retry
				// cannot stand in for a new one.
				return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("remove.recovery_entry_reappeared"),
					Hint: writeMessage("remove.hint.new_decision")}
			}
			// The object is still here unchanged, so the removal never applied
			// and the receipt binds a Volume version that no longer exists. The
			// commit discards it under the lock, and this call is the fresh
			// removal decision planned from the current Volume.
			staleReceipt = recovery
		}
	}

	object := cognitionObjectByRef(asset, objectRef)
	if object == nil {
		return nil, &Fail{Code: errBadArgs, Msg: writeMessage("remove.entry_missing", objectRef)}
	}
	facts, orphanFail := proveVolumeOrphan(root, loaded, objectRef, volumeID)
	if orphanFail != nil {
		return nil, orphanFail
	}
	ownershipFinding, ownershipFail := proveVolumeOwnershipRepair(root, loaded.set, facts, objectRef, volumeID)
	if ownershipFail != nil {
		return nil, ownershipFail
	}
	guardSet := []string{}
	if ownershipFinding != nil {
		// A machine-produced ownership finding proves the object survives under a
		// preserved formal owner, so the ordinary Impact pass has nothing to add.
		guardSet = append(guardSet, cognition.OwnerRoot, cognition.OwnerMeta)
		guardSet = append(guardSet, loaded.set.DeclaredOrder...)
	} else {
		// An R elsewhere still pointing at this object is no reason to refuse: the removal leaves a dangling semantic annotation, which
		// the model handles itself the next time it reads the complete index. Impact is only responsible for computing which volumes to lock.
		budgetPolicy := loaded.cfg.EffectiveCognitionBudget()
		impact, impactErr := cognition.ResolveImpactWithBudget(loaded.set, []cognition.ImpactCandidate{{
			Change: cognition.ImpactChangeDelete, ObjectRef: objectRef, OriginalCandidateIndex: 1,
		}}, &budgetPolicy)
		if impactErr != nil {
			return nil, &Fail{Code: errBadArgs, Msg: "remove_orphan_impact_resolution_failed"}
		}
		guardSet = impact.GuardSet
	}
	newText, removeErr := removeObjectLine(root, asset, volumeID, objectRef, object)
	if removeErr != nil {
		return nil, &Fail{Code: errWriteConflict, Msg: writeMessage("remove.transform_failed", localeSafeWriteDetail(removeErr.Error()))}
	}
	if findings := cognition.ValidateProjectedObjectVolume(loaded.set, volumeID, []byte(newText)); len(findings) != 0 {
		return nil, &Fail{Code: errCandidateInvalid, Msg: writeMessage("entry.volume.projected_invalid", findings[0].Code)}
	}

	baselineRaw, readErr := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
	if readErr != nil || loaded.bl == nil {
		return nil, &Fail{Code: errWriteConflict, Msg: "remove_volume_baseline_required"}
	}
	postFingerprint := asManagedIndexFingerprint(loaded.bl, baseline.HashBytes(asset.Descriptor.Path, []byte(newText)))
	baseline.UpdateOne(loaded.bl, asset.Descriptor.Path, postFingerprint)
	if volumeID == cognition.ScopeCode && ownershipFinding == nil {
		rel := strings.TrimPrefix(objectRef, "code:")
		if rel != "" && rel != asset.Descriptor.Path {
			if before, exists := loaded.bl.Files[rel]; exists && baseline.EffectiveRole(before) == machinecontract.ScopeRoleIndex {
				baseline.RemoveOne(loaded.bl, rel)
			}
		}
	}
	if volumeID == cognition.ScopeDatabase {
		if err := baseline.RemoveDatabaseCognitionBinding(loaded.bl, objectRef); err != nil {
			return nil, &Fail{Code: errWriteConflict, Msg: "remove_database_binding_required"}
		}
	}
	loaded.bl.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	baselinePost, marshalErr := baseline.MarshalExact(loaded.bl)
	if marshalErr != nil {
		return nil, &Fail{Code: errInternal, Msg: "remove_baseline_postimage_invalid"}
	}
	guardSHA := volumeRemoveGuardSHA(loaded.set, guardSet)
	evidenceIdentity, evidenceErr := savedEvidenceGuardIdentity(root, loaded.cfg, volumeID)
	if evidenceErr != nil {
		return nil, &Fail{Code: errWriteConflict, Msg: "remove_evidence_guard_unavailable"}
	}
	cfgCopy := *loaded.cfg
	cfgCopy.IndexPath = asset.Descriptor.Path
	rc := &repoCtx{cfg: &cfgCopy, paths: config.AOCIPaths(root, asset.Descriptor.Path),
		text: string(asset.Raw), doc: asset.Document, bl: loaded.bl}
	outcome := &RemoveOutcome{Rel: objectRef, RemovedLine: object.CanonicalLine, StaleReceiptDiscarded: staleReceipt != nil}
	if ownershipFinding != nil {
		outcome.OwnershipRepair = true
		outcome.PreservedOwner = ownershipFinding.ExpectedOwner
	}
	return &removePlan{
		out: outcome, newText: newText, staleReceipt: staleReceipt,
		rc: rc, indexHash: asset.SHA256, orphanOnly: true, volumeMode: true,
		objectRef: objectRef, volumeID: volumeID, guardSHA256: guardSHA, evidenceIdentity: evidenceIdentity,
		baselinePreSHA256: indexTextHash(string(baselineRaw)), baselinePostSHA256: indexTextHash(string(baselinePost)),
		baselinePostimage: string(baselinePost),
	}, nil
}

// removeObjectLine drops one object's line from the Volume text. A Code object
// is removed by its repository-relative path, so a byte-identical line in
// another directory section (a staged copy of the same file, #117) is left
// alone; the line-keyed remover refused those as "duplicate pollution" and the
// orphan could never go while its live twin stayed. A Database object has no
// path, and its identity is unique within the Volume, so the line is its key.
func removeObjectLine(root string, asset *cognition.Asset, volumeID, objectRef string, object *cognition.Object) (string, error) {
	if volumeID == cognition.ScopeCode {
		return index.RemoveEntryForPath(string(asset.Raw), root, strings.TrimPrefix(objectRef, "code:"), object.CanonicalLine)
	}
	return index.RemoveEntry(string(asset.Raw), object.CanonicalLine)
}

func volumeRemovePlanFromRecovery(root string, loaded *cognitionRepoCtx, asset *cognition.Asset, recovery *removeRecovery) *removePlan {
	cfgCopy := *loaded.cfg
	cfgCopy.IndexPath = recovery.VolumePath
	return &removePlan{
		out: &RemoveOutcome{Rel: recovery.ObjectRef, RemovedLine: recovery.RemovedLine,
			OwnershipRepair: recovery.OwnershipRepair, PreservedOwner: recovery.PreservedOwner}, newText: recovery.VolumePostimage,
		rc:        &repoCtx{cfg: &cfgCopy, paths: config.AOCIPaths(root, recovery.VolumePath), text: string(asset.Raw), doc: asset.Document, bl: loaded.bl},
		indexHash: recovery.PreIndexSHA256, orphanOnly: true, volumeMode: true,
		objectRef: recovery.ObjectRef, volumeID: recovery.VolumeID, guardSHA256: recovery.GuardSHA256,
		evidenceIdentity: recovery.EvidenceIdentity, baselinePreSHA256: recovery.BaselinePreSHA256,
		baselinePostSHA256: recovery.BaselinePostSHA256, baselinePostimage: recovery.BaselinePostimage,
		ledgerTransactionID: recovery.LedgerTransactionID,
	}
}

func proveVolumeOrphan(root string, loaded *cognitionRepoCtx, objectRef, volumeID string) (*volumegovernance.Facts, *Fail) {
	facts, err := volumegovernance.Assess(root, loaded.cfg, loaded.set)
	if err != nil {
		return nil, &Fail{Code: errWriteConflict, Msg: "remove_orphan_facts_unavailable"}
	}
	if volumeID == cognition.ScopeCode {
		path := strings.TrimPrefix(objectRef, "code:")
		for _, orphan := range facts.CodeDrift.Orphan {
			if orphan == path {
				return facts, nil
			}
		}
	} else {
		for _, item := range facts.DatabaseCognition.Items {
			if item.ObjectRef == objectRef && item.State == machinecontract.DatabaseCognitionOrphan {
				return facts, nil
			}
		}
	}
	// Orphan proof follows the active Baseline. While a Managed Scope edit is
	// still pending (#112: an exclude rule added after the file was indexed),
	// the active scope still indexes the path, so no Maintain will ever name
	// it as an orphan until the change is activated; say so instead of sending
	// the caller round the Maintain loop.
	if volumeID == cognition.ScopeCode && factsReportScopeChangeRequired(facts) {
		return facts, &Fail{Code: errBadArgs,
			Msg:  "remove_target_not_proven_orphan: " + writeMessage("remove.orphan_blocked_by_scope_change", strings.TrimPrefix(objectRef, "code:"), "aoci "+machinecontract.RemediationCommandScopeActivate),
			Hint: "activate_pending_scope_change_then_run_aoci_maintain"}
	}
	return facts, &Fail{Code: errBadArgs, Msg: "remove_target_not_proven_orphan", Hint: "run_aoci_maintain_and_use_its_exact_orphan_candidate"}
}

func factsReportScopeChangeRequired(facts *volumegovernance.Facts) bool {
	if facts == nil {
		return false
	}
	for _, finding := range facts.Findings {
		if finding.Code == "scope_change_required" {
			return true
		}
	}
	return false
}

// proveVolumeOwnershipRepair recognizes only the exact shared-governance
// finding for a misplaced Code Entry. Callers cannot request this exception:
// expected/actual ownership, the safe action, and the preserved formal owner
// all come from current machine facts and the loaded CognitionSet.
func proveVolumeOwnershipRepair(
	root string,
	set *cognition.Set,
	facts *volumegovernance.Facts,
	objectRef, volumeID string,
) (*volumegovernance.Finding, *Fail) {
	if set == nil || facts == nil || volumeID != cognition.OwnerCode || !strings.HasPrefix(objectRef, "code:") {
		return nil, nil
	}
	path := strings.TrimPrefix(objectRef, "code:")
	var matched *volumegovernance.Finding
	for index := range facts.Findings {
		finding := &facts.Findings[index]
		if finding.Cause != "volume_ownership_conflict" || finding.Domain != volumeID || finding.Target != path {
			continue
		}
		if matched != nil {
			return nil, &Fail{Code: errWriteConflict, Msg: "remove_ownership_repair_proof_ambiguous"}
		}
		matched = finding
	}
	if matched == nil {
		return nil, nil
	}
	if otherReceiptsPending(facts, filepath.Base(removeRecoveryPath(root, objectRef))) || facts.ThirdPartyConflict || !facts.StructureValid ||
		matched.Code != "code_orphan" || matched.AffectedPath != path ||
		matched.SafeRepairAction != "aoci_remove_entry path="+objectRef ||
		matched.ExpectedOwner == "" || matched.ExpectedOwner == matched.ActualOwner ||
		matched.ActualOwner != volumeID || matched.ExpectedOwner != cognition.ExpectedOwner(objectRef) ||
		!formalOwnerPresent(set, matched.ExpectedOwner, path) {
		return nil, &Fail{Code: errWriteConflict, Msg: "remove_ownership_repair_proof_invalid"}
	}
	return matched, nil
}

func formalOwnerPresent(set *cognition.Set, owner, path string) bool {
	var asset *cognition.Asset
	switch owner {
	case cognition.OwnerRoot:
		asset = &set.Root
	case cognition.OwnerMeta:
		asset = &set.Meta
	case cognition.OwnerCode, cognition.OwnerDatabase:
		asset = set.Volumes[owner]
	default:
		return false
	}
	return asset != nil && asset.State == cognition.AssetPresent && filepath.ToSlash(asset.Descriptor.Path) == path
}

func volumeRemoveGuardSHA(set *cognition.Set, guards []string) map[string]string {
	result := map[string]string{}
	for _, guard := range guards {
		switch guard {
		case "root":
			result[guard] = set.Root.SHA256
		case "meta":
			result[guard] = set.Meta.SHA256
		default:
			if asset := set.Volumes[guard]; asset != nil {
				result[guard] = asset.SHA256
			}
		}
	}
	return result
}

func savedEvidenceGuardIdentity(root string, cfg *config.Config, volumeID string) (string, error) {
	if volumeID != cognition.ScopeDatabase {
		return "not_applicable", nil
	}
	accepted, exists, err := dbevidence.LoadBaseline(root)
	if err != nil || !exists {
		return "", fmt.Errorf("accepted evidence unavailable")
	}
	type sourceGuard struct {
		SourceID string `json:"source_id"`
		SHA256   string `json:"snapshot_sha256"`
	}
	sources := []sourceGuard{}
	for _, source := range cfg.DatabaseSources {
		if !source.Enabled || !dbevidence.EngineCollectable(source.Engine) {
			continue
		}
		_, snapshot, snapshotExists, snapshotErr := dbevidence.LoadSnapshot(root, source.SourceID)
		if snapshotErr != nil || !snapshotExists {
			return "", fmt.Errorf("saved evidence unavailable")
		}
		sources = append(sources, sourceGuard{SourceID: source.SourceID, SHA256: snapshot.SourceSnapshotSHA256})
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].SourceID < sources[j].SourceID })
	data, err := json.Marshal(struct {
		Baseline dbevidence.Baseline `json:"baseline"`
		Sources  []sourceGuard       `json:"sources"`
	}{Baseline: accepted, Sources: sources})
	if err != nil {
		return "", err
	}
	return indexTextHash(string(data)), nil
}

func validateVolumeRemoveGuards(root string, plan *removePlan, allowTargetPostimage bool) *Fail {
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return &Fail{Code: errWriteConflict, Msg: "remove_volume_configuration_guard_changed"}
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		return &Fail{Code: errWriteConflict, Msg: "remove_volume_cognition_guard_unavailable"}
	}
	for guard, expected := range plan.guardSHA256 {
		actual := ""
		switch guard {
		case "root":
			actual = set.Root.SHA256
		case "meta":
			actual = set.Meta.SHA256
		default:
			if asset := set.Volumes[guard]; asset != nil {
				actual = asset.SHA256
			}
		}
		if guard == plan.volumeID && allowTargetPostimage && actual == indexTextHash(plan.newText) {
			continue
		}
		if actual != expected {
			return &Fail{Code: errWriteConflict, Msg: "remove_volume_guard_changed: " + guard}
		}
	}
	evidenceIdentity, evidenceErr := savedEvidenceGuardIdentity(root, cfg, plan.volumeID)
	if evidenceErr != nil || evidenceIdentity != plan.evidenceIdentity {
		return &Fail{Code: errWriteConflict, Msg: "remove_evidence_guard_changed"}
	}
	return nil
}

func revalidateVolumeRemoveOrphanUnderLock(root string, plan *removePlan) *Fail {
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return &Fail{Code: errWriteConflict, Msg: "remove_volume_cognition_guard_unavailable"}
	}
	facts, orphanFail := proveVolumeOrphan(root, loaded, plan.objectRef, plan.volumeID)
	if orphanFail != nil {
		return orphanFail
	}
	finding, proofFail := proveVolumeOwnershipRepair(root, loaded.set, facts, plan.objectRef, plan.volumeID)
	if proofFail != nil {
		return proofFail
	}
	if plan.out.OwnershipRepair {
		if finding == nil || finding.ExpectedOwner != plan.out.PreservedOwner {
			return &Fail{Code: errWriteConflict, Msg: "remove_ownership_repair_proof_changed"}
		}
	} else if finding != nil {
		return &Fail{Code: errWriteConflict, Msg: "remove_ownership_repair_proof_changed"}
	}
	return nil
}

func commitVolumeRemove(root, source string, plan *removePlan) *Fail {
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		if errors.Is(err, afs.ErrLockTimeout) {
			return lockTimeoutFail(err)
		}
		return &Fail{Code: errWriteConflict, Msg: writeMessage("remove.lock_failed", localeSafeWriteDetail(err.Error()))}
	}
	defer lock.Release()
	if check, blocked := checkMCPGenerationGuard(root, ""); blocked {
		return generationGuardFail(check)
	}
	if transactionFail := pendingHeaderTransactionFail(root); transactionFail != nil {
		return transactionFail
	}
	if fail := rejectOtherRemovePending(root, plan); fail != nil {
		return fail
	}
	// Completion is a terminal Ledger event, so a Ledger the team configuration
	// has disabled is refused here, before the receipt, the Volume, and the
	// Baseline are written; refusing after them left every removal applied but
	// unfinished (#121).
	if !plan.rc.cfg.LedgerEnabled {
		return &Fail{Code: errWriteConflict, Msg: "remove_ledger_disabled", Hint: writeMessage("remove.hint.ledger_disabled")}
	}
	if plan.superseded {
		return closeSupersededRemove(root, source, plan, func() *Fail {
			cfg, err := config.LoadReadOnly(root)
			if err != nil {
				return &Fail{Code: errWriteConflict, Msg: "remove_volume_configuration_guard_changed"}
			}
			set, err := cognition.Load(root, cfg.IndexPath)
			if err != nil || cognitionObjectByRef(set.Volumes[plan.volumeID], plan.objectRef) != nil {
				return &Fail{Code: errWriteConflict, Msg: "remove_superseded_object_reappeared"}
			}
			return nil
		})
	}
	if guardFail := validateVolumeRemoveGuards(root, plan, true); guardFail != nil {
		return guardFail
	}
	baselinePath := filepath.Join(root, ".aoci", "baseline.json")
	if !plan.resumingReceipt {
		// Fresh removal with no existing receipt naming these targets: only
		// delete-only settlement is permitted, BEFORE preimage verification or
		// saving any new receipt.
		if _, err := afs.SettlePendingAtomicWriteCASDeleteOnly(plan.rc.paths.IndexPath); err != nil {
			return &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.pending_atomic_write", plan.rc.cfg.IndexPath), Hint: writeMessage("entry.batch.hint.pending_atomic_write"), ConflictKind: writeConflictPendingAtomicWrite}
		}
		if _, err := afs.SettlePendingAtomicWriteCASDeleteOnly(baselinePath); err != nil {
			return &Fail{Code: errWriteConflict, Msg: writeMessage("entry.batch.pending_atomic_write", ".aoci/baseline.json"), Hint: writeMessage("entry.batch.hint.pending_atomic_write"), ConflictKind: writeConflictPendingAtomicWrite}
		}
		// T2-01: Verify both Volume and Baseline preimages under .aoci/lock
		// BEFORE discarding any stale receipt or persisting a new recovery receipt
		// so a concurrent Baseline advance cannot strand an unrecoverable receipt.
		volumePreRaw, readErr := os.ReadFile(plan.rc.paths.IndexPath)
		if readErr != nil {
			return &Fail{Code: errInternal, Msg: "remove_volume_read_failed"}
		}
		if indexTextHash(string(volumePreRaw)) != plan.indexHash {
			return &Fail{Code: errWriteConflict, Msg: "remove_volume_third_party_conflict", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		baselinePreRaw, baselineErr := os.ReadFile(baselinePath)
		if baselineErr != nil {
			return &Fail{Code: errInternal, Msg: "remove_baseline_read_failed"}
		}
		if indexTextHash(string(baselinePreRaw)) != plan.baselinePreSHA256 {
			return &Fail{Code: errWriteConflict, Msg: "remove_baseline_third_party_conflict", Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
		}
		// T2-02: Re-prove orphan status and ownership-repair proof under .aoci/lock
		// so a file restored between planning and lock acquisition is never silently
		// removed from the Volume and Baseline.
		if proofFail := revalidateVolumeRemoveOrphanUnderLock(root, plan); proofFail != nil {
			return proofFail
		}
	}
	// The stale receipt goes only now, after the guards, preimages, and locked
	// orphan proof have passed and immediately before the fresh receipt takes its
	// place, so a commit that refuses leaves the receipt where it was.
	if plan.staleReceipt != nil {
		if fail := discardStaleReceipt(root, source, plan); fail != nil {
			return fail
		}
	}
	transactionID := plan.ledgerTransactionID
	if plan.resumingReceipt && (transactionID == "" || transactionID == removeTransactionID(root, plan.objectRef)) {
		transactionID = volumeRemoveTransactionID(root, source, removeRecovery{
			Rel:                plan.objectRef,
			PreIndexSHA256:     plan.indexHash,
			PostIndexSHA256:    indexTextHash(plan.newText),
			BaselinePreSHA256:  plan.baselinePreSHA256,
			BaselinePostSHA256: plan.baselinePostSHA256,
		})
	}
	if transactionID == "" {
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return &Fail{Code: errInternal, Msg: "remove_transaction_id_unavailable"}
		}
		transactionID = hex.EncodeToString(nonce[:])
	}
	recovery := removeRecovery{
		Version: 2, Rel: plan.objectRef, RemovedLine: plan.out.RemovedLine,
		PreIndexSHA256: plan.indexHash, PostIndexSHA256: indexTextHash(plan.newText), VolumeMode: true,
		ObjectRef: plan.objectRef, VolumeID: plan.volumeID, VolumePath: plan.rc.cfg.IndexPath,
		VolumePostimage: plan.newText, GuardSHA256: plan.guardSHA256, EvidenceIdentity: plan.evidenceIdentity,
		BaselinePreSHA256: plan.baselinePreSHA256, BaselinePostSHA256: plan.baselinePostSHA256,
		BaselinePostimage: plan.baselinePostimage, OwnershipRepair: plan.out.OwnershipRepair,
		PreservedOwner:      plan.out.PreservedOwner,
		LedgerTransactionID: transactionID,
	}
	if err := saveRemoveRecovery(root, recovery); err != nil {
		return &Fail{Code: errInternal, Msg: writeMessage("remove.recovery_save_failed", localeSafeWriteDetail(err.Error()))}
	}
	if plan.resumingReceipt {
		if err := afs.SettlePendingAtomicWriteCAS(plan.rc.paths.IndexPath); err != nil {
			return &Fail{Code: errWriteConflict, Msg: "remove_volume_exchange_unsettled"}
		}
		if err := afs.SettlePendingAtomicWriteCAS(baselinePath); err != nil {
			return &Fail{Code: errWriteConflict, Msg: "remove_baseline_exchange_unsettled"}
		}
	}
	volumeRaw, readErr := os.ReadFile(plan.rc.paths.IndexPath)
	if readErr != nil {
		return &Fail{Code: errInternal, Msg: "remove_volume_read_failed"}
	}
	volumeSHA := indexTextHash(string(volumeRaw))
	if volumeSHA == recovery.PreIndexSHA256 {
		if plan.resumingReceipt {
			// Resuming a zero-write receipt: verify Baseline preimage and orphan
			// proof under lock before mutating the Volume.
			baselineCheckRaw, baselineCheckErr := os.ReadFile(baselinePath)
			if baselineCheckErr != nil {
				return &Fail{Code: errInternal, Msg: "remove_baseline_read_failed"}
			}
			if indexTextHash(string(baselineCheckRaw)) != recovery.BaselinePreSHA256 {
				return &Fail{Code: errWriteConflict, Msg: "remove_baseline_third_party_conflict"}
			}
			if proofFail := revalidateVolumeRemoveOrphanUnderLock(root, plan); proofFail != nil {
				return proofFail
			}
		}
		if err := writeRemoveIndex(plan.rc.paths.IndexPath, []byte(recovery.VolumePostimage), recovery.PreIndexSHA256); err != nil {
			// The receipt is the only way to finish a write that did land, so
			// it goes only when the Volume provably still holds its preimage
			// (audit G2-02), as an Entries write decides.
			_ = afs.RecoverAtomicWriteCAS(plan.rc.paths.IndexPath)
			if after, readErr := os.ReadFile(plan.rc.paths.IndexPath); readErr == nil && indexTextHash(string(after)) == recovery.PreIndexSHA256 {
				_ = removeRecoveryFile(removeRecoveryPath(root, plan.objectRef))
			}
			detail := afs.AtomicCASFailureFacts(err)
			if detail == "" {
				detail = localeSafeWriteDetail(err.Error())
			} else {
				detail = writeMessage("entry.write.cas_failure_facts", detail)
			}
			return &Fail{Code: errWriteConflict, Msg: writeMessage("remove.index_write_failed", detail)}
		}
	} else if volumeSHA != recovery.PostIndexSHA256 {
		if !plan.resumingReceipt {
			_ = removeRecoveryFile(removeRecoveryPath(root, plan.objectRef))
		}
		return &Fail{Code: errWriteConflict, Msg: "remove_volume_third_party_conflict"}
	}
	baselineRaw, baselineErr := os.ReadFile(baselinePath)
	if baselineErr != nil {
		return &Fail{Code: errInternal, Msg: "remove_baseline_read_failed"}
	}
	baselineSHA := indexTextHash(string(baselineRaw))
	if baselineSHA == recovery.BaselinePreSHA256 {
		if err := writeRemoveBaselineCAS(baselinePath, []byte(recovery.BaselinePostimage), recovery.BaselinePreSHA256); err != nil {
			return &Fail{Code: errWriteConflict, Msg: "remove_baseline_cas_failed"}
		}
	} else if baselineSHA != recovery.BaselinePostSHA256 {
		return &Fail{Code: errWriteConflict, Msg: "remove_baseline_third_party_conflict"}
	}
	// plan.rc.cfg.IndexPath names the object Volume; the set loads from the
	// Root, or the check read nothing and passed (audit G2-01).
	rootCfg, cfgErr := config.LoadReadOnly(root)
	if cfgErr != nil {
		return &Fail{Code: errInternal, Msg: "remove_volume_postimage_unconfirmed"}
	}
	set, loadErr := cognition.Load(root, rootCfg.IndexPath)
	if loadErr != nil || set.LayoutMode != cognition.LayoutVolumesV1 || set.Volumes[plan.volumeID] == nil ||
		cognitionObjectByRef(set.Volumes[plan.volumeID], plan.objectRef) != nil {
		return &Fail{Code: errInternal, Msg: "remove_volume_postimage_unconfirmed"}
	}
	if plan.out.OwnershipRepair {
		if guardFail := validateVolumeRemoveGuards(root, plan, true); guardFail != nil {
			return guardFail
		}
	}
	// A removal changes what work is left: a build one session was marked as
	// working alone is judged afresh by the next Maintain.
	codebatch.ClearSoloBuild(root)
	event := volumeRemoveTerminalEvent(source, transactionID, recovery)
	ledgerErr := cognitiontxn.EnsureLedger(root, plan.rc.cfg.LedgerEnabled, event)
	if plan.resumingReceipt && ledgerErr != nil {
		ledgerErr = cognitiontxn.EnsureLedgerForRecovery(root, plan.rc.cfg.LedgerEnabled, event)
	}
	if ledgerErr != nil {
		return &Fail{Code: errInternal, Msg: "remove_ledger_completion_failed: " + localeSafeWriteDetail(ledgerErr.Error()),
			Hint: writeMessage("remove.hint.retry_recovery")}
	}
	if err := removeRecoveryFile(removeRecoveryPath(root, plan.objectRef)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &Fail{Code: errInternal, Msg: "remove_recovery_cleanup_failed"}
	}
	return nil
}

// otherReceiptsPending reports whether a pending receipt other than this
// removal's own is outstanding. The removal's receipt is what a resume, a
// superseded closure, or a discard exists to finish, so it can never be the
// reason those paths refuse; any other receipt is.
func otherReceiptsPending(facts *volumegovernance.Facts, own string) bool {
	if facts == nil {
		return false
	}
	for _, file := range facts.PendingTransactionFiles {
		if file != own {
			return true
		}
	}
	return false
}

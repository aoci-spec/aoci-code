// The lightweight governance terminal-state recheck after an MCP atomic Apply.
package mcptools

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/curation"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedstate"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

var beforeAutoAlignmentSnapshot = func(string) {}
var afterAutoAlignmentVolumesRead = func(string) {}
var acquireAutoAlignmentLock = afs.AcquireIndexLock

type autoApplyAlignment struct {
	aligned             bool
	hasDatabaseEvidence bool
	remaining           int
	semanticRemaining   int
	findings            []string
	receipt             cognitionReceipt
	finishSiblings      bool
	terminalProof       *TerminalProof
	rootOverview        *rootOverviewInvite
	nextCommands        []string
	snapshotLockFailure string
	transportBudget     int
}

func hasCollectableDatabaseEvidence(facts *volumegovernance.Facts) bool {
	return facts != nil && facts.DatabaseEvidence.State != "" && facts.DatabaseEvidence.State != "not_applicable"
}

func inspectAutoAlignment(root, mcpServiceVersion string, outcome *AtomicBatchOutcome, wantProof bool) autoApplyAlignment {
	// The commit has released the index lock. A sibling may have applied in
	// between. Hold the same lock from the first read through the proof so
	// the Volumes, Baseline, and sibling records describe one committed state.
	beforeAutoAlignmentSnapshot(root)
	lock, err := acquireAutoAlignmentLock(root)
	if err != nil {
		return autoApplyAlignment{
			snapshotLockFailure: mcpMessage("entry.batch.alignment_snapshot_unavailable", maintainLockFailure(err).Msg),
			receipt:             newCognitionReceipt(root, mcpServiceVersion, "", cognitionScopeRepositoryFull),
		}
	}
	defer func() { _ = lock.Release() }()
	loaded, fail := loadCognitionCtxBeforeBaseline(root, func() { afterAutoAlignmentVolumesRead(root) })
	if fail != nil {
		return autoApplyAlignment{remaining: 1, findings: []string{"[" + fail.Code + "] " + fail.Msg},
			receipt: newCognitionReceipt(root, mcpServiceVersion, "", cognitionScopeRepositoryFull)}
	}
	if loaded.set.LayoutMode == cognition.LayoutLegacyMonolithic {
		return inspectLegacyApplyAlignment(root, mcpServiceVersion, loaded)
	}
	result := autoApplyAlignment{transportBudget: maintainTransportBudget(loaded.cfg)}
	var managed *managedstate.State
	var reusedBusinessSourceSHA string
	result.aligned, result.remaining, result.semanticRemaining, result.findings, result.receipt, result.finishSiblings, managed, reusedBusinessSourceSHA =
		inspectCognitionVolumeAlignmentWithSemantic(root, mcpServiceVersion, loaded, outcome)
	if result.aligned && wantProof {
		proof, facts := terminalProofFromLoadedWithState(root, loaded, managed, reusedBusinessSourceSHA)
		result.terminalProof = proof
		result.aligned = proof.Aligned
		if proof.Aligned {
			result.hasDatabaseEvidence = hasCollectableDatabaseEvidence(facts)
			result.semanticRemaining = 0
			codebatch.ClearSoloBuild(root)
			result.rootOverview = rootOverviewInvitation(loaded, facts)
		} else if facts != nil && facts.Result == volumegovernance.ResultEvidenceRequired {
			result.nextCommands = evidenceNextCommands(root, facts)
		} else {
			if facts != nil {
				result.semanticRemaining = semanticFactsFromVolumeGovernance(loaded, facts).Count
			}
			result.nextCommands = blockedNextCommands(root, facts, nil)
		}
	}
	return result
}

func inspectLegacyApplyAlignment(root, mcpServiceVersion string, loaded *cognitionRepoCtx) autoApplyAlignment {
	repository := loaded.legacyRepo()
	receipt := newCognitionReceipt(
		root, mcpServiceVersion, repository.text, cognitionScopeRepositoryFull,
	)
	state, err := managedstate.Load(root, repository.cfg)
	if err != nil {
		return autoApplyAlignment{remaining: 1, findings: []string{"snapshot: " + err.Error()}, receipt: receipt}
	}
	if state.ScopeChangeRequired {
		return autoApplyAlignment{remaining: 1, findings: []string{"scope_change_required"}, receipt: receipt}
	}
	warnings := state.Warnings
	detected, err := managedstate.Detect(root, repository.cfg, repository.doc, state)
	if err != nil {
		return autoApplyAlignment{remaining: 1, findings: []string{"snapshot: " + err.Error()}, receipt: receipt}
	}
	classification, _, _, err := curation.BuildClassification(
		root, repository.cfg, detected.Missing,
	)
	if err != nil {
		return autoApplyAlignment{remaining: 1, findings: []string{"curation: " + err.Error()}, receipt: receipt}
	}

	findings := []string{}
	for _, rel := range detected.Stale {
		findings = append(findings, "stale: "+rel)
	}
	for _, rel := range detected.Orphan {
		findings = append(findings, "orphan: "+rel)
	}
	for _, rel := range detected.Unbaselined {
		findings = append(findings, "unbaselined: "+rel)
	}
	for _, rel := range classification.Actionable {
		findings = append(findings, "missing: "+rel)
	}
	for _, pending := range classification.Pending {
		findings = append(findings, "pending_curation: "+pending.Path)
	}
	for _, warning := range warnings {
		findings = append(findings, "warning: "+warning)
	}
	if !state.Legacy {
		if repository.cfg.EffectiveManagedScope().ObserveChangePolicy == machinecontract.ObserveChangeReviewRequired {
			for _, rel := range detected.ObservedNew {
				findings = append(findings, "observed_new: "+rel)
			}
			for _, rel := range detected.ObservedChanged {
				findings = append(findings, "observed_changed: "+rel)
			}
			for _, rel := range detected.ObservedRemoved {
				findings = append(findings, "observed_removed: "+rel)
			}
		}
		budget, budgetErr := cognitionbudget.Build(root, []byte(repository.text), repository.cfg.EffectiveCognitionBudget())
		if budgetErr != nil {
			findings = append(findings, "cognition_budget_invalid")
		} else {
			for _, violation := range budget.Violations {
				findings = append(findings, violation.Code+": "+violation.Path)
			}
		}
	}
	formatOnlyPaths := formatOnlyCandidates(
		repository.bl,
		state.Snapshot,
		detected.Stale,
		repository.cfg.LineEndingTolerance,
	)
	semanticFacts := buildSemanticChangeFacts(repository, detected, classification, formatOnlyPaths, warnings)
	return autoApplyAlignment{
		aligned:           len(findings) == 0,
		remaining:         len(findings),
		semanticRemaining: semanticFacts.Count,
		findings:          findings,
		receipt:           receipt,
	}
}

func inspectCognitionVolumeAlignment(
	root,
	mcpServiceVersion string,
	loaded *cognitionRepoCtx,
	outcome *AtomicBatchOutcome,
) (bool, int, []string, cognitionReceipt, bool) {
	aligned, remaining, _, findings, receipt, finishSiblings, _, _ :=
		inspectCognitionVolumeAlignmentWithSemantic(root, mcpServiceVersion, loaded, outcome)
	return aligned, remaining, findings, receipt, finishSiblings
}

func reusableManagedStateForAlignment(
	root string,
	loaded *cognitionRepoCtx,
	state *baseline.Baseline,
	baselineDigest string,
	outcome *AtomicBatchOutcome,
) (*managedstate.State, string) {
	if loaded == nil || loaded.set == nil || state == nil || outcome == nil || outcome.committedSnapshot == nil {
		return nil, ""
	}
	snap := outcome.committedSnapshot
	if snap.managed == nil || snap.managed.Legacy || snap.managed.ScopeChangeRequired || snap.managed.Evaluation == nil {
		return nil, ""
	}
	if loaded.set.Root.SHA256 != snap.rootSHA256 || loaded.set.Meta.SHA256 != snap.metaSHA256 ||
		volumeAssetSHA256(loaded.set, cognition.ScopeCode) != snap.codeSHA256 ||
		volumeAssetSHA256(loaded.set, cognition.ScopeDatabase) != snap.databaseSHA256 ||
		baselineDigest != snap.baselineSHA256 {
		return nil, ""
	}
	configSHA, ok := optionalRegularFileSHA256(loaded.paths.ConfigPath)
	if !ok || configSHA != snap.configSHA256 {
		return nil, ""
	}
	curationSHA, ok := optionalRegularFileSHA256(loaded.paths.CurationPath)
	if !ok || curationSHA != snap.curationSHA256 {
		return nil, ""
	}
	excluded, err := managedstate.CurationExclusions(root, loaded.cfg, state)
	if err != nil || !slices.Equal(excluded, snap.curationExclusions) {
		return nil, ""
	}
	if snap.treeStateSHA256 == "" {
		return nil, ""
	}
	liveTreeSHA, ok := snapshotRepoTreeDigest(root, snap.treeSkipDirs)
	if !ok || liveTreeSHA != snap.treeStateSHA256 {
		return nil, ""
	}
	// Verify every business source file in the committed snapshot still matches
	// disk (regular file, unchanged raw digest/size) without running Git so a
	// concurrent external source edit between commit and alignment forces a
	// fresh live scan instead of certifying stale alignment.
	cache := baseline.OpenFingerprintCache(root)
	for rel, expected := range snap.managed.Snapshot {
		if rel == "" {
			continue
		}
		if _, formal := cognition.FormalAssetOwner(rel); formal {
			continue
		}
		absPath := filepath.Join(root, filepath.FromSlash(rel))
		info, statErr := os.Lstat(absPath)
		if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, ""
		}
		live, hashErr := cache.HashFile(absPath, rel, expected)
		if hashErr != nil || live.SHA256 != expected.SHA256 || live.Size != expected.Size {
			return nil, ""
		}
	}
	rebound := *snap.managed
	rebound.Baseline = state
	return &rebound, snap.businessSourceSHA256
}

const alignmentTreeMaxEntries = 65536

func buildAlignmentTreeSkipDirs(cfg *config.Config, snapshot map[string]baseline.Fingerprint) map[string]bool {
	skip := map[string]bool{}
	if cfg == nil {
		return skip
	}
	snapshotComponents := map[string]bool{}
	snapshotRootDirs := map[string]bool{}
	for rel := range snapshot {
		parts := strings.Split(rel, "/")
		if len(parts) > 1 {
			snapshotRootDirs[parts[0]] = true
		}
		for _, part := range parts[:max(0, len(parts)-1)] {
			snapshotComponents[part] = true
		}
	}
	for _, name := range cfg.ExcludeDirs {
		name = strings.TrimSpace(name)
		if name == "" || strings.ContainsAny(name, `/\`) || snapshotComponents[name] {
			continue
		}
		skip["any:"+name] = true
	}
	for _, name := range cfg.ExcludeRootDirs {
		name = strings.TrimSpace(name)
		if name == "" || strings.ContainsAny(name, `/\`) || snapshotRootDirs[name] {
			continue
		}
		skip["root:"+name] = true
	}
	return skip
}

// snapshotRepoTreeDigest hashes the repository's directory membership (entry
// names and file types), ignore/submodule manifests (.gitignore, .gitmodules),
// and Git index/HEAD metadata via pure filesystem reads (zero git subprocesses)
// so alignment reuse detects files, directories, ignore rules, or submodules
// created or altered between commit unlock and alignment lock.
func snapshotRepoTreeDigest(root string, skipDirs map[string]bool) (string, bool) {
	h := sha256.New()
	writeField := func(tag, val string) {
		fmt.Fprintf(h, "%s:%d:%s\n", tag, len(val), val)
	}
	hashGitDirOrFile := func(relLabel, gitAbs string) bool {
		info, err := os.Lstat(gitAbs)
		if err != nil {
			if os.IsNotExist(err) {
				writeField("git_absent", relLabel)
				return true
			}
			return false
		}
		writeField("git_mode", relLabel+"|"+info.Mode().Type().String())
		if info.Mode()&os.ModeSymlink != 0 {
			target, linkErr := os.Readlink(gitAbs)
			if linkErr != nil {
				return false
			}
			writeField("git_link", target)
			return true
		}
		if info.Mode().IsRegular() {
			sha, ok := optionalRegularFileSHA256(gitAbs)
			if !ok {
				return false
			}
			writeField("git_file", relLabel+"|"+sha)
			return true
		}
		if !info.IsDir() {
			return true
		}
		for _, meta := range []string{"HEAD", "index", "packed-refs", filepath.Join("info", "exclude")} {
			sha, ok := optionalRegularFileSHA256(filepath.Join(gitAbs, meta))
			if !ok {
				return false
			}
			writeField("git_meta", relLabel+"/"+filepath.ToSlash(meta)+"|"+sha)
		}
		return true
	}
	if !hashGitDirOrFile(".git", filepath.Join(root, ".git")) {
		return "", false
	}
	visited := 0
	var walk func(relDir, absDir string) bool
	walk = func(relDir, absDir string) bool {
		entries, err := os.ReadDir(absDir)
		if err != nil {
			return false
		}
		writeField("dir", relDir)
		for _, entry := range entries {
			visited++
			if visited > alignmentTreeMaxEntries {
				return false
			}
			name := entry.Name()
			rel := name
			if relDir != "" {
				rel = relDir + "/" + name
			}
			entryType := entry.Type()
			writeField("e", rel+"|"+entryType.String())
			if name == ".aoci" && relDir == "" {
				continue
			}
			if name == ".git" {
				if relDir != "" {
					if !hashGitDirOrFile(rel, filepath.Join(absDir, name)) {
						return false
					}
				}
				continue
			}
			if name == ".gitignore" || name == ".gitmodules" {
				sha, ok := optionalRegularFileSHA256(filepath.Join(absDir, name))
				if !ok {
					return false
				}
				writeField("ctl", rel+"|"+sha)
				continue
			}
			if entryType == os.ModeDir {
				if skipDirs["any:"+name] || (relDir == "" && skipDirs["root:"+name]) {
					continue
				}
				if !walk(rel, filepath.Join(absDir, name)) {
					return false
				}
			}
		}
		return true
	}
	if !walk("", root) {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func inspectCognitionVolumeAlignmentWithSemantic(
	root,
	mcpServiceVersion string,
	loaded *cognitionRepoCtx,
	outcome *AtomicBatchOutcome,
) (bool, int, int, []string, cognitionReceipt, bool, *managedstate.State, string) {
	view, err := loaded.set.Scope(cognition.ScopeAll)
	if err != nil {
		return false, 1, 0, []string{"scope: " + err.Error()},
			newCognitionReceipt(root, mcpServiceVersion, "", cognitionScopeRepositoryFull), false, nil, ""
	}
	receipt := newVolumeCognitionReceipt(root, mcpServiceVersion, loaded.set, view)
	if outcome == nil || len(outcome.Volumes) == 0 || len(outcome.Volumes) > 2 || len(outcome.Items) == 0 {
		return false, 1, 0, []string{"cognition_volume_alignment_unavailable"}, receipt, false, nil, ""
	}
	state, exists, baselineDigest, loadErr := baseline.LoadWithDigest(root)
	if loadErr != nil || !exists || state == nil {
		return false, 1, 0, []string{"baseline_unavailable"}, receipt, false, nil, ""
	}
	findings := []string{}
	parallelRemaining, outstanding := 0, 0
	parallelWave, finishSiblings := false, false
	var codeDrift volumegovernance.Drift
	var dbAssessment dbcognition.Assessment
	var reusedManaged *managedstate.State
	var reusedBusinessSourceSHA string
	structuralFindings := volumegovernance.AssessStructuralFRASFindings(loaded.cfg, loaded.set)
	if code := loaded.set.Volumes["code"]; code != nil && code.Document != nil {
		managed, businessSHA := reusableManagedStateForAlignment(root, loaded, state, baselineDigest, outcome)
		if managed == nil {
			var managedErr error
			managed, managedErr = managedstate.LoadFromBaseline(root, loaded.cfg, state)
			if managedErr != nil {
				return false, 1, 0, []string{"managed_scope: " + managedErr.Error()}, receipt, false, nil, ""
			}
		} else {
			reusedBusinessSourceSHA = businessSHA
		}
		if managed.ScopeChangeRequired {
			return false, 1, 0, []string{"scope_change_required"}, receipt, false, managed, ""
		}
		reusedManaged = managed
		// The one Code drift projection every reader shares: formal cognition
		// assets leave the snapshot and the Baseline, so a Root or Meta record
		// a rule once observed is not observed_removed here while every other
		// reader calls the repository aligned (#158), and held sources are the
		// informational facts Verify reports, never debt, or an optimization
		// batch beside one image could never finalize (#90).
		drift, detected, driftErr := volumegovernance.CodeDrift(root, loaded.cfg, code.Document, managed)
		if driftErr != nil {
			return false, 1, 0, []string{"snapshot: " + driftErr.Error()}, receipt, false, managed, ""
		}
		codeDrift = drift
		if loaded.cfg.CodeCognitionParallelBatchLimit() > 1 {
			plan, siblings := currentParallelSiblings(root, parallelIdentities(loaded.set, managed.DesiredPolicyIdentity))
			if plan != nil {
				parallelWave = true
				work := volumegovernance.CodeAuthoringWorkForFacts(loaded.set, &volumegovernance.Facts{
					CodeDrift: drift,
					Findings:  structuralFindings,
				})
				unissuedOrphans := len(drift.Orphan) - len(heldParallelOrphans(plan, siblings, drift.Orphan))
				parallelRemaining = unissuedCodeTargetCount(work.Targets, siblings) + unissuedOrphans
				outstanding = outstandingSiblingCount(siblings)
				finishSiblings = outstanding > 0 && !siblingsNeverFetched(siblings)
			}
		}
		for _, rel := range drift.Stale {
			findings = append(findings, "stale: "+rel)
		}
		for _, rel := range drift.Orphan {
			findings = append(findings, "orphan: "+rel)
		}
		for _, rel := range drift.Unbaselined {
			findings = append(findings, "unbaselined: "+rel)
		}
		for _, rel := range drift.Missing {
			findings = append(findings, "missing: "+rel)
		}
		if loaded.cfg.EffectiveManagedScope().ObserveChangePolicy == machinecontract.ObserveChangeReviewRequired {
			for _, rel := range detected.ObservedNew {
				findings = append(findings, "observed_new: "+rel)
			}
			for _, rel := range detected.ObservedChanged {
				findings = append(findings, "observed_changed: "+rel)
			}
			for _, rel := range detected.ObservedRemoved {
				findings = append(findings, "observed_removed: "+rel)
			}
		}
		for _, warning := range managed.Warnings {
			findings = append(findings, "warning: "+warning)
		}
	}
	for _, finding := range structuralFindings {
		findings = append(findings, finding.Code+": "+finding.Target)
	}
	for _, volumeID := range outcome.Volumes {
		asset := loaded.set.Volumes[volumeID]
		if asset == nil {
			findings = append(findings, "unaligned: "+volumeID)
			continue
		}
		volumePath := asset.Descriptor.Path
		current, hashErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(volumePath)))
		stored, ok := state.Files[volumePath]
		// The same equivalence governance uses: a Volume that differs from its
		// Baseline record only by line endings is aligned under the team's
		// tolerance (audit G2-04).
		if hashErr != nil || !ok {
			findings = append(findings, "unaligned: "+volumePath)
		} else if equal, _ := baseline.EquivalentFingerprints(stored, current, loaded.cfg.LineEndingTolerance); !equal {
			findings = append(findings, "unaligned: "+volumePath)
		}
	}
	dbInOutcome := containsString(outcome.Volumes, cognition.ScopeDatabase) ||
		(parallelWave && loaded.set.Volumes[cognition.ScopeDatabase] != nil)
	if dbInOutcome || loaded.set.Volumes[cognition.ScopeDatabase] != nil || len(loaded.cfg.DatabaseSources) > 0 {
		dbAssessment = dbcognition.Assess(root, loaded.cfg.DatabaseSources, loaded.set, state)
	}
	if dbInOutcome {
		parallelRemaining += databaseAuthoringTargetCount(dbAssessment.Summary) + len(volumegovernance.DatabaseStructuralFRASRefs(&volumegovernance.Facts{
			DatabaseCognition: dbAssessment,
			Findings:          structuralFindings,
		}))
		for _, source := range dbAssessment.Sources {
			// A declared-only source blocks nothing, as Maintain answers
			// (audit G2-03).
			if source.State != machinecontract.DatabaseCognitionCurrent && source.State != machinecontract.DatabaseCognitionEngineNotImplemented &&
				source.State != machinecontract.DatabaseCognitionSourceDisabled {
				findings = append(findings, source.State+": source:"+source.SourceID)
			}
		}
		for _, item := range dbAssessment.Items {
			if item.State != machinecontract.DatabaseCognitionCurrent {
				findings = append(findings, item.State+": "+item.ObjectRef)
			}
		}
		if !dbAssessment.CognitionCurrent && len(findings) == 0 {
			findings = append(findings, "database_cognition_unaligned")
		}
	}
	_, _, _, orderedSemantic := countVolumeSemanticObjects(codeDrift, dbAssessment)
	remaining := len(findings)
	if parallelWave {
		remaining = parallelRemaining
	}
	return len(findings) == 0 && remaining == 0 && outstanding == 0, remaining, len(orderedSemantic), findings, receipt, finishSiblings, reusedManaged, reusedBusinessSourceSHA
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func currentWriteCognitionReceipt(root, mcpServiceVersion string) cognitionReceipt {
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		return newCognitionReceipt(root, mcpServiceVersion, "", cognitionScopeRepositoryFull)
	}
	if loaded.set.LayoutMode == cognition.LayoutVolumesV1 {
		view, err := loaded.set.Scope(cognition.ScopeAll)
		if err == nil {
			return newVolumeCognitionReceipt(root, mcpServiceVersion, loaded.set, view)
		}
	}
	return newCognitionReceipt(
		root,
		mcpServiceVersion,
		string(loaded.set.Root.Raw),
		cognitionScopeRepositoryFull,
	)
}

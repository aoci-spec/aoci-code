package codebatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/jsonstrict"
)

const Version = "code-cognition-batch/v1"

func BuildPlan(root, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string, candidates []Candidate, limit int) (Plan, error) {
	if limit < 1 {
		return Plan{}, fmt.Errorf("code_candidate_batch_limit_invalid")
	}
	ordered, selected := Select(candidates, limit)
	if err := validateCandidates(ordered); err != nil {
		return Plan{}, err
	}
	return savePlan(root, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256, ordered, selected, limit, "")
}

// Select returns every candidate in plan order and the leading ones a plan with
// this limit includes. BuildPlan uses it, and so does a caller that has to judge
// a batch before it is issued, so the two never disagree about what the batch is.
// Budget bounds one batch by the wire bytes its candidates occupy: Size
// measures one candidate as the response will carry it, Bytes is what the
// candidates may occupy together. A zero budget or nil Size bounds by count
// alone.
type Budget struct {
	Bytes int
	Size  func(Candidate) int
	// Total is the whole response budget the plan reports; Bytes is the share
	// the candidates may occupy after the fixed part is reserved. Zero Total
	// reports Bytes.
	Total int
	// Lines bounds the source lines one batch asks a model to read, and
	// LineCount reports a candidate's (zero when unknown, which never cuts).
	// A response that fits the wire can still name more source than one
	// reading holds: two ten-thousand-line files in one batch. A file larger
	// than the bound travels alone.
	Lines     int
	LineCount func(Candidate) int
}

// SelectWithBudget is Select followed by the byte bound: the ordered prefix
// stops before the candidate that would exceed Budget.Bytes, but always keeps
// at least one, so a single oversize candidate still ships alone rather than
// never. The order and the cut depend only on the candidates, so the same
// repository state always yields the same batch.
func SelectWithBudget(candidates []Candidate, limit int, budget Budget) (ordered, selected []Candidate) {
	ordered, _ = Select(candidates, 0)
	return ordered, ordered[:PrefixWithinBudget(ordered, limit, budget)]
}

// PrefixWithinBudget reports how many leading candidates of an already
// ordered list one batch carries: at most limit (when positive), stopping
// before the candidate that would exceed Budget.Bytes or Budget.Lines, and
// always at least one of a nonempty list. Callers that order by something other than the
// object reference (the optimization review order) cut their own order here.
func PrefixWithinBudget(ordered []Candidate, limit int, budget Budget) int {
	count := len(ordered)
	if limit >= 1 && count > limit {
		count = limit
	}
	byBytes := budget.Bytes > 0 && budget.Size != nil
	byLines := budget.Lines > 0 && budget.LineCount != nil
	if !byBytes && !byLines {
		return count
	}
	used, read := 0, 0
	for index := 0; index < count; index++ {
		if byBytes {
			size := budget.Size(ordered[index])
			if index > 0 && used+size > budget.Bytes {
				return index
			}
			used += size
		}
		if byLines {
			lines := budget.LineCount(ordered[index])
			if index > 0 && read+lines > budget.Lines {
				return index
			}
			read += lines
		}
	}
	return count
}

// CountBatches reports how many batches the selection rule takes to cover
// every candidate; scan uses it to tell the operator what a first build costs.
// The list is ordered once and walked, so a large first scan pays one sort.
func CountBatches(candidates []Candidate, limit int, budget Budget) int {
	ordered, _ := Select(candidates, 0)
	count := 0
	for len(ordered) > 0 {
		taken := PrefixWithinBudget(ordered, limit, budget)
		if taken == 0 {
			break
		}
		ordered = ordered[taken:]
		count++
	}
	return count
}

// BuildPlanWithBudget is BuildPlan with the byte bound applied to the batch.
func BuildPlanWithBudget(root, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string, candidates []Candidate, limit int, budget Budget) (Plan, error) {
	if limit < 1 {
		return Plan{}, fmt.Errorf("code_candidate_batch_limit_invalid")
	}
	ordered, selected := SelectWithBudget(candidates, limit, budget)
	if err := validateCandidates(ordered); err != nil {
		return Plan{}, err
	}
	plan, err := savePlan(root, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256, ordered, selected, limit, "")
	if err != nil {
		return Plan{}, err
	}
	plan.TransportBudgetBytes = budget.Total
	if plan.TransportBudgetBytes == 0 {
		plan.TransportBudgetBytes = budget.Bytes
	}
	return plan, nil
}

func Select(candidates []Candidate, limit int) (ordered, selected []Candidate) {
	ordered = cloneCandidates(candidates)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ObjectRef < ordered[j].ObjectRef })
	selected = ordered
	if limit >= 1 && len(selected) > limit {
		selected = selected[:limit]
	}
	return ordered, selected
}

// ErrPlanStale and ErrVolumePreimageStale distinguish normal concurrent
// plan/preimage advancement from third-party corruption by sentinel error
// rather than string matching.
var (
	ErrPlanStale           = errors.New("code_candidate_plan_stale")
	ErrVolumePreimageStale = errors.New("code_candidate_volume_preimage_stale")
)

func ValidateSubmission(root, batchID, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string, submissions []Submission, allowPostimage bool) (Receipt, error) {
	receipt, err := LoadReceipt(root, batchID)
	if err != nil {
		if expected, ok := resolveExactSubmissionReceipt(root, compositeIdentity, scopePolicyIdentity,
			codeVolumePath, codeVolumeSHA256, submissions, allowPostimage); ok {
			return Receipt{}, &SubmissionError{Code: "code_candidate_batch_id_mismatch",
				ExpectedBatchID: expected.BatchID, ActualBatchID: batchID}
		}
		return Receipt{}, err
	}
	if !allowPostimage && !receiptPreimageCurrent(receipt, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256) {
		return Receipt{}, ErrPlanStale
	}
	if err := matchSubmission(root, receipt, submissions); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

// ReceiptCurrent verifies that receipt still matches the current Composite,
// Scope, and Code Volume preimage identities and that every issued target
// still resolves to a managed regular file with the issued source bytes.
func ReceiptCurrent(root string, receipt Receipt, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string) bool {
	return receiptPreimageCurrent(receipt, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256) &&
		receiptSourcesCurrent(root, receipt)
}

func receiptPreimageCurrent(receipt Receipt, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string) bool {
	return receipt.CompositeIdentity == compositeIdentity &&
		receipt.ScopePolicyIdentity == scopePolicyIdentity &&
		receipt.CodeVolumePath == codeVolumePath &&
		receipt.CodeVolumeSHA256 == codeVolumeSHA256
}

// matchSubmission is the per-candidate half of a submission check, shared by
// a single batch and a sibling: every issued target once, each binding exact.
func matchSubmission(root string, receipt Receipt, submissions []Submission) error {
	if len(submissions) != len(receipt.Targets) {
		issued := make(map[string]bool, len(receipt.Targets))
		for _, target := range receipt.Targets {
			issued[target.ObjectRef] = true
		}
		seen := make(map[string]bool, len(submissions))
		normalized := make([]Submission, 0, len(submissions))
		for index, item := range submissions {
			if item.CandidateIndex == 0 {
				item.CandidateIndex = index + 1
			}
			if item.ObjectRef == "" || item.CandidateID == "" || item.SourceSHA256 == "" || seen[item.ObjectRef] {
				return fmt.Errorf("code_candidate_duplicate_or_invalid")
			}
			if !issued[item.ObjectRef] {
				return fmt.Errorf("code_candidate_batch_mismatch")
			}
			seen[item.ObjectRef] = true
			normalized = append(normalized, item)
		}
		if !receiptSourcesCurrent(root, receipt) {
			return ErrPlanStale
		}
		issues, used, matched := submissionIssues(receipt, normalized)
		if !matched {
			return fmt.Errorf("code_candidate_batch_mismatch")
		}
		missing := make([]Target, 0, len(receipt.Targets)-len(used))
		for _, target := range receipt.Targets {
			if !used[target.ObjectRef] {
				missing = append(missing, target)
			}
		}
		return &SubmissionError{
			Code:           "code_candidate_batch_incomplete",
			ExpectedCount:  len(receipt.Targets),
			ActualCount:    len(submissions),
			MissingTargets: missing,
			Issues:         issues,
		}
	}
	submitted := map[string]Submission{}
	for index, item := range submissions {
		if item.CandidateIndex == 0 {
			item.CandidateIndex = index + 1
		}
		if item.ObjectRef == "" || item.CandidateID == "" || item.SourceSHA256 == "" || submitted[item.ObjectRef].ObjectRef != "" {
			return fmt.Errorf("code_candidate_duplicate_or_invalid")
		}
		submitted[item.ObjectRef] = item
	}
	issues, _, matched := submissionIssues(receipt, submissions)
	if !matched {
		return fmt.Errorf("code_candidate_batch_mismatch")
	}
	if len(issues) > 0 {
		if !receiptSourcesCurrent(root, receipt) {
			return ErrPlanStale
		}
		return &SubmissionError{Code: "code_candidate_binding_mismatch", Issues: issues}
	}
	return nil
}

// resolveExactSubmissionReceipt recognizes only a unique current receipt for
// which every per-candidate binding is already exact. This lets the caller
// distinguish a copied authoring_batch.batch_identity from the Code domain's
// actual batch id without accepting a guessed or stale receipt.
func resolveExactSubmissionReceipt(root, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string, submissions []Submission, allowPostimage bool) (Receipt, bool) {
	directory := filepath.Join(root, ".aoci", "drafts", "code-cognition")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return Receipt{}, false
	}
	var matched Receipt
	matchCount := 0
	seen := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		candidateBatchID := ""
		for _, prefix := range []string{receiptPrefix, legacyReceiptPrefix} {
			if !entry.IsDir() && strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".json") {
				candidateBatchID = strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".json")
			}
		}
		if candidateBatchID == "" || seen[candidateBatchID] {
			continue
		}
		seen[candidateBatchID] = true
		receipt, loadErr := LoadReceipt(root, candidateBatchID)
		if loadErr != nil || receipt.CompositeIdentity != compositeIdentity ||
			receipt.ScopePolicyIdentity != scopePolicyIdentity || receipt.CodeVolumePath != codeVolumePath ||
			(!allowPostimage && receipt.CodeVolumeSHA256 != codeVolumeSHA256) || !submissionExactlyMatches(receipt, submissions) ||
			!receiptSourcesCurrent(root, receipt) {
			continue
		}
		matched = receipt
		matchCount++
	}
	return matched, matchCount == 1
}

func receiptSourcesCurrent(root string, receipt Receipt) bool {
	for _, target := range receipt.Targets {
		if !isManagedRegularFile(root, target.Path) {
			return false
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(target.Path)))
		if err != nil {
			return false
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != target.SourceSHA256 {
			return false
		}
	}
	return true
}

func isManagedRegularFile(root, relPath string) bool {
	rel, err := afs.NormalizeRelPath(relPath)
	if err != nil {
		return false
	}
	parts := strings.Split(rel, "/")
	current := root
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if statErr != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if index < len(parts)-1 {
			if !info.IsDir() {
				return false
			}
		} else if !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func submissionExactlyMatches(receipt Receipt, submissions []Submission) bool {
	if len(submissions) != len(receipt.Targets) {
		return false
	}
	targets := make(map[string]Target, len(receipt.Targets))
	for _, target := range receipt.Targets {
		targets[target.ObjectRef] = target
	}
	for _, item := range submissions {
		target, ok := targets[item.ObjectRef]
		if !ok || item.CandidateID != target.CandidateID || item.SourceSHA256 != target.SourceSHA256 {
			return false
		}
		delete(targets, item.ObjectRef)
	}
	return len(targets) == 0
}

func submissionIssues(receipt Receipt, submissions []Submission) ([]SubmissionIssue, map[string]bool, bool) {
	byObject := make(map[string]Target, len(receipt.Targets))
	byCandidate := make(map[string]Target, len(receipt.Targets))
	for _, target := range receipt.Targets {
		byObject[target.ObjectRef] = target
		byCandidate[target.CandidateID] = target
	}
	used := map[string]bool{}
	issues := []SubmissionIssue{}
	for index, item := range submissions {
		candidateIndex := item.CandidateIndex
		if candidateIndex == 0 {
			candidateIndex = index + 1
		}
		pathTarget, pathOK := byObject[item.ObjectRef]
		candidateTarget, candidateOK := byCandidate[item.CandidateID]
		target, ok := pathTarget, pathOK
		if pathOK && candidateOK && pathTarget.ObjectRef != candidateTarget.ObjectRef {
			pathSourceMatches := item.SourceSHA256 == pathTarget.SourceSHA256
			candidateSourceMatches := item.SourceSHA256 == candidateTarget.SourceSHA256
			if pathSourceMatches == candidateSourceMatches {
				return nil, nil, false
			}
			if candidateSourceMatches {
				target = candidateTarget
			}
		} else if !pathOK && candidateOK {
			target, ok = candidateTarget, true
		}
		if !ok || used[target.ObjectRef] {
			return nil, nil, false
		}
		used[target.ObjectRef] = true
		base := SubmissionIssue{CandidateIndex: candidateIndex, Path: target.Path, ObjectRef: target.ObjectRef}
		if item.ObjectRef != target.ObjectRef {
			issue := base
			issue.Field, issue.Expected, issue.Actual, issue.Code = "path", target.Path,
				strings.TrimPrefix(item.ObjectRef, "code:"), "code_candidate_path_mismatch"
			issues = append(issues, issue)
		}
		if item.CandidateID != target.CandidateID {
			issue := base
			issue.Field, issue.Expected, issue.Actual, issue.Code = "candidate_id", target.CandidateID,
				item.CandidateID, "code_candidate_id_mismatch"
			issues = append(issues, issue)
		}
		if item.SourceSHA256 != target.SourceSHA256 {
			issue := base
			issue.Field, issue.Expected, issue.Actual, issue.Code = "source_sha256", target.SourceSHA256,
				item.SourceSHA256, "code_candidate_source_sha256_mismatch"
			issues = append(issues, issue)
		}
	}
	return issues, used, len(used) == len(submissions)
}

func LoadReceipt(root, batchID string) (Receipt, error) {
	if !validSHA256(batchID) {
		return Receipt{}, fmt.Errorf("code_candidate_batch_id_invalid")
	}
	data, err := os.ReadFile(receiptPath(root, batchID))
	if os.IsNotExist(err) {
		data, err = os.ReadFile(legacyReceiptPath(root, batchID))
	}
	if err != nil {
		if os.IsNotExist(err) {
			return Receipt{}, fmt.Errorf("code_candidate_receipt_missing")
		}
		return Receipt{}, fmt.Errorf("code_candidate_receipt_unreadable")
	}
	if err := jsonstrict.RejectDuplicateKeysFold(data); err != nil {
		return Receipt{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var receipt Receipt
	if err := decoder.Decode(&receipt); err != nil {
		return Receipt{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return Receipt{}, fmt.Errorf("code_candidate_receipt_trailing_json")
	}
	if err := validateReceipt(receipt); err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

func savePlan(root, compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string, all, selected []Candidate, limit int, logical string) (Plan, error) {
	plan, publish := preparePlan(compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256, all, selected, limit, logical, "")
	if err := publish(root); err != nil {
		return Plan{}, err
	}
	return plan, nil
}

// PrepareBatch binds a selected prefix or sibling without issuing a receipt.
// Publish the returned batch only after the complete response fits.
func PrepareBatch(ids ParallelIdentities, logical string, all, selected []Candidate, limit, transportBytes int) (Plan, func(string) error, error) {
	if limit < 1 || len(selected) == 0 || (logical != "" && !validSHA256(logical)) {
		return Plan{}, nil, fmt.Errorf("code_candidate_batch_limit_invalid")
	}
	if err := validateCandidates(all); err != nil {
		return Plan{}, nil, err
	}
	plan, publish := preparePlan(ids.CompositeIdentity, ids.ScopePolicyIdentity, ids.CodeVolumePath, ids.CodeVolumeSHA256, all, selected, limit, logical, "")
	plan.TransportBudgetBytes = transportBytes
	return plan, publish, nil
}

// PrepareOptimizationBatch binds only the selected, sorted review batch. An
// ordinary plan on the same bytes must never share this pass's write receipt.
func PrepareOptimizationBatch(ids ParallelIdentities, pass string, selected []Candidate, limit, transportBytes int) (Plan, func(string) error, error) {
	if !validSHA256(pass) || limit < 1 || len(selected) == 0 || len(selected) > limit {
		return Plan{}, nil, fmt.Errorf("code_candidate_optimization_batch_invalid")
	}
	if err := validateCandidates(selected); err != nil {
		return Plan{}, nil, err
	}
	plan, publish := preparePlan(ids.CompositeIdentity, ids.ScopePolicyIdentity, ids.CodeVolumePath, ids.CodeVolumeSHA256, selected, selected, limit, "", pass)
	plan.TransportBudgetBytes = transportBytes
	return plan, publish, nil
}

func preparePlan(compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256 string, all, selected []Candidate, limit int, logical, pass string) (Plan, func(string) error) {
	allTargets := targetsWithoutCandidateIDs(all)
	planID := receiptHash("code-cognition-plan/v1", compositeIdentity, scopePolicyIdentity, codeVolumePath, codeVolumeSHA256, encodeTargets(allTargets, false))
	selectedTargets := targetsWithoutCandidateIDs(selected)
	batchID := issuedBatchID(planID, pass, selectedTargets)
	for index := range selectedTargets {
		selectedTargets[index].CandidateID = receiptHash("code-cognition-object/v1", batchID, encodeTarget(selectedTargets[index], false))
	}
	selectedByRef := map[string]Target{}
	for _, target := range selectedTargets {
		selectedByRef[target.ObjectRef] = target
	}
	planCandidates := make([]Candidate, 0, len(selected))
	for _, candidate := range selected {
		candidate.Target = selectedByRef[candidate.ObjectRef]
		planCandidates = append(planCandidates, candidate)
	}
	receipt := Receipt{Version: Version, PlanID: planID, BatchID: batchID, CompositeIdentity: compositeIdentity,
		ScopePolicyIdentity: scopePolicyIdentity, CodeVolumePath: codeVolumePath, CodeVolumeSHA256: codeVolumeSHA256,
		Targets: selectedTargets, LogicalPlan: logical, OptimizationID: pass}
	remaining := len(all) - len(selected)
	return Plan{Version: Version, PlanID: planID, BatchID: batchID, CompositeIdentity: compositeIdentity,
			ScopePolicyIdentity: scopePolicyIdentity, CodeVolumePath: codeVolumePath, CodeVolumeSHA256: codeVolumeSHA256,
			TotalTargets: len(all), MaxEntries: limit, Included: len(selected), Remaining: remaining,
			CompleteCandidateSetForBatch: true, ContinuationRequired: remaining > 0, Candidates: planCandidates,
			NextAction: "author_complete_current_machine_batch", LogicalPlan: logical}, func(root string) error {
			return saveReceipt(root, receipt)
		}
}

// Plan identity stays content-based. Bind the pass at the batch boundary so
// even dropping the pass field cannot reinterpret this receipt as ordinary.
func issuedBatchID(planID, pass string, targets []Target) string {
	if pass != "" {
		return receiptHash("code-cognition-optimization-batch/v1", planID, pass, encodeTargets(targets, false))
	}
	return receiptHash("code-cognition-batch/v1", planID, encodeTargets(targets, false))
}

func saveReceipt(root string, receipt Receipt) error {
	if err := validateReceipt(receipt); err != nil {
		return err
	}
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return err
	}
	path := receiptPath(root, receipt.BatchID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("code_candidate_receipt_directory_unavailable")
	}
	data = append(data, '\n')
	if existing, readErr := os.ReadFile(path); readErr == nil {
		if bytes.Equal(existing, data) {
			return nil
		}
		// The same batch issued once as a single batch and once as a sibling
		// has one batch id, since the logical plan is outside the identity: a
		// batch a Host took before the parallel setting changed, or before an
		// upgrade that changed its default. It is the same batch, so the
		// record takes the mode it is issued under now and the batch the Host
		// holds still applies. Any other difference is a conflict.
		var held Receipt
		if json.Unmarshal(existing, &held) != nil || held.LogicalPlan == receipt.LogicalPlan {
			return fmt.Errorf("code_candidate_receipt_conflict")
		}
		if stored, marshalErr := json.MarshalIndent(held, "", "  "); marshalErr != nil || !bytes.Equal(append(stored, '\n'), existing) {
			return fmt.Errorf("code_candidate_receipt_conflict")
		}
		held.LogicalPlan = receipt.LogicalPlan
		if same, marshalErr := json.MarshalIndent(held, "", "  "); marshalErr != nil || !bytes.Equal(append(same, '\n'), data) {
			return fmt.Errorf("code_candidate_receipt_conflict")
		}
	} else if !os.IsNotExist(readErr) {
		return fmt.Errorf("code_candidate_receipt_unreadable")
	}
	if err := afs.AtomicWrite(path, data); err != nil {
		return fmt.Errorf("code_candidate_receipt_write_failed")
	}
	return nil
}

func validateReceipt(receipt Receipt) error {
	path, pathErr := afs.NormalizeRelPath(receipt.CodeVolumePath)
	if receipt.Version != Version || !validSHA256(receipt.PlanID) || !validSHA256(receipt.BatchID) ||
		!validSHA256(receipt.CompositeIdentity) || pathErr != nil || path != receipt.CodeVolumePath ||
		!validSHA256(receipt.CodeVolumeSHA256) || len(receipt.Targets) == 0 {
		return fmt.Errorf("code_candidate_receipt_invalid")
	}
	if receipt.ScopePolicyIdentity != "" && !validSHA256(receipt.ScopePolicyIdentity) {
		return fmt.Errorf("code_candidate_receipt_invalid")
	}
	if err := validateTargets(receipt.AllTargets, false); err != nil {
		return err
	}
	if err := validateTargets(receipt.Targets, true); err != nil {
		return err
	}
	// The complete plan is available in old receipts (before v0.2.0-rc4)
	// and in optimization batches whose ordered targets are their plan.
	planHeld := len(receipt.AllTargets) > 0
	planTargets := receipt.AllTargets
	if receipt.OptimizationID != "" {
		if !validSHA256(receipt.OptimizationID) || planHeld || receipt.LogicalPlan != "" {
			return fmt.Errorf("code_candidate_optimization_batch_invalid")
		}
		planTargets = receipt.Targets
	}
	if len(planTargets) > 0 {
		wantPlan := receiptHash("code-cognition-plan/v1", receipt.CompositeIdentity, receipt.ScopePolicyIdentity,
			receipt.CodeVolumePath, receipt.CodeVolumeSHA256, encodeTargets(planTargets, false))
		if receipt.PlanID != wantPlan {
			return fmt.Errorf("code_candidate_plan_id_mismatch")
		}
	}
	wantBatch := issuedBatchID(receipt.PlanID, receipt.OptimizationID, receipt.Targets)
	if receipt.BatchID != wantBatch {
		return fmt.Errorf("code_candidate_batch_id_mismatch")
	}
	all := map[string]Target{}
	for _, target := range receipt.AllTargets {
		all[target.ObjectRef] = target
	}
	for _, target := range receipt.Targets {
		if base, ok := all[target.ObjectRef]; planHeld && (!ok || base.Path != target.Path || base.Change != target.Change ||
			base.SourceSHA256 != target.SourceSHA256 || base.ExistingEntry != target.ExistingEntry) {
			return fmt.Errorf("code_candidate_batch_target_not_in_plan")
		}
		wantCandidate := receiptHash("code-cognition-object/v1", receipt.BatchID, encodeTarget(target, false))
		if target.CandidateID != wantCandidate {
			return fmt.Errorf("code_candidate_id_mismatch")
		}
	}
	return nil
}

func validateCandidates(candidates []Candidate) error {
	targets := targetsWithoutCandidateIDs(candidates)
	return validateTargets(targets, false)
}

func validateTargets(targets []Target, requireCandidateID bool) error {
	previous := ""
	for _, target := range targets {
		path, err := afs.NormalizeRelPath(target.Path)
		if err != nil || path != target.Path || target.ObjectRef != "code:"+target.Path || target.ObjectRef <= previous ||
			(target.Change != "create" && target.Change != "update") || !validSHA256(target.SourceSHA256) ||
			(requireCandidateID && !validSHA256(target.CandidateID)) || (!requireCandidateID && target.CandidateID != "") {
			return fmt.Errorf("code_candidate_target_invalid")
		}
		previous = target.ObjectRef
	}
	return nil
}

func targetsWithoutCandidateIDs(candidates []Candidate) []Target {
	result := make([]Target, 0, len(candidates))
	for _, candidate := range candidates {
		target := candidate.Target
		target.CandidateID = ""
		result = append(result, target)
	}
	return result
}

func cloneCandidates(values []Candidate) []Candidate {
	return append([]Candidate{}, values...)
}

// A batch receipt is written as batch-<id>.json and holds only its batch.
// Before v0.2.0-rc4 it was candidate-<id>.json and also held the complete
// plan (#208). The new name keeps a downgrade working: an older binary does
// not see the short receipt, answers receipt_missing, and its Maintain issues
// the batch again under the name it knows instead of colliding with a file it
// cannot read. A receipt under the old name is still read.
const (
	receiptPrefix       = "batch-"
	legacyReceiptPrefix = "candidate-"
)

func receiptPath(root, batchID string) string {
	return filepath.Join(root, ".aoci", "drafts", "code-cognition", receiptPrefix+batchID+".json")
}

func legacyReceiptPath(root, batchID string) string {
	return filepath.Join(root, ".aoci", "drafts", "code-cognition", legacyReceiptPrefix+batchID+".json")
}

func encodeTargets(targets []Target, includeCandidateID bool) string {
	var builder strings.Builder
	for _, target := range targets {
		builder.WriteString(encodeTarget(target, includeCandidateID))
	}
	return builder.String()
}

func encodeTarget(target Target, includeCandidateID bool) string {
	values := []string{target.ObjectRef, target.Path, target.Change, target.SourceSHA256, target.ExistingEntry}
	if includeCandidateID {
		values = append(values, target.CandidateID)
	}
	var builder strings.Builder
	for _, value := range values {
		fmt.Fprintf(&builder, "%d:%s", len(value), value)
	}
	return builder.String()
}

func receiptHash(values ...string) string {
	hash := sha256.New()
	for _, value := range values {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write([]byte(value))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func validSHA256(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

// RetireReceipt removes an issued batch's receipt so the batch can no longer
// be submitted: a review pass replaced before its batch applied. Only the
// receipt goes; an absent one is no error.
func RetireReceipt(root, batchID string) error {
	if !validSHA256(batchID) {
		return fmt.Errorf("code_candidate_batch_id_invalid")
	}
	for _, path := range []string{receiptPath(root, batchID), legacyReceiptPath(root, batchID)} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("code_candidate_receipt_retire_failed")
		}
	}
	return nil
}

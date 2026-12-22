package scopechange

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/curation"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
	"github.com/aoci-spec/aoci-code/textassets"
)

var transactionFault = func(string) error { return nil }

// SetTransactionFaultForTest installs a fault hook for cross-package recovery
// tests and returns a function that restores the previous hook.
func SetTransactionFaultForTest(hook func(string) error) func() {
	previous := transactionFault
	if hook == nil {
		transactionFault = func(string) error { return nil }
	} else {
		transactionFault = hook
	}
	return func() { transactionFault = previous }
}

func NewApproval(preview *Preview, actor, approvedAt string) (*Approval, error) {
	return newApproval(preview, actor, approvedAt, machinecontract.ApprovalMechanismInteractiveDigestConfirmation)
}

// NewHostDialogApproval records the answer a person gave in the MCP host's
// dialog. It binds exactly what a terminal approval binds; only the mechanism
// differs, and Apply admits it only when the team channel does and the plan
// is eligible (HostDialogEligible).
func NewHostDialogApproval(preview *Preview, actor, approvedAt string) (*Approval, error) {
	if preview == nil || !HostDialogEligible(preview) {
		return nil, fmt.Errorf("managed_scope_host_dialog_approval_not_eligible")
	}
	return newApproval(preview, actor, approvedAt, machinecontract.ApprovalMechanismHostElicitationConfirmation)
}

// HostDialogEligible reports whether a person may approve this plan in the
// host's dialog. A repository that admits high-risk content keeps every
// approval in the terminal: that content may be credentials, and a dialog can
// be answered by a host-side automation the team never sees.
func HostDialogEligible(preview *Preview) bool {
	return preview != nil && !preview.Plan.Risk.HighRiskOptIn
}

// ApprovalEffect is one consequence a person approving a plan must see. Kind
// names it (entry_removes, coverage, posture, budget, high_risk, or none when
// the plan carries no such consequence) and Args fill its sentence.
type ApprovalEffect struct {
	Kind string
	Args []any
}

// ApprovalEffects lists what a person is actually being asked to approve, in
// the order the terminal prompt and the host dialog both print it.
//
// A 64-hex confirmation phrase proves an approval is bound to one exact plan,
// but it tells the approver nothing about the consequence. A confirmation that
// cannot be understood is not a decision, so the list leads with the effects
// that matter — destroyed cognition, lost coverage, a weakened posture — and
// says so plainly when a change carries none of them.
func ApprovalEffects(preview *Preview) []ApprovalEffect {
	plan := preview.Plan
	effects := []ApprovalEffect{}
	if count := len(plan.EntryRemoves); count > 0 {
		effects = append(effects, ApprovalEffect{Kind: "entry_removes", Args: []any{count}})
	}
	if count := len(plan.CoverageReductions); count > 0 {
		effects = append(effects, ApprovalEffect{Kind: "coverage", Args: []any{count}})
	}
	if plan.Risk.ApprovalPolicyRelaxation {
		// Only the destination is named. Preview.Baseline is the postimage, so it
		// already carries the new posture and reading the origin from it would
		// print the same mode twice; the preimage mode is not part of the public
		// plan shape, and widening that shape to decorate one prompt is not worth
		// it when the approver already knows what they are leaving.
		effects = append(effects, ApprovalEffect{Kind: "posture", Args: []any{plan.AuthorizationPolicy.EffectiveMode}})
	}
	if plan.Risk.BudgetRelaxation {
		effects = append(effects, ApprovalEffect{Kind: "budget"})
	}
	if plan.Risk.HighRiskOptIn {
		effects = append(effects, ApprovalEffect{Kind: "high_risk"})
	}
	if len(effects) == 0 {
		effects = append(effects, ApprovalEffect{Kind: "none"})
	}
	return effects
}

// ApprovalEffectSummary renders ApprovalEffects in the active Locale: the one
// sentence the terminal prompt and the host dialog both print.
func ApprovalEffectSummary(preview *Preview) string {
	parts := []string{}
	for _, effect := range ApprovalEffects(preview) {
		var key string
		args := effect.Args
		switch effect.Kind {
		case "entry_removes":
			key = "scope.approval_effect.entry_removes"
		case "coverage":
			key = "scope.approval_effect.coverage"
			if len(args) == 1 && args[0] == 1 {
				key, args = "scope.approval_effect.coverage_one", nil
			}
		case "posture":
			key = "scope.approval_effect.posture"
		case "budget":
			key = "scope.approval_effect.budget"
		case "high_risk":
			key = "scope.approval_effect.high_risk"
		default:
			key = "scope.approval_effect.none"
		}
		text, err := textassets.Message(textassets.ActiveLocale(), key, args...)
		if err != nil {
			text = "[text_asset_error:" + key + "]"
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "; ")
}

// ApprovalBinds reports whether a decoded approval authorizes exactly this
// preview, whatever channel recorded it.
func ApprovalBinds(preview *Preview, approval *Approval) bool {
	return preview != nil && approval != nil && validateApproval(preview, approval) == nil
}

func newApproval(preview *Preview, actor, approvedAt, mechanism string) (*Approval, error) {
	if preview == nil || !cognitiontxn.ValidAuditActor(actor) {
		return nil, fmt.Errorf("managed_scope_approval_actor_invalid")
	}
	parsed, err := time.Parse(time.RFC3339, approvedAt)
	if err != nil || parsed.Location() != time.UTC {
		return nil, fmt.Errorf("managed_scope_approval_timestamp_invalid")
	}
	approval := &Approval{Version: machinecontract.ManagedScopeChangeApprovalV2,
		EnvelopeDigest: preview.EnvelopeDigest, ApprovedWriteSet: append([]string{}, preview.Plan.WriteSet...),
		ApprovedRecoveryPolicy: preview.Plan.RecoveryDirection, Actor: actor,
		Mechanism: mechanism, ApprovedAt: approvedAt}
	approval.ApprovalDigest, err = approvalIdentity(*approval)
	return approval, err
}

func DecodeApproval(data []byte) (*Approval, error) {
	var value Approval
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil || value.Version != machinecontract.ManagedScopeChangeApprovalV2 {
		return nil, fmt.Errorf("managed_scope_approval_invalid")
	}
	want, err := approvalIdentity(value)
	if err != nil || want != value.ApprovalDigest || !cognitiontxn.ValidAuditActor(value.Actor) {
		return nil, fmt.Errorf("managed_scope_approval_identity_invalid")
	}
	return &value, nil
}

// applyAuthorizationBranch selects the mechanism that actually authorizes this
// transaction.
//
// A posture relaxation is planned under the weaker desired mode but has to be
// authorized under the stronger receipted one, or the change would ratify
// itself. plan.InteractionRequired already carries that decision, so an auto
// plan that still demands interaction is routed to the interactive branch
// instead of the policy-bound one. Every other plan keeps its declared mode.
func applyAuthorizationBranch(effectiveMode string, interactionRequired bool) string {
	if effectiveMode == machinecontract.ApplyAuthorizationAuto && interactionRequired {
		return machinecontract.ApplyAuthorizationReview
	}
	return effectiveMode
}

func approvalIdentity(value Approval) (string, error) {
	value.ApprovalDigest = ""
	return digestJSON(value)
}

func validateApproval(preview *Preview, approval *Approval) error {
	if !preview.Plan.InteractionRequired {
		return nil
	}
	if approval == nil || approval.Version != machinecontract.ManagedScopeChangeApprovalV2 ||
		approval.EnvelopeDigest != preview.EnvelopeDigest || !humanApprovalMechanism(approval.Mechanism) ||
		approval.ApprovedRecoveryPolicy != preview.Plan.RecoveryDirection ||
		!equalStrings(approval.ApprovedWriteSet, preview.Plan.WriteSet) || !cognitiontxn.ValidAuditActor(approval.Actor) {
		return fmt.Errorf("managed_scope_human_approval_required")
	}
	want, err := approvalIdentity(*approval)
	if err != nil || want != approval.ApprovalDigest {
		return fmt.Errorf("managed_scope_approval_digest_mismatch")
	}
	return nil
}

// humanApprovalMechanism names the channels a person's approval may arrive
// through. Recovery replays an Intent with this structural check alone: the
// team channel is judged once, when Apply starts, never again on Resume.
func humanApprovalMechanism(mechanism string) bool {
	return mechanism == machinecontract.ApprovalMechanismInteractiveDigestConfirmation ||
		mechanism == machinecontract.ApprovalMechanismHostElicitationConfirmation
}

// admitApprovalChannel applies the team channel and the plan's eligibility to
// an approval about to start a transaction.
func admitApprovalChannel(cfg *config.Config, preview *Preview, approval *Approval) error {
	if approval == nil || approval.Mechanism != machinecontract.ApprovalMechanismHostElicitationConfirmation {
		return nil
	}
	if !cfg.AdmitsApprovalMechanism(approval.Mechanism) {
		return fmt.Errorf("managed_scope_host_dialog_approval_disabled: human_approval_channel=%s", cfg.EffectiveHumanApprovalChannel())
	}
	if !HostDialogEligible(preview) {
		return fmt.Errorf("managed_scope_host_dialog_approval_not_eligible")
	}
	return nil
}

func Apply(repositoryRoot string, preview *Preview, approval *Approval) (*Result, error) {
	return ApplyAuthorized(repositoryRoot, preview, approval, nil)
}

// ApplyAuthorized selects exactly one authorization mechanism from the bound
// team policy, then publishes through the shared CAS/recovery transaction.
func ApplyAuthorized(repositoryRoot string, preview *Preview, approval *Approval, policyBound *PolicyBoundApproval) (*Result, error) {
	root, err := filepath.Abs(repositoryRoot)
	if err != nil || preview == nil {
		return nil, fmt.Errorf("managed_scope_apply_input_invalid")
	}
	if err := validatePreview(preview); err != nil {
		return nil, err
	}
	transactionID := preview.EnvelopeDigest[:24]
	if archived, archiveErr := loadIntentAt(archivePath(root, transactionID), transactionID); archiveErr == nil {
		status, inspectErr := inspectIntent(root, archived, false)
		if inspectErr != nil || status.ThirdPartyConflict || status.State != "complete" {
			return nil, fmt.Errorf("managed_scope_archived_transaction_conflict")
		}
		return resultFor(archived, "already_applied", nil), nil
	}
	activeIntentExists := false
	if _, loadErr := loadIntentAt(intentPath(root, transactionID), transactionID); loadErr == nil {
		activeIntentExists = true
	} else if !errors.Is(loadErr, os.ErrNotExist) {
		return nil, loadErr
	}
	if activeIntentExists {
		lock, lockErr := afs.AcquireIndexLock(root)
		if lockErr != nil {
			return nil, fmt.Errorf("managed_scope_lock_failed")
		}
		defer lock.Release()
		if err := cognitiontxn.RejectOtherPending(root, intentFilename(transactionID)); err != nil {
			return nil, err
		}
		active, loadErr := loadIntentAt(intentPath(root, transactionID), transactionID)
		if loadErr != nil {
			return nil, fmt.Errorf("managed_scope_recovery_not_found")
		}
		return advance(root, active, true)
	}
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_apply_authorization_policy_invalid")
	}
	authorizationPolicy, authorizationIdentity, err := resolveApplyAuthorizationPolicy(cfg)
	if err != nil {
		return nil, err
	}
	if err := validateAuthorizationPolicyBinding(preview, authorizationPolicy, authorizationIdentity); err != nil {
		return nil, err
	}
	switch applyAuthorizationBranch(authorizationPolicy.EffectiveMode, preview.Plan.InteractionRequired) {
	case machinecontract.ApplyAuthorizationAuto:
		if approval != nil {
			return nil, fmt.Errorf("managed_scope_human_approval_not_authoritative_in_auto")
		}
		if policyBound == nil {
			policyBound, err = NewPolicyBoundApproval(root, preview, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339))
			if err != nil {
				return nil, err
			}
		}
		if err := validatePolicyBoundApprovalLive(root, preview, policyBound); err != nil {
			return nil, err
		}
	case machinecontract.ApplyAuthorizationReview, machinecontract.ApplyAuthorizationLegacy:
		if policyBound != nil {
			return nil, fmt.Errorf("managed_scope_policy_bound_approval_not_authoritative")
		}
		if err := validateApproval(preview, approval); err != nil {
			return nil, err
		}
		if err := admitApprovalChannel(cfg, preview, approval); err != nil {
			return nil, err
		}
	case machinecontract.ApplyAuthorizationOff:
		return nil, fmt.Errorf("managed_scope_apply_authorization_blocked: automation_off")
	default:
		return nil, fmt.Errorf("managed_scope_apply_authorization_policy_invalid")
	}
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_lock_failed")
	}
	defer lock.Release()
	if archived, archiveErr := loadIntentAt(archivePath(root, transactionID), transactionID); archiveErr == nil {
		status, inspectErr := inspectIntent(root, archived, false)
		if inspectErr != nil || status.ThirdPartyConflict || status.State != "complete" {
			return nil, fmt.Errorf("managed_scope_archived_transaction_conflict")
		}
		return resultFor(archived, "already_applied", nil), nil
	}
	if err := cognitiontxn.RejectOtherPending(root, intentFilename(transactionID)); err != nil {
		return nil, err
	}
	if active, loadErr := loadIntentAt(intentPath(root, transactionID), transactionID); loadErr == nil {
		return advance(root, active, true)
	} else if !errors.Is(loadErr, os.ErrNotExist) {
		return nil, loadErr
	}
	rebuilt, err := Build(root, preview.Plan.PreparedAt, preview.CandidateSet)
	if err != nil || rebuilt.EnvelopeDigest != preview.EnvelopeDigest {
		return nil, fmt.Errorf("managed_scope_replay_mismatch")
	}
	if err := classifyPreviewPreimages(root, preview); err != nil {
		return nil, err
	}
	if policyBound != nil {
		if err := validatePolicyBoundApprovalLive(root, preview, policyBound); err != nil {
			return nil, err
		}
	}
	if err := cognitiontxn.EnsureSafeDirectory(root, ".aoci/transactions/history"); err != nil {
		return nil, fmt.Errorf("managed_scope_runtime_boundary_invalid: %w", err)
	}
	preimages, err := capturePreimages(root, preview)
	if err != nil {
		return nil, err
	}
	posts := []cognitiontxn.Postimage{}
	for _, image := range formalImages(preview) {
		posts = append(posts, cognitiontxn.Postimage{Path: image.Path, SHA: image.PostimageSHA256, Data: image.PostimageBytes})
	}
	staging, err := cognitiontxn.Stage(root, Operation, transactionID, posts, transactionFault)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_staging_failed: %w", err)
	}
	createdAt := preview.Plan.PreparedAt
	if approval != nil {
		createdAt = approval.ApprovedAt
	} else if policyBound != nil {
		createdAt = policyBound.CreatedAt
	}
	intent := &RecoveryIntent{Version: machinecontract.ManagedScopeRecoveryV2, Operation: Operation,
		TransactionID: transactionID, Preview: *preview, Approval: approval, PolicyBoundApproval: policyBound, Staging: staging,
		Preimages: preimages, CreatedAt: createdAt}
	intent.RecoveryDigest, err = recoveryIdentity(*intent)
	if err != nil {
		return nil, err
	}
	intentBytes, err := Encode(intent)
	if err != nil {
		return nil, err
	}
	if err := settlePreviewTargetsDeleteOnly(root, preview); err != nil {
		return nil, err
	}
	if err := cognitiontxn.SaveImmutable(intentPath(root, transactionID), intentBytes); err != nil {
		return nil, fmt.Errorf("managed_scope_recovery_intent_failed: %w", err)
	}
	if err := transactionFault("after_intent"); err != nil {
		return nil, err
	}
	return advance(root, intent, false)
}

func Resume(repositoryRoot, transactionID string) (*Result, error) {
	root, err := filepath.Abs(repositoryRoot)
	if err != nil || !validTransactionID(transactionID) {
		return nil, fmt.Errorf("managed_scope_transaction_invalid")
	}
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_lock_failed")
	}
	defer lock.Release()
	if err := cognitiontxn.RejectOtherPending(root, intentFilename(transactionID)); err != nil {
		return nil, err
	}
	intent, err := loadIntentAt(intentPath(root, transactionID), transactionID)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_recovery_not_found")
	}
	return advance(root, intent, true)
}

// PublishedError is an Apply or Resume failure that followed at least one
// formal write of this transaction: Written names what it published, so a
// caller reports the write as started instead of judging from bytes another
// writer may have changed meanwhile (rv95).
type PublishedError struct {
	Written []string
	cause   error
}

func (err *PublishedError) Error() string { return err.cause.Error() }
func (err *PublishedError) Unwrap() error { return err.cause }

func advance(root string, intent *RecoveryIntent, resuming bool) (result *Result, err error) {
	written := []string{}
	defer func() {
		if err != nil && len(written) > 0 {
			err = &PublishedError{Written: append([]string(nil), written...), cause: err}
		}
	}()
	if resuming {
		if err := settlePreviewTargets(root, &intent.Preview); err != nil {
			return nil, err
		}
	} else {
		if err := settlePreviewTargetsDeleteOnly(root, &intent.Preview); err != nil {
			return nil, err
		}
	}
	status, err := inspectIntent(root, intent, true)
	if err != nil {
		return nil, err
	}
	if status.ThirdPartyConflict {
		return nil, fmt.Errorf("managed_scope_recovery_conflict")
	}
	for _, image := range formalImages(&intent.Preview) {
		target := targetStatus(status, image.Path)
		if target.State == cognitiontxn.StatePostimage {
			continue
		}
		if target.State != cognitiontxn.StatePreimage {
			return nil, fmt.Errorf("managed_scope_target_conflict: %s", image.Path)
		}
		if image.Path == ".aoci/baseline.json" {
			if err := validateSourceGuards(root, intent); err != nil {
				return nil, err
			}
		}
		if err := transactionFault("before_publish_" + safeFaultName(image.Path)); err != nil {
			return nil, err
		}
		data, err := cognitiontxn.ReadStaged(root, intent.Staging, image.Path)
		if err != nil {
			return nil, err
		}
		if err := afs.AtomicWriteCAS(filepath.Join(root, filepath.FromSlash(image.Path)), data, image.PreimageSHA256); err != nil {
			// The exchange can land before its clean-up fails (rv96): a target
			// already at this transaction's postimage was published by it.
			if current, hashErr := baseline.HashFile(filepath.Join(root, filepath.FromSlash(image.Path))); hashErr == nil &&
				current.SHA256 == image.PostimageSHA256 && image.PostimageSHA256 != image.PreimageSHA256 {
				written = append(written, image.Path)
			}
			return nil, fmt.Errorf("managed_scope_publish_failed[%s]: %w", image.Path, err)
		}
		written = append(written, image.Path)
		if err := transactionFault("after_publish_" + safeFaultName(image.Path)); err != nil {
			return nil, err
		}
		status, err = inspectIntent(root, intent, true)
		if err != nil || status.ThirdPartyConflict {
			return nil, fmt.Errorf("managed_scope_post_publish_conflict: %s", image.Path)
		}
	}
	if err := internalVerify(root, intent); err != nil {
		return nil, fmt.Errorf("managed_scope_internal_verify_failed: %w", err)
	}
	// Once the new Scope is verified, Maintain can judge the remaining work
	// afresh. Apply and Resume both hold the index lock here.
	codebatch.ClearSoloBuild(root)
	result = resultFor(intent, "applied", written)
	if err := saveResult(root, intent.TransactionID, result); err != nil {
		return nil, err
	}
	if err := transactionFault("before_ledger"); err != nil {
		return nil, err
	}
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return nil, err
	}
	if err := ensureScopeLedger(root, cfg.LedgerEnabled, ledger.Event{Op: "managed_scope_change_apply",
		Source: authorizationSource(intent), Result: ledger.ResultOK, AppliedCount: formalMutationCount(&intent.Preview),
		RecoveryTransactionID: intent.TransactionID, PreIndexSHA256: intent.Preview.IndexPostimage.PreimageSHA256,
		PostIndexSHA256: intent.Preview.IndexPostimage.PostimageSHA256, IndexSHA256: intent.Preview.IndexPostimage.PostimageSHA256,
		BaselineSHA256: intent.Preview.BaselinePostimage.PostimageSHA256}); err != nil {
		return nil, fmt.Errorf("managed_scope_ledger_failed: %w", err)
	}
	if err := transactionFault("before_archive"); err != nil {
		return nil, err
	}
	intentBytes, _ := Encode(intent)
	if err := cognitiontxn.ArchiveImmutable(intentPath(root, intent.TransactionID), archivePath(root, intent.TransactionID), intentBytes); err != nil {
		return nil, fmt.Errorf("managed_scope_archive_failed: %w", err)
	}
	result.RecoveryAvailable = false
	return result, nil
}

func formalMutationCount(preview *Preview) int {
	count := 0
	for _, image := range formalImages(preview) {
		if image.PreimageSHA256 != image.PostimageSHA256 {
			count++
		}
	}
	return count
}

func authorizationSource(intent *RecoveryIntent) string {
	if intent != nil && intent.PolicyBoundApproval != nil {
		return ledger.SourcePolicy
	}
	return ledger.SourceHuman
}

func Rollback(repositoryRoot, transactionID string) (*Result, error) {
	root, err := filepath.Abs(repositoryRoot)
	if err != nil || !validTransactionID(transactionID) {
		return nil, fmt.Errorf("managed_scope_transaction_invalid")
	}
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_lock_failed")
	}
	defer lock.Release()
	if err := cognitiontxn.RejectOtherPending(root, intentFilename(transactionID)); err != nil {
		return nil, err
	}
	intent, err := loadIntentAt(intentPath(root, transactionID), transactionID)
	if err != nil {
		return nil, fmt.Errorf("managed_scope_recovery_not_found")
	}
	if _, statErr := os.Lstat(resultPath(root, transactionID, "applied")); statErr == nil {
		return nil, fmt.Errorf("managed_scope_rollback_completed_forbidden")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	if _, statErr := os.Lstat(archivePath(root, transactionID)); statErr == nil {
		return nil, fmt.Errorf("managed_scope_rollback_completed_forbidden")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	if err := settlePreviewTargets(root, &intent.Preview); err != nil {
		return nil, err
	}
	status, err := inspectIntent(root, intent, true)
	if err != nil || status.ThirdPartyConflict {
		return nil, fmt.Errorf("managed_scope_rollback_conflict")
	}
	recovered := []string{}
	images := formalImages(&intent.Preview)
	for index := len(images) - 1; index >= 0; index-- {
		image := images[index]
		target := targetStatus(status, image.Path)
		if image.PreimageSHA256 == image.PostimageSHA256 || target.State == cognitiontxn.StatePreimage {
			continue
		}
		if target.State != cognitiontxn.StatePostimage {
			return nil, fmt.Errorf("managed_scope_rollback_conflict: %s", image.Path)
		}
		preimage, ok := preimageFor(intent.Preimages, image.Path)
		if !ok || digestBytes(preimage.PostimageBytes) != image.PreimageSHA256 {
			return nil, fmt.Errorf("managed_scope_rollback_preimage_missing: %s", image.Path)
		}
		if err := afs.AtomicWriteCAS(filepath.Join(root, filepath.FromSlash(image.Path)), preimage.PostimageBytes, image.PostimageSHA256); err != nil {
			return nil, fmt.Errorf("managed_scope_rollback_failed[%s]: %w", image.Path, err)
		}
		recovered = append(recovered, image.Path)
		status, err = inspectIntent(root, intent, true)
		if err != nil || status.ThirdPartyConflict {
			return nil, fmt.Errorf("managed_scope_rollback_postwrite_conflict")
		}
	}
	var result *Result
	if existing, loadErr := loadResultAt(resultPath(root, intent.TransactionID, "rolled_back"), intent.TransactionID); loadErr == nil && existing.Status == "rolled_back" {
		result = existing
	} else if !errors.Is(loadErr, os.ErrNotExist) {
		return nil, loadErr
	} else {
		result = resultFor(intent, "rolled_back", nil)
		result.RecoveredPaths = recovered
		result.IndexSHA256 = intent.Preview.IndexPostimage.PreimageSHA256
		result.BaselineSHA256 = intent.Preview.BaselinePostimage.PreimageSHA256
		result.RecoveryAvailable = false
		if err := saveResult(root, intent.TransactionID, result); err != nil {
			return nil, err
		}
	}
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return nil, err
	}
	if err := ensureScopeLedger(root, cfg.LedgerEnabled, ledger.Event{Op: "managed_scope_change_rollback",
		Source: authorizationSource(intent), Result: ledger.ResultOK, RecoveredCount: len(result.RecoveredPaths), RecoveryTransactionID: intent.TransactionID,
		IndexSHA256: intent.Preview.IndexPostimage.PreimageSHA256, BaselineSHA256: intent.Preview.BaselinePostimage.PreimageSHA256}); err != nil {
		return nil, err
	}
	intentBytes, _ := Encode(intent)
	rbArchive := rolledBackArchivePath(root, transactionID)
	if existingArchive, readErr := os.ReadFile(rbArchive); readErr == nil && !bytes.Equal(existingArchive, intentBytes) {
		rbArchive = filepath.Join(root, ".aoci", "archive", fmt.Sprintf("scope-%s-rolled-back-%s.json", transactionID, digestBytes(intentBytes)[:8]))
	}
	if err := cognitiontxn.ArchiveImmutable(intentPath(root, transactionID), rbArchive, intentBytes); err != nil {
		return nil, err
	}
	return result, nil
}

func Inspect(repositoryRoot, transactionID string) (*Status, error) {
	root, err := filepath.Abs(repositoryRoot)
	if err != nil || !validTransactionID(transactionID) {
		return nil, fmt.Errorf("managed_scope_transaction_invalid")
	}
	intent, err := loadIntentAt(intentPath(root, transactionID), transactionID)
	active := true
	if errors.Is(err, os.ErrNotExist) {
		intent, err = loadIntentAt(archivePath(root, transactionID), transactionID)
		if errors.Is(err, os.ErrNotExist) {
			intent, err = loadIntentAt(rolledBackArchivePath(root, transactionID), transactionID)
		}
		active = false
	}
	if err != nil {
		return nil, fmt.Errorf("managed_scope_transaction_not_found")
	}
	return inspectIntent(root, intent, active)
}

func inspectIntent(root string, intent *RecoveryIntent, active bool) (*Status, error) {
	result := &Status{Version: machinecontract.ManagedScopeChangeStatusV2, TransactionID: intent.TransactionID,
		Targets: []TargetStatus{}, RecoveryAvailable: active, RollbackAvailable: active}
	pre, post, unknown := 0, 0, 0
	seenPreimage := false
	for _, image := range formalImages(&intent.Preview) {
		state, actual, err := cognitiontxn.Classify(filepath.Join(root, filepath.FromSlash(image.Path)), image.PreimageSHA256, image.PostimageSHA256, false)
		if err != nil {
			return nil, err
		}
		result.Targets = append(result.Targets, TargetStatus{Path: image.Path, State: state, ActualSHA256: actual})
		noop := image.PreimageSHA256 == image.PostimageSHA256
		switch state {
		case cognitiontxn.StatePreimage:
			pre++
			if !noop {
				seenPreimage = true
			}
		case cognitiontxn.StatePostimage:
			post++
			if !noop && seenPreimage {
				unknown++
			}
		default:
			unknown++
		}
	}
	switch {
	case unknown > 0:
		result.State, result.ThirdPartyConflict = "conflict", true
	case post == len(result.Targets):
		result.State = "complete"
	case pre == len(result.Targets):
		result.State = "preimage"
	default:
		result.State = "partial"
	}
	if !active {
		result.RecoveryAvailable, result.RollbackAvailable = false, false
	}
	return result, nil
}

func validatePreview(preview *Preview) error {
	want, err := previewIdentity(*preview)
	if err != nil || want != preview.PreviewID || want != preview.EnvelopeDigest || preview.Version != machinecontract.ManagedScopeChangePreviewV2 {
		return fmt.Errorf("managed_scope_preview_identity_invalid")
	}
	if preview.EnvelopeVersion != machinecontract.ManagedScopeChangeEnvelopeV2 {
		return fmt.Errorf("managed_scope_envelope_version_invalid")
	}
	for _, image := range formalImages(preview) {
		if digestBytes(image.PostimageBytes) != image.PostimageSHA256 {
			return fmt.Errorf("managed_scope_postimage_identity_invalid: %s", image.Path)
		}
	}
	return nil
}

// settlePreviewTargets settles a cut CAS exchange beside every formal image
// before a resume or rollback inspects them; Inspect only reads (rv34).
func settlePreviewTargets(root string, preview *Preview) error {
	paths := []string{}
	for _, image := range formalImages(preview) {
		paths = append(paths, image.Path)
	}
	return cognitiontxn.SettleTargets(root, paths...)
}

func settlePreviewTargetsDeleteOnly(root string, preview *Preview) error {
	paths := []string{}
	for _, image := range formalImages(preview) {
		paths = append(paths, image.Path)
	}
	return cognitiontxn.SettleTargetsDeleteOnly(root, paths...)
}

func classifyPreviewPreimages(root string, preview *Preview) error {
	for _, image := range formalImages(preview) {
		state, _, err := cognitiontxn.Classify(filepath.Join(root, filepath.FromSlash(image.Path)), image.PreimageSHA256, image.PostimageSHA256, false)
		if err != nil || (state != cognitiontxn.StatePreimage && !(image.PreimageSHA256 == image.PostimageSHA256 && state == cognitiontxn.StatePostimage)) {
			return fmt.Errorf("managed_scope_third_party_conflict: %s", image.Path)
		}
	}
	return nil
}

func capturePreimages(root string, preview *Preview) ([]FormalImage, error) {
	result := []FormalImage{}
	for _, image := range formalImages(preview) {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(image.Path)))
		if err != nil || digestBytes(data) != image.PreimageSHA256 {
			return nil, fmt.Errorf("managed_scope_preimage_capture_failed: %s", image.Path)
		}
		result = append(result, FormalImage{Path: image.Path, PreimageState: "present", PreimageSHA256: image.PreimageSHA256,
			PostimageSHA256: image.PreimageSHA256, PostimageBytes: data})
	}
	return result, nil
}

func validateSourceGuards(root string, intent *RecoveryIntent) error {
	return validateSourceGuardsWithCurationBasis(root, intent, false)
}

// replayPlanTimeCuration=true means the call happens after the postimage has been published. The paths excluded
// by Curation are then no longer in the Baseline on disk, and recomputing by the current Baseline would give
// another exclusion set and evaluation identity, judging a completed transaction stale and never archivable
// (review correction). After publication the plan-time facts in the envelope must be replayed.
func validateSourceGuardsWithCurationBasis(root string, intent *RecoveryIntent, replayPlanTimeCuration bool) error {
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return fmt.Errorf("managed_scope_source_guard_config_invalid")
	}
	curationDocument, _, _, err := curation.Load(root)
	if err != nil {
		return fmt.Errorf("managed_scope_source_guard_curation_invalid")
	}
	activeBaseline, exists, err := baseline.Load(root)
	if err != nil || !exists {
		return fmt.Errorf("managed_scope_source_guard_baseline_invalid")
	}
	// Evaluation identity includes configured future-path Curation exclusions,
	// even when those paths are absent from the current inventory. Reconstruct
	// the exact Build input instead of projecting only exclusions that happened
	// to produce a PathEvaluation.
	curationExclude := curation.ActiveExclusions(root, cfg.CurationExclude, curationDocument, activeBaseline)
	if replayPlanTimeCuration && intent.Preview.CurationExclusions != nil {
		curationExclude = append([]string{}, intent.Preview.CurationExclusions...)
	}
	evaluation, err := managedscope.Build(root, cfg.EffectiveManagedScope(), managedscope.BuildOptions{
		WalkOptions: cfg.WalkOptions(), CurationExclude: curationExclude})
	if err != nil || evaluation.PolicyIdentity != intent.Preview.Evaluation.PolicyIdentity {
		return fmt.Errorf("managed_scope_source_guard_inventory_changed")
	}
	currentSnapshot, err := managedscope.Snapshot(root, evaluation, managedscope.SnapshotOptions{
		HighRiskContentApproved: len(cfg.SafeInventoryHighRiskOptIn) == 0 || intent.Preview.CandidateSet.SafetyApproval != nil})
	if err != nil {
		return fmt.Errorf("managed_scope_source_guard_snapshot_changed")
	}
	formalVolumeGuards, err := FormalCognitionBaselineGuards(root, cfg.IndexPath, activeBaseline, cfg.LineEndingTolerance)
	if err != nil {
		return fmt.Errorf("managed_scope_source_guard_snapshot_changed")
	}
	for path, fingerprint := range formalVolumeGuards {
		currentSnapshot[path] = fingerprint
	}
	expected := cloneFingerprints(intent.Preview.SourceGuard)
	if len(expected) == 0 {
		// Recovery intents written before source_guard was envelope-bound retain
		// their original validation so an upgrade does not strand recovery.
		if isObserveReviewOnly(intent.Preview.CandidateSet) {
			projected, _ := observeOnlyProjection(activeBaseline, currentSnapshot, evaluationRoles(evaluation))
			if !equalFingerprints(projected, intent.Preview.Baseline.Files) {
				return fmt.Errorf("managed_scope_source_guard_snapshot_changed")
			}
			for _, rel := range intent.Preview.CandidateSet.ObserveReview.Paths {
				current, currentExists := currentSnapshot[rel]
				expectedFingerprint, expectedExists := intent.Preview.Baseline.Files[rel]
				if currentExists != expectedExists || (currentExists && current != expectedFingerprint) {
					return fmt.Errorf("managed_scope_source_guard_drift: %s", rel)
				}
			}
			return nil
		}
		expected = cloneFingerprints(intent.Preview.Baseline.Files)
	}
	// Source validation runs immediately before Baseline publication and again
	// after internal Apply verification. The transaction's own Root postimage is
	// therefore authoritative here; every other source remains Plan-preimage-bound.
	if _, guarded := expected[cfg.IndexPath]; guarded {
		fingerprint := baseline.HashBytes(cfg.IndexPath, intent.Preview.IndexPostimage.PostimageBytes)
		fingerprint.Role = machinecontract.ScopeRoleIndex
		expected[cfg.IndexPath] = fingerprint
	}
	if !equalFingerprints(currentSnapshot, expected) {
		return fmt.Errorf("managed_scope_source_guard_snapshot_changed")
	}
	for rel, expectedFingerprint := range expected {
		fingerprint, err := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || fingerprint.SHA256 != expectedFingerprint.SHA256 {
			return fmt.Errorf("managed_scope_source_guard_drift: %s", rel)
		}
	}
	return nil
}

func equalFingerprints(left, right map[string]baseline.Fingerprint) bool {
	if len(left) != len(right) {
		return false
	}
	for path, fingerprint := range left {
		if right[path] != fingerprint {
			return false
		}
	}
	return true
}

func internalVerify(root string, intent *RecoveryIntent) error {
	if err := validateSourceGuardsWithCurationBasis(root, intent, true); err != nil {
		return err
	}
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		return err
	}
	indexBytes, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(cfg.IndexPath)))
	if err != nil || digestBytes(indexBytes) != intent.Preview.IndexPostimage.PostimageSHA256 {
		return fmt.Errorf("index_postimage_invalid")
	}
	budgetReport, err := BuildBudgetReport(root, cfg, indexBytes, cfg.EffectiveCognitionBudget())
	if err != nil || (budgetReport.Mode == machinecontract.BudgetModeEnforce && len(budgetReport.Violations) > 0) {
		return fmt.Errorf("budget_postimage_invalid")
	}
	value, exists, err := baseline.Load(root)
	if err != nil || !exists || value.ManagedScope == nil ||
		value.ManagedScope.PolicyIdentity != intent.Preview.Plan.NewPolicyIdentity ||
		value.ManagedScope.BudgetPolicyIdentity != intent.Preview.Plan.NewBudgetPolicyIdentity {
		return fmt.Errorf("baseline_postimage_invalid")
	}
	budgetIdentity, _ := cognitionbudget.Identity(cfg.EffectiveCognitionBudget())
	if intent.Preview.Evaluation.PolicyIdentity != value.ManagedScope.PolicyIdentity || budgetIdentity != value.ManagedScope.BudgetPolicyIdentity {
		return fmt.Errorf("policy_activation_invalid")
	}
	return nil
}

func resultFor(intent *RecoveryIntent, status string, written []string) *Result {
	if status == "applied" {
		written = append([]string{}, intent.Preview.Plan.WriteSet...)
	}
	return &Result{Version: machinecontract.ManagedScopeChangeResultV2, TransactionID: intent.TransactionID,
		Status: status, EnvelopeDigest: intent.Preview.EnvelopeDigest, WrittenPaths: append([]string{}, written...),
		AuthorizationMechanism: authorizationMechanism(intent), ApprovalDigest: authorizationDigest(intent),
		RecoveredPaths: []string{}, IndexSHA256: intent.Preview.IndexPostimage.PostimageSHA256,
		BaselineSHA256: intent.Preview.BaselinePostimage.PostimageSHA256,
		PolicyIdentity: intent.Preview.Plan.NewPolicyIdentity, BudgetPolicyIdentity: intent.Preview.Plan.NewBudgetPolicyIdentity,
		RecoveryAvailable: true, NetworkAccessed: false}
}

func recoveryIdentity(value RecoveryIntent) (string, error) {
	value.RecoveryDigest = ""
	return digestJSON(value)
}

func loadIntentAt(path, transactionID string) (*RecoveryIntent, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var value RecoveryIntent
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil || value.Version != machinecontract.ManagedScopeRecoveryV2 ||
		value.Operation != Operation || value.TransactionID != transactionID {
		return nil, fmt.Errorf("managed_scope_recovery_invalid")
	}
	want, err := recoveryIdentity(value)
	if err != nil || want != value.RecoveryDigest || validatePreview(&value.Preview) != nil || validateIntentAuthorization(&value) != nil {
		return nil, fmt.Errorf("managed_scope_recovery_binding_invalid")
	}
	return &value, nil
}

func saveResult(root, transactionID string, result *Result) error {
	if err := cognitiontxn.EnsureSafeDirectory(root, filepath.ToSlash(filepath.Join(".aoci", "transactions", "scope-"+transactionID))); err != nil {
		return err
	}
	data, err := Encode(result)
	if err != nil {
		return err
	}
	return cognitiontxn.SaveImmutable(resultPath(root, transactionID, result.Status), data)
}

func loadResultAt(path, transactionID string) (*Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var value Result
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil || value.Version != machinecontract.ManagedScopeChangeResultV2 || value.TransactionID != transactionID {
		return nil, fmt.Errorf("managed_scope_result_invalid")
	}
	return &value, nil
}

func intentFilename(id string) string { return "scope-" + id + ".json" }
func intentPath(root, id string) string {
	return filepath.Join(root, ".aoci", "transactions", intentFilename(id))
}
func archivePath(root, id string) string {
	return filepath.Join(root, ".aoci", "transactions", "history", intentFilename(id))
}
func rolledBackArchivePath(root, id string) string {
	return filepath.Join(root, ".aoci", "transactions", "history", "scope-"+id+"-rolled-back.json")
}
func resultPath(root, id, status string) string {
	return filepath.Join(root, ".aoci", "transactions", "scope-"+id, "result-"+safeFaultName(status)+".json")
}
func validTransactionID(value string) bool {
	return len(value) == 24 && strings.Trim(value, "0123456789abcdef") == ""
}
func safeFaultName(value string) string {
	return strings.NewReplacer("/", "_", ".", "_").Replace(value)
}
func equalStrings(left, right []string) bool {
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
func targetStatus(status *Status, path string) TargetStatus {
	for _, target := range status.Targets {
		if target.Path == path {
			return target
		}
	}
	return TargetStatus{Path: path, State: cognitiontxn.StateUnknown}
}
func preimageFor(values []FormalImage, path string) (FormalImage, bool) {
	for _, value := range values {
		if value.Path == path {
			return value, true
		}
	}
	return FormalImage{}, false
}

// ensureScopeLedger records the terminal event when the team keeps a Ledger.
// With the Ledger disabled the transaction completes without it, as an
// Entries write does: requiring it after the formal writes left the change
// applied but pending, and resume and rollback refused for the same reason,
// so the repository had no way out (audit G1).
func ensureScopeLedger(root string, enabled bool, event ledger.Event) error {
	if !enabled {
		return nil
	}
	return cognitiontxn.EnsureLedger(root, true, event)
}

package databasebootstrap

import (
	"errors"
	"fmt"
	"time"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

// Deferred is the redacted explanation returned when auto-mode Database
// Cognition Bootstrap cannot run yet because governance prerequisites or
// additional collectable sources are still pending.
type Deferred struct {
	Diagnostic
	EvidenceSources []string `json:"evidence_sources,omitempty"`
}

// AutoBootstrap executes Database Cognition Bootstrap when the repository runs
// in auto mode, uses the Volumes v1 layout, and has no Database Volume yet.
// It resumes a single pending bootstrap receipt, refuses ambiguous multiple
// pending receipts, and turns ErrNotReady into a structured Deferred diagnostic
// while returning other failures to the caller.
func AutoBootstrap(root string, now time.Time) (*Result, *Deferred, error) {
	cfg, err := config.LoadReadOnly(root)
	if err != nil || cfg.EffectiveAutomationMode() != config.AutomationModeAuto {
		return nil, nil, err
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil || set == nil || set.LayoutMode != cognition.LayoutVolumesV1 || set.Volumes[cognition.ScopeDatabase] != nil {
		return nil, nil, nil
	}
	pending, err := Pending(root)
	if err != nil {
		return nil, nil, err
	}
	if len(pending) > 0 {
		if len(pending) != 1 {
			return nil, nil, fmt.Errorf("database_bootstrap_recovery_ambiguous")
		}
		result, err := Resume(root, pending[0])
		return result, nil, err
	}
	preview, err := Prepare(root, now)
	if errors.Is(err, ErrNotReady) {
		diagnostic := Diagnose(err)
		facts, assessErr := volumegovernance.Assess(root, cfg, set)
		if assessErr != nil {
			// The Evidence is already accepted. A Code Baseline governance
			// cannot read (a merge's conflict markers, say) defers Bootstrap
			// as a not-yet-aligned Code does: the accept stands, and the next
			// step is the restore governance itself names.
			var restore *volumegovernance.BaselineRestoreError
			if errors.As(assessErr, &restore) {
				diagnostic.SafeNextAction = machinecontract.MaintainActionRestoreFormalAssets
				return nil, &Deferred{Diagnostic: diagnostic}, nil
			}
			return nil, nil, assessErr
		}
		diagnostic.SafeNextAction = facts.NextRequiredAction
		if facts.Result == volumegovernance.ResultBlocked {
			_, diagnostic.SafeNextAction = facts.BlockingRemediation()
		}
		_, sources := facts.DatabaseEvidenceRemediation()
		return nil, &Deferred{Diagnostic: diagnostic, EvidenceSources: sources}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	result, err := Apply(root, preview)
	return landedByConcurrentCaller(root, cfg, result, err)
}

// landedByConcurrentCaller turns Apply's locked-replay mismatch into "nothing
// to do" when the Database Volume is present on disk afterwards: a concurrent
// caller won the index lock and landed Bootstrap first, so the replay found it
// no longer required. The mismatch fails before staging, so this caller wrote
// nothing. Any other failure, including one after staging began, is returned
// unchanged so Recovery stays visible.
func landedByConcurrentCaller(root string, cfg *config.Config, result *Result, err error) (*Result, *Deferred, error) {
	if err == nil {
		return result, nil, nil
	}
	if err.Error() != errPreviewReplayMismatch {
		return nil, nil, err
	}
	if set, loadErr := cognition.Load(root, cfg.IndexPath); loadErr == nil && set != nil && set.Volumes[cognition.ScopeDatabase] != nil {
		return nil, nil, nil
	}
	return nil, nil, err
}

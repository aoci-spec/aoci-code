package cognitiontxn

import (
	"testing"

	"github.com/aoci-spec/aoci-code/internal/ledger"
)

// TerminalEventEqual is the judgement EnsureLedger applies; callers that must
// predict EnsureLedger's verdict (the remove path's Ledger id choice, #255) rely
// on it agreeing field for field.
func TestTerminalEventEqualMatchesEnsureLedger(t *testing.T) {
	base := ledger.Event{Op: "remove_entry", Source: ledger.SourceAgent, Result: ledger.ResultOK, AppliedCount: 1,
		RecoveryTransactionID: "id", PreIndexSHA256: "pre", PostIndexSHA256: "post", IndexSHA256: "post",
		BaselineSHA256: "baseline"}
	if !TerminalEventEqual(base, base) {
		t.Fatal("an event must equal itself")
	}
	for name, mutate := range map[string]func(*ledger.Event){
		"source":    func(e *ledger.Event) { e.Source = ledger.SourceHuman },
		"result":    func(e *ledger.Event) { e.Result = "error" },
		"applied":   func(e *ledger.Event) { e.AppliedCount = 2 },
		"recovered": func(e *ledger.Event) { e.RecoveredCount = 1 },
		"baseline":  func(e *ledger.Event) { e.BaselineSHA256 = "other" },
		"index":     func(e *ledger.Event) { e.IndexSHA256 = "other" },
		"pre":       func(e *ledger.Event) { e.PreIndexSHA256 = "other" },
		"post":      func(e *ledger.Event) { e.PostIndexSHA256 = "other" },
	} {
		changed := base
		mutate(&changed)
		if TerminalEventEqual(changed, base) {
			t.Errorf("a different %s must not count as the same terminal event", name)
		}
	}

	root := t.TempDir()
	if err := EnsureLedger(root, true, base); err != nil {
		t.Fatalf("first terminal event: %v", err)
	}
	if err := EnsureLedger(root, true, base); err != nil {
		t.Fatalf("an equal event must be idempotent: %v", err)
	}
	conflicting := base
	conflicting.BaselineSHA256 = "other"
	if TerminalEventEqual(conflicting, base) != (EnsureLedger(root, true, conflicting) == nil) {
		t.Fatal("TerminalEventEqual and EnsureLedger disagree on a conflicting event")
	}
}

func TestEnsureLedgerForRecoveryMatchesAcrossSourceAndRejectsDigestConflict(t *testing.T) {
	root := t.TempDir()
	base := ledger.Event{
		Op:                    "update_entries",
		Source:                ledger.SourceAgent,
		Result:                ledger.ResultOK,
		AppliedCount:          1,
		RecoveryTransactionID: "tx-recovery-1",
		PreIndexSHA256:        "pre",
		PostIndexSHA256:       "post",
		IndexSHA256:           "post",
		BaselineSHA256:        "baseline",
	}
	if err := EnsureLedgerForRecovery(root, false, base); err != nil {
		t.Fatalf("disabled ledger must be no-op: %v", err)
	}
	if err := EnsureLedgerForRecovery(root, true, base); err != nil {
		t.Fatalf("initial recovery ledger append failed: %v", err)
	}
	if err := EnsureLedgerForRecovery(root, true, base); err != nil {
		t.Fatalf("same-source recovery replay failed: %v", err)
	}
	crossSurface := base
	crossSurface.Source = ledger.SourceHuman
	if err := EnsureLedgerForRecovery(root, true, crossSurface); err != nil {
		t.Fatalf("cross-surface recovery with matching commit facts must succeed: %v", err)
	}
	conflicting := crossSurface
	conflicting.BaselineSHA256 = "different-baseline"
	if err := EnsureLedgerForRecovery(root, true, conflicting); err == nil {
		t.Fatal("cross-surface recovery with differing digest must fail closed")
	}
}

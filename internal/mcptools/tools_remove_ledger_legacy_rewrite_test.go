package mcptools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/ledger"
)

// A version-1 remove receipt left by 0.1.0-rc14 after a Ledger conflict (#255),
// with its Volume and Baseline already at the postimage. It returns the plan the
// receipt was written from and the path-derived legacy id.
func legacyRemoveReceiptFixture(t *testing.T) (string, *removePlan, string) {
	t.Helper()
	root := buildVolumeRepo(t, true, false)
	if err := os.Remove(filepath.Join(root, "main.go")); err != nil {
		t.Fatal(err)
	}
	plan, fail := planVolumeRemoveEntry(root, "code:main.go", true)
	if fail != nil {
		t.Fatal(fail)
	}
	receiptFromPlan(t, root, plan)
	if err := os.WriteFile(filepath.Join(root, "aoci.code.txt"), []byte(plan.newText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aoci", "baseline.json"), []byte(plan.baselinePostimage), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, plan, removeTransactionID(root, "code:main.go")
}

func ownTerminalEvent(plan *removePlan, id, source string) ledger.Event {
	return volumeRemoveTerminalEvent(source, id, removeRecovery{
		PreIndexSHA256: plan.indexHash, PostIndexSHA256: indexTextHash(plan.newText),
		BaselinePostSHA256: plan.baselinePostSHA256,
	})
}

// An earlier, completed removal of the same object: same legacy id and index
// hashes, a different Baseline.
func historicalRemovalEvent(plan *removePlan, id string) ledger.Event {
	event := ownTerminalEvent(plan, id, ledger.SourceAgent)
	event.BaselineSHA256 = strings.Repeat("c", 64)
	return event
}

func removeEvents(t *testing.T, root string) []ledger.Event {
	t.Helper()
	events, _ := ledger.Recent(root, 0)
	var out []ledger.Event
	for _, event := range events {
		if event.Op == "remove_entry" {
			out = append(out, event)
		}
	}
	return out
}

// rewriteAsRC12 reproduces what 0.2.0-rc9 to rc12 did before reaching the
// Ledger step: the version-1 receipt became version 2 carrying the legacy id.
func rewriteAsRC12(t *testing.T, root, legacy string) {
	t.Helper()
	receipt, err := loadRemoveRecovery(root, "code:main.go")
	if err != nil || receipt == nil {
		t.Fatalf("load receipt: %v", err)
	}
	receipt.Version, receipt.LedgerTransactionID = 2, legacy
	if err := saveRemoveRecovery(root, *receipt); err != nil {
		t.Fatal(err)
	}
}

func TestVolumeRemoveLegacyReceiptRewrittenByRC12Closes(t *testing.T) {
	root, plan, legacy := legacyRemoveReceiptFixture(t)
	ledger.Append(root, true, historicalRemovalEvent(plan, legacy))
	rewriteAsRC12(t, root, legacy)

	if _, fail := ApplyRemoveEntry(root, "code:main.go", ledger.SourceAgent, true, false); fail != nil {
		t.Fatalf("a receipt rc12 rewrote with the legacy id stays stuck: %s", fail.Msg)
	}
	if pending := pendingRemoveReceipts(t, root); len(pending) != 0 {
		t.Fatalf("receipt left behind: %v", pending)
	}
	events := removeEvents(t, root)
	if len(events) != 2 || events[1].RecoveryTransactionID == legacy {
		t.Fatalf("want the historical event plus one under a fresh id, got %+v", events)
	}
}

func TestVolumeRemoveLegacyReceiptRewrittenByRC12ReusesOwnEvent(t *testing.T) {
	root, plan, legacy := legacyRemoveReceiptFixture(t)
	ledger.Append(root, true, ownTerminalEvent(plan, legacy, ledger.SourceAgent))
	rewriteAsRC12(t, root, legacy)

	if _, fail := ApplyRemoveEntry(root, "code:main.go", ledger.SourceAgent, true, false); fail != nil {
		t.Fatalf("resume failed: %s", fail.Msg)
	}
	if pending := pendingRemoveReceipts(t, root); len(pending) != 0 {
		t.Fatalf("receipt left behind: %v", pending)
	}
	if events := removeEvents(t, root); len(events) != 1 || events[0].RecoveryTransactionID != legacy {
		t.Fatalf("the receipt's own event must be reused, not appended again: %+v", events)
	}
}

// EnsureLedger judges the first event under an id, so the id choice must too:
// a historical event ahead of the receipt's own event means the legacy id is
// not this receipt's.
func TestVolumeRemoveLegacyReceiptFollowsFirstLedgerEvent(t *testing.T) {
	root, plan, legacy := legacyRemoveReceiptFixture(t)
	ledger.Append(root, true, historicalRemovalEvent(plan, legacy))
	ledger.Append(root, true, ownTerminalEvent(plan, legacy, ledger.SourceAgent))

	if _, fail := ApplyRemoveEntry(root, "code:main.go", ledger.SourceAgent, true, false); fail != nil {
		t.Fatalf("resume failed: %s", fail.Msg)
	}
	if pending := pendingRemoveReceipts(t, root); len(pending) != 0 {
		t.Fatalf("receipt left behind: %v", pending)
	}
	if events := removeEvents(t, root); len(events) != 3 || events[2].RecoveryTransactionID == legacy {
		t.Fatalf("want a third event under a fresh id after the historical one wins, got %+v", events)
	}
}

// The receipt's own event written by the CLI does not match a resume through
// MCP; the receipt still closes, with a second terminal event.
func TestVolumeRemoveLegacyReceiptOtherSourceCloses(t *testing.T) {
	root, plan, legacy := legacyRemoveReceiptFixture(t)
	ledger.Append(root, true, ownTerminalEvent(plan, legacy, ledger.SourceHuman))

	if _, fail := ApplyRemoveEntry(root, "code:main.go", ledger.SourceAgent, true, false); fail != nil {
		t.Fatalf("resume failed: %s", fail.Msg)
	}
	if pending := pendingRemoveReceipts(t, root); len(pending) != 0 {
		t.Fatalf("receipt left behind: %v", pending)
	}
	if events := removeEvents(t, root); len(events) != 2 {
		t.Fatalf("want the CLI event and one MCP event, got %+v", events)
	}
}

package mcptools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestConcurrentStalePlanGuidesReMaintainWithoutResubmit(t *testing.T) {
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			root := buildLargeCodeCandidateRepo(t, 1)
			sessionA := connectMCPClient(t, root)
			sessionB := connectMCPClient(t, root)

			maintainA := maintainVolumeBatch(t, sessionA)
			maintainB := maintainVolumeBatch(t, sessionB)

			argsA := codeBatchArguments(wireCodePlan(maintainA))
			entriesA := argsA["entries"].([]map[string]any)
			entriesA[0]["new_entry"] = strings.Replace(entriesA[0]["new_entry"].(string), "F:", "F:Session A ", 1)
			appliedA := applyVolumeBatch(t, sessionA, argsA)
			if appliedA.Status != autoStatusApplied || appliedA.Applied != 1 {
				t.Fatalf("session A should apply cleanly: %#v", appliedA)
			}

			argsB := codeBatchArguments(wireCodePlan(maintainB))
			entriesB := argsB["entries"].([]map[string]any)
			entriesB[0]["new_entry"] = strings.Replace(entriesB[0]["new_entry"].(string), "F:", "F:Session B ", 1)
			rejectedB := applyVolumeBatch(t, sessionB, argsB)

			if rejectedB.Status != autoStatusStopped || rejectedB.FormalWritesStarted || rejectedB.Applied != 0 {
				t.Fatalf("stale concurrent batch must stop with zero writes: %#v", rejectedB)
			}
			if len(rejectedB.Findings) == 0 || rejectedB.Findings[0].Code != errWriteConflict {
				t.Fatalf("stale concurrent batch must report write_conflict finding: %#v", rejectedB.Findings)
			}
			if !strings.Contains(rejectedB.Findings[0].Message, "code_candidate_plan_stale") {
				t.Fatalf("stale concurrent batch must preserve code_candidate_plan_stale: %#v", rejectedB.Findings[0])
			}
			if !strings.Contains(rejectedB.NextAction, "aoci_maintain") {
				t.Fatalf("next_action must guide caller to re-run aoci_maintain, got %q", rejectedB.NextAction)
			}
			stoppedContract := mcpContract(textassets.ContractMaintainActionUpdateStopped)
			if rejectedB.NextAction == stoppedContract {
				t.Fatalf("normal concurrent stale plan must not use fault stop next_action: %q", rejectedB.NextAction)
			}
			action := rejectedB.Findings[0].SafeRepairAction
			if !strings.Contains(action, "aoci_maintain") {
				t.Fatalf("safe_repair_action must guide caller to aoci_maintain, got %q", action)
			}
			if strings.Contains(action, "resubmit the same complete batch") || strings.Contains(action, "重新提交同一完整批次") {
				t.Fatalf("safe_repair_action must not instruct resubmitting stale batch: %q", action)
			}
		})
	}
}

func TestLockTimeoutGuidanceCarriesHolderFactsAndAvoidsNonLocalizedLeak(t *testing.T) {
	createdAt := time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC).Format(time.RFC3339)
	lockErr := &afs.LockTimeoutError{
		Timeout:         10 * time.Second,
		LockPath:        "/repo/.aoci/lock",
		HolderPID:       42424,
		HolderCreatedAt: createdAt,
	}
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			msg := formatLockTimeoutMessage(lockErr)
			if strings.Contains(msg, "non-localized diagnostic") || strings.Contains(msg, "未本地化") {
				t.Fatalf("lock timeout message leaked non-localized diagnostic: %q", msg)
			}
			if !strings.Contains(msg, "pid=42424") || !strings.Contains(msg, createdAt) {
				t.Fatalf("lock timeout message must include pid and created_at, got %q", msg)
			}

			fail := maintainLockFailure(lockErr)
			if fail.Code != errWriteConflict || fail.ConflictKind != writeConflictLockTimeout {
				t.Fatalf("lock timeout must carry writeConflictLockTimeout, got %#v", fail)
			}
			if !strings.Contains(fail.Msg, "pid=42424") || !strings.Contains(fail.Msg, createdAt) {
				t.Fatalf("maintainLockFailure must carry holder diagnostics: %q", fail.Msg)
			}
			if !strings.Contains(fail.Hint, "aoci_maintain") {
				t.Fatalf("lock timeout hint must guide to aoci_maintain, got %q", fail.Hint)
			}

			// Fallback when a caller wraps bare ErrLockTimeout without LockTimeoutError.
			generic := formatLockTimeoutMessage(fmt.Errorf("held: %w", afs.ErrLockTimeout))
			if strings.Contains(generic, "non-localized diagnostic") || strings.Contains(generic, "未本地化") {
				t.Fatalf("generic lock timeout leaked non-localized diagnostic: %q", generic)
			}
		})
	}
}

func TestDeadOwnerLockTimeoutGuidanceDistinguishesExitedHolderInBothLocales(t *testing.T) {
	deadWithWait := &afs.LockTimeoutError{
		Timeout:               10 * time.Second,
		LockPath:              "/repo/.aoci/lock",
		HolderPID:             42424,
		HolderDead:            true,
		StaleRemainingSeconds: 45,
	}
	deadNoWait := &afs.LockTimeoutError{
		Timeout:    10 * time.Second,
		LockPath:   "/repo/.aoci/lock",
		HolderPID:  42424,
		HolderDead: true,
	}
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			failWait := lockTimeoutFail(deadWithWait)
			if failWait.Code != errWriteConflict || failWait.ConflictKind != writeConflictLockTimeoutDeadOwner {
				t.Fatalf("dead owner must carry writeConflictLockTimeoutDeadOwner, got %#v", failWait)
			}
			if failWait.LockStaleRemainingSeconds != 45 {
				t.Fatalf("expected LockStaleRemainingSeconds=45, got %d", failWait.LockStaleRemainingSeconds)
			}
			if !strings.Contains(failWait.Msg, "pid=42424") || !strings.Contains(failWait.Msg, "45") {
				t.Fatalf("dead owner msg must include pid and remaining seconds, got %q", failWait.Msg)
			}
			if strings.Contains(failWait.Msg, "non-localized diagnostic") || strings.Contains(failWait.Msg, "未本地化") {
				t.Fatalf("dead owner msg leaked non-localized diagnostic: %q", failWait.Msg)
			}
			if !strings.Contains(failWait.Hint, "aoci_maintain") || !strings.Contains(failWait.Hint, "45") {
				t.Fatalf("dead owner hint must mention remaining wait and aoci_maintain, got %q", failWait.Hint)
			}
			if locale == textassets.DefaultLocale {
				if !strings.Contains(failWait.Msg, "no longer exists") || strings.Contains(failWait.Hint, "Another process is writing") {
					t.Fatalf("en-US dead owner wording must distinguish exited holder: msg=%q hint=%q", failWait.Msg, failWait.Hint)
				}
			} else {
				if !strings.Contains(failWait.Msg, "已退出") || strings.Contains(failWait.Hint, "另一进程正在写入") {
					t.Fatalf("zh-CN dead owner wording must distinguish exited holder: msg=%q hint=%q", failWait.Msg, failWait.Hint)
				}
			}

			failNoWait := lockTimeoutFail(deadNoWait)
			if failNoWait.ConflictKind != writeConflictLockTimeoutDeadOwner || failNoWait.LockStaleRemainingSeconds != 0 {
				t.Fatalf("dead owner without remaining seconds had unexpected fail: %#v", failNoWait)
			}
			if !strings.Contains(failNoWait.Msg, "pid=42424") || strings.Contains(failNoWait.Msg, "in about ") || strings.Contains(failNoWait.Msg, "约 ") {
				t.Fatalf("dead owner without remaining seconds must omit remaining-time estimate: %q", failNoWait.Msg)
			}
			if !strings.Contains(failNoWait.Hint, "aoci_maintain") {
				t.Fatalf("dead owner without remaining seconds must still guide to aoci_maintain: %q", failNoWait.Hint)
			}
		})
	}
}

func TestThirdPartyConflictKeepsConservativeStopGuidance(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 1)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeBatch(t, session)
	args := codeBatchArguments(wireCodePlan(maintain))
	entries := args["entries"].([]map[string]any)
	targetRel := entries[0]["path"].(string)

	// Mutate the source file on disk while keeping the Volume unchanged so
	// planning hits source_conflict (ConflictKind == writeConflictNone).
	targetPath := filepath.Join(root, filepath.FromSlash(targetRel))
	if err := os.WriteFile(targetPath, []byte("package pkg\n// third-party edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rejected := applyVolumeBatch(t, session, args)
	if rejected.Status != autoStatusStopped || rejected.FormalWritesStarted {
		t.Fatalf("third-party source conflict must stop with zero writes: %#v", rejected)
	}
	stoppedContract := mcpContract(textassets.ContractMaintainActionUpdateStopped)
	if rejected.NextAction != stoppedContract {
		t.Fatalf("third-party conflict must retain conservative stop next_action %q, got %q", stoppedContract, rejected.NextAction)
	}
}

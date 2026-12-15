package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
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
				if !strings.Contains(failWait.Msg, "exited") || strings.Contains(failWait.Hint, "Another process is writing") {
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

// S1: Candidate source changed between Maintain and Update must guide calling
// parameterless aoci_maintain rather than resubmitting the stale batch.
func TestCandidateSourceChangedBetweenMaintainAndUpdateGuidesReMaintain(t *testing.T) {
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			root := buildLargeCodeCandidateRepo(t, 1)
			session := connectMCPClient(t, root)
			maintain := maintainVolumeBatch(t, session)
			args := codeBatchArguments(wireCodePlan(maintain))
			entries := args["entries"].([]map[string]any)
			targetRel := entries[0]["path"].(string)

			targetPath := filepath.Join(root, filepath.FromSlash(targetRel))
			if err := os.WriteFile(targetPath, []byte("package pkg\n// concurrent source edit\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			rejected := applyVolumeBatch(t, session, args)
			if rejected.Status != autoStatusStopped || rejected.FormalWritesStarted || rejected.Applied != 0 {
				t.Fatalf("source-changed batch must stop with zero writes: %#v", rejected)
			}
			if !strings.Contains(rejected.NextAction, "aoci_maintain") {
				t.Fatalf("S1: next_action must guide parameterless aoci_maintain, got %q", rejected.NextAction)
			}
			if len(rejected.Findings) == 0 || !strings.Contains(rejected.Findings[0].SafeRepairAction, "aoci_maintain") {
				t.Fatalf("S1: finding safe_repair_action must guide aoci_maintain: %#v", rejected.Findings)
			}

			// Following the guidance (re-maintain -> update) aligns cleanly.
			maintain2 := maintainVolumeBatch(t, session)
			applied := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintain2)))
			if applied.Status != autoStatusApplied || !applied.Aligned {
				t.Fatalf("S1: follow-up maintain -> update must align: %#v", applied)
			}
		})
	}
}

// S2: Hand-editing a formal Volume or hand-deleting an Entry must keep
// next_action and finding safe_repair_action aligned on restoration, never
// overwriting safe_repair_action with "call aoci_maintain".
func TestFormalAssetHandEditAndEntryDeleteKeepConsistentRestoreGuidance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, root string)
	}{
		{
			name: "hand_edit_code_volume",
			mutate: func(t *testing.T, root string) {
				codePath := filepath.Join(root, "aoci.code.txt")
				raw, err := os.ReadFile(codePath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(codePath, append(raw, []byte("\n# manual edit\n")...), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "hand_delete_entry",
			mutate: func(t *testing.T, root string) {
				codePath := filepath.Join(root, "aoci.code.txt")
				raw, err := os.ReadFile(codePath)
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(string(raw), "\n")
				kept := make([]string, 0, len(lines))
				deleted := false
				for _, line := range lines {
					if !deleted && strings.Contains(line, "[") && strings.Contains(line, "F:") {
						deleted = true
						continue
					}
					kept = append(kept, line)
				}
				if !deleted {
					t.Fatalf("expected an Entry to delete in aoci.code.txt")
				}
				if err := os.WriteFile(codePath, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildLargeCodeCandidateRepo(t, 2)
			session := connectMCPClient(t, root)
			// Align the first batch so aoci.code.txt holds an Entry, then drift one file.
			first := maintainVolumeBatch(t, session)
			firstPlan := wireCodePlan(first)
			if res := applyVolumeBatch(t, session, codeBatchArguments(firstPlan)); res.Status != autoStatusApplied {
				t.Fatalf("initial apply failed: %#v", res)
			}
			// Drift file 1 and obtain a batch before hand-editing aoci.code.txt.
			driftPath := filepath.Join(root, filepath.FromSlash(firstPlan.Candidates[0].Path))
			if err := os.WriteFile(driftPath, []byte("package pkg\n// drifted\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			maintain := maintainVolumeBatch(t, session)
			args := codeBatchArguments(wireCodePlan(maintain))
			tc.mutate(t, root)

			rejected := applyVolumeBatch(t, session, args)
			if rejected.Status != autoStatusStopped || rejected.FormalWritesStarted {
				t.Fatalf("hand-edited formal asset must stop with zero writes: %#v", rejected)
			}
			if rejected.NextAction != machinecontract.MaintainActionRestoreFormalAssets {
				t.Fatalf("S2: expected next_action=%q, got %q", machinecontract.MaintainActionRestoreFormalAssets, rejected.NextAction)
			}
			if len(rejected.Findings) == 0 {
				t.Fatalf("S2: expected finding on stopped response")
			}
			action := rejected.Findings[0].SafeRepairAction
			if strings.Contains(action, "aoci_maintain") {
				t.Fatalf("S2: finding safe_repair_action must NOT contradict restore_formal_assets with aoci_maintain: %q", action)
			}
			if !strings.Contains(strings.ToLower(action), "restore") && !strings.Contains(action, "恢复") {
				t.Fatalf("S2: finding safe_repair_action must point to restoration: %q", action)
			}
		})
	}
}

func plantStaleDirectoryLock(t *testing.T, root string) {
	t.Helper()
	lockPath := filepath.Join(root, ".aoci", "lock")
	_ = os.RemoveAll(lockPath)
	if err := os.MkdirAll(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
}

// M3 + A20 + A35: Stale directory lock (StaleDirNoCAS) must NOT be treated as
// normal concurrency; MCP answers with conservative wording pointing to .aoci/lock.
func TestStaleDirectoryLockKeepsConservativeInspectGuidance(t *testing.T) {
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			root := buildLargeCodeCandidateRepo(t, 1)
			session := connectMCPClient(t, root)
			maintain := maintainVolumeBatch(t, session)
			args := codeBatchArguments(wireCodePlan(maintain))
			plantStaleDirectoryLock(t, root)

			// Unit check (A35): lockTimeoutFail classifies stale dir distinctly.
			staleFail := lockTimeoutFail(&afs.LockTimeoutError{LockPath: filepath.Join(root, ".aoci", "lock"), StaleDirNoCAS: true})
			if staleFail.ConflictKind != writeConflictLockTimeoutStaleDir {
				t.Fatalf("M3: expected writeConflictLockTimeoutStaleDir, got %q", staleFail.ConflictKind)
			}
			if !strings.Contains(staleFail.Msg, "CAS") || !strings.Contains(staleFail.Hint, ".aoci/lock") {
				t.Fatalf("M3/A35: stale dir fail missing CAS/.aoci/lock wording: msg=%q hint=%q", staleFail.Msg, staleFail.Hint)
			}

			// End-to-end MCP update (M3 + A20): stops with conservative .aoci/lock wording, no normal-concurrency loop.
			rejected := applyVolumeBatch(t, session, args)
			if rejected.Status != autoStatusStopped || rejected.FormalWritesStarted || rejected.Applied != 0 {
				t.Fatalf("M3: stale dir lock must stop with zero writes: %#v", rejected)
			}
			if len(rejected.Findings) == 0 || rejected.Findings[0].Code != errWriteConflict {
				t.Fatalf("M3: expected write_conflict finding: %#v", rejected.Findings)
			}
			if !strings.Contains(rejected.Findings[0].Message, "CAS") {
				t.Fatalf("M3/A35: finding message must use stale-dir text: %q", rejected.Findings[0].Message)
			}
			if !strings.Contains(rejected.NextAction, ".aoci/lock") {
				t.Fatalf("M3: next_action must point to .aoci/lock, got %q", rejected.NextAction)
			}
			if strings.Contains(rejected.NextAction, "Another session is currently writing") || strings.Contains(rejected.NextAction, "另一会话正在写入") {
				t.Fatalf("M3: stale dir lock must NOT claim normal concurrency: %q", rejected.NextAction)
			}
			if !strings.Contains(rejected.Findings[0].SafeRepairAction, ".aoci/lock") {
				t.Fatalf("M3: safe_repair_action must point to .aoci/lock, got %q", rejected.Findings[0].SafeRepairAction)
			}
		})
	}
}

// S3 + S4 + A16 + A17: Unobservable holder, long-live holder, live timeout, and
// dead-owner wait seconds guidance in both locales.
func TestUnobservableLongLiveAndLockTimeoutStoppedGuidance(t *testing.T) {
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			// A16: normal live lock timeout replaces next_action and safe_repair_action.
			liveFail := lockTimeoutFail(&afs.LockTimeoutError{Timeout: 10 * time.Second, HolderPID: 101})
			liveFindings := []cognition.RepairFinding{genericMachineFinding(errWriteConflict, liveFail.Msg)}
			liveNext := applyStoppedConflictGuidance(liveFail, liveFindings, "default")
			if liveNext == "default" || !strings.Contains(liveNext, "aoci_maintain") {
				t.Fatalf("A16: live lock timeout must replace next_action with aoci_maintain guidance, got %q", liveNext)
			}

			// A17: dead-holder wait seconds must appear in next_action.
			deadFail := lockTimeoutFail(&afs.LockTimeoutError{Timeout: 10 * time.Second, HolderPID: 102, HolderDead: true, StaleRemainingSeconds: 37})
			deadFindings := []cognition.RepairFinding{genericMachineFinding(errWriteConflict, deadFail.Msg)}
			deadNext := applyStoppedConflictGuidance(deadFail, deadFindings, "default")
			if !strings.Contains(deadNext, "37") || !strings.Contains(deadNext, "aoci_maintain") {
				t.Fatalf("A17: dead-holder next_action must include wait seconds 37, got %q", deadNext)
			}

			// S3: unobservable/not-visible holder uses honest view wording (exited OR another container/namespace).
			unobsFail := lockTimeoutFail(&afs.LockTimeoutError{Timeout: 10 * time.Second, HolderPID: 103, HolderUnobservable: true, StaleRemainingSeconds: 44})
			if unobsFail.ConflictKind != writeConflictLockTimeoutUnobservableOwner {
				t.Fatalf("S3: expected writeConflictLockTimeoutUnobservableOwner, got %q", unobsFail.ConflictKind)
			}
			unobsFindings := []cognition.RepairFinding{genericMachineFinding(errWriteConflict, unobsFail.Msg)}
			unobsNext := applyStoppedConflictGuidance(unobsFail, unobsFindings, "default")
			if locale == textassets.DefaultLocale {
				if !strings.Contains(unobsFail.Msg, "not running in this process's view") || !strings.Contains(unobsFail.Msg, "another container/PID namespace") {
					t.Fatalf("S3: en-US not-visible holder must use honest view wording: %q", unobsFail.Msg)
				}
			} else {
				if !strings.Contains(unobsFail.Msg, "在本进程视野里") || !strings.Contains(unobsFail.Msg, "另一个容器/命名空间") {
					t.Fatalf("S3: zh-CN not-visible holder must use honest view wording: %q", unobsFail.Msg)
				}
			}
			if !strings.Contains(unobsFail.Msg, "pid=103") || !strings.Contains(unobsNext, "44") {
				t.Fatalf("S3: unobservable holder missing pid or remaining seconds: msg=%q next=%q", unobsFail.Msg, unobsNext)
			}

			// S4: verified live holder over stale threshold escalates with minutes & terminate guidance.
			longFail := lockTimeoutFail(&afs.LockTimeoutError{Timeout: 10 * time.Second, HolderPID: 104, HolderOverStale: true, HolderIdentityMatched: true, HolderAgeMinutes: 12})
			if longFail.ConflictKind != writeConflictLockTimeoutLongLive {
				t.Fatalf("S4: expected writeConflictLockTimeoutLongLive, got %q", longFail.ConflictKind)
			}
			longFindings := []cognition.RepairFinding{genericMachineFinding(errWriteConflict, longFail.Msg)}
			longNext := applyStoppedConflictGuidance(longFail, longFindings, "default")
			if !strings.Contains(longNext, "104") || !strings.Contains(longNext, "12") {
				t.Fatalf("S4: long-live next_action missing pid/minutes: %q", longNext)
			}
			if locale == textassets.DefaultLocale && !strings.Contains(longNext, "terminate") {
				t.Fatalf("S4: en-US long-live next_action must mention terminate: %q", longNext)
			}
			if locale == textassets.LegacyLocale && !strings.Contains(longNext, "结束该进程") {
				t.Fatalf("S4: zh-CN long-live next_action must mention 结束该进程: %q", longNext)
			}

			// Unverified long-held holder must NOT assert still running or terminate.
			unverifiedFail := lockTimeoutFail(&afs.LockTimeoutError{Timeout: 10 * time.Second, HolderPID: 105, HolderOverStale: true, HolderIdentityMatched: false, HolderAgeMinutes: 9})
			if unverifiedFail.ConflictKind != writeConflictLockTimeoutLongUnverified {
				t.Fatalf("expected writeConflictLockTimeoutLongUnverified, got %q", unverifiedFail.ConflictKind)
			}
			unverifiedFindings := []cognition.RepairFinding{genericMachineFinding(errWriteConflict, unverifiedFail.Msg)}
			unverifiedNext := applyStoppedConflictGuidance(unverifiedFail, unverifiedFindings, "default")
			for _, text := range []string{unverifiedFail.Msg, unverifiedFail.Hint, unverifiedNext, unverifiedFindings[0].SafeRepairAction} {
				if strings.Contains(text, "still running") || strings.Contains(text, "terminate") || strings.Contains(text, "仍在运行") || strings.Contains(text, "结束该进程") {
					t.Fatalf("unverified long-held holder must not assert running or terminate: %q", text)
				}
			}
		})
	}
}

// S9: Root-overview lock timeout must produce an actionable next_action instead
// of echoing fail.Msg verbatim.
func TestRootOverviewLockTimeoutProvidesActionableNextAction(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 1)
	session := connectMCPClient(t, root)
	maintain := maintainVolumeBatch(t, session)
	if res := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintain))); res.Status != autoStatusApplied {
		t.Fatalf("align failed: %#v", res)
	}
	rootRaw, err := os.ReadFile(filepath.Join(root, "aoci.txt"))
	if err != nil {
		t.Fatal(err)
	}
	plantStaleDirectoryLock(t, root)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "aoci_update_entry",
		Arguments: map[string]any{
			"root_overview": map[string]any{
				"project":           "Demo",
				"global_invariants": "One invariant",
				"root_sha256":       indexTextHash(string(rootRaw)),
			},
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	var parsed autoResult
	if err := json.Unmarshal([]byte(resText(t, res)), &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if parsed.Status != autoStatusStopped || len(parsed.Findings) == 0 {
		t.Fatalf("S9: expected stopped with finding: %#v", parsed)
	}
	if parsed.NextAction == "" || strings.HasPrefix(parsed.NextAction, "Timed out") || !strings.Contains(parsed.NextAction, ".aoci/lock") {
		t.Fatalf("S9: root_overview lock timeout next_action must be actionable (not raw timeout message), got %q", parsed.NextAction)
	}
}

// Track A mutation survivors: A13, A19, A22, A23, A24, A25, A28, A29.
func TestTrackAConflictLockStaleSurvivors(t *testing.T) {
	t.Run("A19_preset_safe_repair_action_preserved", func(t *testing.T) {
		out := LocalizeRepairFindings([]cognition.RepairFinding{{
			Code:             "custom_code",
			Message:          "custom",
			SafeRepairAction: "custom_preset_action",
		}})
		if len(out) != 1 || out[0].SafeRepairAction != "custom_preset_action" {
			t.Fatalf("A19: LocalizeRepairFindings overwrote preset SafeRepairAction: %#v", out)
		}
	})

	t.Run("A13_volume_preimage_stale_classified_as_plan_stale", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 2)
		loaded, fail := loadCognitionCtx(root)
		if fail != nil {
			t.Fatal(fail)
		}
		// Build a parallel plan with 1 sibling, then tamper with aoci.code.txt so
		// ValidateParallelSubmission returns ErrVolumePreimageStale.
		preimage := append([]byte{}, loaded.set.Volumes[cognition.ScopeCode].Raw...)
		ids := codebatch.ParallelIdentities{
			CompositeIdentity:   loaded.set.CompositeIdentity,
			ScopePolicyIdentity: "",
			CodeVolumePath:      "aoci.code.txt",
			CodeVolumeSHA256:    codebatch.BytesSHA256(preimage),
			RootSHA256:          loaded.set.Root.SHA256,
			MetaSHA256:          loaded.set.Meta.SHA256,
		}
		session := connectMCPClient(t, root)
		initial := wireCodePlan(maintainVolumeBatch(t, session))
		rel := initial.Candidates[0].Path
		fp, _ := baseline.HashFile(filepath.Join(root, filepath.FromSlash(rel)))
		cand := codebatch.Candidate{Target: codebatch.Target{
			ObjectRef: "code:" + rel, Path: rel, Change: "create", SourceSHA256: fp.SHA256,
		}}
		plan := codebatch.NewParallelPlan(ids)
		sibling, err := codebatch.BuildSiblingPlan(root, plan.LogicalPlan, ids.CompositeIdentity, ids.ScopePolicyIdentity, ids.CodeVolumePath, ids.CodeVolumeSHA256, []codebatch.Candidate{cand}, []codebatch.Candidate{cand}, 10, codebatch.Budget{})
		if err != nil {
			t.Fatal(err)
		}
		plan.Siblings = []string{sibling.BatchID}
		if err := codebatch.SaveParallelPlan(root, plan, preimage); err != nil {
			t.Fatal(err)
		}
		// Tamper Code Volume bytes so ReplayProvesReached returns false -> ErrVolumePreimageStale.
		if err := os.WriteFile(filepath.Join(root, "aoci.code.txt"), append(preimage, []byte("\n# tampered\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
		loaded2, fail2 := loadCognitionCtx(root)
		if fail2 != nil {
			t.Fatal(fail2)
		}
		item := normalizedAtomicItem{
			rel: rel, newEntry: filepath.Base(rel) + "[CG5T]: F:Test | R:- | A:- | S:-",
			sourceSHA256: fp.SHA256, candidateID: sibling.Candidates[0].CandidateID, batchID: sibling.BatchID, originalCandidateIndex: 1,
		}
		_, planFail := planCognitionVolumeUpdates(root, loaded2, []normalizedAtomicItem{item}, time.Now(), false, explicitVolumeBatchIDs{Code: sibling.BatchID})
		if planFail == nil || planFail.ConflictKind != writeConflictPlanStale || !strings.Contains(planFail.Msg, "code_candidate_volume_preimage_stale") {
			t.Fatalf("A13: expected writeConflictPlanStale for ErrVolumePreimageStale, got %#v", planFail)
		}
	})

	t.Run("A22_receipt_stale_in_rejectFreshBatchOverPendingWrite", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 1)
		plan := &atomicBatchPlan{
			batchKey: "a22key",
			volumePlan: &cognitionVolumeBatchPlan{
				codeReceipt: &codebatch.Receipt{BatchID: strings.Repeat("a", 64)},
			},
		}
		fail := rejectFreshBatchOverPendingWrite(root, plan)
		if fail == nil || fail.Code != errWriteConflict || fail.ConflictKind != writeConflictPlanStale || fail.Msg != "code_candidate_receipt_stale" {
			t.Fatalf("A22: expected writeConflictPlanStale on retired receipt, got %#v", fail)
		}
	})

	t.Run("A23_database_stale_classified_as_plan_stale", func(t *testing.T) {
		root, _, _ := buildDatabaseAgentNativeRepo(t)
		loaded, fail := loadCognitionCtx(root)
		if fail != nil {
			t.Fatal(fail)
		}
		dbAssessment := dbcognition.Assess(root, loaded.cfg.DatabaseSources, loaded.set, loaded.bl)
		dbAsset := loaded.set.Volumes[cognition.ScopeDatabase]
		dbPlan, err := dbcognition.BuildPlan(root, dbAssessment, loaded.set, 10, 65536)
		if err != nil || len(dbPlan.Candidates) == 0 {
			t.Fatalf("expected database plan candidates: %v (%#v)", err, dbPlan)
		}
		// Mutate aoci.database.txt validly (trailing newline) so DatabaseVolumeSHA256
		// mismatches during ValidateSubmission while cognition.Load still parses it.
		dbPath := filepath.Join(root, filepath.FromSlash(dbAsset.Descriptor.Path))
		raw, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dbPath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		loaded2, fail2 := loadCognitionCtx(root)
		if fail2 != nil {
			t.Fatal(fail2)
		}
		// Submit a strict subset (or empty with explicit Database batch ID) so
		// dbcognition.ValidateSubmission returns *dbcognition.SubmissionError
		// carrying the old DatabaseVolumeSHA256 while loaded2 has the new SHA256.
		dbItems := []normalizedAtomicItem{}
		if len(dbPlan.Candidates) > 1 {
			cand := dbPlan.Candidates[0]
			dbItems = append(dbItems, normalizedAtomicItem{
				objectRef:              cand.ObjectRef,
				newEntry:               cand.ObjectRef + "[DB5T]: F:Table | R:- | A:- | S:-",
				candidateID:            cand.CandidateID,
				batchID:                dbPlan.BatchID,
				originalCandidateIndex: 1,
			})
		}
		_, planFail := planCognitionVolumeUpdates(root, loaded2, dbItems, time.Now(), false, explicitVolumeBatchIDs{Database: dbPlan.BatchID})
		if planFail == nil || planFail.ConflictKind != writeConflictPlanStale || !strings.Contains(planFail.Msg, "database_candidate_volume_stale") {
			t.Fatalf("A23: expected writeConflictPlanStale for database_candidate_volume_stale, got %#v", planFail)
		}
	})

	t.Run("A24_plan_stage_code_volume_preimage_stale_classified", func(t *testing.T) {
		root := buildLargeCodeCandidateRepo(t, 1)
		session := connectMCPClient(t, root)
		maintain := maintainVolumeBatch(t, session)
		planWire := wireCodePlan(maintain)
		cand := planWire.Candidates[0]
		loaded, fail := loadCognitionCtx(root)
		if fail != nil {
			t.Fatal(fail)
		}
		// Write a v4 recovery receipt whose PostSHA256 matches the current aoci.code.txt
		// (so allowPostimage=true passes ValidateSubmission), while its PreSHA256 differs
		// from codeReceipt.CodeVolumeSHA256, reaching line 524-526 directly.
		codeAsset := loaded.set.Volumes[cognition.ScopeCode]
		item := normalizedAtomicItem{
			rel: cand.Path, newEntry: filepath.Base(cand.Path) + "[CD5T]: F:A24 test | R:- | A:- | S:-",
			sourceSHA256: cand.SourceSHA256, candidateID: cand.CandidateID, batchID: planWire.BatchID, originalCandidateIndex: 1,
		}
		batchKey, err := normalizeAndBatchKey([]normalizedAtomicItem{item})
		if err != nil {
			t.Fatal(err)
		}
		// Compute projected postimage so bindVolumeRecovery accepts it, and put aoci.code.txt at postimage.
		projectedPlan, planErr := planCognitionVolumeUpdates(root, loaded, []normalizedAtomicItem{item}, time.Now(), true, explicitVolumeBatchIDs{Code: planWire.BatchID})
		if planErr != nil {
			t.Fatalf("dry-run projection failed: %#v", planErr)
		}
		target := projectedPlan.volumePlan.targets[0]
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(target.Path)), target.PostRaw, 0o644); err != nil {
			t.Fatal(err)
		}
		fakePre := append(append([]byte{}, codeAsset.Raw...), '\n')
		fakePreSHA := governanceBytesSHA256(fakePre)
		rec := atomicBatchRecovery{
			Version:          4,
			BatchKey:         batchKey,
			CodeBatchID:      planWire.BatchID,
			BaselinePreState: "absent",
			PreIndexSHA256:   fakePreSHA,
			PostIndexSHA256:  target.PostSHA,
			Assets: []atomicBatchRecoveryAsset{{
				VolumeID:   cognition.ScopeCode,
				Path:       target.Path,
				PreSHA256:  fakePreSHA, // differs from codeReceipt.CodeVolumeSHA256
				PostSHA256: target.PostSHA,
				Preimage:   fakePre,
			}},
			Guards: []atomicBatchRecoveryGuard{
				{VolumeID: "meta", Path: loaded.set.Meta.Descriptor.Path, SHA256: loaded.set.Meta.SHA256},
				{VolumeID: "root", Path: loaded.set.Root.Descriptor.Path, SHA256: loaded.set.Root.SHA256},
			},
		}
		if err := saveAtomicBatchRecovery(root, rec); err != nil {
			t.Fatal(err)
		}
		loaded2, fail2 := loadCognitionCtx(root)
		if fail2 != nil {
			t.Fatal(fail2)
		}
		_, staleFail := planCognitionVolumeUpdates(root, loaded2, []normalizedAtomicItem{item}, time.Now(), false, explicitVolumeBatchIDs{Code: planWire.BatchID})
		if staleFail == nil || staleFail.ConflictKind != writeConflictPlanStale || staleFail.Msg != "code_candidate_volume_preimage_stale" {
			t.Fatalf("A24: expected writeConflictPlanStale at plan-stage preimage check, got %#v", staleFail)
		}
		_ = codeAsset
	})

	t.Run("A25_optimization_stale_classified_as_plan_stale", func(t *testing.T) {
		root := buildCognitionOptimizationRepo(t, 2)
		session := connectMCPClient(t, root)
		first := callCognitionOptimizationMaintain(t, session, nil)
		if len(first.Candidates) < 2 {
			t.Fatalf("expected >=2 optimization candidates, got %d", len(first.Candidates))
		}
		updateArgs := optimizationUpdateArguments(first, nil)
		// Submit an incomplete subset of the optimization batch after the target
		// source changed so prepareCognitionOptimizationUpdate returns
		// codebatch.ErrPlanStale at tools_write_api.go:786 directly.
		entries := updateArgs["entries"].([]map[string]any)
		updateArgs["entries"] = entries[:1]
		targetPath := filepath.Join(root, filepath.FromSlash(first.Candidates[0].Path))
		if err := os.WriteFile(targetPath, []byte("package pkg\n// opt drift\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := applyVolumeBatch(t, session, updateArgs)
		if res.Status != autoStatusStopped || !strings.Contains(res.NextAction, "aoci_maintain") {
			t.Fatalf("A25: stale optimization batch must stop with aoci_maintain guidance, got %#v", res)
		}
	})

	t.Run("A28_remove_lock_timeout_branch_uses_lockTimeoutFail", func(t *testing.T) {
		root := buildSingleCodeWriteRepo(t, false)
		plantStaleDirectoryLock(t, root)
		fail := commitVolumeRemove(root, ledger.SourceAgent, &removePlan{})
		if fail == nil || fail.Code != errWriteConflict || fail.ConflictKind != writeConflictLockTimeoutStaleDir {
			t.Fatalf("A28: commitVolumeRemove lock timeout must return lockTimeoutFail, got %#v", fail)
		}
	})

	t.Run("A29_reconcile_lock_timeout_branch_uses_lockTimeoutFail", func(t *testing.T) {
		root := buildSingleCodeWriteRepo(t, false)
		plantStaleDirectoryLock(t, root)
		_, _, fail := reconcileCognitionVolumeBatch(root, ledger.SourceAgent, &atomicBatchPlan{}, false)
		if fail == nil || fail.Code != errWriteConflict || fail.ConflictKind != writeConflictLockTimeoutStaleDir {
			t.Fatalf("A29: reconcileCognitionVolumeBatch lock timeout must return lockTimeoutFail, got %#v", fail)
		}
	})
}

func normalizeAndBatchKey(items []normalizedAtomicItem) (string, error) {
	raw := make([]AtomicUpdateItem, 0, len(items))
	for _, it := range items {
		raw = append(raw, AtomicUpdateItem{
			Path: it.rel, ObjectRef: it.objectRef, NewEntry: it.newEntry,
			SourceSHA256: it.sourceSHA256, CandidateID: it.candidateID, BatchID: it.batchID, Remove: it.remove,
		})
	}
	norm, err := normalizeAtomicRecoveryItems(raw)
	if err != nil {
		return "", err
	}
	return atomicBatchKey(norm), nil
}

// Kills N21: validateVolumePlanPrewrite source drift immediately before write
// must classify as writeConflictPlanStale so applyStoppedConflictGuidance points
// to no-argument aoci_maintain rather than generic conservative stop.
func TestPrewriteSourceChangeClassifiesAsPlanStale(t *testing.T) {
	root := buildLargeCodeCandidateRepo(t, 1)
	plan := &cognitionVolumeBatchPlan{
		sourceFingerprints: map[string]baseline.Fingerprint{
			"pkg/f001.go": {SHA256: strings.Repeat("0", 64)},
		},
	}
	fail := validateVolumePlanPrewrite(root, plan)
	if fail == nil || fail.Code != errWriteConflict || fail.ConflictKind != writeConflictPlanStale {
		t.Fatalf("N21: prewrite source conflict must carry writeConflictPlanStale, got %#v", fail)
	}
	findings := []cognition.RepairFinding{genericMachineFinding(fail.Code, fail.Msg)}
	next := applyStoppedConflictGuidance(fail, findings, "default")
	if !strings.Contains(next, "aoci_maintain") || !strings.Contains(findings[0].SafeRepairAction, "aoci_maintain") {
		t.Fatalf("N21: prewrite source conflict must guide aoci_maintain, got next=%q action=%q", next, findings[0].SafeRepairAction)
	}
}

// Must-Fix 2: Verify real aoci_maintain lock timeout returns MCP tool error
// (isError=true, "[write_conflict] ... Next step: ..."), NOT JSON status=stopped,
// and verify every stale-conflict token named in spec/public/aoci-cognition-volumes-v1.txt
// actually appears in the corresponding real code/output.
func TestMaintainLockTimeoutReturnsMCPToolErrorAndSpecTokensMatchReality(t *testing.T) {
	// 1. Real aoci_maintain under held lock returns isError=true tool error (130 files triggers multi-batch parallel plan lock).
	root := buildManyFileVolumesRepo(t, 130)
	plantStaleDirectoryLock(t, root)

	session := connectMCPClient(t, root)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "aoci_maintain",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool transport error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("Must-Fix 2: aoci_maintain lock timeout must return isError=true tool error, got IsError=false content=%+v", res.Content)
	}
	var text strings.Builder
	for _, block := range res.Content {
		if tb, ok := block.(*mcp.TextContent); ok {
			text.WriteString(tb.Text)
		}
	}
	body := text.String()
	if !strings.Contains(body, "[write_conflict]") || (!strings.Contains(body, "Next step:") && !strings.Contains(body, "建议:")) {
		t.Fatalf("Must-Fix 2: aoci_maintain lock timeout tool error must carry [write_conflict] and Next step:, got:\n%s", body)
	}
	if strings.Contains(body, `"status":"stopped"`) {
		t.Fatalf("Must-Fix 2: aoci_maintain lock timeout is a tool error, not a JSON stopped envelope:\n%s", body)
	}

	// 2. Verify every machine token listed in spec/public/aoci-cognition-volumes-v1.txt
	// for stale concurrency conflicts and restore blockers is emitted by real code.
	for _, tc := range []struct {
		token string
		got   string
	}{
		{"code_candidate_plan_stale", codebatch.ErrPlanStale.Error()},
		{"code_candidate_volume_preimage_stale", codebatch.ErrVolumePreimageStale.Error()},
		{"restore_formal_assets_from_one_commit", machinecontract.MaintainActionRestoreFormalAssets},
	} {
		if tc.got != tc.token {
			t.Fatalf("spec token %q drifted from code constant %q", tc.token, tc.got)
		}
	}
	// Verify database/code stale receipt & volume tokens appear in production commit/receipt code.
	for _, pair := range [][2]string{
		{"tools_write_volume_commit.go", "code_candidate_receipt_stale"},
		{"tools_write_volume_commit.go", "database_candidate_volume_stale"},
		{"tools_write_volume_commit.go", "database_candidate_volume_preimage_stale"},
		{"tools_write_volume_commit.go", "database_candidate_receipt_stale"},
		{"../dbcognition/receipt.go", "database_candidate_evidence_stale"},
	} {
		raw, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatalf("read %s: %v", pair[0], err)
		}
		if !strings.Contains(string(raw), `"`+pair[1]+`"`) {
			t.Fatalf("spec token %q not found in %s", pair[1], pair[0])
		}
	}
}

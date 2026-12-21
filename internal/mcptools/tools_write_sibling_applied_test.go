package mcptools

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/ledger"
)

func codeBatchArgumentsWithSummary(plan *codebatch.Plan, summary string) map[string]any {
	entries := make([]map[string]any, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		entries = append(entries, map[string]any{
			"path":          candidate.Path,
			"source_sha256": candidate.SourceSHA256,
			"candidate_id":  candidate.CandidateID,
			"new_entry": filepath.Base(candidate.Path) +
				"[CD5S]: F:" + summary + " | R:- | A:- | S:Keep the fixture deterministic",
		})
	}
	return map[string]any{"code_batch_id": plan.BatchID, "entries": entries}
}

func activeEntriesRecoveryFiles(t *testing.T, root string) []string {
	t.Helper()
	dir := filepath.Dir(atomicBatchRecoveryPath(root, "probe"))
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var active []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "entries-") && strings.HasSuffix(e.Name(), ".json") {
			active = append(active, e.Name())
		}
	}
	return active
}

// TestParallelSiblingSameBatchDifferentTextRejectedZeroWrite verifies that when
// two sessions concurrently submit the SAME parallel sibling batch ID with
// different Entry text, the first committer wins and the second is rejected
// with zero formal writes, leaving Code Volume, Baseline, and recovery intents
// untouched.
func TestParallelSiblingSameBatchDifferentTextRejectedZeroWrite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		midCommit bool
	}{
		{name: "pre_lock_overlap", midCommit: false},
		{name: "mid_commit_overlap", midCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, sibA, _ := buildCreateOnlyParallelSiblingFixture(t, false)
			sessionA := connectMCPClient(t, root)
			sessionB := connectMCPClient(t, root)

			argsA := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "implement session alpha behavior")
			argsB := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "implement session beta behavior")

			aPaused := make(chan struct{})
			releaseA := make(chan struct{})
			var hookMu sync.Mutex
			pausedOnce := false
			var codeBeforeB, baselineBeforeB []byte
			if tc.midCommit {
				origSave := saveAtomicBaseline
				saveAtomicBaseline = func(dir string, state *baseline.Baseline) error {
					if dir == root {
						hookMu.Lock()
						shouldPause := !pausedOnce
						if shouldPause {
							pausedOnce = true
						}
						hookMu.Unlock()
						if shouldPause {
							close(aPaused)
							select {
							case <-releaseA:
							case <-time.After(15 * time.Second):
							}
						}
					}
					return origSave(dir, state)
				}
				t.Cleanup(func() { saveAtomicBaseline = origSave })
			} else {
				origBefore := beforeVolumeBatchCommitLocked
				beforeVolumeBatchCommitLocked = func(dir string) {
					if dir != root {
						return
					}
					hookMu.Lock()
					shouldPause := !pausedOnce
					if shouldPause {
						pausedOnce = true
					}
					hookMu.Unlock()
					if shouldPause {
						close(aPaused)
						select {
						case <-releaseA:
						case <-time.After(15 * time.Second):
						}
						return
					}
					// Session B just acquired the lock after session A finished:
					// capture exact bytes of aoci.code.txt and .aoci/baseline.json.
					cBytes, _ := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
					bBytes, _ := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
					hookMu.Lock()
					codeBeforeB = cBytes
					baselineBeforeB = bBytes
					hookMu.Unlock()
				}
				t.Cleanup(func() { beforeVolumeBatchCommitLocked = origBefore })
			}

			aDone := make(chan autoResult, 1)
			go func() {
				aDone <- applyVolumeBatch(t, sessionA, argsA)
			}()

			select {
			case <-aPaused:
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for session A to hold lock")
			}

			bDone := make(chan autoResult, 1)
			go func() {
				bDone <- applyVolumeBatch(t, sessionB, argsB)
			}()

			// Wait briefly so session B passes pre-lock planning and queues on .aoci/lock.
			select {
			case earlyB := <-bDone:
				close(releaseA)
				<-aDone
				t.Fatalf("session B returned before session A released lock: %+v", earlyB)
			case <-time.After(250 * time.Millisecond):
				close(releaseA)
			}

			resA := <-aDone
			resB := <-bDone

			if resA.Status != autoStatusApplied || resA.Applied != len(sibA.Candidates) {
				t.Fatalf("session A must apply cleanly: %+v", resA)
			}
			if resB.Status != autoStatusStopped || resB.Applied != 0 || resB.FormalWritesStarted {
				t.Fatalf("session B must stop with zero formal writes, got status=%s applied=%d formal_writes_started=%v findings=%+v next_action=%q",
					resB.Status, resB.Applied, resB.FormalWritesStarted, resB.Findings, resB.NextAction)
			}
			foundAlreadyApplied := false
			for _, f := range resB.Findings {
				if strings.Contains(f.Message, "code_candidate_batch_already_applied") {
					foundAlreadyApplied = true
				}
			}
			if !foundAlreadyApplied {
				t.Fatalf("expected code_candidate_batch_already_applied finding, got %+v", resB.Findings)
			}
			if want := writeMessage("entry.batch.next_action.concurrent_plan_stale"); resB.NextAction != want {
				t.Fatalf("expected replan next_action %q, got %q", want, resB.NextAction)
			}

			codeAfter := volumeFileText(t, root, "aoci.code.txt")
			if !strings.Contains(codeAfter, "implement session alpha behavior") {
				t.Fatalf("expected session A text to remain in aoci.code.txt:\n%s", codeAfter)
			}
			if strings.Contains(codeAfter, "implement session beta behavior") {
				t.Fatalf("session B text must NOT overwrite session A in aoci.code.txt:\n%s", codeAfter)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
				t.Fatalf("expected no lingering recovery intent, got %v", active)
			}

			if len(codeBeforeB) > 0 {
				gotCode, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(gotCode, codeBeforeB) {
					t.Fatalf("aoci.code.txt changed after session A finished")
				}
				gotBaseline, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(gotBaseline, baselineBeforeB) {
					t.Fatalf(".aoci/baseline.json changed after session A finished")
				}
			}
		})
	}
}

// TestParallelSiblingSameBatchIdenticalTextConcurrentIdempotent verifies that
// two concurrent sessions submitting the exact same parallel sibling batch ID
// and identical Entry text succeed idempotently: the second performs zero
// formal writes, leaves Code Volume and Baseline unchanged, and leaves no
// recovery intent behind.
func TestParallelSiblingSameBatchIdenticalTextConcurrentIdempotent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		midCommit bool
	}{
		{name: "pre_lock_overlap", midCommit: false},
		{name: "mid_commit_overlap", midCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, sibA, _ := buildCreateOnlyParallelSiblingFixture(t, false)
			sessionA := connectMCPClient(t, root)
			sessionB := connectMCPClient(t, root)

			args := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "implement shared identical behavior")

			aPaused := make(chan struct{})
			releaseA := make(chan struct{})
			var hookMu sync.Mutex
			pausedOnce := false
			var codeBeforeB, baselineBeforeB []byte
			if tc.midCommit {
				origSave := saveAtomicBaseline
				saveAtomicBaseline = func(dir string, state *baseline.Baseline) error {
					if dir == root {
						hookMu.Lock()
						shouldPause := !pausedOnce
						if shouldPause {
							pausedOnce = true
						}
						hookMu.Unlock()
						if shouldPause {
							close(aPaused)
							select {
							case <-releaseA:
							case <-time.After(15 * time.Second):
							}
						}
					}
					return origSave(dir, state)
				}
				t.Cleanup(func() { saveAtomicBaseline = origSave })
			} else {
				origBefore := beforeVolumeBatchCommitLocked
				beforeVolumeBatchCommitLocked = func(dir string) {
					if dir != root {
						return
					}
					hookMu.Lock()
					shouldPause := !pausedOnce
					if shouldPause {
						pausedOnce = true
					}
					hookMu.Unlock()
					if shouldPause {
						close(aPaused)
						select {
						case <-releaseA:
						case <-time.After(15 * time.Second):
						}
						return
					}
					// Session B just acquired the lock after session A finished:
					// capture exact bytes of aoci.code.txt and .aoci/baseline.json.
					cBytes, _ := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
					bBytes, _ := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
					hookMu.Lock()
					codeBeforeB = cBytes
					baselineBeforeB = bBytes
					hookMu.Unlock()
				}
				t.Cleanup(func() { beforeVolumeBatchCommitLocked = origBefore })
			}

			aDone := make(chan autoResult, 1)
			go func() {
				aDone <- applyVolumeBatch(t, sessionA, args)
			}()

			select {
			case <-aPaused:
			case <-time.After(10 * time.Second):
				t.Fatal("timed out waiting for session A to hold lock")
			}

			bDone := make(chan autoResult, 1)
			go func() {
				bDone <- applyVolumeBatch(t, sessionB, args)
			}()

			select {
			case earlyB := <-bDone:
				close(releaseA)
				<-aDone
				t.Fatalf("session B returned before session A released lock: %+v", earlyB)
			case <-time.After(250 * time.Millisecond):
				close(releaseA)
			}

			resA := <-aDone
			resB := <-bDone

			if resA.Status != autoStatusApplied || resA.Applied != len(sibA.Candidates) {
				t.Fatalf("session A must apply cleanly: %+v", resA)
			}
			if resB.Status != autoStatusApplied || resB.Applied != 0 || resB.FormalWritesStarted || resB.Metrics.DuplicateApplies != 1 {
				t.Fatalf("session B exact concurrent duplicate must be idempotent zero-write, got status=%s applied=%d formal=%v dup=%d findings=%+v",
					resB.Status, resB.Applied, resB.FormalWritesStarted, resB.Metrics.DuplicateApplies, resB.Findings)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
				t.Fatalf("expected no lingering recovery intent, got %v", active)
			}
			codeAfter := volumeFileText(t, root, "aoci.code.txt")
			if !strings.Contains(codeAfter, "implement shared identical behavior") {
				t.Fatalf("expected shared text in aoci.code.txt:\n%s", codeAfter)
			}
			if len(codeBeforeB) > 0 {
				if !bytes.Equal([]byte(codeAfter), codeBeforeB) {
					t.Fatalf("aoci.code.txt changed on identical duplicate")
				}
				gotBaseline, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(gotBaseline, baselineBeforeB) {
					t.Fatalf(".aoci/baseline.json changed on identical duplicate")
				}
			}
		})
	}
}

// TestParallelSiblingCrashRecoveryIntentStillCompletes verifies that an active
// Recovery Intent for a parallel sibling batch still completes and archives
// cleanly both when the crash occurred before applied-<batch>.json and when it
// occurred after applied-<batch>.json was persisted.
func TestParallelSiblingCrashRecoveryIntentStillCompletes(t *testing.T) {
	for _, tc := range []struct {
		name             string
		failAtLedgerStep bool
	}{
		{name: "crash_after_volume_before_baseline_and_applied", failAtLedgerStep: false},
		{name: "crash_after_applied_before_archive", failAtLedgerStep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, sibA, sibB := buildCreateOnlyParallelSiblingFixture(t, false)
			session := connectMCPClient(t, root)
			args := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "implement crash recovery behavior")
			argsB := codeBatchArgumentsWithSummary(wireCodePlan(sibB), "implement second sibling behavior")

			if !tc.failAtLedgerStep {
				origSave := saveAtomicBaseline
				failedOnce := false
				saveAtomicBaseline = func(dir string, state *baseline.Baseline) error {
					if dir == root && !failedOnce {
						failedOnce = true
						return errors.New("injected baseline failure")
					}
					return origSave(dir, state)
				}
				t.Cleanup(func() { saveAtomicBaseline = origSave })
			} else {
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.LedgerEnabled = true
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				origLedger := ensureVolumeLedger
				failedOnce := false
				ensureVolumeLedger = func(dir string, enabled bool, event ledger.Event) error {
					if dir == root && !failedOnce {
						failedOnce = true
						return errors.New("injected ledger failure after applied receipt")
					}
					return origLedger(dir, enabled, event)
				}
				t.Cleanup(func() { ensureVolumeLedger = origLedger })
			}

			first := applyVolumeBatch(t, session, args)
			if first.Status != autoStatusStopped || !first.FormalWritesStarted {
				t.Fatalf("expected stopped with formal_writes_started=true on injected crash: %+v", first)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 1 {
				t.Fatalf("expected 1 active recovery intent, got %v", active)
			}
			if tc.failAtLedgerStep {
				appliedFile := filepath.Join(root, ".aoci", "drafts", "code-cognition", "applied-"+sibA.CodePlan.BatchID+".json")
				if _, err := os.Stat(appliedFile); err != nil {
					t.Fatalf("expected applied-%s.json to exist before ledger crash: %v", sibA.CodePlan.BatchID, err)
				}
			}

			// Exact retry must complete recovery and archive the intent.
			recovered := applyVolumeBatch(t, session, args)
			if recovered.Status != autoStatusApplied {
				t.Fatalf("expected recovery retry to succeed, got: %+v", recovered)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
				t.Fatalf("expected recovery intent to be archived, got %v", active)
			}
			if !strings.Contains(volumeFileText(t, root, "aoci.code.txt"), "implement crash recovery behavior") {
				t.Fatalf("expected recovered text in aoci.code.txt")
			}
			// Recovery MUST leave the applied sibling receipt on disk so the
			// remaining sibling issued under the same logical plan can still apply.
			appliedFile := filepath.Join(root, ".aoci", "drafts", "code-cognition", "applied-"+sibA.CodePlan.BatchID+".json")
			if _, err := os.Stat(appliedFile); err != nil {
				t.Fatalf("recovery retry reported applied but applied-%s.json is missing: %v", sibA.CodePlan.BatchID, err)
			}
			resB := applyVolumeBatch(t, session, argsB)
			if resB.Status != autoStatusApplied || resB.Applied != len(sibB.Candidates) {
				t.Fatalf("originally issued sibling B must still apply after sibling A recovery, got: %+v", resB)
			}
			// Drain any remaining files to confirm the repository reaches alignment cleanly.
			aligned := resB.Aligned
			for i := 0; !aligned && i < 10; i++ {
				m := maintainVolumeBatch(t, session)
				if m.Aligned {
					aligned = true
					break
				}
				next := applyVolumeBatch(t, session, codeBatchArgumentsWithSummary(wireCodePlan(m), "implement remaining behavior"))
				if next.Status != autoStatusApplied {
					t.Fatalf("remaining batch apply after recovery failed: %+v", next)
				}
				aligned = next.Aligned
			}
			if !aligned {
				t.Fatalf("repository did not reach alignment after sibling A recovery and sibling B apply")
			}
		})
	}
}

// TestParallelSiblingFreshProcessRecoveryContinuesLogicalPlan exercises full
// recovery across a fresh MCP server/session after an injected Baseline save
// failure on:
//  1. the first create sibling (then submitting the originally issued second
//     sibling to reach alignment),
//  2. an update sibling (verifying reconstructed AppliedOperation carries
//     Change="update" with the preimage OldEntry and passes ReplayProves),
//  3. a second sibling applied on top of an already-applied first sibling
//     (proving multi-step replay chain Order=2), and
//  4. an unverifiable chain where the plan preimage no longer proves the
//     recovery preimage (verifying no bogus applied receipt is fabricated).
func TestParallelSiblingFreshProcessRecoveryContinuesLogicalPlan(t *testing.T) {
	injectSingleBaselineFailure := func(t *testing.T, root string) {
		t.Helper()
		origSave := saveAtomicBaseline
		failedOnce := false
		saveAtomicBaseline = func(dir string, state *baseline.Baseline) error {
			if dir == root && !failedOnce {
				failedOnce = true
				return errors.New("injected baseline save failure")
			}
			return origSave(dir, state)
		}
		t.Cleanup(func() { saveAtomicBaseline = origSave })
	}

	assertReplayProvesCurrent := func(t *testing.T, root string) {
		t.Helper()
		parallel, err := codebatch.LoadParallelPlan(root)
		if err != nil || parallel == nil {
			t.Fatalf("LoadParallelPlan failed: plan=%+v err=%v", parallel, err)
		}
		current, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(parallel.CodeVolumePath)))
		if err != nil {
			t.Fatal(err)
		}
		proven, err := codebatch.ReplayProves(root, root, parallel, codebatch.BytesSHA256(current))
		if err != nil || !proven {
			t.Fatalf("ReplayProves must prove current aoci.code.txt after recovery: proven=%v err=%v", proven, err)
		}
	}

	t.Run("fresh_session_baseline_crash_recovery_allows_second_sibling", func(t *testing.T) {
		root, sibA, sibB := buildCreateOnlyParallelSiblingFixture(t, false)
		argsA := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "first sibling recovered summary")
		argsB := codeBatchArgumentsWithSummary(wireCodePlan(sibB), "second sibling after recovery summary")

		// Session 1: crash only at Baseline save after Code Volume is published.
		session1 := connectMCPClient(t, root)
		injectSingleBaselineFailure(t, root)
		crashed := applyVolumeBatch(t, session1, argsA)
		if crashed.Status != autoStatusStopped || !crashed.FormalWritesStarted {
			t.Fatalf("expected stopped with formal_writes_started=true on baseline failure: %+v", crashed)
		}
		if active := activeEntriesRecoveryFiles(t, root); len(active) != 1 {
			t.Fatalf("expected 1 active intent after crash, got %v", active)
		}
		appliedPathA := filepath.Join(root, ".aoci", "drafts", "code-cognition", "applied-"+sibA.CodePlan.BatchID+".json")
		if _, err := os.Stat(appliedPathA); !os.IsNotExist(err) {
			t.Fatalf("applied-%s.json must not exist before recovery retry, stat err=%v", sibA.CodePlan.BatchID, err)
		}

		// Fresh MCP server/session retries original batch A.
		session2 := connectMCPClient(t, root)
		recovered := applyVolumeBatch(t, session2, argsA)
		if recovered.Status != autoStatusApplied {
			t.Fatalf("fresh session recovery retry must apply, got: %+v", recovered)
		}
		if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
			t.Fatalf("expected intent archived after recovery, got %v", active)
		}
		if _, err := os.Stat(appliedPathA); err != nil {
			t.Fatalf("expected applied-%s.json written during recovery: %v", sibA.CodePlan.BatchID, err)
		}
		assertReplayProvesCurrent(t, root)

		// Originally issued sibling B must apply cleanly on the same logical plan.
		resB := applyVolumeBatch(t, session2, argsB)
		if resB.Status != autoStatusApplied || resB.Applied != len(sibB.Candidates) {
			t.Fatalf("originally issued sibling B must apply cleanly after recovery, got: %+v", resB)
		}
		assertReplayProvesCurrent(t, root)

		aligned := resB.Aligned
		for i := 0; !aligned && i < 10; i++ {
			m := maintainVolumeBatch(t, session2)
			if m.Aligned {
				aligned = true
				break
			}
			next := applyVolumeBatch(t, session2, codeBatchArgumentsWithSummary(wireCodePlan(m), "remaining sibling summary"))
			if next.Status != autoStatusApplied {
				t.Fatalf("remaining batch apply failed: %+v", next)
			}
			aligned = next.Aligned
		}
		if !aligned {
			t.Fatalf("repository did not reach alignment after recovery + second sibling")
		}
	})

	t.Run("update_sibling_recovery_reconstructs_preimage_old_entry", func(t *testing.T) {
		root, sibA, sibB := buildCreateOnlyParallelSiblingFixture(t, false)
		setup := connectMCPClient(t, root)
		if res := applyVolumeBatch(t, setup, codeBatchArgumentsWithSummary(wireCodePlan(sibA), "initial entry summary")); res.Status != autoStatusApplied {
			t.Fatalf("setup A failed: %+v", res)
		}
		if res := applyVolumeBatch(t, setup, codeBatchArgumentsWithSummary(wireCodePlan(sibB), "initial entry summary")); res.Status != autoStatusApplied {
			t.Fatalf("setup B failed: %+v", res)
		}
		for range 10 {
			m := maintainVolumeBatch(t, setup)
			if m.Aligned {
				break
			}
			if res := applyVolumeBatch(t, setup, codeBatchArgumentsWithSummary(wireCodePlan(m), "initial entry summary")); res.Status != autoStatusApplied {
				t.Fatalf("setup remaining failed: %+v", res)
			}
		}
		for i := 1; i <= 8; i++ {
			writeVolumeTestFile(t, root, filepath.ToSlash(filepath.Join("pkg", "f00"+string(rune('0'+i))+".go")),
				"package pkg\n// updated for recovery test\nfunc F00"+string(rune('0'+i))+"() int { return "+string(rune('0'+i))+" }\n")
		}
		updA := maintainVolumeBatch(t, setup)
		if updA.CodePlan == nil || updA.CodePlan.LogicalPlan == "" || len(updA.CodePlan.Siblings) == 0 {
			t.Fatalf("expected parallel update plan with siblings: %#v", updA.CodePlan)
		}
		rawUpdB := callVolumeTool(t, setup, "aoci_maintain", map[string]any{"batch_id": updA.CodePlan.Siblings[0].BatchID})
		var updB volumeMaintainResult
		if err := json.Unmarshal([]byte(rawUpdB), &updB); err != nil {
			t.Fatalf("decode sibling B update maintain: %v\n%s", err, rawUpdB)
		}
		argsUpdA := codeBatchArgumentsWithSummary(wireCodePlan(updA), "updated sibling A after crash")
		argsUpdB := codeBatchArgumentsWithSummary(wireCodePlan(updB), "updated sibling B after crash")

		injectSingleBaselineFailure(t, root)
		crashed := applyVolumeBatch(t, setup, argsUpdA)
		if crashed.Status != autoStatusStopped || !crashed.FormalWritesStarted {
			t.Fatalf("expected baseline crash on update sibling A: %+v", crashed)
		}

		fresh := connectMCPClient(t, root)
		recovered := applyVolumeBatch(t, fresh, argsUpdA)
		if recovered.Status != autoStatusApplied {
			t.Fatalf("update sibling recovery failed: %+v", recovered)
		}
		parallel, err := codebatch.LoadParallelPlan(root)
		if err != nil || parallel == nil {
			t.Fatalf("LoadParallelPlan failed: %v", err)
		}
		applied, err := codebatch.LoadApplied(root, parallel)
		if err != nil || len(applied) != 1 || applied[0].BatchID != updA.CodePlan.BatchID {
			t.Fatalf("expected 1 applied update receipt for %s, got %+v err=%v", updA.CodePlan.BatchID, applied, err)
		}
		for _, op := range applied[0].Operations {
			if op.Change != "update" || !strings.Contains(op.OldEntry, "initial entry summary") || !strings.Contains(op.NewEntry, "updated sibling A after crash") {
				t.Fatalf("reconstructed update operation must preserve preimage OldEntry and postimage NewEntry: %+v", op)
			}
		}
		assertReplayProvesCurrent(t, root)

		resB := applyVolumeBatch(t, fresh, argsUpdB)
		if resB.Status != autoStatusApplied || resB.Applied != len(updB.Candidates) {
			t.Fatalf("second update sibling must apply cleanly after recovery: %+v", resB)
		}
		assertReplayProvesCurrent(t, root)
	})

	t.Run("second_sibling_recovery_on_top_of_first_applied_sibling", func(t *testing.T) {
		root, sibA, sibB := buildCreateOnlyParallelSiblingFixture(t, false)
		session1 := connectMCPClient(t, root)
		argsA := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "first applied sibling")
		argsB := codeBatchArgumentsWithSummary(wireCodePlan(sibB), "second recovered sibling")

		if resA := applyVolumeBatch(t, session1, argsA); resA.Status != autoStatusApplied {
			t.Fatalf("first sibling apply failed: %+v", resA)
		}
		injectSingleBaselineFailure(t, root)
		crashedB := applyVolumeBatch(t, session1, argsB)
		if crashedB.Status != autoStatusStopped || !crashedB.FormalWritesStarted {
			t.Fatalf("expected baseline crash on second sibling: %+v", crashedB)
		}

		session2 := connectMCPClient(t, root)
		recoveredB := applyVolumeBatch(t, session2, argsB)
		if recoveredB.Status != autoStatusApplied {
			t.Fatalf("second sibling recovery failed: %+v", recoveredB)
		}
		parallel, err := codebatch.LoadParallelPlan(root)
		if err != nil || parallel == nil {
			t.Fatalf("LoadParallelPlan failed: %v", err)
		}
		applied, err := codebatch.LoadApplied(root, parallel)
		if err != nil || len(applied) != 2 || applied[1].BatchID != sibB.CodePlan.BatchID || applied[1].Order != 2 {
			t.Fatalf("expected second applied receipt at Order=2 for %s, got %+v err=%v", sibB.CodePlan.BatchID, applied, err)
		}
		assertReplayProvesCurrent(t, root)
	})

	t.Run("unverifiable_chain_writes_no_bogus_applied_receipt", func(t *testing.T) {
		root, sibA, _ := buildCreateOnlyParallelSiblingFixture(t, false)
		session1 := connectMCPClient(t, root)
		argsA := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "unverifiable recovery summary")

		injectSingleBaselineFailure(t, root)
		crashed := applyVolumeBatch(t, session1, argsA)
		if crashed.Status != autoStatusStopped || !crashed.FormalWritesStarted {
			t.Fatalf("expected baseline crash: %+v", crashed)
		}
		// Remove the logical plan preimage so recovery cannot cryptographically
		// prove the chain; recovery must still finish without fabricating an
		// unverified applied-<batch>.json.
		parallel, err := codebatch.LoadParallelPlan(root)
		if err != nil || parallel == nil {
			t.Fatalf("LoadParallelPlan failed: %v", err)
		}
		preimageFile := filepath.Join(root, ".aoci", "drafts", "code-cognition", "preimage-"+parallel.LogicalPlan+".bin")
		if err := os.Remove(preimageFile); err != nil {
			t.Fatalf("remove parallel preimage %s: %v", preimageFile, err)
		}

		session2 := connectMCPClient(t, root)
		recovered := applyVolumeBatch(t, session2, argsA)
		if recovered.Status != autoStatusApplied {
			t.Fatalf("recovery should still finish without deadlocking when plan preimage is absent: %+v", recovered)
		}
		if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
			t.Fatalf("expected intent archived, got %v", active)
		}
		appliedPathA := filepath.Join(root, ".aoci", "drafts", "code-cognition", "applied-"+sibA.CodePlan.BatchID+".json")
		if _, err := os.Stat(appliedPathA); !os.IsNotExist(err) {
			t.Fatalf("unverifiable recovery must NOT fabricate applied-%s.json, stat err=%v", sibA.CodePlan.BatchID, err)
		}
	})

	t.Run("mixed_update_and_orphan_removal_recovery_reconstructs_delete_and_update", func(t *testing.T) {
		root, sibA, sibB := buildCreateOnlyParallelSiblingFixture(t, false)
		setup := connectMCPClient(t, root)
		if res := applyVolumeBatch(t, setup, codeBatchArgumentsWithSummary(wireCodePlan(sibA), "initial summary")); res.Status != autoStatusApplied {
			t.Fatalf("setup A failed: %+v", res)
		}
		if res := applyVolumeBatch(t, setup, codeBatchArgumentsWithSummary(wireCodePlan(sibB), "initial summary")); res.Status != autoStatusApplied {
			t.Fatalf("setup B failed: %+v", res)
		}
		for range 10 {
			m := maintainVolumeBatch(t, setup)
			if m.Aligned {
				break
			}
			if res := applyVolumeBatch(t, setup, codeBatchArgumentsWithSummary(wireCodePlan(m), "initial summary")); res.Status != autoStatusApplied {
				t.Fatalf("setup drain failed: %+v", res)
			}
		}
		orphanRel := "pkg/f008.go"
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(orphanRel))); err != nil {
			t.Fatalf("remove orphan source: %v", err)
		}
		for i := 1; i <= 7; i++ {
			writeVolumeTestFile(t, root, filepath.ToSlash(filepath.Join("pkg", "f00"+string(rune('0'+i))+".go")),
				"package pkg\n// updated with orphan recovery test\nfunc F00"+string(rune('0'+i))+"() int { return "+string(rune('0'+i))+" }\n")
		}
		updA := maintainVolumeBatch(t, setup)
		if updA.CodePlan == nil || updA.CodePlan.LogicalPlan == "" || len(updA.CodePlan.Siblings) == 0 {
			t.Fatalf("expected parallel update plan with siblings: %#v", updA.CodePlan)
		}
		rawUpdB := callVolumeTool(t, setup, "aoci_maintain", map[string]any{"batch_id": updA.CodePlan.Siblings[0].BatchID})
		var updB volumeMaintainResult
		if err := json.Unmarshal([]byte(rawUpdB), &updB); err != nil {
			t.Fatalf("decode sibling B update maintain: %v\n%s", err, rawUpdB)
		}
		argsA := codeBatchArgumentsWithSummary(wireCodePlan(updA), "updated A with orphan delete")
		argsA["removals"] = []map[string]any{{"path": orphanRel}}
		argsB := codeBatchArgumentsWithSummary(wireCodePlan(updB), "updated B after orphan recovery")

		injectSingleBaselineFailure(t, root)
		crashed := applyVolumeBatch(t, setup, argsA)
		if crashed.Status != autoStatusStopped || !crashed.FormalWritesStarted {
			t.Fatalf("expected baseline crash on mixed update+delete sibling: %+v", crashed)
		}
		fresh := connectMCPClient(t, root)
		recovered := applyVolumeBatch(t, fresh, argsA)
		if recovered.Status != autoStatusApplied {
			t.Fatalf("mixed update+delete sibling recovery failed: %+v", recovered)
		}
		parallel, err := codebatch.LoadParallelPlan(root)
		if err != nil || parallel == nil {
			t.Fatalf("LoadParallelPlan failed: %v", err)
		}
		applied, err := codebatch.LoadApplied(root, parallel)
		if err != nil || len(applied) != 1 {
			t.Fatalf("expected 1 applied receipt, got %+v err=%v", applied, err)
		}
		sawDelete, sawUpdate := false, false
		for _, op := range applied[0].Operations {
			if op.Path == orphanRel {
				if op.Change != "delete" || op.OldEntry == "" || op.NewEntry != "" {
					t.Fatalf("reconstructed delete op invalid: %+v", op)
				}
				sawDelete = true
			} else {
				if op.Change != "update" || !strings.Contains(op.OldEntry, "initial summary") || !strings.Contains(op.NewEntry, "updated A with orphan delete") {
					t.Fatalf("reconstructed update op invalid: %+v", op)
				}
				sawUpdate = true
			}
		}
		if !sawDelete || !sawUpdate {
			t.Fatalf("expected both delete and update operations, got %+v", applied[0].Operations)
		}
		assertReplayProvesCurrent(t, root)

		resB := applyVolumeBatch(t, fresh, argsB)
		if resB.Status != autoStatusApplied || resB.Applied != len(updB.Candidates) {
			t.Fatalf("sibling B after mixed update+delete recovery failed: %+v", resB)
		}
		assertReplayProvesCurrent(t, root)
	})
}

// TestParallelSiblingRecoveryRejectsCorruptOrMismatchedAppliedReceipt verifies
// that crash recovery never bypasses LoadApplied and full replay verification
// based on os.Stat existence alone: a directory, corrupt JSON, wrong Order, or
// tampered operations at applied-<batch>.json must keep the Recovery Intent
// active and return stopped until the bad record is cleared.
func TestParallelSiblingRecoveryRejectsCorruptOrMismatchedAppliedReceipt(t *testing.T) {
	injectSingleBaselineFailure := func(t *testing.T, root string) {
		t.Helper()
		origSave := saveAtomicBaseline
		failedOnce := false
		saveAtomicBaseline = func(dir string, state *baseline.Baseline) error {
			if dir == root && !failedOnce {
				failedOnce = true
				return errors.New("injected baseline save failure")
			}
			return origSave(dir, state)
		}
		t.Cleanup(func() { saveAtomicBaseline = origSave })
	}

	injectSingleLedgerFailure := func(t *testing.T, root string) {
		t.Helper()
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		cfg.LedgerEnabled = true
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		origLedger := ensureVolumeLedger
		failedOnce := false
		ensureVolumeLedger = func(dir string, enabled bool, event ledger.Event) error {
			if dir == root && !failedOnce {
				failedOnce = true
				return errors.New("injected ledger save failure")
			}
			return origLedger(dir, enabled, event)
		}
		t.Cleanup(func() { ensureVolumeLedger = origLedger })
	}

	cases := []struct {
		name            string
		failAtLedger    bool
		wantCode        string
		corruptExisting func(t *testing.T, appliedPath string)
	}{
		{
			name:         "path_occupied_by_directory",
			failAtLedger: false,
			wantCode:     "code_parallel_applied_unreadable",
			corruptExisting: func(t *testing.T, appliedPath string) {
				t.Helper()
				if err := os.MkdirAll(appliedPath, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", appliedPath, err)
				}
			},
		},
		{
			name:         "corrupt_json_content",
			failAtLedger: false,
			wantCode:     "code_parallel_applied_unreadable",
			corruptExisting: func(t *testing.T, appliedPath string) {
				t.Helper()
				if err := os.WriteFile(appliedPath, []byte("{corrupt applied receipt"), 0o644); err != nil {
					t.Fatalf("write corrupt %s: %v", appliedPath, err)
				}
			},
		},
		{
			name:         "wrong_order_on_ledger_crash",
			failAtLedger: true,
			wantCode:     "code_parallel_applied_unreadable",
			corruptExisting: func(t *testing.T, appliedPath string) {
				t.Helper()
				raw, err := os.ReadFile(appliedPath)
				if err != nil {
					t.Fatalf("read %s: %v", appliedPath, err)
				}
				var receipt codebatch.AppliedReceipt
				if err := json.Unmarshal(raw, &receipt); err != nil {
					t.Fatalf("unmarshal %s: %v", appliedPath, err)
				}
				if receipt.Order != 1 {
					t.Fatalf("expected initial Order=1, got %d", receipt.Order)
				}
				receipt.Order = 2
				mutated, err := json.MarshalIndent(receipt, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(appliedPath, append(mutated, '\n'), 0o644); err != nil {
					t.Fatalf("write mutated order %s: %v", appliedPath, err)
				}
			},
		},
		{
			name:         "valid_json_tampered_operations_fail_replay",
			failAtLedger: true,
			wantCode:     "code_parallel_applied_invalid",
			corruptExisting: func(t *testing.T, appliedPath string) {
				t.Helper()
				raw, err := os.ReadFile(appliedPath)
				if err != nil {
					t.Fatalf("read %s: %v", appliedPath, err)
				}
				var receipt codebatch.AppliedReceipt
				if err := json.Unmarshal(raw, &receipt); err != nil {
					t.Fatalf("unmarshal %s: %v", appliedPath, err)
				}
				if len(receipt.Operations) == 0 {
					t.Fatalf("expected non-empty operations in %s", appliedPath)
				}
				receipt.Operations[0].NewEntry = strings.Replace(receipt.Operations[0].NewEntry, "corrupt check sibling A", "tampered replay text", 1)
				mutated, err := json.MarshalIndent(receipt, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(appliedPath, append(mutated, '\n'), 0o644); err != nil {
					t.Fatalf("write tampered ops %s: %v", appliedPath, err)
				}
			},
		},
		{
			name:         "trailing_invalid_json_after_valid_receipt",
			failAtLedger: true,
			wantCode:     "code_parallel_applied_unreadable",
			corruptExisting: func(t *testing.T, appliedPath string) {
				t.Helper()
				raw, err := os.ReadFile(appliedPath)
				if err != nil {
					t.Fatalf("read %s: %v", appliedPath, err)
				}
				if err := os.WriteFile(appliedPath, append(raw, []byte("{trailing invalid json")...), 0o644); err != nil {
					t.Fatalf("write trailing invalid json %s: %v", appliedPath, err)
				}
			},
		},
		{
			name:         "trailing_second_json_document_after_valid_receipt",
			failAtLedger: true,
			wantCode:     "code_parallel_applied_unreadable",
			corruptExisting: func(t *testing.T, appliedPath string) {
				t.Helper()
				raw, err := os.ReadFile(appliedPath)
				if err != nil {
					t.Fatalf("read %s: %v", appliedPath, err)
				}
				if err := os.WriteFile(appliedPath, append(raw, []byte("\n{\"extra_document\":true}\n")...), 0o644); err != nil {
					t.Fatalf("write trailing second document %s: %v", appliedPath, err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, sibA, sibB := buildCreateOnlyParallelSiblingFixture(t, false)
			argsA := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "corrupt check sibling A")
			argsB := codeBatchArgumentsWithSummary(wireCodePlan(sibB), "corrupt check sibling B")

			s1 := connectMCPClient(t, root)
			if tc.failAtLedger {
				injectSingleLedgerFailure(t, root)
			} else {
				injectSingleBaselineFailure(t, root)
			}
			crashed := applyVolumeBatch(t, s1, argsA)
			if crashed.Status != autoStatusStopped || !crashed.FormalWritesStarted {
				t.Fatalf("expected injected crash on sibling A: %+v", crashed)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 1 {
				t.Fatalf("expected 1 active intent after crash, got %v", active)
			}

			appliedPathA := filepath.Join(root, ".aoci", "drafts", "code-cognition", "applied-"+sibA.CodePlan.BatchID+".json")
			tc.corruptExisting(t, appliedPathA)

			// Fresh session retry MUST refuse to archive Intent while the applied
			// receipt at appliedPathA is unreadable, misordered, or fails replay.
			s2 := connectMCPClient(t, root)
			rawBlocked := callVolumeTool(t, s2, "aoci_update_entry", argsA)
			var blocked autoResult
			if err := json.Unmarshal([]byte(rawBlocked), &blocked); err != nil {
				t.Fatalf("decode blocked recovery: %v\n%s", err, rawBlocked)
			}
			if blocked.Status != autoStatusStopped || !blocked.FormalWritesStarted {
				t.Fatalf("corrupt applied receipt must stop recovery with formal_writes_started=true, got: %+v\nraw=%s", blocked, rawBlocked)
			}
			if !strings.Contains(rawBlocked, tc.wantCode) {
				t.Fatalf("expected %s in stopped recovery response, got: %s", tc.wantCode, rawBlocked)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 1 {
				t.Fatalf("intent MUST remain active when applied receipt validation fails, got %v", active)
			}

			// Clear the obstructed/corrupt path and retry: recovery must now
			// reconstruct and persist the verified receipt, archive Intent, and
			// allow originally issued sibling B to apply cleanly.
			if err := os.RemoveAll(appliedPathA); err != nil {
				t.Fatalf("remove obstructed %s: %v", appliedPathA, err)
			}
			recovered := applyVolumeBatch(t, s2, argsA)
			if recovered.Status != autoStatusApplied {
				t.Fatalf("retry after clearing bad applied receipt must succeed: %+v", recovered)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
				t.Fatalf("expected intent archived after clean retry, got %v", active)
			}
			parallel, err := codebatch.LoadParallelPlan(root)
			if err != nil || parallel == nil {
				t.Fatalf("LoadParallelPlan failed: %v", err)
			}
			current, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(parallel.CodeVolumePath)))
			if err != nil {
				t.Fatal(err)
			}
			if proven, replayErr := codebatch.ReplayProves(root, root, parallel, codebatch.BytesSHA256(current)); replayErr != nil || !proven {
				t.Fatalf("ReplayProves must hold after recovery: proven=%v err=%v", proven, replayErr)
			}
			resB := applyVolumeBatch(t, s2, argsB)
			if resB.Status != autoStatusApplied || resB.Applied != len(sibB.Candidates) {
				t.Fatalf("originally issued sibling B must apply cleanly after recovery: %+v", resB)
			}
		})
	}
}

// TestParallelSiblingRecoveryCompletesWhenLogicalPlanReplaced verifies that an
// active Recovery Intent whose Code Volume has already reached its proven
// postimage (with formal assets, Guards, and sources intact) can still close
// and archive its Intent even when the runtime parallel plan file was replaced
// or removed—breaking the code_candidate_plan_stale <-> close_pending_recovery
// loop—without fabricating an applied receipt for the mismatched plan.
func TestParallelSiblingRecoveryCompletesWhenLogicalPlanReplaced(t *testing.T) {
	injectSingleBaselineFailure := func(t *testing.T, root string) {
		t.Helper()
		origSave := saveAtomicBaseline
		failedOnce := false
		saveAtomicBaseline = func(dir string, state *baseline.Baseline) error {
			if dir == root && !failedOnce {
				failedOnce = true
				return errors.New("injected baseline save failure")
			}
			return origSave(dir, state)
		}
		t.Cleanup(func() { saveAtomicBaseline = origSave })
	}

	replaceRuntimeLogicalPlan := func(t *testing.T, root string, removeOnly bool) {
		t.Helper()
		oldPlan, err := codebatch.LoadParallelPlan(root)
		if err != nil || oldPlan == nil {
			t.Fatalf("LoadParallelPlan before replace failed: plan=%+v err=%v", oldPlan, err)
		}
		if err := codebatch.RemoveParallelPlans(root); err != nil {
			t.Fatalf("RemoveParallelPlans: %v", err)
		}
		if removeOnly {
			return
		}
		currentCode, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(oldPlan.CodeVolumePath)))
		if err != nil {
			t.Fatalf("read current code volume: %v", err)
		}
		newIDs := codebatch.ParallelIdentities{
			CompositeIdentity:   strings.Repeat("b", 64),
			ScopePolicyIdentity: oldPlan.ScopePolicyIdentity,
			CodeVolumePath:      oldPlan.CodeVolumePath,
			CodeVolumeSHA256:    codebatch.BytesSHA256(currentCode),
			RootSHA256:          oldPlan.RootSHA256,
			MetaSHA256:          oldPlan.MetaSHA256,
			DatabaseSHA256:      oldPlan.DatabaseSHA256,
		}
		replacement := codebatch.NewParallelPlan(newIDs)
		if replacement.LogicalPlan == oldPlan.LogicalPlan {
			t.Fatalf("replacement logical plan must differ from old plan %s", oldPlan.LogicalPlan)
		}
		if err := codebatch.SaveParallelPlan(root, replacement, currentCode); err != nil {
			t.Fatalf("SaveParallelPlan replacement: %v", err)
		}
	}

	for _, tc := range []struct {
		name       string
		removeOnly bool
	}{
		{name: "replaced_with_different_logical_plan", removeOnly: false},
		{name: "removed_logical_plan", removeOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, sibA, _ := buildCreateOnlyParallelSiblingFixture(t, false)
			argsA := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "replaced plan recovery sibling A")

			s1 := connectMCPClient(t, root)
			injectSingleBaselineFailure(t, root)
			crashed := applyVolumeBatch(t, s1, argsA)
			if crashed.Status != autoStatusStopped || !crashed.FormalWritesStarted {
				t.Fatalf("expected baseline crash: %+v", crashed)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 1 {
				t.Fatalf("expected 1 active intent after crash, got %v", active)
			}

			replaceRuntimeLogicalPlan(t, root, tc.removeOnly)

			// Confirm Maintain blocks on the pending recovery before closure,
			// then fresh session retries the original proven batch A: must finish
			// Baseline and archive Intent without writing applied-<batchA>.json.
			s2 := connectMCPClient(t, root)
			pendingMaintain := maintainVolumeBatch(t, s2)
			if pendingMaintain.Status != autoStatusStopped {
				t.Fatalf("expected maintain to pause while recovery intent is active, got: %+v", pendingMaintain)
			}
			recovered := applyVolumeBatch(t, s2, argsA)
			if recovered.Status != autoStatusApplied {
				t.Fatalf("proven recovery must complete even when runtime logical plan changed: %+v", recovered)
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
				t.Fatalf("expected recovery intent archived, got %v", active)
			}
			appliedPathA := filepath.Join(root, ".aoci", "drafts", "code-cognition", "applied-"+sibA.CodePlan.BatchID+".json")
			if _, err := os.Stat(appliedPathA); !os.IsNotExist(err) {
				t.Fatalf("recovery under replaced/removed plan must NOT fabricate applied-%s.json, stat err=%v", sibA.CodePlan.BatchID, err)
			}

			// No-argument Maintain must now proceed cleanly (not stuck in
			// close_pending_recovery) and drain remaining work to aligned=true.
			aligned := recovered.Aligned
			for i := 0; !aligned && i < 10; i++ {
				m := maintainVolumeBatch(t, s2)
				if m.Status == autoStatusStopped {
					t.Fatalf("maintain after closed recovery must not stop/loop: %+v", m)
				}
				if m.Aligned {
					aligned = true
					break
				}
				next := applyVolumeBatch(t, s2, codeBatchArgumentsWithSummary(wireCodePlan(m), "remaining after replaced plan recovery"))
				if next.Status != autoStatusApplied {
					t.Fatalf("remaining batch apply failed: %+v", next)
				}
				aligned = next.Aligned
			}
			if !aligned {
				t.Fatalf("repository did not reach alignment after closing recovery under replaced logical plan")
			}
		})
	}

	t.Run("replaced_plan_with_tampered_guard_still_fails_closed", func(t *testing.T) {
		root, sibA, _ := buildCreateOnlyParallelSiblingFixture(t, false)
		argsA := codeBatchArgumentsWithSummary(wireCodePlan(sibA), "replaced plan guard check A")

		s1 := connectMCPClient(t, root)
		injectSingleBaselineFailure(t, root)
		crashed := applyVolumeBatch(t, s1, argsA)
		if crashed.Status != autoStatusStopped || !crashed.FormalWritesStarted {
			t.Fatalf("expected baseline crash: %+v", crashed)
		}

		replaceRuntimeLogicalPlan(t, root, false)
		metaPath := filepath.Join(root, "aoci.meta.txt")
		metaRaw, err := os.ReadFile(metaPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(metaPath, append(metaRaw, []byte("\n# foreign guard edit\n")...), 0o644); err != nil {
			t.Fatal(err)
		}

		s2 := connectMCPClient(t, root)
		res := applyVolumeBatch(t, s2, argsA)
		if res.Status != autoStatusStopped {
			t.Fatalf("tampered Guard must still block recovery even with replaced plan: %+v", res)
		}
		if active := activeEntriesRecoveryFiles(t, root); len(active) != 1 {
			t.Fatalf("intent must remain active when Guard fails, got %v", active)
		}
	})
}

// TestParallelSiblingZeroWriteRebindConcurrentConflict verifies both directions
// of zero-write rebind concurrency on the same sibling batch ID:
//  1. A writes updated text (L0->L1), concurrent B submits unchanged text (L0->L0):
//     B enters reconcileCognitionVolumeBatchLocked and must be rejected zero-write.
//  2. A submits unchanged text (L0->L0, zero-write applied record), concurrent B
//     submits updated text (L0->L1): B enters commitCognitionVolumeBatchLocked with
//     currentSHA == code.PreSHA and must be rejected zero-write.
//  3. Both A and B submit unchanged text (L0->L0): B is idempotent zero-write.
func TestParallelSiblingZeroWriteRebindConcurrentConflict(t *testing.T) {
	setupUpdateSiblings := func(t *testing.T) (string, volumeMaintainResult) {
		t.Helper()
		root, sibA, sibB := buildCreateOnlyParallelSiblingFixture(t, false)
		session := connectMCPClient(t, root)
		// Apply initial create batches so files have entries in aoci.code.txt.
		if res := applyVolumeBatch(t, session, codeBatchArgumentsWithSummary(wireCodePlan(sibA), "initial entry summary")); res.Status != autoStatusApplied {
			t.Fatalf("setup apply A failed: %+v", res)
		}
		if res := applyVolumeBatch(t, session, codeBatchArgumentsWithSummary(wireCodePlan(sibB), "initial entry summary")); res.Status != autoStatusApplied {
			t.Fatalf("setup apply B failed: %+v", res)
		}
		// Finish any remaining files until aligned.
		for range 10 {
			m := maintainVolumeBatch(t, session)
			if m.Aligned {
				break
			}
			if res := applyVolumeBatch(t, session, codeBatchArgumentsWithSummary(wireCodePlan(m), "initial entry summary")); res.Status != autoStatusApplied {
				t.Fatalf("setup align apply failed: %+v", res)
			}
		}
		// Touch all 8 pkg files so Maintain issues a parallel plan of update siblings.
		for i := 1; i <= 8; i++ {
			writeVolumeTestFile(t, root, filepath.ToSlash(filepath.Join("pkg", "f00"+string(rune('0'+i))+".go")),
				"package pkg\n// touched\nfunc F00"+string(rune('0'+i))+"() int { return "+string(rune('0'+i))+" }\n")
		}
		updateSibA := maintainVolumeBatch(t, session)
		if updateSibA.CodePlan == nil || updateSibA.CodePlan.LogicalPlan == "" || len(updateSibA.CodePlan.Siblings) == 0 {
			t.Fatalf("expected parallel update plan with siblings, got: %#v", updateSibA.CodePlan)
		}
		return root, updateSibA
	}

	t.Run("write_wins_over_concurrent_zero_write_rebind", func(t *testing.T) {
		root, sib := setupUpdateSiblings(t)
		sessionA := connectMCPClient(t, root)
		sessionB := connectMCPClient(t, root)
		argsWrite := codeBatchArgumentsWithSummary(wireCodePlan(sib), "updated alpha summary")
		argsUnchanged := codeBatchArgumentsWithSummary(wireCodePlan(sib), "initial entry summary")

		aPaused := make(chan struct{})
		releaseA := make(chan struct{})
		var hookMu sync.Mutex
		pausedOnce := false
		origBefore := beforeVolumeBatchCommitLocked
		beforeVolumeBatchCommitLocked = func(dir string) {
			if dir != root {
				return
			}
			hookMu.Lock()
			shouldPause := !pausedOnce
			if shouldPause {
				pausedOnce = true
			}
			hookMu.Unlock()
			if shouldPause {
				close(aPaused)
				select {
				case <-releaseA:
				case <-time.After(15 * time.Second):
				}
			}
		}
		t.Cleanup(func() { beforeVolumeBatchCommitLocked = origBefore })

		aDone := make(chan autoResult, 1)
		go func() { aDone <- applyVolumeBatch(t, sessionA, argsWrite) }()
		<-aPaused

		bDone := make(chan autoResult, 1)
		go func() { bDone <- applyVolumeBatch(t, sessionB, argsUnchanged) }()
		time.Sleep(250 * time.Millisecond)
		close(releaseA)

		resA, resB := <-aDone, <-bDone
		if resA.Status != autoStatusApplied {
			t.Fatalf("session A write must apply: %+v", resA)
		}
		if resB.Status != autoStatusStopped || resB.FormalWritesStarted {
			t.Fatalf("session B unchanged rebind with different text must stop zero-write: %+v", resB)
		}
		if !strings.Contains(volumeFileText(t, root, "aoci.code.txt"), "updated alpha summary") {
			t.Fatalf("expected session A updated text to remain")
		}
	})

	t.Run("zero_write_rebind_wins_over_concurrent_write", func(t *testing.T) {
		root, sib := setupUpdateSiblings(t)
		sessionA := connectMCPClient(t, root)
		sessionB := connectMCPClient(t, root)
		argsUnchanged := codeBatchArgumentsWithSummary(wireCodePlan(sib), "initial entry summary")
		argsWrite := codeBatchArgumentsWithSummary(wireCodePlan(sib), "updated beta summary")

		aPaused := make(chan struct{})
		releaseA := make(chan struct{})
		var hookMu sync.Mutex
		pausedOnce := false
		origBefore := beforeVolumeBatchCommitLocked
		beforeVolumeBatchCommitLocked = func(dir string) {
			if dir != root {
				return
			}
			hookMu.Lock()
			shouldPause := !pausedOnce
			if shouldPause {
				pausedOnce = true
			}
			hookMu.Unlock()
			if shouldPause {
				close(aPaused)
				select {
				case <-releaseA:
				case <-time.After(15 * time.Second):
				}
			}
		}
		t.Cleanup(func() { beforeVolumeBatchCommitLocked = origBefore })

		aDone := make(chan autoResult, 1)
		go func() { aDone <- applyVolumeBatch(t, sessionA, argsUnchanged) }()
		<-aPaused

		bDone := make(chan autoResult, 1)
		go func() { bDone <- applyVolumeBatch(t, sessionB, argsWrite) }()
		time.Sleep(250 * time.Millisecond)
		close(releaseA)

		resA, resB := <-aDone, <-bDone
		if resA.Status != autoStatusApplied {
			t.Fatalf("session A zero-write rebind must apply: %+v", resA)
		}
		if resB.Status != autoStatusStopped || resB.FormalWritesStarted {
			t.Fatalf("session B write over applied zero-write rebind must stop zero-write: %+v", resB)
		}
		codeAfter := volumeFileText(t, root, "aoci.code.txt")
		if strings.Contains(codeAfter, "updated beta summary") {
			t.Fatalf("session B text must NOT overwrite applied zero-write rebind:\n%s", codeAfter)
		}
		if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
			t.Fatalf("expected no lingering recovery intent, got %v", active)
		}
	})

	t.Run("identical_zero_write_rebinds_are_idempotent", func(t *testing.T) {
		root, sib := setupUpdateSiblings(t)
		sessionA := connectMCPClient(t, root)
		sessionB := connectMCPClient(t, root)
		argsUnchanged := codeBatchArgumentsWithSummary(wireCodePlan(sib), "initial entry summary")

		aPaused := make(chan struct{})
		releaseA := make(chan struct{})
		var hookMu sync.Mutex
		pausedOnce := false
		origBefore := beforeVolumeBatchCommitLocked
		beforeVolumeBatchCommitLocked = func(dir string) {
			if dir != root {
				return
			}
			hookMu.Lock()
			shouldPause := !pausedOnce
			if shouldPause {
				pausedOnce = true
			}
			hookMu.Unlock()
			if shouldPause {
				close(aPaused)
				select {
				case <-releaseA:
				case <-time.After(15 * time.Second):
				}
			}
		}
		t.Cleanup(func() { beforeVolumeBatchCommitLocked = origBefore })

		aDone := make(chan autoResult, 1)
		go func() { aDone <- applyVolumeBatch(t, sessionA, argsUnchanged) }()
		<-aPaused

		bDone := make(chan autoResult, 1)
		go func() { bDone <- applyVolumeBatch(t, sessionB, argsUnchanged) }()
		time.Sleep(250 * time.Millisecond)
		close(releaseA)

		resA, resB := <-aDone, <-bDone
		if resA.Status != autoStatusApplied || resB.Status != autoStatusApplied || resB.FormalWritesStarted || resB.Metrics.DuplicateApplies != 1 {
			t.Fatalf("expected both identical zero-write rebinds to succeed idempotently: A=%+v B=%+v", resA, resB)
		}
		if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
			t.Fatalf("expected no lingering recovery intent, got %v", active)
		}
		beforeBytes, _ := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
		if !bytes.Contains(beforeBytes, []byte("initial entry summary")) {
			t.Fatalf("expected initial entry summary in aoci.code.txt")
		}
	})
}

// TestParallelSiblingSameBatchAfterInterveningSibling verifies that when
// session A applies sibling 1, another sibling 2 lands next (advancing the
// Code Volume digest), and session B (which planned sibling 1 before session A)
// finally acquires the lock, the under-lock check still finds sibling 1's
// applied receipt in apply order: different text is rejected zero-write and
// identical text returns idempotently zero-write.
func TestParallelSiblingSameBatchAfterInterveningSibling(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sameText  bool
		summaryB  string
		wantApply bool
	}{
		{name: "different_text_rejected_zero_write", sameText: false, summaryB: "intervening beta text", wantApply: false},
		{name: "identical_text_idempotent_zero_write", sameText: true, summaryB: "intervening alpha text", wantApply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, sib1, sib2 := buildCreateOnlyParallelSiblingFixture(t, false)
			sessionA := connectMCPClient(t, root)
			sessionB := connectMCPClient(t, root)

			argsA := codeBatchArgumentsWithSummary(wireCodePlan(sib1), "intervening alpha text")
			args2 := codeBatchArgumentsWithSummary(wireCodePlan(sib2), "intervening sibling two text")
			argsB := codeBatchArgumentsWithSummary(wireCodePlan(sib1), tc.summaryB)

			// Plan session B against the preimage BEFORE session A or sibling 2 apply.
			planB, fail := planUpdateEntriesAtomicWithBatches(root, atomicItemsFromArgs(t, argsB), false, explicitVolumeBatchIDs{Code: sib1.CodePlan.BatchID})
			if fail != nil {
				t.Fatalf("pre-lock plan B failed: %+v", fail)
			}

			// Session A applies sibling 1, then sibling 2 applies cleanly.
			if res := applyVolumeBatch(t, sessionA, argsA); res.Status != autoStatusApplied {
				t.Fatalf("sibling 1 apply failed: %+v", res)
			}
			if res := applyVolumeBatch(t, sessionA, args2); res.Status != autoStatusApplied {
				t.Fatalf("sibling 2 apply failed: %+v", res)
			}
			_ = sessionB
			codeBefore, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
			if err != nil {
				t.Fatal(err)
			}
			blBefore, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
			if err != nil {
				t.Fatal(err)
			}

			// Now commit session B's pre-planned batch under .aoci/lock.
			outcome, commitFail := finishPlannedAtomicBatch(root, "agent", planB, false, false, time.Now())
			if tc.wantApply {
				if commitFail != nil || outcome == nil || !outcome.AlreadyApplied || outcome.AppliedCount != 0 || outcome.FormalWritesStarted || !outcome.BaselineComplete {
					t.Fatalf("expected idempotent zero-write outcome, got outcome=%+v fail=%+v", outcome, commitFail)
				}
			} else {
				if commitFail == nil || commitFail.Code != errWriteConflict || commitFail.Msg != "code_candidate_batch_already_applied" || commitFail.ConflictKind != writeConflictPlanStale {
					t.Fatalf("expected zero-write code_candidate_batch_already_applied, got outcome=%+v fail=%+v", outcome, commitFail)
				}
			}

			codeAfter, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
			if err != nil {
				t.Fatal(err)
			}
			blAfter, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(codeAfter, codeBefore) {
				t.Fatalf("aoci.code.txt must remain byte-identical")
			}
			if !bytes.Equal(blAfter, blBefore) {
				t.Fatalf(".aoci/baseline.json must remain byte-identical")
			}
			if active := activeEntriesRecoveryFiles(t, root); len(active) != 0 {
				t.Fatalf("expected no lingering recovery intent, got %v", active)
			}
		})
	}
}

func atomicItemsFromArgs(t *testing.T, args map[string]any) []AtomicUpdateItem {
	t.Helper()
	batchID, _ := args["code_batch_id"].(string)
	rawEntries, _ := args["entries"].([]map[string]any)
	items := make([]AtomicUpdateItem, 0, len(rawEntries))
	for _, entry := range rawEntries {
		items = append(items, AtomicUpdateItem{
			Path:         entry["path"].(string),
			SourceSHA256: entry["source_sha256"].(string),
			CandidateID:  entry["candidate_id"].(string),
			BatchID:      batchID,
			NewEntry:     entry["new_entry"].(string),
		})
	}
	return items
}

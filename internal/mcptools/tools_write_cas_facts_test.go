package mcptools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/textassets"
)

func setFixtureLocale(t *testing.T, root, locale string) {
	t.Helper()
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Locale = locale
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(root, "aoci.txt")
	rootRaw, err := os.ReadFile(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedRoot, err := index.ReplaceLocaleMarker(rootRaw, locale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootPath, updatedRoot, 0o644); err != nil {
		t.Fatal(err)
	}
	snap, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snap)); err != nil {
		t.Fatal(err)
	}
}

// TestMCPAtomicBatchPrewriteFailurePreservesBoundedCASFacts runs on every OS
// (Linux, macOS, Windows) and pins the AtomicCASFailureFacts branch in
// tools_write_volume_commit.go for both a syscall.Errno failure and an
// ErrLockTimeout failure without leaking native error text or local paths.
func TestMCPAtomicBatchPrewriteFailurePreservesBoundedCASFacts(t *testing.T) {
	const secretPath = "/private/secret/local/path/aoci.code.txt"
	cases := []struct {
		name      string
		err       error
		wantFacts []string
	}{
		{
			name: "syscall_errno",
			err: afs.WrapAtomicCASOperationError(
				"exchange",
				fmt.Errorf("%w: 原子交换目标失败 %s: %w", afs.ErrAtomicCASUnavailable, secretPath, syscall.Errno(32)),
			),
			wantFacts: []string{"[internal]", "operation=exchange", "os_error=32"},
		},
		{
			name: "lock_timeout",
			err: afs.WrapAtomicCASOperationError(
				"acquire_lock",
				fmt.Errorf("获取CAS互斥锁失败 %s: %w", secretPath, afs.ErrLockTimeout),
			),
			wantFacts: []string{"[internal]", "operation=acquire_lock", "reason=lock_timeout"},
		},
	}

	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		for _, tc := range cases {
			t.Run(locale+"/"+tc.name, func(t *testing.T) {
				prevLocale := textassets.ActiveLocale()
				t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })

				root := alignedCodeVolumeRepo(t)
				setFixtureLocale(t, root, locale)
				writeVolumeTestFile(t, root, "main.go", "package main\nfunc main() { println(99) }\n")

				session := connectMCPClient(t, root)
				maintainText := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
				var maintain volumeMaintainResult
				if err := json.Unmarshal([]byte(maintainText), &maintain); err != nil {
					t.Fatalf("decode maintain: %v\n%s", err, maintainText)
				}
				if maintain.CodePlan == nil || len(maintain.Candidates) != 1 {
					t.Fatalf("expected 1 code candidate, got:\n%s", maintainText)
				}
				cand := maintain.Candidates[0]
				request := map[string]any{
					"code_batch_id": maintain.CodePlan.BatchID,
					"entries": []map[string]any{{
						"path":          cand.Path,
						"candidate_id":  cand.CandidateID,
						"source_sha256": cand.SourceSHA256,
						"new_entry":     "main.go[CD9S]: F:run the fixture updated | R:- | A:main | S:Keep execution deterministic",
					}},
				}

				codeBefore := volumeFileText(t, root, "aoci.code.txt")
				baselineBefore := volumeFileText(t, root, ".aoci/baseline.json")

				origWrite := writeAtomicIndex
				writeAtomicIndex = func(string, []byte, string) error { return tc.err }
				t.Cleanup(func() { writeAtomicIndex = origWrite })

				rejected := callVolumeTool(t, session, "aoci_update_entry", request)
				var stopped autoResult
				if err := json.Unmarshal([]byte(rejected), &stopped); err != nil {
					t.Fatalf("decode stopped response: %v\n%s", err, rejected)
				}
				if stopped.Status != autoStatusStopped || stopped.Applied != 0 || stopped.FormalWritesStarted || len(stopped.Findings) != 1 {
					t.Fatalf("expected zero-write stopped with 1 finding, got:\n%s", rejected)
				}
				cause := stopped.Findings[0].Cause
				for _, want := range tc.wantFacts {
					if !strings.Contains(cause, want) {
						t.Fatalf("stopped finding cause missing %q: %s", want, cause)
					}
				}
				if strings.Contains(cause, secretPath) || strings.Contains(cause, "原子交换目标失败") || strings.Contains(cause, "获取CAS互斥锁失败") {
					t.Fatalf("stopped finding cause leaked raw native message or path: %s", cause)
				}
				if codeBefore != volumeFileText(t, root, "aoci.code.txt") || baselineBefore != volumeFileText(t, root, ".aoci/baseline.json") {
					t.Fatal("failed CAS write must leave Code Volume and Baseline unchanged")
				}
				if receipts := listPendingTransactionJSONs(t, root); len(receipts) != 0 {
					t.Fatalf("zero-write stop must clean up pending recovery receipts, found %v", receipts)
				}
			})
		}
	}
}

// TestMCPRemoveEntryFailurePreservesBoundedCASFacts pins tools_remove_volumes.go
// preserving bounded AtomicCASFailureFacts when writeRemoveIndex fails.
func TestMCPRemoveEntryFailurePreservesBoundedCASFacts(t *testing.T) {
	const secretPath = "/private/secret/local/path/remove-target.txt"
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			prevLocale := textassets.ActiveLocale()
			t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })

			root := alignedCodeVolumeRepo(t)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Locale = locale
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			writeVolumeTestFile(t, root, "orphan.go", "package main\nfunc orphan() {}\n")
			volContent := cognition.CodeVolumeMarker + "\n===Go sources " + filepath.ToSlash(root) + "/===\n" +
				"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n" +
				"orphan.go[CD5T]: F:orphan helper | R:- | A:- | S:-\n"
			writeVolumeTestFile(t, root, "aoci.code.txt", volContent)
			snap, _, err := baseline.Snapshot(root, cfg.WalkOptions())
			if err != nil {
				t.Fatal(err)
			}
			if err := baseline.Save(root, baseline.NewBaseline(snap)); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(root, "orphan.go")); err != nil {
				t.Fatal(err)
			}

			codeBefore := volumeFileText(t, root, "aoci.code.txt")
			baselineBefore := volumeFileText(t, root, ".aoci/baseline.json")

			origRemoveWrite := writeRemoveIndex
			writeRemoveIndex = func(string, []byte, string) error {
				return afs.WrapAtomicCASOperationError(
					"exchange",
					fmt.Errorf("%w: 原子交换目标失败 %s: %w", afs.ErrAtomicCASUnavailable, secretPath, syscall.Errno(32)),
				)
			}
			t.Cleanup(func() { writeRemoveIndex = origRemoveWrite })

			session := connectMCPClient(t, root)
			raw := callVolumeTool(t, session, "aoci_remove_entry", map[string]any{"path": "code:orphan.go"})
			for _, want := range []string{"operation=exchange", "os_error=32"} {
				if !strings.Contains(raw, want) {
					t.Fatalf("aoci_remove_entry failure missing %q:\n%s", want, raw)
				}
			}
			if strings.Contains(raw, secretPath) || strings.Contains(raw, "原子交换目标失败") {
				t.Fatalf("aoci_remove_entry failure leaked raw native text or path:\n%s", raw)
			}
			if codeBefore != volumeFileText(t, root, "aoci.code.txt") || baselineBefore != volumeFileText(t, root, ".aoci/baseline.json") {
				t.Fatal("failed aoci_remove_entry must leave Code Volume and Baseline unchanged")
			}
			if receipts := listPendingTransactionJSONs(t, root); len(receipts) != 0 {
				t.Fatalf("zero-write remove failure must clean up recovery receipt, found %v", receipts)
			}
		})
	}
}

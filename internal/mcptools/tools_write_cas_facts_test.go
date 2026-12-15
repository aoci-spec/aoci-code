package mcptools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

func alignRepoLocaleForVolumeTest(t *testing.T, root, locale string) {
	t.Helper()
	setRepoLocale(t, root, locale)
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
	cfg, err := config.LoadBase(root)
	if err != nil {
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

func expectedCASFactsDetail(t *testing.T, locale, facts string) string {
	t.Helper()
	msg, err := textassets.Message(locale, "entry.write.cas_failure_facts", facts)
	if err != nil {
		t.Fatalf("resolve entry.write.cas_failure_facts for %s: %v", locale, err)
	}
	return msg
}

// TestMCPAtomicBatchPrewriteFailurePreservesBoundedCASFacts runs on every OS
// (Linux, macOS, Windows) and pins the AtomicCASFailureFacts branch and its
// truthful localized shell in tools_write_volume_commit.go without leaking
// native error text or local paths.
func TestMCPAtomicBatchPrewriteFailurePreservesBoundedCASFacts(t *testing.T) {
	const secretPath = "/private/secret/local/path/aoci.code.txt"
	cases := []struct {
		name  string
		err   error
		facts string
	}{
		{
			name: "syscall_errno",
			err: afs.WrapAtomicCASOperationError(
				"exchange",
				fmt.Errorf("%w: 原子交换目标失败 %s: %w", afs.ErrAtomicCASUnavailable, secretPath, syscall.Errno(32)),
			),
			facts: "operation=exchange os_error=32",
		},
		{
			name: "lock_timeout",
			err: afs.WrapAtomicCASOperationError(
				"acquire_lock",
				fmt.Errorf("获取CAS互斥锁失败 %s: %w", secretPath, afs.ErrLockTimeout),
			),
			facts: "operation=acquire_lock reason=lock_timeout",
		},
	}

	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		for _, tc := range cases {
			t.Run(locale+"/"+tc.name, func(t *testing.T) {
				prevLocale := textassets.ActiveLocale()
				t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })

				root := alignedCodeVolumeRepo(t)
				alignRepoLocaleForVolumeTest(t, root, locale)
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
				wantDetail := expectedCASFactsDetail(t, locale, tc.facts)
				if !strings.Contains(cause, "[internal]") || !strings.Contains(cause, wantDetail) {
					t.Fatalf("stopped finding cause missing %q: %s", wantDetail, cause)
				}
				if strings.Contains(cause, "non-localized diagnostic") || strings.Contains(cause, "非本Locale") {
					t.Fatalf("CAS facts branch must use truthful shell, not non-localized fallback wording: %s", cause)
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

// TestMCPAtomicBatchRealReadOnlyDirReportsWriteIntentFacts drives a real
// AtomicWriteCAS failure through aoci_update_entry on POSIX hosts (Linux/macOS
// non-root) by making the repository root read-only, verifying bounded facts
// (operation=write_intent reason=permission_denied os_error=<errno>), zero path
// leak, zero formal writes, and clean recovery once permissions return.
func TestMCPAtomicBatchRealReadOnlyDirReportsWriteIntentFacts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Chmod(0o555) on Windows sets FILE_ATTRIBUTE_READONLY and does not block file creation inside an NTFS directory")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses POSIX read-only directory permissions")
	}
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			prevLocale := textassets.ActiveLocale()
			t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })

			root := alignedCodeVolumeRepo(t)
			alignRepoLocaleForVolumeTest(t, root, locale)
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

			if err := os.Chmod(root, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(root, 0o755) })

			raw := callVolumeTool(t, session, "aoci_update_entry", request)
			_ = os.Chmod(root, 0o755)

			var stopped autoResult
			if err := json.Unmarshal([]byte(raw), &stopped); err != nil {
				t.Fatalf("decode stopped response: %v\n%s", err, raw)
			}
			if stopped.Status != autoStatusStopped || stopped.Applied != 0 || stopped.FormalWritesStarted || len(stopped.Findings) != 1 {
				t.Fatalf("expected zero-write stopped with 1 finding, got:\n%s", raw)
			}
			cause := stopped.Findings[0].Cause
			wantShellPrefix := expectedCASFactsDetail(t, locale, "operation=write_intent reason=permission_denied os_error=")
			if !strings.Contains(cause, "[internal]") || !strings.Contains(cause, wantShellPrefix) {
				t.Fatalf("real read-only dir cause missing %q: %s", wantShellPrefix, cause)
			}
			if strings.Contains(cause, "non-localized diagnostic") || strings.Contains(cause, "非本Locale") {
				t.Fatalf("real read-only dir cause used misleading non-localized shell: %s", cause)
			}
			if strings.Contains(cause, root) || strings.Contains(cause, filepath.ToSlash(root)) ||
				strings.Contains(stopped.Findings[0].Message, root) || strings.Contains(stopped.Findings[0].Message, filepath.ToSlash(root)) {
				t.Fatalf("real read-only dir diagnostic leaked repository path: %s", cause)
			}
			if codeBefore != volumeFileText(t, root, "aoci.code.txt") || baselineBefore != volumeFileText(t, root, ".aoci/baseline.json") {
				t.Fatal("real read-only dir failure must leave Code Volume and Baseline unchanged")
			}
			if receipts := listPendingTransactionJSONs(t, root); len(receipts) != 0 {
				t.Fatalf("zero-write stop must clean up pending recovery receipts, found %v", receipts)
			}

			retried := callVolumeTool(t, session, "aoci_update_entry", request)
			var applied autoResult
			if err := json.Unmarshal([]byte(retried), &applied); err != nil {
				t.Fatalf("decode retry response: %v\n%s", err, retried)
			}
			if applied.Status != autoStatusApplied || applied.Applied != 1 {
				t.Fatalf("same batch must apply after restoring permissions: %s", retried)
			}
		})
	}
}

// TestMCPRemoveEntryFailurePreservesBoundedCASFacts pins tools_remove_volumes.go
// preserving bounded AtomicCASFailureFacts with the truthful localized shell
// when writeRemoveIndex fails.
func TestMCPRemoveEntryFailurePreservesBoundedCASFacts(t *testing.T) {
	const secretPath = "/private/secret/local/path/remove-target.txt"
	const wantFacts = "operation=exchange os_error=32"
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			prevLocale := textassets.ActiveLocale()
			t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })

			root := alignedCodeVolumeRepo(t)
			setRepoLocale(t, root, locale)
			cfg, err := config.LoadBase(root)
			if err != nil {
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
			wantDetail := expectedCASFactsDetail(t, locale, wantFacts)
			if !strings.Contains(raw, wantDetail) {
				t.Fatalf("aoci_remove_entry failure missing %q:\n%s", wantDetail, raw)
			}
			if strings.Contains(raw, "non-localized diagnostic") || strings.Contains(raw, "非本Locale") {
				t.Fatalf("aoci_remove_entry facts branch must use truthful shell, not non-localized fallback wording:\n%s", raw)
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

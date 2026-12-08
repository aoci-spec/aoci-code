package mcptools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/textassets"
)

func listPendingTransactionJSONs(t *testing.T, root string) []string {
	t.Helper()
	txDir := filepath.Join(root, ".aoci", "transactions")
	entries, err := os.ReadDir(txDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			out = append(out, entry.Name())
		}
	}
	return out
}

// Must-Fix 1: >16 MiB Baseline and >16 MiB synthetic Code Volume must both
// settle receiptless post-exchange leftovers in one ordinary aoci_maintain and
// classify receipted transactions identically to b2ebf1f (no fixed 16 MiB cap).
func TestLargeAssetsAbove16MiBSettleAndClassifyNormally(t *testing.T) {
	t.Run("large_baseline_above_16mib", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		basePath := filepath.Join(root, ".aoci", "baseline.json")
		curBase, err := os.ReadFile(basePath)
		if err != nil {
			t.Fatal(err)
		}
		// Pad valid JSON baseline past 16 MiB (17 MiB) with trailing whitespace so it parses cleanly.
		const targetBytes = 17 << 20
		paddedCur := append(append([]byte(nil), curBase...), bytes.Repeat([]byte(" "), targetBytes-len(curBase))...)
		if err := os.WriteFile(basePath, paddedCur, 0o644); err != nil {
			t.Fatal(err)
		}
		// Build a distinct >16 MiB previous baseline snapshot in swap.
		paddedOld := append(append([]byte(nil), curBase...), bytes.Repeat([]byte(" "), targetBytes-len(curBase)+16)...)
		if err := os.WriteFile(basePath+".aoci-cas.swap", paddedOld, 0o644); err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, basePath, sha256HexBytes(paddedOld), sha256HexBytes(paddedCur))

		// 1. Receipted status view (cognitiontxn.Classify) must classify as postimage (no size cap).
		state, actualSHA, err := cognitiontxn.Classify(basePath, sha256HexBytes(paddedOld), sha256HexBytes(paddedCur), false)
		if err != nil || state != cognitiontxn.StatePostimage || actualSHA != sha256HexBytes(paddedCur) {
			t.Fatalf("receipted cognitiontxn.Classify on 17 MiB baseline: state=%q sha=%q err=%v", state, actualSHA, err)
		}

		// 2. Receiptless governance assessment must mark it settleable (not oversize / blocked).
		facts := assessVolumeRepo(t, root)
		if !facts.HasOnlyReceiptlessAtomicWritePending() || !facts.HasOnlySettleableReceiptlessAtomicWritePending() || facts.HasOversizeReceiptlessAtomicWritePending() {
			t.Fatalf("17 MiB baseline leftover must be settleable and not oversize: pending=%v allSettleable=%v oversize=%v",
				facts.HasOnlyReceiptlessAtomicWritePending(), facts.HasOnlySettleableReceiptlessAtomicWritePending(), facts.HasOversizeReceiptlessAtomicWritePending())
		}

		// 3. One ordinary aoci_maintain clears both exchange files without changing baseline bytes.
		client := connectMCPClient(t, root)
		raw := callVolumeTool(t, client, "aoci_maintain", nil)
		res := decodeMaintainResponse(t, raw)
		if res.Status == "blocked" {
			t.Fatalf("ordinary aoci_maintain must clear 17 MiB baseline leftover, got blocked:\n%s", raw)
		}
		for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			if _, err := os.Lstat(basePath + suffix); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed after Maintain, err=%v", suffix, err)
			}
		}
		afterBase, err := os.ReadFile(basePath)
		if err != nil || sha256HexBytes(afterBase) != sha256HexBytes(paddedCur) {
			t.Fatalf("baseline bytes changed during receiptless settle")
		}
	})

	t.Run("large_synthetic_code_volume_above_16mib", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		volPath := filepath.Join(root, "aoci.code.txt")
		// Build a synthetic >16 MiB Code Volume (padded comments after the real section).
		var buf bytes.Buffer
		buf.WriteString(cognition.CodeVolumeMarker + "\n")
		buf.WriteString("===Go sources" + filepath.ToSlash(root) + "/===\n")
		buf.WriteString("main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n")
		padLine := "# " + strings.Repeat("v", 1020) + "\n"
		for buf.Len() < (17 << 20) {
			buf.WriteString(padLine)
		}
		curVol := buf.Bytes()
		oldVol := append(append([]byte(nil), curVol...), []byte("# previous\n")...)
		if err := os.WriteFile(volPath, curVol, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(volPath+".aoci-cas.swap", oldVol, 0o644); err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, volPath, sha256HexBytes(oldVol), sha256HexBytes(curVol))

		// 1. Receipted cognitiontxn.Classify classifies as postimage (no size cap).
		state, actualSHA, err := cognitiontxn.Classify(volPath, sha256HexBytes(oldVol), sha256HexBytes(curVol), false)
		if err != nil || state != cognitiontxn.StatePostimage || actualSHA != sha256HexBytes(curVol) {
			t.Fatalf("receipted cognitiontxn.Classify on 17 MiB Code Volume: state=%q sha=%q err=%v", state, actualSHA, err)
		}

		// 2. Receiptless governance assessment marks it settleable (relative limit allows 17 MiB swap for 17 MiB volume).
		facts := assessVolumeRepo(t, root)
		if !facts.HasOnlySettleableReceiptlessAtomicWritePending() || facts.HasOversizeReceiptlessAtomicWritePending() {
			t.Fatalf("17 MiB Code Volume leftover must be settleable and not oversize: allSettleable=%v oversize=%v",
				facts.HasOnlySettleableReceiptlessAtomicWritePending(), facts.HasOversizeReceiptlessAtomicWritePending())
		}

		// 3. One ordinary aoci_maintain clears the leftovers without changing volume bytes.
		client := connectMCPClient(t, root)
		raw := callVolumeTool(t, client, "aoci_maintain", nil)
		res := decodeMaintainResponse(t, raw)
		if res.Status == "blocked" {
			t.Fatalf("ordinary aoci_maintain must clear 17 MiB Code Volume leftover, got blocked:\n%s", raw)
		}
		for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			if _, err := os.Lstat(volPath + suffix); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed after Maintain, err=%v", suffix, err)
			}
		}
		afterVol, err := os.ReadFile(volPath)
		if err != nil || sha256HexBytes(afterVol) != sha256HexBytes(curVol) {
			t.Fatalf("Code Volume bytes changed during receiptless settle")
		}
	})
}

// Must-Fix 2: fresh write tools (aoci_remove_entry, aoci_update_entry with
// removals, aoci_update_entry with entries) with NO active receipt naming the
// target must use delete-only pre-write settlement and refuse rollback-shaped
// or 10 GB sparse swaps with zero writes and no lingering transaction receipt.
func TestWriteToolsRefuseReceiptlessRollbackAndSparseSwapWithZeroWrites(t *testing.T) {
	shapes := []struct {
		name      string
		sparse10G bool
	}{
		{name: "rollback_shaped_unplanned_swap"},
		{name: "sparse_10gb_regular_swap", sparse10G: true},
	}
	tools := []string{
		"aoci_remove_entry",
		"aoci_update_entry_removals",
		"aoci_update_entry_entries",
	}
	for _, shape := range shapes {
		for _, toolName := range tools {
			t.Run(shape.name+"/"+toolName, func(t *testing.T) {
				root := alignedCodeVolumeRepo(t)
				// Add a second file so we have a real orphan to remove and a real modified file to update.
				writeVolumeTestFile(t, root, "orphan.go", "package main\nfunc orphan() {}\n")
				volPath := filepath.Join(root, "aoci.code.txt")
				volContent := cognition.CodeVolumeMarker + "\n===Go sources" + filepath.ToSlash(root) + "/===\n" +
					"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n" +
					"orphan.go[CD5T]: F:orphan helper | R:- | A:- | S:-\n"
				writeVolumeTestFile(t, root, "aoci.code.txt", volContent)
				cfg, err := config.LoadReadOnly(root)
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
				// Delete orphan.go so remove-entry / removals have a real orphan.
				if err := os.Remove(filepath.Join(root, "orphan.go")); err != nil {
					t.Fatal(err)
				}
				// Modify main.go so entries update has a real source change.
				writeVolumeTestFile(t, root, "main.go", "package main\nfunc main() { println(1) }\n")

				curVol, err := os.ReadFile(volPath)
				if err != nil {
					t.Fatal(err)
				}
				curBase, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
				if err != nil {
					t.Fatal(err)
				}

				// Plant rollback-shaped pair: target == new, swap == unplanned (or 10 GB sparse).
				writeCASIntentFile(t, volPath, sha256HexBytes([]byte("older-version")), sha256HexBytes(curVol))
				swapPath := volPath + ".aoci-cas.swap"
				if shape.sparse10G {
					f, err := os.Create(swapPath)
					if err != nil {
						t.Fatal(err)
					}
					if err := f.Truncate(10 << 30); err != nil {
						_ = f.Close()
						t.Fatal(err)
					}
					if err := f.Close(); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.WriteFile(swapPath, []byte(cognition.CodeVolumeMarker+"\nunplanned capture\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}

				client := connectMCPClient(t, root)
				var raw string
				switch toolName {
				case "aoci_remove_entry":
					raw = callVolumeTool(t, client, "aoci_remove_entry", map[string]any{"path": "code:orphan.go"})
				case "aoci_update_entry_removals":
					raw = callVolumeTool(t, client, "aoci_update_entry", map[string]any{
						"removals": []map[string]any{{"path": "code:orphan.go"}},
					})
				case "aoci_update_entry_entries":
					mainBytes, _ := os.ReadFile(filepath.Join(root, "main.go"))
					raw = callVolumeTool(t, client, "aoci_update_entry", map[string]any{
						"entries": []map[string]any{{
							"path":          "main.go",
							"new_entry":     "main.go[CD9S]: F:run the fixture updated | R:- | A:main | S:Keep execution deterministic",
							"source_sha256": sha256HexBytes(mainBytes),
						}},
					})
				}

				// Must be refused (never applied/succeeded).
				if strings.Contains(raw, `"applied":true`) || strings.Contains(raw, `"status":"applied"`) {
					t.Fatalf("%s/%s must refuse receiptless unsettled swap, got:\n%s", shape.name, toolName, raw)
				}
				if !strings.Contains(raw, "recovery_pending") && !strings.Contains(raw, "pending_atomic_write") && !strings.Contains(raw, "CAS") && !strings.Contains(raw, "blocked") && !strings.Contains(raw, "stopped") {
					t.Fatalf("%s/%s unexpected response:\n%s", shape.name, toolName, raw)
				}

				// Zero writes: Volume and Baseline bytes must be untouched, exchange files intact, no receipt left.
				gotVol, err := os.ReadFile(volPath)
				if err != nil || !bytes.Equal(gotVol, curVol) {
					t.Fatalf("%s/%s modified aoci.code.txt on refusal (len %d -> %d)", shape.name, toolName, len(curVol), len(gotVol))
				}
				gotBase, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
				if err != nil || !bytes.Equal(gotBase, curBase) {
					t.Fatalf("%s/%s modified baseline.json on refusal", shape.name, toolName)
				}
				for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
					if _, err := os.Lstat(volPath + suffix); err != nil {
						t.Fatalf("%s/%s removed exchange file %s on refusal: %v", shape.name, toolName, suffix, err)
					}
				}
				if receipts := listPendingTransactionJSONs(t, root); len(receipts) != 0 {
					t.Fatalf("%s/%s left pending transaction receipt(s) behind on refusal: %v", shape.name, toolName, receipts)
				}
			})
		}
	}
}

// Should-Fix B + Oversize classification: .capture and .exchange-backup are
// surfaced by governance and Overview guards, never orphaned by Maintain, and
// oversize swaps are distinguished from unprovable ones.
func TestGovernanceAndOverviewSurfaceCaptureBackupAndOversizeReason(t *testing.T) {
	t.Run("foreign_exchange_backup_blocks_overview_and_maintain_keeps_intent", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		volPath := filepath.Join(root, "aoci.code.txt")
		curVol, err := os.ReadFile(volPath)
		if err != nil {
			t.Fatal(err)
		}
		oldVol := []byte(cognition.CodeVolumeMarker + "\nprevious\n")
		writeCASIntentFile(t, volPath, sha256HexBytes(oldVol), sha256HexBytes(curVol))
		backupPath := volPath + ".aoci-cas.swap.exchange-backup"
		if err := os.WriteFile(backupPath, oldVol, 0o644); err != nil {
			t.Fatal(err)
		}

		facts := assessVolumeRepo(t, root)
		if runtime.GOOS == "windows" {
			// On Windows the exchange is ReplaceFileW, whose recovery copy is
			// the .exchange-backup: with the intent beside it and the backup
			// holding the expected bytes, this is a genuine post-exchange
			// state, settleable without changing the Volume.
			if !facts.HasOnlyReceiptlessAtomicWritePending() || !facts.HasOnlySettleableReceiptlessAtomicWritePending() {
				t.Fatalf("on Windows a post-exchange .exchange-backup must be pending and settleable: pending=%v settleable=%v",
					facts.HasOnlyReceiptlessAtomicWritePending(), facts.HasOnlySettleableReceiptlessAtomicWritePending())
			}
			return
		}
		if !facts.HasOnlyReceiptlessAtomicWritePending() || facts.HasOnlySettleableReceiptlessAtomicWritePending() {
			t.Fatalf("foreign .exchange-backup must be pending and NOT settleable: pending=%v settleable=%v",
				facts.HasOnlyReceiptlessAtomicWritePending(), facts.HasOnlySettleableReceiptlessAtomicWritePending())
		}
		foundBackup := false
		for _, f := range facts.Findings {
			if f.Target == "aoci.code.txt.aoci-cas.swap.exchange-backup" {
				foundBackup = true
			}
		}
		if !foundBackup {
			t.Fatalf("governance findings must include aoci.code.txt.aoci-cas.swap.exchange-backup, got: %+v", facts.Findings)
		}

		client := connectMCPClient(t, root)
		ovRaw := callVolumeTool(t, client, "aoci_overview", nil)
		if !strings.Contains(ovRaw, `"delivery_mode":"blocked"`) || !strings.Contains(ovRaw, `"fallback_reason":"recovery_pending"`) {
			t.Fatalf("aoci_overview must block on .exchange-backup, got:\n%s", ovRaw)
		}

		mRaw := callVolumeTool(t, client, "aoci_maintain", nil)
		var mRes volumeMaintainResult
		if err := json.Unmarshal([]byte(mRaw), &mRes); err != nil {
			t.Fatalf("decode maintain: %v\n%s", err, mRaw)
		}
		if mRes.Status != "stopped" && mRes.Status != "blocked" {
			t.Fatalf("Maintain must stop/block on foreign .exchange-backup, got:\n%s", mRaw)
		}
		if !strings.Contains(mRaw, `"next_required_action":"blocked"`) {
			t.Fatalf("Maintain governance must stay blocked on foreign .exchange-backup, got:\n%s", mRaw)
		}
		if _, err := os.Lstat(volPath + ".aoci-cas.intent"); err != nil {
			t.Fatalf("Maintain must NOT delete intent while leaving .exchange-backup behind: %v", err)
		}
		if _, err := os.Lstat(backupPath); err != nil {
			t.Fatalf("Maintain must keep .exchange-backup intact: %v", err)
		}
	})

	t.Run("oversize_swap_distinguished_from_unprovable_in_facts", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		volPath := filepath.Join(root, "aoci.code.txt")
		curVol, err := os.ReadFile(volPath)
		if err != nil {
			t.Fatal(err)
		}
		swapPath := volPath + ".aoci-cas.swap"
		f, err := os.Create(swapPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(17 << 20); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
		writeCASIntentFile(t, volPath, sha256HexBytes(bytes.Repeat([]byte{0}, 17<<20)), sha256HexBytes(curVol))

		facts := assessVolumeRepo(t, root)
		if !facts.HasOversizeReceiptlessAtomicWritePending() || !facts.IsReceiptlessAtomicWriteTargetOversize("aoci.code.txt.aoci-cas.swap") {
			t.Fatalf("17 MiB swap beside tiny volume must be flagged oversize: hasOversize=%v targetOversize=%v",
				facts.HasOversizeReceiptlessAtomicWritePending(), facts.IsReceiptlessAtomicWriteTargetOversize("aoci.code.txt.aoci-cas.swap"))
		}
		if facts.IsReceiptlessAtomicWriteTargetOversize("aoci.code.txt.aoci-cas.intent") {
			t.Fatalf("normal-sized companion intent must NOT be flagged oversize")
		}
		if !facts.IsReceiptlessAtomicWriteTargetOversizeCompanion("aoci.code.txt.aoci-cas.intent") {
			t.Fatalf("normal-sized companion intent beside oversize swap must be flagged oversize companion")
		}
	})

	t.Run("oversize_intent_distinguished_from_small_swap_in_facts", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		volPath := filepath.Join(root, "aoci.code.txt")
		if err := os.WriteFile(volPath+".aoci-cas.intent", bytes.Repeat([]byte("a"), 5<<10), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(volPath+".aoci-cas.swap", []byte("small swap\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		facts := assessVolumeRepo(t, root)
		if !facts.HasOversizeReceiptlessAtomicWritePending() || !facts.IsReceiptlessAtomicWriteTargetOversize("aoci.code.txt.aoci-cas.intent") {
			t.Fatalf("5 KiB intent must be flagged oversize")
		}
		if facts.IsReceiptlessAtomicWriteTargetOversize("aoci.code.txt.aoci-cas.swap") {
			t.Fatalf("small companion swap must NOT be flagged oversize")
		}
		if !facts.IsReceiptlessAtomicWriteTargetOversizeCompanion("aoci.code.txt.aoci-cas.swap") {
			t.Fatalf("small companion swap beside oversize intent must be flagged oversize companion")
		}
	})
}

func TestPendingAtomicWriteRefusalLocalizedAndSafeRepairAction(t *testing.T) {
	for _, tc := range []struct {
		locale       string
		wantSubstr   string
		forbidSubstr string
	}{
		{locale: textassets.DefaultLocale, wantSubstr: "Do not resubmit this batch", forbidSubstr: "resubmit the same complete batch"},
		{locale: textassets.LegacyLocale, wantSubstr: "不要重提该批次", forbidSubstr: "重新提交同一完整批次"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			prev := textassets.ActiveLocale()
			t.Cleanup(func() { _ = textassets.SetActiveLocale(prev) })
			if err := textassets.SetActiveLocale(tc.locale); err != nil {
				t.Fatal(err)
			}

			root := alignedCodeVolumeRepo(t)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Locale = tc.locale
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			writeVolumeTestFile(t, root, "main.go", "package main\nfunc main() { println(42) }\n")
			volPath := filepath.Join(root, "aoci.code.txt")
			curVol, err := os.ReadFile(volPath)
			if err != nil {
				t.Fatal(err)
			}
			writeCASIntentFile(t, volPath, sha256HexBytes([]byte("older-version")), sha256HexBytes(curVol))
			if err := os.WriteFile(volPath+".aoci-cas.swap", []byte(cognition.CodeVolumeMarker+"\nunplanned capture\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			client := connectMCPClient(t, root)
			mainBytes, _ := os.ReadFile(filepath.Join(root, "main.go"))
			raw := callVolumeTool(t, client, "aoci_update_entry", map[string]any{
				"entries": []map[string]any{{
					"path":          "main.go",
					"new_entry":     "main.go[CD9S]: F:run the fixture updated | R:- | A:main | S:Keep execution deterministic",
					"source_sha256": sha256HexBytes(mainBytes),
				}},
			})
			var res struct {
				Status     string `json:"status"`
				NextAction string `json:"next_action"`
				Findings   []struct {
					Cause            string `json:"cause"`
					SafeRepairAction string `json:"safe_repair_action"`
				} `json:"findings"`
			}
			if err := json.Unmarshal([]byte(raw), &res); err != nil {
				t.Fatalf("parse response: %v\n%s", err, raw)
			}
			if res.Status != "stopped" || len(res.Findings) == 0 {
				t.Fatalf("expected stopped with findings, got:\n%s", raw)
			}
			wantGuide := "aoci index agent guide --agent <host> --json"
			if tc.locale == textassets.LegacyLocale {
				wantGuide = "aoci index agent guide --agent <宿主名> --json"
			}
			for _, field := range []string{res.NextAction, res.Findings[0].SafeRepairAction} {
				if strings.Contains(field, tc.forbidSubstr) {
					t.Fatalf("pending_atomic_write refusal must not advise %q: got %q", tc.forbidSubstr, field)
				}
				if !strings.Contains(field, tc.wantSubstr) || !strings.Contains(field, "aoci_maintain") || !strings.Contains(field, wantGuide) {
					t.Fatalf("pending_atomic_write guidance missing expected next steps (%q / %q): got %q", tc.wantSubstr, wantGuide, field)
				}
			}
			if !strings.Contains(res.Findings[0].Cause, "pending_atomic_write") || !strings.Contains(res.Findings[0].Cause, "aoci_maintain") {
				t.Fatalf("cause must carry pending_atomic_write and next step: got %q", res.Findings[0].Cause)
			}
		})
	}
}

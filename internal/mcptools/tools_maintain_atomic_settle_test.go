package mcptools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

func alignedCodeVolumeRepo(t *testing.T) string {
	t.Helper()
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "aoci.code.txt", cognition.CodeVolumeMarker+"\n===Go sources"+filepath.ToSlash(root)+"/===\n"+
		"main.go[CD9S]: F:run the fixture | R:- | A:main | S:Keep execution deterministic\n")
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	return root
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeCASIntentFile(t *testing.T, targetPath, expectedSHA, newSHA string) {
	t.Helper()
	raw, err := json.Marshal(struct {
		Target         string `json:"target"`
		ExpectedSHA256 string `json:"expected_sha256"`
		NewSHA256      string `json:"new_sha256"`
	}{
		Target:         filepath.Base(targetPath),
		ExpectedSHA256: expectedSHA,
		NewSHA256:      newSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetPath+".aoci-cas.intent", raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func decodeMaintainResponse(t *testing.T, raw string) volumeMaintainResult {
	t.Helper()
	var res volumeMaintainResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		t.Fatalf("decode maintain response: %v\n%s", err, raw)
	}
	return res
}

// Every asset listed by GuardedAtomicWritePaths — including .aoci/baseline.json —
// must block aoci_overview when an unsettled .aoci-cas.{intent,swap} file sits
// beside it even with no transaction receipt under .aoci/transactions.
func TestOverviewBlocksOnPendingAtomicWriteForAllGuardedAssets(t *testing.T) {
	cases := []string{
		"aoci.txt.aoci-cas.intent",
		"aoci.txt.aoci-cas.swap",
		"aoci.meta.txt.aoci-cas.intent",
		"aoci.meta.txt.aoci-cas.swap",
		"aoci.code.txt.aoci-cas.intent",
		"aoci.code.txt.aoci-cas.swap",
		".aoci/baseline.json.aoci-cas.intent",
		".aoci/baseline.json.aoci-cas.swap",
	}
	for _, rel := range cases {
		t.Run(rel, func(t *testing.T) {
			root := alignedCodeVolumeRepo(t)
			client := connectMCPClient(t, root)
			cleanOv := callVolumeTool(t, client, "aoci_overview", nil)
			if strings.Contains(cleanOv, `"delivery_mode":"blocked"`) || strings.Contains(cleanOv, "cognition_snapshot_unavailable") {
				t.Fatalf("clean repo must deliver overview before planting %s, got:\n%s", rel, cleanOv)
			}
			writeVolumeTestFile(t, root, rel, `{"target":"x"}`)
			raw := callVolumeTool(t, client, "aoci_overview", nil)
			if !strings.Contains(raw, `"delivery_mode":"blocked"`) || !strings.Contains(raw, `"fallback_reason":"recovery_pending"`) {
				t.Fatalf("aoci_overview must block with recovery_pending on %s without a receipt, got:\n%s", rel, raw)
			}
			headerRaw := callVolumeTool(t, client, "aoci_header", nil)
			if !strings.Contains(headerRaw, "cognition_snapshot_unavailable") {
				t.Fatalf("aoci_header must fail with cognition_snapshot_unavailable on %s, got:\n%s", rel, headerRaw)
			}
		})
	}
}

// No-argument aoci_maintain must settle all 4 content-proven receiptless CAS
// exchange states (S2 Volume intent-only, S5 pre-exchange intent+swap, S6
// post-exchange intent+swap, S7 Baseline intent-only, plus Root/Meta) in one
// call and emit authoring candidates normally, while S8 mixed settles the
// provable file and keeps the unprovable swap blocked.
func TestMaintainSettlesReceiptlessProvableAtomicExchangesInOneCall(t *testing.T) {
	t.Run("S2_volume_intent_only", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		codePath := filepath.Join(root, "aoci.code.txt")
		codeBytes, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("a", 64))
		writeVolumeTestFile(t, root, "extra.go", "package main\nfunc Extra() {}\n")

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if res.Status != autoStatusRepairRequired || res.Result != volumegovernance.ResultAuthoringRequired || len(res.Candidates) != 1 || res.Candidates[0].Path != "extra.go" {
			t.Fatalf("S2 must settle and emit extra.go in one Maintain call: %+v", res)
		}
		if _, err := os.Lstat(codePath + ".aoci-cas.intent"); !os.IsNotExist(err) {
			t.Fatalf("S2 intent must be cleared, err=%v", err)
		}
	})

	t.Run("S5_pre_exchange_intent_and_swap", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		codePath := filepath.Join(root, "aoci.code.txt")
		preBytes, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		postBytes := append(append([]byte{}, preBytes...), []byte("# unused\n")...)
		if err := os.WriteFile(codePath+".aoci-cas.swap", postBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, codePath, sha256HexBytes(preBytes), sha256HexBytes(postBytes))
		writeVolumeTestFile(t, root, "extra.go", "package main\nfunc Extra() {}\n")

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if res.Status != autoStatusRepairRequired || res.Result != volumegovernance.ResultAuthoringRequired || len(res.Candidates) != 1 {
			t.Fatalf("S5 must roll back exchange and emit candidates in one call: %+v", res)
		}
		got, _ := os.ReadFile(codePath)
		if string(got) != string(preBytes) {
			t.Fatalf("S5 target must remain at preimage")
		}
		for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			if _, err := os.Lstat(codePath + suffix); !os.IsNotExist(err) {
				t.Fatalf("S5 %s survived Maintain", suffix)
			}
		}
	})

	t.Run("S6_post_exchange_intent_and_swap", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		codePath := filepath.Join(root, "aoci.code.txt")
		postBytes, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		preBytes := []byte(cognition.CodeVolumeMarker + "\n===Go sources" + filepath.ToSlash(root) + "/===\n")
		if err := os.WriteFile(codePath+".aoci-cas.swap", preBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, codePath, sha256HexBytes(preBytes), sha256HexBytes(postBytes))
		writeVolumeTestFile(t, root, "extra.go", "package main\nfunc Extra() {}\n")

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if res.Status != autoStatusRepairRequired || res.Result != volumegovernance.ResultAuthoringRequired || len(res.Candidates) != 1 {
			t.Fatalf("S6 must settle post-exchange pair and emit candidates in one call: %+v", res)
		}
		got, _ := os.ReadFile(codePath)
		if string(got) != string(postBytes) {
			t.Fatalf("S6 target must keep postimage")
		}
		for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			if _, err := os.Lstat(codePath + suffix); !os.IsNotExist(err) {
				t.Fatalf("S6 %s survived Maintain", suffix)
			}
		}
	})

	t.Run("S7_baseline_intent_only", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		blPath := filepath.Join(root, ".aoci", "baseline.json")
		blBytes, err := os.ReadFile(blPath)
		if err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, blPath, sha256HexBytes(blBytes), strings.Repeat("b", 64))
		writeVolumeTestFile(t, root, "extra.go", "package main\nfunc Extra() {}\n")

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if res.Status != autoStatusRepairRequired || res.Result != volumegovernance.ResultAuthoringRequired || len(res.Candidates) != 1 {
			t.Fatalf("S7 baseline intent must settle in one call: %+v", res)
		}
		if _, err := os.Lstat(blPath + ".aoci-cas.intent"); !os.IsNotExist(err) {
			t.Fatalf("S7 baseline intent survived Maintain")
		}
	})

	t.Run("root_and_meta_intents", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		for _, rel := range []string{"aoci.txt", "aoci.meta.txt"} {
			full := filepath.Join(root, rel)
			b, err := os.ReadFile(full)
			if err != nil {
				t.Fatal(err)
			}
			writeCASIntentFile(t, full, sha256HexBytes(b), strings.Repeat("c", 64))
		}
		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if !res.Aligned || res.Result != volumegovernance.ResultAligned {
			t.Fatalf("Root and Meta provable intents must settle and align: %+v", res)
		}
		for _, rel := range []string{"aoci.txt.aoci-cas.intent", "aoci.meta.txt.aoci-cas.intent"} {
			if _, err := os.Lstat(filepath.Join(root, rel)); !os.IsNotExist(err) {
				t.Fatalf("%s survived Maintain", rel)
			}
		}
	})

	t.Run("S8_mixed_root_provable_meta_unprovable", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		rootPath := filepath.Join(root, "aoci.txt")
		rootBytes, err := os.ReadFile(rootPath)
		if err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, rootPath, sha256HexBytes(rootBytes), strings.Repeat("d", 64))
		metaSwap := filepath.Join(root, "aoci.meta.txt.aoci-cas.swap")
		if err := os.WriteFile(metaSwap, []byte("orphan swap bytes"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if res.Status != autoStatusStopped || res.Result != volumegovernance.ResultBlocked || res.NextAction != machinecontract.MaintainActionClosePendingRecovery {
			t.Fatalf("S8 mixed must remain blocked with close_pending_recovery: %+v", res)
		}
		if _, err := os.Lstat(rootPath + ".aoci-cas.intent"); !os.IsNotExist(err) {
			t.Fatalf("S8 provable Root intent must still be cleared")
		}
		if _, err := os.Lstat(metaSwap); err != nil {
			t.Fatalf("S8 unprovable Meta swap must stay untouched: %v", err)
		}
	})
}

// Unprovable exchange files (S3 swap-only, S4 garbage intent+swap) must stay
// untouched and Maintain must stop with close_pending_recovery + Guide command
// rather than looping agents back to aoci_maintain.
func TestMaintainKeepsUnprovableAtomicExchangesBlockedWithoutLooping(t *testing.T) {
	cases := []struct {
		name  string
		plant func(t *testing.T, root string) []string
	}{
		{
			name: "S3_swap_only",
			plant: func(t *testing.T, root string) []string {
				swap := filepath.Join(root, "aoci.code.txt.aoci-cas.swap")
				if err := os.WriteFile(swap, []byte("swap only"), 0o644); err != nil {
					t.Fatal(err)
				}
				return []string{swap}
			},
		},
		{
			name: "S4_garbage_intent_and_swap",
			plant: func(t *testing.T, root string) []string {
				intent := filepath.Join(root, "aoci.code.txt.aoci-cas.intent")
				swap := filepath.Join(root, "aoci.code.txt.aoci-cas.swap")
				if err := os.WriteFile(intent, []byte("{not valid json"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(swap, []byte("unmatched swap"), 0o644); err != nil {
					t.Fatal(err)
				}
				return []string{intent, swap}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := alignedCodeVolumeRepo(t)
			planted := tc.plant(t, root)
			res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
			if res.Status != autoStatusStopped || res.Result != volumegovernance.ResultBlocked || res.Aligned {
				t.Fatalf("%s must stay stopped/blocked: %+v", tc.name, res)
			}
			if res.NextAction != machinecontract.MaintainActionClosePendingRecovery {
				t.Fatalf("%s Maintain next_action = %q, want %q (must not loop maintain)",
					tc.name, res.NextAction, machinecontract.MaintainActionClosePendingRecovery)
			}
			hasGuide := false
			for _, cmd := range res.NextCommands {
				if strings.Contains(cmd, "index agent guide") {
					hasGuide = true
				}
			}
			if !hasGuide {
				t.Fatalf("%s Maintain next_commands must include index agent guide: %+v", tc.name, res.NextCommands)
			}
			for _, p := range planted {
				if _, err := os.Lstat(p); err != nil {
					t.Fatalf("%s must leave %s untouched: %v", tc.name, p, err)
				}
			}
		})
	}
}

// Settlement must never touch an exchange while a live writer holds the index
// lock, nor while any transaction receipt is pending (either before or after
// acquiring the lock).
func TestMaintainSettleRespectsIndexLockAndPendingReceipts(t *testing.T) {
	t.Run("live_writer_holds_index_lock", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		codePath := filepath.Join(root, "aoci.code.txt")
		codeBytes, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("e", 64))

		// Simulate a live writer holding the repository index lock.
		liveLock, err := afs.AcquireIndexLock(root)
		if err != nil {
			t.Fatal(err)
		}
		defer liveLock.Release()

		lockChecked := false
		origLock := acquireMaintainSettleLock
		acquireMaintainSettleLock = func(r string) (*afs.Lock, error) {
			lockChecked = true
			return nil, afs.ErrLockTimeout
		}
		t.Cleanup(func() { acquireMaintainSettleLock = origLock })

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if !lockChecked {
			t.Fatalf("settleReceiptlessAtomicExchanges must acquire the index lock before settling")
		}
		if res.Status != autoStatusStopped || res.Result != volumegovernance.ResultBlocked {
			t.Fatalf("held lock must leave Maintain blocked: %+v", res)
		}
		if _, err := os.Lstat(codePath + ".aoci-cas.intent"); err != nil {
			t.Fatalf("held lock must leave in-flight CAS intent untouched: %v", err)
		}
	})

	t.Run("pending_receipt_blocks_outer_check", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		codePath := filepath.Join(root, "aoci.code.txt")
		codeBytes, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("f", 64))
		writeVolumeTestFile(t, root, ".aoci/transactions/remove-deadbeef.json", "{}\n")

		// Q03: when a transaction receipt is pending, the lock-free pre-check
		// must return before acquiring the repository index lock so Maintain
		// never queues behind a live writer owning that receipt.
		lockCalled := false
		origLock := acquireMaintainSettleLock
		acquireMaintainSettleLock = func(r string) (*afs.Lock, error) {
			lockCalled = true
			return origLock(r)
		}
		t.Cleanup(func() { acquireMaintainSettleLock = origLock })

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if lockCalled {
			t.Fatalf("Q03: pending receipt must short-circuit before acquiring the index lock")
		}
		if res.Status != autoStatusStopped || res.Result != volumegovernance.ResultBlocked || res.NextAction != machinecontract.MaintainActionClosePendingRecovery {
			t.Fatalf("pending receipt must keep Maintain blocked: %+v", res)
		}
		if _, err := os.Lstat(codePath + ".aoci-cas.intent"); err != nil {
			t.Fatalf("pending receipt must prevent receiptless settlement: %v", err)
		}
	})

	t.Run("receipt_arriving_before_lock_blocks_under_lock_recheck", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		codePath := filepath.Join(root, "aoci.code.txt")
		codeBytes, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("1", 64))

		origHook := beforeMaintainSettleLock
		beforeMaintainSettleLock = func(r string) {
			_ = os.MkdirAll(filepath.Join(r, ".aoci", "transactions"), 0o755)
			_ = os.WriteFile(filepath.Join(r, ".aoci", "transactions", "remove-race1234.json"), []byte("{}\n"), 0o644)
		}
		t.Cleanup(func() { beforeMaintainSettleLock = origHook })

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if res.Status != autoStatusStopped || res.Result != volumegovernance.ResultBlocked {
			t.Fatalf("receipt planted before lock must stop settlement on under-lock recheck: %+v", res)
		}
		if _, err := os.Lstat(codePath + ".aoci-cas.intent"); err != nil {
			t.Fatalf("under-lock receipt recheck must preserve CAS intent: %v", err)
		}
	})
}

// Only ordinary Volumes v1 Maintain (no arguments, scope=code, scope=all)
// settles provable receiptless exchanges and emits a Ledger trace; explicit
// scope=database (read-only contract), intent=cognition_optimization, batch_id,
// invalid arguments, and Legacy repositories perform zero settlement writes.
func TestMaintainSettlesOnlyOnOrdinaryVolumesEntryPointsAndLogsLedger(t *testing.T) {
	readSettleLedgerEvents := func(t *testing.T, root string) []ledger.Event {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, ".aoci", "ledger.jsonl"))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var out []ledger.Event
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var ev ledger.Event
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("unmarshal ledger line: %v\n%s", err, line)
			}
			if ev.Op == "maintain_settle_atomic_exchange" {
				if strings.Contains(line, "aoci.code.txt") || strings.Contains(line, "baseline.json") || strings.Contains(line, "aoci.txt") {
					t.Fatalf("settle ledger event must not record asset paths or content: %s", line)
				}
				out = append(out, ev)
			}
		}
		return out
	}

	enableLedger := func(t *testing.T, root string) {
		t.Helper()
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		cfg.LedgerEnabled = true
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("invalid_args_write_nothing", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		enableLedger(t, root)
		codePath := filepath.Join(root, "aoci.code.txt")
		codeBytes, _ := os.ReadFile(codePath)
		writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("2", 64))

		raw := callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", map[string]any{"batch_id": strings.Repeat("a", 64), "scope": "code"})
		if !strings.Contains(raw, "maintain_batch_id_takes_no_scope") {
			t.Fatalf("expected maintain_batch_id_takes_no_scope, got: %s", raw)
		}
		if _, err := os.Lstat(codePath + ".aoci-cas.intent"); err != nil {
			t.Fatalf("invalid Maintain args must not settle CAS files: %v", err)
		}
		if evs := readSettleLedgerEvents(t, root); len(evs) != 0 {
			t.Fatalf("invalid args must not log settle ledger events: %+v", evs)
		}
	})

	// Ordinary entry points MUST settle and log exactly one ledger event.
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{name: "no_arg", args: nil},
		{name: "scope_code", args: map[string]any{"scope": "code"}},
		{name: "scope_all", args: map[string]any{"scope": "all"}},
	} {
		t.Run("settles_"+tc.name, func(t *testing.T) {
			root := alignedCodeVolumeRepo(t)
			enableLedger(t, root)
			codePath := filepath.Join(root, "aoci.code.txt")
			preBytes, _ := os.ReadFile(codePath)
			postBytes := append(append([]byte{}, preBytes...), []byte("# unused\n")...)
			if err := os.WriteFile(codePath+".aoci-cas.swap", postBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			writeCASIntentFile(t, codePath, sha256HexBytes(preBytes), sha256HexBytes(postBytes))

			_ = callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", tc.args)
			for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
				if _, err := os.Lstat(codePath + suffix); !os.IsNotExist(err) {
					t.Fatalf("%s must settle %s, err=%v", tc.name, suffix, err)
				}
			}
			evs := readSettleLedgerEvents(t, root)
			if len(evs) != 1 || evs[0].Result != ledger.ResultOK || evs[0].PathsCount != 2 || evs[0].SchemaVersion != ledger.EventSchemaVersion {
				t.Fatalf("%s expected 1 ledger settle event with paths_count=2, got: %+v", tc.name, evs)
			}
		})
	}

	// Non-ordinary entry points MUST NOT settle (spec read-only for scope=database;
	// optimization and batch_id do not settle either).
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{name: "scope_database", args: map[string]any{"scope": "database"}},
		{name: "intent_cognition_optimization", args: map[string]any{"intent": "cognition_optimization"}},
		{name: "batch_id", args: map[string]any{"batch_id": strings.Repeat("b", 64)}},
	} {
		t.Run("must_not_settle_"+tc.name, func(t *testing.T) {
			root := alignedCodeVolumeRepo(t)
			enableLedger(t, root)
			codePath := filepath.Join(root, "aoci.code.txt")
			codeBytes, _ := os.ReadFile(codePath)
			writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("3", 64))

			_ = callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", tc.args)
			if _, err := os.Lstat(codePath + ".aoci-cas.intent"); err != nil {
				t.Fatalf("%s must NOT settle receiptless CAS intent, err=%v", tc.name, err)
			}
			if evs := readSettleLedgerEvents(t, root); len(evs) != 0 {
				t.Fatalf("%s must NOT emit settle ledger events: %+v", tc.name, evs)
			}
		})
	}

	// Q02: Legacy layout Maintain is read-only and must NEVER settle CAS leftovers.
	t.Run("Q02_legacy_layout_never_settles", func(t *testing.T) {
		root := t.TempDir()
		writeVolumeTestFile(t, root, "main.go", "package main\nfunc main() {}\n")
		writeVolumeTestFile(t, root, "aoci.txt", "#AOCI-INDEX-HEADER: 1\n#Project: legacy\n#Tags: C=Code D=Domain 7=High S=Small\n\n===root/===\nmain.go[CD7S]: F:main | R:- | A:main | S:-\n")
		cfg := config.DefaultConfig()
		cfg.LedgerEnabled = true
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		snap, _, err := baseline.Snapshot(root, cfg.WalkOptions())
		if err != nil {
			t.Fatal(err)
		}
		if err := baseline.Save(root, baseline.NewBaseline(snap)); err != nil {
			t.Fatal(err)
		}
		legacyIdx := filepath.Join(root, "aoci.txt")
		idxBytes, _ := os.ReadFile(legacyIdx)
		writeCASIntentFile(t, legacyIdx, sha256HexBytes(idxBytes), strings.Repeat("4", 64))
		blPath := filepath.Join(root, ".aoci", "baseline.json")
		blBytes, _ := os.ReadFile(blPath)
		writeCASIntentFile(t, blPath, sha256HexBytes(blBytes), strings.Repeat("5", 64))

		_ = callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil)
		for _, p := range []string{legacyIdx + ".aoci-cas.intent", blPath + ".aoci-cas.intent"} {
			if _, err := os.Lstat(p); err != nil {
				t.Fatalf("Q02: Legacy layout Maintain must not settle %s: %v", p, err)
			}
		}
	})

	// Should-Fix c: argument dispatch preserves 4fb0106 precedence on Legacy,
	// broken Root, and uninitialized repos (no early validateMaintainDispatchArgs).
	t.Run("arg_dispatch_order_matches_4fb0106", func(t *testing.T) {
		// Uninitialized repo
		uninit := t.TempDir()
		for _, scope := range []string{"database", "all"} {
			raw := callVolumeTool(t, connectMCPClient(t, uninit), "aoci_maintain", map[string]any{"intent": "cognition_optimization", "scope": scope})
			if !strings.Contains(raw, "[not_initialized]") {
				t.Fatalf("uninit optimization scope=%s got %q, want [not_initialized]", scope, raw)
			}
		}
		// Broken Volumes Root
		broken := alignedCodeVolumeRepo(t)
		writeVolumeTestFile(t, broken, "aoci.txt", "#AOCI-ROOT-MANIFEST: 1\n#Format-Version: cognition-volumes/v1\ngarbage line\n")
		for _, scope := range []string{"database", "all"} {
			raw := callVolumeTool(t, connectMCPClient(t, broken), "aoci_maintain", map[string]any{"intent": "cognition_optimization", "scope": scope})
			if !strings.Contains(raw, "[index_invalid]") {
				t.Fatalf("broken root optimization scope=%s got %q, want [index_invalid]", scope, raw)
			}
		}
		// Legacy layout
		legacy := t.TempDir()
		writeVolumeTestFile(t, legacy, "main.go", "package main\n")
		writeVolumeTestFile(t, legacy, "aoci.txt", "#AOCI-INDEX-HEADER: 1\n#Project: legacy\n#Tags: C=Code D=Domain 7=High S=Small\n\n===root/===\nmain.go[CD7S]: F:main | R:- | A:main | S:-\n")
		if err := config.Save(legacy, config.DefaultConfig()); err != nil {
			t.Fatal(err)
		}
		for _, scope := range []string{"database", "all"} {
			raw := callVolumeTool(t, connectMCPClient(t, legacy), "aoci_maintain", map[string]any{"intent": "cognition_optimization", "scope": scope})
			if !strings.Contains(raw, "cognition_optimization_requires_volumes_v1") {
				t.Fatalf("legacy optimization scope=%s got %q, want cognition_optimization_requires_volumes_v1", scope, raw)
			}
		}
	})
}

// Property test (Must-Fix 1): across every planted receiptless CAS shape and
// every guarded asset (Root, Meta, Code Volume, .aoci/baseline.json), no
// aoci_maintain entry point may ever alter any guarded asset's SHA-256 digest.
// Receiptless settlement may only delete exchange files; shapes whose CAS
// recovery would replace the target (such as S9: target==new with unrelated
// swap bytes) must stay blocked with all assets and exchange files untouched.
func TestMaintainReceiptlessSettleNeverChangesAnyGuardedAssetBytes(t *testing.T) {
	guardedRels := []string{"aoci.txt", "aoci.meta.txt", "aoci.code.txt", ".aoci/baseline.json"}
	snapshotDigests := func(t *testing.T, root string) map[string]string {
		t.Helper()
		digests := make(map[string]string, len(guardedRels))
		for _, rel := range guardedRels {
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			digests[rel] = sha256HexBytes(b)
		}
		return digests
	}

	type shape struct {
		name          string
		plant         func(t *testing.T, root string)
		wantBlocked   bool
		wantFilesKept []string
		wantFilesGone []string
	}

	plantS9 := func(rel string, includeTargetField bool) shape {
		label := "S9_target_eq_new_unrelated_swap_" + strings.NewReplacer("/", "_", ".", "_").Replace(rel)
		if !includeTargetField {
			label += "_no_target_field"
		}
		return shape{
			name:        label,
			wantBlocked: true,
			wantFilesKept: []string{
				rel + ".aoci-cas.intent",
				rel + ".aoci-cas.swap",
			},
			plant: func(t *testing.T, root string) {
				full := filepath.Join(root, filepath.FromSlash(rel))
				cur, err := os.ReadFile(full)
				if err != nil {
					t.Fatal(err)
				}
				intentObj := map[string]string{
					"expected_sha256": sha256HexBytes([]byte("something else")),
					"new_sha256":      sha256HexBytes(cur),
				}
				if includeTargetField {
					intentObj["target"] = filepath.Base(full)
				}
				raw, err := json.Marshal(intentObj)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full+".aoci-cas.intent", raw, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full+".aoci-cas.swap", []byte("#AOCI-CODE-VOLUME: 1\nan unplanned capture\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		}
	}

	shapes := []shape{
		{
			name:          "S2_code_intent_only",
			wantBlocked:   false,
			wantFilesGone: []string{"aoci.code.txt.aoci-cas.intent"},
			plant: func(t *testing.T, root string) {
				full := filepath.Join(root, "aoci.code.txt")
				b, _ := os.ReadFile(full)
				writeCASIntentFile(t, full, sha256HexBytes(b), strings.Repeat("a", 64))
			},
		},
		{
			name:          "S5_code_pre_exchange",
			wantBlocked:   false,
			wantFilesGone: []string{"aoci.code.txt.aoci-cas.intent", "aoci.code.txt.aoci-cas.swap"},
			plant: func(t *testing.T, root string) {
				full := filepath.Join(root, "aoci.code.txt")
				pre, _ := os.ReadFile(full)
				post := append(append([]byte{}, pre...), []byte("# next\n")...)
				_ = os.WriteFile(full+".aoci-cas.swap", post, 0o644)
				writeCASIntentFile(t, full, sha256HexBytes(pre), sha256HexBytes(post))
			},
		},
		{
			name:          "S6_code_post_exchange",
			wantBlocked:   false,
			wantFilesGone: []string{"aoci.code.txt.aoci-cas.intent", "aoci.code.txt.aoci-cas.swap"},
			plant: func(t *testing.T, root string) {
				full := filepath.Join(root, "aoci.code.txt")
				post, _ := os.ReadFile(full)
				pre := []byte("prior bytes\n")
				_ = os.WriteFile(full+".aoci-cas.swap", pre, 0o644)
				writeCASIntentFile(t, full, sha256HexBytes(pre), sha256HexBytes(post))
			},
		},
		{
			name:          "S7_baseline_intent_only",
			wantBlocked:   false,
			wantFilesGone: []string{".aoci/baseline.json.aoci-cas.intent"},
			plant: func(t *testing.T, root string) {
				full := filepath.Join(root, ".aoci", "baseline.json")
				b, _ := os.ReadFile(full)
				writeCASIntentFile(t, full, sha256HexBytes(b), strings.Repeat("b", 64))
			},
		},
		{
			name:          "S3_code_swap_only",
			wantBlocked:   true,
			wantFilesKept: []string{"aoci.code.txt.aoci-cas.swap"},
			plant: func(t *testing.T, root string) {
				_ = os.WriteFile(filepath.Join(root, "aoci.code.txt.aoci-cas.swap"), []byte("swap only"), 0o644)
			},
		},
		{
			name:          "S4_corrupt_intent_and_swap",
			wantBlocked:   true,
			wantFilesKept: []string{"aoci.code.txt.aoci-cas.intent", "aoci.code.txt.aoci-cas.swap"},
			plant: func(t *testing.T, root string) {
				_ = os.WriteFile(filepath.Join(root, "aoci.code.txt.aoci-cas.intent"), []byte("{corrupt"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "aoci.code.txt.aoci-cas.swap"), []byte("swap bytes"), 0o644)
			},
		},
		{
			name:          "both_unplanned",
			wantBlocked:   true,
			wantFilesKept: []string{"aoci.code.txt.aoci-cas.intent", "aoci.code.txt.aoci-cas.swap"},
			plant: func(t *testing.T, root string) {
				full := filepath.Join(root, "aoci.code.txt")
				writeCASIntentFile(t, full, strings.Repeat("1", 64), strings.Repeat("2", 64))
				_ = os.WriteFile(full+".aoci-cas.swap", []byte("unplanned swap"), 0o644)
			},
		},
		plantS9("aoci.code.txt", true),
		plantS9("aoci.code.txt", false),
		plantS9("aoci.txt", true),
		plantS9("aoci.meta.txt", true),
		plantS9(".aoci/baseline.json", true),
		{
			name:          "S8_mixed_provable_root_and_S9_code",
			wantBlocked:   true,
			wantFilesGone: []string{"aoci.txt.aoci-cas.intent"},
			wantFilesKept: []string{"aoci.code.txt.aoci-cas.intent", "aoci.code.txt.aoci-cas.swap"},
			plant: func(t *testing.T, root string) {
				rf := filepath.Join(root, "aoci.txt")
				rb, _ := os.ReadFile(rf)
				writeCASIntentFile(t, rf, sha256HexBytes(rb), strings.Repeat("d", 64))
				cf := filepath.Join(root, "aoci.code.txt")
				cb, _ := os.ReadFile(cf)
				writeCASIntentFile(t, cf, sha256HexBytes([]byte("other")), sha256HexBytes(cb))
				_ = os.WriteFile(cf+".aoci-cas.swap", []byte("unplanned capture\n"), 0o644)
			},
		},
	}

	entries := []struct {
		name     string
		args     map[string]any
		ordinary bool
	}{
		{"no_arg", nil, true},
		{"scope_code", map[string]any{"scope": "code"}, true},
		{"scope_all", map[string]any{"scope": "all"}, true},
		{"scope_database", map[string]any{"scope": "database"}, false},
	}

	for _, sh := range shapes {
		for _, entry := range entries {
			t.Run(sh.name+"__"+entry.name, func(t *testing.T) {
				root := alignedCodeVolumeRepo(t)
				sh.plant(t, root)
				before := snapshotDigests(t, root)

				raw := callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", entry.args)
				after := snapshotDigests(t, root)
				for _, rel := range guardedRels {
					if before[rel] != after[rel] {
						t.Fatalf("%s (%s): guarded asset %s SHA-256 changed! before=%s after=%s",
							sh.name, entry.name, rel, before[rel], after[rel])
					}
				}
				if entry.ordinary {
					res := decodeMaintainResponse(t, raw)
					if sh.wantBlocked {
						if res.Status != autoStatusStopped || res.Result != volumegovernance.ResultBlocked {
							t.Fatalf("%s (%s): expected stopped/blocked, got %+v", sh.name, entry.name, res)
						}
					} else if !res.Aligned {
						t.Fatalf("%s (%s): expected aligned after settle, got %+v", sh.name, entry.name, res)
					}
					for _, kept := range sh.wantFilesKept {
						if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(kept))); err != nil {
							t.Fatalf("%s (%s): expected %s to remain untouched: %v", sh.name, entry.name, kept, err)
						}
					}
					for _, gone := range sh.wantFilesGone {
						if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(gone))); !os.IsNotExist(err) {
							t.Fatalf("%s (%s): expected %s to be removed, err=%v", sh.name, entry.name, gone, err)
						}
					}
				} else {
					// Non-ordinary entries (scope=database) must never delete any planted exchange file.
					for _, rel := range append(append([]string{}, sh.wantFilesKept...), sh.wantFilesGone...) {
						if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
							t.Fatalf("%s (%s): non-ordinary Maintain deleted %s: %v", sh.name, entry.name, rel, err)
						}
					}
				}
			})
		}
	}
}

// Reproduces drv5/window.py: after the under-lock read-only view says the pair
// is settleable, an external writer overwrites swap before the per-target CAS
// lock is acquired. Delete-only settlement MUST refuse without modifying the
// guarded asset, Maintain MUST answer stopped + close_pending_recovery, and
// ZERO maintain_settle_atomic_exchange Ledger events may be written (kills T10).
func TestMaintainSettleWindowRaceNeverReplacesTargetOrLogsLedger(t *testing.T) {
	readSettleLedgerOps := func(t *testing.T, root string) []ledger.Event {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, ".aoci", "ledger.jsonl"))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var out []ledger.Event
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var ev ledger.Event
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("decode ledger: %v", err)
			}
			if ev.Op == "maintain_settle_atomic_exchange" {
				out = append(out, ev)
			}
		}
		return out
	}

	enableLedger := func(t *testing.T, root string) {
		t.Helper()
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		cfg.LedgerEnabled = true
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("swap_mutated_between_view_and_cas_lock_leaves_volume_untouched", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		enableLedger(t, root)
		codePath := filepath.Join(root, "aoci.code.txt")
		cur, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		oldBytes := []byte("#AOCI-CODE-VOLUME: 1\nold bytes\n")
		thirdBytes := []byte("#AOCI-CODE-VOLUME: 1\nwritten by someone else during the call\n")
		writeCASIntentFile(t, codePath, sha256HexBytes(oldBytes), sha256HexBytes(cur))
		if err := os.WriteFile(codePath+".aoci-cas.swap", oldBytes, 0o644); err != nil {
			t.Fatal(err)
		}

		origHook := beforeMaintainSettleCAS
		beforeMaintainSettleCAS = func(target string) {
			if target == codePath {
				_ = os.WriteFile(codePath+".aoci-cas.swap", thirdBytes, 0o644)
			}
		}
		t.Cleanup(func() { beforeMaintainSettleCAS = origHook })

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if res.Status != autoStatusStopped || res.Result != volumegovernance.ResultBlocked || res.NextAction != machinecontract.MaintainActionClosePendingRecovery {
			t.Fatalf("window race must stop with close_pending_recovery, got: %+v", res)
		}
		after, err := os.ReadFile(codePath)
		if err != nil || string(after) != string(cur) {
			t.Fatalf("window race MUST NOT alter aoci.code.txt bytes! before=%d after=%d", len(cur), len(after))
		}
		for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			if _, err := os.Lstat(codePath + suffix); err != nil {
				t.Fatalf("window race must leave %s intact: %v", suffix, err)
			}
		}
		if evs := readSettleLedgerOps(t, root); len(evs) != 0 {
			t.Fatalf("T10: window race deleted nothing and must emit zero maintain_settle_atomic_exchange ledger rows, got %+v", evs)
		}
	})

	t.Run("exchange_disappearing_before_cas_lock_writes_no_ledger_row", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		enableLedger(t, root)
		codePath := filepath.Join(root, "aoci.code.txt")
		cur, err := os.ReadFile(codePath)
		if err != nil {
			t.Fatal(err)
		}
		writeCASIntentFile(t, codePath, sha256HexBytes(cur), strings.Repeat("f", 64))

		origHook := beforeMaintainSettleCAS
		beforeMaintainSettleCAS = func(target string) {
			if target == codePath {
				_ = os.Remove(codePath + ".aoci-cas.intent")
			}
		}
		t.Cleanup(func() { beforeMaintainSettleCAS = origHook })

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
		if !res.Aligned {
			t.Fatalf("expected aligned when leftover was already gone before CAS lock: %+v", res)
		}
		if evs := readSettleLedgerOps(t, root); len(evs) != 0 {
			t.Fatalf("T10: zero files removed must emit zero maintain_settle_atomic_exchange ledger rows, got %+v", evs)
		}
	})
}

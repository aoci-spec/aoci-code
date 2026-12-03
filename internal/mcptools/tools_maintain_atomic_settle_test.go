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

		res := decodeMaintainResponse(t, callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", nil))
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

// All valid Volumes v1 Maintain entry points settle provable receiptless
// exchanges, while invalid Maintain arguments perform zero writes.
func TestMaintainSettlesAcrossAllEntryPointsAndNotOnBadArgs(t *testing.T) {
	t.Run("invalid_args_write_nothing", func(t *testing.T) {
		root := alignedCodeVolumeRepo(t)
		codePath := filepath.Join(root, "aoci.code.txt")
		codeBytes, _ := os.ReadFile(codePath)
		writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("2", 64))

		// Passes MCP JSON Schema validation and reaches maintainInput's arg guard.
		raw := callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", map[string]any{"batch_id": strings.Repeat("a", 64), "scope": "code"})
		if !strings.Contains(raw, "maintain_batch_id_takes_no_scope") {
			t.Fatalf("expected maintain_batch_id_takes_no_scope, got: %s", raw)
		}
		if _, err := os.Lstat(codePath + ".aoci-cas.intent"); err != nil {
			t.Fatalf("invalid Maintain args must not settle CAS files: %v", err)
		}
	})

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{name: "scope_code", args: map[string]any{"scope": "code"}},
		{name: "intent_cognition_optimization", args: map[string]any{"intent": "cognition_optimization"}},
		{name: "scope_database", args: map[string]any{"scope": "database"}},
		{name: "batch_id", args: map[string]any{"batch_id": strings.Repeat("b", 64)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := alignedCodeVolumeRepo(t)
			codePath := filepath.Join(root, "aoci.code.txt")
			codeBytes, _ := os.ReadFile(codePath)
			writeCASIntentFile(t, codePath, sha256HexBytes(codeBytes), strings.Repeat("3", 64))

			_ = callVolumeTool(t, connectMCPClient(t, root), "aoci_maintain", tc.args)
			if _, err := os.Lstat(codePath + ".aoci-cas.intent"); !os.IsNotExist(err) {
				t.Fatalf("%s must settle provable receiptless CAS intent, err=%v", tc.name, err)
			}
		})
	}
}

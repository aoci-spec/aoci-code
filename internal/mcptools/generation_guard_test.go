package mcptools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/buildinfo"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

func connectMCPClientWithVersion(t *testing.T, root, version string) *mcp.ClientSession {
	t.Helper()
	srv, err := NewServer(root, version)
	if err != nil {
		t.Fatalf("NewServer(%q) failed: %v", version, err)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- srv.Run(ctx, serverTransport)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatalf("client.Connect failed: %v", err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		cancel()
		<-serverErr
	})
	return session
}

func snapshotMCPTree(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		sum := sha256.Sum256(data)
		snap[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestMCPGenerationGuardStopsAllWriteToolsAndAllowsAllReadTools(t *testing.T) {
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			root := buildLargeCodeCandidateRepo(t, 1)
			cfgPath := config.FilePath(root)
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			var cfgMap map[string]any
			if err := json.Unmarshal(raw, &cfgMap); err != nil {
				t.Fatal(err)
			}
			cfgMap["locale"] = locale
			cfgMap["min_aoci_version"] = "0.3.0"
			stamped, err := json.MarshalIndent(cfgMap, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, append(stamped, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}

			session := connectMCPClientWithVersion(t, root, "v0.2.0")
			ctx := context.Background()

			// All 5 read-only tools MUST continue working, and aoci_overview MUST
			// surface generation_warning on both check_only and full delivery.
			for _, tc := range []struct {
				name        string
				args        map[string]any
				wantWarning bool
			}{
				{"aoci_rules", map[string]any{}, false},
				{"aoci_header", map[string]any{}, false},
				{"aoci_overview", map[string]any{"check_only": true}, true},
				{"aoci_overview", map[string]any{}, true},
				{"aoci_get_entries", map[string]any{"paths": []string{"pkg/f001.go"}}, false},
				{"aoci_search", map[string]any{"keyword": "f001"}, false},
			} {
				res, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
				body := resText(t, res)
				if callErr != nil || res.IsError {
					t.Fatalf("read-only tool %s must succeed on higher-gen repo: err=%v res=%v", tc.name, callErr, body)
				}
				if tc.wantWarning {
					for _, want := range []string{"generation_warning", "0.3.0", "v0.2.0"} {
						if !strings.Contains(body, want) {
							t.Fatalf("%s (%v) must surface low-version warning containing %q:\n%s", tc.name, tc.args, want, body)
						}
					}
				}
			}

			// Snapshot right before calling write tools so read-only telemetry
			// (such as .aoci/ledger.jsonl from read tools) does not mask write-tool
			// immutability: every blocked write tool must produce zero byte changes.
			beforeWrites := snapshotMCPTree(t, root)

			// All aoci_maintain branches MUST stop cleanly with zero writes.
			for _, tc := range []struct {
				name string
				args map[string]any
			}{
				{"default_maintain", map[string]any{}},
				{"observe_review", map[string]any{
					"intent": machinecontract.MaintainIntentObserveReview,
					"observe_review": map[string]any{
						"review_digest": strings.Repeat("a", 64),
						"reviewed_by":   "alice",
					},
				}},
				{"human_approval", map[string]any{
					"intent": machinecontract.MaintainIntentHumanApproval,
					"approval_request": map[string]any{
						"kind":         machinecontract.HumanApprovalKindScopeChange,
						"preview_file": "preview.json",
					},
				}},
			} {
				res, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: "aoci_maintain", Arguments: tc.args})
				if callErr != nil || res.IsError {
					t.Fatalf("aoci_maintain (%s) unexpected transport error: err=%v text=%s", tc.name, callErr, resText(t, res))
				}
				var auto autoResult
				if err := json.Unmarshal([]byte(resText(t, res)), &auto); err != nil {
					t.Fatalf("aoci_maintain (%s) invalid JSON: %v\n%s", tc.name, err, resText(t, res))
				}
				if auto.Status != autoStatusStopped || auto.NextAction != machinecontract.MaintainActionUpgradeAOCIBinary {
					t.Fatalf("aoci_maintain (%s) unexpected result: %+v", tc.name, auto)
				}
				if auto.Receipt.Version != 2 || auto.Receipt.RootSHA256 == "" || auto.Receipt.CompositeIdentity == "" {
					t.Fatalf("aoci_maintain (%s) on Volumes v1 must return v2 receipt matching normal maintain, got: %+v", tc.name, auto.Receipt)
				}
				if len(auto.Findings) == 0 || !strings.HasPrefix(auto.Findings[0].Message, machinecontract.StatusRepositoryGenerationUnsupported+": ") {
					t.Fatalf("aoci_maintain (%s) missing generation finding prefix: %+v", tc.name, auto.Findings)
				}
				for _, want := range []string{"0.3.0", "v0.2.0", "--version", "docs/install.md"} {
					if !strings.Contains(auto.Findings[0].Message, want) {
						t.Fatalf("aoci_maintain (%s) message missing %q: %q", tc.name, want, auto.Findings[0].Message)
					}
				}
			}

			// All remaining write tools MUST refuse with repository_generation_unsupported.
			for _, tc := range []struct {
				name string
				args map[string]any
			}{
				{"aoci_update_entry", map[string]any{"path": "pkg/f001.go", "new_entry": "x"}},
				{"aoci_update_entry", map[string]any{
					"entries": []map[string]any{{"path": "pkg/f001.go", "new_entry": "x"}},
				}},
				{"aoci_update_entry", map[string]any{
					"root_overview": map[string]any{
						"root_sha256":       strings.Repeat("c", 64),
						"project":           "demo",
						"global_invariants": "inv",
					},
				}},
				{"aoci_remove_entry", map[string]any{"path": "pkg/f001.go"}},
				{"aoci_report", map[string]any{"path": "pkg/f001.go", "note": "check"}},
			} {
				res, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
				if callErr != nil || !res.IsError {
					t.Fatalf("%s must return error on higher-gen repo: err=%v text=%s", tc.name, callErr, resText(t, res))
				}
				body := resText(t, res)
				for _, want := range []string{machinecontract.StatusRepositoryGenerationUnsupported, "0.3.0", "v0.2.0", "--version", "docs/install.md"} {
					if !strings.Contains(body, want) {
						t.Fatalf("%s refusal missing %q: %s", tc.name, want, body)
					}
				}
			}

			// Zero bytes modified anywhere in the repository by any blocked write tool.
			after := snapshotMCPTree(t, root)
			if len(beforeWrites) != len(after) {
				t.Fatalf("higher-gen MCP write calls changed file count: before=%d after=%d", len(beforeWrites), len(after))
			}
			for rel, sum := range beforeWrites {
				if after[rel] != sum {
					t.Fatalf("higher-gen MCP write calls mutated %s", rel)
				}
			}

			// Dev builds compare by base tag (v0.2.0-rc10-3-gabcdef0 blocked by 0.3.0;
			// unparseable "dev" also fails closed with no bypass).
			for _, devVer := range []string{"v0.2.0-rc10-3-gabcdef0", "dev"} {
				devSess := connectMCPClientWithVersion(t, root, devVer)
				resDev, errDev := devSess.CallTool(ctx, &mcp.CallToolParams{Name: "aoci_update_entry", Arguments: map[string]any{"path": "pkg/f001.go", "new_entry": "x"}})
				if errDev != nil || !resDev.IsError || !strings.Contains(resText(t, resDev), machinecontract.StatusRepositoryGenerationUnsupported) {
					t.Fatalf("dev server %q must be blocked by min_aoci_version=0.3.0: err=%v text=%s", devVer, errDev, resText(t, resDev))
				}
			}

			// Upgrading server version to v0.3.0 (or a v0.3.0 git-describe dev build) unblocks aoci_maintain cleanly.
			for _, okVer := range []string{"v0.3.0", "v0.3.0-2-gabcdef0"} {
				upgraded := connectMCPClientWithVersion(t, root, okVer)
				resUp, errUp := upgraded.CallTool(ctx, &mcp.CallToolParams{Name: "aoci_maintain", Arguments: map[string]any{}})
				if errUp != nil || resUp.IsError {
					t.Fatalf("%s aoci_maintain failed: err=%v text=%s", okVer, errUp, resText(t, resUp))
				}
				if strings.Contains(resText(t, resUp), machinecontract.StatusRepositoryGenerationUnsupported) {
					t.Fatalf("%s must satisfy min_aoci_version=0.3.0: %s", okVer, resText(t, resUp))
				}
			}
		})
	}
}

func TestMCPLockedCommitPathsReCheckGenerationGuard(t *testing.T) {
	prevVer := buildinfo.Version
	prevLocale := textassets.ActiveLocale()
	t.Cleanup(func() {
		buildinfo.Version = prevVer
		textassets.SetActiveLocale(prevLocale)
	})
	textassets.SetActiveLocale(textassets.DefaultLocale)
	buildinfo.Version = "v0.2.0"

	root := buildLargeCodeCandidateRepo(t, 1)
	cfgPath := config.FilePath(root)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfgMap map[string]any
	if err := json.Unmarshal(raw, &cfgMap); err != nil {
		t.Fatal(err)
	}
	cfgMap["min_aoci_version"] = "0.3.0"
	stamped, err := json.MarshalIndent(cfgMap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(stamped, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshotMCPTree(t, root)

	// 1) Locked batch commit re-checks min_aoci_version under lock.
	_, _, batchFail := commitAtomicBatchLocked(root, "mcp", &atomicBatchPlan{}, false)
	if batchFail == nil || batchFail.Code != machinecontract.StatusRepositoryGenerationUnsupported {
		t.Fatalf("commitAtomicBatchLocked must re-check generation guard, got %+v", batchFail)
	}

	// 2) Locked volume remove commit re-checks min_aoci_version under lock.
	removeFail := commitVolumeRemove(root, "mcp", &removePlan{})
	if removeFail == nil || removeFail.Code != machinecontract.StatusRepositoryGenerationUnsupported {
		t.Fatalf("commitVolumeRemove must re-check generation guard, got %+v", removeFail)
	}

	after := snapshotMCPTree(t, root)
	if len(before) != len(after) {
		t.Fatalf("locked commit guard refusals changed file count: before=%d after=%d", len(before), len(after))
	}
	for rel, sum := range before {
		if after[rel] != sum {
			t.Fatalf("locked commit guard refusal mutated %s", rel)
		}
	}
}

func TestMCPLoadConfigErrorsExplainDuplicateKeysAndSizeInBothLocales(t *testing.T) {
	prevLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(prevLocale) })

	for _, tc := range []struct {
		locale     string
		wantDup    string
		wantTooBig string
	}{
		{textassets.DefaultLocale, "duplicate key", "4 MiB"},
		{textassets.LegacyLocale, "重复键", "超过 4 MiB"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			textassets.SetActiveLocale(tc.locale)

			rootDup := t.TempDir()
			_ = os.MkdirAll(filepath.Join(rootDup, ".aoci"), 0o755)
			_ = os.WriteFile(config.FilePath(rootDup), []byte(`{"locale":"`+tc.locale+`","foo":1,"FOO":2}`+"\n"), 0o644)
			_, fail := loadMCPConfig(rootDup)
			if fail == nil || !strings.Contains(fail.Msg, tc.wantDup) || !strings.Contains(fail.Msg, "FOO") {
				t.Fatalf("locale=%s MCP duplicate key error missing %q/path: %+v", tc.locale, tc.wantDup, fail)
			}

			rootBig := t.TempDir()
			_ = os.MkdirAll(filepath.Join(rootBig, ".aoci"), 0o755)
			_ = os.WriteFile(config.FilePath(rootBig), []byte(`{"locale":"`+tc.locale+`","blob":"`+strings.Repeat("a", (4<<20)+64)+`"}`), 0o644)
			_, fail = loadMCPConfig(rootBig)
			if fail == nil || !strings.Contains(fail.Msg, tc.wantTooBig) {
				t.Fatalf("locale=%s MCP oversize error missing %q: %+v", tc.locale, tc.wantTooBig, fail)
			}
		})
	}
}

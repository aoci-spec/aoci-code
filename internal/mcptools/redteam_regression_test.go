package mcptools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestBuildAuthoringContractUsesConfigLocaleOverStaleProcessLocale(t *testing.T) {
	orig := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(orig) })
	if err := textassets.SetActiveLocale(textassets.DefaultLocale); err != nil {
		t.Fatal(err)
	}
	metaRaw, err := textassets.Load(textassets.LegacyLocale, textassets.TemplateVolumeMeta)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Locale = textassets.LegacyLocale
	out, err := buildAuthoringContract(cfg, []byte(metaRaw), []string{cognition.ScopeCode})
	if err != nil {
		t.Fatalf("buildAuthoringContract failed: %v", err)
	}
	joined := strings.Join(out.Instructions, "\n")
	if !strings.Contains(joined, "zh-CN") || strings.Contains(joined, "in en-US, the project Locale") {
		t.Fatalf("expected zh-CN authoring instructions from cfg.Locale despite en-US ActiveLocale, got:\n%s", joined)
	}
}

func TestAutoAlignmentRejectsCommittedSnapshotReuseOnConcurrentBusinessEdit(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "pkg/util.go", "package pkg\nfunc Util() {}\n")
	enableProductionManagedScope(t, root)
	session := connectMCPClient(t, root)
	batch := codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session)))

	orig := beforeAutoAlignmentSnapshot
	t.Cleanup(func() { beforeAutoAlignmentSnapshot = orig })
	injected := false
	beforeAutoAlignmentSnapshot = func(repoRoot string) {
		if injected {
			return
		}
		injected = true
		_ = os.WriteFile(filepath.Join(repoRoot, "pkg", "util.go"), []byte("package pkg\nfunc Edit() {}\n"), 0o644)
	}

	got := applyVolumeBatch(t, session, batch)
	if got.Status != autoStatusApplied {
		t.Fatalf("expected commit applied, got %+v", got)
	}
	if got.Aligned {
		t.Fatalf("expected aligned=false after concurrent business edit between commit and alignment, got aligned=true proof=%+v", got.TerminalProof)
	}
	if got.TerminalProof != nil && got.TerminalProof.Aligned {
		t.Fatalf("terminal_proof must never claim aligned=true after concurrent business edit: %+v", got.TerminalProof)
	}
}

func TestReapplySameEntryAfterRemoveAdvancesArchiveGenerationWithoutConflict(t *testing.T) {
	root := buildVolumeRepo(t, true, false)
	writeVolumeTestFile(t, root, "pkg/extra.go", "package pkg\nfunc Extra() int { return 99 }\n")
	enableProductionManagedScope(t, root)
	session := connectMCPClient(t, root)

	// Initial build: aligns repo including pkg/extra.go.
	first := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session))))
	if first.Status != autoStatusApplied || !first.Aligned {
		t.Fatalf("initial build failed: %+v", first)
	}

	// Delete pkg/extra.go and remove its Entry via aoci_remove_entry.
	if err := os.Remove(filepath.Join(root, "pkg", "extra.go")); err != nil {
		t.Fatal(err)
	}
	_ = callVolumeTool(t, session, "aoci_remove_entry", map[string]any{"path": "pkg/extra.go"})

	// Recreate pkg/extra.go with identical bytes and re-author the identical Entry
	// (generation 0 archive is now created).
	writeVolumeTestFile(t, root, "pkg/extra.go", "package pkg\nfunc Extra() int { return 99 }\n")
	second := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session))))
	if second.Status != autoStatusApplied || !second.Aligned {
		t.Fatalf("recreate build 1 failed: %+v", second)
	}

	// Delete + remove again, then also bump baseline's updated_at to simulate a
	// clock tick across seconds so the second recreation's receipt bytes differ
	// from generation 0's archived receipt bytes.
	if err := os.Remove(filepath.Join(root, "pkg", "extra.go")); err != nil {
		t.Fatal(err)
	}
	_ = callVolumeTool(t, session, "aoci_remove_entry", map[string]any{"path": "pkg/extra.go"})
	basePath := filepath.Join(root, ".aoci", "baseline.json")
	baseRaw, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate updated_at second so BaselinePreSHA256 strictly differs from generation 0.
	lines := strings.Split(string(baseRaw), "\n")
	for i, line := range lines {
		if strings.Contains(line, `"updated_at":`) {
			lines[i] = `  "updated_at": "2026-12-20T00:00:01Z",`
			break
		}
	}
	if err := os.WriteFile(basePath, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}

	// Recreate pkg/extra.go and re-author identical Entry: must advance archive
	// generation instead of failing with entries_recovery_archive_conflict and
	// stranding an active entries-*.json receipt.
	writeVolumeTestFile(t, root, "pkg/extra.go", "package pkg\nfunc Extra() int { return 99 }\n")
	third := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(maintainVolumeBatch(t, session))))
	if third.Status != autoStatusApplied || !third.Aligned {
		t.Fatalf("recreate build 2 failed: %+v", third)
	}
	pending, _ := filepath.Glob(filepath.Join(root, ".aoci", "transactions", "entries-*.json"))
	if len(pending) != 0 {
		t.Fatalf("expected zero pending entries receipts after generation advance, found %v", pending)
	}
	if err := os.Remove(filepath.Join(root, "pkg", "extra.go")); err != nil {
		t.Fatal(err)
	}
	_ = callVolumeTool(t, session, "aoci_remove_entry", map[string]any{"path": "pkg/extra.go"})
}

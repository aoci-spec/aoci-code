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

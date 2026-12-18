package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/testkit"
)

func TestCLIUpdateEntryRejectsSubmoduleLosingDotGit(t *testing.T) {
	source := filepath.Join(t.TempDir(), "sub-origin")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, source, "init", "-q")
	if err := os.WriteFile(filepath.Join(source, "source.go"), []byte("package sub\nfunc Value() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, source, "add", "source.go")
	testkit.Git(t, source, "commit", "-qm", "init submodule")

	root := t.TempDir()
	testkit.Git(t, root, "init", "-q")
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "app.go"), []byte("package pkg\nfunc App() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, root, "add", ".")
	testkit.Git(t, root, "commit", "-qm", "init superproject")
	testkit.Git(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", source, "sub")
	testkit.Git(t, root, "commit", "-qm", "add sub")

	if stdout, stderr, code := runCLI(t, root, "init", "--locale", "en-US"); code != ExitOK {
		t.Fatalf("init failed (%d): %s\n%s", code, stdout, stderr)
	}
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RecurseSubmodules = true
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	if stdout, stderr, code := runCLI(t, root, "scan"); code != ExitOK {
		t.Fatalf("scan failed (%d): %s\n%s", code, stdout, stderr)
	}

	subFile := filepath.Join(root, "sub", "source.go")
	rawSource, err := os.ReadFile(subFile)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rawSource)
	sourceSHA := hex.EncodeToString(sum[:])

	// First verify a normal CLI update-entry succeeds while sub/.git is intact.
	entry1 := "source.go[CG5T]: F:Returns submodule constant 1 | R:- | A:- | S:-"
	if stdout, stderr, code := runCLI(t, root, "update-entry",
		"--path", "sub/source.go",
		"--entry", entry1,
		"--source-sha256", sourceSHA,
	); code != ExitOK {
		t.Fatalf("baseline CLI update-entry with intact submodule failed (%d): %s\n%s", code, stdout, stderr)
	}

	// Modify sub/source.go, compute its fresh SHA-256, then remove sub/.git while keeping sub/source.go on disk.
	updatedSource := []byte("package sub\nfunc Value() int { return 2 }\n")
	if err := os.WriteFile(subFile, updatedSource, 0o644); err != nil {
		t.Fatal(err)
	}
	sum2 := sha256.Sum256(updatedSource)
	sourceSHA2 := hex.EncodeToString(sum2[:])
	if err := os.Remove(filepath.Join(root, "sub", ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(subFile); err != nil {
		t.Fatalf("expected sub/source.go to remain on disk: %v", err)
	}

	codeBefore, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	blBefore, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Real CLI update-entry (replace) must reject with write_conflict / code_candidate_receipt_stale and zero writes.
	entry2 := "source.go[CG5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
	stdout, stderr, code := runCLI(t, root, "update-entry",
		"--path", "sub/source.go",
		"--entry", entry2,
		"--source-sha256", sourceSHA2,
	)
	combined := stdout + "\n" + stderr
	if code != ExitConfig {
		t.Fatalf("expected ExitConfig (%d) after sub/.git removed (replace), got %d:\n%s", ExitConfig, code, combined)
	}
	if !strings.Contains(combined, "[write_conflict]") || !strings.Contains(combined, "code_candidate_receipt_stale") {
		t.Fatalf("expected [write_conflict] code_candidate_receipt_stale (replace), got:\n%s", combined)
	}

	// Real CLI update-entry (rebind-only, unchanged Entry text) must also reject with zero writes.
	stdoutR, stderrR, codeR := runCLI(t, root, "update-entry",
		"--path", "sub/source.go",
		"--entry", entry1,
		"--source-sha256", sourceSHA2,
	)
	combinedR := stdoutR + "\n" + stderrR
	if codeR != ExitConfig || !strings.Contains(combinedR, "[write_conflict]") || !strings.Contains(combinedR, "code_candidate_receipt_stale") {
		t.Fatalf("expected ExitConfig/[write_conflict] code_candidate_receipt_stale (rebind), got %d:\n%s", codeR, combinedR)
	}

	// Preview on an ordinary intact file remains unaffected and writes nothing.
	if stdoutP, stderrP, codeP := runCLI(t, root, "update-entry",
		"--path", "pkg/app.go",
		"--entry", "app.go[CG5T]: F:Preview check | R:- | A:- | S:-",
		"--preview",
	); codeP != ExitOK {
		t.Fatalf("CLI --preview on intact index file failed (%d): %s\n%s", codeP, stdoutP, stderrP)
	}

	codeAfter, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	blAfter, err := os.ReadFile(filepath.Join(root, ".aoci", "baseline.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(codeAfter) != string(codeBefore) || string(blAfter) != string(blBefore) {
		t.Fatal("rejected CLI update-entry modified aoci.code.txt or .aoci/baseline.json")
	}
}

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

func installCLIMidInventoryRemoveDotGitWrapper(t *testing.T, subDir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the PATH wrapper is a POSIX shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not on PATH")
	}
	absSub, err := filepath.Abs(subDir)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := "#!/bin/sh\n" +
		"'" + realGit + "' \"$@\"\n" +
		"rc=$?\n" +
		"if [ \"$rc\" -eq 0 ] && [ \"$1\" = \"-C\" ] && [ \"$2\" = '" + absSub + "' ]; then\n" +
		"  has_others=0; has_ignored=0\n" +
		"  for arg in \"$@\"; do\n" +
		"    case \"$arg\" in --others) has_others=1;; --ignored) has_ignored=1;; esac\n" +
		"  done\n" +
		"  if [ \"$has_others\" -eq 1 ] && [ \"$has_ignored\" -eq 0 ]; then\n" +
		"    rm -rf '" + filepath.Join(absSub, ".git") + "'\n" +
		"  fi\n" +
		"fi\n" +
		"exit $rc\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCLIUpdateEntryRejectsSubmoduleLosingDotGitMidInventory(t *testing.T) {
	for _, kind := range []string{"replace", "rebind"} {
		t.Run("cli-"+kind, func(t *testing.T) {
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
			raw1, err := os.ReadFile(subFile)
			if err != nil {
				t.Fatal(err)
			}
			sum1 := sha256.Sum256(raw1)
			entry1 := "source.go[CG5T]: F:Returns submodule constant 1 | R:- | A:- | S:-"
			if stdout, stderr, code := runCLI(t, root, "update-entry",
				"--path", "sub/source.go",
				"--entry", entry1,
				"--source-sha256", hex.EncodeToString(sum1[:]),
			); code != ExitOK {
				t.Fatalf("baseline CLI update-entry failed (%d): %s\n%s", code, stdout, stderr)
			}

			updated := []byte("package sub\nfunc Value() int { return 2 }\n")
			if err := os.WriteFile(subFile, updated, 0o644); err != nil {
				t.Fatal(err)
			}
			sum2 := sha256.Sum256(updated)
			entry := "source.go[CG5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
			if kind == "rebind" {
				entry = entry1
			}

			codeBefore, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
			if err != nil {
				t.Fatal(err)
			}
			blPath := filepath.Join(root, ".aoci", "baseline.json")
			blBefore, err := os.ReadFile(blPath)
			if err != nil {
				t.Fatal(err)
			}
			blStatBefore, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			recDir := filepath.Join(root, ".aoci", "recovery")
			recBefore, _ := os.ReadDir(recDir)

			installCLIMidInventoryRemoveDotGitWrapper(t, filepath.Join(root, "sub"))

			stdout, stderr, code := runCLI(t, root, "update-entry",
				"--path", "sub/source.go",
				"--entry", entry,
				"--source-sha256", hex.EncodeToString(sum2[:]),
			)
			combined := stdout + "\n" + stderr
			if code != ExitConfig {
				t.Fatalf("cli-%s expected ExitConfig (%d) when .git vanishes mid-inventory, got %d:\n%s", kind, ExitConfig, code, combined)
			}
			if !strings.Contains(combined, "[write_conflict]") || !strings.Contains(combined, "code_candidate_receipt_stale") {
				t.Fatalf("cli-%s expected [write_conflict] code_candidate_receipt_stale, got:\n%s", kind, combined)
			}
			codeAfter, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
			if err != nil {
				t.Fatal(err)
			}
			blAfter, err := os.ReadFile(blPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(codeAfter) != string(codeBefore) || string(blAfter) != string(blBefore) {
				t.Fatalf("cli-%s modified aoci.code.txt or .aoci/baseline.json bytes", kind)
			}
			blStatAfter, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			if !blStatAfter.ModTime().Equal(blStatBefore.ModTime()) || blStatAfter.Size() != blStatBefore.Size() {
				t.Fatalf("cli-%s touched .aoci/baseline.json stat: before=(%v,%d) after=(%v,%d)",
					kind, blStatBefore.ModTime(), blStatBefore.Size(), blStatAfter.ModTime(), blStatAfter.Size())
			}
			recAfter, _ := os.ReadDir(recDir)
			if len(recAfter) != len(recBefore) {
				t.Fatalf("cli-%s left unexpected recovery intents: before=%d after=%d", kind, len(recBefore), len(recAfter))
			}
		})
	}
}

func installCLIMidInventoryReplaceGitFileWrapper(t *testing.T, subDir, altGitFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the PATH wrapper is a POSIX shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not on PATH")
	}
	absSub, err := filepath.Abs(subDir)
	if err != nil {
		t.Fatal(err)
	}
	dotGit := filepath.Join(absSub, ".git")
	bin := t.TempDir()
	wrapper := "#!/bin/sh\n" +
		"'" + realGit + "' \"$@\"\n" +
		"rc=$?\n" +
		"if [ \"$rc\" -eq 0 ] && [ \"$1\" = \"-C\" ] && [ \"$2\" = '" + absSub + "' ]; then\n" +
		"  has_others=0; has_ignored=0\n" +
		"  for arg in \"$@\"; do\n" +
		"    case \"$arg\" in --others) has_others=1;; --ignored) has_ignored=1;; esac\n" +
		"  done\n" +
		"  if [ \"$has_others\" -eq 1 ] && [ \"$has_ignored\" -eq 0 ]; then\n" +
		"    cp '" + altGitFile + "' '" + dotGit + ".new' && mv -f '" + dotGit + ".new' '" + dotGit + "'\n" +
		"  fi\n" +
		"fi\n" +
		"exit $rc\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCLIUpdateEntryRejectsSubmoduleReplacingGitfileMidInventory(t *testing.T) {
	for _, kind := range []string{"replace", "rebind"} {
		t.Run("cli-"+kind, func(t *testing.T) {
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
			raw1, err := os.ReadFile(subFile)
			if err != nil {
				t.Fatal(err)
			}
			sum1 := sha256.Sum256(raw1)
			entry1 := "source.go[CG5T]: F:Returns submodule constant 1 | R:- | A:- | S:-"
			if stdout, stderr, code := runCLI(t, root, "update-entry",
				"--path", "sub/source.go",
				"--entry", entry1,
				"--source-sha256", hex.EncodeToString(sum1[:]),
			); code != ExitOK {
				t.Fatalf("baseline CLI update-entry failed (%d): %s\n%s", code, stdout, stderr)
			}

			updated := []byte("package sub\nfunc Value() int { return 2 }\n")
			if err := os.WriteFile(subFile, updated, 0o644); err != nil {
				t.Fatal(err)
			}
			sum2 := sha256.Sum256(updated)
			entry := "source.go[CG5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
			if kind == "rebind" {
				entry = entry1
			}

			altWork := filepath.Join(t.TempDir(), "alt-sub")
			if err := os.MkdirAll(altWork, 0o755); err != nil {
				t.Fatal(err)
			}
			testkit.Git(t, altWork, "init", "-q")
			altGitDir := filepath.Join(altWork, ".git")
			if err := os.WriteFile(filepath.Join(altGitDir, "info", "exclude"), []byte("source.go\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			altGitFile := filepath.Join(t.TempDir(), "alt.gitfile")
			if err := os.WriteFile(altGitFile, []byte("gitdir: "+altGitDir+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			codeBefore, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
			if err != nil {
				t.Fatal(err)
			}
			blPath := filepath.Join(root, ".aoci", "baseline.json")
			blBefore, err := os.ReadFile(blPath)
			if err != nil {
				t.Fatal(err)
			}
			blStatBefore, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			recDir := filepath.Join(root, ".aoci", "recovery")
			recBefore, _ := os.ReadDir(recDir)

			installCLIMidInventoryReplaceGitFileWrapper(t, filepath.Join(root, "sub"), altGitFile)

			stdout, stderr, code := runCLI(t, root, "update-entry",
				"--path", "sub/source.go",
				"--entry", entry,
				"--source-sha256", hex.EncodeToString(sum2[:]),
			)
			combined := stdout + "\n" + stderr
			if code != ExitConfig {
				t.Fatalf("cli-%s expected ExitConfig (%d) when .git gitfile is replaced mid-inventory, got %d:\n%s", kind, ExitConfig, code, combined)
			}
			if !strings.Contains(combined, "[write_conflict]") || !strings.Contains(combined, "code_candidate_receipt_stale") {
				t.Fatalf("cli-%s expected [write_conflict] code_candidate_receipt_stale, got:\n%s", kind, combined)
			}
			codeAfter, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
			if err != nil {
				t.Fatal(err)
			}
			blAfter, err := os.ReadFile(blPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(codeAfter) != string(codeBefore) || string(blAfter) != string(blBefore) {
				t.Fatalf("cli-%s modified aoci.code.txt or .aoci/baseline.json bytes", kind)
			}
			blStatAfter, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(blStatBefore, blStatAfter) || !blStatAfter.ModTime().Equal(blStatBefore.ModTime()) || blStatAfter.Size() != blStatBefore.Size() {
				t.Fatalf("cli-%s touched .aoci/baseline.json stat: before=(%v,%d) after=(%v,%d)",
					kind, blStatBefore.ModTime(), blStatBefore.Size(), blStatAfter.ModTime(), blStatAfter.Size())
			}
			recAfter, _ := os.ReadDir(recDir)
			if len(recAfter) != len(recBefore) {
				t.Fatalf("cli-%s left unexpected recovery intents: before=%d after=%d", kind, len(recBefore), len(recAfter))
			}
		})
	}
}

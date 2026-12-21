package mcptools

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/testkit"
)

func buildRecurseSubmoduleVolumeRepo(t *testing.T) string {
	t.Helper()
	source := filepath.Join(t.TempDir(), "sub-origin")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, source, "init", "-q")
	writeVolumeTestFile(t, source, "source.go", "package sub\nfunc Value() int { return 1 }\n")
	testkit.Git(t, source, "add", "source.go")
	testkit.Git(t, source, "commit", "-qm", "init submodule")

	root := buildVolumeRepo(t, true, false)
	testkit.Git(t, root, "init", "-q")
	writeVolumeTestFile(t, root, "pkg/app.go", "package pkg\nfunc App() int { return 1 }\n")
	testkit.Git(t, root, "add", ".")
	testkit.Git(t, root, "commit", "-qm", "init superproject")
	testkit.Git(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", source, "sub")
	testkit.Git(t, root, "commit", "-qm", "add sub")

	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RecurseSubmodules = true
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	enableProductionManagedScope(t, root)
	return root
}

func TestSubmoduleLosingDotGitRejectsIssuedCodeBatch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string // create, update, rebind
		action    string // remove-dotgit, remove-dotgit-under-lock, deinit
		wantRetry bool
	}{
		{"create-remove-dotgit-keep-source", "create", "remove-dotgit", true},
		{"create-remove-dotgit-under-lock", "create", "remove-dotgit-under-lock", true},
		{"create-deinit-removes-source", "create", "deinit", true},
		{"update-remove-dotgit-keep-source", "update", "remove-dotgit", true},
		{"update-remove-dotgit-under-lock", "update", "remove-dotgit-under-lock", true},
		{"rebind-remove-dotgit-under-lock", "rebind", "remove-dotgit-under-lock", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildRecurseSubmoduleVolumeRepo(t)
			session := connectMCPClient(t, root)

			first := maintainVolumeBatch(t, session)
			foundSub := false
			for _, c := range first.Candidates {
				if c.Path == "sub/source.go" {
					foundSub = true
					break
				}
			}
			if !foundSub {
				t.Fatalf("fixture precondition: expected sub/source.go in Maintain candidates, got %+v", first.Candidates)
			}

			batch := codeBatchArguments(wireCodePlan(first))
			if tc.kind == "update" || tc.kind == "rebind" {
				if got := applyVolumeBatch(t, session, batch); got.Status != autoStatusApplied {
					t.Fatalf("initial establish failed: %+v", got)
				}
				writeVolumeTestFile(t, root, "sub/source.go", "package sub\nfunc Value() int { return 2 }\n")
				next := maintainVolumeBatch(t, session)
				batch = codeBatchArguments(wireCodePlan(next))
				if tc.kind == "update" {
					// Modify the authored Entry text so it writes a new Code Volume postimage.
					entries := batch["entries"].([]map[string]any)
					for _, e := range entries {
						if e["path"] == "sub/source.go" {
							e["new_entry"] = "source.go[CD5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
						}
					}
				}
			}

			codeBefore := volumeFileText(t, root, "aoci.code.txt")
			blBefore := volumeFileText(t, root, ".aoci/baseline.json")

			switch tc.action {
			case "remove-dotgit":
				if err := os.Remove(filepath.Join(root, "sub", ".git")); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(root, "sub", "source.go")); err != nil {
					t.Fatalf("expected sub/source.go to remain on disk: %v", err)
				}
			case "remove-dotgit-under-lock":
				before := beforeVolumeBatchCommitLocked
				t.Cleanup(func() { beforeVolumeBatchCommitLocked = before })
				beforeVolumeBatchCommitLocked = func(path string) {
					if err := os.Remove(filepath.Join(path, "sub", ".git")); err != nil {
						t.Error(err)
					}
				}
			case "deinit":
				testkit.Git(t, root, "submodule", "deinit", "-q", "-f", "sub")
			}

			got := applyVolumeBatch(t, session, batch)
			if got.Status != autoStatusStopped || got.FormalWritesStarted || got.Applied != 0 {
				t.Fatalf("expected zero-write stopped result after %s, got status=%s applied=%d formal=%t next=%q findings=%+v",
					tc.action, got.Status, got.Applied, got.FormalWritesStarted, got.NextAction, got.Findings)
			}
			if volumeFileText(t, root, "aoci.code.txt") != codeBefore || volumeFileText(t, root, ".aoci/baseline.json") != blBefore {
				t.Fatal("a rejected batch after submodule lost .git changed Code Volume or Baseline bytes")
			}
			if tc.wantRetry && !strings.Contains(got.NextAction, "aoci_maintain") {
				t.Fatalf("expected next_action to direct caller to re-run aoci_maintain, got %q (findings=%+v)", got.NextAction, got.Findings)
			}
			// Re-running Maintain must recover by issuing a fresh batch without sub/source.go.
			replan := maintainVolumeBatch(t, session)
			for _, c := range replan.Candidates {
				if c.Path == "sub/source.go" {
					t.Fatalf("re-plan after %s must not re-issue unavailable sub/source.go: %+v", tc.action, replan.Candidates)
				}
			}
		})
	}

	t.Run("update-dry-run-rejects-after-remove-dotgit", func(t *testing.T) {
		root := buildRecurseSubmoduleVolumeRepo(t)
		session := connectMCPClient(t, root)
		first := maintainVolumeBatch(t, session)
		if got := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(first))); got.Status != autoStatusApplied {
			t.Fatalf("initial establish failed: %+v", got)
		}
		writeVolumeTestFile(t, root, "sub/source.go", "package sub\nfunc Value() int { return 2 }\n")
		next := maintainVolumeBatch(t, session)
		wire := wireCodePlan(next)
		items := make([]AtomicUpdateItem, 0, len(wire.Candidates))
		for _, cand := range wire.Candidates {
			items = append(items, AtomicUpdateItem{
				Path:         cand.Path,
				NewEntry:     filepath.Base(cand.Path) + "[CD5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-",
				SourceSHA256: cand.SourceSHA256,
				CandidateID:  cand.CandidateID,
				BatchID:      wire.BatchID,
			})
		}
		if err := os.Remove(filepath.Join(root, "sub", ".git")); err != nil {
			t.Fatal(err)
		}
		outcome, fail := applyUpdateEntriesAtomicWithBatches(root, items, ledger.SourceAgent, true, "", false, explicitVolumeBatchIDs{Code: wire.BatchID})
		if outcome != nil || fail == nil || fail.Code != errWriteConflict || fail.ConflictKind != writeConflictPlanStale {
			t.Fatalf("expected dry-run writeConflictPlanStale after removing sub/.git, got outcome=%#v fail=%#v", outcome, fail)
		}
	})
}

func TestSubmoduleLosingDotGitRejectsSingleCompatibilityUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string // create, update, rebind
		action string // remove-dotgit, remove-dotgit-under-lock
	}{
		{"create-remove-dotgit-keep-source", "create", "remove-dotgit"},
		{"update-remove-dotgit-keep-source", "update", "remove-dotgit"},
		{"update-remove-dotgit-under-lock", "update", "remove-dotgit-under-lock"},
		{"rebind-remove-dotgit-under-lock", "rebind", "remove-dotgit-under-lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildRecurseSubmoduleVolumeRepo(t)
			session := connectMCPClient(t, root)

			entryText := "source.go[CD5T]: F:Returns submodule constant 1 | R:- | A:- | S:-"
			if tc.kind == "update" || tc.kind == "rebind" {
				first := maintainVolumeBatch(t, session)
				if got := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(first))); got.Status != autoStatusApplied {
					t.Fatalf("initial establish failed: %+v", got)
				}
				writeVolumeTestFile(t, root, "sub/source.go", "package sub\nfunc Value() int { return 2 }\n")
				if tc.kind == "update" {
					entryText = "source.go[CD5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
				} else {
					// Rebind-only: match the exact existing Entry in aoci.code.txt.
					for _, line := range strings.Split(volumeFileText(t, root, "aoci.code.txt"), "\n") {
						if strings.HasPrefix(line, "source.go[") {
							entryText = line
							break
						}
					}
				}
			}

			fp, err := baseline.HashFile(filepath.Join(root, "sub", "source.go"))
			if err != nil {
				t.Fatal(err)
			}

			codeBefore := volumeFileText(t, root, "aoci.code.txt")
			blBefore := volumeFileText(t, root, ".aoci/baseline.json")

			switch tc.action {
			case "remove-dotgit":
				if err := os.Remove(filepath.Join(root, "sub", ".git")); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(root, "sub", "source.go")); err != nil {
					t.Fatalf("expected sub/source.go to remain on disk: %v", err)
				}
			case "remove-dotgit-under-lock":
				before := beforeVolumeBatchCommitLocked
				t.Cleanup(func() { beforeVolumeBatchCommitLocked = before })
				beforeVolumeBatchCommitLocked = func(path string) {
					if err := os.Remove(filepath.Join(path, "sub", ".git")); err != nil {
						t.Error(err)
					}
				}
			}

			// Single-Entry compatibility mode: path + new_entry + explicit source_sha256, no code_batch_id.
			got := applyVolumeBatch(t, session, map[string]any{
				"path":          "sub/source.go",
				"new_entry":     entryText,
				"source_sha256": fp.SHA256,
			})
			if got.Status != autoStatusStopped || got.FormalWritesStarted || got.Applied != 0 {
				t.Fatalf("expected zero-write stopped result after %s, got status=%s applied=%d formal=%t next=%q findings=%+v",
					tc.action, got.Status, got.Applied, got.FormalWritesStarted, got.NextAction, got.Findings)
			}
			if volumeFileText(t, root, "aoci.code.txt") != codeBefore || volumeFileText(t, root, ".aoci/baseline.json") != blBefore {
				t.Fatal("a rejected single-entry update after submodule lost .git changed Code Volume or Baseline bytes")
			}
			if !strings.Contains(got.NextAction, "aoci_maintain") {
				t.Fatalf("expected next_action to direct caller to re-run aoci_maintain, got %q (findings=%+v)", got.NextAction, got.Findings)
			}
			foundStale := false
			for _, f := range got.Findings {
				if strings.Contains(f.Message, "code_candidate_receipt_stale") || strings.Contains(f.RuleCode, "code_candidate_receipt_stale") {
					foundStale = true
					break
				}
			}
			if !foundStale {
				t.Fatalf("expected code_candidate_receipt_stale in findings, got %+v", got.Findings)
			}
		})
	}
}

func installMidInventoryRemoveSubmoduleDotGitWrapper(t *testing.T, subDir string) {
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

func TestSubmoduleLosingDotGitMidInventoryRejectsSingleCompatibilityUpdate(t *testing.T) {
	for _, kind := range []string{"replace", "rebind"} {
		t.Run("mcp-"+kind, func(t *testing.T) {
			root := buildRecurseSubmoduleVolumeRepo(t)
			session := connectMCPClient(t, root)

			first := maintainVolumeBatch(t, session)
			if got := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(first))); got.Status != autoStatusApplied {
				t.Fatalf("initial establish failed: %+v", got)
			}
			writeVolumeTestFile(t, root, "sub/source.go", "package sub\nfunc Value() int { return 2 }\n")
			entryText := "source.go[CD5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
			if kind == "rebind" {
				for _, line := range strings.Split(volumeFileText(t, root, "aoci.code.txt"), "\n") {
					if strings.HasPrefix(line, "source.go[") {
						entryText = line
						break
					}
				}
			}
			fp, err := baseline.HashFile(filepath.Join(root, "sub", "source.go"))
			if err != nil {
				t.Fatal(err)
			}

			codeBefore := volumeFileText(t, root, "aoci.code.txt")
			blPath := filepath.Join(root, ".aoci", "baseline.json")
			blBefore := volumeFileText(t, root, ".aoci/baseline.json")
			blStatBefore, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			recDir := filepath.Join(root, ".aoci", "recovery")
			recBefore, _ := os.ReadDir(recDir)

			installMidInventoryRemoveSubmoduleDotGitWrapper(t, filepath.Join(root, "sub"))

			got := applyVolumeBatch(t, session, map[string]any{
				"path":          "sub/source.go",
				"new_entry":     entryText,
				"source_sha256": fp.SHA256,
			})
			if got.Status != autoStatusStopped || got.FormalWritesStarted || got.Applied != 0 {
				t.Fatalf("mcp-%s expected zero-write stopped result when .git vanishes mid-inventory, got status=%s applied=%d formal=%t next=%q findings=%+v",
					kind, got.Status, got.Applied, got.FormalWritesStarted, got.NextAction, got.Findings)
			}
			if volumeFileText(t, root, "aoci.code.txt") != codeBefore || volumeFileText(t, root, ".aoci/baseline.json") != blBefore {
				t.Fatalf("mcp-%s modified aoci.code.txt or .aoci/baseline.json bytes", kind)
			}
			blStatAfter, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			if !blStatAfter.ModTime().Equal(blStatBefore.ModTime()) || blStatAfter.Size() != blStatBefore.Size() {
				t.Fatalf("mcp-%s touched .aoci/baseline.json stat: before=(%v,%d) after=(%v,%d)",
					kind, blStatBefore.ModTime(), blStatBefore.Size(), blStatAfter.ModTime(), blStatAfter.Size())
			}
			recAfter, _ := os.ReadDir(recDir)
			if len(recAfter) != len(recBefore) {
				t.Fatalf("mcp-%s left unexpected recovery intents: before=%d after=%d", kind, len(recBefore), len(recAfter))
			}
			if !strings.Contains(got.NextAction, "aoci_maintain") {
				t.Fatalf("mcp-%s expected next_action to guide aoci_maintain, got %q", kind, got.NextAction)
			}
			foundStale := false
			for _, f := range got.Findings {
				if strings.Contains(f.Message, "code_candidate_receipt_stale") || strings.Contains(f.RuleCode, "code_candidate_receipt_stale") {
					foundStale = true
					break
				}
			}
			if !foundStale {
				t.Fatalf("mcp-%s expected code_candidate_receipt_stale in findings, got %+v", kind, got.Findings)
			}
		})
	}
}

// buildAlternateSubmoduleGitFile creates an independent valid Git directory
// whose info/exclude ignores source.go, plus a gitfile pointing to it.
func buildAlternateSubmoduleGitFile(t *testing.T) string {
	t.Helper()
	altWork := filepath.Join(t.TempDir(), "alt-sub")
	if err := os.MkdirAll(altWork, 0o755); err != nil {
		t.Fatal(err)
	}
	testkit.Git(t, altWork, "init", "-q")
	altGitDir := filepath.Join(altWork, ".git")
	if err := os.WriteFile(filepath.Join(altGitDir, "info", "exclude"), []byte("source.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitFile := filepath.Join(t.TempDir(), "alt.gitfile")
	if err := os.WriteFile(gitFile, []byte("gitdir: "+altGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return gitFile
}

// installMidInventoryReplaceSubmoduleGitFileWrapper wraps git on PATH so that
// once subDir's final `--others --exclude-standard` query finishes (and, when
// armFile is non-empty, armFile exists), subDir/.git is atomically replaced
// with altGitFile while subDir/source.go stays intact on disk.
func installMidInventoryReplaceSubmoduleGitFileWrapper(t *testing.T, subDir, altGitFile, armFile string) {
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
	armCheck := ""
	if armFile != "" {
		armCheck = " && [ -f '" + armFile + "' ]"
	}
	disarm := ""
	if armFile != "" {
		disarm = " && rm -f '" + armFile + "'"
	}
	dotGit := filepath.Join(absSub, ".git")
	bin := t.TempDir()
	wrapper := "#!/bin/sh\n" +
		"'" + realGit + "' \"$@\"\n" +
		"rc=$?\n" +
		"if [ \"$rc\" -eq 0 ] && [ \"$1\" = \"-C\" ] && [ \"$2\" = '" + absSub + "' ]" + armCheck + "; then\n" +
		"  has_others=0; has_ignored=0\n" +
		"  for arg in \"$@\"; do\n" +
		"    case \"$arg\" in --others) has_others=1;; --ignored) has_ignored=1;; esac\n" +
		"  done\n" +
		"  if [ \"$has_others\" -eq 1 ] && [ \"$has_ignored\" -eq 0 ]; then\n" +
		"    cp '" + altGitFile + "' '" + dotGit + ".new' && mv -f '" + dotGit + ".new' '" + dotGit + "'" + disarm + "\n" +
		"  fi\n" +
		"fi\n" +
		"exit $rc\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestSubmoduleReplacingGitfileMidInventoryRejectsAllWritePaths(t *testing.T) {
	for _, tc := range []struct {
		name   string
		issued bool
		rebind bool
	}{
		{"mcp-single-replace", false, false},
		{"mcp-single-rebind", false, true},
		{"mcp-issued-replace", true, false},
		{"mcp-issued-rebind", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := buildRecurseSubmoduleVolumeRepo(t)
			session := connectMCPClient(t, root)

			first := maintainVolumeBatch(t, session)
			if got := applyVolumeBatch(t, session, codeBatchArguments(wireCodePlan(first))); got.Status != autoStatusApplied {
				t.Fatalf("initial establish failed: %+v", got)
			}
			writeVolumeTestFile(t, root, "sub/source.go", "package sub\nfunc Value() int { return 2 }\n")

			existingEntry := ""
			for _, line := range strings.Split(volumeFileText(t, root, "aoci.code.txt"), "\n") {
				if strings.HasPrefix(line, "source.go[") {
					existingEntry = line
					break
				}
			}
			if existingEntry == "" {
				t.Fatal("fixture precondition: missing existing source.go entry")
			}

			var args map[string]any
			if tc.issued {
				next := maintainVolumeBatch(t, session)
				args = codeBatchArguments(wireCodePlan(next))
				entries := args["entries"].([]map[string]any)
				for _, e := range entries {
					if e["path"] == "sub/source.go" {
						if tc.rebind {
							e["new_entry"] = existingEntry
						} else {
							e["new_entry"] = "source.go[CD5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
						}
					}
				}
			} else {
				fp, err := baseline.HashFile(filepath.Join(root, "sub", "source.go"))
				if err != nil {
					t.Fatal(err)
				}
				entryText := "source.go[CD5T]: F:Returns updated submodule constant 2 | R:- | A:- | S:-"
				if tc.rebind {
					entryText = existingEntry
				}
				args = map[string]any{
					"path":          "sub/source.go",
					"new_entry":     entryText,
					"source_sha256": fp.SHA256,
				}
			}

			codeBefore := volumeFileText(t, root, "aoci.code.txt")
			blPath := filepath.Join(root, ".aoci", "baseline.json")
			blBefore := volumeFileText(t, root, ".aoci/baseline.json")
			blStatBefore, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			recDir := filepath.Join(root, ".aoci", "recovery")
			recBefore, _ := os.ReadDir(recDir)

			altGitFile := buildAlternateSubmoduleGitFile(t)
			armFile := ""
			if tc.issued {
				// Arm the wrapper only once the lock is held so pre-lock Assess
				// succeeds and the lock-held AssessWithSnapshot hits the exact
				// mid-inventory gitfile replacement window.
				armFile = filepath.Join(t.TempDir(), "arm-replace")
				prev := beforeVolumeBatchCommitLocked
				t.Cleanup(func() { beforeVolumeBatchCommitLocked = prev })
				beforeVolumeBatchCommitLocked = func(string) {
					if err := os.WriteFile(armFile, []byte("1"), 0o644); err != nil {
						t.Error(err)
					}
				}
			}
			installMidInventoryReplaceSubmoduleGitFileWrapper(t, filepath.Join(root, "sub"), altGitFile, armFile)

			got := applyVolumeBatch(t, session, args)
			if got.Status != autoStatusStopped || got.FormalWritesStarted || got.Applied != 0 {
				t.Fatalf("%s expected zero-write stopped result when .git gitfile is replaced mid-inventory, got status=%s applied=%d formal=%t next=%q findings=%+v",
					tc.name, got.Status, got.Applied, got.FormalWritesStarted, got.NextAction, got.Findings)
			}
			if volumeFileText(t, root, "aoci.code.txt") != codeBefore || volumeFileText(t, root, ".aoci/baseline.json") != blBefore {
				t.Fatalf("%s modified aoci.code.txt or .aoci/baseline.json bytes", tc.name)
			}
			blStatAfter, err := os.Stat(blPath)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(blStatBefore, blStatAfter) || !blStatAfter.ModTime().Equal(blStatBefore.ModTime()) || blStatAfter.Size() != blStatBefore.Size() {
				t.Fatalf("%s touched .aoci/baseline.json stat: before=(%v,%d) after=(%v,%d)",
					tc.name, blStatBefore.ModTime(), blStatBefore.Size(), blStatAfter.ModTime(), blStatAfter.Size())
			}
			recAfter, _ := os.ReadDir(recDir)
			if len(recAfter) != len(recBefore) {
				t.Fatalf("%s left unexpected recovery intents: before=%d after=%d", tc.name, len(recBefore), len(recAfter))
			}
			if !strings.Contains(got.NextAction, "aoci_maintain") {
				t.Fatalf("%s expected next_action to guide aoci_maintain, got %q", tc.name, got.NextAction)
			}
			foundStale := false
			for _, f := range got.Findings {
				if strings.Contains(f.Message, "code_candidate_receipt_stale") || strings.Contains(f.RuleCode, "code_candidate_receipt_stale") {
					foundStale = true
					break
				}
			}
			if !foundStale {
				t.Fatalf("%s expected code_candidate_receipt_stale in findings, got %+v", tc.name, got.Findings)
			}
		})
	}
}

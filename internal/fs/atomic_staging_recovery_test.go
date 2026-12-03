package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func stagingTestDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Fault-injection tests proving that a process killed during AtomicWriteCAS
// while staging either the intent or the swap file leaves a target-bound
// .aoci-tmp-<tag>-<digits> file that SettlePendingAtomicWriteCAS / recovery
// cleans up once no pending exchange remains, while never deleting unrelated
// files, symlinks, or staging files belonging to other targets or unsettled
// exchanges.
func TestAtomicWriteCASCleanupAfterCrashDuringStaging(t *testing.T) {
	for _, stageSuffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
		t.Run("crash_staging_"+strings.TrimPrefix(stageSuffix, ".aoci-cas."), func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "aoci.code.txt")
			otherTarget := filepath.Join(dir, "aoci.meta.txt")
			original := []byte("#AOCI-CODE-VOLUME: 1\n")
			if err := os.WriteFile(target, original, 0o644); err != nil {
				t.Fatal(err)
			}
			// Plant unrelated files that recovery for target must never delete.
			otherStaging := filepath.Join(dir, atomicCASStagingPrefix(otherTarget)+"111222")
			untaggedStaging := filepath.Join(dir, ".aoci-tmp-333444")
			userFile := filepath.Join(dir, ".aoci-tmp-notes.txt")
			for _, p := range []string{otherStaging, untaggedStaging, userFile} {
				if err := os.WriteFile(p, []byte("keep\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			stop := errors.New("simulated_sigkill_during_stage")
			var crashedTmp string
			prev := afterAtomicStageTempWrite
			t.Cleanup(func() { afterAtomicStageTempWrite = prev })
			afterAtomicStageTempWrite = func(stageTarget, tmpPath string) {
				if strings.HasSuffix(stageTarget, stageSuffix) {
					crashedTmp = tmpPath
					panic(stop)
				}
			}
			func() {
				defer func() {
					if r := recover(); r != stop {
						panic(r)
					}
				}()
				_ = AtomicWriteCAS(target, []byte("#AOCI-CODE-VOLUME: 1\nupdated\n"), stagingTestDigest(original))
			}()
			afterAtomicStageTempWrite = prev

			if crashedTmp == "" {
				t.Fatalf("fault hook did not fire for %s", stageSuffix)
			}
			if _, err := os.Lstat(crashedTmp); err != nil {
				t.Fatalf("expected crashed staging file %s to exist: %v", crashedTmp, err)
			}
			if !isAtomicCASStagingName(filepath.Base(crashedTmp), target) {
				t.Fatalf("staging file %s does not match target-bound pattern", filepath.Base(crashedTmp))
			}

			// Recovery settles any pending intent and removes only target's proven staging file.
			if err := SettlePendingAtomicWriteCAS(target); err != nil {
				t.Fatalf("SettlePendingAtomicWriteCAS failed: %v", err)
			}
			if _, err := os.Lstat(crashedTmp); !os.IsNotExist(err) {
				t.Fatalf("crashed staging file %s survived recovery: %v", crashedTmp, err)
			}
			for _, leftover := range []string{target + ".aoci-cas.intent", target + ".aoci-cas.swap"} {
				if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
					t.Fatalf("CAS artifact %s survived recovery", leftover)
				}
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != string(original) {
				t.Fatalf("target must remain untouched: got=%q err=%v", got, err)
			}
			for _, preserved := range []string{otherStaging, untaggedStaging, userFile} {
				if _, err := os.Lstat(preserved); err != nil {
					t.Fatalf("recovery deleted unrelated file %s: %v", preserved, err)
				}
			}
		})
	}
}

func TestRecoverAtomicWriteCASPreservesStagingOnUnsettledExchangeAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "aoci.code.txt")
	if err := os.WriteFile(target, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Unsettled exchange: swap without intent must return ErrAtomicCASRecovery
	// and preserve target's staging file untouched.
	swapPath := target + ".aoci-cas.swap"
	if err := os.WriteFile(swapPath, []byte("unplanned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targetStaging := filepath.Join(dir, atomicCASStagingPrefix(target)+"555666")
	if err := os.WriteFile(targetStaging, []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := SettlePendingAtomicWriteCAS(target)
	if !errors.Is(err, ErrAtomicCASRecovery) {
		t.Fatalf("expected ErrAtomicCASRecovery, got %v", err)
	}
	if _, statErr := os.Lstat(targetStaging); statErr != nil {
		t.Fatalf("staging file must not be removed during unsettled recovery: %v", statErr)
	}

	// Remove the bad swap; now a symlink with the target-bound staging name must
	// still never be removed, while the regular target-bound staging file is removed.
	if err := os.Remove(swapPath); err != nil {
		t.Fatal(err)
	}
	var linkPath string
	if runtime.GOOS != "windows" {
		linkPath = filepath.Join(dir, atomicCASStagingPrefix(target)+"777888")
		if err := os.Symlink(target, linkPath); err != nil {
			t.Fatal(err)
		}
	}
	if err := SettlePendingAtomicWriteCAS(target); err != nil {
		t.Fatalf("settled recovery failed: %v", err)
	}
	if _, statErr := os.Lstat(targetStaging); !os.IsNotExist(statErr) {
		t.Fatalf("regular target staging file should be removed: %v", statErr)
	}
	if linkPath != "" {
		if _, statErr := os.Lstat(linkPath); statErr != nil {
			t.Fatalf("symlink matching staging name must never be removed: %v", statErr)
		}
	}
}

func TestSafeInventoryExcludesAOCIAtomicStagingNamesWithoutMovingIdentity(t *testing.T) {
	tag := atomicCASStagingTag("aoci.code.txt")
	excluded := []string{
		".aoci-tmp-2806959385",
		".aoci-tmp-" + tag + "-2806959385",
		".aoci-tmp-2806959385.bak",
		".aoci-tmp-" + tag + "-2806959385.bak",
		".aoci-create-987654321",
		"sub/.aoci-tmp-12345",
	}
	for _, rel := range excluded {
		cat, src := BuiltInSafetyCategory(rel, SensitiveNameRulesV2)
		if cat != SafetyRuntime || src != "builtin_aoci_runtime" {
			t.Fatalf("BuiltInSafetyCategory(%q) = (%q, %q), want (%q, %q)", rel, cat, src, SafetyRuntime, "builtin_aoci_runtime")
		}
	}
	allowed := []string{
		".aoci-tmp-notes.txt",
		".aoci-tmp-",
		".aoci-tmp-abc",
		".aoci-tmp-zzzzzzzzzzzz-123",
		".aoci-create-notes",
		"foo.aoci-tmp-123",
		"aoci.code.txt",
	}
	for _, rel := range allowed {
		cat, src := BuiltInSafetyCategory(rel, SensitiveNameRulesV2)
		if cat != "" {
			t.Fatalf("BuiltInSafetyCategory(%q) = (%q, %q), want allowed", rel, cat, src)
		}
	}

	// Verify both a Git repo (untracked & unignored staging files) and a non-Git dir
	// exclude crash-left staging files from ManagedCandidates while keeping both
	// RulesIdentity and InclusionExclusionIdentity identical to the clean tree.
	for _, isGit := range []bool{true, false} {
		name := "nongit"
		if isGit {
			name = "git"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			srcFile := filepath.Join(root, "main.go")
			if err := os.WriteFile(srcFile, []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if isGit {
				for _, args := range [][]string{
					{"-C", root, "init", "-q"},
					{"-C", root, "config", "user.email", "t@example.invalid"},
					{"-C", root, "config", "user.name", "t"},
					{"-C", root, "add", "main.go"},
					{"-C", root, "commit", "-q", "-m", "init"},
				} {
					if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
						t.Fatalf("git %v failed: %v %s", args, err, out)
					}
				}
			}

			cleanInv, err := BuildSafeInventory(root, WalkOptions{SensitiveNameRules: SensitiveNameRulesV2})
			if err != nil {
				t.Fatal(err)
			}

			for _, stray := range []string{".aoci-tmp-2806959385", ".aoci-tmp-" + tag + "-999111"} {
				if err := os.WriteFile(filepath.Join(root, stray), []byte("#AOCI-CODE-VOLUME: 1\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			dirtyInv, err := BuildSafeInventory(root, WalkOptions{SensitiveNameRules: SensitiveNameRulesV2})
			if err != nil {
				t.Fatal(err)
			}
			if dirtyInv.Summary.RulesIdentity != cleanInv.Summary.RulesIdentity {
				t.Fatalf("RulesIdentity moved: %s != %s", dirtyInv.Summary.RulesIdentity, cleanInv.Summary.RulesIdentity)
			}
			if dirtyInv.Summary.InclusionExclusionIdentity != cleanInv.Summary.InclusionExclusionIdentity {
				t.Fatalf("InclusionExclusionIdentity moved: %s != %s", dirtyInv.Summary.InclusionExclusionIdentity, cleanInv.Summary.InclusionExclusionIdentity)
			}
			for _, cand := range dirtyInv.ManagedCandidates {
				if strings.HasPrefix(cand, ".aoci-tmp-") {
					t.Fatalf("staging file leaked into ManagedCandidates: %s", cand)
				}
			}
		})
	}
}

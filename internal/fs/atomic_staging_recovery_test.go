package fs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

func stagingTestIntentJSON(t *testing.T, targetBase string, expected, next []byte) []byte {
	t.Helper()
	b, err := json.Marshal(atomicCASIntent{
		Target:         targetBase,
		ExpectedSHA256: stagingTestDigest(expected),
		NewSHA256:      stagingTestDigest(next),
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Fault-injection tests proving that a process killed during AtomicWriteCAS
// while staging either the intent or the swap file leaves a content-proven,
// target-bound .aoci-tmp-<12hex>-<digits> file that recovery removes once no
// exchange remains unsettled, while never deleting unrelated user content,
// hard links, other-target staging files, untagged files, .bak backups, or
// non-digit suffixes.
func TestAtomicWriteCASCleanupAfterCrashDuringStaging(t *testing.T) {
	for _, stageSuffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
		t.Run("crash_staging_"+strings.TrimPrefix(stageSuffix, ".aoci-cas."), func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "aoci.code.txt")
			otherTarget := filepath.Join(dir, "aoci.meta.txt")
			original := []byte("#AOCI-CODE-VOLUME: 1\n")
			updated := []byte("#AOCI-CODE-VOLUME: 1\nupdated\n")
			if err := os.WriteFile(target, original, 0o644); err != nil {
				t.Fatal(err)
			}
			// Plant look-alike files that recovery for target must NEVER delete:
			// - empty files under other target / untagged / .bak / non-digit suffix
			//   (content WOULD pass empty-file proof, locking the name checks M01/M13/M14/M19)
			// - exact target-bound name holding unrelated user bytes / wrong-target intent / extra JSON field
			//   (name matches, locking the content proof)
			// - hard link to a real source file
			srcFile := filepath.Join(dir, "main.go")
			if err := os.WriteFile(srcFile, []byte("package main\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			prefix := atomicCASStagingPrefix(target)
			otherStaging := filepath.Join(dir, atomicCASStagingPrefix(otherTarget)+"111222")
			untaggedStaging := filepath.Join(dir, ".aoci-tmp-333444")
			bakStaging := filepath.Join(dir, prefix+"444555.bak")
			nonDigitStaging := filepath.Join(dir, prefix+"12a")
			nonDigitWord := filepath.Join(dir, prefix+"notes")
			emptySuffix := filepath.Join(dir, prefix)
			unrelatedContent := filepath.Join(dir, prefix+"666777")
			wrongTargetIntent := filepath.Join(dir, prefix+"777888")
			extraFieldIntent := filepath.Join(dir, prefix+"888999")
			hardLinkLookalike := filepath.Join(dir, prefix+"999000")
			userFile := filepath.Join(dir, ".aoci-tmp-notes.txt")

			for _, emptyPath := range []string{otherStaging, untaggedStaging, bakStaging, nonDigitStaging, nonDigitWord, emptySuffix} {
				if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(unrelatedContent, []byte("user bytes unrelated to AOCI\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(wrongTargetIntent, stagingTestIntentJSON(t, "aoci.meta.txt", original, updated), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(extraFieldIntent, []byte(`{"target":"aoci.code.txt","expected_sha256":"`+stagingTestDigest(original)+`","new_sha256":"`+stagingTestDigest(updated)+`","extra":"1"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(srcFile, hardLinkLookalike); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(userFile, []byte("keep\n"), 0o644); err != nil {
				t.Fatal(err)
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
				_ = AtomicWriteCAS(target, updated, stagingTestDigest(original))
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

			// Simulate a fresh restarted process after SIGKILL.
			resetAtomicCASStagingSweepForTest(target)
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
			preserved := []string{
				otherStaging, untaggedStaging, bakStaging, nonDigitStaging, nonDigitWord,
				emptySuffix, unrelatedContent, wrongTargetIntent, extraFieldIntent,
				hardLinkLookalike, userFile, srcFile,
			}
			for _, keep := range preserved {
				if _, err := os.Lstat(keep); err != nil {
					t.Fatalf("recovery deleted preserved file %s: %v", keep, err)
				}
			}
		})
	}
}

// Locks every cleanup call site inside recoverAtomicCAS (killing M05, M08, M10)
// as well as empty-file, intent-JSON, and large-file (>4096B) digest proofs.
func TestRecoverAtomicWriteCASCleansProvenStagingOnEverySettledBranch(t *testing.T) {
	original := []byte("v1-original\n")
	ours := []byte("v2-ours\n")
	boundary := []byte("v3-third-party-boundary\n")
	largeOriginal := bytes.Repeat([]byte("o"), 5000)
	largeOurs := bytes.Repeat([]byte("n"), 5000)
	largeUnrelated := bytes.Repeat([]byte("u"), 5000)

	cases := []struct {
		name            string
		intentOriginal  []byte
		intentOurs      []byte
		targetBytes     []byte
		swapBytes       []byte
		stagingBytes    []byte
		wantTarget      []byte
		wantStagingGone bool
	}{
		{
			name:            "swap_equals_new_pre_exchange_M08",
			intentOriginal:  original,
			intentOurs:      ours,
			targetBytes:     original,
			swapBytes:       ours,
			stagingBytes:    ours,
			wantTarget:      original,
			wantStagingGone: true,
		},
		{
			name:            "swap_equals_expected_post_exchange_M05",
			intentOriginal:  original,
			intentOurs:      ours,
			targetBytes:     ours,
			swapBytes:       original,
			stagingBytes:    ours,
			wantTarget:      ours,
			wantStagingGone: true,
		},
		{
			name:            "target_equals_new_rollback_M10",
			intentOriginal:  original,
			intentOurs:      ours,
			targetBytes:     ours,
			swapBytes:       boundary,
			stagingBytes:    ours,
			wantTarget:      boundary,
			wantStagingGone: true,
		},
		{
			name:            "swap_equals_expected_preimage_bytes_preserved",
			intentOriginal:  original,
			intentOurs:      ours,
			targetBytes:     ours,
			swapBytes:       original,
			stagingBytes:    original,
			wantTarget:      ours,
			wantStagingGone: false,
		},
		{
			name:            "swap_equals_expected_empty_staging",
			intentOriginal:  original,
			intentOurs:      ours,
			targetBytes:     ours,
			swapBytes:       original,
			stagingBytes:    nil,
			wantTarget:      ours,
			wantStagingGone: true,
		},
		{
			name:            "swap_equals_expected_unrelated_staging_preserved",
			intentOriginal:  original,
			intentOurs:      ours,
			targetBytes:     ours,
			swapBytes:       original,
			stagingBytes:    []byte("unrelated user content\n"),
			wantTarget:      ours,
			wantStagingGone: false,
		},
		{
			name:            "large_staging_matches_new_sha256_deleted",
			intentOriginal:  largeOriginal,
			intentOurs:      largeOurs,
			targetBytes:     largeOurs,
			swapBytes:       largeOriginal,
			stagingBytes:    largeOurs,
			wantTarget:      largeOurs,
			wantStagingGone: true,
		},
		{
			name:            "large_staging_unrelated_preserved",
			intentOriginal:  largeOriginal,
			intentOurs:      largeOurs,
			targetBytes:     largeOurs,
			swapBytes:       largeOriginal,
			stagingBytes:    largeUnrelated,
			wantTarget:      largeOurs,
			wantStagingGone: false,
		},
		{
			name:            "large_staging_matches_expected_sha256_preserved",
			intentOriginal:  largeOriginal,
			intentOurs:      largeOurs,
			targetBytes:     largeOurs,
			swapBytes:       largeOriginal,
			stagingBytes:    largeOriginal,
			wantTarget:      largeOurs,
			wantStagingGone: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "aoci.code.txt")
			if err := os.WriteFile(target, tc.targetBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target+".aoci-cas.swap", tc.swapBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target+".aoci-cas.intent", stagingTestIntentJSON(t, "aoci.code.txt", tc.intentOriginal, tc.intentOurs), 0o644); err != nil {
				t.Fatal(err)
			}
			staging := filepath.Join(dir, atomicCASStagingPrefix(target)+"123456")
			if err := os.WriteFile(staging, tc.stagingBytes, 0o644); err != nil {
				t.Fatal(err)
			}
			// Mark target already swept so we prove the pending-intent branches
			// themselves invoke cleanup without relying on the startup sweep.
			markAtomicCASStagingSwept(target)

			if err := SettlePendingAtomicWriteCAS(target); err != nil {
				t.Fatalf("SettlePendingAtomicWriteCAS failed: %v", err)
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != string(tc.wantTarget) {
				t.Fatalf("target=%q want=%q err=%v", got, tc.wantTarget, err)
			}
			_, statErr := os.Lstat(staging)
			if tc.wantStagingGone && !os.IsNotExist(statErr) {
				t.Fatalf("expected staging file %s to be cleaned, statErr=%v", staging, statErr)
			}
			if !tc.wantStagingGone && statErr != nil {
				t.Fatalf("expected unrelated staging file %s to be preserved, statErr=%v", staging, statErr)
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
	// and preserve even an empty (content-provable) staging file untouched.
	swapPath := target + ".aoci-cas.swap"
	if err := os.WriteFile(swapPath, []byte("unplanned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targetStaging := filepath.Join(dir, atomicCASStagingPrefix(target)+"555666")
	if err := os.WriteFile(targetStaging, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := SettlePendingAtomicWriteCAS(target)
	if !errors.Is(err, ErrAtomicCASRecovery) {
		t.Fatalf("expected ErrAtomicCASRecovery, got %v", err)
	}
	if _, statErr := os.Lstat(targetStaging); statErr != nil {
		t.Fatalf("staging file must not be removed during unsettled recovery: %v", statErr)
	}

	// Remove the bad swap; now a symlink pointing at a file holding valid
	// target-matching CAS intent JSON (which would pass content proof if Lstat
	// were dropped, killing M06) must never be removed, while the regular empty
	// target-bound staging file is removed.
	if err := os.Remove(swapPath); err != nil {
		t.Fatal(err)
	}
	intentDest := filepath.Join(dir, "intent-dest.json")
	if err := os.WriteFile(intentDest, stagingTestIntentJSON(t, "aoci.code.txt", []byte("v1\n"), []byte("v2\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	var linkPath string
	if runtime.GOOS != "windows" {
		linkPath = filepath.Join(dir, atomicCASStagingPrefix(target)+"777888")
		if err := os.Symlink(intentDest, linkPath); err != nil {
			t.Fatal(err)
		}
	}
	resetAtomicCASStagingSweepForTest(target)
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

// Locks best-effort error policy (M20): ReadDir failure (0300 directory) and
// os.Remove failure during staging cleanup must never fail SettlePendingAtomicWriteCAS
// or AtomicWriteCAS.
func TestAtomicStagingCleanupIsBestEffortOnReadDirAndRemoveErrors(t *testing.T) {
	t.Run("remove_error_is_best_effort", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		original := []byte("v1\n")
		if err := os.WriteFile(target, original, 0o644); err != nil {
			t.Fatal(err)
		}
		staging := filepath.Join(dir, atomicCASStagingPrefix(target)+"111222")
		if err := os.WriteFile(staging, nil, 0o644); err != nil {
			t.Fatal(err)
		}

		prev := removeAtomicCASStagingFile
		t.Cleanup(func() { removeAtomicCASStagingFile = prev })
		called := 0
		removeAtomicCASStagingFile = func(string) error {
			called++
			return os.ErrPermission
		}

		resetAtomicCASStagingSweepForTest(target)
		if err := SettlePendingAtomicWriteCAS(target); err != nil {
			t.Fatalf("SettlePendingAtomicWriteCAS must stay best-effort on remove error: %v", err)
		}
		if called == 0 {
			t.Fatal("expected cleanup to attempt removing the proven staging file")
		}
		if err := AtomicWriteCAS(target, []byte("v2\n"), stagingTestDigest(original)); err != nil {
			t.Fatalf("AtomicWriteCAS must succeed despite staging remove error: %v", err)
		}
	})

	t.Run("unreadable_0300_directory_returns_nil", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("0300 directory permission test requires non-root POSIX")
		}
		parent := t.TempDir()
		dir := filepath.Join(parent, "wo")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, "aoci.code.txt")
		original := []byte("v1\n")
		if err := os.WriteFile(target, original, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		resetAtomicCASStagingSweepForTest(target)
		if err := SettlePendingAtomicWriteCAS(target); err != nil {
			t.Fatalf("SettlePendingAtomicWriteCAS in 0300 dir must return nil: %v", err)
		}
		// Directly invoke cleanupAtomicCASStagingBestEffort while dir is 0300
		// so os.ReadDir error handling inside the cleanup helper itself is locked (N12).
		cleanupAtomicCASStagingBestEffort(target, nil)
		resetAtomicCASStagingSweepForTest(target)
		if err := RecoverAtomicWriteCAS(target); err != nil {
			t.Fatalf("RecoverAtomicWriteCAS in 0300 dir must return nil: %v", err)
		}
		resetAtomicCASStagingSweepForTest(target)
		if err := AtomicWriteCAS(target, []byte("v2\n"), stagingTestDigest(original)); err != nil {
			t.Fatalf("AtomicWriteCAS in 0300 dir must return nil: %v", err)
		}
	})
}

// Locks steady-state cost: after the once-per-process startup sweep on a clean
// target, subsequent SettlePendingAtomicWriteCAS calls do not scan the directory
// when no .aoci-cas.{intent,swap} file is present.
func TestSettlePendingAtomicWriteCASStartupSweepRunsAtMostOnce(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "aoci.code.txt")
	if err := os.WriteFile(target, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resetAtomicCASStagingSweepForTest(target)
	if err := SettlePendingAtomicWriteCAS(target); err != nil {
		t.Fatal(err)
	}
	// Plant an empty staging file without any .aoci-cas.{intent,swap} AFTER the
	// startup sweep has run; a steady-state SettlePending call must not ReadDir.
	late := filepath.Join(dir, atomicCASStagingPrefix(target)+"909090")
	if err := os.WriteFile(late, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SettlePendingAtomicWriteCAS(target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(late); err != nil {
		t.Fatalf("steady-state SettlePending must not scan the directory again: %v", err)
	}
}

func TestIsProvenCASIntentBytesStrictValidation(t *testing.T) {
	shaA := stagingTestDigest([]byte("a"))
	shaB := stagingTestDigest([]byte("b"))
	valid := []byte(`{"target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"}`)
	if !isProvenCASIntentBytes(valid, "aoci.code.txt") {
		t.Fatal("expected valid intent JSON to match")
	}
	invalidCases := []struct {
		name string
		data string
	}{
		{"wrong_target", `{"target":"aoci.meta.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"}`},
		{"missing_target", `{"expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"}`},
		{"extra_key", `{"target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `","k":"v"}`},
		{"duplicate_key", `{"target":"aoci.code.txt","target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"}`},
		{"trailing_bytes", `{"target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"} trailing`},
		{"trailing_newline", `{"target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"}` + "\n"},
		{"trailing_space", `{"target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"} `},
		{"leading_space", ` {"target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"}`},
		{"leading_newline", "\n" + `{"target":"aoci.code.txt","expected_sha256":"` + shaA + `","new_sha256":"` + shaB + `"}`},
		{"uppercase_sha", `{"target":"aoci.code.txt","expected_sha256":"` + strings.ToUpper(shaA) + `","new_sha256":"` + shaB + `"}`},
		{"short_sha", `{"target":"aoci.code.txt","expected_sha256":"abc","new_sha256":"` + shaB + `"}`},
	}
	for _, tc := range invalidCases {
		if isProvenCASIntentBytes([]byte(tc.data), "aoci.code.txt") {
			t.Fatalf("case %s should have been rejected", tc.name)
		}
	}
}

func TestSafeInventoryExcludesAOCIAtomicArtifactsStrictlyWithoutMovingIdentity(t *testing.T) {
	tag := atomicCASStagingTag("aoci.code.txt")
	excluded := []string{
		".aoci-tmp-2806959385",
		".aoci-tmp-" + tag + "-2806959385",
		".aoci-tmp-2806959385.bak",
		".aoci-tmp-" + tag + "-2806959385.bak",
		".aoci-create-987654321",
		"sub/.aoci-tmp-12345",
		"aoci.code.txt.aoci-cas.intent",
		"aoci.code.txt.aoci-cas.swap",
		"aoci.code.txt.aoci-cas.swap.capture",
		"aoci.code.txt.aoci-cas.swap.exchange-backup",
		"sub/AGENTS.md.aoci-cas.intent",
	}
	for _, rel := range excluded {
		if !IsAOCIAtomicArtifactPath(rel) {
			t.Fatalf("IsAOCIAtomicArtifactPath(%q) = false, want true", rel)
		}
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
		".aoci-tmp-" + strings.ToUpper(tag) + "-123", // exact lowercase required
		".AOCI-TMP-123",                              // exact lowercase required
		".aoci-tmp-123.BAK",                          // exact lowercase required
		".aoci-create-notes",
		".AOCI-CREATE-123",
		"foo.aoci-tmp-123",
		"aoci.code.txt",
		"aoci.code.txt.aoci-cas-conflict.abcdef123456.1700000000", // conflict quarantine stays visible
		"aoci.code.txt.AOCI-CAS.INTENT",                           // exact lowercase required
		".aoci-cas.intent",                                        // missing target prefix
		".aoci-tmp-123/",                                          // trailing slash directory
		".aoci-tmp-" + tag + "-222/inner.txt",                     // files inside a directory of that name stay allowed
	}
	for _, rel := range allowed {
		if IsAOCIAtomicArtifactPath(rel) {
			t.Fatalf("IsAOCIAtomicArtifactPath(%q) = true, want false", rel)
		}
		cat, src := BuiltInSafetyCategory(rel, SensitiveNameRulesV2)
		if cat != "" {
			t.Fatalf("BuiltInSafetyCategory(%q) = (%q, %q), want allowed", rel, cat, src)
		}
	}

	// Verify both a Git repo (untracked & unignored artifacts) and a non-Git dir
	// exclude crash-left staging/CAS files from ManagedCandidates, keep a file
	// inside a directory named .aoci-tmp-<tag>-222/ visible (files-only rule),
	// and preserve RulesIdentity and InclusionExclusionIdentity vs the clean tree.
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
			// Directory with a look-alike staging name holding a regular file must NOT be pruned.
			lookalikeDir := filepath.Join(root, ".aoci-tmp-"+tag+"-222")
			if err := os.Mkdir(lookalikeDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lookalikeDir, "inner.go"), []byte("package inner\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if isGit {
				for _, args := range [][]string{
					{"-C", root, "init", "-q"},
					{"-C", root, "config", "user.email", "t@example.invalid"},
					{"-C", root, "config", "user.name", "t"},
					{"-C", root, "add", "-A"},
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
			foundInner := false
			for _, cand := range cleanInv.ManagedCandidates {
				if cand == ".aoci-tmp-"+tag+"-222/inner.go" {
					foundInner = true
				}
			}
			if !foundInner {
				t.Fatalf("file inside look-alike directory must stay visible (files-only): candidates=%v", cleanInv.ManagedCandidates)
			}

			for _, stray := range []string{
				".aoci-tmp-2806959385",
				".aoci-tmp-" + tag + "-999111",
				"aoci.code.txt.aoci-cas.intent",
				"aoci.code.txt.aoci-cas.swap",
			} {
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
				if IsAOCIAtomicArtifactPath(cand) {
					t.Fatalf("AOCI atomic artifact leaked into ManagedCandidates: %s", cand)
				}
			}
		})
	}
}

func TestAtomicWriteCASSweepsReceiptlessTargetBoundStagingLeftover(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	v1 := []byte("{\"version\":1}\n")
	v2 := []byte("{\"version\":2}\n")
	if err := os.WriteFile(target, v1, 0o644); err != nil {
		t.Fatal(err)
	}
	sumHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	tag := atomicCASStagingTag(target)
	intentStaging := filepath.Join(dir, ".aoci-tmp-"+tag+"-100001")
	emptyStaging := filepath.Join(dir, ".aoci-tmp-"+tag+"-100002")
	unrelatedStaging := filepath.Join(dir, ".aoci-tmp-"+tag+"-100003")

	intentJSON, err := json.Marshal(atomicCASIntent{
		Target:         filepath.Base(target),
		ExpectedSHA256: sumHex(v1),
		NewSHA256:      sumHex(v2),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(intentStaging, intentJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(emptyStaging, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unrelatedStaging, []byte("unproven partial bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := AtomicWriteCAS(target, v2, sumHex(v1)); err != nil {
		t.Fatalf("AtomicWriteCAS failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(v2) {
		t.Fatalf("target content mismatch: got=%q err=%v", got, err)
	}
	for _, removed := range []string{intentStaging, emptyStaging} {
		if _, err := os.Lstat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected content-proven staging leftover %s to be swept on AtomicWriteCAS, err=%v", filepath.Base(removed), err)
		}
	}
	if _, err := os.Lstat(unrelatedStaging); err != nil {
		t.Fatalf("unrelated non-empty staging file must not be deleted: %v", err)
	}
}

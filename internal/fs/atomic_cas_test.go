package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAtomicWriteCASPreservesChangedPreimage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.txt")
	original := []byte("original\n")
	external := []byte("external\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original)
	expected := hex.EncodeToString(digest[:])
	if err := os.WriteFile(path, external, 0o644); err != nil {
		t.Fatal(err)
	}
	err := AtomicWriteCAS(path, []byte("ours\n"), expected)
	if err == nil || !errors.Is(err, ErrAtomicCASConflict) {
		t.Fatalf("preimage变化必须返回CAS冲突: %v", err)
	}
	current, readErr := os.ReadFile(path)
	if readErr != nil || string(current) != string(external) {
		t.Fatalf("CAS冲突必须保留外部内容: err=%v current=%q", readErr, current)
	}
}

func TestAtomicWriteCASSucceedsWithCapturedPreimage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.txt")
	original := []byte("original\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	originalInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original)
	if err := AtomicWriteCAS(path, []byte("ours\n"), hex.EncodeToString(digest[:])); err != nil {
		t.Fatalf("CAS写入失败: %v", err)
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != "ours\n" {
		t.Fatalf("CAS写入结果异常: err=%v current=%q", err, current)
	}
	if matches, err := filepath.Glob(path + ".aoci-cas.*"); err != nil || len(matches) != 0 {
		t.Fatalf("成功后不得残留CAS恢复资产: err=%v matches=%v", err, matches)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != originalInfo.Mode().Perm() {
		t.Fatalf("CAS必须保留平台实际目标权限: err=%v mode=%v want=%v",
			err, info.Mode().Perm(), originalInfo.Mode().Perm())
	}
}

func TestAtomicWriteCASPreservesChangeAtReplacementBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.txt")
	original := []byte("original\n")
	external := []byte("external-at-boundary\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original)
	expected := hex.EncodeToString(digest[:])
	previousHook := beforeAtomicCASExchange
	beforeAtomicCASExchange = func(target string) {
		if err := os.WriteFile(target, external, 0o644); err != nil {
			t.Fatalf("注入替换边界外部写入失败: %v", err)
		}
	}
	t.Cleanup(func() { beforeAtomicCASExchange = previousHook })

	err := AtomicWriteCAS(path, []byte("ours\n"), expected)
	if err == nil || !errors.Is(err, ErrAtomicCASConflict) {
		t.Fatalf("替换边界变化必须返回CAS冲突: %v", err)
	}
	current, readErr := os.ReadFile(path)
	if readErr != nil || string(current) != string(external) {
		t.Fatalf("CAS冲突必须恢复交换瞬间的外部内容: err=%v current=%q", readErr, current)
	}
	if matches, globErr := filepath.Glob(path + ".aoci-cas.*"); globErr != nil || len(matches) != 0 {
		t.Fatalf("已安全回滚的冲突不得残留恢复资产: err=%v matches=%v", globErr, matches)
	}
}

func TestAtomicWriteCASStopsWhenPlatformExchangeUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.txt")
	original := []byte("original\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original)
	previousExchange := exchangeAtomicPathsPlatform
	nativeErr := syscall.Errno(32)
	exchangeAtomicPathsPlatform = func(string, string) error {
		return fmt.Errorf("injected failure at private/target.txt: %w", nativeErr)
	}
	t.Cleanup(func() { exchangeAtomicPathsPlatform = previousExchange })
	err := AtomicWriteCAS(path, []byte("must-not-apply\n"), hex.EncodeToString(digest[:]))
	if err == nil || !errors.Is(err, ErrAtomicCASUnavailable) {
		t.Fatalf("平台交换不可用时必须明确停止: %v", err)
	}
	if !errors.Is(err, nativeErr) {
		t.Fatalf("atomic exchange lost the native error: %v", err)
	}
	if facts := AtomicCASFailureFacts(err); facts != "operation=exchange os_error=32" {
		t.Fatalf("expected only the operation and native code, got %q", facts)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != string(original) {
		t.Fatalf("不可用停点必须保留preimage: err=%v data=%q", err, data)
	}
	if matches, globErr := filepath.Glob(path + ".aoci-cas.*"); globErr != nil || len(matches) != 0 {
		t.Fatalf("安全停止后不得残留未应用恢复资产: err=%v matches=%v", globErr, matches)
	}
}

func TestAtomicCASFailureFactsKeepUnsupportedFilesystemGuidance(t *testing.T) {
	nativeErr := syscall.Errno(5)
	cause := &unsupportedAtomicExchangeFilesystemError{
		name:  "ReFS",
		error: fmt.Errorf("exchange of /private/target.txt: %w", nativeErr),
	}
	err := &atomicCASOperationError{"exchange", cause}
	want := "operation=exchange atomic_exchange_unsupported_filesystem[ReFS] required_filesystem=NTFS os_error=5"
	if facts := AtomicCASFailureFacts(err); facts != want {
		t.Fatalf("expected guidance and bounded native facts, got %q", facts)
	}
}

func TestAtomicCASFailureFactsReasonsAndFilesystemValidation(t *testing.T) {
	t.Run("non_cas_error_returns_empty", func(t *testing.T) {
		if facts := AtomicCASFailureFacts(errors.New("plain error")); facts != "" {
			t.Fatalf("expected empty facts for non-CAS error, got %q", facts)
		}
	})

	t.Run("lock_timeout", func(t *testing.T) {
		err := WrapAtomicCASOperationError("acquire_lock", fmt.Errorf("lock held at /private/repo/.aoci/lock: %w", ErrLockTimeout))
		if got, want := AtomicCASFailureFacts(err), "operation=acquire_lock reason=lock_timeout"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		errWithErrno := WrapAtomicCASOperationError("acquire_lock", fmt.Errorf("%w: %w", ErrLockTimeout, syscall.Errno(11)))
		if got, want := AtomicCASFailureFacts(errWithErrno), "operation=acquire_lock reason=lock_timeout os_error=11"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("recovery_required", func(t *testing.T) {
		err := WrapAtomicCASOperationError("settle_recovery", fmt.Errorf("unprovable /private/aoci.code.txt: %w", ErrAtomicCASRecovery))
		if got, want := AtomicCASFailureFacts(err), "operation=settle_recovery reason=recovery_required"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		// Real AtomicWriteCAS path: swap-only leftover triggers delete-only
		// settle_recovery refusal with ErrAtomicCASRecovery on every OS.
		path := filepath.Join(t.TempDir(), "asset.txt")
		original := []byte("original\n")
		if writeErr := os.WriteFile(path, original, 0o644); writeErr != nil {
			t.Fatal(writeErr)
		}
		if writeErr := os.WriteFile(path+".aoci-cas.swap", []byte("orphan swap\n"), 0o644); writeErr != nil {
			t.Fatal(writeErr)
		}
		digest := sha256.Sum256(original)
		casErr := AtomicWriteCAS(path, []byte("next\n"), hex.EncodeToString(digest[:]))
		if !errors.Is(casErr, ErrAtomicCASRecovery) {
			t.Fatalf("expected ErrAtomicCASRecovery, got %v", casErr)
		}
		if got, want := AtomicCASFailureFacts(casErr), "operation=settle_recovery reason=recovery_required"; got != want {
			t.Fatalf("real AtomicWriteCAS recovery facts: got %q, want %q", got, want)
		}
	})

	t.Run("permission_denied", func(t *testing.T) {
		err := WrapAtomicCASOperationError("stage_swap", fmt.Errorf("open /private/aoci.code.txt: %w", os.ErrPermission))
		if got, want := AtomicCASFailureFacts(err), "operation=stage_swap reason=permission_denied"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		errWithErrno := WrapAtomicCASOperationError("stage_swap", fmt.Errorf("%w: %w", os.ErrPermission, syscall.Errno(13)))
		if got, want := AtomicCASFailureFacts(errWithErrno), "operation=stage_swap reason=permission_denied os_error=13"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("invalid_or_overlong_filesystem_names_omitted", func(t *testing.T) {
		wantOmitted := "operation=exchange atomic_exchange_unsupported_filesystem required_filesystem=NTFS os_error=5"
		for _, badName := range []string{
			"",
			"FAT-32",
			"exFAT\x1b[31m",
			"NTFS space",
			"ReFS/bad",
			strings.Repeat("A", 33),
		} {
			cause := &unsupportedAtomicExchangeFilesystemError{
				name:  badName,
				error: fmt.Errorf("exchange failed: %w", syscall.Errno(5)),
			}
			err := &atomicCASOperationError{"exchange", cause}
			if got := AtomicCASFailureFacts(err); got != wantOmitted {
				t.Fatalf("bad filesystem name %q: got %q, want %q", badName, got, wantOmitted)
			}
		}
		maxValid := strings.Repeat("F", 32)
		cause := &unsupportedAtomicExchangeFilesystemError{
			name:  maxValid,
			error: fmt.Errorf("exchange failed: %w", syscall.Errno(5)),
		}
		err := &atomicCASOperationError{"exchange", cause}
		wantIncluded := "operation=exchange atomic_exchange_unsupported_filesystem[" + maxValid + "] required_filesystem=NTFS os_error=5"
		if got := AtomicCASFailureFacts(err); got != wantIncluded {
			t.Fatalf("32-char valid filesystem name: got %q, want %q", got, wantIncluded)
		}
	})

	t.Run("operation_whitelist_enforced", func(t *testing.T) {
		for _, op := range []string{
			"resolve_target",
			"acquire_lock",
			"settle_recovery",
			"stat_target",
			"write_intent",
			"stage_swap",
			"exchange",
		} {
			err := WrapAtomicCASOperationError(op, errors.New("boom"))
			if got, want := AtomicCASFailureFacts(err), "operation="+op; got != want {
				t.Fatalf("allowed operation %q: got %q, want %q", op, got, want)
			}
		}
		for _, badOp := range []string{"", "unknown_op", "exchange extra", "exchange\nline", "EXCHANGE"} {
			wrapped := WrapAtomicCASOperationError(badOp, fmt.Errorf("failed: %w", os.ErrPermission))
			if got := AtomicCASFailureFacts(wrapped); got != "" {
				t.Fatalf("unknown wrapped operation %q must produce empty facts, got %q", badOp, got)
			}
			direct := &atomicCASOperationError{operation: badOp, error: os.ErrPermission}
			if got := AtomicCASFailureFacts(direct); got != "" {
				t.Fatalf("unknown direct operation %q must produce empty facts, got %q", badOp, got)
			}
		}
	})

	t.Run("zero_errno_omitted", func(t *testing.T) {
		err := WrapAtomicCASOperationError("exchange", syscall.Errno(0))
		if got, want := AtomicCASFailureFacts(err), "operation=exchange"; got != want {
			t.Fatalf("zero errno must be omitted: got %q, want %q", got, want)
		}
	})

	t.Run("reason_precedence_over_permission", func(t *testing.T) {
		lockAndPerm := WrapAtomicCASOperationError("acquire_lock", fmt.Errorf("%w: %w", ErrLockTimeout, os.ErrPermission))
		if got, want := AtomicCASFailureFacts(lockAndPerm), "operation=acquire_lock reason=lock_timeout"; got != want {
			t.Fatalf("lock_timeout must take precedence over permission_denied: got %q, want %q", got, want)
		}
		recAndPerm := WrapAtomicCASOperationError("settle_recovery", fmt.Errorf("%w: %w", ErrAtomicCASRecovery, os.ErrPermission))
		if got, want := AtomicCASFailureFacts(recAndPerm), "operation=settle_recovery reason=recovery_required"; got != want {
			t.Fatalf("recovery_required must take precedence over permission_denied: got %q, want %q", got, want)
		}
	})
}

func TestAtomicWriteCASRealLockTimeoutReportsBoundedFacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.txt")
	original := []byte("original\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	absTarget, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	heldLock, err := acquireLockWith(atomicCASLockPath(absTarget), DefaultLockTimeout, 0)
	if err != nil {
		t.Fatalf("acquire real CAS lock: %v", err)
	}
	defer heldLock.Release()

	prevTimeout := atomicCASLockTimeout
	atomicCASLockTimeout = 80 * time.Millisecond
	t.Cleanup(func() { atomicCASLockTimeout = prevTimeout })

	digest := sha256.Sum256(original)
	casErr := AtomicWriteCAS(path, []byte("next\n"), hex.EncodeToString(digest[:]))
	if !errors.Is(casErr, ErrLockTimeout) {
		t.Fatalf("expected ErrLockTimeout while CAS lock is held, got %v", casErr)
	}
	if got, want := AtomicCASFailureFacts(casErr), "operation=acquire_lock reason=lock_timeout"; got != want {
		t.Fatalf("real lock timeout facts: got %q, want %q", got, want)
	}
	current, readErr := os.ReadFile(path)
	if readErr != nil || string(current) != string(original) {
		t.Fatalf("timed-out CAS write changed target: err=%v data=%q", readErr, current)
	}
	if matches, globErr := filepath.Glob(path + ".aoci-cas.*"); globErr != nil || len(matches) != 0 {
		t.Fatalf("timed-out CAS write left exchange artifacts: err=%v matches=%v", globErr, matches)
	}
}

func TestAtomicWriteCASRealReadOnlyDirReportsWriteIntentPermissionDenied(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Chmod(0o555) on Windows sets FILE_ATTRIBUTE_READONLY and does not block file creation inside an NTFS directory")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses POSIX read-only directory permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "asset.txt")
	original := []byte("original\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original)
	expected := hex.EncodeToString(digest[:])

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	casErr := AtomicWriteCAS(path, []byte("next\n"), expected)
	_ = os.Chmod(dir, 0o755)
	if !errors.Is(casErr, os.ErrPermission) {
		t.Fatalf("expected os.ErrPermission in read-only directory, got %v", casErr)
	}
	var errno syscall.Errno
	if !errors.As(casErr, &errno) || errno == 0 {
		t.Fatalf("expected non-zero syscall.Errno from read-only directory write_intent, got %v", casErr)
	}
	want := fmt.Sprintf("operation=write_intent reason=permission_denied os_error=%d", errno)
	if got := AtomicCASFailureFacts(casErr); got != want {
		t.Fatalf("real read-only dir facts: got %q, want %q", got, want)
	}
	current, readErr := os.ReadFile(path)
	if readErr != nil || string(current) != string(original) {
		t.Fatalf("failed write_intent changed target: err=%v data=%q", readErr, current)
	}
	if matches, globErr := filepath.Glob(path + ".aoci-cas.*"); globErr != nil || len(matches) != 0 {
		t.Fatalf("failed write_intent left exchange artifacts: err=%v matches=%v", globErr, matches)
	}
	if err := AtomicWriteCAS(path, []byte("next\n"), expected); err != nil {
		t.Fatalf("CAS write after restoring directory permissions failed: %v", err)
	}
}

func TestAtomicWriteCASRealStageSwapFailureReportsBoundedFacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.txt")
	original := []byte("original\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original)
	swapPath := path + ".aoci-cas.swap"

	var heldFile *os.File
	prevHook := afterAtomicCASIntent
	afterAtomicCASIntent = func(absTarget string) {
		dirPath := absTarget + ".aoci-cas.swap"
		if err := os.Mkdir(dirPath, 0o755); err != nil {
			t.Fatalf("plant blocking swap directory: %v", err)
		}
		// Keep a handle open inside the directory so Windows MoveFileEx fallback
		// also cannot rename the blocking directory aside.
		f, err := os.Create(filepath.Join(dirPath, "hold"))
		if err != nil {
			t.Fatalf("create open handle inside blocking swap directory: %v", err)
		}
		heldFile = f
	}
	t.Cleanup(func() {
		afterAtomicCASIntent = prevHook
		if heldFile != nil {
			_ = heldFile.Close()
		}
		_ = os.RemoveAll(swapPath)
	})

	casErr := AtomicWriteCAS(path, []byte("next\n"), hex.EncodeToString(digest[:]))
	if heldFile != nil {
		_ = heldFile.Close()
		heldFile = nil
	}
	if casErr == nil {
		t.Fatal("expected stage_swap failure when swap path is a blocking directory")
	}
	var errno syscall.Errno
	if !errors.As(casErr, &errno) || errno == 0 {
		t.Fatalf("expected non-zero syscall.Errno from real stage_swap failure, got %v", casErr)
	}
	facts := AtomicCASFailureFacts(casErr)
	if runtime.GOOS == "windows" {
		wantErrno := fmt.Sprintf("os_error=%d", errno)
		if !strings.HasPrefix(facts, "operation=stage_swap ") || !strings.Contains(facts, wantErrno) {
			t.Fatalf("windows stage_swap facts = %q, want prefix %q and %q", facts, "operation=stage_swap ", wantErrno)
		}
	} else {
		want := fmt.Sprintf("operation=stage_swap os_error=%d", errno)
		if facts != want {
			t.Fatalf("posix stage_swap facts = %q, want %q", facts, want)
		}
	}
	if _, statErr := os.Lstat(path + ".aoci-cas.intent"); !os.IsNotExist(statErr) {
		t.Fatalf("failed stage_swap must remove intent file, statErr=%v", statErr)
	}
	current, readErr := os.ReadFile(path)
	if readErr != nil || string(current) != string(original) {
		t.Fatalf("failed stage_swap changed target: err=%v data=%q", readErr, current)
	}
}

func TestAtomicWriteCASRealPostExchangeSettleFailureReportsBoundedFacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.txt")
	original := []byte("original\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(original)

	prevExchange := exchangeAtomicPathsPlatform
	exchangeAtomicPathsPlatform = func(first, second string) error {
		// Remove the intent while leaving swap on disk so post-exchange
		// recoverAtomicCAS fails closed with ErrAtomicCASRecovery on every OS.
		if err := os.Remove(first + ".aoci-cas.intent"); err != nil {
			t.Fatalf("remove intent during simulated exchange interruption: %v", err)
		}
		return errors.New("simulated exchange interruption")
	}
	t.Cleanup(func() { exchangeAtomicPathsPlatform = prevExchange })

	casErr := AtomicWriteCAS(path, []byte("next\n"), hex.EncodeToString(digest[:]))
	if !errors.Is(casErr, ErrAtomicCASRecovery) {
		t.Fatalf("expected ErrAtomicCASRecovery from post-exchange settle failure, got %v", casErr)
	}
	if got, want := AtomicCASFailureFacts(casErr), "operation=settle_recovery reason=recovery_required"; got != want {
		t.Fatalf("post-exchange settle_recovery facts: got %q, want %q", got, want)
	}
	current, readErr := os.ReadFile(path)
	if readErr != nil || string(current) != string(original) {
		t.Fatalf("post-exchange settle failure changed target: err=%v data=%q", readErr, current)
	}
}

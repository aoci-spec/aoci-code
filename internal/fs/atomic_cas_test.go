package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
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
}

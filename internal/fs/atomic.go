// Atomic write utilities: the one channel through which the whole program writes to disk
// Index entry: atomic.go[FAT9AT]
//
// Flow: write a temporary file in the target's directory, fsync, close, rename over the target.
// Design note: rename is atomic only when source and target share a filesystem, and the target's own directory
// is the only hard guarantee: the hooks installer writes files outside the repository such as ~/.claude, where a fixed tmp directory would fail with EXDEV across filesystems.
// Temporary files use `.aoci-tmp-<digits>` (plain AtomicWrite), `.aoci-tmp-<12hex>-<digits>` (target-bound AtomicWriteCAS), or `.aoci-create-<digits>` (AtomicCreateCAS) so Safe Inventory excludes them as runtime artifacts.
//
// Windows semantics: Go's os.Rename uses MOVEFILE_REPLACE_EXISTING on Windows and normally overwrites an
// existing target; when the overwrite fails, the fallback renames the target to a same-directory backup and
// retries, restoring the backup if the retry fails, so the old bytes are destroyed at no step (PR #7); it is never the default path.
//
// Failure semantics: any in-process error cleans up the temporary file and leaves the original as it was, so a
// process killed mid-write leaves no half-written target. A hard kill (SIGKILL or power loss) before the rename
// can still leave a staging file on disk: AtomicWriteCAS recovery removes content-proven target-bound staging files
// on a best-effort basis once no exchange remains pending, and Safe Inventory excludes AOCI staging names so any
// remaining untagged staging file never enters managed candidates and may be removed manually.
// Durability trade-off (recorded): the parent directory is not fsynced; in an extreme power loss the rename may
// revert to the old file, but both states are complete (consistency is intact), which buys a simple write path, a standard trade-off.
package fs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrAtomicCASConflict means the target changed after planning and before the final replacement.
var ErrAtomicCASConflict = errors.New("原子写入preimage CAS冲突")

// ErrAtomicCASRecovery means the last CAS was interrupted by an external concurrent change and left a preserved copy that needs a human decision.
var ErrAtomicCASRecovery = errors.New("原子写入CAS恢复需要裁决")

// ErrAtomicCASUnavailable means the platform or filesystem offers no atomic path exchange.
var ErrAtomicCASUnavailable = errors.New("原子写入CAS不可用")

// ErrAtomicCreateConflict means an absent-target transaction lost its CAS
// race. The existing target is never replaced or removed.
var ErrAtomicCreateConflict = errors.New("原子创建preimage CAS冲突")

// ErrAtomicCreateUnavailable means the platform cannot publish a prepared
// file atomically with no-replace semantics.
var ErrAtomicCreateUnavailable = errors.New("原子创建CAS不可用")

type atomicCASIntent struct {
	Target         string `json:"target,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256"`
	NewSHA256      string `json:"new_sha256"`
}

const (
	maxAtomicCASIntentBytes   = 4096
	maxAtomicCASReadOnlyBytes = 16 << 20 // 16 MiB upper bound on read-only / delete-only swap or target reads
)

var (
	errAtomicCASNonRegularFile = errors.New("exchange file is not a regular file")
	errAtomicCASFileTooLarge   = errors.New("exchange file exceeds read size limit")
)

var atomicCASExchangeSuffixes = []string{
	".aoci-cas.intent",
	".aoci-cas.swap",
	".aoci-cas.swap.capture",
	".aoci-cas.swap.exchange-backup",
}

// AtomicCASExchangeSuffixes returns the four exchange-artifact suffixes beside
// a guarded formal asset or Baseline that block reads and surface as
// recovery_pending when left on disk.
func AtomicCASExchangeSuffixes() []string {
	return append([]string(nil), atomicCASExchangeSuffixes...)
}

// AtomicCASSettleReason classifies whether a pending AtomicWriteCAS exchange
// beside a target can be settled strictly by deleting exchange files.
type AtomicCASSettleReason string

const (
	AtomicCASSettleNone       AtomicCASSettleReason = ""
	AtomicCASSettleOK         AtomicCASSettleReason = "settleable"
	AtomicCASSettleOversize   AtomicCASSettleReason = "oversize"
	AtomicCASSettleUnprovable AtomicCASSettleReason = "unprovable"
)

// atomicCASSwapLimit bounds read-only and delete-only swap streaming relative
// to the guarded asset's own size: max(16 MiB, 4*targetSize + 1 MiB). A swap
// holds the prior or next version of the same asset, so legitimate large assets
// (>16 MiB Baseline or Volume) remain settleable while disproportionate hostile
// sparse swaps fail closed immediately via fstat.
func atomicCASSwapLimit(targetSize int64) int64 {
	limit := int64(maxAtomicCASReadOnlyBytes)
	if targetSize > 0 {
		const maxSafeTarget = (1<<62 - (1 << 20)) / 4
		if targetSize >= maxSafeTarget {
			return 1 << 62
		}
		if scaled := 4*targetSize + (1 << 20); scaled > limit {
			limit = scaled
		}
	}
	return limit
}

// hasOtherAtomicExchangeArtifact reports whether any non-intent exchange
// artifact other than ignorePath exists beside targetPath. It prevents an
// intent-only branch from deleting the intent while leaving a foreign-platform
// exchange artifact (such as .exchange-backup on Linux) orphaned on disk.
func hasOtherAtomicExchangeArtifact(targetPath, ignorePath string) (bool, error) {
	for _, suffix := range atomicCASExchangeSuffixes {
		if suffix == ".aoci-cas.intent" {
			continue
		}
		p := targetPath + suffix
		if p == ignorePath {
			continue
		}
		_, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return true, err
		}
		return true, nil
	}
	return false, nil
}

var (
	atomicCASStagingSweepMu sync.Mutex
	atomicCASStagingSwept   = map[string]bool{}
)

var removeAtomicCASStagingFile = os.Remove

var beforeAtomicCASExchange = func(string) {}

// atomicCASLockTimeout lets package tests exercise real CAS lock timeouts
// without waiting for DefaultLockTimeout; DefaultLockTimeout and lock reclaim
// rules are unchanged.
var atomicCASLockTimeout = DefaultLockTimeout

// afterAtomicCASIntent runs between the intent write and the swap write; tests
// stop there to prove the state a process leaves at that instant recovers.
var afterAtomicCASIntent = func(string) {}

// afterAtomicStageTempWrite runs right after a staging temporary file has been
// synced, closed, and chmodded, immediately before it is renamed over its
// target; tests stop there to prove a crash at that instant cleans up on
// recovery without deleting unrelated files.
var afterAtomicStageTempWrite = func(targetPath, tmpPath string) {}
var exchangeAtomicPathsPlatform = exchangeAtomicPaths

// AtomicExchangeUnsupportedFilesystem is the stable token of a governed write
// refused because the volume lacks the platform's atomic replacement (ReFS
// on Windows, #210). The bracketed suffix names the file system.
const AtomicExchangeUnsupportedFilesystem = "atomic_exchange_unsupported_filesystem"

type atomicCASOperationError struct {
	operation string
	error
}

func (err *atomicCASOperationError) Unwrap() error { return err.error }

func isAllowedAtomicCASOperation(operation string) bool {
	switch operation {
	case "resolve_target", "acquire_lock", "settle_recovery", "stat_target", "write_intent", "stage_swap", "exchange":
		return true
	default:
		return false
	}
}

// WrapAtomicCASOperationError attaches a bounded CAS operation name to err so
// AtomicCASFailureFacts can extract operation, enumerated reason, and errno
// without copying native error text or filesystem paths. Unknown operation
// names are ignored so untrusted strings never enter bounded facts.
func WrapAtomicCASOperationError(operation string, err error) error {
	if err == nil || !isAllowedAtomicCASOperation(operation) {
		return err
	}
	return &atomicCASOperationError{operation: operation, error: err}
}

type unsupportedAtomicExchangeFilesystemError struct {
	name string
	error
}

func (err *unsupportedAtomicExchangeFilesystemError) Unwrap() error { return err.error }

// AtomicCASFailureFacts returns the failed CAS operation and bounded machine
// facts without copying native error text or filesystem paths.
func AtomicCASFailureFacts(err error) string {
	var failure *atomicCASOperationError
	if !errors.As(err, &failure) || !isAllowedAtomicCASOperation(failure.operation) {
		return ""
	}
	facts := "operation=" + failure.operation
	var unsupported *unsupportedAtomicExchangeFilesystemError
	switch {
	case errors.As(err, &unsupported):
		facts += " " + AtomicExchangeUnsupportedFilesystem
		name := unsupported.name
		if len(name) <= 32 && name != "" && !strings.ContainsFunc(name, func(r rune) bool {
			return (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9')
		}) {
			facts += "[" + name + "]"
		}
		facts += " required_filesystem=NTFS"
	case errors.Is(err, ErrLockTimeout):
		facts += " reason=lock_timeout"
	case errors.Is(err, ErrAtomicCASRecovery):
		facts += " reason=recovery_required"
	case errors.Is(err, os.ErrPermission):
		facts += " reason=permission_denied"
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && errno != 0 {
		facts += fmt.Sprintf(" os_error=%d", errno)
	}
	return facts
}

var beforeAtomicCreatePublish = func(string) {}
var publishAtomicCreatePlatform = publishAtomicCreate
var beforeAtomicMovePublish = func(string, string) {}

// AtomicWrite writes data atomically to targetPath (absolute or relative; the directory must exist).
// Permissions: a new file is 0644; an existing target keeps its current permissions.
func AtomicWrite(targetPath string, data []byte) error {
	return atomicWrite(targetPath, data)
}

// AtomicWriteKeepingTarget publishes by rename alone. If the rename fails,
// the old target stays at its original name, including on Windows where
// AtomicWrite can fall back to moving the target aside.
func AtomicWriteKeepingTarget(targetPath string, data []byte) error {
	return stageAtomicWrite(targetPath, data, nil, "")
}

// AtomicWriteMode publishes with exactly the given file mode, also when it
// replaces an existing file, so a private backup never inherits the generic
// new-file mode or a prior backup's broader permissions.
func AtomicWriteMode(targetPath string, data []byte, mode os.FileMode) error {
	return atomicWriteWithPerm(targetPath, data, &mode)
}

// AtomicCreateCAS publishes complete bytes only when targetPath is absent at
// the atomic publication instant. It never falls back to an overwrite rename.
func AtomicCreateCAS(targetPath string, data []byte) error {
	return AtomicCreateCASMode(targetPath, data, 0o644)
}

// AtomicCreateCASMode is AtomicCreateCAS with an explicit regular-file mode.
func AtomicCreateCASMode(targetPath string, data []byte, mode os.FileMode) error {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return fmt.Errorf("解析原子创建目标路径失败: %w", err)
	}
	if err := validateAtomicCreateTarget(absTarget); err != nil {
		return err
	}
	lock, err := acquireLockWith(atomicCASLockPath(absTarget), DefaultLockTimeout, DefaultLockStale)
	if err != nil {
		return fmt.Errorf("获取原子创建互斥锁失败: %w", err)
	}
	defer lock.Release()
	if _, err := os.Lstat(absTarget); err == nil {
		return fmt.Errorf("%w: %s", ErrAtomicCreateConflict, absTarget)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查原子创建目标失败: %w", err)
	}

	directory := filepath.Dir(absTarget)
	temporary, err := os.CreateTemp(directory, ".aoci-create-*")
	if err != nil {
		return fmt.Errorf("准备原子创建临时文件失败: %w", err)
	}
	temporaryPath := temporary.Name()
	cleanup := func() {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
	}
	if _, err := temporary.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("写入原子创建临时文件失败: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("flush原子创建临时文件失败: %w", err)
	}
	if err := temporary.Chmod(mode.Perm()); err != nil {
		cleanup()
		return fmt.Errorf("设置原子创建文件权限失败: %w", err)
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return fmt.Errorf("关闭原子创建临时文件失败: %w", err)
	}

	beforeAtomicCreatePublish(absTarget)
	if err := publishAtomicCreatePlatform(temporaryPath, absTarget); err != nil {
		_ = os.Remove(temporaryPath)
		if _, statErr := os.Lstat(absTarget); statErr == nil {
			return fmt.Errorf("%w: %s", ErrAtomicCreateConflict, absTarget)
		}
		return fmt.Errorf("%w: %v", ErrAtomicCreateUnavailable, err)
	}
	want := sha256.Sum256(data)
	got, err := atomicFileSHA256(absTarget)
	if err != nil || got != hex.EncodeToString(want[:]) {
		return fmt.Errorf("%w: published bytes could not be verified", ErrAtomicCASRecovery)
	}
	return nil
}

// AtomicMoveCAS moves the exact expected regular-file bytes to an absent
// recovery-owned path. Publication uses the same native no-replace primitive
// as AtomicCreateCAS. If a non-cooperating writer wins between inspection and
// publication, the captured bytes are verified after the move and restored
// without replacement when possible; no captured bytes are deleted.
func AtomicMoveCAS(sourcePath, recoveryPath, expectedSHA256 string) error {
	absSource, err := filepath.Abs(sourcePath)
	if err != nil {
		return err
	}
	absRecovery, err := filepath.Abs(recoveryPath)
	if err != nil {
		return err
	}
	if err := validateAtomicCreateTarget(absRecovery); err != nil {
		if !errors.Is(err, ErrAtomicCreateConflict) {
			return err
		}
		return fmt.Errorf("%w: recovery target exists", ErrAtomicCreateConflict)
	}
	lock, err := acquireLockWith(atomicCASLockPath(absSource), DefaultLockTimeout, DefaultLockStale)
	if err != nil {
		return err
	}
	defer lock.Release()
	info, err := os.Lstat(absSource)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%w: source is not the expected regular file", ErrAtomicCASConflict)
	}
	current, err := atomicFileSHA256(absSource)
	if err != nil || current != expectedSHA256 {
		return fmt.Errorf("%w: source digest drift", ErrAtomicCASConflict)
	}
	beforeAtomicMovePublish(absSource, absRecovery)
	if err := publishAtomicCreatePlatform(absSource, absRecovery); err != nil {
		return fmt.Errorf("%w: %v", ErrAtomicCreateUnavailable, err)
	}
	captured, err := atomicFileSHA256(absRecovery)
	if err == nil && captured == expectedSHA256 {
		// A degraded publish (link then unlink, or copy then remove) can
		// leave the source behind; a move that did not remove it did not
		// move, and a rollback would leave the formal asset in place.
		if _, srcErr := os.Lstat(absSource); !os.IsNotExist(srcErr) {
			return fmt.Errorf("%w: moved bytes are at %s but the source remains at %s", ErrAtomicCASRecovery, absRecovery, absSource)
		}
		return nil
	}
	// The moved bytes are third-party state. Preserve them and attempt to put
	// them back only if the canonical path remains absent.
	if _, statErr := os.Lstat(absSource); os.IsNotExist(statErr) {
		if restoreErr := publishAtomicCreatePlatform(absRecovery, absSource); restoreErr == nil {
			return fmt.Errorf("%w: source changed at move boundary and was restored", ErrAtomicCASConflict)
		}
	}
	return fmt.Errorf("%w: captured third-party bytes retained at %s", ErrAtomicCASRecovery, absRecovery)
}

// ValidateCreateTarget reports whether AtomicCreateCASMode would accept
// absTarget, without creating or touching anything.
//
// It exists so a caller can refuse a bad output path *before* asking a human to
// confirm something. Discovering the path is unusable only after the phrase has
// been typed wastes a confirmation that cannot be reused. The atomic create
// still re-checks at publication, so this is an early answer, not the guarantee.
func ValidateCreateTarget(absTarget string) error {
	return validateAtomicCreateTarget(absTarget)
}

func validateAtomicCreateTarget(absTarget string) error {
	parent := filepath.Dir(absTarget)
	volume := filepath.VolumeName(parent)
	remainder := strings.TrimPrefix(parent, volume)
	current := volume + string(filepath.Separator)
	for _, component := range strings.FieldsFunc(remainder, func(r rune) bool { return r == '/' || r == '\\' }) {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("原子创建父路径不可用: %w", err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("原子创建父路径不安全: %s", current)
		}
	}
	if info, err := os.Lstat(absTarget); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: target has unsafe type", ErrAtomicCreateConflict)
		}
		return fmt.Errorf("%w: target exists", ErrAtomicCreateConflict)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查原子创建目标失败: %w", err)
	}
	return nil
}

// AtomicWriteCAS holds the cross-process target lock first, then captures the real preimage at the instant of
// replacement through an atomic path exchange. When the captured digest differs from expectedSHA256 it swaps back
// atomically and returns ErrAtomicCASConflict; the recovery intent lets a process that exits before or after the swap converge deterministically on the next call, and an external version that cannot be proven is always preserved.
func AtomicWriteCAS(targetPath string, data []byte, expectedSHA256 string) error {
	if strings.TrimSpace(expectedSHA256) == "" {
		return fmt.Errorf("%w: expected_sha256为空", ErrAtomicCASConflict)
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return &atomicCASOperationError{"resolve_target", fmt.Errorf("解析CAS目标路径失败: %w", err)}
	}
	lockPath := atomicCASLockPath(absTarget)
	lock, err := acquireLockWith(lockPath, atomicCASLockTimeout, DefaultLockStale)
	if err != nil {
		return &atomicCASOperationError{"acquire_lock", fmt.Errorf("获取CAS互斥锁失败: %w", err)}
	}
	defer lock.Release()

	intentPath := absTarget + ".aoci-cas.intent"
	swapPath := absTarget + ".aoci-cas.swap"
	// Pre-existing exchange leftovers with no owning transaction receipt must
	// never perform a rollback swap on entry to AtomicWriteCAS: settle only
	// delete-only provable leftovers, and fail closed otherwise so receipted
	// callers settle via SettlePendingAtomicWriteCAS / RecoverAtomicWriteCAS first.
	if _, err := recoverAtomicCAS(absTarget, swapPath, intentPath, true); err != nil {
		return &atomicCASOperationError{"settle_recovery", err}
	}
	currentSHA, err := atomicFileSHA256(absTarget)
	if err != nil || currentSHA != expectedSHA256 {
		return fmt.Errorf("%w: %s", ErrAtomicCASConflict, absTarget)
	}
	targetInfo, err := os.Stat(absTarget)
	if err != nil {
		return &atomicCASOperationError{"stat_target", fmt.Errorf("读取CAS目标权限失败: %w", err)}
	}
	targetPerm := targetInfo.Mode().Perm()
	newDigest := sha256.Sum256(data)
	intent := atomicCASIntent{
		Target:         filepath.Base(absTarget),
		ExpectedSHA256: expectedSHA256,
		NewSHA256:      hex.EncodeToString(newDigest[:]),
	}
	intentData, err := json.Marshal(intent)
	if err != nil {
		return fmt.Errorf("序列化CAS恢复意图失败: %w", err)
	}
	// The intent goes first. A process stopped between the two writes then
	// leaves an intent without a swap over an untouched target, which
	// recoverAtomicCAS clears with zero writes; the other order left a swap
	// without an intent, which recovery refuses forever (audit G1-01).
	// Both staging writes carry a target-bound prefix so recovery under this
	// target's CAS lock can prove ownership and remove any crash-left temp file
	// without disturbing concurrent writes to other targets in the same directory.
	stagingPattern := atomicCASStagingPrefix(absTarget) + "*"
	if err := stageAtomicWritePattern(intentPath, intentData, nil, runtime.GOOS, stagingPattern); err != nil {
		return &atomicCASOperationError{"write_intent", fmt.Errorf("写入CAS恢复意图失败: %w", err)}
	}
	afterAtomicCASIntent(absTarget)
	if err := stageAtomicWritePattern(swapPath, data, &targetPerm, runtime.GOOS, stagingPattern); err != nil {
		_ = os.Remove(intentPath)
		return &atomicCASOperationError{"stage_swap", fmt.Errorf("准备CAS交换文件失败: %w", err)}
	}

	beforeAtomicCASExchange(absTarget)
	if err := exchangeAtomicPathsRecoverable(absTarget, swapPath); err != nil {
		_, recoveryErr := recoverAtomicCAS(absTarget, swapPath, intentPath, false)
		currentSHA, _ := atomicFileSHA256(absTarget)
		if recoveryErr == nil && currentSHA == intent.NewSHA256 {
			return nil
		}
		if recoveryErr != nil {
			return &atomicCASOperationError{"settle_recovery", recoveryErr}
		}
		return &atomicCASOperationError{"exchange", fmt.Errorf("%w: 原子交换目标失败: %w", ErrAtomicCASUnavailable, err)}
	}
	capturedSHA, err := atomicFileSHA256(swapPath)
	if err != nil {
		return fmt.Errorf("%w: 读取CAS捕获preimage失败: %v", ErrAtomicCASRecovery, err)
	}
	if capturedSHA == expectedSHA256 {
		if err := cleanupAtomicCAS(swapPath, intentPath); err != nil {
			return fmt.Errorf("CAS已写入但清理恢复资产失败: %w", err)
		}
		return nil
	}
	if err := rollbackAtomicCAS(absTarget, swapPath, intentPath, intent.NewSHA256); err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", ErrAtomicCASConflict, absTarget)
}

// RecoverAtomicWriteCAS finishes or undoes an AtomicWriteCAS of targetPath
// that a crash cut between its exchange and its cleanup, and removes what it
// left beside the target. A caller that is about to judge the target's bytes
// against a preimage and a postimage calls it first, so it never classifies a
// file in the middle of an exchange. It writes nothing when no exchange is
// pending.
func RecoverAtomicWriteCAS(targetPath string) error {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	lock, err := acquireLockWith(atomicCASLockPath(absTarget), DefaultLockTimeout, DefaultLockStale)
	if err != nil {
		return fmt.Errorf("获取CAS互斥锁失败: %w", err)
	}
	defer lock.Release()
	_, err = recoverAtomicCAS(absTarget, absTarget+".aoci-cas.swap", absTarget+".aoci-cas.intent", false)
	return err
}

// SettlePendingAtomicWriteCASDeleteOnly settles a cut AtomicWriteCAS exchange
// beside targetPath strictly by deleting proven exchange files, returning the
// number of exchange files actually removed. Inside targetPath's CAS lock, a
// single read decides and acts: any branch that would exchange or modify
// targetPath, any non-regular exchange file (symlink, FIFO, directory, device),
// or any oversize/unprovable exchange file fails closed with
// ErrAtomicCASRecovery while leaving targetPath and every exchange file untouched.
func SettlePendingAtomicWriteCASDeleteOnly(targetPath string) (int, error) {
	pending, checkErr := inspectPendingAtomicExchangeArtifacts(targetPath)
	if checkErr != nil {
		return 0, fmt.Errorf("%w: %v", ErrAtomicCASRecovery, checkErr)
	}
	if !pending {
		return 0, nil
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return 0, err
	}
	lock, err := acquireLockWith(atomicCASLockPath(absTarget), DefaultLockTimeout, DefaultLockStale)
	if err != nil {
		return 0, fmt.Errorf("获取CAS互斥锁失败: %w", err)
	}
	defer lock.Release()
	return recoverAtomicCAS(absTarget, absTarget+".aoci-cas.swap", absTarget+".aoci-cas.intent", true)
}

// inspectPendingAtomicExchangeArtifacts Lstats every exchange suffix beside
// targetPath without opening or following any file. It returns pending=true
// when any exchange suffix exists, and a non-nil error if any existing suffix
// is not a regular file (symlink, FIFO, directory, device, socket) or cannot be
// stated.
func inspectPendingAtomicExchangeArtifacts(targetPath string) (pending bool, err error) {
	for _, suffix := range atomicCASExchangeSuffixes {
		info, statErr := os.Lstat(targetPath + suffix)
		if os.IsNotExist(statErr) {
			continue
		}
		if statErr != nil {
			return true, statErr
		}
		pending = true
		if !info.Mode().IsRegular() {
			return true, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, targetPath+suffix)
		}
	}
	return pending, nil
}

// readBoundedRegularIntent opens intentPath without following symlinks or
// blocking on FIFOs, verifies it is a regular file no larger than
// maxAtomicCASIntentBytes, and reads its bytes under that hard cap.
func readBoundedRegularIntent(intentPath string) ([]byte, error) {
	f, info, err := openRegularFileNoFollow(intentPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info.Size() > maxAtomicCASIntentBytes {
		return nil, fmt.Errorf("%w: intent %s (%d > %d)", errAtomicCASFileTooLarge, intentPath, info.Size(), maxAtomicCASIntentBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAtomicCASIntentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAtomicCASIntentBytes {
		return nil, fmt.Errorf("%w: intent %s (> %d)", errAtomicCASFileTooLarge, intentPath, maxAtomicCASIntentBytes)
	}
	return data, nil
}

// streamingRegularFileSHA256 opens path without following symlinks or blocking
// on non-regular files, optionally enforces maxBytes before and during reading,
// and hashes the file with a fixed 32 KiB streaming buffer (never loading the
// whole file into memory).
func streamingRegularFileSHA256(path string, maxBytes int64) (string, int64, error) {
	f, info, err := openRegularFileNoFollow(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	if maxBytes > 0 && info.Size() > maxBytes {
		return "", info.Size(), fmt.Errorf("%w: %s (%d > %d)", errAtomicCASFileTooLarge, path, info.Size(), maxBytes)
	}
	h := sha256.New()
	var r io.Reader = f
	if maxBytes > 0 {
		r = io.LimitReader(f, maxBytes+1)
	}
	buf := make([]byte, 32*1024)
	n, err := io.CopyBuffer(h, r, buf)
	if err != nil {
		return "", n, err
	}
	if maxBytes > 0 && n > maxBytes {
		return "", n, fmt.Errorf("%w: %s (> %d)", errAtomicCASFileTooLarge, path, maxBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// SettlePendingAtomicWriteCAS runs RecoverAtomicWriteCAS only when a cut
// exchange left its intent or swap beside targetPath, or on the once-per-process
// startup sweep for targetPath when a target-bound staging file is present, so
// steady-state calls take neither a lock nor a directory listing. Every resume,
// rollback, or status that judges a formal asset's bytes against a preimage and
// a postimage calls it first: judging the target alone let a resume see the
// postimage, skip the write that would have cleaned up, and leave the intent
// blocking Overview for good (audit G1-02).
func SettlePendingAtomicWriteCAS(targetPath string) error {
	for _, suffix := range atomicCASExchangeSuffixes {
		if _, err := os.Lstat(targetPath + suffix); err == nil {
			return RecoverAtomicWriteCAS(targetPath)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return nil
	}
	if wasAtomicCASStagingSwept(absTarget) {
		return nil
	}
	if hasAtomicCASStagingFilesBestEffort(absTarget) {
		return RecoverAtomicWriteCAS(absTarget)
	}
	markAtomicCASStagingSwept(absTarget)
	return nil
}

// SettledAtomicWriteCASSHA256 is the read-only view of
// SettlePendingAtomicWriteCAS: the SHA-256 the target will hold once a cut
// exchange is settled, without settling it. pending is false when no exchange
// is cut, and the caller reads the target as usual. A status that must write
// nothing judges a cut exchange by this view, and leaves the settling to the
// resume or rollback that owns it (rv34). All reads use Lstat + no-follow open
// + streaming SHA-256 (32 KiB buffer, no file-size cap so legitimate >16 MiB
// Baselines and Volumes classify normally) while intent reads remain capped at
// 4 KiB and non-regular files fail closed.
func SettledAtomicWriteCASSHA256(targetPath string) (sha string, pending bool, err error) {
	isPending, inspectErr := inspectPendingAtomicExchangeArtifacts(targetPath)
	if inspectErr != nil {
		return "", true, fmt.Errorf("%w: %v", ErrAtomicCASRecovery, inspectErr)
	}
	if !isPending {
		return "", false, nil
	}
	swapPath, intentPath := targetPath+".aoci-cas.swap", targetPath+".aoci-cas.intent"
	intentData, err := readBoundedRegularIntent(intentPath)
	if os.IsNotExist(err) {
		return "", true, fmt.Errorf("%w: swap without intent %s", ErrAtomicCASRecovery, swapPath)
	}
	if err != nil {
		return "", true, fmt.Errorf("%w: %v", ErrAtomicCASRecovery, err)
	}
	var intent atomicCASIntent
	if err := json.Unmarshal(intentData, &intent); err != nil {
		return "", true, fmt.Errorf("%w: %v", ErrAtomicCASRecovery, err)
	}
	effectiveSwap, err := effectiveAtomicExchangeSwap(swapPath)
	if err != nil {
		return "", true, fmt.Errorf("%w: %v", ErrAtomicCASRecovery, err)
	}
	targetSHA, _, targetErr := streamingRegularFileSHA256(targetPath, 0)
	swapSHA, _, swapErr := streamingRegularFileSHA256(effectiveSwap, 0)
	switch {
	case os.IsNotExist(swapErr) && targetErr == nil:
		if other, otherErr := hasOtherAtomicExchangeArtifact(targetPath, effectiveSwap); otherErr != nil || other {
			return "", true, fmt.Errorf("%w: unexpected exchange artifact beside %s", ErrAtomicCASRecovery, targetPath)
		}
		return targetSHA, true, nil
	case targetErr != nil || swapErr != nil:
		return "", true, fmt.Errorf("%w: target=%v swap=%v", ErrAtomicCASRecovery, targetErr, swapErr)
	case swapSHA == intent.NewSHA256, swapSHA == intent.ExpectedSHA256:
		return targetSHA, true, nil
	case targetSHA == intent.NewSHA256:
		// Settling restores the third-party bytes the swap captured.
		return swapSHA, true, nil
	default:
		return "", true, fmt.Errorf("%w: target and swap both hold unplanned bytes", ErrAtomicCASRecovery)
	}
}

// CanSettleAtomicWriteCASWithoutContentChange reports whether targetPath has
// pending exchange files whose settlement would leave targetPath's exact
// current bytes unchanged (so settling only deletes exchange files and never
// replaces or modifies targetPath).
func CanSettleAtomicWriteCASWithoutContentChange(targetPath string) (settleable bool, pending bool) {
	reason, isPending := InspectAtomicWriteCASWithoutContentChange(targetPath)
	return reason == AtomicCASSettleOK, isPending
}

// InspectAtomicWriteCASWithoutContentChange inspects targetPath's pending
// exchange artifacts without writing anything and distinguishes settleable,
// oversize (exceeding 4 KiB intent or max(16 MiB, 4*targetSize+1 MiB) swap),
// and unprovable leftovers.
func InspectAtomicWriteCASWithoutContentChange(targetPath string) (reason AtomicCASSettleReason, pending bool) {
	reason, pending, _ = InspectAtomicWriteCASDetailWithoutContentChange(targetPath)
	return reason, pending
}

// InspectAtomicWriteCASDetailWithoutContentChange inspects targetPath's
// pending exchange artifacts without writing anything and distinguishes
// settleable, oversize (exceeding 4 KiB intent or max(16 MiB, 4*targetSize+1 MiB)
// swap), and unprovable leftovers. When reason is AtomicCASSettleOversize,
// oversizeSuffixes names only the exact exchange artifact suffix(es) (such as
// ".aoci-cas.intent" or ".aoci-cas.swap") that exceeded their size bound.
func InspectAtomicWriteCASDetailWithoutContentChange(targetPath string) (reason AtomicCASSettleReason, pending bool, oversizeSuffixes []string) {
	isPending, inspectErr := inspectPendingAtomicExchangeArtifacts(targetPath)
	if inspectErr != nil {
		return AtomicCASSettleUnprovable, true, nil
	}
	if !isPending {
		return AtomicCASSettleNone, false, nil
	}
	swapPath, intentPath := targetPath+".aoci-cas.swap", targetPath+".aoci-cas.intent"
	intentData, err := readBoundedRegularIntent(intentPath)
	if err != nil {
		if errors.Is(err, errAtomicCASFileTooLarge) {
			oversize := []string{".aoci-cas.intent"}
			if targetInfo, targetErr := os.Lstat(targetPath); targetErr == nil && targetInfo.Mode().IsRegular() {
				if effectiveSwap, effErr := effectiveAtomicExchangeSwap(swapPath); effErr == nil {
					if _, _, swapErr := streamingRegularFileSHA256(effectiveSwap, atomicCASSwapLimit(targetInfo.Size())); errors.Is(swapErr, errAtomicCASFileTooLarge) {
						oversize = append(oversize, strings.TrimPrefix(effectiveSwap, targetPath))
					}
				}
			}
			return AtomicCASSettleOversize, true, oversize
		}
		return AtomicCASSettleUnprovable, true, nil
	}
	var intent atomicCASIntent
	if err := json.Unmarshal(intentData, &intent); err != nil {
		return AtomicCASSettleUnprovable, true, nil
	}
	targetInfo, targetErr := os.Lstat(targetPath)
	if targetErr != nil || !targetInfo.Mode().IsRegular() {
		return AtomicCASSettleUnprovable, true, nil
	}
	effectiveSwap, err := effectiveAtomicExchangeSwap(swapPath)
	if err != nil {
		return AtomicCASSettleUnprovable, true, nil
	}
	swapSHA, _, swapErr := streamingRegularFileSHA256(effectiveSwap, atomicCASSwapLimit(targetInfo.Size()))
	if os.IsNotExist(swapErr) {
		if other, otherErr := hasOtherAtomicExchangeArtifact(targetPath, effectiveSwap); otherErr != nil || other {
			return AtomicCASSettleUnprovable, true, nil
		}
		return AtomicCASSettleOK, true, nil
	}
	if swapErr != nil {
		if errors.Is(swapErr, errAtomicCASFileTooLarge) {
			return AtomicCASSettleOversize, true, []string{strings.TrimPrefix(effectiveSwap, targetPath)}
		}
		return AtomicCASSettleUnprovable, true, nil
	}
	if swapSHA != intent.NewSHA256 && swapSHA != intent.ExpectedSHA256 {
		return AtomicCASSettleUnprovable, true, nil
	}
	// Refuse when target holds neither expected nor new: swap may be the only
	// preserved copy of the displaced bytes.
	targetSHA, _, targetHashErr := streamingRegularFileSHA256(targetPath, 0)
	if targetHashErr != nil || (targetSHA != intent.ExpectedSHA256 && targetSHA != intent.NewSHA256) {
		return AtomicCASSettleUnprovable, true, nil
	}
	return AtomicCASSettleOK, true, nil
}

func atomicCASLockPath(targetPath string) string {
	digest := sha256.Sum256([]byte(targetPath))
	return filepath.Join(atomicCASLockDir(), hex.EncodeToString(digest[:])+".lock")
}

func isSafeUserLockDir(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir() && ownedByCurrentUser(info) && info.Mode().Perm()&0o022 == 0
}

// IsSafePrivateDir reports whether dir exists as a real non-symlink directory
// owned by the current user without group/other write bits.
func IsSafePrivateDir(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0 && info.IsDir() && ownedByCurrentUser(info) && info.Mode().Perm()&0o022 == 0
}

// atomicCASLockDir is the shared temporary lock directory while it belongs to
// this user. Another user's directory there (a multi-user host, audit G1-06)
// cannot take this user's lock files, so this user gets its own; if the
// per-user temp name is also squatted or unsafe, it falls back to the user's
// private cache directory.
func atomicCASLockDir() string {
	shared := filepath.Join(os.TempDir(), "aoci-cas-locks")
	if isSafeUserLockDir(shared) {
		return shared
	}
	perUser := shared + "-" + currentUserTag()
	if isSafeUserLockDir(perUser) {
		return perUser
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return filepath.Join(cacheDir, "aoci", "cas-locks")
	}
	return perUser
}

func atomicFileSHA256(path string) (string, error) {
	sum, _, err := streamingRegularFileSHA256(path, 0)
	return sum, err
}

func exchangeAtomicPathsRecoverable(first, second string) error {
	// Without an atomic exchange there is no rename sequence that both captures the preimage at the instant of
	// replacement and never overwrites a non-cooperating writer. Better an explicit "unavailable" than mistaking a persisted intent for concurrent atomicity.
	return exchangeAtomicPathsPlatform(first, second)
}

// recoverAtomicCAS converges the deterministic state a process left by exiting before or after the atomic
// exchange. Two external versions whose ownership cannot be proven are never deleted automatically; the caller stops on the real conflict.
// When deleteOnly is true, the single read inside the CAS lock proves and performs only exchange-file deletion
// without ever exchanging or modifying targetPath, returning the number of exchange files removed.
func recoverAtomicCAS(targetPath, swapPath, intentPath string, deleteOnly bool) (int, error) {
	intentData, err := readBoundedRegularIntent(intentPath)
	if os.IsNotExist(err) {
		pending, inspectErr := inspectPendingAtomicExchangeArtifacts(targetPath)
		if inspectErr != nil {
			return 0, fmt.Errorf("%w: %v", ErrAtomicCASRecovery, inspectErr)
		}
		if pending {
			return 0, fmt.Errorf("%w: 发现无恢复意图的交换资产 %s", ErrAtomicCASRecovery, swapPath)
		}
		if !wasAtomicCASStagingSwept(targetPath) {
			cleanupAtomicCASStagingBestEffort(targetPath, nil)
			markAtomicCASStagingSwept(targetPath)
		}
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("%w: 读取恢复意图失败: %v", ErrAtomicCASRecovery, err)
	}
	if _, inspectErr := inspectPendingAtomicExchangeArtifacts(targetPath); inspectErr != nil {
		return 0, fmt.Errorf("%w: %v", ErrAtomicCASRecovery, inspectErr)
	}
	var intent atomicCASIntent
	if err := json.Unmarshal(intentData, &intent); err != nil {
		return 0, fmt.Errorf("%w: 恢复意图损坏: %v", ErrAtomicCASRecovery, err)
	}
	if deleteOnly {
		targetInfo, targetErr := os.Lstat(targetPath)
		if targetErr != nil || !targetInfo.Mode().IsRegular() {
			return 0, fmt.Errorf("%w: target=%v", ErrAtomicCASRecovery, targetErr)
		}
		effectiveSwap, effErr := effectiveAtomicExchangeSwap(swapPath)
		if effErr != nil {
			return 0, fmt.Errorf("%w: 归一化交换资产失败: %v", ErrAtomicCASRecovery, effErr)
		}
		swapSHA, _, swapErr := streamingRegularFileSHA256(effectiveSwap, atomicCASSwapLimit(targetInfo.Size()))
		if os.IsNotExist(swapErr) {
			if other, otherErr := hasOtherAtomicExchangeArtifact(targetPath, effectiveSwap); otherErr != nil || other {
				return 0, fmt.Errorf("%w: unexpected exchange artifact beside %s", ErrAtomicCASRecovery, targetPath)
			}
			removed, remErr := removeAtomicExchangeFiles(intentPath)
			if remErr != nil {
				return 0, remErr
			}
			cleanupAtomicCASStagingBestEffort(targetPath, &intent)
			markAtomicCASStagingSwept(targetPath)
			return removed, nil
		}
		if swapErr != nil {
			return 0, fmt.Errorf("%w: swap=%v", ErrAtomicCASRecovery, swapErr)
		}
		if swapSHA != intent.NewSHA256 && swapSHA != intent.ExpectedSHA256 {
			return 0, fmt.Errorf("%w: delete-only settle refused because settling would modify target or is unprovable", ErrAtomicCASRecovery)
		}
		targetSHA, _, targetHashErr := streamingRegularFileSHA256(targetPath, 0)
		if targetHashErr != nil || (targetSHA != intent.ExpectedSHA256 && targetSHA != intent.NewSHA256) {
			return 0, fmt.Errorf("%w: delete-only settle refused because target holds neither expected nor new bytes", ErrAtomicCASRecovery)
		}
		toRemove := []string{effectiveSwap}
		if effectiveSwap != swapPath {
			toRemove = append(toRemove, swapPath)
		}
		toRemove = append(toRemove, swapPath+".capture", swapPath+".exchange-backup", intentPath)
		removed, remErr := removeAtomicExchangeFiles(toRemove...)
		if remErr != nil {
			return 0, remErr
		}
		cleanupAtomicCASStagingBestEffort(targetPath, &intent)
		markAtomicCASStagingSwept(targetPath)
		return removed, nil
	}
	if err := normalizeAtomicExchangeArtifacts(swapPath); err != nil {
		return 0, fmt.Errorf("%w: 归一化交换资产失败: %v", ErrAtomicCASRecovery, err)
	}
	targetSHA, targetErr := atomicFileSHA256(targetPath)
	swapSHA, swapErr := atomicFileSHA256(swapPath)
	if os.IsNotExist(swapErr) {
		if other, otherErr := hasOtherAtomicExchangeArtifact(targetPath, swapPath); otherErr != nil || other {
			return 0, fmt.Errorf("%w: unexpected exchange artifact beside %s", ErrAtomicCASRecovery, targetPath)
		}
		// The final cleanup after a successful swap can only delete swap before intent; the canonical target is still complete.
		if targetErr == nil {
			removed, remErr := removeAtomicExchangeFiles(intentPath)
			if remErr != nil {
				return 0, remErr
			}
			cleanupAtomicCASStagingBestEffort(targetPath, &intent)
			markAtomicCASStagingSwept(targetPath)
			return removed, nil
		}
		return 0, fmt.Errorf("%w: canonical与交换资产同时缺失", ErrAtomicCASRecovery)
	}
	if targetErr != nil || swapErr != nil {
		return 0, fmt.Errorf("%w: target=%v swap=%v", ErrAtomicCASRecovery, targetErr, swapErr)
	}
	switch {
	case swapSHA == intent.NewSHA256:
		// The swap has not happened, or the conflict rollback is already complete.
		removed, remErr := removeAtomicExchangeFiles(swapPath, intentPath)
		if remErr != nil {
			return 0, remErr
		}
		cleanupAtomicCASStagingBestEffort(targetPath, &intent)
		markAtomicCASStagingSwept(targetPath)
		return removed, nil
	case swapSHA == intent.ExpectedSHA256:
		// The swap captured the expected preimage and the formal write is complete; an external update of target
		// after that is a new fact written afterwards and must not be overwritten with the old version.
		removed, remErr := removeAtomicExchangeFiles(swapPath, intentPath)
		if remErr != nil {
			return 0, remErr
		}
		cleanupAtomicCASStagingBestEffort(targetPath, &intent)
		markAtomicCASStagingSwept(targetPath)
		return removed, nil
	case targetSHA == intent.NewSHA256:
		// The swap captured an unplanned version and the process exited before the rollback.
		if err := rollbackAtomicCAS(targetPath, swapPath, intentPath, intent.NewSHA256); err != nil {
			return 0, err
		}
		cleanupAtomicCASStagingBestEffort(targetPath, &intent)
		markAtomicCASStagingSwept(targetPath)
		return 0, nil
	default:
		return 0, fmt.Errorf("%w: target与swap均含计划外版本，保留现场", ErrAtomicCASRecovery)
	}
}

func removeAtomicExchangeFiles(paths ...string) (int, error) {
	removed := 0
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if err := os.Remove(p); err == nil {
			removed++
		} else if !os.IsNotExist(err) {
			return removed, err
		}
	}
	return removed, nil
}

func rollbackAtomicCAS(targetPath, swapPath, intentPath, newSHA string) error {
	if err := exchangeAtomicPathsRecoverable(targetPath, swapPath); err != nil {
		return fmt.Errorf("%w: 回滚捕获preimage失败: %v", ErrAtomicCASRecovery, err)
	}
	displacedSHA, err := atomicFileSHA256(swapPath)
	if err != nil {
		return fmt.Errorf("%w: 核对回滚置换版本失败: %v", ErrAtomicCASRecovery, err)
	}
	if displacedSHA == newSHA {
		return cleanupAtomicCAS(swapPath, intentPath)
	}

	// Another external version entered canonical during the rollback: swap again to restore that newest external
	// version and quarantine the first captured version persistently, never silently overwriting any external write.
	if err := exchangeAtomicPathsRecoverable(targetPath, swapPath); err != nil {
		return fmt.Errorf("%w: 恢复并发外部版本失败: %v", ErrAtomicCASRecovery, err)
	}
	capturedSHA, err := atomicFileSHA256(swapPath)
	if err != nil {
		return fmt.Errorf("%w: 读取隔离版本失败: %v", ErrAtomicCASRecovery, err)
	}
	quarantinePath := targetPath + ".aoci-cas-conflict." + capturedSHA[:12] + "." +
		fmt.Sprint(time.Now().UnixNano())
	if err := os.Rename(swapPath, quarantinePath); err != nil {
		return fmt.Errorf("%w: 隔离冲突版本失败: %v", ErrAtomicCASRecovery, err)
	}
	if err := removeAtomicCASIntent(intentPath); err != nil {
		return fmt.Errorf("%w: 冲突版本已隔离到%s但意图清理失败: %v",
			ErrAtomicCASRecovery, quarantinePath, err)
	}
	return fmt.Errorf("%w: %w: 并发外部版本已恢复，捕获版本保存在%s",
		ErrAtomicCASConflict, ErrAtomicCASRecovery, quarantinePath)
}

func cleanupAtomicCAS(swapPath, intentPath string) error {
	if err := os.Remove(swapPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return removeAtomicCASIntent(intentPath)
}

func removeAtomicCASIntent(intentPath string) error {
	if err := os.Remove(intentPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func atomicWrite(targetPath string, data []byte) error {
	return atomicWriteWithPerm(targetPath, data, nil)
}

func atomicWriteWithPerm(targetPath string, data []byte, requestedPerm *os.FileMode) error {
	return stageAtomicWrite(targetPath, data, requestedPerm, runtime.GOOS)
}

func atomicCASStagingTag(targetPath string) string {
	sum := sha256.Sum256([]byte(filepath.Base(targetPath)))
	return hex.EncodeToString(sum[:6])
}

func atomicCASStagingPrefix(targetPath string) string {
	return ".aoci-tmp-" + atomicCASStagingTag(targetPath) + "-"
}

func isAllASCIIDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isAllLowerHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isAtomicCASStagingName(name, targetPath string) bool {
	prefix := atomicCASStagingPrefix(targetPath)
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	return isAllASCIIDigits(name[len(prefix):])
}

func wasAtomicCASStagingSwept(absTarget string) bool {
	atomicCASStagingSweepMu.Lock()
	defer atomicCASStagingSweepMu.Unlock()
	return atomicCASStagingSwept[absTarget]
}

func markAtomicCASStagingSwept(absTarget string) {
	atomicCASStagingSweepMu.Lock()
	atomicCASStagingSwept[absTarget] = true
	atomicCASStagingSweepMu.Unlock()
}

func resetAtomicCASStagingSweepForTest(targetPath string) {
	atomicCASStagingSweepMu.Lock()
	defer atomicCASStagingSweepMu.Unlock()
	if targetPath == "" {
		atomicCASStagingSwept = map[string]bool{}
		return
	}
	if abs, err := filepath.Abs(targetPath); err == nil {
		delete(atomicCASStagingSwept, abs)
	}
	delete(atomicCASStagingSwept, targetPath)
}

func hasAtomicCASStagingFilesBestEffort(absTarget string) bool {
	entries, err := os.ReadDir(filepath.Dir(absTarget))
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if isAtomicCASStagingName(entry.Name(), absTarget) {
			return true
		}
	}
	return false
}

// isProvenCASIntentBytes checks whether data strictly decodes to a JSON object
// written by AtomicWriteCAS for targetBase: no leading/trailing whitespace or
// extra bytes, exact keys {"target", "expected_sha256", "new_sha256"}, no
// duplicate keys, target matching targetBase, and valid 64-hex SHA-256 digests.
func isProvenCASIntentBytes(data []byte, targetBase string) bool {
	if len(data) == 0 || len(data) > maxAtomicCASIntentBytes || data[0] != '{' || data[len(data)-1] != '}' {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	fields := make(map[string]string, 3)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false
		}
		if _, dup := fields[key]; dup {
			return false
		}
		valTok, err := dec.Token()
		if err != nil {
			return false
		}
		val, ok := valTok.(string)
		if !ok {
			return false
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return false
	}
	if int(dec.InputOffset()) != len(data) {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	if len(fields) != 3 {
		return false
	}
	target, okT := fields["target"]
	expected, okE := fields["expected_sha256"]
	next, okN := fields["new_sha256"]
	if !okT || !okE || !okN {
		return false
	}
	return target == targetBase &&
		len(expected) == 64 && isAllLowerHex(expected) &&
		len(next) == 64 && isAllLowerHex(next)
}

func isProvenAtomicCASStagingFile(full string, info os.FileInfo, targetBase string, settledIntent *atomicCASIntent) bool {
	// (a) Empty staging file left before bytes were flushed.
	if info.Size() == 0 {
		return true
	}
	// (b) Strict CAS intent JSON bound to this target (or small staged postimage).
	if info.Size() <= maxAtomicCASIntentBytes {
		data, err := readBoundedRegularIntent(full)
		if err != nil {
			return false
		}
		if isProvenCASIntentBytes(data, targetBase) {
			return true
		}
		if settledIntent != nil && settledIntent.NewSHA256 != "" {
			sum := sha256.Sum256(data)
			return hex.EncodeToString(sum[:]) == settledIntent.NewSHA256
		}
		return false
	}
	// (c) Large staged postimage payload matching the settled pending intent's new_sha256.
	if settledIntent == nil || settledIntent.NewSHA256 == "" {
		return false
	}
	digest, err := atomicFileSHA256(full)
	if err != nil {
		return false
	}
	return digest == settledIntent.NewSHA256
}

// cleanupAtomicCASStagingBestEffort removes content-proven target-bound CAS
// staging files left in targetPath's directory by a killed writer. Callers must
// hold targetPath's CAS lock and have already settled any pending exchange.
// Cleanup is strictly best-effort: ReadDir, stat, read, and remove errors never
// fail the surrounding write or settlement.
func cleanupAtomicCASStagingBestEffort(targetPath string, settledIntent *atomicCASIntent) {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return
	}
	dir := filepath.Dir(absTarget)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	targetBase := filepath.Base(absTarget)
	for _, entry := range entries {
		if !isAtomicCASStagingName(entry.Name(), absTarget) {
			continue
		}
		full := filepath.Join(dir, entry.Name())
		info, statErr := os.Lstat(full)
		if statErr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if !isProvenAtomicCASStagingFile(full, info, targetBase, settledIntent) {
			continue
		}
		_ = removeAtomicCASStagingFile(full)
	}
}

func stageAtomicWrite(targetPath string, data []byte, requestedPerm *os.FileMode, renameFallbackOS string) error {
	return stageAtomicWritePattern(targetPath, data, requestedPerm, renameFallbackOS, ".aoci-tmp-*")
}

func stageAtomicWritePattern(targetPath string, data []byte, requestedPerm *os.FileMode, renameFallbackOS, pattern string) error {
	dir := filepath.Dir(targetPath)

	// Remember an existing target's permissions so the rename keeps them
	perm := os.FileMode(0644)
	if requestedPerm != nil {
		perm = requestedPerm.Perm()
	} else if st, err := os.Stat(targetPath); err == nil {
		perm = st.Mode().Perm()
	}

	// Create the temporary file in the target's directory (one filesystem keeps the rename atomic)
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	// Every failure path cleans up the temporary file
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}

	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	// fsync puts the data on disk before the rename (after a power loss, a visible rename means complete content)
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("fsync 失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("设置权限失败: %w", err)
	}
	afterAtomicStageTempWrite(targetPath, tmpName)
	// rename first (the normal path on POSIX and Windows overwrites atomically)
	return publishAtomicRename(tmpName, targetPath, renameFallbackOS, os.Rename, os.Remove)
}

// publishAtomicRename finishes the publication: a normal rename, and only on Windows one non-atomic
// fallback after the rename fails.
//
// Data-preservation rule (PR #7's backup semantics replacing the earlier "delete the target and retry"): the old
// bytes are never destroyed: the target is renamed to a same-directory backup first, the rename is retried, and a
// failed retry restores the backup so the target is intact; only when even the restore fails are both the old and
// the new file kept, with both paths reported in the error for the operator to handle by hand. Unlike deletion,
// renaming leaves the old bytes whatever step a crash hits. rename/remove are injected so the Windows branch is testable off Windows.
func publishAtomicRename(tmpName, targetPath, goos string,
	rename func(string, string) error, remove func(string) error) error {
	err := rename(tmpName, targetPath)
	if err == nil {
		return nil
	}
	if goos == "windows" {
		backupName := tmpName + ".bak"
		if bakErr := rename(targetPath, backupName); bakErr == nil {
			if retryErr := rename(tmpName, targetPath); retryErr == nil {
				remove(backupName)
				return nil
			}
			if restoreErr := rename(backupName, targetPath); restoreErr != nil {
				return fmt.Errorf("rename 落盘失败且备份还原失败,旧内容在 %s,新内容在 %s(请手工处置): %w",
					backupName, tmpName, err)
			}
			remove(tmpName)
			return fmt.Errorf("rename 落盘失败(目标已从备份还原): %w", err)
		}
	}
	remove(tmpName)
	return fmt.Errorf("rename 落盘失败: %w", err)
}

package fs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestIsSafePrivateDirAndUserLockDir(t *testing.T) {
	base := t.TempDir()
	priv := filepath.Join(base, "private")
	if err := os.Mkdir(priv, 0o700); err != nil {
		t.Fatal(err)
	}
	if !IsSafePrivateDir(priv) {
		t.Fatalf("expected 0700 dir %s to pass IsSafePrivateDir", priv)
	}
	if !isSafeUserLockDir(priv) {
		t.Fatalf("expected 0700 dir %s to pass isSafeUserLockDir", priv)
	}

	missing := filepath.Join(base, "missing")
	if IsSafePrivateDir(missing) {
		t.Fatalf("expected missing dir %s to fail IsSafePrivateDir", missing)
	}
	if !isSafeUserLockDir(missing) {
		t.Fatalf("expected missing dir %s to pass isSafeUserLockDir", missing)
	}

	regFile := filepath.Join(base, "file.txt")
	if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if IsSafePrivateDir(regFile) || isSafeUserLockDir(regFile) {
		t.Fatalf("expected regular file %s to be rejected", regFile)
	}

	linkDir := filepath.Join(base, "link-dir")
	if err := os.Symlink(priv, linkDir); err == nil {
		if IsSafePrivateDir(linkDir) || isSafeUserLockDir(linkDir) {
			t.Fatalf("expected symlink dir %s to be rejected", linkDir)
		}
	}

	if runtime.GOOS == "windows" {
		if !IsSafePrivateDir(base) || !isSafeUserLockDir(base) {
			t.Fatalf("expected Windows TempDir %s to pass private dir checks despite synthesized 0777 mode", base)
		}
		return
	}

	wide := filepath.Join(base, "wide")
	if err := os.Mkdir(wide, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o777); err != nil {
		t.Fatal(err)
	}
	if IsSafePrivateDir(wide) || isSafeUserLockDir(wide) {
		t.Fatalf("expected world-writable dir %s to be rejected on POSIX", wide)
	}
	if err := os.Chmod(wide, 0o770); err != nil {
		t.Fatal(err)
	}
	if IsSafePrivateDir(wide) || isSafeUserLockDir(wide) {
		t.Fatalf("expected group-writable dir %s to be rejected on POSIX", wide)
	}
	if err := os.Chmod(wide, 0o750); err != nil {
		t.Fatal(err)
	}
	if !IsSafePrivateDir(wide) || !isSafeUserLockDir(wide) {
		t.Fatalf("expected 0750 dir %s to be accepted on POSIX", wide)
	}
}

func TestAcquireReclaimGateRecoversDeadClaimLock(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")
	gatePath := lockPath + ".reclaim"

	deadOwner, _ := json.Marshal(lockContent{
		PID:       999999999,
		Token:     "dead-gate",
		CreatedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	})
	if err := os.WriteFile(gatePath, deadOwner, 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-time.Hour)
	_ = os.Chtimes(gatePath, oldTime, oldTime)

	observedOwner, st, stable, err := observeLockOwner(gatePath)
	if err != nil || !stable || st == nil {
		t.Fatalf("observeLockOwner failed: stable=%v err=%v", stable, err)
	}
	claimPath := staleLockTombstonePath(gatePath, st, observedOwner) + ".claim"
	deadClaim, _ := json.Marshal(lockContent{
		PID:       999999998,
		Token:     "dead-claim",
		CreatedAt: oldTime.UTC().Format(time.RFC3339),
	})
	if err := os.WriteFile(claimPath, deadClaim, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(claimPath, oldTime, oldTime)

	release, acquired := acquireReclaimGate(lockPath, time.Second)
	if !acquired || release == nil {
		t.Fatalf("acquireReclaimGate deadlocked on stale .claim file %s", claimPath)
	}
	release()
}

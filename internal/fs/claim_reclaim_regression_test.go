package fs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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

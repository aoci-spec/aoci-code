//go:build linux

package fs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Locks production processIdentity behavior on Linux, matching b87c207 reclaim rules
// and directly exercising /proc/<pid>/stat parsing, ESRCH, EPERM+hidepid, missing /proc,
// and zombie states (locks N10/N11/N12 reclaim parity).
func TestLinuxProcessIdentityProductionReclaimParity(t *testing.T) {
	t.Run("self_pid_reads_real_proc_stat", func(t *testing.T) {
		id, alive, known := processIdentity(os.Getpid())
		if !known || !alive || id == "" {
			t.Fatalf("processIdentity(self) = (%q, %v, %v), want non-empty live known", id, alive, known)
		}
	})

	t.Run("esrch_returns_not_alive_known", func(t *testing.T) {
		prevSig := signalZero
		signalZero = func(int) error { return syscall.ESRCH }
		t.Cleanup(func() { signalZero = prevSig })

		id, alive, known := processIdentity(4194000)
		if !known || alive || id != "" {
			t.Fatalf("ESRCH must return (\"\", false, true), got (%q, %v, %v)", id, alive, known)
		}
	})

	t.Run("eperm_with_missing_proc_stat_stays_conservative_under_hidepid", func(t *testing.T) {
		prevSig := signalZero
		prevPath := procStatPath
		signalZero = func(int) error { return syscall.EPERM }
		procStatPath = func(int) string { return filepath.Join(t.TempDir(), "nonexistent-stat") }
		t.Cleanup(func() {
			signalZero = prevSig
			procStatPath = prevPath
		})

		_, alive, known := processIdentity(1)
		if known || !alive {
			t.Fatalf("EPERM + ENOENT /proc/<pid>/stat (hidepid) must return (alive=true, known=false), got alive=%v known=%v", alive, known)
		}
	})

	t.Run("live_kill_with_missing_proc_stat_stays_conservative_when_still_alive", func(t *testing.T) {
		prevSig := signalZero
		prevPath := procStatPath
		signalZero = func(int) error { return nil }
		procStatPath = func(int) string { return filepath.Join(t.TempDir(), "nonexistent-stat") }
		t.Cleanup(func() {
			signalZero = prevSig
			procStatPath = prevPath
		})

		_, alive, known := processIdentity(12345)
		if known || !alive {
			t.Fatalf("nil kill + ENOENT /proc/<pid>/stat while still alive must return (alive=true, known=false), got alive=%v known=%v", alive, known)
		}
	})

	t.Run("race_exit_between_kill_and_proc_stat_returns_not_alive_known", func(t *testing.T) {
		prevSig := signalZero
		prevPath := procStatPath
		calls := 0
		signalZero = func(int) error {
			calls++
			if calls == 1 {
				return nil
			}
			return syscall.ESRCH
		}
		procStatPath = func(int) string { return filepath.Join(t.TempDir(), "nonexistent-stat") }
		t.Cleanup(func() {
			signalZero = prevSig
			procStatPath = prevPath
		})

		_, alive, known := processIdentity(12345)
		if !known || alive {
			t.Fatalf("race exit (nil then ESRCH on ENOENT) must return (alive=false, known=true), got alive=%v known=%v", alive, known)
		}
	})

	t.Run("zombie_and_live_stat_parsing", func(t *testing.T) {
		dir := t.TempDir()
		statFile := filepath.Join(dir, "stat")
		prevSig := signalZero
		prevPath := procStatPath
		signalZero = func(int) error { return nil }
		procStatPath = func(int) string { return statFile }
		t.Cleanup(func() {
			signalZero = prevSig
			procStatPath = prevPath
		})

		// 19 fields after state: field index 0 is state, index 19 is start tick.
		liveStat := "1234 (aoci) S 1 1 1 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 987654 0 0\n"
		if err := os.WriteFile(statFile, []byte(liveStat), 0o644); err != nil {
			t.Fatal(err)
		}
		id, alive, known := processIdentity(1234)
		if !known || !alive || id != "987654" {
			t.Fatalf("live stat = (%q, %v, %v), want (\"987654\", true, true)", id, alive, known)
		}

		zombieStat := "1234 (aoci) Z 1 1 1 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 987654 0 0\n"
		if err := os.WriteFile(statFile, []byte(zombieStat), 0o644); err != nil {
			t.Fatal(err)
		}
		id, alive, known = processIdentity(1234)
		if !known || alive || id != "987654" {
			t.Fatalf("zombie stat = (%q, %v, %v), want (\"987654\", false, true)", id, alive, known)
		}
	})
}

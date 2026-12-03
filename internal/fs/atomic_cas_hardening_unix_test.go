//go:build unix

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestAtomicCASExchangeHostileUnixArtifactsFailClosedWithoutOOMOrHang(t *testing.T) {
	runBounded := func(t *testing.T, name string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			fn()
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s hung (>3s) on hostile exchange artifact", name)
		}
	}

	t.Run("swap_symlink_to_dev_zero_fails_closed_immediately", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		writeRawIntent(t, target, shaHex([]byte("old")), shaHex(cur))
		if err := os.Symlink("/dev/zero", target+".aoci-cas.swap"); err != nil {
			t.Fatal(err)
		}
		runBounded(t, "swap_symlink_dev_zero", func() {
			if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
				t.Errorf("symlink -> /dev/zero must be pending=true settleable=false, got %v %v", settleable, pending)
			}
			if _, pending, err := SettledAtomicWriteCASSHA256(target); !pending || !errors.Is(err, ErrAtomicCASRecovery) {
				t.Errorf("SettledAtomicWriteCASSHA256 must reject symlink -> /dev/zero, got pending=%v err=%v", pending, err)
			}
			if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
				t.Errorf("SettlePendingAtomicWriteCASDeleteOnly must reject symlink -> /dev/zero, got removed=%d err=%v", removed, err)
			}
			if err := RecoverAtomicWriteCAS(target); !errors.Is(err, ErrAtomicCASRecovery) {
				t.Errorf("RecoverAtomicWriteCAS must reject symlink -> /dev/zero, got err=%v", err)
			}
		})
	})

	t.Run("swap_symlink_to_regular_matching_file_refused_by_lstat", func(t *testing.T) {
		// Even when symlink points to a regular file whose SHA-256 equals intent.NewSHA256,
		// Lstat/O_NOFOLLOW must refuse it (kills "drop Lstat check" mutant).
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		writeRawIntent(t, target, shaHex([]byte("old")), shaHex(cur))
		if err := os.Symlink(target, target+".aoci-cas.swap"); err != nil {
			t.Fatal(err)
		}
		if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
			t.Fatalf("symlink to target must be pending=true settleable=false, got %v %v", settleable, pending)
		}
		if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("SettlePendingAtomicWriteCASDeleteOnly must refuse symlink swap, got removed=%d err=%v", removed, err)
		}
		if err := RecoverAtomicWriteCAS(target); !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("RecoverAtomicWriteCAS must refuse symlink swap, got err=%v", err)
		}
	})

	t.Run("intent_and_swap_fifo_fail_closed_without_hanging", func(t *testing.T) {
		for _, which := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			t.Run(which, func(t *testing.T) {
				dir := t.TempDir()
				target := filepath.Join(dir, "aoci.code.txt")
				cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
				if err := os.WriteFile(target, cur, 0o644); err != nil {
					t.Fatal(err)
				}
				if which == ".aoci-cas.swap" {
					writeRawIntent(t, target, shaHex(cur), shaHex([]byte("other")))
				}
				if err := unix.Mkfifo(target+which, 0o644); err != nil {
					t.Fatalf("mkfifo: %v", err)
				}
				runBounded(t, "fifo_"+which, func() {
					if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
						t.Errorf("FIFO %s must be pending=true settleable=false, got %v %v", which, settleable, pending)
					}
					if _, pending, err := SettledAtomicWriteCASSHA256(target); !pending || !errors.Is(err, ErrAtomicCASRecovery) {
						t.Errorf("SettledAtomicWriteCASSHA256 must reject FIFO %s, got pending=%v err=%v", which, pending, err)
					}
					if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
						t.Errorf("SettlePendingAtomicWriteCASDeleteOnly must reject FIFO %s, got removed=%d err=%v", which, removed, err)
					}
					if err := RecoverAtomicWriteCAS(target); !errors.Is(err, ErrAtomicCASRecovery) {
						t.Errorf("RecoverAtomicWriteCAS must reject FIFO %s, got err=%v", which, err)
					}
				})
			})
		}
	})

	t.Run("device_symlink_dev_null_rejected", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		writeRawIntent(t, target, shaHex([]byte{}), shaHex(cur))
		if err := os.Symlink("/dev/null", target+".aoci-cas.swap"); err != nil {
			t.Fatal(err)
		}
		if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
			t.Fatalf("symlink -> /dev/null must be pending=true settleable=false, got %v %v", settleable, pending)
		}
		if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("SettlePendingAtomicWriteCASDeleteOnly must reject /dev/null symlink, got removed=%d err=%v", removed, err)
		}
	})
}

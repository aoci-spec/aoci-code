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

	t.Run("symlink_target_with_intent_only_refused", func(t *testing.T) {
		// Kills U02 and U18 even when os.Stat would see a regular file through the symlink.
		dir := t.TempDir()
		realFile := filepath.Join(dir, "real.txt")
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
		if err := os.WriteFile(realFile, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realFile, target); err != nil {
			t.Fatal(err)
		}
		writeRawIntent(t, target, shaHex([]byte("old")), shaHex(cur))
		if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
			t.Fatalf("symlink target must be pending=true settleable=false, got %v %v", settleable, pending)
		}
		if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("delete-only must refuse symlink target, got removed=%d err=%v", removed, err)
		}
		if _, err := os.Lstat(target + ".aoci-cas.intent"); err != nil {
			t.Fatalf("intent must remain when target is a symlink: %v", err)
		}
	})

	t.Run("corrupt_intent_with_non_regular_swap_reports_non_regular_before_json_parse", func(t *testing.T) {
		// Kills U09: shared recoverAtomicCAS must inspect all exchange names before unmarshaling intent.
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target+".aoci-cas.intent", []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, target+".aoci-cas.swap"); err != nil {
			t.Fatal(err)
		}
		err := RecoverAtomicWriteCAS(target)
		if !errors.Is(err, ErrAtomicCASRecovery) || !containsSubstr(err.Error(), errAtomicCASNonRegularFile.Error()) {
			t.Fatalf("RecoverAtomicWriteCAS must reject non-regular exchange artifact before JSON unmarshal, got: %v", err)
		}
	})

	t.Run("open_regular_file_no_follow_rejects_toctou_inode_swap_symlink_and_fifo", func(t *testing.T) {
		// Kills U04 (fstat/SameFile check) and U04b (O_NOFOLLOW|O_NONBLOCK flags).
		t.Run("inode_replaced_between_lstat_and_open", func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "swap")
			other := filepath.Join(dir, "other")
			if err := os.WriteFile(p, []byte("first"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(other, []byte("second"), 0o644); err != nil {
				t.Fatal(err)
			}
			prev := afterAtomicOpenLstat
			afterAtomicOpenLstat = func(path string) {
				if path == p {
					_ = os.Rename(other, p)
				}
			}
			t.Cleanup(func() { afterAtomicOpenLstat = prev })

			f, _, err := openRegularFileNoFollow(p)
			if f != nil {
				_ = f.Close()
			}
			if !errors.Is(err, errAtomicCASNonRegularFile) {
				t.Fatalf("inode replacement between Lstat and open must fail with errAtomicCASNonRegularFile, got err=%v", err)
			}
		})

		t.Run("symlink_swapped_between_lstat_and_open", func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "swap")
			other := filepath.Join(dir, "other")
			if err := os.WriteFile(p, []byte("first"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(other, []byte("second"), 0o644); err != nil {
				t.Fatal(err)
			}
			prev := afterAtomicOpenLstat
			afterAtomicOpenLstat = func(path string) {
				if path == p {
					_ = os.Remove(p)
					_ = os.Symlink(other, p)
				}
			}
			t.Cleanup(func() { afterAtomicOpenLstat = prev })

			f, _, err := openRegularFileNoFollow(p)
			if f != nil {
				_ = f.Close()
			}
			if err == nil {
				t.Fatalf("symlink swapped between Lstat and open must be refused by O_NOFOLLOW")
			}
		})

		t.Run("fifo_swapped_between_lstat_and_open_does_not_block", func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "swap")
			if err := os.WriteFile(p, []byte("first"), 0o644); err != nil {
				t.Fatal(err)
			}
			prev := afterAtomicOpenLstat
			afterAtomicOpenLstat = func(path string) {
				if path == p {
					_ = os.Remove(p)
					_ = unix.Mkfifo(p, 0o600)
				}
			}
			t.Cleanup(func() { afterAtomicOpenLstat = prev })

			runBounded(t, "toctou_fifo", func() {
				f, _, err := openRegularFileNoFollow(p)
				if f != nil {
					_ = f.Close()
				}
				if err == nil {
					t.Errorf("FIFO swapped between Lstat and open must fail without blocking")
				}
			})
		})
	})
}

func containsSubstr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

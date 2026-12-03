package fs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRawIntent(t *testing.T, targetPath, expectedSHA, newSHA string) {
	t.Helper()
	raw, err := json.Marshal(atomicCASIntent{
		Target:         filepath.Base(targetPath),
		ExpectedSHA256: expectedSHA,
		NewSHA256:      newSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetPath+".aoci-cas.intent", raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestSettlePendingAtomicWriteCASDeleteOnlyNeverReplacesTarget(t *testing.T) {
	t.Run("rollback_shape_refused_and_target_untouched", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent bytes\n")
		third := []byte("#AOCI-CODE-VOLUME: 1\nunplanned capture bytes\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		writeRawIntent(t, target, shaHex([]byte("older")), shaHex(cur))
		if err := os.WriteFile(target+".aoci-cas.swap", third, 0o644); err != nil {
			t.Fatal(err)
		}

		if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
			t.Fatalf("rollback shape must be pending and NOT settleable, got settleable=%v pending=%v", settleable, pending)
		}
		removed, err := SettlePendingAtomicWriteCASDeleteOnly(target)
		if !errors.Is(err, ErrAtomicCASRecovery) || removed != 0 {
			t.Fatalf("delete-only must refuse rollback shape with ErrAtomicCASRecovery and removed=0, got removed=%d err=%v", removed, err)
		}
		got, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(got, cur) {
			t.Fatalf("target bytes changed on delete-only refusal: got=%q want=%q err=%v", got, cur, err)
		}
		for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			if _, err := os.Lstat(target + suffix); err != nil {
				t.Fatalf("exchange artifact %s must remain intact on refusal: %v", suffix, err)
			}
		}
	})

	t.Run("post_exchange_and_intent_only_delete_without_changing_target", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent bytes\n")
		old := []byte("#AOCI-CODE-VOLUME: 1\nprevious bytes\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		writeRawIntent(t, target, shaHex(old), shaHex(cur))
		if err := os.WriteFile(target+".aoci-cas.swap", old, 0o644); err != nil {
			t.Fatal(err)
		}

		if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); !settleable || !pending {
			t.Fatalf("post-exchange must be settleable, got settleable=%v pending=%v", settleable, pending)
		}
		removed, err := SettlePendingAtomicWriteCASDeleteOnly(target)
		if err != nil || removed != 2 {
			t.Fatalf("post-exchange delete-only want removed=2 err=nil, got removed=%d err=%v", removed, err)
		}
		got, _ := os.ReadFile(target)
		if !bytes.Equal(got, cur) {
			t.Fatalf("target bytes changed")
		}

		// Intent-only case.
		writeRawIntent(t, target, shaHex(cur), shaHex(old))
		removed, err = SettlePendingAtomicWriteCASDeleteOnly(target)
		if err != nil || removed != 1 {
			t.Fatalf("intent-only delete-only want removed=1 err=nil, got removed=%d err=%v", removed, err)
		}
		// Steady state removes 0 files.
		removed, err = SettlePendingAtomicWriteCASDeleteOnly(target)
		if err != nil || removed != 0 {
			t.Fatalf("clean state delete-only want removed=0 err=nil, got removed=%d err=%v", removed, err)
		}
	})
}

func TestAtomicCASExchangeSizeBoundsAndDirectoryRefusal(t *testing.T) {
	t.Run("oversize_regular_intent_rejected_even_when_valid_json", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		// Valid JSON padded past maxAtomicCASIntentBytes (4096 B).
		base, _ := json.Marshal(atomicCASIntent{
			Target:         "aoci.code.txt",
			ExpectedSHA256: shaHex(cur),
			NewSHA256:      shaHex([]byte("other")),
		})
		padded := append(bytes.Repeat([]byte(" "), maxAtomicCASIntentBytes), base...)
		if err := os.WriteFile(target+".aoci-cas.intent", padded, 0o644); err != nil {
			t.Fatal(err)
		}

		if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
			t.Fatalf("oversize intent must be pending=true settleable=false, got settleable=%v pending=%v", settleable, pending)
		}
		if _, pending, err := SettledAtomicWriteCASSHA256(target); !pending || !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("SettledAtomicWriteCASSHA256 must fail closed on oversize intent, got pending=%v err=%v", pending, err)
		}
		if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("SettlePendingAtomicWriteCASDeleteOnly must fail closed on oversize intent, got removed=%d err=%v", removed, err)
		}
		if err := RecoverAtomicWriteCAS(target); !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("RecoverAtomicWriteCAS must fail closed on oversize intent, got err=%v", err)
		}
	})

	t.Run("oversize_regular_swap_rejected_even_when_digest_matches_intent", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "aoci.code.txt")
		cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
		if err := os.WriteFile(target, cur, 0o644); err != nil {
			t.Fatal(err)
		}
		// Create a sparse regular file strictly larger than maxAtomicCASReadOnlyBytes (16 MiB + 1 byte)
		// whose SHA-256 matches intent.NewSHA256, so dropping the size cap would wrongly mark it settleable.
		oversizeLen := int64(maxAtomicCASReadOnlyBytes) + 1
		swapPath := target + ".aoci-cas.swap"
		f, err := os.Create(swapPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(oversizeLen); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()

		h := sha256.New()
		zeros := make([]byte, 32*1024)
		for rem := oversizeLen; rem > 0; {
			chunk := int64(len(zeros))
			if rem < chunk {
				chunk = rem
			}
			_, _ = h.Write(zeros[:chunk])
			rem -= chunk
		}
		oversizeSHA := hex.EncodeToString(h.Sum(nil))
		writeRawIntent(t, target, shaHex(cur), oversizeSHA)

		if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
			t.Fatalf("oversize swap must be pending=true settleable=false, got settleable=%v pending=%v", settleable, pending)
		}
		if _, pending, err := SettledAtomicWriteCASSHA256(target); !pending || !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("SettledAtomicWriteCASSHA256 must fail closed on oversize swap, got pending=%v err=%v", pending, err)
		}
		if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
			t.Fatalf("SettlePendingAtomicWriteCASDeleteOnly must fail closed on oversize swap, got removed=%d err=%v", removed, err)
		}
	})

	t.Run("directory_exchange_names_fail_closed_across_all_primitives", func(t *testing.T) {
		for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
			t.Run(strings.TrimPrefix(suffix, "."), func(t *testing.T) {
				dir := t.TempDir()
				target := filepath.Join(dir, "aoci.code.txt")
				cur := []byte("#AOCI-CODE-VOLUME: 1\ncurrent\n")
				if err := os.WriteFile(target, cur, 0o644); err != nil {
					t.Fatal(err)
				}
				if suffix == ".aoci-cas.swap" {
					writeRawIntent(t, target, shaHex(cur), shaHex([]byte("other")))
				}
				if err := os.Mkdir(target+suffix, 0o755); err != nil {
					t.Fatal(err)
				}
				if settleable, pending := CanSettleAtomicWriteCASWithoutContentChange(target); settleable || !pending {
					t.Fatalf("directory %s must be pending=true settleable=false, got %v %v", suffix, settleable, pending)
				}
				if _, pending, err := SettledAtomicWriteCASSHA256(target); !pending || !errors.Is(err, ErrAtomicCASRecovery) {
					t.Fatalf("SettledAtomicWriteCASSHA256 must fail closed on directory %s: pending=%v err=%v", suffix, pending, err)
				}
				if removed, err := SettlePendingAtomicWriteCASDeleteOnly(target); removed != 0 || !errors.Is(err, ErrAtomicCASRecovery) {
					t.Fatalf("SettlePendingAtomicWriteCASDeleteOnly must fail closed on directory %s: removed=%d err=%v", suffix, removed, err)
				}
				if err := RecoverAtomicWriteCAS(target); !errors.Is(err, ErrAtomicCASRecovery) {
					t.Fatalf("RecoverAtomicWriteCAS must fail closed on directory %s: err=%v", suffix, err)
				}
			})
		}
	})
}

// Darwin atomic path exchange: renamex_np(RENAME_SWAP) captures the real preimage at the instant of the swap.
package fs

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func exchangeAtomicPaths(first, second string) error {
	return unix.RenamexNp(first, second, unix.RENAME_SWAP)
}

func normalizeAtomicExchangeArtifacts(swapPath string) error {
	// Refuse stray cross-platform exchange artifacts synced onto Darwin
	// so recovery never clears intent while leaving orphaned exchange files.
	for _, artifact := range []string{swapPath + ".capture", swapPath + ".exchange-backup"} {
		if _, err := os.Lstat(artifact); err == nil {
			return fmt.Errorf("%w: 未决原子交换残留文件存在: %s", ErrAtomicCASRecovery, artifact)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func effectiveAtomicExchangeSwap(swapPath string) (string, error) {
	if err := normalizeAtomicExchangeArtifacts(swapPath); err != nil {
		return "", err
	}
	return swapPath, nil
}

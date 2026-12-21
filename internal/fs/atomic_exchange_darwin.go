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

func normalizeAtomicExchangeArtifacts(target string) error {
	// T2-10: Refuse stray cross-platform exchange artifacts synced onto Darwin
	// so recovery never clears intent while leaving orphaned exchange files.
	for _, artifact := range []string{target + ".aoci-cas.capture", target + ".aoci-cas.exchange-backup"} {
		if _, err := os.Lstat(artifact); err == nil {
			return fmt.Errorf("未决原子交换残留文件存在: %s", artifact)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func effectiveAtomicExchangeSwap(swapPath string) (string, error) { return swapPath, nil }

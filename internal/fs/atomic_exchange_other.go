//go:build !linux && !darwin && !windows

// Other platforms lack an atomic path-exchange primitive usable from the standard library; the safe direction
// is an explicit "unavailable", never a fall-back to a compare-then-rename pseudo CAS.
package fs

import (
	"fmt"
	"os"
)

func exchangeAtomicPaths(_, _ string) error {
	return fmt.Errorf("当前平台不支持原子路径交换")
}

func normalizeAtomicExchangeArtifacts(target string) error {
	// T2-10: Refuse stray cross-platform exchange artifacts synced from another OS.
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

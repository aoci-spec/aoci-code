//go:build !unix && !windows

package fs

import (
	"fmt"
	"os"
)

func openRegularFileNoFollow(path string) (*os.File, os.FileInfo, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, linfo, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		_ = f.Close()
		return nil, finfo, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
	}
	return f, finfo, nil
}

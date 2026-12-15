//go:build windows

package fs

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// openRegularFileNoFollow opens path read-only on Windows without following
// symlinks or reparse points, verifying that both Lstat and the opened handle
// describe the same regular file.
func openRegularFileNoFollow(path string) (*os.File, os.FileInfo, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, linfo, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, nil, err
	}
	handle, err := windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		if err == windows.ERROR_FILE_NOT_FOUND || err == windows.ERROR_PATH_NOT_FOUND {
			return nil, nil, os.ErrNotExist
		}
		return nil, nil, err
	}
	f := os.NewFile(uintptr(handle), path)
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

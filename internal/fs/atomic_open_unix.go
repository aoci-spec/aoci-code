//go:build unix

package fs

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// afterAtomicOpenLstat is a test-only hook invoked between os.Lstat and
// unix.Open so unit tests can deterministically exercise post-Lstat TOCTOU
// swaps (regular->other regular, regular->symlink, regular->FIFO).
var afterAtomicOpenLstat = func(string) {}

// openRegularFileNoFollow opens path read-only without following symlinks and
// without blocking on FIFOs or special devices. It Lstats first, opens with
// O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC, and fstats to verify the open descriptor is
// still the same regular file.
func openRegularFileNoFollow(path string) (*os.File, os.FileInfo, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, linfo, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
	}
	afterAtomicOpenLstat(path)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EISDIR) {
			return nil, linfo, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
		}
		if errors.Is(err, unix.ENOENT) {
			return nil, nil, os.ErrNotExist
		}
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), path)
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

// OpenAppendRegularFileNoFollow opens path for append-only writing without
// following symlinks or blocking on FIFOs/devices.
func OpenAppendRegularFileNoFollow(path string, perm os.FileMode) (*os.File, error) {
	linfo, statErr := os.Lstat(path)
	if statErr == nil {
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	fd, err := unix.Open(path, unix.O_APPEND|unix.O_CREAT|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, uint32(perm))
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENXIO) {
			return nil, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
		}
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !finfo.Mode().IsRegular() || (statErr == nil && !os.SameFile(linfo, finfo)) {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %s", errAtomicCASNonRegularFile, path)
	}
	return f, nil
}

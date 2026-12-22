//go:build !unix && !windows

package fs

import (
	"fmt"
	"os"
)

// openRegularFileNoFollow fails closed on platforms that lack a non-blocking,
// no-follow open primitive (unlike Unix O_NOFOLLOW|O_NONBLOCK and Windows
// FILE_FLAG_OPEN_REPARSE_POINT), so a path replaced by a symlink or FIFO after
// Lstat can never be followed or block the caller.
func openRegularFileNoFollow(path string) (*os.File, os.FileInfo, error) {
	return nil, nil, fmt.Errorf("%w: non-blocking no-follow open unavailable on this platform: %s", ErrAtomicCASUnavailable, path)
}

func OpenAppendRegularFileNoFollow(path string, _ os.FileMode) (*os.File, error) {
	return nil, fmt.Errorf("%w: non-blocking no-follow append open unavailable on this platform: %s", ErrAtomicCASUnavailable, path)
}

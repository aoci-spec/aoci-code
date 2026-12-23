//go:build !windows

package fs

import (
	"os"
	"strconv"
	"syscall"
)

func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(stat.Uid) == os.Getuid()
}

func privateDirModeSafe(info os.FileInfo) bool {
	return info.Mode().Perm()&0o022 == 0
}

func currentUserTag() string { return strconv.Itoa(os.Getuid()) }

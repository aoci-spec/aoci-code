//go:build windows

package fs

import "os"

// The temporary directory is per user on Windows.
func ownedByCurrentUser(os.FileInfo) bool { return true }

// Windows directories are governed by NTFS ACLs rather than POSIX permission
// bits, and Go's os.Lstat synthesizes 0o777 for writable directories.
func privateDirModeSafe(os.FileInfo) bool { return true }

func currentUserTag() string { return "user" }

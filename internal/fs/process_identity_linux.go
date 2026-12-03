//go:build linux

package fs

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// processIdentity binds the PID to the process start tick from /proc stat, which detects PID reuse.
func processIdentity(pid int) (string, bool, bool) {
	err := syscall.Kill(pid, 0)
	switch {
	case errors.Is(err, syscall.ESRCH):
		return "", false, true
	case err != nil && !errors.Is(err, syscall.EPERM):
		return "", false, false
	}
	data, readErr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if readErr != nil {
		// If /proc is unavailable (empty tmpfs, chroot) or kill returned EPERM
		// (hidepid hides another user's /proc/<pid>/stat with ENOENT), we cannot
		// prove the holder exited. Even when kill succeeded earlier, confirm
		// ESRCH before asserting death.
		if !procReadable() || errors.Is(err, syscall.EPERM) {
			return "", true, false
		}
		if os.IsNotExist(readErr) && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return "", false, true
		}
		return "", true, false
	}
	closing := strings.LastIndexByte(string(data), ')')
	if closing < 0 {
		return "", true, false
	}
	fields := strings.Fields(string(data[closing+1:]))
	// The first field after the closing parenthesis is stat field 3; the start tick is field 22, index 19.
	if len(fields) <= 19 {
		return "", true, false
	}
	// stat field 3 is the process state; a zombie or dead process may still let kill(pid,0) succeed,
	// but it can no longer hold or recover an AOCI critical section, so its stale lock must be reclaimable.
	if fields[0] == "Z" || fields[0] == "X" || fields[0] == "x" {
		return fields[19], false, true
	}
	return fields[19], true, true
}

func currentPIDNamespace() string {
	target, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return ""
	}
	return target
}

func procReadable() bool {
	_, err := os.Stat("/proc/self/stat")
	return err == nil
}

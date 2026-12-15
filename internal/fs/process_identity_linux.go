//go:build linux

package fs

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// signalZero and procStatPath are production syscall/path seams; tests may
// override them to verify missing-/proc and EPERM+hidepid behavior directly on
// the production processIdentity logic without changing production behavior.
var (
	signalZero   = func(pid int) error { return syscall.Kill(pid, 0) }
	procStatPath = func(pid int) string { return fmt.Sprintf("/proc/%d/stat", pid) }
)

// processIdentity binds the PID to the process start tick from /proc stat, which detects PID reuse.
// Its reclaim semantics match b87c207: ESRCH or a missing /proc/<pid>/stat entry returns
// (alive=false, known=true), while unreadable-but-present stat returns (alive=true, known=false).
func processIdentity(pid int) (string, bool, bool) {
	err := signalZero(pid)
	switch {
	case errors.Is(err, syscall.ESRCH):
		return "", false, true
	case err != nil && !errors.Is(err, syscall.EPERM):
		return "", false, false
	}
	data, readErr := os.ReadFile(procStatPath(pid))
	if os.IsNotExist(readErr) {
		return "", false, true
	}
	if readErr != nil {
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

//go:build !windows

package hooks

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// S7e: A FIFO planted at a host config path must never hang Doctor or status checks.
func TestDoctorInspectSkipsFIFOWithoutHanging(t *testing.T) {
	root := t.TempDir()
	fifoPath := filepath.Join(root, ".mcp.json")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	done := make(chan []HostBinaryBinding, 1)
	go func() {
		if IsClaudeMCPInstalled(root) {
			t.Errorf("FIFO .mcp.json must not report installed")
		}
		bindings, _ := InspectHostBinaryBindings(root)
		done <- bindings
	}()
	select {
	case bindings := <-done:
		if len(bindings) != 1 || !bindings[0].NonRegularFile || bindings[0].ConfigRel != ".mcp.json" {
			t.Fatalf("S7e: FIFO .mcp.json must report NonRegularFile without blocking: %+v", bindings)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("S7e: InspectHostBinaryBindings hung on FIFO .mcp.json")
	}
}

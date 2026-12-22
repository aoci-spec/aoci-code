package mcptools

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	afs "github.com/aoci-spec/aoci-code/internal/fs"
)

func TestMCPRegistryRegisterDiscoverAndPruneDeadOrReused(t *testing.T) {
	registryDir := t.TempDir()
	repoRoot := t.TempDir()

	// Spawn a real helper child process so DiscoverRegisteredServers observes a
	// live non-self PID with a verifiable process start identity.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMCPRegistryHelperProcess$")
	cmd.Env = append(os.Environ(), "AOCI_MCP_REGISTRY_HELPER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if ready, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatalf("helper readiness=%q, err=%v", ready, err)
	}

	childPID := cmd.Process.Pid
	childID, alive, known := afs.ProcessIdentity(childPID)
	if !alive || !known {
		t.Fatalf("expected live helper PID %d to be observable, got alive=%v known=%v", childPID, alive, known)
	}

	writeRecord := func(name string, rec RegisteredServer) string {
		t.Helper()
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(registryDir, name)
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// 1. Live record matching the child process.
	livePath := writeRecord("mcp-live.json", RegisteredServer{
		Version:         mcpRegistryVersion,
		PID:             childPID,
		ProcessIdentity: childID,
		Root:            repoRoot,
		Executable:      "/usr/local/bin/aoci",
		Args:            []string{"aoci", "mcp", "--repo", repoRoot},
		StartedAt:       time.Now().UTC().Format(time.RFC3339),
	})
	// 2. PID-reused record (same live PID, incompatible/different start identity).
	reusedIdentity := childID + "-reused"
	if childID == "" {
		reusedIdentity = "different"
	}
	reusedPath := writeRecord("mcp-reused.json", RegisteredServer{
		Version:         mcpRegistryVersion,
		PID:             childPID,
		ProcessIdentity: reusedIdentity,
		Root:            repoRoot,
		StartedAt:       time.Now().UTC().Format(time.RFC3339),
	})
	// 3. Symlink record must be skipped without following or removing target.
	outsideTarget := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outsideTarget, []byte(`{"version":1,"pid":1,"root":"/tmp"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(registryDir, "mcp-link.json")
	_ = os.Symlink(outsideTarget, symlinkPath)

	// 4. Registering self should create a file and cleanup should remove it.
	unregister := RegisterRunningServer(registryDir, repoRoot, "/usr/local/bin/aoci")
	// Self is filtered out by DiscoverRegisteredServers, so only the live child remains.
	discovered := DiscoverRegisteredServers(registryDir)
	if len(discovered) != 1 {
		t.Fatalf("discovered=%+v, want 1 live child", discovered)
	}
	if discovered[0].PID != childPID || discovered[0].Root != repoRoot {
		t.Fatalf("unexpected discovered record: %+v", discovered[0])
	}
	if _, err := os.Stat(reusedPath); !os.IsNotExist(err) {
		t.Fatalf("expected PID-reused record %s to be pruned, stat err=%v", reusedPath, err)
	}
	if _, err := os.Stat(outsideTarget); err != nil {
		t.Fatalf("outside symlink target should remain untouched: %v", err)
	}

	unregister()
	unregister() // idempotent

	// Kill child and verify dead record is pruned on next discovery.
	_ = stdin.Close()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if after := DiscoverRegisteredServers(registryDir); len(after) != 0 {
		t.Fatalf("expected 0 servers after helper exit, got %+v", after)
	}
	if _, err := os.Stat(livePath); !os.IsNotExist(err) {
		t.Fatalf("expected dead record %s to be pruned, stat err=%v", livePath, err)
	}
}

func TestMCPRegistryHelperProcess(t *testing.T) {
	if os.Getenv("AOCI_MCP_REGISTRY_HELPER") != "1" {
		return
	}
	_, _ = io.WriteString(os.Stdout, "ready\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

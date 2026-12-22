package ui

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
	"github.com/aoci-spec/aoci-code/internal/mcptools"
)

func TestMergeDiscoveredServersPrefersOSEntryAndAddsRegistryOnlyServers(t *testing.T) {
	registryDir := t.TempDir()
	osRepo := t.TempDir()
	regRepo := t.TempDir()
	deletedRepo := filepath.Join(t.TempDir(), "removed")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMergeDiscoveryHelperProcess$")
	cmd.Env = append(os.Environ(), "AOCI_UI_MERGE_HELPER=1")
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
		t.Fatalf("helper PID %d not observable", childPID)
	}

	writeRec := func(name string, rec mcptools.RegisteredServer) {
		t.Helper()
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(registryDir, name), append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Registry entry whose root exists and is not in osInstances -> should be added.
	writeRec("mcp-reg.json", mcptools.RegisteredServer{
		Version:         1,
		PID:             childPID,
		ProcessIdentity: childID,
		Root:            regRepo,
		Executable:      "/opt/aoci/bin/aoci",
		Args:            []string{"aoci", "mcp", "--repo", regRepo},
		StartedAt:       time.Now().UTC().Format(time.RFC3339),
	})
	// Registry entry whose root was deleted -> must be skipped.
	writeRec("mcp-gone.json", mcptools.RegisteredServer{
		Version:         1,
		PID:             childPID,
		ProcessIdentity: childID,
		Root:            deletedRepo,
		StartedAt:       time.Now().UTC().Format(time.RFC3339),
	})

	// Case 1: OS scan returned nothing (macOS/Windows path).
	merged := mergeDiscoveredServers(nil, registryDir)
	if len(merged) != 1 || merged[0].PID != childPID || merged[0].Root != canonicalRootPath(regRepo) {
		t.Fatalf("registry-only merge got %+v, want 1 entry for %s", merged, regRepo)
	}

	// Case 2: OS scan already found the same PID with ExecutableDeleted=true -> OS entry wins.
	osList := []Instance{{
		PID:               childPID,
		Root:              canonicalRootPath(osRepo),
		Executable:        "/usr/local/bin/aoci",
		ExecutableDeleted: true,
	}}
	mergedWithOS := mergeDiscoveredServers(osList, registryDir)
	if len(mergedWithOS) != 1 {
		t.Fatalf("mergedWithOS=%+v, want deduplicated 1 entry", mergedWithOS)
	}
	if !mergedWithOS[0].ExecutableDeleted || mergedWithOS[0].Root != canonicalRootPath(osRepo) {
		t.Fatalf("expected OS entry to win on duplicate PID, got %+v", mergedWithOS[0])
	}
}

func TestMergeDiscoveryHelperProcess(t *testing.T) {
	if os.Getenv("AOCI_UI_MERGE_HELPER") != "1" {
		return
	}
	_, _ = io.WriteString(os.Stdout, "ready\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

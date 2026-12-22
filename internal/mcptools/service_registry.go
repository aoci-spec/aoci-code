package mcptools

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	afs "github.com/aoci-spec/aoci-code/internal/fs"
)

const (
	mcpRegistryEnvVar      = "AOCI_MCP_REGISTRY_DIR"
	mcpRegistryVersion     = 1
	mcpRegistryFilePrefix  = "mcp-"
	mcpRegistryFileSuffix  = ".json"
	mcpRegistryMaxReadSize = 64 * 1024
)

// RegisteredServer describes one running `aoci mcp` stdio process recorded in
// the current user's cache directory so `aoci ui` can discover live servers on
// macOS, Windows, and Linux alike without touching repository files.
type RegisteredServer struct {
	Version         int      `json:"version"`
	PID             int      `json:"pid"`
	ProcessIdentity string   `json:"process_identity,omitempty"`
	Root            string   `json:"root"`
	Executable      string   `json:"executable,omitempty"`
	Args            []string `json:"args,omitempty"`
	StartedAt       string   `json:"started_at,omitempty"`
}

// MCPRegistryDir resolves where running MCP server registrations live: an
// explicit override, then AOCI_MCP_REGISTRY_DIR, then os.UserCacheDir().
func MCPRegistryDir(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	if env := strings.TrimSpace(os.Getenv(mcpRegistryEnvVar)); env != "" {
		return env, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "aoci", "mcp-servers"), nil
}

// RegisterRunningServer publishes a best-effort per-user registration file for
// the current `aoci mcp` process and returns an idempotent cleanup function.
// Registration failures never block server startup.
func RegisterRunningServer(overrideDir, root, executable string) func() {
	noop := func() {}
	if strings.TrimSpace(root) == "" {
		return noop
	}
	dir, err := MCPRegistryDir(overrideDir)
	if err != nil || strings.TrimSpace(dir) == "" {
		return noop
	}
	if !ensureSafeRegistryDir(dir) {
		return noop
	}
	pid := os.Getpid()
	identity, alive, known := afs.ProcessIdentity(pid)
	if !known || !alive {
		identity = ""
	}
	record := RegisteredServer{
		Version:         mcpRegistryVersion,
		PID:             pid,
		ProcessIdentity: identity,
		Root:            root,
		Executable:      executable,
		Args:            append([]string{}, os.Args...),
		StartedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return noop
	}
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return noop
	}
	recordPath := filepath.Join(dir, fmt.Sprintf("%s%d-%s%s", mcpRegistryFilePrefix, pid, hex.EncodeToString(nonce[:]), mcpRegistryFileSuffix))
	if err := afs.AtomicWriteMode(recordPath, append(payload, '\n'), 0o600); err != nil {
		return noop
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = os.Remove(recordPath)
		})
	}
}

// DiscoverRegisteredServers lists live registered `aoci mcp` servers in the
// per-user registry, pruning records whose PID has exited or been reused.
// Symlinks, non-regular files, oversized files, and the current PID are skipped.
func DiscoverRegisteredServers(overrideDir string) []RegisteredServer {
	dir, err := MCPRegistryDir(overrideDir)
	if err != nil || strings.TrimSpace(dir) == "" {
		return nil
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	selfPID := os.Getpid()
	live := make([]RegisteredServer, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, mcpRegistryFilePrefix) || !strings.HasSuffix(name, mcpRegistryFileSuffix) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			continue
		}
		fullPath := filepath.Join(dir, name)
		record, ok := readRegisteredServerFile(fullPath)
		if !ok {
			continue
		}
		if record.PID == selfPID {
			continue
		}
		identity, alive, known := afs.ProcessIdentity(record.PID)
		if !alive {
			if known {
				_ = os.Remove(fullPath)
			}
			continue
		}
		if known && record.ProcessIdentity != "" && identity != "" &&
			afs.ProcessIdentityComparable(record.ProcessIdentity, identity) &&
			record.ProcessIdentity != identity {
			_ = os.Remove(fullPath)
			continue
		}
		live = append(live, record)
	}
	sort.Slice(live, func(i, j int) bool {
		if live[i].PID != live[j].PID {
			return live[i].PID < live[j].PID
		}
		if live[i].StartedAt != live[j].StartedAt {
			return live[i].StartedAt < live[j].StartedAt
		}
		return live[i].Root < live[j].Root
	})
	return live
}

func ensureSafeRegistryDir(dir string) bool {
	if info, err := os.Lstat(dir); err == nil {
		return info.IsDir() && info.Mode()&os.ModeSymlink == 0
	} else if !os.IsNotExist(err) {
		return false
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func readRegisteredServerFile(path string) (RegisteredServer, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > mcpRegistryMaxReadSize {
		return RegisteredServer{}, false
	}
	file, err := os.Open(path)
	if err != nil {
		return RegisteredServer{}, false
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !os.SameFile(info, stat) {
		return RegisteredServer{}, false
	}
	data, err := io.ReadAll(io.LimitReader(file, mcpRegistryMaxReadSize+1))
	if err != nil || len(data) > mcpRegistryMaxReadSize {
		return RegisteredServer{}, false
	}
	var record RegisteredServer
	if err := json.Unmarshal(data, &record); err != nil {
		return RegisteredServer{}, false
	}
	if record.Version != mcpRegistryVersion || record.PID <= 0 || strings.TrimSpace(record.Root) == "" {
		return RegisteredServer{}, false
	}
	return record, true
}

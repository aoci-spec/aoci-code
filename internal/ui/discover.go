package ui

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/mcptools"
)

// Instance is one running `aoci mcp` server observed on this machine.
type Instance struct {
	PID               int      `json:"pid"`
	Root              string   `json:"root"`
	Executable        string   `json:"executable,omitempty"`
	ExecutableDeleted bool     `json:"executable_replaced_on_disk"`
	Args              []string `json:"args"`
	StartedAt         string   `json:"started_at,omitempty"`
}

// parseServerCommandLine recognises `<aoci> [--repo <root>|--repo=<root>] ... mcp`
// and returns the declared repository root without resolving relative paths.
// A process whose argv[0] is not an aoci binary, or that does not run the mcp
// subcommand, is not a server.
func parseServerCommandLine(pid int, args []string) (Instance, bool) {
	if len(args) < 2 {
		return Instance{}, false
	}
	base := args[0]
	if cut := strings.LastIndexAny(base, `/\\`); cut >= 0 {
		base = base[cut+1:]
	}
	name := strings.TrimSuffix(base, ".exe")
	if name != "aoci" {
		return Instance{}, false
	}
	instance := Instance{PID: pid, Args: append([]string{}, args...)}
	isServer := false
	seenSubcommand := false
	for index := 1; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "--":
			// Skip bare separator and continue scanning so test harness wrappers
			// (`aoci -test.run=... -- mcp --repo <dir>`) still extract --repo.
			continue
		case arg == "--repo" && index+1 < len(args):
			instance.Root = args[index+1]
			index++
		case strings.HasPrefix(arg, "--repo="):
			instance.Root = strings.TrimPrefix(arg, "--repo=")
		case strings.HasPrefix(arg, "-"):
			// Skip value for known value-taking global flags so a flag value
			// named "mcp" is never mistaken for the mcp subcommand.
			if !strings.Contains(arg, "=") && (arg == "--locale" || arg == "--log-level" || arg == "--config") && index+1 < len(args) {
				index++
			}
		default:
			// Only the first positional argument is the Cobra subcommand.
			if !seenSubcommand {
				seenSubcommand = true
				if arg == "mcp" {
					isServer = true
				} else {
					return Instance{}, false
				}
			}
		}
	}
	if !isServer {
		return Instance{}, false
	}
	return instance, true
}

// mergeDiscoveredServers combines OS-level process scans (such as /proc on
// Linux, which also reports replaced executables) with the cross-platform
// per-user MCP server registry written by `aoci mcp`. Duplicate PIDs retain
// the OS entry so Linux ExecutableDeleted detection stays authoritative.
func mergeDiscoveredServers(osInstances []Instance, registryDir string) []Instance {
	merged := make([]Instance, 0, len(osInstances))
	seenPID := make(map[int]struct{}, len(osInstances))
	for _, instance := range osInstances {
		merged = append(merged, instance)
		if instance.PID > 0 {
			seenPID[instance.PID] = struct{}{}
		}
	}
	for _, registered := range mcptools.DiscoverRegisteredServers(registryDir) {
		if registered.PID > 0 {
			if _, ok := seenPID[registered.PID]; ok {
				continue
			}
		}
		if !filepath.IsAbs(registered.Root) {
			continue
		}
		root := canonicalRootPath(registered.Root)
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			continue
		}
		if registered.PID > 0 {
			seenPID[registered.PID] = struct{}{}
		}
		merged = append(merged, Instance{
			PID:        registered.PID,
			Root:       root,
			Executable: registered.Executable,
			Args:       append([]string{}, registered.Args...),
			StartedAt:  registered.StartedAt,
		})
	}
	return merged
}

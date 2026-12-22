//go:build !linux

package ui

// discoverRunningServers discovers live `aoci mcp` processes through the
// per-user MCP server registry maintained by `aoci mcp` on startup.
func discoverRunningServers() []Instance {
	return mergeDiscoveredServers(nil, "")
}

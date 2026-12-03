package hooks

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// HostBinaryBinding describes one configured host MCP entry and whether its
// configured command resolves to the currently running aoci executable.
// Inspection is strictly read-only and never executes any configured command.
type HostBinaryBinding struct {
	Host              string
	Agent             string
	ConfigRel         string
	ConfiguredCommand string
	MatchesCurrent    bool
}

// currentExecutablePath lets tests inject a deterministic executable path
// without altering production os.Executable behavior.
var currentExecutablePath = os.Executable

// InspectHostBinaryBindings reads supported project-level host MCP files
// (.mcp.json, .pi/mcp.json, .codex/config.toml, opencode.json) without
// executing any configured command, and compares each configured aoci binary
// path (after symlink and path normalization) with the current executable.
func InspectHostBinaryBindings(root string) ([]HostBinaryBinding, string) {
	currentBin, err := currentExecutablePath()
	if err != nil {
		return nil, ""
	}
	normCurrent, currentInfo := normalizeExecutableIdentity(currentBin)

	type probe struct {
		host      string
		agent     string
		configRel string
		extract   func(string) (string, bool)
	}
	probes := []probe{
		{host: "Claude/Qoder MCP", agent: "claude", configRel: ".mcp.json", extract: func(r string) (string, bool) {
			return extractMCPServersCommand(r, ".mcp.json")
		}},
		{host: "Pi MCP", agent: "pi", configRel: ".pi/mcp.json", extract: func(r string) (string, bool) {
			return extractMCPServersCommand(r, ".pi/mcp.json")
		}},
		{host: "Codex MCP", agent: "codex", configRel: ".codex/config.toml", extract: extractCodexMCPCommand},
		{host: "OpenCode MCP", agent: "opencode", configRel: "opencode.json", extract: extractOpenCodeMCPCommand},
	}

	var bindings []HostBinaryBinding
	for _, item := range probes {
		cmd, ok := item.extract(root)
		if !ok || strings.TrimSpace(cmd) == "" {
			continue
		}
		if !isAOCIBinaryCommand(cmd) {
			continue
		}
		matches := executableIdentitiesMatch(normCurrent, currentInfo, cmd)
		bindings = append(bindings, HostBinaryBinding{
			Host:              item.host,
			Agent:             item.agent,
			ConfigRel:         item.configRel,
			ConfiguredCommand: cmd,
			MatchesCurrent:    matches,
		})
	}
	return bindings, normCurrent
}

// isAOCIBinaryCommand restricts host-binary comparison to commands whose
// basename is aoci or aoci.exe (case-insensitive), avoiding false positives on
// documented wrappers such as wsl.exe or custom user wrapper scripts.
func isAOCIBinaryCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	base := strings.ToLower(path.Base(normalized))
	return base == "aoci" || base == "aoci.exe"
}

func normalizeExecutableIdentity(raw string) (string, os.FileInfo) {
	cleaned := filepath.Clean(filepath.FromSlash(strings.TrimSpace(raw)))
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		cleaned = resolved
	}
	info, _ := os.Stat(cleaned)
	return toSlash(cleaned), info
}

func executableIdentitiesMatch(normCurrent string, currentInfo os.FileInfo, configured string) bool {
	trimmed := strings.TrimSpace(configured)
	if trimmed == "" {
		return false
	}
	candidate := filepath.FromSlash(trimmed)
	if !filepath.IsAbs(candidate) {
		return false
	}
	normCandidate, candInfo := normalizeExecutableIdentity(candidate)
	if currentInfo != nil && candInfo != nil && os.SameFile(currentInfo, candInfo) {
		return true
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(normCurrent, normCandidate)
	}
	return normCurrent == normCandidate
}

func extractMCPServersCommand(root, relativePath string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relativePath)))
	if err != nil {
		return "", false
	}
	var doc struct {
		MCPServers map[string]struct {
			Command string `json:"command"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", false
	}
	server, ok := doc.MCPServers["aoci"]
	if !ok {
		return "", false
	}
	return strings.TrimSpace(server.Command), true
}

func extractCodexMCPCommand(root string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(root, ".codex", "config.toml"))
	if err != nil {
		return "", false
	}
	text := strings.TrimPrefix(string(data), codexUTF8BOM)
	inAOCITable := false
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inAOCITable = codexMCPTableHeader.MatchString(line)
			continue
		}
		if !inAOCITable {
			continue
		}
		if codexTopLevelKey(line) != "command" {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			continue
		}
		val := strings.TrimSpace(line[idx+1:])
		if parsed, ok := parseTOMLStringScalar(val); ok {
			return strings.TrimSpace(parsed), true
		}
	}
	return "", false
}

func parseTOMLStringScalar(raw string) (string, bool) {
	if len(raw) < 2 {
		return "", false
	}
	switch raw[0] {
	case '"':
		escaped := false
		for i := 1; i < len(raw); i++ {
			if escaped {
				escaped = false
				continue
			}
			if raw[i] == '\\' {
				escaped = true
				continue
			}
			if raw[i] == '"' {
				unquoted, err := strconv.Unquote(raw[:i+1])
				if err != nil {
					return "", false
				}
				return unquoted, true
			}
		}
		return "", false
	case '\'':
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", false
		}
		return raw[1 : 1+end], true
	default:
		return "", false
	}
}

func extractOpenCodeMCPCommand(root string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(root, "opencode.json"))
	if err != nil {
		return "", false
	}
	var doc struct {
		MCP map[string]struct {
			Command any `json:"command"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", false
	}
	server, ok := doc.MCP["aoci"]
	if !ok {
		return "", false
	}
	switch v := server.Command.(type) {
	case string:
		return strings.TrimSpace(v), true
	case []any:
		if len(v) > 0 {
			if first, ok := v[0].(string); ok {
				return strings.TrimSpace(first), true
			}
		}
	}
	return "", false
}

// AgentsBlockMatchesCurrentTemplate reports whether AGENTS.md contains an AOCI
// managed block and whether that block matches the current rendered template
// (normalizing CRLF to LF). Strictly read-only.
func AgentsBlockMatchesCurrentTemplate(root string) (present bool, matches bool, err error) {
	data, readErr := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return false, false, nil
		}
		return false, false, readErr
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	bi := strings.Index(text, agentsBegin)
	if bi < 0 {
		return false, false, nil
	}
	ei := strings.Index(text[bi:], agentsEnd)
	if ei < 0 {
		return true, false, nil
	}
	actualBlock := text[bi : bi+ei+len(agentsEnd)]

	tpl, loadErr := loadAgentsTemplate()
	if loadErr != nil {
		return true, false, loadErr
	}
	rendered, renderErr := RenderTemplate("AGENTS.md.tmpl", tpl, NewTplData(root))
	if renderErr != nil {
		return true, false, renderErr
	}
	expectedBlock := strings.TrimRight(strings.ReplaceAll(rendered, "\r\n", "\n"), "\n")
	return true, actualBlock == expectedBlock, nil
}

// LegacyRootAgentsBackups lists any legacy root-level AGENTS.md.backup.* files
// left by older releases (current releases write backups under .aoci/backups/).
func LegacyRootAgentsBackups(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var found []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "AGENTS.md.backup.") {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}

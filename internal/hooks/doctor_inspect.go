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
	IsRelative        bool
	NonRegularFile    bool
}

// readRegularUnderRoot verifies every component of relativePath under root via
// os.Lstat before reading so neither symlinked parent directories nor symlinked
// or non-regular leaf files (such as FIFOs) can be followed or block Doctor.
func readRegularUnderRoot(root, relativePath string) (data []byte, nonRegular bool, err error) {
	if link := FirstSymlinkUnder(root, relativePath); link != "" {
		return nil, true, nil
	}
	fullPath := filepath.Join(root, filepath.FromSlash(relativePath))
	info, statErr := os.Lstat(fullPath)
	if statErr != nil {
		return nil, false, statErr
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, true, nil
	}
	raw, readErr := os.ReadFile(fullPath)
	if readErr != nil {
		return nil, false, readErr
	}
	return raw, false, nil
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
		parse     func([]byte) (string, bool)
	}
	probes := []probe{
		{host: "Claude/Qoder MCP", agent: "claude", configRel: ".mcp.json", parse: parseMCPServersCommand},
		{host: "Pi MCP", agent: "pi", configRel: ".pi/mcp.json", parse: parseMCPServersCommand},
		{host: "Codex MCP", agent: "codex", configRel: ".codex/config.toml", parse: parseCodexMCPCommand},
		{host: "OpenCode MCP", agent: "opencode", configRel: "opencode.json", parse: parseOpenCodeMCPCommand},
		{host: "Antigravity MCP", agent: "antigravity", configRel: antigravityMCPConfigRel, parse: parseMCPServersCommand},
	}

	var bindings []HostBinaryBinding
	for _, item := range probes {
		data, nonRegular, readErr := readRegularUnderRoot(root, item.configRel)
		if readErr != nil {
			continue
		}
		if nonRegular {
			bindings = append(bindings, HostBinaryBinding{
				Host:           item.host,
				Agent:          item.agent,
				ConfigRel:      item.configRel,
				NonRegularFile: true,
			})
			continue
		}
		cmd, ok := item.parse(data)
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
			IsRelative:        !isAbsoluteCommandPath(cmd),
		})
	}
	return bindings, normCurrent
}

func isAbsoluteCommandPath(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	if filepath.IsAbs(filepath.FromSlash(trimmed)) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\\`) {
		return true
	}
	if len(trimmed) >= 3 && ((trimmed[0] >= 'A' && trimmed[0] <= 'Z') || (trimmed[0] >= 'a' && trimmed[0] <= 'z')) &&
		trimmed[1] == ':' && (trimmed[2] == '\\' || trimmed[2] == '/') {
		return true
	}
	return false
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

func parseMCPServersCommand(data []byte) (string, bool) {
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

func parseCodexMCPCommand(data []byte) (string, bool) {
	inAOCITable := false
	found := ""
	ok := false
	scanTOMLCodeLines(string(data), func(line string) bool {
		if line == "" || strings.HasPrefix(line, "#") {
			return true
		}
		if strings.HasPrefix(line, "[") {
			inAOCITable = codexMCPTableHeader.MatchString(line)
			return true
		}
		if !inAOCITable {
			return true
		}
		if codexTopLevelKey(line) != "command" {
			return true
		}
		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			return true
		}
		val := strings.TrimSpace(line[idx+1:])
		if parsed, parsedOK := parseTOMLStringScalar(val); parsedOK {
			found = strings.TrimSpace(parsed)
			ok = true
			return false
		}
		return true
	})
	return found, ok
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

func parseOpenCodeMCPCommand(data []byte) (string, bool) {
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

// AgentsBlockStatus describes the read-only state of the AOCI managed block
// inside root/AGENTS.md.
type AgentsBlockStatus int

const (
	AgentsBlockAbsent AgentsBlockStatus = iota
	AgentsBlockCurrent
	AgentsBlockDrifted
	AgentsBlockMissingEndMarker
)

// InspectAgentsBlock reports the read-only state of the AOCI managed block in
// root/AGENTS.md without modifying any file.
func InspectAgentsBlock(root string) (AgentsBlockStatus, error) {
	data, nonRegular, readErr := readRegularUnderRoot(root, "AGENTS.md")
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return AgentsBlockAbsent, nil
		}
		return AgentsBlockAbsent, readErr
	}
	if nonRegular {
		return AgentsBlockAbsent, nil
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	bi := strings.Index(text, agentsBegin)
	ei := strings.Index(text, agentsEnd)
	if bi < 0 && ei < 0 {
		return AgentsBlockAbsent, nil
	}
	// Keep the pairing check aligned with EnsureAgentsBlock: both markers must
	// be present with the end marker after the begin marker.
	if bi < 0 || ei < 0 || ei < bi {
		return AgentsBlockMissingEndMarker, nil
	}
	actualBlock := text[bi : ei+len(agentsEnd)]

	tpl, loadErr := loadAgentsTemplate()
	if loadErr != nil {
		return AgentsBlockDrifted, loadErr
	}
	rendered, renderErr := RenderTemplate("AGENTS.md.tmpl", tpl, NewTplData(root))
	if renderErr != nil {
		return AgentsBlockDrifted, renderErr
	}
	expectedBlock := strings.TrimRight(strings.ReplaceAll(rendered, "\r\n", "\n"), "\n")
	if actualBlock == expectedBlock {
		return AgentsBlockCurrent, nil
	}
	return AgentsBlockDrifted, nil
}

// AgentsBlockMatchesCurrentTemplate reports whether AGENTS.md contains an AOCI
// managed block and whether that block matches the current rendered template
// (normalizing CRLF to LF). Strictly read-only.
func AgentsBlockMatchesCurrentTemplate(root string) (present bool, matches bool, err error) {
	status, inspectErr := InspectAgentsBlock(root)
	switch status {
	case AgentsBlockAbsent:
		return false, false, inspectErr
	case AgentsBlockCurrent:
		return true, true, inspectErr
	default:
		return true, false, inspectErr
	}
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

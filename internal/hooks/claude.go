// Claude Code adapter: the project-level MCP configuration (.mcp.json) and the PreToolUse hook (.claude/settings.json)
// Index entry: claude.go[Hook.Hook.8.S]
//
// Discipline:
//   - JSON merge writes, never overwriting the user's existing servers/hooks; BackupThenWrite backs up before writing;
//   - a single source of truth for the idempotence criterion: the MCP side's early return reuses the criterion-side IsClaudeMCPInstalled (status.go),
//     and the hook side's writer and criterion share claudeSettingsHasAociHook (this file); the writer and the
//     criterion never each hold a copy of the logic (the lesson of the status.go criterion mismatch incident);
//   - the hook hangs on the PreToolUse of Edit|Write|MultiEdit, and the shell script holds zero logic and only execs aoci;
//   - uninstall (phase two) = remove the aoci key / the aoci hook item, leaving the rest of the user's configuration alone.
package hooks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/aoci-spec/aoci-code/textassets"
)

// claudeSettingsHasAociHook reports whether a parsed .claude/settings.json holds aoci's
// PreToolUse hook (an exact walk: some item of hooks.PreToolUse has a hooks[].command holding
// "claude-pretool.sh"). The writer InstallClaudeHook's idempotence check and the criterion
// IsClaudeHookInstalled (status.go) share this function: a single source of truth, so a change on either side
// follows on the other automatically; the exact walk also removes the known weakness of the old "contains the aoci substring"
// shortcut (aoci appearing in an unrelated form was misreported as installed).
func claudeSettingsHasAociHook(settings map[string]any) bool {
	hooksObj, _ := settings["hooks"].(map[string]any)
	if hooksObj == nil {
		return false
	}
	pre, _ := hooksObj["PreToolUse"].([]any)
	for _, item := range pre {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		hs, ok := m["hooks"].([]any)
		if !ok {
			continue
		}
		for _, h := range hs {
			hm, ok := h.(map[string]any)
			if !ok {
				continue
			}
			if cmdStr, ok := hm["command"].(string); ok && strings.Contains(cmdStr, "claude-pretool.sh") {
				return true
			}
		}
	}
	return false
}

// InstallClaudeMCP merge-writes mcpServers.aoci into the project-level .mcp.json
func InstallClaudeMCP(root string) (string, error) {
	return installMCPServersFile(root, ".mcp.json", "hook.claude_mcp_current", "hook.claude_mcp_invalid", "hook.claude_mcp_written")
}

// InstallPiMCP merge-writes mcpServers.aoci into the project-level
// .pi/mcp.json, the file Pi reads for project servers once the project is
// trusted. The schema is the mcpServers shape .mcp.json uses.
func InstallPiMCP(root string) (string, error) {
	return installMCPServersFile(root, ".pi/mcp.json", "hook.pi_mcp_current", "hook.pi_mcp_invalid", "hook.pi_mcp_written")
}

// installMCPServersFile is the one writer of an mcpServers-shaped host file.
func installMCPServersFile(root, relativePath, currentKey, invalidKey, writtenKey string) (string, error) {
	path := filepath.Join(root, filepath.FromSlash(relativePath))
	data := NewTplData(root)
	// The file and every directory between it and the root must be real
	// entries of this repository: a symlinked .pi or .mcp.json would have the
	// merge read, back up, and rewrite a configuration outside it.
	if link := FirstSymlinkUnder(root, relativePath); link != "" {
		return "", errors.New(hookMessage("hook.mcp_path_symlink", link))
	}

	// Idempotent early return through the criterion the status readers use.
	// On corrupt JSON the criterion answers false and the parse below gives
	// the actionable error.
	if mcpServersFileHasAOCI(root, relativePath) {
		return hookMessage(currentKey), nil
	}

	// Read the existing configuration (missing = an empty object).
	cfg := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if jerr := json.Unmarshal(raw, &cfg); jerr != nil {
			return "", errors.New(hookMessage(invalidKey, jerr))
		}
		if cfg == nil {
			return "", errors.New(hookMessage(invalidKey, "root JSON value must be an object"))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var servers map[string]any
	if existingServers, exists := cfg["mcpServers"]; exists && existingServers != nil {
		var ok bool
		servers, ok = existingServers.(map[string]any)
		if !ok {
			return "", errors.New(hookMessage(invalidKey, "mcpServers must be a JSON object"))
		}
	}
	if servers == nil {
		servers = map[string]any{}
	}
	servers["aoci"] = map[string]any{
		"command": data.BinPath,
		"args":    []string{"--repo", data.RepoRoot, "mcp"},
	}
	cfg["mcpServers"] = servers

	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", err
	}
	if err := BackupThenWrite(path, append(out, '\n')); err != nil {
		return "", err
	}
	return hookMessage(writtenKey), nil
}

// InstallClaudeHook writes the hook script (.aoci/hooks/claude-pretool.sh) and
// merge-registers it into hooks.PreToolUse of the project-level .claude/settings.json
func InstallClaudeHook(root string) (string, error) {
	for _, rel := range []string{".aoci/hooks/claude-pretool.sh", ".claude/settings.json"} {
		if link := FirstSymlinkUnder(root, rel); link != "" {
			return "", MCPPathSymlinkError(link)
		}
	}
	data := NewTplData(root)

	// 1) Validate existing .claude/settings.json before landing any file so
	// corrupt or non-object JSON fails closed with zero writes.
	settingsPath := filepath.Join(root, ".claude", "settings.json")
	settings := map[string]any{}
	if raw, rerr := os.ReadFile(settingsPath); rerr == nil {
		if jerr := json.Unmarshal(raw, &settings); jerr != nil {
			return "", errors.New(hookMessage("hook.claude_settings_invalid", jerr))
		}
		if settings == nil {
			return "", errors.New(hookMessage("hook.claude_settings_invalid", "root JSON value must be an object"))
		}
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return "", rerr
	}
	if existingHooks, exists := settings["hooks"]; exists && existingHooks != nil {
		hooksMap, ok := existingHooks.(map[string]any)
		if !ok {
			return "", errors.New(hookMessage("hook.claude_settings_invalid", "hooks must be a JSON object"))
		}
		if existingPre, preExists := hooksMap["PreToolUse"]; preExists && existingPre != nil {
			if _, ok := existingPre.([]any); !ok {
				return "", errors.New(hookMessage("hook.claude_settings_invalid", "hooks.PreToolUse must be a JSON array"))
			}
		}
	}

	// 2) Land the hook script (the rendered output passes safety before writing, then gets the execute bit)
	script, err := renderLocaleTemplate(
		"claude-pretool.sh.tmpl",
		textassets.TemplateClaudePretool,
		data,
	)
	if err != nil {
		return "", err
	}
	scriptPath := filepath.Join(root, ".aoci", "hooks", "claude-pretool.sh")
	scriptBytes := []byte(script)
	needScriptWrite := true
	if existing, rerr := os.ReadFile(scriptPath); rerr == nil && string(existing) == script {
		if info, serr := os.Lstat(scriptPath); serr == nil && (info.Mode().Perm()&0o111 != 0 || runtime.GOOS == "windows") {
			needScriptWrite = false
		}
	}
	if needScriptWrite {
		if err := BackupThenWriteMode(scriptPath, scriptBytes, 0o755); err != nil {
			return "", err
		}
	}

	// 3) Merge-register .claude/settings.json

	// Claude Code runs the command through a shell, so a script path holding
	// a space or a shell character is one quoted word; a plain path stays as
	// it always was (audit G5-10).
	command := claudeHookCommand(scriptPath)
	// Idempotence: the criterion shares one implementation with IsClaudeHookInstalled (single source of truth).
	// An entry installed unquoted on such a path is rewritten in place.
	if claudeSettingsHasAociHook(settings) {
		if command == scriptPath || !replaceClaudeHookCommand(settings, scriptPath, command) {
			return hookMessage("hook.claude_hook_current"), nil
		}
		out, err := json.MarshalIndent(settings, "", "  ")
		if err != nil {
			return "", err
		}
		if err := BackupThenWrite(settingsPath, append(out, '\n')); err != nil {
			return "", err
		}
		return hookMessage("hook.claude_hook_installed", scriptPath), nil
	}

	hooksObj, _ := settings["hooks"].(map[string]any)
	if hooksObj == nil {
		hooksObj = map[string]any{}
	}
	pre, _ := hooksObj["PreToolUse"].([]any)
	pre = append(pre, map[string]any{
		"matcher": "Edit|Write|MultiEdit",
		"hooks": []any{
			map[string]any{"type": "command", "command": command},
		},
	})
	hooksObj["PreToolUse"] = pre
	settings["hooks"] = hooksObj

	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return "", err
	}
	if err := BackupThenWrite(settingsPath, append(out, '\n')); err != nil {
		return "", err
	}
	return hookMessage("hook.claude_hook_installed", scriptPath), nil
}

// claudeHookCommand is the hook command for scriptPath: the path itself when
// the shell reads it as one word, else the path in single quotes.
func claudeHookCommand(scriptPath string) string {
	if strings.ContainsAny(scriptPath, " \t\n'\"$`\\;&|<>()*?[]{}!#~") {
		return quotePOSIXShellArgument(scriptPath)
	}
	return scriptPath
}

// replaceClaudeHookCommand rewrites an AOCI hook entry whose command is the
// bare script path to the quoted command and reports whether it did.
func replaceClaudeHookCommand(settings map[string]any, scriptPath, command string) bool {
	hooksObj, _ := settings["hooks"].(map[string]any)
	pre, _ := hooksObj["PreToolUse"].([]any)
	replaced := false
	for _, item := range pre {
		entry, _ := item.(map[string]any)
		hookList, _ := entry["hooks"].([]any)
		for _, h := range hookList {
			if hook, ok := h.(map[string]any); ok && hook["command"] == scriptPath {
				hook["command"] = command
				replaced = true
			}
		}
	}
	return replaced
}

// FirstSymlinkUnder reports the first unsafe component of relativePath, walking
// down from root: any symbolic link (or Windows junction), any non-directory
// parent component, or any non-regular final target (such as a FIFO, device, or
// directory). Returns "" when every existing component is safe.
func FirstSymlinkUnder(root, relativePath string) string {
	parts := strings.Split(filepath.ToSlash(relativePath), "/")
	current := root
	for i, part := range parts {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return ""
		}
		isLeaf := i == len(parts)-1
		unsafe := info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0
		if !unsafe {
			if isLeaf {
				unsafe = !info.Mode().IsRegular()
			} else {
				unsafe = !info.IsDir()
			}
		}
		if unsafe {
			rel, _ := filepath.Rel(root, current)
			return filepath.ToSlash(rel)
		}
	}
	return ""
}

// WriteTargets lists every file Install writes for agent, so a caller can
// refuse a target reached through a link before anything is read or written
// (audit G5-02: only the mcpServers files were checked).
func WriteTargets(agent string, withHooks bool) []string {
	switch agent {
	case "claude":
		if withHooks {
			return []string{".mcp.json", ".aoci/hooks/claude-pretool.sh", ".claude/settings.json"}
		}
		return []string{".mcp.json"}
	case "codex":
		return []string{".codex/config.toml"}
	case "qoder":
		return []string{".mcp.json"}
	case "pi":
		return []string{".pi/mcp.json"}
	case "antigravity":
		return []string{antigravityPluginManifestRel, antigravityMCPConfigRel}
	case "opencode":
		return []string{"opencode.json"}
	}
	return nil
}

// FirstLinkedTarget is the first WriteTargets path that runs through a
// symbolic link, or "".
func FirstLinkedTarget(root, agent string, withHooks bool) string {
	for _, target := range WriteTargets(agent, withHooks) {
		if link := FirstSymlinkUnder(root, target); link != "" {
			return link
		}
	}
	return ""
}

// MCPServersFile names the mcpServers-shaped file Install writes for agent,
// or "" for an agent whose configuration has another shape.
func MCPServersFile(agent string) string {
	switch agent {
	case "claude", "qoder":
		return ".mcp.json"
	case "pi":
		return ".pi/mcp.json"
	case "antigravity":
		return antigravityMCPConfigRel
	}
	return ""
}

// MCPPathSymlinkError is the refusal installMCPServersFile gives, for a
// caller that must refuse before it reads the file at all.
func MCPPathSymlinkError(link string) error {
	return errors.New(hookMessage("hook.mcp_path_symlink", link))
}

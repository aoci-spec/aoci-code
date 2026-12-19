// Antigravity workspace plugin MCP integration (.agents/plugins/aoci/).
//
// Discipline:
//   - Antigravity discovers workspace MCP servers from .agents/plugins/<plugin>/{plugin.json,mcp_config.json}
//     when opening a conversation in the repository directory;
//   - keeping plugin name "aoci" and server key "aoci" ensures every qualified tool name
//     (mcp_<plugin>_<server>_<tool>, longest 26 chars) stays well within Antigravity's 64-char limit;
//   - every target component is checked for symbolic links before reading or writing;
//   - an existing valid plugin.json is preserved untouched; mcp_config.json merges mcpServers.aoci
//     idempotently with backup through the shared mcpServers writer.
package hooks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	antigravityPluginManifestRel = ".agents/plugins/aoci/plugin.json"
	antigravityMCPConfigRel      = ".agents/plugins/aoci/mcp_config.json"
)

type antigravityPluginManifest struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
}

func antigravityPluginManifestValid(root string) bool {
	data, nonRegular, err := readRegularNoSymlink(filepath.Join(root, filepath.FromSlash(antigravityPluginManifestRel)))
	if err != nil || nonRegular {
		return false
	}
	var manifest map[string]any
	if err := json.Unmarshal(data, &manifest); err != nil {
		return false
	}
	name, _ := manifest["name"].(string)
	return strings.TrimSpace(name) != ""
}

// InstallAntigravityMCP creates or preserves .agents/plugins/aoci/plugin.json
// and merge-writes mcpServers.aoci into .agents/plugins/aoci/mcp_config.json.
func InstallAntigravityMCP(root string) (string, error) {
	for _, rel := range []string{antigravityPluginManifestRel, antigravityMCPConfigRel} {
		if link := FirstSymlinkUnder(root, rel); link != "" {
			return "", MCPPathSymlinkError(link)
		}
	}

	// Validate existing mcp_config.json before creating plugin.json so corrupt
	// JSON fails closed with zero writes.
	mcpConfigPath := filepath.Join(root, filepath.FromSlash(antigravityMCPConfigRel))
	if raw, err := os.ReadFile(mcpConfigPath); err == nil {
		var existing map[string]any
		if jerr := json.Unmarshal(raw, &existing); jerr != nil {
			return "", errors.New(hookMessage("hook.antigravity_mcp_invalid", jerr))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	manifestPath := filepath.Join(root, filepath.FromSlash(antigravityPluginManifestRel))
	if raw, err := os.ReadFile(manifestPath); err == nil {
		var existing map[string]any
		if jerr := json.Unmarshal(raw, &existing); jerr != nil {
			return "", errors.New(hookMessage("hook.antigravity_plugin_invalid", jerr))
		}
		if name, _ := existing["name"].(string); strings.TrimSpace(name) == "" {
			return "", errors.New(hookMessage("hook.antigravity_plugin_invalid", "missing required \"name\" field"))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else {
		manifest := antigravityPluginManifest{
			Name:        "aoci",
			DisplayName: "AOCI",
			Description: "Repository cognition MCP server managed by AOCI.",
		}
		encoded, merr := json.MarshalIndent(manifest, "", "  ")
		if merr != nil {
			return "", merr
		}
		if werr := BackupThenWrite(manifestPath, append(encoded, '\n')); werr != nil {
			return "", werr
		}
	}

	msg, err := installMCPServersFile(
		root,
		antigravityMCPConfigRel,
		"hook.antigravity_mcp_current",
		"hook.antigravity_mcp_invalid",
		"hook.antigravity_mcp_written",
	)
	if err != nil {
		return "", err
	}
	return msg + "\n" + hookMessage("hook.antigravity_reload_note"), nil
}

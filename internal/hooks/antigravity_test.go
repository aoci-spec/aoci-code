package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestAntigravityDetectProjectAndHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	root := t.TempDir()
	if containsString(Detect(root), "antigravity") {
		t.Fatalf("bare repository must not report antigravity: %v", Detect(root))
	}

	if err := os.MkdirAll(filepath.Join(root, ".agents", "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !containsString(Detect(root), "antigravity") {
		t.Fatalf("project .agents/plugins must report antigravity: %v", Detect(root))
	}

	root2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !containsString(Detect(root2), "antigravity") {
		t.Fatalf("user-level ~/.gemini/antigravity must report antigravity: %v", Detect(root2))
	}
}

func TestAntigravityInstallIdempotentMergeAndToolNameLimit(t *testing.T) {
	root := t.TempDir()

	msg, err := Install(root, "antigravity", true)
	if err != nil {
		t.Fatalf("Install(antigravity): %v", err)
	}
	if strings.Contains(msg, "[text asset") {
		t.Fatalf("missing text asset in output: %q", msg)
	}
	if !IsAntigravityMCPInstalled(root) {
		t.Fatal("IsAntigravityMCPInstalled must report true after install")
	}

	// Must not touch .mcp.json or Claude hook files.
	for _, unexpected := range []string{".mcp.json", ".claude/settings.json", ".aoci/hooks/claude-pretool.sh"} {
		if _, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(unexpected))); !os.IsNotExist(statErr) {
			t.Fatalf("antigravity install must not write %s", unexpected)
		}
	}

	// Verify plugin.json and 64-char qualified MCP tool-name limit.
	manifestRaw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(antigravityPluginManifestRel)))
	if err != nil {
		t.Fatalf("read plugin.json: %v", err)
	}
	var manifest antigravityPluginManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatalf("unmarshal plugin.json: %v", err)
	}
	if manifest.Name != "aoci" {
		t.Fatalf("plugin.json name=%q want %q", manifest.Name, "aoci")
	}
	for _, tool := range machinecontract.MCPToolNames() {
		qualified := "mcp_" + manifest.Name + "_aoci_" + tool
		if len(qualified) > 64 {
			t.Fatalf("qualified Antigravity tool name %q exceeds 64 chars (%d)", qualified, len(qualified))
		}
	}

	// Verify mcp_config.json structure and --repo binding.
	mcpRaw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(antigravityMCPConfigRel)))
	if err != nil {
		t.Fatalf("read mcp_config.json: %v", err)
	}
	var doc struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(mcpRaw, &doc); err != nil {
		t.Fatalf("unmarshal mcp_config.json: %v", err)
	}
	srv, ok := doc.MCPServers["aoci"]
	if !ok {
		t.Fatalf("mcp_config.json missing mcpServers.aoci: %s", string(mcpRaw))
	}
	if srv.Command == "" || len(srv.Args) != 3 || srv.Args[0] != "--repo" || srv.Args[2] != "mcp" {
		t.Fatalf("unexpected mcpServers.aoci config: %+v", srv)
	}

	// Idempotent second call leaves files unchanged.
	again, err := Install(root, "antigravity", false)
	if err != nil {
		t.Fatalf("second Install(antigravity): %v", err)
	}
	if !strings.Contains(again, hookMessage("hook.antigravity_mcp_current")) {
		t.Fatalf("expected current message on second install, got %q", again)
	}
}

func TestAntigravityPreservesExistingServersAndValidPlugin(t *testing.T) {
	root := t.TempDir()
	pluginDir := filepath.Join(root, ".agents", "plugins", "aoci")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customPlugin := "{\n  \"name\": \"custom-aoci\",\n  \"displayName\": \"Custom\"\n}\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(customPlugin), 0o644); err != nil {
		t.Fatal(err)
	}
	existingMCP := `{"mcpServers":{"other":{"command":"/bin/true","args":[]}}}`
	if err := os.WriteFile(filepath.Join(pluginDir, "mcp_config.json"), []byte(existingMCP), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Install(root, "antigravity", false); err != nil {
		t.Fatalf("Install(antigravity): %v", err)
	}

	gotPlugin, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPlugin) != customPlugin {
		t.Fatalf("existing valid plugin.json was altered:\ngot:\n%s\nwant:\n%s", string(gotPlugin), customPlugin)
	}

	gotMCP, err := os.ReadFile(filepath.Join(pluginDir, "mcp_config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		MCPServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(gotMCP, &parsed); err != nil {
		t.Fatal(err)
	}
	if _, ok := parsed.MCPServers["other"]; !ok {
		t.Fatalf("existing server entry 'other' was dropped: %s", string(gotMCP))
	}
	if _, ok := parsed.MCPServers["aoci"]; !ok {
		t.Fatalf("aoci server entry missing after merge: %s", string(gotMCP))
	}
}

func TestAntigravityRejectsCorruptJSONZeroWrite(t *testing.T) {
	t.Run("corrupt mcp_config leaves plugin.json absent", func(t *testing.T) {
		root := t.TempDir()
		pluginDir := filepath.Join(root, ".agents", "plugins", "aoci")
		if err := os.MkdirAll(pluginDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pluginDir, "mcp_config.json"), []byte("{bad"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Install(root, "antigravity", false); err == nil {
			t.Fatal("expected error for corrupt mcp_config.json")
		}
		if _, statErr := os.Stat(filepath.Join(pluginDir, "plugin.json")); !os.IsNotExist(statErr) {
			t.Fatal("plugin.json must not be created when mcp_config.json is corrupt")
		}
	})

	t.Run("corrupt plugin.json refuses before writing mcp_config", func(t *testing.T) {
		root := t.TempDir()
		pluginDir := filepath.Join(root, ".agents", "plugins", "aoci")
		if err := os.MkdirAll(pluginDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte("{bad"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Install(root, "antigravity", false); err == nil {
			t.Fatal("expected error for corrupt plugin.json")
		}
		if _, statErr := os.Stat(filepath.Join(pluginDir, "mcp_config.json")); !os.IsNotExist(statErr) {
			t.Fatal("mcp_config.json must not be created when plugin.json is corrupt")
		}
	})
}

func TestAntigravityRefusesSymlinkAndDoctorInspectsBinding(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, ".agents")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := Install(root, "antigravity", false); err == nil {
		t.Fatal("expected symlink refusal for .agents")
	}
	if IsAntigravityMCPInstalled(root) {
		t.Fatal("symlinked .agents must never report installed")
	}

	// Doctor binary-binding inspection covers .agents/plugins/aoci/mcp_config.json.
	binDir := t.TempDir()
	fakeBin := filepath.Join(binDir, "aoci")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExec := currentExecutablePath
	currentExecutablePath = func() (string, error) { return fakeBin, nil }
	t.Cleanup(func() { currentExecutablePath = prevExec })

	realRoot := t.TempDir()
	pluginDir := filepath.Join(realRoot, ".agents", "plugins", "aoci")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgJSON := `{"mcpServers":{"aoci":{"command":"` + toSlash(fakeBin) + `","args":["--repo","` + toSlash(realRoot) + `","mcp"]}}}`
	if err := os.WriteFile(filepath.Join(pluginDir, "mcp_config.json"), []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	bindings, _ := InspectHostBinaryBindings(realRoot)
	found := false
	for _, b := range bindings {
		if b.ConfigRel == antigravityMCPConfigRel {
			found = true
			if b.Agent != "antigravity" || !b.MatchesCurrent {
				t.Fatalf("unexpected antigravity binding: %+v", b)
			}
		}
	}
	if !found {
		t.Fatalf("InspectHostBinaryBindings did not report %s: %+v", antigravityMCPConfigRel, bindings)
	}
}

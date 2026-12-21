package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/testkit"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestInitAgentAntigravityDefaultsIgnoreAndDoctor(t *testing.T) {
	for _, withGit := range []bool{true, false} {
		name := "no-git"
		if withGit {
			name = "git"
		}
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "repo")
			testkit.WriteFile(t, root, "main.go", "package main\nfunc main() {}\n")
			if withGit {
				testkit.InitGit(t, root)
			}

			args := []string{"init", "--agent", "antigravity", "--hooks", "--locale", "en-US"}
			if !withGit {
				args = append(args, "--here")
			}
			captured, stdout, stderr, code := runCLIPrinted(t, root, args...)
			if code != ExitOK {
				t.Fatalf("init --agent antigravity failed: code=%d stdout=%s stderr=%s captured=%s", code, stdout, stderr, captured)
			}
			out := captured + stdout

			// Plugin files must exist.
			for _, rel := range []string{".agents/plugins/aoci/plugin.json", ".agents/plugins/aoci/mcp_config.json"} {
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
					t.Fatalf("expected %s to be written: %v", rel, err)
				}
			}
			// --hooks must be reported as ignored.
			ignoredMsg, msgErr := textassets.Message("en-US", "init.hooks_agent_ignored")
			if msgErr != nil {
				t.Fatalf("textassets.Message: %v", msgErr)
			}
			if !strings.Contains(out, ignoredMsg) {
				t.Fatalf("expected --hooks ignored note %q in output:\n%s", ignoredMsg, out)
			}

			// Transport defaults: chunk_tokens=12000, maintain_transport_budget_bytes stays default.
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatalf("LoadBase: %v", err)
			}
			if cfg.OverviewDelivery.ChunkTokens != machinecontract.OverviewChunkTokensAntigravity {
				t.Fatalf("chunk_tokens=%d want %d", cfg.OverviewDelivery.ChunkTokens, machinecontract.OverviewChunkTokensAntigravity)
			}
			if cfg.MaintainTransportBudgetBytes != 0 {
				t.Fatalf("maintain_transport_budget_bytes=%d want 0 (default)", cfg.MaintainTransportBudgetBytes)
			}

			// Establish Baseline and verify both plugin files stay out of Managed Scope index role.
			mustCLI(t, root, "scan")
			for _, rel := range []string{".agents/plugins/aoci/plugin.json", ".agents/plugins/aoci/mcp_config.json"} {
				explain := mustCLI(t, root, "scope", "explain", rel)
				if !strings.Contains(explain, "=> exclude") {
					t.Fatalf("git=%t: %s must stay excluded from index scope: %s", withGit, rel, explain)
				}
			}

			// Doctor passes cleanly and reports Antigravity MCP installed.
			docOut := mustCLI(t, root, "doctor")
			if !strings.Contains(docOut, "Antigravity MCP (.agents/plugins/aoci/mcp_config.json): configured") {
				t.Fatalf("doctor output missing Antigravity MCP configured row:\n%s", docOut)
			}
		})
	}
}

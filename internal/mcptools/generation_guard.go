package mcptools

import (
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/buildinfo"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// checkMCPGenerationGuard is the single shared MCP checkpoint for
// min_aoci_version. It reads .aoci/config.json strictly read-only without
// touching locks, Ledger, or repository files.
func checkMCPGenerationGuard(root, mcpServiceVersion string) (config.GenerationCheck, bool) {
	ver := strings.TrimSpace(mcpServiceVersion)
	if ver == "" {
		ver = buildinfo.Version
	}
	check, err := config.CheckGenerationGuardReadOnly(root, ver)
	if err != nil {
		return config.GenerationCheck{}, false
	}
	return check, check.Blocked()
}

func formatMCPGenerationGuardMessage(check config.GenerationCheck) string {
	req := afs.EscapeControlChars(check.Required)
	cur := afs.EscapeControlChars(check.Current)
	if check.Status == config.GenerationStatusInvalidRequirement {
		return mcpMessage("generation.guard.invalid", req, cur)
	}
	return mcpMessage("generation.guard.blocked", req, cur)
}

func formatMCPGenerationGuardHint(check config.GenerationCheck) string {
	req := afs.EscapeControlChars(check.Required)
	if check.Status == config.GenerationStatusInvalidRequirement {
		return mcpMessage("generation.guard.invalid_hint")
	}
	return mcpMessage("generation.guard.hint", req)
}

// generationGuardFail mirrors legacyReadOnlyFail for MCP write tools
// (aoci_update_entry, aoci_remove_entry, aoci_report) when blocked by
// min_aoci_version.
func generationGuardFail(check config.GenerationCheck) *Fail {
	return &Fail{
		Code: machinecontract.StatusRepositoryGenerationUnsupported,
		Msg:  formatMCPGenerationGuardMessage(check),
		Hint: formatMCPGenerationGuardHint(check),
	}
}

// handleGenerationGuardMaintain mirrors handleLegacyReadOnlyMaintain for
// aoci_maintain when blocked by min_aoci_version, performing zero writes
// (not even to the Ledger).
func handleGenerationGuardMaintain(root, mcpServiceVersion string, check config.GenerationCheck) *mcp.CallToolResult {
	start := time.Now()
	indexText := ""
	if repository, fail := loadRepoCtx(root); fail == nil {
		indexText = repository.text
	}
	msg := formatMCPGenerationGuardMessage(check)
	return textResult(renderAutoResult(autoResult{
		Version: 1,
		Status:  autoStatusStopped,
		Aligned: false,
		Receipt: newCognitionReceipt(root, mcpServiceVersion, indexText, cognitionScopeRepositoryFull),
		Metrics: autoMetrics{DeterministicMs: elapsedMilliseconds(start), AOCIToolCalls: 1},
		Findings: machineFindings{genericMachineFinding(
			machinecontract.StatusRepositoryGenerationUnsupported,
			machinecontract.StatusRepositoryGenerationUnsupported+": "+msg)},
		NextAction: machinecontract.MaintainActionUpgradeAOCIBinary,
	}))
}

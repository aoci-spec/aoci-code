package cli

import (
	"strings"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/buildinfo"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/spf13/cobra"
)

// cliReadOnlyCommands enumerates every leaf command path that only reads or
// serves read-only views and therefore remains allowed when a repository's
// min_aoci_version exceeds the running binary version.
var cliReadOnlyCommands = map[string]bool{
	"aoci":                                      true,
	"aoci help":                                 true,
	"aoci completion bash":                      true,
	"aoci completion zsh":                       true,
	"aoci completion fish":                      true,
	"aoci completion powershell":                true,
	"aoci capabilities":                         true,
	"aoci doctor":                               true,
	"aoci status":                               true,
	"aoci verify":                               true,
	"aoci check":                                true,
	"aoci ui":                                   true,
	"aoci mcp":                                  true,
	"aoci hook pretool":                         true,
	"aoci hook codex-compact":                   true,
	"aoci config list":                          true,
	"aoci config get":                           true,
	"aoci source manifest":                      true,
	"aoci index header show":                    true,
	"aoci index inventory":                      true,
	"aoci index score":                          true,
	"aoci index agent guide":                    true,
	"aoci scope show":                           true,
	"aoci scope explain":                        true,
	"aoci scope status":                         true,
	"aoci scope plan":                           true,
	"aoci scope preview":                        true,
	"aoci scope budget show":                    true,
	"aoci scope rule list":                      true,
	"aoci scope safety list":                    true,
	"aoci database source list":                 true,
	"aoci database source inspect":              true,
	"aoci database source access":               true,
	"aoci database inventory":                   true,
	"aoci database evidence bundle":             true,
	"aoci database cognition status":            true,
	"aoci cognition plan bootstrap":             true,
	"aoci cognition plan migration":             true,
	"aoci cognition plan validate":              true,
	"aoci cognition onboard status":             true,
	"aoci cognition bootstrap status":           true,
	"aoci cognition migration snapshot":         true,
	"aoci cognition migration status":           true,
	"aoci cognition migration reversal status":  true,
	"aoci cognition migration mapping template": true,
	"aoci cognition migration mapping validate": true,
	"aoci cognition system relations":           true,
	"aoci cognition system lineage":             true,
	"aoci cognition system impact":              true,
	"aoci cognition system snapshot":            true,
	"aoci cognition system evolution":           true,
}

// cliMutatingCommands enumerates every leaf command path that mutates the
// repository or advances/recovers a transaction. Recovery commands (resume,
// rollback, abort) are intentionally included: an older binary must never
// resume or roll back an unfinished transaction from a newer generation.
var cliMutatingCommands = map[string]bool{
	"aoci init":                                  true,
	"aoci scan":                                  true,
	"aoci config set":                            true,
	"aoci update-entry":                          true,
	"aoci remove-entry":                          true,
	"aoci index relocate":                        true,
	"aoci scope approval-mode":                   true,
	"aoci scope observe-policy":                  true,
	"aoci scope budget set":                      true,
	"aoci scope rule add":                        true,
	"aoci scope rule update":                     true,
	"aoci scope rule remove":                     true,
	"aoci scope rule reset":                      true,
	"aoci scope safety opt-in":                   true,
	"aoci scope safety remove":                   true,
	"aoci scope safety approve":                  true,
	"aoci scope approve":                         true,
	"aoci scope authorize":                       true,
	"aoci scope apply":                           true,
	"aoci scope activate":                        true,
	"aoci scope acknowledge":                     true,
	"aoci scope resume":                          true,
	"aoci scope rollback":                        true,
	"aoci database source add":                   true,
	"aoci database snapshot":                     true,
	"aoci database verify":                       true,
	"aoci database baseline accept":              true,
	"aoci database cognition bootstrap":          true,
	"aoci database cognition bootstrap resume":   true,
	"aoci database cognition bootstrap rollback": true,
	"aoci cognition onboard start":               true,
	"aoci cognition onboard next":                true,
	"aoci cognition onboard resume":              true,
	"aoci cognition onboard preview":             true,
	"aoci cognition onboard prepare":             true,
	"aoci cognition onboard apply":               true,
	"aoci cognition onboard abort":               true,
	"aoci cognition bootstrap prepare":           true,
	"aoci cognition bootstrap approve":           true,
	"aoci cognition bootstrap apply":             true,
	"aoci cognition bootstrap resume":            true,
	"aoci cognition bootstrap rollback":          true,
	"aoci cognition migration prepare":           true,
	"aoci cognition migration approve":           true,
	"aoci cognition migration apply":             true,
	"aoci cognition migration resume":            true,
	"aoci cognition migration rollback":          true,
	"aoci cognition migration reversal prepare":  true,
	"aoci cognition migration reversal approve":  true,
	"aoci cognition migration reversal apply":    true,
	"aoci cognition migration reversal resume":   true,
}

func commandMutatesRepository(commandPath string) bool {
	if cliMutatingCommands[commandPath] {
		return true
	}
	if cliReadOnlyCommands[commandPath] {
		return false
	}
	// Fail closed for any unclassified command path so a new write surface
	// cannot bypass the generation guard silently.
	return true
}

var readOnlyGenerationRestore func()

func clearReadOnlyGenerationGuard() {
	if readOnlyGenerationRestore != nil {
		restore := readOnlyGenerationRestore
		readOnlyGenerationRestore = nil
		restore()
	}
}

// enforceGenerationGuard is the single shared CLI checkpoint for
// min_aoci_version. It runs in root PersistentPreRunE before any subcommand
// RunE or recovery gate, reads .aoci/config.json strictly read-only, and stops
// mutating/recovery commands with zero filesystem writes when blocked.
// For allowed read-only commands (except long-lived `aoci mcp`), it suppresses
// Ledger and fingerprint-cache writes whenever min_aoci_version is unmet.
func enforceGenerationGuard(command *cobra.Command, _ []string) error {
	if command == nil {
		return nil
	}
	cmdPath := command.CommandPath()
	mutates := commandMutatesRepository(cmdPath)
	if !mutates && cmdPath == "aoci mcp" {
		return nil
	}
	root := strings.TrimSpace(flagRepo)
	if root == "" {
		resolved, err := resolveRepoRoot()
		if err != nil {
			if !mutates {
				return nil
			}
			// Fresh init in an uninitialized directory: check cwd directly.
			root = "."
		} else {
			root = resolved
		}
	}
	check, err := config.CheckGenerationGuardReadOnly(root, buildinfo.Version)
	if err != nil {
		// Malformed or unreadable config.json remains handled by the
		// subcommand's own config loader so existing diagnostics stay intact.
		return nil
	}
	if check.Blocked() {
		if mutates {
			return generationGuardExitError(check)
		}
		clearReadOnlyGenerationGuard()
		restoreCache := baseline.DisableFingerprintCacheWrites()
		restoreLedger := ledger.DisableWrites()
		readOnlyGenerationRestore = func() {
			restoreLedger()
			restoreCache()
		}
	}
	return nil
}

// generationNotice is surfaced on read-only CLI views (status, verify) when
// min_aoci_version blocks writes on the running binary.
type generationNotice struct {
	Status   string `json:"status"`
	Required string `json:"required"`
	Current  string `json:"current"`
	Message  string `json:"message"`
}

func buildCLIGenerationNotice(root string) *generationNotice {
	check, err := config.CheckGenerationGuardReadOnly(root, buildinfo.Version)
	if err != nil || !check.Blocked() {
		return nil
	}
	return &generationNotice{
		Status:   string(check.Status),
		Required: check.Required,
		Current:  check.Current,
		Message:  formatCLIReadOnlyGenerationNotice(check),
	}
}

func formatCLIReadOnlyGenerationNotice(check config.GenerationCheck) string {
	req := afs.EscapeControlChars(check.Required)
	cur := afs.EscapeControlChars(check.Current)
	verCmd := formatAbsoluteVersionCommand("")
	switch check.Status {
	case config.GenerationStatusInvalidRequirement:
		return cliMessage("generation.guard.readonly_invalid", req, cur, verCmd)
	case config.GenerationStatusCurrentUnparseable:
		return cliMessage("generation.guard.readonly_unparseable", req, cur, verCmd)
	default:
		return cliMessage("generation.guard.readonly_blocked", req, cur, verCmd)
	}
}

func formatCLIGenerationGuardMessage(check config.GenerationCheck) string {
	req := afs.EscapeControlChars(check.Required)
	cur := afs.EscapeControlChars(check.Current)
	verCmd := formatAbsoluteVersionCommand("")
	switch check.Status {
	case config.GenerationStatusInvalidRequirement:
		return cliMessage("generation.guard.invalid", req, cur, verCmd)
	case config.GenerationStatusCurrentUnparseable:
		return cliMessage("generation.guard.unparseable", req, cur, verCmd)
	default:
		return cliMessage("generation.guard.blocked", req, cur, verCmd)
	}
}

func generationGuardExitError(check config.GenerationCheck) *ExitError {
	return &ExitError{
		Code:        ExitConfig,
		MachineCode: machinecontract.StatusRepositoryGenerationUnsupported,
		Msg:         formatCLIGenerationGuardMessage(check),
	}
}

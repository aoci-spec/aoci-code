package mcptools

import (
	"os"
	"runtime"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/scopechange"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
)

// next_commands turns a terminal or blocked next_action into commands a host
// can actually run. The prose actions named Verify, Aggregate Check, and Guide
// — names that exist nowhere on the nine-tool MCP surface — and a blocked
// result carried the bare token explicit_orphan_remove_or_resolve_blocker
// while the command that clears it lived only in the CLI Guide. Two hosts on
// two repositories independently stalled on exactly that gap.
//
// Command suffixes come from machinecontract so this surface and the CLI Guide
// compose the identical spelling from one source. The prefix is the running
// server's own executable, absolute and quoted, because the aoci binary is
// whatever path the host's MCP configuration names and is not necessarily on
// PATH, followed by --repo naming the repository this server was started for,
// because the Host's shell is not necessarily standing in it: a session often
// starts in a directory above or beside the repository, and a command without
// --repo run from there resolves the wrong tree or none. When the executable
// or the root cannot be quoted the field is omitted: an absent advisory beats
// a wrong command.
func nextCommandPrefix() string {
	executable, err := os.Executable()
	if err != nil || executable == "" ||
		strings.ContainsAny(executable, "\x00\r\n") {
		return ""
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(executable, `"`) {
			return ""
		}
		return `"` + executable + `"`
	}
	if strings.Contains(executable, "'") {
		return ""
	}
	return "'" + executable + "'"
}

// nextCommandPrefixFor binds the executable to the repository root the server
// serves, quoted the way the executable is: `'<exe>' --repo '<root>'`.
func nextCommandPrefixFor(root string) string {
	prefix := nextCommandPrefix()
	if prefix == "" || root == "" {
		return ""
	}
	quoted, ok := quoteCommandArgument(root)
	if !ok {
		return ""
	}
	return prefix + " --repo " + quoted
}

func composeNextCommands(prefix string, suffixes ...string) []string {
	if prefix == "" || len(suffixes) == 0 {
		return nil
	}
	commands := make([]string, 0, len(suffixes))
	for _, suffix := range suffixes {
		commands = append(commands, prefix+" "+suffix)
	}
	return commands
}

// blockedNextCommands mirrors the CLI Guide's blocked-remediation mapping for
// the blocker findings a host can clear itself. Orphan removals need no CLI:
// aoci_remove_entry is already on the MCP surface the caller is holding.
func blockedNextCommands(root string, facts *volumegovernance.Facts, databaseOrphans []string) []string {
	if facts == nil {
		return nil
	}
	// The restore of a merged index is the one remediation that is a git
	// command, bound to the root on its own; it is offered only while it is
	// the blocker the result names, never beside a pending Recovery or a
	// Database orphan the result asks to remove first.
	var restore []string
	if _, action := blockingFinding(facts, databaseOrphans); action == machinecontract.MaintainActionRestoreFormalAssets {
		if command := facts.RestoreCommand(root); command != "" {
			restore = []string{command}
		}
	}
	prefix := nextCommandPrefixFor(root)
	if prefix == "" {
		return restore
	}
	suffixes := make([]string, 0, 4)
	seen := map[string]bool{}
	add := func(values ...string) {
		for _, value := range values {
			if !seen[value] {
				seen[value] = true
				suffixes = append(suffixes, value)
			}
		}
	}
	for _, finding := range facts.Findings {
		switch finding.Code {
		case "baseline_missing":
			add(machinecontract.RemediationCommandScan)
		case "observed_pending":
			add(machinecontract.RemediationCommandScopeStatus)
			if facts.NextRequiredAction == machinecontract.ActionReviewObservedEvidence {
				add(machinecontract.RemediationCommandScopeAcknowledge,
					machinecontract.RemediationCommandAgentGuide)
			}
		case "scope_change_required":
			add(machinecontract.RemediationCommandScopeStatus,
				machinecontract.RemediationCommandScopeActivate)
		case "cognition_budget_exceeded":
			add(machinecontract.RemediationCommandScopeStatus,
				machinecontract.RemediationCommandScopeBudgetSet)
		case "recovery_pending":
			// The Guide names the receipt and the closure that fits its kind.
			add(machinecontract.RemediationCommandAgentGuide)
			if finding.Cause == "scope" {
				add(machinecontract.RemediationCommandScopeStatus)
			}
		}
	}
	return append(restore, composeNextCommands(prefix, suffixes...)...)
}

// evidenceNextCommands renders the CLI continuation selected by governance.
func evidenceNextCommands(root string, facts *volumegovernance.Facts) []string {
	if facts == nil || facts.AutoBootstrapDatabaseOnMaintain() {
		return nil
	}
	if facts.NextRequiredAction == machinecontract.DatabaseCognitionActionBootstrapVolume {
		return composeNextCommands(nextCommandPrefixFor(root), machinecontract.RemediationCommandDatabaseBootstrap)
	}
	return composeNextCommands(nextCommandPrefixFor(root),
		machinecontract.RemediationCommandDatabaseSnapshot,
		machinecontract.RemediationCommandDatabaseBaselineAccept,
	)
}

// legacyMigrationNextCommands names the one path out of a read-only Legacy
// layout: the Legacy-to-Volumes onboarding, then the Guide that confirms it.
func legacyMigrationNextCommands(root string) []string {
	return composeNextCommands(nextCommandPrefixFor(root),
		machinecontract.RemediationCommandCognitionOnboardStart,
		machinecontract.RemediationCommandAgentGuide,
	)
}

// pendingScopeRecoveryCommands returns active Scope transaction IDs and the
// matching CLI recovery commands (status, resume per transaction, and Guide)
// whenever a failed Observe acknowledgement leaves an active Scope receipt.
func pendingScopeRecoveryCommands(root string) ([]string, []string) {
	ids, err := cognitiontxn.PendingForOperation(root, scopechange.Operation)
	if err != nil || len(ids) == 0 {
		return nil, nil
	}
	suffixes := make([]string, 0, len(ids)+2)
	suffixes = append(suffixes, machinecontract.RemediationCommandScopeStatus)
	for _, id := range ids {
		if id == "" || strings.ContainsAny(id, " \t\r\n'\"\\") {
			continue
		}
		suffixes = append(suffixes, "scope resume --transaction "+id+" --json")
	}
	suffixes = append(suffixes, machinecontract.RemediationCommandAgentGuide)
	return ids, composeNextCommands(nextCommandPrefixFor(root), suffixes...)
}

package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/buildinfo"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
)

func formatAbsoluteVersionCommand(currentBin string) string {
	bin := strings.TrimSpace(currentBin)
	if bin == "" {
		if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
			if abs, absErr := filepath.Abs(exe); absErr == nil {
				bin = abs
			} else {
				bin = exe
			}
		}
	}
	if bin == "" {
		return "aoci --version"
	}
	quoted := quoteShellArg(afs.EscapeTerminalDisplay(bin))
	if runtime.GOOS == "windows" {
		return "& " + quoted + " --version"
	}
	return quoted + " --version"
}

// checkGenerationGuard reports min_aoci_version compatibility in aoci doctor.
// It is strictly read-only and emits nothing when min_aoci_version is absent so
// existing repositories see no extra output.
func checkGenerationGuard(rep *doctorReport, root, currentBin string) {
	check, err := config.CheckGenerationGuardReadOnly(root, buildinfo.Version)
	if err != nil || check.Status == config.GenerationStatusAbsent {
		return
	}
	label := cliMessage("doctor.label.generation_guard")
	req := afs.EscapeControlChars(check.Required)
	cur := afs.EscapeControlChars(check.Current)
	verCmd := formatAbsoluteVersionCommand(currentBin)
	switch check.Status {
	case config.GenerationStatusSatisfied:
		rep.line(statePass, label, cliMessage("doctor.generation_guard.satisfied", req, cur))
	case config.GenerationStatusCurrentUnparseable:
		rep.line(stateFail, label, cliMessage("doctor.generation_guard.dev_build", req, cur, verCmd))
	case config.GenerationStatusBlocked:
		rep.line(stateFail, label, cliMessage("doctor.generation_guard.blocked", req, cur, verCmd))
	case config.GenerationStatusInvalidRequirement:
		rep.line(stateFail, label, cliMessage("doctor.generation_guard.invalid", req, cur, verCmd))
	}
}

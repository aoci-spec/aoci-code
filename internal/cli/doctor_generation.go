package cli

import (
	"github.com/aoci-spec/aoci-code/internal/buildinfo"
	"github.com/aoci-spec/aoci-code/internal/config"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
)

// checkGenerationGuard reports min_aoci_version compatibility in aoci doctor.
// It is strictly read-only and emits nothing when min_aoci_version is absent so
// existing repositories see no extra output.
func checkGenerationGuard(rep *doctorReport, root string) {
	check, err := config.CheckGenerationGuardReadOnly(root, buildinfo.Version)
	if err != nil || check.Status == config.GenerationStatusAbsent {
		return
	}
	label := cliMessage("doctor.label.generation_guard")
	req := afs.EscapeControlChars(check.Required)
	cur := afs.EscapeControlChars(check.Current)
	switch check.Status {
	case config.GenerationStatusSatisfied:
		rep.line(statePass, label, cliMessage("doctor.generation_guard.satisfied", req, cur))
	case config.GenerationStatusCurrentUnparseable:
		rep.line(stateInfo, label, cliMessage("doctor.generation_guard.dev_build", req, cur))
	case config.GenerationStatusBlocked:
		rep.line(stateFail, label, cliMessage("doctor.generation_guard.blocked", req, cur))
	case config.GenerationStatusInvalidRequirement:
		rep.line(stateFail, label, cliMessage("doctor.generation_guard.invalid", req, cur))
	}
}

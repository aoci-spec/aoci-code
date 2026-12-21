package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/buildinfo"
)

// GenerationStatus classifies a repository's optional min_aoci_version
// requirement against the running binary version.
type GenerationStatus string

const (
	// GenerationStatusAbsent means min_aoci_version is not set in team config.
	GenerationStatusAbsent GenerationStatus = "absent"
	// GenerationStatusSatisfied means the running binary satisfies min_aoci_version.
	GenerationStatusSatisfied GenerationStatus = "satisfied"
	// GenerationStatusCurrentUnparseable means min_aoci_version is valid, but
	// the running binary carries an unparseable version (such as bare "dev")
	// with no release base tag. Fail closed: no bypass channel for unparseable
	// builds; git-describe dev builds (v0.2.0-rcN-K-g<hash>) compare by base tag.
	GenerationStatusCurrentUnparseable GenerationStatus = "current_unparseable"
	// GenerationStatusBlocked means the running binary is older than min_aoci_version.
	GenerationStatusBlocked GenerationStatus = "blocked"
	// GenerationStatusInvalidRequirement means min_aoci_version is present but
	// not a valid release version; treated as unsatisfiable (fail closed).
	GenerationStatusInvalidRequirement GenerationStatus = "invalid_requirement"
)

// ErrRepositoryGenerationUnsupported is returned when a write is refused by the
// repository generation guard.
var ErrRepositoryGenerationUnsupported = errors.New("repository_generation_unsupported")

// GenerationCheck is the machine-readable result of comparing a repository's
// optional min_aoci_version against the running binary version.
type GenerationCheck struct {
	Status   GenerationStatus
	Required string
	Current  string
}

// Blocked reports whether mutating operations must stop with zero writes.
func (c GenerationCheck) Blocked() bool {
	return c.Status == GenerationStatusBlocked ||
		c.Status == GenerationStatusInvalidRequirement ||
		c.Status == GenerationStatusCurrentUnparseable
}

// GenerationGuardError wraps ErrRepositoryGenerationUnsupported with the full
// GenerationCheck facts.
type GenerationGuardError struct {
	Check GenerationCheck
}

func (e *GenerationGuardError) Unwrap() error { return ErrRepositoryGenerationUnsupported }

func (e *GenerationGuardError) Error() string {
	switch e.Check.Status {
	case GenerationStatusInvalidRequirement:
		return fmt.Sprintf("repository_generation_unsupported: invalid min_aoci_version %q (expected vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-rcN; current binary %q)", e.Check.Required, e.Check.Current)
	case GenerationStatusCurrentUnparseable:
		return fmt.Sprintf("repository_generation_unsupported: repository requires AOCI %s or newer, but running binary version %q cannot be verified as a release version", e.Check.Required, e.Check.Current)
	default:
		return fmt.Sprintf("repository_generation_unsupported: repository requires AOCI %s or newer (current binary %s)", e.Check.Required, e.Check.Current)
	}
}

// ReleaseVersion is the parsed release ordering tuple matching
// scripts/blackbox/mcp_upgrade.py's release_number:
// final releases (RCRank == math.MaxInt) sort after every -rcN of the same
// major.minor.patch, and 0.2.0 > 0.2.0-rc9 > 0.1.x.
type ReleaseVersion struct {
	Major  int
	Minor  int
	Patch  int
	RCRank int
}

var (
	requiredReleasePattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-rc(\d+))?$`)
	currentReleasePattern  = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-rc(\d+))?(?:-\d+-g[0-9a-fA-F]+)?(?:-dirty)?$`)
)

// ParseRequiredReleaseVersion parses a min_aoci_version requirement string.
func ParseRequiredReleaseVersion(raw string) (ReleaseVersion, bool) {
	return parseReleaseMatch(requiredReleasePattern, raw)
}

// ParseCurrentBinaryVersion parses a running binary's version string, accepting
// exact release tags and git-describe source builds (compared by their base tag).
func ParseCurrentBinaryVersion(raw string) (ReleaseVersion, bool) {
	return parseReleaseMatch(currentReleasePattern, strings.TrimSpace(raw))
}

func parseReleaseMatch(pattern *regexp.Regexp, raw string) (ReleaseVersion, bool) {
	m := pattern.FindStringSubmatch(raw)
	if m == nil {
		return ReleaseVersion{}, false
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	patch, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return ReleaseVersion{}, false
	}
	rcRank := math.MaxInt
	if m[4] != "" {
		rc, err4 := strconv.Atoi(m[4])
		if err4 != nil || rc == math.MaxInt {
			return ReleaseVersion{}, false
		}
		rcRank = rc
	}
	return ReleaseVersion{Major: major, Minor: minor, Patch: patch, RCRank: rcRank}, true
}

// CompareReleaseVersions returns -1 if a < b, 0 if a == b, and +1 if a > b.
func CompareReleaseVersions(a, b ReleaseVersion) int {
	for _, pair := range [][2]int{
		{a.Major, b.Major},
		{a.Minor, b.Minor},
		{a.Patch, b.Patch},
		{a.RCRank, b.RCRank},
	} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	return 0
}

// EvaluateGenerationGuard evaluates cfg's optional min_aoci_version against
// currentVersion without touching the filesystem.
func EvaluateGenerationGuard(cfg *Config, currentVersion string) GenerationCheck {
	current := strings.TrimSpace(currentVersion)
	if current == "" {
		current = "dev"
	}
	if cfg == nil || !cfg.minAOCIVersionPresent {
		return GenerationCheck{Status: GenerationStatusAbsent, Current: current}
	}
	if cfg.minAOCIVersionInvalid {
		return GenerationCheck{
			Status:   GenerationStatusInvalidRequirement,
			Required: cfg.MinAOCIVersion,
			Current:  current,
		}
	}
	reqVer, okReq := ParseRequiredReleaseVersion(cfg.MinAOCIVersion)
	if !okReq {
		return GenerationCheck{
			Status:   GenerationStatusInvalidRequirement,
			Required: cfg.MinAOCIVersion,
			Current:  current,
		}
	}
	curVer, okCur := ParseCurrentBinaryVersion(current)
	if !okCur {
		return GenerationCheck{
			Status:   GenerationStatusCurrentUnparseable,
			Required: cfg.MinAOCIVersion,
			Current:  current,
		}
	}
	if CompareReleaseVersions(curVer, reqVer) < 0 {
		return GenerationCheck{
			Status:   GenerationStatusBlocked,
			Required: cfg.MinAOCIVersion,
			Current:  current,
		}
	}
	return GenerationCheck{
		Status:   GenerationStatusSatisfied,
		Required: cfg.MinAOCIVersion,
		Current:  current,
	}
}

// CheckGenerationGuardReadOnly inspects .aoci/config.json strictly read-only
// (never materializing files or acquiring locks) and evaluates min_aoci_version.
func CheckGenerationGuardReadOnly(repoRoot, currentVersion string) (GenerationCheck, error) {
	current := strings.TrimSpace(currentVersion)
	if current == "" {
		current = buildinfo.Version
	}
	configPath := FilePath(repoRoot)
	data, err := readTeamConfigFile(configPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return GenerationCheck{Status: GenerationStatusAbsent, Current: current}, nil
		}
		return GenerationCheck{}, err
	}
	probeCfg, err := decodeMinAOCIVersionOnly(configPath, data)
	if err != nil {
		return GenerationCheck{}, err
	}
	return EvaluateGenerationGuard(probeCfg, current), nil
}

// checkGenerationGuardBeforeConfigWrite closes the lock-free -> write window on
// direct team-config writes by checking both the in-memory cfg and the current
// on-disk .aoci/config.json against buildinfo.Version before atomic replacement.
// Only an absent config file is skipped; unreadable or undecodable on-disk config
// fails closed so a newer-generation config whose schema evolved is never overwritten.
func checkGenerationGuardBeforeConfigWrite(targetPath string, cfg *Config) error {
	if check := EvaluateGenerationGuard(cfg, buildinfo.Version); check.Blocked() {
		return &GenerationGuardError{Check: check}
	}
	data, err := readTeamConfigFile(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	probeCfg, decErr := decodeMinAOCIVersionOnly(targetPath, data)
	if decErr != nil {
		return decErr
	}
	if check := EvaluateGenerationGuard(probeCfg, buildinfo.Version); check.Blocked() {
		return &GenerationGuardError{Check: check}
	}
	return nil
}

package cognition

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// frasValidationLimits carries the effective FRAS length rules for one load or
// write check.
//
// Loading (forLoad == true, used by cognition.Load, BuildProjectedSet, and
// ValidateProjectedObjectVolume) never reads .aoci/config.json and never depends
// on desired budget policies: it enforces only fixed structural ceilings
// (ObjectFRASV2LoadMax*Runes) with Meta #S quota (LimitForC) as a lower bound
// for S, so every historically legal v0.2.0 or v2 Entry remains loadable across
// any policy transition.
//
// Write-candidate validation (forLoad == false, via ResolveImpactWithBudget)
// receives the caller's already-loaded effective cognitionbudget.Policy from
// internal/config: v1 preserves the exact v0.2.0 Meta #S quota and FRAS v2
// limits; v2 completely ignores Meta #S quota and enforces the v2 policy's
// C-band limits under enforce (or structural load ceilings under observe).
type frasValidationLimits struct {
	sQuota   *index.SQuotaThresholds
	v2Policy *cognitionbudget.Policy
	forLoad  bool
}

func loadFRASLimits(metaRaw []byte) frasValidationLimits {
	return frasValidationLimits{
		sQuota:  index.ExtractSQuotaThresholds(string(metaRaw)),
		forLoad: true,
	}
}

func writeFRASLimits(metaRaw []byte, budget *cognitionbudget.Policy) frasValidationLimits {
	if budget != nil && budget.IsV2() {
		cloned := cognitionbudget.Clone(*budget)
		return frasValidationLimits{v2Policy: &cloned, forLoad: false}
	}
	return frasValidationLimits{
		sQuota:  index.ExtractSQuotaThresholds(string(metaRaw)),
		forLoad: false,
	}
}

var databaseSectionPattern = regexp.MustCompile(`^===(.*?)/(database://[^\s=]+/)===\s*$`)
var databaseNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$-]*$`)

// IsCanonicalDatabaseRef reports whether ref is the stable table identity
// database://source/namespace/table. It validates only identity syntax and
// never infers or generates table cognition.
func IsCanonicalDatabaseRef(ref string) bool {
	if !strings.HasPrefix(ref, "database://") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(ref, "database://"), "/")
	if len(parts) != 3 || !databaseNamePattern.MatchString(parts[0]) {
		return false
	}
	return isCanonicalDatabaseSegment(parts[1]) && isCanonicalDatabaseSegment(parts[2])
}

func isCanonicalDatabaseSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." {
		return false
	}
	if databaseNamePattern.MatchString(segment) {
		return true
	}
	for _, r := range segment {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	unescaped, err := url.PathUnescape(segment)
	if err != nil || unescaped == "" || unescaped == "." || unescaped == ".." || !utf8.ValidString(unescaped) {
		return false
	}
	return url.PathEscape(unescaped) == segment
}

func parseCodeVolume(repositoryRoot string, raw []byte, fl frasValidationLimits) (*index.Document, []Object, []Finding) {
	doc, warnings := index.Parse(string(raw))
	index.ResolveRelPaths(doc, repositoryRoot)
	findings := make([]Finding, 0, len(warnings))
	for _, warning := range warnings {
		findings = append(findings, Finding{Code: "code_parse_warning", AssetID: "code", Line: warning.LineNo, Message: warning.Msg})
	}
	var objects []Object
	seen := map[string]int{}
	for _, section := range doc.Sections {
		for _, entry := range section.Entries {
			if entry.RelPath == "" {
				findings = append(findings, Finding{Code: "code_object_path_unresolved", AssetID: "code", Line: entry.LineNo, Message: "code Entry cannot be mapped to a repository-relative path"})
				continue
			}
			if _, pathErr := afs.NormalizeRelPath(entry.RelPath); pathErr != nil {
				findings = append(findings, Finding{Code: "code_object_path_unsafe", AssetID: "code", Line: entry.LineNo, Message: "code Entry path escapes or is invalid for repository root"})
				continue
			}
			key := strings.ToLower(entry.RelPath)
			if previous := seen[key]; previous != 0 {
				findings = append(findings, Finding{Code: "code_object_duplicate", AssetID: "code", Line: entry.LineNo, Message: fmt.Sprintf("code object duplicates line %d under cross-platform case folding", previous)})
				continue
			}
			seen[key] = entry.LineNo
			for _, violation := range validateFRASV2(entry, fl) {
				findings = append(findings, Finding{
					Code: violation.Code, AssetID: "code", Line: entry.LineNo, Message: violation.Message,
				})
			}
			objects = append(objects, Object{VolumeID: "code", Kind: "file", Name: entry.Filename, CanonicalRef: "code:" + entry.RelPath, Entry: entry, CanonicalLine: entry.FullLine, SourceSection: section.HeaderLine, SourceLineNumber: entry.LineNo})
		}
	}
	return doc, objects, findings
}

func parseDatabaseVolume(raw []byte, fl frasValidationLimits) ([]Object, []Finding) {
	lines := splitLines(raw)
	seen := map[string]int{}
	var objects []Object
	var findings []Finding
	namespace := ""
	section := ""
	for lineIndex, line := range lines {
		lineNumber := lineIndex + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "===") {
			match := databaseSectionPattern.FindStringSubmatch(trimmed)
			if match == nil {
				findings = append(findings, Finding{Code: "database_section_invalid", AssetID: "database", Line: lineNumber, Message: "database sections must end in a database:// source/namespace URI"})
				namespace, section = "", ""
				continue
			}
			namespace = strings.TrimSuffix(match[2], "/")
			parts := strings.Split(strings.TrimPrefix(namespace, "database://"), "/")
			if len(parts) != 2 || !databaseNamePattern.MatchString(parts[0]) || !databaseNamePattern.MatchString(parts[1]) {
				findings = append(findings, Finding{Code: "database_namespace_invalid", AssetID: "database", Line: lineNumber, Message: "database namespace must be database://source/namespace"})
				namespace, section = "", ""
				continue
			}
			section = line
			continue
		}
		entry, ok := index.ParseEntryLine(line, lineNumber)
		if !ok || namespace == "" {
			findings = append(findings, Finding{Code: "database_entry_invalid", AssetID: "database", Line: lineNumber, Message: "database business content must be a table FRAS Entry inside a database section"})
			continue
		}
		if !databaseNamePattern.MatchString(entry.Filename) {
			findings = append(findings, Finding{Code: "database_table_name_invalid", AssetID: "database", Line: lineNumber, Message: "Database v1 object_name must be one unqualified table name"})
			continue
		}
		key := strings.ToLower(namespace + "/" + entry.Filename)
		if previous := seen[key]; previous != 0 {
			findings = append(findings, Finding{Code: "database_table_duplicate", AssetID: "database", Line: lineNumber, Message: fmt.Sprintf("table duplicates line %d", previous)})
			continue
		}
		seen[key] = lineNumber
		for _, violation := range validateFRASV2(entry, fl) {
			findings = append(findings, Finding{
				Code: violation.Code, AssetID: "database", Line: lineNumber, Message: violation.Message,
			})
		}
		objects = append(objects, Object{VolumeID: "database", Kind: "table", Name: entry.Filename, Namespace: namespace, CanonicalRef: namespace + "/" + entry.Filename, Entry: entry, CanonicalLine: entry.FullLine, SourceSection: section, SourceLineNumber: lineNumber})
	}
	return objects, findings
}

func validateFRASV2(entry *index.Entry, fl frasValidationLimits) []RepairFinding {
	var findings []RepairFinding
	violations := index.ValidateEntryLine(entry.Filename, entry.FullLine)
	for _, violation := range violations {
		if violation.Level == index.LevelError {
			findings = append(findings, frasFinding(
				"FRAS", "fras_structure_invalid", "canonical_structure=true",
				"canonical_structure=false", violation.Msg,
			))
		}
	}
	if !hasCanonicalV2Tag(entry.TagsParsed) {
		findings = append(findings, frasFinding(
			"tag", "fras_tag_invalid", "format=ABCDE_compact_or_dotted",
			"format=invalid", "tag must use the canonical ABCDE compact or dotted grammar",
		))
	}
	if !hasCanonicalV2FRASOrder(entry.FullLine) {
		findings = append(findings, frasFinding(
			"FRAS", "fras_structure_invalid", "field_order=F,R,A,S",
			"field_order=invalid", "Volumes v1 objects require exactly one F, R, A, and S field in canonical order",
		))
	}
	for _, field := range []struct{ name, value string }{{"F", entry.F}, {"R", entry.R}, {"A", entry.Api}, {"S", entry.S}} {
		if strings.TrimSpace(field.value) == "" {
			ruleCode := "fras_" + strings.ToLower(field.name) + "_empty"
			findings = append(findings, frasFinding(
				field.name, ruleCode, "content=model_authored_or_dash",
				"content=empty", field.name+" must have model-authored content or the canonical - placeholder",
			))
		}
	}
	importance := 0
	if value := entry.TagsParsed["C"]; len(value) == 1 && value[0] >= '1' && value[0] <= '9' {
		importance = int(value[0] - '0')
	}
	limits := machinecontract.ObjectFRASV2Limits()
	fMax, rMax := limits.FMaxRunes, limits.RMaxRunes
	var v2Eff *cognitionbudget.EffectiveLimits
	if fl.forLoad {
		fMax = machinecontract.ObjectFRASV2LoadMaxFRunes
		rMax = machinecontract.ObjectFRASV2LoadMaxRRunes
	} else if fl.v2Policy != nil {
		if fl.v2Policy.Mode == machinecontract.BudgetModeObserve {
			fMax = machinecontract.ObjectFRASV2LoadMaxFRunes
			rMax = machinecontract.ObjectFRASV2LoadMaxRRunes
		}
		if eff, err := cognitionbudget.EffectiveFieldLimits(*fl.v2Policy, nil); err == nil {
			v2Eff = &eff
			if importance > 0 && fl.v2Policy.Mode != machinecontract.BudgetModeObserve {
				if band, ok := cognitionbudget.LimitForFieldBand(eff.F, importance); ok && band.MaxRunes > fMax {
					fMax = band.MaxRunes
				}
				if band, ok := cognitionbudget.LimitForFieldBand(eff.R, importance); ok && band.MaxRunes > rMax {
					rMax = band.MaxRunes
				}
			}
		}
	}
	checks := []struct {
		name, value string
		max         int
	}{
		{"F", entry.F, fMax}, {"R", entry.R, rMax}, {"A", entry.Api, limits.AMaxRunes},
	}
	for _, check := range checks {
		actual := utf8.RuneCountInString(check.value)
		if actual > check.max {
			ruleCode := "fras_" + strings.ToLower(check.name) + "_too_long"
			findings = append(findings, frasFinding(
				check.name, ruleCode, fmt.Sprintf("max_runes=%d", check.max),
				fmt.Sprintf("rune_count=%d", actual),
				fmt.Sprintf("%s contains %d Unicode characters; Volumes v1 maximum is %d; regenerate the complete Entry", check.name, actual, check.max),
			))
		}
	}
	for _, check := range []struct {
		name, value string
		max         int
	}{{"R", entry.R, limits.RMaxItems}, {"A", entry.Api, limits.AMaxItems}} {
		actual := countListItems(check.value)
		if actual > check.max {
			ruleCode := "fras_" + strings.ToLower(check.name) + "_too_many_items"
			findings = append(findings, frasFinding(
				check.name, ruleCode, fmt.Sprintf("max_items=%d", check.max),
				fmt.Sprintf("item_count=%d", actual),
				fmt.Sprintf("%s contains %d items; Volumes v1 maximum is %d; regenerate the complete Entry", check.name, actual, check.max),
			))
		}
	}
	if importance > 0 {
		var maximum int
		source := "the machine default"
		switch {
		case fl.forLoad:
			// Config-independent load ceiling: guard the fixed structural load
			// cap while preserving any wider Meta #S quota declaration as a
			// lower bound so historical v0.2.0 and v2 Entries always load.
			maximum = machinecontract.ObjectFRASV2LoadMaxSRunes
			if metaLimit, declared := fl.sQuota.LimitForC(importance); metaLimit > maximum {
				maximum = metaLimit
				if declared {
					source = "this repository's Meta S quota declaration"
				}
			}
		case fl.v2Policy != nil && v2Eff != nil:
			// Under cognition-budget-policy/v2 write validation, Meta #S quota
			// is never consulted: observe mode guards the structural load
			// ceiling while enforce mode uses the v2 policy's C-band S rune
			// limit as the sole authority.
			if fl.v2Policy.Mode == machinecontract.BudgetModeObserve {
				maximum = machinecontract.ObjectFRASV2LoadMaxSRunes
			} else if band, ok := cognitionbudget.LimitForFieldBand(v2Eff.S, importance); ok {
				maximum = band.MaxRunes
				source = "this repository's cognition budget policy"
			} else {
				maximum = machinecontract.SQuotaHighRunes
			}
		default:
			var declared bool
			maximum, declared = fl.sQuota.LimitForC(importance)
			if declared {
				source = "this repository's Meta S quota declaration"
			}
		}
		if actual := utf8.RuneCountInString(entry.S); actual > maximum {
			findings = append(findings, frasFinding(
				"S", "fras_s_too_long", fmt.Sprintf("max_runes=%d", maximum),
				fmt.Sprintf("rune_count=%d", actual),
				fmt.Sprintf("S contains %d Unicode characters; the C%d maximum is %d by %s; regenerate the complete Entry",
					actual, importance, maximum, source),
			))
		}
	}
	return findings
}

func frasFinding(field, ruleCode, expected, actual, cause string) RepairFinding {
	return RepairFinding{
		Code: ruleCode, Field: field, RuleCode: ruleCode, Expected: expected,
		Actual: actual, Cause: cause, Message: cause,
	}
}

func hasCanonicalV2Tag(tags map[string]string) bool {
	for _, required := range []string{"A", "B", "C", "E"} {
		if strings.TrimSpace(tags[required]) == "" {
			return false
		}
	}
	importance := tags["C"]
	return len(importance) == 1 && importance[0] >= '1' && importance[0] <= '9'
}

func hasCanonicalV2FRASOrder(line string) bool {
	_, _, separator, ok := index.EntryTagSpan(line)
	if !ok {
		return false
	}
	segments := strings.Split(strings.TrimSpace(line[separator+2:]), " | ")
	if len(segments) != 4 {
		return false
	}
	for index, prefix := range []string{"F:", "R:", "A:", "S:"} {
		segment := strings.TrimSpace(segments[index])
		if !strings.HasPrefix(segment, prefix) || strings.TrimSpace(strings.TrimPrefix(segment, prefix)) == "" {
			return false
		}
	}
	return true
}

func countListItems(value string) int {
	value = strings.TrimSpace(value)
	if value == "" || value == "-" {
		return 0
	}
	count := 0
	for _, item := range strings.Split(value, ",") {
		if strings.TrimSpace(item) != "" {
			count++
		}
	}
	return count
}

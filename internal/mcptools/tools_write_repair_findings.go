package mcptools

import (
	"sort"
	"strconv"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/cognition"
)

func repairableImpactFindings(findings []cognition.RepairFinding) bool {
	if len(findings) == 0 {
		return false
	}
	for _, finding := range findings {
		if finding.CandidateIndex <= 0 {
			return false
		}
		switch finding.Code {
		case "impact_candidate_fras_invalid",
			"impact_candidate_tag_dictionary_violation",
			"impact_candidate_tag_not_compact",
			"impact_candidate_relation_not_canonical",
			"impact_candidate_volume_mismatch",
			"impact_object_identity_invalid",
			"impact_candidate_duplicate":
		default:
			return false
		}
	}
	return true
}

// LocalizeRepairFindings completes the presentation-only fields and applies
// the shared machine ordering without changing candidate semantics.
func LocalizeRepairFindings(findings []cognition.RepairFinding) []cognition.RepairFinding {
	result := append([]cognition.RepairFinding{}, findings...)
	for index := range result {
		finding := &result[index]
		if finding.RuleCode == "" {
			finding.RuleCode = finding.Code
		}
		if finding.Cause == "" {
			finding.Cause = finding.Message
		}
		localizeFRASCause(finding)
		finding.Message = finding.Cause
		if finding.SafeRepairAction == "" {
			finding.SafeRepairAction = safeRepairAction(*finding)
		}
	}
	cognition.SortRepairFindings(result)
	return result
}

func localizeFRASCause(finding *cognition.RepairFinding) {
	if finding == nil {
		return
	}
	expected := repairMachineValue(finding.Expected)
	actual := repairMachineValue(finding.Actual)
	switch {
	case strings.HasSuffix(finding.RuleCode, "_too_many_items"):
		finding.Cause = writeMessage("entry.repair.cause.too_many_items", finding.Field, actual, expected)
	case strings.HasSuffix(finding.RuleCode, "_too_long"):
		finding.Cause = writeMessage("entry.repair.cause.too_long", finding.Field, actual, expected)
	case strings.HasSuffix(finding.RuleCode, "_empty"):
		finding.Cause = writeMessage("entry.repair.cause.empty", finding.Field)
	case finding.RuleCode == "fras_structure_invalid":
		finding.Cause = writeMessage("entry.repair.cause.structure")
	case finding.RuleCode == "fras_tag_invalid":
		finding.Cause = writeMessage("entry.repair.cause.tag")
	case finding.RuleCode == "impact_candidate_tag_not_compact":
		finding.Cause = writeMessage("entry.repair.cause.tag_compact", finding.Actual)
	case finding.RuleCode == "entry_field_budget_exceeded":
		if maxR, maxB, ok := parseBudgetRuneBytePair(finding.Expected); ok {
			actR, actB, _ := parseBudgetRuneBytePair(finding.Actual)
			finding.Cause = writeMessage("entry.repair.cause.field_budget_v2", finding.Field, actR, actB, maxR, maxB)
		} else {
			finding.Cause = writeMessage("entry.repair.cause.field_budget", finding.Field,
				repairMachineValue(finding.Actual), repairMachineValue(finding.Expected))
		}
	case finding.RuleCode == "impact_candidate_relation_not_canonical":
		finding.Cause = writeMessage("entry.repair.cause.relation_canonical", finding.Actual)
	case finding.RuleCode == "impact_object_identity_invalid":
		if expectedName, ok := strings.CutPrefix(finding.Expected, "entry_filename="); ok && expectedName != "" {
			actualName := strings.TrimPrefix(finding.Actual, "entry_filename=")
			finding.Cause = writeMessage("entry.repair.cause.identity_code_filename", expectedName, actualName)
		} else {
			finding.Cause = writeMessage("entry.repair.cause.identity")
		}
	case finding.RuleCode == "code_directory_unspellable":
		finding.Cause = writeMessage("entry.repair.cause.directory_unspellable", unquotedDirectoryFact(finding.Actual))
	case finding.RuleCode == "code_root_unspellable":
		finding.Cause = writeMessage("entry.repair.cause.root_unspellable", unquotedDirectoryFact(finding.Actual))
	case finding.RuleCode == "impact_candidate_volume_mismatch":
		finding.Cause = writeMessage("entry.repair.cause.volume")
	case finding.RuleCode == "impact_candidate_tag_dictionary_violation" && finding.Cause == "":
		finding.Cause = writeMessage("entry.repair.cause.tag_dictionary")
	case finding.RuleCode == "impact_candidate_duplicate":
		finding.Cause = writeMessage("entry.repair.cause.duplicate")
	case finding.RuleCode == "code_candidate_path_mismatch":
		finding.Cause = writeMessage("entry.repair.cause.code_path")
	case finding.RuleCode == "code_candidate_id_mismatch":
		finding.Cause = writeMessage("entry.repair.cause.code_candidate_id")
	case finding.RuleCode == "code_candidate_source_sha256_mismatch":
		finding.Cause = writeMessage("entry.repair.cause.code_source_sha256")
	case finding.RuleCode == "code_candidate_batch_id_mismatch":
		finding.Cause = writeMessage("entry.repair.cause.code_batch_id")
	case finding.RuleCode == "database_candidate_id_mismatch":
		finding.Cause = writeMessage("entry.repair.cause.database_candidate_id")
	case finding.RuleCode == "database_candidate_batch_id_mismatch":
		finding.Cause = writeMessage("entry.repair.cause.database_batch_id")
	}
}

func safeRepairAction(finding cognition.RepairFinding) string {
	limit := repairMachineValue(finding.Expected)
	switch finding.RuleCode {
	case "fras_f_too_long":
		return writeMessage("entry.repair.action.f_runes", limit)
	case "fras_r_too_many_items":
		return writeMessage("entry.repair.action.r_items", limit)
	case "fras_r_too_long":
		return writeMessage("entry.repair.action.r_runes", limit)
	case "fras_a_too_many_items":
		return writeMessage("entry.repair.action.a_items", limit)
	case "fras_a_too_long":
		return writeMessage("entry.repair.action.a_runes", limit)
	case "fras_s_too_long":
		return writeMessage("entry.repair.action.s_runes", limit)
	case "fras_structure_invalid", "fras_f_empty", "fras_r_empty", "fras_a_empty", "fras_s_empty":
		return writeMessage("entry.repair.action.structure", finding.Field)
	case "fras_tag_invalid", "impact_candidate_tag_not_compact":
		return writeMessage("entry.repair.action.tag")
	case "impact_candidate_relation_not_canonical":
		return writeMessage("entry.repair.action.r_relation")
	case "entry_field_budget_exceeded":
		if maxR, maxB, ok := parseBudgetRuneBytePair(finding.Expected); ok {
			return writeMessage("entry.repair.action.field_budget_v2", finding.Field, maxR, maxB)
		}
		return writeMessage("entry.repair.action.field_budget", finding.Field, repairMachineValue(finding.Expected))
	case "impact_object_identity_invalid":
		if expectedName, ok := strings.CutPrefix(finding.Expected, "entry_filename="); ok && expectedName != "" {
			return writeMessage("entry.repair.action.identity_code_filename", expectedName)
		}
		return writeMessage("entry.repair.action.identity")
	case "impact_candidate_volume_mismatch":
		return writeMessage("entry.repair.action.volume")
	case "impact_candidate_tag_dictionary_violation", "object_tag_dictionary_violation":
		return writeMessage("entry.repair.action.tag")
	case "impact_candidate_duplicate":
		return writeMessage("entry.repair.action.duplicate")
	case "code_candidate_path_mismatch":
		return writeMessage("entry.repair.action.code_path")
	case "code_object_ref_requires_path":
		return writeMessage("entry.repair.action.code_object_ref")
	case "code_directory_unspellable":
		return writeMessage("entry.repair.action.directory_unspellable")
	case "code_root_unspellable":
		return writeMessage("entry.repair.action.root_unspellable")
	case "code_candidate_id_mismatch":
		return writeMessage("entry.repair.action.code_candidate_id")
	case "code_candidate_source_sha256_mismatch":
		return writeMessage("entry.repair.action.code_source_sha256")
	case "code_candidate_batch_id_mismatch":
		return writeMessage("entry.repair.action.code_batch_id")
	case "code_candidate_batch_incomplete",
		"database_candidate_batch_incomplete",
		"cognition_optimization_batch_incomplete":
		return writeMessage("entry.repair.action.code_batch_incomplete")
	case "database_candidate_id_mismatch":
		return writeMessage("entry.repair.action.database_candidate_id")
	case "database_candidate_batch_id_mismatch":
		return writeMessage("entry.repair.action.database_batch_id")
	case "impact_object_missing":
		return writeMessage("entry.repair.action.object_missing")
	case "impact_object_already_present":
		return writeMessage("entry.repair.action.object_present")
	default:
		if strings.TrimSpace(finding.Field) == "" {
			// A finding without a field names the whole candidate; the
			// field-shaped sentence rendered "the reported  of this candidate".
			return writeMessage("entry.repair.action.candidate_whole")
		}
		return writeMessage("entry.repair.action.candidate", finding.Field)
	}
}

func repairMachineValue(value string) int {
	separator := strings.LastIndex(value, "=")
	if separator < 0 || separator == len(value)-1 {
		return 0
	}
	parsed, _ := strconv.Atoi(value[separator+1:])
	return parsed
}

func repairRetryScope(findings []cognition.RepairFinding) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, finding := range findings {
		// code_batch_id and a Database batch_id are top-level arguments: a
		// mismatch there is repaired once, not per candidate.
		if finding.Field == "code_batch_id" || (finding.Field == "batch_id" && finding.Domain == cognition.ScopeDatabase) {
			continue
		}
		identity := finding.CanonicalObjectIdentity
		if identity == "" || seen[identity] {
			continue
		}
		seen[identity] = true
		result = append(result, identity)
	}
	sort.Strings(result)
	return result
}

// RepairRetryScope returns the deterministic canonical object identities that
// may be repaired before the caller resubmits the unchanged complete batch.
func RepairRetryScope(findings []cognition.RepairFinding) []string {
	return repairRetryScope(findings)
}

func hasIncompleteBatchFinding(findings []cognition.RepairFinding) bool {
	if len(findings) == 0 {
		return false
	}
	for _, finding := range findings {
		switch finding.RuleCode {
		case "code_candidate_batch_incomplete",
			"database_candidate_batch_incomplete",
			"cognition_optimization_batch_incomplete":
		default:
			return false
		}
	}
	return true
}

// unquotedDirectoryFact reads the directory out of a "directory=<quoted>" machine
// fact. The fact is quoted so that edge whitespace is visible to whoever reads the
// raw finding; the localized cause quotes it again in the locale's own marks.
func unquotedDirectoryFact(actual string) string {
	value := strings.TrimPrefix(actual, "directory=")
	if unquoted, err := strconv.Unquote(value); err == nil {
		return unquoted
	}
	return value
}

func parseBudgetRuneBytePair(fact string) (runes, bytesCount int, ok bool) {
	parts := strings.Split(fact, ",")
	if len(parts) != 2 {
		return 0, 0, false
	}
	var gotR, gotB bool
	for _, part := range parts {
		key, raw, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return 0, 0, false
		}
		num, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return 0, 0, false
		}
		switch key {
		case "max_runes", "actual_runes":
			runes, gotR = num, true
		case "max_bytes", "actual_bytes":
			bytesCount, gotB = num, true
		}
	}
	return runes, bytesCount, gotR && gotB
}

// Package authoringcontract assembles the deterministic, Locale-bound model
// instructions for Volumes authoring from formal Meta dictionaries and current
// machine contracts. It never changes, completes, or substitutes Meta bytes.
package authoringcontract

import (
	"fmt"
	"sort"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

// ParsedMeta is the immutable formal Meta input used by the assembler.
type ParsedMeta struct {
	Raw            []byte
	Dictionaries   map[string]*index.TagDict
	SQuotaContract string
}

// MachineFacts contains the current non-semantic write contract. Callers pass
// it explicitly so tests and every runtime surface exercise the same assembly.
type MachineFacts struct {
	TagForm                 string
	CodeIdentityExample     string
	DatabaseIdentityExample string
	RelationSeparator       string
	NoRelation              string
	FRASLimits              machinecontract.FRASV2Limits
}

// Input contains every authority needed to assemble affected-domain guidance.
type Input struct {
	Meta    ParsedMeta
	Domains []string
	Machine MachineFacts
	Locale  string
}

// Output maps only onto existing Guide/Maintain fields.
type Output struct {
	AuthoringMeta string
	Instructions  []string
	Examples      map[string]string
}

// CurrentMachineFacts returns the single compiled FRAS, Tag, and relation
// contract used by both Guide and Maintain.
func CurrentMachineFacts() MachineFacts {
	return MachineFacts{
		TagForm:                 "compact A+B+C+[D]+E",
		CodeIdentityExample:     "code:path/to/file.go",
		DatabaseIdentityExample: "database://source/namespace/table",
		RelationSeparator:       ",",
		NoRelation:              "-",
		FRASLimits:              machinecontract.ObjectFRASV2Limits(),
	}
}

// ParseMeta binds the exact formal bytes to complete affected-domain
// dictionaries. Missing or conflicting dictionaries fail closed.
func ParseMeta(raw []byte, domains []string) (ParsedMeta, error) {
	parsed := ParsedMeta{
		Raw: append([]byte{}, raw...), Dictionaries: map[string]*index.TagDict{},
		SQuotaContract: index.EffectiveSQuotaContract(string(raw)),
	}
	for _, domain := range orderedDomains(domains) {
		dictionary := index.ExtractScopedTagDict(string(raw), domain)
		if dictionary == nil || !dictionary.HasObjectContract() {
			problems := []string{"dictionary=missing"}
			if dictionary != nil {
				problems = dictionary.ObjectContractProblems()
			}
			return ParsedMeta{}, fmt.Errorf("meta_tag_dictionary_invalid: domain=%s; %s", domain, strings.Join(problems, ","))
		}
		parsed.Dictionaries[domain] = dictionary
	}
	return parsed, nil
}

// Build is the shared runtime entry point used by Guide and Maintain.
func Build(metaRaw []byte, domains []string, locale string) (Output, error) {
	return BuildWithBudget(metaRaw, domains, locale, nil)
}

// BuildWithBudget adds the importance-based limits enforced alongside the
// FRAS rune limits. R states both effective runes and UTF-8 bytes from the
// shared cognitionbudget projection, and S states effective estimated tokens.
func BuildWithBudget(metaRaw []byte, domains []string, locale string, policy *cognitionbudget.Policy) (Output, error) {
	parsed, err := ParseMeta(metaRaw, domains)
	if err != nil {
		return Output{}, err
	}
	output, err := Assemble(Input{Meta: parsed, Domains: domains, Machine: CurrentMachineFacts(), Locale: locale})
	if err != nil || policy == nil || policy.Mode != machinecontract.BudgetModeEnforce {
		return output, err
	}
	normalized, normalizeErr := cognitionbudget.Normalize(*policy)
	if normalizeErr != nil {
		return output, nil
	}
	if normalized.IsV2() {
		effective, effErr := cognitionbudget.EffectiveFieldLimits(normalized, nil)
		if effErr != nil {
			return output, nil
		}
		limits := machinecontract.ObjectFRASV2Limits()
		table := formatUnifiedFieldLimits(effective, locale)
		line, messageErr := textassets.Message(locale, "volumes.authoring.unified_budget",
			table, limits.AMaxRunes, limits.AMaxItems, limits.RMaxItems)
		if messageErr != nil {
			return Output{}, messageErr
		}
		output.Instructions = append(output.Instructions, line)
		return output, nil
	}
	rBands := cognitionbudget.EffectiveRFieldBands(normalized.R)
	sBands := cognitionbudget.EffectiveSFieldBands(normalized.S, index.ExtractSQuotaThresholds(string(metaRaw)))
	for _, limit := range []struct{ key, bands string }{
		{"volumes.authoring.r_budget", formatEffectiveRBands(rBands, locale)},
		{"volumes.authoring.s_budget", formatBudgetBands(sBands)},
	} {
		line, messageErr := textassets.Message(locale, limit.key, limit.bands)
		if messageErr != nil {
			return Output{}, messageErr
		}
		output.Instructions = append(output.Instructions, line)
	}
	return output, nil
}

func formatUnifiedFieldLimits(limits cognitionbudget.EffectiveLimits, locale string) string {
	fieldSep := "; "
	if locale == textassets.LegacyLocale {
		fieldSep = "；"
	}
	return strings.Join([]string{
		"F: " + formatFieldLimitBands(limits.F, locale),
		"R: " + formatFieldLimitBands(limits.R, locale),
		"S: " + formatFieldLimitBands(limits.S, locale),
	}, fieldSep)
}

func formatFieldLimitBands(bands []cognitionbudget.FieldLimitBand, locale string) string {
	sep, format := ", ", "%s<=%d runes/%d bytes"
	if locale == textassets.LegacyLocale {
		sep, format = "、", "%s<=%d字/%d字节"
	}
	parts := make([]string, 0, len(bands))
	for _, current := range bands {
		label := fmt.Sprintf("C%d", current.MaxC)
		if current.MinC != current.MaxC {
			label += fmt.Sprintf("-%d", current.MinC)
		}
		parts = append(parts, fmt.Sprintf(format, label, current.MaxRunes, current.MaxBytes))
	}
	return strings.Join(parts, sep)
}

// formatEffectiveRBands renders effective R rune and byte ceilings in
// descending C order from the shared cognitionbudget projection.
func formatEffectiveRBands(bands []cognitionbudget.EffectiveRFieldBand, locale string) string {
	type span struct{ high, low, runes, bytes int }
	spans := []span{}
	for _, current := range bands {
		if last := len(spans) - 1; last >= 0 &&
			spans[last].runes == current.MaxRunes &&
			spans[last].bytes == current.MaxBytes &&
			spans[last].low == current.MaxC+1 {
			spans[last].low = current.MinC
			continue
		}
		spans = append(spans, span{high: current.MaxC, low: current.MinC, runes: current.MaxRunes, bytes: current.MaxBytes})
	}
	sep, format := ", ", "%s<=%d runes/%d bytes"
	if locale == textassets.LegacyLocale {
		sep, format = "、", "%s<=%d字/%d字节"
	}
	parts := make([]string, 0, len(spans))
	for _, current := range spans {
		label := fmt.Sprintf("C%d", current.high)
		if current.low != current.high {
			label += fmt.Sprintf("-%d", current.low)
		}
		parts = append(parts, fmt.Sprintf(format, label, current.runes, current.bytes))
	}
	return strings.Join(parts, sep)
}

// formatBudgetBands lists the token ceilings in descending C order, merging
// adjacent bands with the same ceiling.
func formatBudgetBands(bands []cognitionbudget.FieldBand) string {
	type span struct{ high, low, limit int }
	spans := []span{}
	for importance := 9; importance >= 1; importance-- {
		band, found := cognitionbudget.LimitFor(bands, importance)
		if !found {
			continue
		}
		limit := band.MaxTokens
		if last := len(spans) - 1; last >= 0 && spans[last].limit == limit && spans[last].low == importance+1 {
			spans[last].low = importance
			continue
		}
		spans = append(spans, span{high: importance, low: importance, limit: limit})
	}
	parts := make([]string, 0, len(spans))
	for _, current := range spans {
		label := fmt.Sprintf("C%d", current.high)
		if current.low != current.high {
			label += fmt.Sprintf("-%d", current.low)
		}
		parts = append(parts, fmt.Sprintf("%s<=%d", label, current.limit))
	}
	return strings.Join(parts, " ")
}

// Assemble renders deterministic Code then Database instructions. The output
// carries the formal Meta bytes verbatim and validates every concrete example
// through the formal object parser, FRAS validator, and current dictionary.
func Assemble(input Input) (Output, error) {
	if !textassets.IsOfficialLocale(input.Locale) {
		return Output{}, fmt.Errorf("authoring_contract_locale_invalid: %s", input.Locale)
	}
	output := Output{AuthoringMeta: string(input.Meta.Raw), Instructions: []string{}, Examples: map[string]string{}}
	metaInstruction, err := textassets.Message(input.Locale, "volumes.authoring.meta")
	if err != nil {
		return Output{}, err
	}
	output.Instructions = append(output.Instructions, metaInstruction)
	batchInstruction, err := textassets.Message(input.Locale, "volumes.authoring.batch_identity")
	if err != nil {
		return Output{}, err
	}
	output.Instructions = append(output.Instructions, batchInstruction)
	transportInstruction, err := textassets.Message(input.Locale, "volumes.authoring.transport")
	if err != nil {
		return Output{}, err
	}
	output.Instructions = append(output.Instructions, transportInstruction)
	// The project Locale is prospective: it binds every candidate this contract
	// produces and leaves the Entries already in the Volumes as they were
	// written. Said here, in the contract itself, so a model never reads an
	// older Entry in the other official language as drift to rewrite.
	localeInstruction, err := textassets.Message(input.Locale, "volumes.authoring.locale", input.Locale)
	if err != nil {
		return Output{}, err
	}
	output.Instructions = append(output.Instructions, localeInstruction)
	for _, domain := range orderedDomains(input.Domains) {
		dictionary := input.Meta.Dictionaries[domain]
		if dictionary == nil || !dictionary.HasObjectContract() {
			return Output{}, fmt.Errorf("meta_tag_dictionary_invalid: domain=%s", domain)
		}
		tag, tagErr := calibrationTag(domain, dictionary)
		if tagErr != nil {
			return Output{}, fmt.Errorf("meta_tag_dictionary_invalid: domain=%s; %w", domain, tagErr)
		}
		contractKey := "volumes.authoring." + domain + ".contract"
		contract, messageErr := textassets.Message(input.Locale, contractKey,
			input.Machine.TagForm, dictionary.Contract(), input.Machine.FRASLimits.FMaxRunes,
			input.Machine.FRASLimits.RMaxRunes, input.Machine.FRASLimits.RMaxItems,
			input.Machine.FRASLimits.AMaxRunes, input.Machine.FRASLimits.AMaxItems,
			input.Meta.SQuotaContract, input.Machine.CodeIdentityExample,
			input.Machine.DatabaseIdentityExample, input.Machine.RelationSeparator,
			input.Machine.NoRelation,
		)
		if messageErr != nil {
			return Output{}, messageErr
		}
		output.Instructions = append(output.Instructions, contract)
		if domain == cognition.ScopeDatabase {
			rules, renderErr := textassets.RenderScalar(input.Locale, textassets.PromptDatabaseEntryAuthoring, nil)
			if renderErr != nil {
				return Output{}, renderErr
			}
			output.Instructions = append(output.Instructions, rules)
		}
		example, messageErr := textassets.Message(input.Locale, "volumes.authoring."+domain+".example", tag)
		if messageErr != nil {
			return Output{}, messageErr
		}
		if findings := cognition.ValidateVolumeAuthoringExample(domain, example, dictionary); len(findings) > 0 {
			return Output{}, fmt.Errorf("authoring_contract_example_invalid: domain=%s; rule_code=%s", domain, findings[0].RuleCode)
		}
		output.Examples[domain] = example
		output.Instructions = append(output.Instructions, example)
	}
	return output, nil
}

func orderedDomains(domains []string) []string {
	present := map[string]bool{}
	for _, domain := range domains {
		if domain == cognition.ScopeCode || domain == cognition.ScopeDatabase {
			present[domain] = true
		}
	}
	ordered := make([]string, 0, len(present))
	for _, domain := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
		if present[domain] {
			ordered = append(ordered, domain)
		}
	}
	return ordered
}

func calibrationTag(domain string, dictionary *index.TagDict) (string, error) {
	axis := func(values map[string]bool, preferred string) (string, error) {
		if values[preferred] {
			return preferred, nil
		}
		keys := make([]string, 0, len(values))
		for value := range values {
			keys = append(keys, value)
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			return "", fmt.Errorf("dictionary axis is empty")
		}
		return keys[0], nil
	}
	preferredA, preferredB := starterCalibrationSymbols(domain, dictionary)
	a, err := axis(dictionary.A, preferredA)
	if err != nil {
		return "", err
	}
	b, err := axis(dictionary.B, preferredB)
	if err != nil {
		return "", err
	}
	c, err := axis(dictionary.C, "7")
	if err != nil {
		return "", err
	}
	e, err := axis(dictionary.E, "T")
	if err != nil {
		return "", err
	}
	return a + b + c + e, nil
}

func starterCalibrationSymbols(domain string, dictionary *index.TagDict) (string, string) {
	definitionIs := func(axis, symbol string, expected ...string) bool {
		actual, ok := dictionary.Definition(axis, symbol)
		if !ok {
			return false
		}
		for _, value := range expected {
			if actual == value {
				return true
			}
		}
		return false
	}
	switch domain {
	case cognition.ScopeCode:
		if definitionIs("A", "E", "-EntryBoundary", "-入口边界") &&
			definitionIs("B", "G", "-CrossDomain", "-跨域通用") {
			return "E", "G"
		}
	case cognition.ScopeDatabase:
		if definitionIs("A", "E", "-EntityMaster", "-实体主表") &&
			definitionIs("B", "I", "-IdentityAccess", "-身份权限") {
			return "E", "I"
		}
	}
	return "", ""
}

package cognitionbudget

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

type EntryCost struct {
	Path        string `json:"path"`
	Importance  int    `json:"importance"`
	FTokens     int    `json:"f_tokens"`
	RTokens     int    `json:"r_tokens"`
	ATokens     int    `json:"a_tokens"`
	STokens     int    `json:"s_tokens"`
	TotalTokens int    `json:"entry_total_tokens"`
}

type Violation struct {
	Code        string `json:"code"`
	Path        string `json:"path,omitempty"`
	Field       string `json:"field,omitempty"`
	Importance  int    `json:"importance,omitempty"`
	Actual      int    `json:"actual_tokens"`
	Maximum     int    `json:"max_tokens"`
	Unit        string `json:"unit,omitempty"`
	ActualRunes int    `json:"actual_runes,omitempty"`
	MaxRunes    int    `json:"max_runes,omitempty"`
	ActualBytes int    `json:"actual_bytes,omitempty"`
	MaxBytes    int    `json:"max_bytes,omitempty"`
}

// SCoverageBand is the S-presence tally of one policy S band: how many Entries
// fall inside it and how many of those carry an S that is neither empty nor
// the explicit "-".
type SCoverageBand struct {
	MinC     int `json:"min_c"`
	MaxC     int `json:"max_c"`
	Entries  int `json:"entries"`
	SPresent int `json:"s_present"`
}

type Report struct {
	Version          string           `json:"version"`
	Mode             string           `json:"mode"`
	Status           string           `json:"budget_status"`
	WholeIndexTokens int              `json:"whole_index_tokens"`
	TargetTokens     int              `json:"target_tokens"`
	WarningTokens    int              `json:"warning_tokens"`
	MaxTokens        int              `json:"max_tokens"`
	HeaderTokens     int              `json:"header_tokens"`
	FTokens          int              `json:"f_tokens"`
	RTokens          int              `json:"r_tokens"`
	ATokens          int              `json:"a_tokens"`
	STokens          int              `json:"s_tokens"`
	StructureTokens  int              `json:"structure_tokens"`
	EntryCount       int              `json:"entry_count"`
	LargestEntries   []EntryCost      `json:"largest_entries"`
	LargestR         []EntryCost      `json:"largest_r"`
	LargestS         []EntryCost      `json:"largest_s"`
	Violations       []Violation      `json:"violations"`
	Policy           WholeIndexPolicy `json:"whole_index_policy"`
	// SCoverage tallies S presence per normalized policy S band, in band
	// order. The three high-importance figures are the headline the operator
	// hint reads: a real-repository build came back with S:- on most C7+
	// Entries and nothing in the product measured it. Nothing here gates.
	SCoverage                    []SCoverageBand `json:"s_coverage"`
	HighImportanceEntries        int             `json:"high_importance_entries"`
	HighImportanceSAbsent        int             `json:"high_importance_s_absent"`
	HighImportanceSAbsentPercent int             `json:"high_importance_s_absent_percent"`
}

// SCoverageTally accumulates S presence per policy S band and over
// high-importance Entries. Build feeds it every Entry of a Legacy index and
// volumegovernance feeds it every Code Volume object, so the two layouts can
// never disagree about what "has S" or "high importance" means.
type SCoverageTally struct {
	Bands                 []SCoverageBand
	HighImportanceEntries int
	HighImportanceSAbsent int
}

// NewSCoverageTally starts a tally with one empty band per policy S band, in
// the order the normalized policy lists them.
func NewSCoverageTally(sBands []FieldBand) *SCoverageTally {
	tally := &SCoverageTally{Bands: make([]SCoverageBand, 0, len(sBands))}
	for _, band := range sBands {
		tally.Bands = append(tally.Bands, SCoverageBand{MinC: band.MinC, MaxC: band.MaxC})
	}
	return tally
}

// NewSCoverageTallyForPolicy starts an S-coverage tally matching either a v1
// policy's S token bands or a v2 policy's unified S field limit bands.
func NewSCoverageTallyForPolicy(policy Policy) *SCoverageTally {
	if policy.IsV2() && policy.Fields != nil {
		tally := &SCoverageTally{Bands: make([]SCoverageBand, 0, len(policy.Fields.S))}
		for _, band := range policy.Fields.S {
			tally.Bands = append(tally.Bands, SCoverageBand{MinC: band.MinC, MaxC: band.MaxC})
		}
		return tally
	}
	return NewSCoverageTally(policy.S)
}

// Add counts one Entry. An Entry whose C tag does not parse has importance 0,
// falls inside no band, and is never high importance, so it is counted nowhere.
func (t *SCoverageTally) Add(entry *index.Entry) {
	if t == nil || entry == nil {
		return
	}
	importance := entryImportance(entry)
	present := SPresent(entry.S)
	for position := range t.Bands {
		band := &t.Bands[position]
		if importance < band.MinC || importance > band.MaxC {
			continue
		}
		band.Entries++
		if present {
			band.SPresent++
		}
		break
	}
	if importance >= machinecontract.HighImportanceMinC {
		t.HighImportanceEntries++
		if !present {
			t.HighImportanceSAbsent++
		}
	}
}

// HighImportanceSAbsentPercent is the integer share of high-importance Entries
// without S, and 0 when there are none to measure.
func (t *SCoverageTally) HighImportanceSAbsentPercent() int {
	if t == nil || t.HighImportanceEntries == 0 {
		return 0
	}
	return t.HighImportanceSAbsent * 100 / t.HighImportanceEntries
}

// SPresent reports whether an S field carries content. The parser stores an
// authored "S:-" as the literal "-" and an Entry with no S segment as "".
func SPresent(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && s != "-"
}

// HighImportanceSAbsentHint is the one rule behind the operator hint in Check
// and Verify: at least one high-importance Entry exists and the absent share
// reached machinecontract.HighImportanceSAbsentHintPercent. It is a hint,
// never a gate; a repository authored by a model that looked and found
// nothing to record stays green.
func HighImportanceSAbsentHint(highImportanceEntries, absentPercent int) bool {
	return highImportanceEntries > 0 && absentPercent >= machinecontract.HighImportanceSAbsentHintPercent
}

// FormatSCoverageBands renders the per-band tally for a human line, such as
// "C1-4 12/30, C5-7 8/20, C8 4/9, C9 1/1".
func FormatSCoverageBands(bands []SCoverageBand) string {
	parts := make([]string, 0, len(bands))
	for _, band := range bands {
		label := fmt.Sprintf("C%d", band.MinC)
		if band.MaxC != band.MinC {
			label = fmt.Sprintf("C%d-%d", band.MinC, band.MaxC)
		}
		parts = append(parts, fmt.Sprintf("%s %d/%d", label, band.SPresent, band.Entries))
	}
	return strings.Join(parts, ", ")
}

type Validation struct {
	Version    string      `json:"version"`
	Allowed    bool        `json:"allowed"`
	Mode       string      `json:"mode"`
	Report     Report      `json:"report"`
	Violations []Violation `json:"violations"`
}

type Projection struct {
	Version                   string      `json:"version"`
	Allowed                   bool        `json:"allowed"`
	Mode                      string      `json:"mode"`
	CurrentTokens             int         `json:"current_tokens"`
	ProjectedWholeIndexTokens int         `json:"projected_whole_index_tokens"`
	TargetTokens              int         `json:"target_tokens"`
	WarningTokens             int         `json:"warning_tokens"`
	MaxTokens                 int         `json:"max_tokens"`
	BatchDeltaTokens          int         `json:"batch_delta_tokens"`
	LargestR                  []EntryCost `json:"largest_r"`
	LargestS                  []EntryCost `json:"largest_s"`
	LargestEntries            []EntryCost `json:"largest_entries"`
	SuggestedCompression      []EntryCost `json:"suggested_compression"`
	Violations                []Violation `json:"violations"`
}

func EstimateTokens(data []byte) int { return EstimateTokensOfSize(len(data)) }

// EstimateTokensOfSize is the same estimate for a byte count the caller already
// has, so a caller summing several assets never has to restate the formula.
func EstimateTokensOfSize(byteCount int) int { return byteCount / 3 }

// EffectiveRFieldBand is the effective R limit for one merged C range,
// combining the FRAS v2 hard rune cap with the enforced token/byte budget.
type EffectiveRFieldBand struct {
	MinC         int
	MaxC         int
	TargetTokens int
	MaxTokens    int
	MaxRunes     int
	MaxBytes     int
}

// RFieldMaxTokens is the enforced R hard limit in estimated tokens for one
// policy band. Display projections and budget validation both read this helper.
func RFieldMaxTokens(band FieldBand) int {
	return band.MaxTokens
}

// RFieldLimits returns the effective R ceilings enforced for one policy band:
// estimated tokens (bytes/3 rounded down), Unicode runes (capped by the FRAS v2
// hard rune limit and by maxBytes since every UTF-8 rune is at least 1 byte),
// and UTF-8 bytes (maxTokens*3 + 2, saturated at the UTF-8 byte maximum of the
// FRAS v2 rune ceiling so large configured token limits never overflow int).
func RFieldLimits(band FieldBand) (maxTokens, maxRunes, maxBytes int) {
	maxTokens = RFieldMaxTokens(band)
	if maxTokens <= 0 {
		return 0, 0, 0
	}
	maxRunes = machinecontract.ObjectFRASV2RMaxRunes
	maxPossibleBytes := maxRunes * utf8.UTFMax
	if maxTokens > (maxPossibleBytes-2)/3 {
		maxBytes = maxPossibleBytes
	} else {
		maxBytes = maxTokens*3 + 2
	}
	if maxBytes < maxRunes {
		maxRunes = maxBytes
	}
	return maxTokens, maxRunes, maxBytes
}

// EffectiveRFieldBands projects the validator's effective R rune and byte
// ceilings for display in descending C order, merging adjacent bands with the
// same effective limits.
func EffectiveRFieldBands(bands []FieldBand) []EffectiveRFieldBand {
	effective := []EffectiveRFieldBand{}
	for importance := 9; importance >= 1; importance-- {
		band, found := LimitFor(bands, importance)
		if !found {
			continue
		}
		maxTokens, maxRunes, maxBytes := RFieldLimits(band)
		last := len(effective) - 1
		if last >= 0 && effective[last].MinC == importance+1 &&
			effective[last].MaxTokens == maxTokens &&
			effective[last].MaxRunes == maxRunes &&
			effective[last].MaxBytes == maxBytes &&
			effective[last].TargetTokens == band.TargetTokens {
			effective[last].MinC = importance
			continue
		}
		effective = append(effective, EffectiveRFieldBand{
			MinC:         importance,
			MaxC:         importance,
			TargetTokens: band.TargetTokens,
			MaxTokens:    maxTokens,
			MaxRunes:     maxRunes,
			MaxBytes:     maxBytes,
		})
	}
	return effective
}

// SFieldMaxTokens is the S hard limit in tokens for one importance level. The
// band never sits below the Meta S quota: the authoring contract states that
// quota in runes, one CJK rune is three bytes and therefore one token, so a
// band below the quota rejected Entries the contract permitted at ~40% of the
// declared length (#146). A four-byte rune can still reach the token ceiling
// first. quota may be nil: the machine default is the floor the error-level
// rune gate applies anyway (index.LimitForC).
func SFieldMaxTokens(band FieldBand, importance int, quota *index.SQuotaThresholds) int {
	limit, _ := quota.LimitForC(importance)
	if band.MaxTokens > limit {
		return band.MaxTokens
	}
	return limit
}

// EffectiveSFieldBands projects the validator's S token ceilings for display.
// A Meta quota can split a policy band, while its advisory target still applies.
func EffectiveSFieldBands(bands []FieldBand, quota *index.SQuotaThresholds) []FieldBand {
	effective := []FieldBand{}
	for importance := 9; importance >= 1; importance-- {
		band, found := LimitFor(bands, importance)
		if !found {
			continue
		}
		band.MaxTokens = SFieldMaxTokens(band, importance, quota)
		last := len(effective) - 1
		if last >= 0 && effective[last].MinC == importance+1 &&
			effective[last].MaxTokens == band.MaxTokens && effective[last].TargetTokens == band.TargetTokens {
			effective[last].MinC = importance
			continue
		}
		band.MinC, band.MaxC = importance, importance
		effective = append(effective, band)
	}
	return effective
}

// EffectiveLimits is the single unified projection of per-field C-banded
// ceilings consumed by validators, authoring contracts, optimization ranking,
// and Scope Change comparisons. Under v2 it reads policy.Fields directly and
// ignores Meta #S quota; under v1 it preserves the legacy merged v1 rules.
type EffectiveLimits struct {
	Version string
	F       []FieldLimitBand
	R       []FieldLimitBand
	S       []FieldLimitBand
}

// EffectiveFieldLimits projects policy into descending C-order rune/byte bands
// for F, R, and S. quota is consulted only for v1 policies.
func EffectiveFieldLimits(policy Policy, quota *index.SQuotaThresholds) (EffectiveLimits, error) {
	normalized, err := Normalize(policy)
	if err != nil {
		return EffectiveLimits{}, err
	}
	if normalized.IsV2() {
		return EffectiveLimits{
			Version: normalized.Version,
			F:       mergeDescendingFieldBands(normalized.Fields.F),
			R:       mergeDescendingFieldBands(normalized.Fields.R),
			S:       mergeDescendingFieldBands(normalized.Fields.S),
		}, nil
	}
	fMax := machinecontract.ObjectFRASV2FMaxRunes
	fBands := []FieldLimitBand{{MinC: 1, MaxC: 9, MaxRunes: fMax, MaxBytes: fMax * utf8.UTFMax}}
	rEffective := EffectiveRFieldBands(normalized.R)
	rBands := make([]FieldLimitBand, 0, len(rEffective))
	for _, band := range rEffective {
		targetBytes := band.TargetTokens * 3
		if targetBytes > band.MaxBytes {
			targetBytes = band.MaxBytes
		}
		rBands = append(rBands, FieldLimitBand{
			MinC:        band.MinC,
			MaxC:        band.MaxC,
			MaxRunes:    band.MaxRunes,
			MaxBytes:    band.MaxBytes,
			TargetBytes: targetBytes,
		})
	}
	sRaw := make([]FieldLimitBand, 0, 9)
	for importance := 9; importance >= 1; importance-- {
		band, ok := LimitFor(normalized.S, importance)
		if !ok {
			continue
		}
		maxRunes, _ := quota.LimitForC(importance)
		maxTokens := SFieldMaxTokens(band, importance, quota)
		maxBytes := tokensToMaxBytes(maxTokens)
		targetBytes := band.TargetTokens * 3
		if targetBytes > maxBytes {
			targetBytes = maxBytes
		}
		sRaw = append(sRaw, FieldLimitBand{
			MinC:        importance,
			MaxC:        importance,
			MaxRunes:    maxRunes,
			MaxBytes:    maxBytes,
			TargetBytes: targetBytes,
		})
	}
	return EffectiveLimits{
		Version: normalized.Version,
		F:       fBands,
		R:       rBands,
		S:       mergeDescendingFieldBands(sRaw),
	}, nil
}

func tokensToMaxBytes(maxTokens int) int {
	if maxTokens <= 0 {
		return 0
	}
	const maxSafeTokens = (1<<30 - 2) / 3
	if maxTokens > maxSafeTokens {
		return maxSafeTokens*3 + 2
	}
	return maxTokens*3 + 2
}

func mergeDescendingFieldBands(bands []FieldLimitBand) []FieldLimitBand {
	effective := []FieldLimitBand{}
	for importance := 9; importance >= 1; importance-- {
		band, found := LimitForFieldBand(bands, importance)
		if !found {
			continue
		}
		last := len(effective) - 1
		if last >= 0 && effective[last].MinC == importance+1 &&
			effective[last].MaxRunes == band.MaxRunes &&
			effective[last].MaxBytes == band.MaxBytes &&
			effective[last].TargetBytes == band.TargetBytes {
			effective[last].MinC = importance
			continue
		}
		effective = append(effective, FieldLimitBand{
			MinC:        importance,
			MaxC:        importance,
			MaxRunes:    band.MaxRunes,
			MaxBytes:    band.MaxBytes,
			TargetBytes: band.TargetBytes,
		})
	}
	return effective
}

// Build measures raw as one cognition asset. A Legacy index carries its S quota
// declaration in the header it starts with; a Code Volume carries none, and the
// Meta-declared quota reaches the S hard limit through BuildWithSQuota.
func Build(repositoryRoot string, raw []byte, policy Policy) (*Report, error) {
	return BuildWithSQuota(repositoryRoot, raw, policy, index.ExtractSQuotaThresholds(string(raw)))
}

// BuildWithSQuota is Build with the S quota declaration of the Meta or header
// that governs raw, so the S hard limit is the same one the rune gate applies.
func BuildWithSQuota(repositoryRoot string, raw []byte, policy Policy, quota *index.SQuotaThresholds) (*Report, error) {
	normalized, err := Normalize(policy)
	if err != nil {
		return nil, err
	}
	doc, warnings := index.Parse(string(raw))
	if len(warnings) != 0 {
		return nil, fmt.Errorf("cognition_budget_index_parse_warnings: %d", len(warnings))
	}
	index.ResolveRelPaths(doc, repositoryRoot)
	report := &Report{Version: machinecontract.CognitionBudgetReportV1, Mode: normalized.Mode,
		WholeIndexTokens: EstimateTokens(raw), TargetTokens: normalized.WholeIndex.TargetTokens,
		WarningTokens: normalized.WholeIndex.WarningTokens, MaxTokens: normalized.WholeIndex.MaxTokens,
		Policy: normalized.WholeIndex, LargestEntries: []EntryCost{}, LargestR: []EntryCost{}, LargestS: []EntryCost{}, Violations: []Violation{}}
	headerBytes := 0
	if len(doc.Sections) > 0 {
		lines := strings.Split(string(raw), "\n")
		for lineIndex := 0; lineIndex < doc.Sections[0].StartLine-1 && lineIndex < len(lines); lineIndex++ {
			headerBytes += len([]byte(lines[lineIndex])) + 1
		}
	} else {
		headerBytes = len(raw)
	}
	report.HeaderTokens = headerBytes / 3
	entries := []EntryCost{}
	coverage := NewSCoverageTallyForPolicy(normalized)
	for _, section := range doc.Sections {
		for _, entry := range section.Entries {
			importance := entryImportance(entry)
			cost := EntryCost{Path: entry.RelPath, Importance: importance, FTokens: len([]byte(entry.F)) / 3,
				RTokens: len([]byte(entry.R)) / 3, ATokens: len([]byte(entry.Api)) / 3, STokens: len([]byte(entry.S)) / 3,
				TotalTokens: len([]byte(entry.FullLine)) / 3}
			entries = append(entries, cost)
			coverage.Add(entry)
			report.FTokens += cost.FTokens
			report.RTokens += cost.RTokens
			report.ATokens += cost.ATokens
			report.STokens += cost.STokens
			for _, violation := range validateEntryFields(entry, normalized, quota) {
				violation.Path = cost.Path
				report.Violations = append(report.Violations, violation)
			}
		}
	}
	report.EntryCount = len(entries)
	report.SCoverage = coverage.Bands
	report.HighImportanceEntries = coverage.HighImportanceEntries
	report.HighImportanceSAbsent = coverage.HighImportanceSAbsent
	report.HighImportanceSAbsentPercent = coverage.HighImportanceSAbsentPercent()
	report.StructureTokens = report.WholeIndexTokens - report.HeaderTokens - report.FTokens - report.RTokens - report.ATokens - report.STokens
	if report.StructureTokens < 0 {
		report.StructureTokens = 0
	}
	report.LargestEntries = topEntries(entries, func(value EntryCost) int { return value.TotalTokens })
	report.LargestR = topEntries(entries, func(value EntryCost) int { return value.RTokens })
	report.LargestS = topEntries(entries, func(value EntryCost) int { return value.STokens })
	// The Whole-Index target, warning and maximum only name the status: an index
	// may be read outside an Agent's context window, so its size alone is never a
	// violation and never refuses a write. The R and S bands remain the gates.
	report.Status = statusFor(report.WholeIndexTokens, normalized.WholeIndex)
	sort.Slice(report.Violations, func(i, j int) bool {
		left, right := report.Violations[i], report.Violations[j]
		if left.Path != right.Path {
			return left.Path < right.Path
		}
		return left.Field < right.Field
	})
	return report, nil
}

// RebindWholeIndexTokens replaces the Whole-Index total with a figure measured
// over a complete multi-asset Volumes v1 set, and recomputes everything derived
// from it.
//
// Build measures one asset, which is correct for a Legacy single-file index and
// wrong for Volumes v1: there cfg.IndexPath is the Root pointer, a few hundred
// bytes that name the other assets. A report built over it announces a
// Whole-Index of about a hundred tokens and no Entries at all, which is what
// `aoci scope status` reported on a real 58166-token repository — the one command
// every blocked budget path hands the operator.
//
// Callers Build over the object Volume so the per-field costs and per-Entry
// violations are real, then rebind the total. The difference between the total
// and the measured fields lands in StructureTokens, which is exactly what the
// Root and Meta assets are.
func (r *Report) RebindWholeIndexTokens(tokens int, policy Policy) error {
	normalized, err := Normalize(policy)
	if err != nil {
		return err
	}
	r.WholeIndexTokens = tokens
	r.StructureTokens = tokens - r.HeaderTokens - r.FTokens - r.RTokens - r.ATokens - r.STokens
	if r.StructureTokens < 0 {
		r.StructureTokens = 0
	}
	r.Status = statusFor(tokens, normalized.WholeIndex)
	return nil
}

func Validate(repositoryRoot string, raw []byte, policy Policy) (*Validation, error) {
	report, err := Build(repositoryRoot, raw, policy)
	if err != nil {
		return nil, err
	}
	allowed := report.Mode != machinecontract.BudgetModeEnforce || len(report.Violations) == 0
	return &Validation{Version: machinecontract.CognitionBudgetValidationV1, Allowed: allowed, Mode: report.Mode,
		Report: *report, Violations: append([]Violation{}, report.Violations...)}, nil
}

func ValidateProjected(repositoryRoot string, current, projected []byte, policy Policy) (*Projection, error) {
	currentReport, err := Build(repositoryRoot, current, policy)
	if err != nil {
		return nil, err
	}
	projectedReport, err := Build(repositoryRoot, projected, policy)
	if err != nil {
		return nil, err
	}
	// T1-11: Index every entry in the projected document (not just Top-10
	// LargestEntries/LargestR/LargestS) so violating entries outside the top 10
	// and F-field violations are always represented in SuggestedCompression.
	costByPath := map[string]EntryCost{}
	if doc, _ := index.Parse(string(projected)); doc != nil {
		index.ResolveRelPaths(doc, repositoryRoot)
		for _, section := range doc.Sections {
			for _, entry := range section.Entries {
				cost := EntryCost{
					Path:        entry.RelPath,
					Importance:  entryImportance(entry),
					FTokens:     len([]byte(entry.F)) / 3,
					RTokens:     len([]byte(entry.R)) / 3,
					ATokens:     len([]byte(entry.Api)) / 3,
					STokens:     len([]byte(entry.S)) / 3,
					TotalTokens: len([]byte(entry.FullLine)) / 3,
				}
				costByPath[cost.Path] = cost
			}
		}
	}
	suggested := []EntryCost{}
	seen := map[string]bool{}
	for _, violation := range projectedReport.Violations {
		if violation.Path == "" || seen[violation.Path] {
			continue
		}
		if entry, ok := costByPath[violation.Path]; ok {
			suggested = append(suggested, entry)
			seen[entry.Path] = true
		}
	}
	for _, entry := range projectedReport.LargestEntries {
		if len(suggested) >= 10 {
			break
		}
		if !seen[entry.Path] {
			suggested = append(suggested, entry)
			seen[entry.Path] = true
		}
	}
	return &Projection{Version: machinecontract.CognitionBudgetValidationV1, Mode: projectedReport.Mode,
		Allowed:       projectedReport.Mode != machinecontract.BudgetModeEnforce || len(projectedReport.Violations) == 0,
		CurrentTokens: currentReport.WholeIndexTokens, ProjectedWholeIndexTokens: projectedReport.WholeIndexTokens,
		TargetTokens: projectedReport.TargetTokens, WarningTokens: projectedReport.WarningTokens, MaxTokens: projectedReport.MaxTokens,
		BatchDeltaTokens: projectedReport.WholeIndexTokens - currentReport.WholeIndexTokens,
		LargestR:         projectedReport.LargestR, LargestS: projectedReport.LargestS, LargestEntries: projectedReport.LargestEntries,
		SuggestedCompression: suggested, Violations: append([]Violation{}, projectedReport.Violations...)}, nil
}

// ValidateEntry checks one Entry line against the R band and the S hard limit
// under the machine-default S quota; ValidateEntryWithSQuota takes the quota
// the governing Meta or header declares.
func ValidateEntry(line string, policy Policy) []Violation {
	return ValidateEntryWithSQuota(line, policy, nil)
}

func ValidateEntryWithSQuota(line string, policy Policy, quota *index.SQuotaThresholds) []Violation {
	normalized, err := Normalize(policy)
	if err != nil {
		return []Violation{{Code: "cognition_budget_policy_invalid"}}
	}
	entry, ok := index.ParseEntryLine(line, 1)
	if !ok {
		return []Violation{}
	}
	return validateEntryFields(entry, normalized, quota)
}

func validateEntryFields(entry *index.Entry, normalized Policy, quota *index.SQuotaThresholds) []Violation {
	importance := entryImportance(entry)
	result := []Violation{}
	if normalized.IsV2() {
		for _, item := range []struct {
			name, value string
			bands       []FieldLimitBand
		}{
			{"F", entry.F, normalized.Fields.F},
			{"R", entry.R, normalized.Fields.R},
			{"S", entry.S, normalized.Fields.S},
		} {
			band, found := LimitForFieldBand(item.bands, importance)
			if !found {
				continue
			}
			actualRunes := utf8.RuneCountInString(item.value)
			actualBytes := len([]byte(item.value))
			overRunes := actualRunes > band.MaxRunes
			overBytes := actualBytes > band.MaxBytes
			if !overRunes && !overBytes {
				continue
			}
			unit := "runes"
			if overRunes && overBytes {
				unit = "runes_and_bytes"
			} else if overBytes {
				unit = "bytes"
			}
			result = append(result, Violation{
				Code:        "entry_field_budget_exceeded",
				Field:       item.name,
				Importance:  importance,
				Actual:      actualBytes / 3,
				Maximum:     band.MaxBytes / 3,
				Unit:        unit,
				ActualRunes: actualRunes,
				MaxRunes:    band.MaxRunes,
				ActualBytes: actualBytes,
				MaxBytes:    band.MaxBytes,
			})
		}
		return result
	}
	for _, item := range []struct {
		name, value string
		bands       []FieldBand
	}{{"R", entry.R, normalized.R}, {"S", entry.S, normalized.S}} {
		actual := len([]byte(item.value)) / 3
		band, found := LimitFor(item.bands, importance)
		if !found {
			continue
		}
		limit := RFieldMaxTokens(band)
		if item.name == "S" {
			limit = SFieldMaxTokens(band, importance, quota)
		}
		if actual > limit {
			result = append(result, Violation{Code: "entry_field_budget_exceeded", Field: item.name, Importance: importance, Actual: actual, Maximum: limit})
		}
	}
	return result
}

func entryImportance(entry *index.Entry) int {
	if entry == nil {
		return 0
	}
	value := entry.TagsParsed["C"]
	importance, err := strconv.Atoi(value)
	if err != nil || importance < 1 || importance > 9 {
		return 0
	}
	return importance
}

func topEntries(entries []EntryCost, score func(EntryCost) int) []EntryCost {
	values := append([]EntryCost{}, entries...)
	sort.Slice(values, func(i, j int) bool {
		left, right := score(values[i]), score(values[j])
		if left != right {
			return left > right
		}
		return values[i].Path < values[j].Path
	})
	if len(values) > 10 {
		values = values[:10]
	}
	return values
}

func statusFor(tokens int, policy WholeIndexPolicy) string {
	switch {
	case tokens > policy.MaxTokens:
		return machinecontract.BudgetStatusExceeded
	case tokens >= policy.WarningTokens:
		return machinecontract.BudgetStatusWarning
	case tokens > policy.TargetTokens:
		return machinecontract.BudgetStatusNearBudget
	default:
		return machinecontract.BudgetStatusHealthy
	}
}

func Summary(report *Report) string {
	if report == nil {
		return ""
	}
	return fmt.Sprintf("whole_index=%d target=%d warning=%d max=%d status=%s | S coverage: C%d+ %d/%d have S",
		report.WholeIndexTokens, report.TargetTokens, report.WarningTokens, report.MaxTokens, report.Status,
		machinecontract.HighImportanceMinC, report.HighImportanceEntries-report.HighImportanceSAbsent, report.HighImportanceEntries)
}

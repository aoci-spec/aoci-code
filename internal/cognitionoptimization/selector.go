// Package cognitionoptimization provides deterministic, semantics-free
// selection and progress primitives for explicitly requested cognition
// optimization. It measures existing model-authored entries, but never creates,
// truncates, retags, or rewrites F/R/A/S content.
package cognitionoptimization

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// MaxBatchEntries is the existing AOCI entry-update transaction boundary.
const MaxBatchEntries = 200

// AlignedEntry is one complete, current Code cognition entry supplied by the
// caller after ordinary governance has proved it aligned with its source.
// Selection deliberately does not attempt to reproduce Baseline alignment.
type AlignedEntry struct {
	ObjectRef     string `json:"object_ref"`
	Path          string `json:"path"`
	SourceSHA256  string `json:"source_sha256"`
	ExistingEntry string `json:"existing_entry"`
	// EScaleMismatch is set by the caller when the Entry's E scale letter
	// contradicts the source line count under the Meta thresholds; the
	// selector only ranks it, after S absence and before importance.
	EScaleMismatch bool `json:"e_scale_mismatch,omitempty"`
}

// EntryCost uses the same deterministic byte/3 estimate as cognitionbudget.
type EntryCost struct {
	FTokens     int `json:"f_tokens"`
	RTokens     int `json:"r_tokens"`
	ATokens     int `json:"a_tokens"`
	STokens     int `json:"s_tokens"`
	TotalTokens int `json:"total_tokens"`
}

// Candidate contains only measurements and the unchanged current Entry. It is
// safe transport for a model review, not authored cognition.
type Candidate struct {
	AlignedEntry
	Importance               int       `json:"importance"`
	Cost                     EntryCost `json:"cost"`
	RTargetTokens            int       `json:"r_target_tokens"`
	RMaxTokens               int       `json:"r_max_tokens"`
	STargetTokens            int       `json:"s_target_tokens"`
	SMaxTokens               int       `json:"s_max_tokens"`
	TargetOverageTokens      int       `json:"target_overage_tokens"`
	MaxOverageTokens         int       `json:"max_overage_tokens"`
	TargetPressureBasisPoint int64     `json:"target_pressure_basis_points"`
	MaxPressureBasisPoint    int64     `json:"max_pressure_basis_points"`
	// SAbsentHighImportance marks a C>=HighImportanceMinC Entry whose S is "-".
	// It is a structural fact read off the Entry, not a judgement that an S is
	// owed: the model reviewing the candidate may return it unchanged. Budget
	// pressure still outranks it, so an over-budget Entry is reviewed first.
	SAbsentHighImportance bool `json:"s_absent_high_importance"`
	// EScaleMismatchFact repeats the aligned entry's E scale fact on the wire
	// so a host sees why the candidate ranked where it did.
	EScaleMismatchFact bool `json:"e_scale_mismatch,omitempty"`
}

// SelectOptions optionally restricts optimization to exact canonical Code
// object identities. MaxEntries defaults to MaxBatchEntries and may not exceed
// it. Explicit ObjectRefs select membership; their input order is not priority.
type SelectOptions struct {
	ObjectRefs []string `json:"object_refs,omitempty"`
	Filter     string   `json:"filter,omitempty"`
	MaxEntries int      `json:"max_entries,omitempty"`
	// SQuota is the Meta's S quota declaration; it floors the S maximum the
	// model is told and never enters the checkpoint or the plan identity.
	SQuota *index.SQuotaThresholds `json:"-"`
}

// Selection is one bounded model-review batch plus the stable ordered tail.
type Selection struct {
	TotalTargets        int         `json:"total_targets"`
	Batch               []Candidate `json:"batch"`
	RemainingObjectRefs []string    `json:"remaining_object_refs"`
}

// Select measures and deterministically orders complete aligned Code entries.
// Entries exceeding their current C-band max come first, then entries exceeding
// target, then C>=HighImportanceMinC entries whose S is "-" (a review signal
// read off the Entry, never a verdict), followed by higher-C and larger
// entries. ObjectRef is the final stable
// tie-breaker. No entry text is synthesized or modified.
func Select(entries []AlignedEntry, policy cognitionbudget.Policy, options SelectOptions) (Selection, error) {
	normalized, err := cognitionbudget.Normalize(policy)
	if err != nil {
		return Selection{}, fmt.Errorf("normalize cognition budget: %w", err)
	}
	limit := options.MaxEntries
	if limit == 0 {
		limit = MaxBatchEntries
	}
	if limit < 1 || limit > MaxBatchEntries {
		return Selection{}, fmt.Errorf("optimization batch limit must be between 1 and %d", MaxBatchEntries)
	}
	filter := strings.TrimSpace(options.Filter)
	switch filter {
	case "", machinecontract.OptimizationFilterAll:
		filter = ""
	case machinecontract.OptimizationFilterEScaleMismatch:
	default:
		return Selection{}, fmt.Errorf("unsupported optimization filter %q", options.Filter)
	}

	explicit, err := normalizeExplicitRefs(options.ObjectRefs)
	if err != nil {
		return Selection{}, err
	}
	if filter != "" && len(explicit) != 0 {
		return Selection{}, fmt.Errorf("optimization filter %q cannot be combined with explicit object_refs", filter)
	}
	seen := make(map[string]bool, len(entries))
	foundExplicit := make(map[string]bool, len(explicit))
	candidates := make([]Candidate, 0, len(entries))
	for position, current := range entries {
		candidate, err := measureCandidate(current, normalized, options.SQuota)
		if err != nil {
			return Selection{}, fmt.Errorf("aligned entry %d: %w", position+1, err)
		}
		if seen[candidate.ObjectRef] {
			return Selection{}, fmt.Errorf("duplicate aligned object_ref %q", candidate.ObjectRef)
		}
		seen[candidate.ObjectRef] = true
		if filter == machinecontract.OptimizationFilterEScaleMismatch && !current.EScaleMismatch {
			continue
		}
		if len(explicit) != 0 {
			if !explicit[candidate.ObjectRef] {
				continue
			}
			foundExplicit[candidate.ObjectRef] = true
		}
		candidates = append(candidates, candidate)
	}
	if len(explicit) != len(foundExplicit) {
		missing := make([]string, 0, len(explicit)-len(foundExplicit))
		for objectRef := range explicit {
			if !foundExplicit[objectRef] {
				missing = append(missing, objectRef)
			}
		}
		sort.Strings(missing)
		return Selection{}, fmt.Errorf("explicit optimization object_ref not aligned: %s", strings.Join(missing, ","))
	}

	sort.Slice(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		if left.MaxPressureBasisPoint != right.MaxPressureBasisPoint {
			return left.MaxPressureBasisPoint > right.MaxPressureBasisPoint
		}
		if left.TargetPressureBasisPoint != right.TargetPressureBasisPoint {
			return left.TargetPressureBasisPoint > right.TargetPressureBasisPoint
		}
		if left.SAbsentHighImportance != right.SAbsentHighImportance {
			return left.SAbsentHighImportance
		}
		if left.EScaleMismatch != right.EScaleMismatch {
			return left.EScaleMismatch
		}
		if left.Importance != right.Importance {
			return left.Importance > right.Importance
		}
		if left.Cost.TotalTokens != right.Cost.TotalTokens {
			return left.Cost.TotalTokens > right.Cost.TotalTokens
		}
		if left.Cost.STokens != right.Cost.STokens {
			return left.Cost.STokens > right.Cost.STokens
		}
		if left.Cost.RTokens != right.Cost.RTokens {
			return left.Cost.RTokens > right.Cost.RTokens
		}
		return left.ObjectRef < right.ObjectRef
	})

	included := len(candidates)
	if included > limit {
		included = limit
	}
	batch := append([]Candidate{}, candidates[:included]...)
	remaining := make([]string, 0, len(candidates)-included)
	for _, candidate := range candidates[included:] {
		remaining = append(remaining, candidate.ObjectRef)
	}
	return Selection{TotalTargets: len(candidates), Batch: batch, RemainingObjectRefs: remaining}, nil
}

func measureCandidate(current AlignedEntry, policy cognitionbudget.Policy, quota *index.SQuotaThresholds) (Candidate, error) {
	path, err := afs.NormalizeRelPath(current.Path)
	if err != nil || path != current.Path || current.ObjectRef != "code:"+path {
		return Candidate{}, fmt.Errorf("invalid Code object identity %q", current.ObjectRef)
	}
	if !validSHA256(current.SourceSHA256) {
		return Candidate{}, fmt.Errorf("invalid source_sha256 for %q", current.ObjectRef)
	}
	entry, ok := index.ParseEntryLine(current.ExistingEntry, 1)
	if !ok || entry.FullLine != current.ExistingEntry {
		return Candidate{}, fmt.Errorf("invalid complete Entry for %q", current.ObjectRef)
	}
	importance, err := strconv.Atoi(entry.TagsParsed["C"])
	if err != nil || importance < 1 || importance > 9 {
		return Candidate{}, fmt.Errorf("invalid C importance for %q", current.ObjectRef)
	}
	cost := EntryCost{
		FTokens:     cognitionbudget.EstimateTokens([]byte(entry.F)),
		RTokens:     cognitionbudget.EstimateTokens([]byte(entry.R)),
		ATokens:     cognitionbudget.EstimateTokens([]byte(entry.Api)),
		STokens:     cognitionbudget.EstimateTokens([]byte(entry.S)),
		TotalTokens: cognitionbudget.EstimateTokens([]byte(entry.FullLine)),
	}
	if policy.IsV2() {
		fBand, fOK := cognitionbudget.LimitForFieldBand(policy.Fields.F, importance)
		rBand, rOK := cognitionbudget.LimitForFieldBand(policy.Fields.R, importance)
		sBand, sOK := cognitionbudget.LimitForFieldBand(policy.Fields.S, importance)
		if !fOK || !rOK || !sOK {
			return Candidate{}, fmt.Errorf("missing C-band budget for %q", current.ObjectRef)
		}
		fMaxP := maxFieldPressure(entry.F, fBand)
		rMaxP := maxFieldPressure(entry.R, rBand)
		sMaxP := maxFieldPressure(entry.S, sBand)
		rTargetP := targetBytePressure(entry.R, rBand)
		sTargetP := targetBytePressure(entry.S, sBand)
		fTargetP := targetBytePressure(entry.F, fBand)
		rTargetTok := rBand.TargetBytes / 3
		rMaxTok := rBand.MaxBytes / 3
		sTargetTok := sBand.TargetBytes / 3
		sMaxTok := sBand.MaxBytes / 3
		fMaxOver := positiveDifference(len([]byte(entry.F)), fBand.MaxBytes) / 3
		if fMaxP > 0 && fMaxOver == 0 {
			fMaxOver = 1
		}
		rMaxOver := positiveDifference(len([]byte(entry.R)), rBand.MaxBytes) / 3
		if rMaxP > 0 && rMaxOver == 0 {
			rMaxOver = 1
		}
		sMaxOver := positiveDifference(len([]byte(entry.S)), sBand.MaxBytes) / 3
		if sMaxP > 0 && sMaxOver == 0 {
			sMaxOver = 1
		}
		rTargetOver := 0
		if rBand.TargetBytes > 0 {
			rTargetOver = positiveDifference(len([]byte(entry.R)), rBand.TargetBytes) / 3
		}
		sTargetOver := 0
		if sBand.TargetBytes > 0 {
			sTargetOver = positiveDifference(len([]byte(entry.S)), sBand.TargetBytes) / 3
		}
		return Candidate{
			AlignedEntry:             current,
			Importance:               importance,
			Cost:                     cost,
			RTargetTokens:            rTargetTok,
			RMaxTokens:               rMaxTok,
			STargetTokens:            sTargetTok,
			SMaxTokens:               sMaxTok,
			TargetOverageTokens:      rTargetOver + sTargetOver,
			MaxOverageTokens:         fMaxOver + rMaxOver + sMaxOver,
			TargetPressureBasisPoint: fTargetP + rTargetP + sTargetP,
			MaxPressureBasisPoint:    fMaxP + rMaxP + sMaxP,
			SAbsentHighImportance:    (entry.S == "" || entry.S == "-") && importance >= machinecontract.HighImportanceMinC,
			EScaleMismatchFact:       current.EScaleMismatch,
		}, nil
	}
	rBand, rOK := cognitionbudget.LimitFor(policy.R, importance)
	sBand, sOK := cognitionbudget.LimitFor(policy.S, importance)
	if !rOK || !sOK {
		return Candidate{}, fmt.Errorf("missing C-band budget for %q", current.ObjectRef)
	}
	// The S maximum the model is told is the hard limit Apply enforces: the band
	// floored by the Meta rune quota, never the bare band (#146).
	sMaxTokens := cognitionbudget.SFieldMaxTokens(sBand, importance, quota)
	rTargetOver := positiveDifference(cost.RTokens, rBand.TargetTokens)
	sTargetOver := positiveDifference(cost.STokens, sBand.TargetTokens)
	rMaxOver := positiveDifference(cost.RTokens, rBand.MaxTokens)
	sMaxOver := positiveDifference(cost.STokens, sMaxTokens)
	return Candidate{
		AlignedEntry:             current,
		Importance:               importance,
		Cost:                     cost,
		RTargetTokens:            rBand.TargetTokens,
		RMaxTokens:               rBand.MaxTokens,
		STargetTokens:            sBand.TargetTokens,
		SMaxTokens:               sMaxTokens,
		TargetOverageTokens:      rTargetOver + sTargetOver,
		MaxOverageTokens:         rMaxOver + sMaxOver,
		TargetPressureBasisPoint: pressureBasisPoints(cost.RTokens, rBand.TargetTokens) + pressureBasisPoints(cost.STokens, sBand.TargetTokens),
		MaxPressureBasisPoint:    pressureBasisPoints(cost.RTokens, rBand.MaxTokens) + pressureBasisPoints(cost.STokens, sMaxTokens),
		SAbsentHighImportance:    (entry.S == "" || entry.S == "-") && importance >= machinecontract.HighImportanceMinC,
		EScaleMismatchFact:       current.EScaleMismatch,
	}, nil
}

func maxFieldPressure(value string, band cognitionbudget.FieldLimitBand) int64 {
	runeP := pressureBasisPoints(utf8.RuneCountInString(value), band.MaxRunes)
	byteP := pressureBasisPoints(len([]byte(value)), band.MaxBytes)
	if runeP > byteP {
		return runeP
	}
	return byteP
}

func targetBytePressure(value string, band cognitionbudget.FieldLimitBand) int64 {
	if band.TargetBytes <= 0 {
		return 0
	}
	return pressureBasisPoints(len([]byte(value)), band.TargetBytes)
}

func normalizeExplicitRefs(values []string) (map[string]bool, error) {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		objectRef := strings.TrimSpace(value)
		if !canonicalCodeObjectRef(objectRef) {
			return nil, fmt.Errorf("invalid explicit Code object_ref %q", value)
		}
		if result[objectRef] {
			return nil, fmt.Errorf("duplicate explicit object_ref %q", objectRef)
		}
		result[objectRef] = true
	}
	return result, nil
}

func canonicalCodeObjectRef(objectRef string) bool {
	if !strings.HasPrefix(objectRef, "code:") {
		return false
	}
	path := strings.TrimPrefix(objectRef, "code:")
	normalized, err := afs.NormalizeRelPath(path)
	return err == nil && normalized == path
}

func positiveDifference(actual, limit int) int {
	if actual > limit {
		return actual - limit
	}
	return 0
}

func pressureBasisPoints(actual, limit int) int64 {
	overage := positiveDifference(actual, limit)
	if overage == 0 {
		return 0
	}
	denominator := limit
	if denominator < 1 {
		denominator = 1
	}
	bp := int64(overage) * 10000 / int64(denominator)
	if bp == 0 {
		return 1
	}
	return bp
}

func validSHA256(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

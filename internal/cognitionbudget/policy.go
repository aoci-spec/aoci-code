// Package cognitionbudget measures the formal Whole-Index and validates
// project-configured density budgets. It reports facts and rejects over-budget
// candidates; it never truncates, summarizes, retags, or rewrites FRAS.
package cognitionbudget

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/jsonstrict"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// MaxPolicyFileBytes matches maxTeamConfigBytes in internal/config so
// --policy-file inputs enforce the same 4 MiB size ceiling as .aoci/config.json.
const MaxPolicyFileBytes = 4 << 20

type WholeIndexPolicy struct {
	TargetTokens  int `json:"target_tokens"`
	WarningTokens int `json:"warning_tokens"`
	MaxTokens     int `json:"max_tokens"`
}

// FieldBand is the v1 token-based C-band entry kept frozen for
// cognition-budget-policy/v1 and LegacyPolicy.
type FieldBand struct {
	MinC         int `json:"min_c"`
	MaxC         int `json:"max_c"`
	TargetTokens int `json:"target_tokens"`
	MaxTokens    int `json:"max_tokens"`
}

// FieldLimitBand is one C-importance band in cognition-budget-policy/v2.
// MaxRunes bounds Unicode characters and MaxBytes bounds UTF-8 bytes (whichever
// is reached first gates). TargetBytes is advisory only, used by
// cognition_optimization ranking and never as a write gate.
type FieldLimitBand struct {
	MinC        int `json:"min_c"`
	MaxC        int `json:"max_c"`
	MaxRunes    int `json:"max_runes"`
	MaxBytes    int `json:"max_bytes"`
	TargetBytes int `json:"target_bytes,omitempty"`
}

// FieldLimitsPolicy holds the unified C-banded F/R/S length table of
// cognition-budget-policy/v2.
type FieldLimitsPolicy struct {
	F []FieldLimitBand `json:"f"`
	R []FieldLimitBand `json:"r"`
	S []FieldLimitBand `json:"s"`
}

type Policy struct {
	Version    string             `json:"version"`
	Mode       string             `json:"mode"`
	WholeIndex WholeIndexPolicy   `json:"whole_index"`
	R          []FieldBand        `json:"r,omitempty"`
	S          []FieldBand        `json:"s,omitempty"`
	Fields     *FieldLimitsPolicy `json:"fields,omitempty"`
}

// IsV2 reports whether the policy uses the unified v2 C-banded rune/byte table.
func (p Policy) IsV2() bool {
	return p.Version == machinecontract.CognitionBudgetPolicyV2
}

// UnmarshalJSON enforces strict version/key isolation at decode time while
// preserving unknown-key passthrough for forward-compatible config.json loads:
//   - cognition-budget-policy/v2 rejects any presence of legacy top-level "r"
//     or "s" keys (including empty arrays [] and null),
//   - cognition-budget-policy/v1 (or omitted version) rejects any presence of
//     "fields" (including null).
func (p *Policy) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		*p = Policy{}
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return err
	}
	type policyAlias Policy
	var decoded policyAlias
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return err
	}
	hasR, hasS, hasFields := false, false, false
	for key := range raw {
		switch {
		case strings.EqualFold(key, "r"):
			hasR = true
		case strings.EqualFold(key, "s"):
			hasS = true
		case strings.EqualFold(key, "fields"):
			hasFields = true
		}
	}
	switch decoded.Version {
	case machinecontract.CognitionBudgetPolicyV2:
		if hasR || hasS {
			return fmt.Errorf("cognition_budget_v2_legacy_bands_unsupported")
		}
	case "", machinecontract.CognitionBudgetPolicyV1:
		if hasFields {
			return fmt.Errorf("cognition_budget_v1_fields_unsupported")
		}
	}
	*p = Policy(decoded)
	return nil
}

// DecodeStrictPolicy decodes a single JSON Policy document rejecting oversized
// inputs, duplicate or case-colliding keys, unknown fields, trailing data, and
// cross-version keys.
func DecodeStrictPolicy(data []byte) (Policy, error) {
	if err := validateStrictPolicyJSON(data); err != nil {
		return Policy{}, err
	}
	var parsed Policy
	if err := json.Unmarshal(data, &parsed); err != nil {
		return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: %w", err)
	}
	return parsed, nil
}

// ApplyStrictPolicyJSON applies a strict --policy-file JSON payload on top of
// current. Same-version updates (including partial v1 files with omitted, null,
// or empty version and nested partial whole_index objects) preserve v0.2.0's
// recursive overlay semantics; explicit cross-version switches replace cleanly
// so legacy v1 r/s bands never leak into v2 and v2 fields never leak into v1.
func ApplyStrictPolicyJSON(data []byte, current Policy) (Policy, error) {
	if err := validateStrictPolicyJSON(data); err != nil {
		return Policy{}, err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return Policy{}, errors.New("cognition_budget_policy_invalid: policy JSON must be an object")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: %w", err)
	}
	var (
		hasVersion bool
		versionRaw []byte
		hasR       bool
		hasS       bool
		hasFields  bool
	)
	for key, val := range raw {
		switch {
		case strings.EqualFold(key, "version"):
			hasVersion = true
			versionRaw = bytes.TrimSpace(val)
		case strings.EqualFold(key, "r"):
			hasR = true
		case strings.EqualFold(key, "s"):
			hasS = true
		case strings.EqualFold(key, "fields"):
			hasFields = true
		}
	}
	var incomingVersion string
	if hasVersion && !bytes.Equal(versionRaw, []byte("null")) {
		if err := json.Unmarshal(versionRaw, &incomingVersion); err != nil {
			return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: %w", err)
		}
	}
	currentVersion := current.Version
	if currentVersion == "" {
		currentVersion = machinecontract.CognitionBudgetPolicyV1
	}
	explicitVersionSwitch := incomingVersion != "" && incomingVersion != currentVersion
	if explicitVersionSwitch {
		var replaced Policy
		if err := json.Unmarshal(trimmed, &replaced); err != nil {
			return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: %w", err)
		}
		return replaced, nil
	}
	// Same-version overlay: check cross-version key isolation against the
	// effective version (on v1, omitted/null/"" stays v1; on v2, omitted/null
	// stays v2 while explicit "" fails as v1+fields).
	if current.IsV2() {
		if hasVersion && !bytes.Equal(versionRaw, []byte("null")) && incomingVersion == "" {
			var replaced Policy
			if err := json.Unmarshal(trimmed, &replaced); err != nil {
				return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: %w", err)
			}
			return replaced, nil
		}
		if hasR || hasS {
			return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: cognition_budget_v2_legacy_bands_unsupported")
		}
	} else {
		if hasFields {
			return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: cognition_budget_v1_fields_unsupported")
		}
	}
	type policyAlias Policy
	merged := Clone(current)
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*policyAlias)(&merged)); err != nil {
		return Policy{}, fmt.Errorf("cognition_budget_policy_invalid: %w", err)
	}
	return merged, nil
}

func validateStrictPolicyJSON(data []byte) error {
	if len(data) > MaxPolicyFileBytes {
		return fmt.Errorf("cognition_budget_policy_invalid: policy file exceeds maximum size (%d bytes)", MaxPolicyFileBytes)
	}
	if !json.Valid(data) {
		var probe any
		if err := json.Unmarshal(data, &probe); err != nil {
			return fmt.Errorf("cognition_budget_policy_invalid: %w", err)
		}
		return errors.New("cognition_budget_policy_invalid: invalid JSON")
	}
	if err := jsonstrict.RejectDuplicateKeysFold(data); err != nil {
		var dup *jsonstrict.DuplicateKeyError
		if errors.As(err, &dup) {
			if dup.Conflicts != "" {
				return fmt.Errorf("cognition_budget_policy_invalid: duplicate key %s (conflicts with %s differing only in case)", dup.Path, dup.Conflicts)
			}
			return fmt.Errorf("cognition_budget_policy_invalid: duplicate key %s", dup.Path)
		}
		return fmt.Errorf("cognition_budget_policy_invalid: %w", err)
	}
	type policyAlias Policy
	var strict policyAlias
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&strict); err != nil {
		return fmt.Errorf("cognition_budget_policy_invalid: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("cognition_budget_policy_invalid: trailing data after policy JSON")
	}
	return nil
}

// Clone deep-copies a Policy, including v1 R/S slices and v2 Fields bands.
func Clone(source Policy) Policy {
	copyValue := source
	if source.R != nil {
		copyValue.R = append([]FieldBand{}, source.R...)
	}
	if source.S != nil {
		copyValue.S = append([]FieldBand{}, source.S...)
	}
	if source.Fields != nil {
		fields := FieldLimitsPolicy{
			F: append([]FieldLimitBand{}, source.Fields.F...),
			R: append([]FieldLimitBand{}, source.Fields.R...),
			S: append([]FieldLimitBand{}, source.Fields.S...),
		}
		copyValue.Fields = &fields
	}
	return copyValue
}

// DefaultPolicy is the NEW-PROJECT budget (cognition-budget-policy/v2).
// config.SetNewProjectGovernance is its only production caller and runs only
// from init, after proving config.json did not already exist, so these numbers
// reach no repository that already has one. LegacyPolicy is the frozen v1
// preimage for repositories with no cognition_budget block and must never move.
func DefaultPolicy(mode string) Policy {
	return Policy{
		Version:    machinecontract.CognitionBudgetPolicyV2,
		Mode:       mode,
		WholeIndex: WholeIndexPolicy{TargetTokens: 200000, WarningTokens: 300000, MaxTokens: 400000},
		Fields: &FieldLimitsPolicy{
			F: []FieldLimitBand{
				{MinC: 8, MaxC: 9, MaxRunes: 160, MaxBytes: 320},
				{MinC: 5, MaxC: 7, MaxRunes: 120, MaxBytes: 240},
				{MinC: 1, MaxC: 4, MaxRunes: 80, MaxBytes: 160},
			},
			R: []FieldLimitBand{
				{MinC: 9, MaxC: 9, MaxRunes: 360, MaxBytes: 542, TargetBytes: 270},
				{MinC: 8, MaxC: 8, MaxRunes: 360, MaxBytes: 422, TargetBytes: 210},
				{MinC: 5, MaxC: 7, MaxRunes: 272, MaxBytes: 272, TargetBytes: 135},
				{MinC: 1, MaxC: 4, MaxRunes: 152, MaxBytes: 152, TargetBytes: 75},
			},
			S: []FieldLimitBand{
				{MinC: 8, MaxC: 9, MaxRunes: 600, MaxBytes: 1200, TargetBytes: 300},
				{MinC: 4, MaxC: 7, MaxRunes: 200, MaxBytes: 400, TargetBytes: 120},
				{MinC: 1, MaxC: 3, MaxRunes: 50, MaxBytes: 100, TargetBytes: 60},
			},
		},
	}
}

// DefaultV1Policy returns the frozen v0.2.0 init default policy (v1).
// Existing repositories that persisted v1 keep its exact serialization and
// Identity().
func DefaultV1Policy(mode string) Policy {
	return Policy{
		Version:    machinecontract.CognitionBudgetPolicyV1,
		Mode:       mode,
		WholeIndex: WholeIndexPolicy{TargetTokens: 200000, WarningTokens: 300000, MaxTokens: 400000},
		R: []FieldBand{{MinC: 9, MaxC: 9, TargetTokens: 90, MaxTokens: 180}, {MinC: 8, MaxC: 8, TargetTokens: 70, MaxTokens: 140},
			{MinC: 5, MaxC: 7, TargetTokens: 45, MaxTokens: 90}, {MinC: 1, MaxC: 4, TargetTokens: 25, MaxTokens: 50}},
		S: []FieldBand{{MinC: 9, MaxC: 9, TargetTokens: 100, MaxTokens: 200}, {MinC: 8, MaxC: 8, TargetTokens: 70, MaxTokens: 140},
			{MinC: 5, MaxC: 7, TargetTokens: 40, MaxTokens: 80}, {MinC: 1, MaxC: 4, TargetTokens: 20, MaxTokens: 40}},
	}
}

// LegacyPolicy is the budget a repository resolves when its config.json carries
// no cognition_budget block, which every repository created before that block
// existed does, and which config.MutateManagedScope still produces today because
// it sets ManagedScope and never materializes a budget.
//
// Its Identity() is therefore a PERSISTED PREIMAGE. It is stamped into
// .aoci/baseline.json as managed_scope.budget_policy_identity and compared on
// every load by managedstate.Load and by cli/scope.go. Changing any literal
// below, or the Policy struct's field set, or any json tag on it, moves that
// identity for every such repository, flips budget alignment to false, and
// forces a human-approved Scope Change the repository did nothing to earn.
//
// FROZEN. Identity() == a98988839d1818e2faa245e355c256be3698f7a3552edf87338cb8ce48444eb7
//
// DefaultPolicy is the new-project default and MAY move. The two were one
// function until rc6 and must never be re-collapsed.
func LegacyPolicy() Policy {
	return Policy{
		Version:    machinecontract.CognitionBudgetPolicyV1,
		Mode:       machinecontract.BudgetModeObserve,
		WholeIndex: WholeIndexPolicy{TargetTokens: 120000, WarningTokens: 180000, MaxTokens: 240000},
		R: []FieldBand{{MinC: 9, MaxC: 9, TargetTokens: 90, MaxTokens: 180}, {MinC: 8, MaxC: 8, TargetTokens: 70, MaxTokens: 140},
			{MinC: 5, MaxC: 7, TargetTokens: 45, MaxTokens: 90}, {MinC: 1, MaxC: 4, TargetTokens: 25, MaxTokens: 50}},
		S: []FieldBand{{MinC: 9, MaxC: 9, TargetTokens: 100, MaxTokens: 200}, {MinC: 8, MaxC: 8, TargetTokens: 70, MaxTokens: 140},
			{MinC: 5, MaxC: 7, TargetTokens: 40, MaxTokens: 80}, {MinC: 1, MaxC: 4, TargetTokens: 20, MaxTokens: 40}},
	}
}

func Normalize(policy Policy) (Policy, error) {
	if policy.Version == "" {
		policy.Version = machinecontract.CognitionBudgetPolicyV1
	}
	if policy.Mode != machinecontract.BudgetModeObserve && policy.Mode != machinecontract.BudgetModeEnforce {
		return Policy{}, fmt.Errorf("cognition_budget_mode_invalid")
	}
	whole := policy.WholeIndex
	if whole.TargetTokens <= 0 || whole.WarningTokens < whole.TargetTokens || whole.MaxTokens < whole.WarningTokens {
		return Policy{}, fmt.Errorf("cognition_budget_whole_index_invalid")
	}
	switch policy.Version {
	case machinecontract.CognitionBudgetPolicyV1:
		if policy.Fields != nil {
			return Policy{}, fmt.Errorf("cognition_budget_v1_fields_unsupported")
		}
		var err error
		policy.R, err = normalizeBands(policy.R, "r")
		if err != nil {
			return Policy{}, err
		}
		policy.S, err = normalizeBands(policy.S, "s")
		if err != nil {
			return Policy{}, err
		}
		policy.Fields = nil
		return policy, nil
	case machinecontract.CognitionBudgetPolicyV2:
		if len(policy.R) != 0 || len(policy.S) != 0 {
			return Policy{}, fmt.Errorf("cognition_budget_v2_legacy_bands_unsupported")
		}
		if policy.Fields == nil {
			return Policy{}, fmt.Errorf("cognition_budget_fields_missing")
		}
		f, err := normalizeFieldLimitBands(policy.Fields.F, "f")
		if err != nil {
			return Policy{}, err
		}
		r, err := normalizeFieldLimitBands(policy.Fields.R, "r")
		if err != nil {
			return Policy{}, err
		}
		s, err := normalizeFieldLimitBands(policy.Fields.S, "s")
		if err != nil {
			return Policy{}, err
		}
		policy.R = nil
		policy.S = nil
		policy.Fields = &FieldLimitsPolicy{F: f, R: r, S: s}
		return policy, nil
	default:
		return Policy{}, fmt.Errorf("cognition_budget_policy_version_unsupported")
	}
}

func normalizeBands(bands []FieldBand, field string) ([]FieldBand, error) {
	if len(bands) == 0 {
		return nil, fmt.Errorf("cognition_budget_%s_bands_missing", field)
	}
	result := append([]FieldBand{}, bands...)
	sort.Slice(result, func(i, j int) bool {
		if result[i].MinC != result[j].MinC {
			return result[i].MinC < result[j].MinC
		}
		return result[i].MaxC < result[j].MaxC
	})
	covered := map[int]bool{}
	for _, band := range result {
		if band.MinC < 1 || band.MaxC > 9 || band.MinC > band.MaxC || band.TargetTokens < 0 || band.MaxTokens <= 0 || band.TargetTokens > band.MaxTokens {
			return nil, fmt.Errorf("cognition_budget_%s_band_invalid", field)
		}
		for importance := band.MinC; importance <= band.MaxC; importance++ {
			if covered[importance] {
				return nil, fmt.Errorf("cognition_budget_%s_band_overlap", field)
			}
			covered[importance] = true
		}
	}
	for importance := 1; importance <= 9; importance++ {
		if !covered[importance] {
			return nil, fmt.Errorf("cognition_budget_%s_band_gap", field)
		}
	}
	return result, nil
}

func loadMaxRunesForField(field string) int {
	switch field {
	case "f":
		return machinecontract.ObjectFRASV2LoadMaxFRunes
	case "r":
		return machinecontract.ObjectFRASV2LoadMaxRRunes
	default:
		return machinecontract.ObjectFRASV2LoadMaxSRunes
	}
}

func normalizeFieldLimitBands(bands []FieldLimitBand, field string) ([]FieldLimitBand, error) {
	if len(bands) == 0 {
		return nil, fmt.Errorf("cognition_budget_%s_bands_missing", field)
	}
	maxAllowedRunes := loadMaxRunesForField(field)
	maxAllowedBytes := maxAllowedRunes * 4
	result := append([]FieldLimitBand{}, bands...)
	sort.Slice(result, func(i, j int) bool {
		if result[i].MinC != result[j].MinC {
			return result[i].MinC < result[j].MinC
		}
		return result[i].MaxC < result[j].MaxC
	})
	covered := map[int]bool{}
	for _, band := range result {
		if band.MinC < 1 || band.MaxC > 9 || band.MinC > band.MaxC ||
			band.MaxRunes <= 0 || band.MaxRunes > maxAllowedRunes ||
			band.MaxBytes <= 0 || band.MaxBytes < band.MaxRunes || band.MaxBytes > maxAllowedBytes ||
			band.TargetBytes < 0 || band.TargetBytes > band.MaxBytes {
			return nil, fmt.Errorf("cognition_budget_%s_band_invalid", field)
		}
		for importance := band.MinC; importance <= band.MaxC; importance++ {
			if covered[importance] {
				return nil, fmt.Errorf("cognition_budget_%s_band_overlap", field)
			}
			covered[importance] = true
		}
	}
	for importance := 1; importance <= 9; importance++ {
		if !covered[importance] {
			return nil, fmt.Errorf("cognition_budget_%s_band_gap", field)
		}
	}
	return result, nil
}

func LimitFor(bands []FieldBand, importance int) (FieldBand, bool) {
	for _, band := range bands {
		if importance >= band.MinC && importance <= band.MaxC {
			return band, true
		}
	}
	return FieldBand{}, false
}

func LimitForFieldBand(bands []FieldLimitBand, importance int) (FieldLimitBand, bool) {
	for _, band := range bands {
		if importance >= band.MinC && importance <= band.MaxC {
			return band, true
		}
	}
	return FieldLimitBand{}, false
}

func Identity(policy Policy) (string, error) {
	normalized, err := Normalize(policy)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

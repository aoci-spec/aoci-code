package cognitionbudget

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// v020DefaultEnforceIdentity is the persisted budget_policy_identity written by
// v0.2.0 `aoci init`. Any serialization drift on v1 (such as adding non-omitted
// v2 fields or letting Normalize populate Fields on v1) breaks every v0.2.0
// repository with an unearned Scope Change.
const v020DefaultEnforceIdentity = "15e9b37a6c57e9bf03c9df3d0d049eb5b9a7f5540f9d34960408114e2538a32d"

func TestV1PolicySerializationAndIdentityAreFrozen(t *testing.T) {
	v1Enforce := DefaultV1Policy(machinecontract.BudgetModeEnforce)
	gotIdentity, err := Identity(v1Enforce)
	if err != nil {
		t.Fatalf("v1 enforce identity: %v", err)
	}
	if gotIdentity != v020DefaultEnforceIdentity {
		t.Fatalf("v1 enforce identity moved: got %s want %s", gotIdentity, v020DefaultEnforceIdentity)
	}
	normalized, err := Normalize(v1Enforce)
	if err != nil {
		t.Fatalf("normalize v1: %v", err)
	}
	if normalized.Fields != nil {
		t.Fatalf("v1 Normalize must never populate Fields: %+v", normalized.Fields)
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"fields"`) {
		t.Fatalf("v1 JSON must omit fields key: %s", raw)
	}
	legacyRaw, err := json.Marshal(LegacyPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacyRaw), `"fields"`) {
		t.Fatalf("LegacyPolicy JSON must omit fields key: %s", legacyRaw)
	}
}

func TestV2DefaultPolicyTableAndSerialization(t *testing.T) {
	policy := DefaultPolicy(machinecontract.BudgetModeEnforce)
	if !policy.IsV2() || policy.Version != machinecontract.CognitionBudgetPolicyV2 {
		t.Fatalf("DefaultPolicy must be v2, got %+v", policy)
	}
	normalized, err := Normalize(policy)
	if err != nil {
		t.Fatalf("normalize v2 default: %v", err)
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"r":[`) && !strings.Contains(string(raw), `"fields":`) {
		t.Fatalf("v2 JSON must nest bands under fields: %s", raw)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	if _, hasR := top["r"]; hasR {
		t.Fatalf("v2 JSON must omit top-level r: %s", raw)
	}
	if _, hasS := top["s"]; hasS {
		t.Fatalf("v2 JSON must omit top-level s: %s", raw)
	}
	if _, hasFields := top["fields"]; !hasFields {
		t.Fatalf("v2 JSON must carry fields: %s", raw)
	}

	// Verify exact approved C-banded table for F, R, S.
	wantF := map[int][2]int{
		9: {160, 320}, 8: {160, 320},
		7: {120, 240}, 6: {120, 240}, 5: {120, 240},
		4: {80, 160}, 3: {80, 160}, 2: {80, 160}, 1: {80, 160},
	}
	wantR := map[int][3]int{
		9: {360, 542, 270}, 8: {360, 422, 210},
		7: {272, 272, 135}, 6: {272, 272, 135}, 5: {272, 272, 135},
		4: {152, 152, 75}, 3: {152, 152, 75}, 2: {152, 152, 75}, 1: {152, 152, 75},
	}
	wantS := map[int][3]int{
		9: {600, 1200, 300}, 8: {600, 1200, 300},
		7: {200, 400, 120}, 6: {200, 400, 120}, 5: {200, 400, 120}, 4: {200, 400, 120},
		3: {50, 100, 60}, 2: {50, 100, 60}, 1: {50, 100, 60},
	}
	for c := 1; c <= 9; c++ {
		f, ok := LimitForFieldBand(normalized.Fields.F, c)
		if !ok || f.MaxRunes != wantF[c][0] || f.MaxBytes != wantF[c][1] {
			t.Fatalf("F C%d = %+v, want runes=%d bytes=%d", c, f, wantF[c][0], wantF[c][1])
		}
		r, ok := LimitForFieldBand(normalized.Fields.R, c)
		if !ok || r.MaxRunes != wantR[c][0] || r.MaxBytes != wantR[c][1] || r.TargetBytes != wantR[c][2] {
			t.Fatalf("R C%d = %+v, want runes=%d bytes=%d target=%d", c, r, wantR[c][0], wantR[c][1], wantR[c][2])
		}
		s, ok := LimitForFieldBand(normalized.Fields.S, c)
		if !ok || s.MaxRunes != wantS[c][0] || s.MaxBytes != wantS[c][1] || s.TargetBytes != wantS[c][2] {
			t.Fatalf("S C%d = %+v, want runes=%d bytes=%d target=%d", c, s, wantS[c][0], wantS[c][1], wantS[c][2])
		}
	}
}

func TestV2ValidationRunesAndUTF8BytesBoundaries(t *testing.T) {
	policy := DefaultPolicy(machinecontract.BudgetModeEnforce)
	entry := func(c int, f, r, s string) string {
		return fmt.Sprintf("a.go[CG%dT]: F:%s | R:%s | A:- | S:%s", c, f, r, s)
	}

	// F ASCII hits max_runes first (C4=80, C5=120, C8=160).
	for c, maxR := range map[int]int{1: 80, 4: 80, 5: 120, 7: 120, 8: 160, 9: 160} {
		if vs := ValidateEntry(entry(c, strings.Repeat("a", maxR), "-", "-"), policy); len(vs) != 0 {
			t.Fatalf("F C%d at %d ASCII runes must pass: %+v", c, maxR, vs)
		}
		vs := ValidateEntry(entry(c, strings.Repeat("a", maxR+1), "-", "-"), policy)
		if len(vs) != 1 || vs[0].Field != "F" || vs[0].Unit != "runes" || vs[0].ActualRunes != maxR+1 || vs[0].MaxRunes != maxR {
			t.Fatalf("F C%d at %d ASCII runes must fail on runes: %+v", c, maxR+1, vs)
		}
	}

	// F Chinese (3 bytes/rune) hits max_bytes first while under max_runes:
	// C4 max_bytes=160 -> 53 CJK runes (159B) pass, 54 CJK runes (162B) fail on bytes.
	// C7 max_bytes=240 -> 80 CJK runes (240B) pass, 81 CJK runes (243B) fail on bytes.
	// C9 max_bytes=320 -> 106 CJK runes (318B) pass, 107 CJK runes (321B) fail on bytes.
	for _, tc := range []struct {
		c, okCJK, failCJK, maxBytes int
	}{
		{4, 53, 54, 160},
		{7, 80, 81, 240},
		{9, 106, 107, 320},
	} {
		if vs := ValidateEntry(entry(tc.c, strings.Repeat("汉", tc.okCJK), "-", "-"), policy); len(vs) != 0 {
			t.Fatalf("F C%d at %d CJK runes (%dB) must pass: %+v", tc.c, tc.okCJK, tc.okCJK*3, vs)
		}
		vs := ValidateEntry(entry(tc.c, strings.Repeat("汉", tc.failCJK), "-", "-"), policy)
		if len(vs) != 1 || vs[0].Field != "F" || vs[0].Unit != "bytes" || vs[0].ActualBytes != tc.failCJK*3 || vs[0].MaxBytes != tc.maxBytes {
			t.Fatalf("F C%d at %d CJK runes (%dB) must fail on bytes: %+v", tc.c, tc.failCJK, tc.failCJK*3, vs)
		}
	}

	// S rune and byte boundaries: C3 50/100, C7 200/400, C9 600/1200.
	if vs := ValidateEntry(entry(3, "ok", "-", strings.Repeat("s", 50)), policy); len(vs) != 0 {
		t.Fatalf("S C3 50 ASCII must pass: %+v", vs)
	}
	if vs := ValidateEntry(entry(3, "ok", "-", strings.Repeat("s", 51)), policy); len(vs) != 1 || vs[0].Field != "S" || vs[0].Unit != "runes" {
		t.Fatalf("S C3 51 ASCII must fail on runes: %+v", vs)
	}
	if vs := ValidateEntry(entry(3, "ok", "-", strings.Repeat("约", 33)), policy); len(vs) != 0 {
		t.Fatalf("S C3 33 CJK (99B) must pass: %+v", vs)
	}
	if vs := ValidateEntry(entry(3, "ok", "-", strings.Repeat("约", 34)), policy); len(vs) != 1 || vs[0].Field != "S" || vs[0].Unit != "bytes" || vs[0].MaxBytes != 100 {
		t.Fatalf("S C3 34 CJK (102B) must fail on bytes: %+v", vs)
	}

	// v2 ignores Meta #S quota even when looser than v2 bands.
	looserQuota := index.ExtractSQuotaThresholds("#S quota: C9-8≤900 C7-4≤500 C3-1≤150\n")
	if vs := ValidateEntryWithSQuota(entry(3, "ok", "-", strings.Repeat("s", 51)), policy, looserQuota); len(vs) != 1 || vs[0].Field != "S" || vs[0].MaxRunes != 50 {
		t.Fatalf("v2 must ignore looser Meta #S quota, got: %+v", vs)
	}

	// v1 still allows C3 F=140 ASCII (no F C-band tightening in v1).
	v1 := DefaultV1Policy(machinecontract.BudgetModeEnforce)
	if vs := ValidateEntry(entry(3, strings.Repeat("a", 140), "-", "-"), v1); len(vs) != 0 {
		t.Fatalf("v1 must keep C3 F=140 allowed: %+v", vs)
	}
	if vs := ValidateEntry(entry(3, strings.Repeat("a", 140), "-", "-"), policy); len(vs) != 1 || vs[0].Field != "F" || vs[0].MaxRunes != 80 {
		t.Fatalf("v2 must reject C3 F=140: %+v", vs)
	}
}

func TestV2NormalizeRejectsInvalidConfigurations(t *testing.T) {
	// v1 with Fields set is rejected.
	v1Bad := DefaultV1Policy(machinecontract.BudgetModeEnforce)
	v1Bad.Fields = DefaultPolicy(machinecontract.BudgetModeEnforce).Fields
	if _, err := Normalize(v1Bad); err == nil {
		t.Fatal("v1 with Fields must fail Normalize")
	}
	// v2 with legacy R/S set is rejected.
	v2Legacy := DefaultPolicy(machinecontract.BudgetModeEnforce)
	v2Legacy.R = DefaultV1Policy(machinecontract.BudgetModeEnforce).R
	if _, err := Normalize(v2Legacy); err == nil {
		t.Fatal("v2 with top-level R must fail Normalize")
	}
	// v2 with missing Fields is rejected.
	v2Nil := DefaultPolicy(machinecontract.BudgetModeEnforce)
	v2Nil.Fields = nil
	if _, err := Normalize(v2Nil); err == nil {
		t.Fatal("v2 with nil Fields must fail Normalize")
	}
	// v2 with MaxBytes < MaxRunes is rejected.
	v2BadBytes := Clone(DefaultPolicy(machinecontract.BudgetModeEnforce))
	v2BadBytes.Fields.F[0].MaxBytes = v2BadBytes.Fields.F[0].MaxRunes - 1
	if _, err := Normalize(v2BadBytes); err == nil {
		t.Fatal("v2 with MaxBytes < MaxRunes must fail Normalize")
	}
	// v2 with C gap is rejected.
	v2Gap := Clone(DefaultPolicy(machinecontract.BudgetModeEnforce))
	v2Gap.Fields.F = []FieldLimitBand{{MinC: 1, MaxC: 8, MaxRunes: 80, MaxBytes: 160}}
	if _, err := Normalize(v2Gap); err == nil {
		t.Fatal("v2 with F C9 gap must fail Normalize")
	}
	// v2 with C overlap is rejected.
	v2Overlap := Clone(DefaultPolicy(machinecontract.BudgetModeEnforce))
	v2Overlap.Fields.S = append(v2Overlap.Fields.S, FieldLimitBand{MinC: 9, MaxC: 9, MaxRunes: 600, MaxBytes: 1200})
	if _, err := Normalize(v2Overlap); err == nil {
		t.Fatal("v2 with S C9 overlap must fail Normalize")
	}
}

func TestV2JSONDecodeStrictlyRejectsLegacyKeyPresence(t *testing.T) {
	baseV2, err := json.Marshal(DefaultPolicy(machinecontract.BudgetModeEnforce))
	if err != nil {
		t.Fatal(err)
	}
	var baseObj map[string]json.RawMessage
	if err := json.Unmarshal(baseV2, &baseObj); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		key   string
		value string
	}{
		{"r_empty_array", "r", "[]"},
		{"s_empty_array", "s", "[]"},
		{"r_null", "r", "null"},
		{"s_null", "s", "null"},
		{"r_non_empty", "r", `[{"min_c":1,"max_c":9,"target_tokens":10,"max_tokens":20}]`},
		{"s_unicode_long_s_empty", "\u017f", "[]"},
		{"s_unicode_long_s_null", "\u017f", "null"},
		{"s_upper", "S", "null"},
		{"r_upper", "R", "[]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloned := map[string]json.RawMessage{}
			for k, v := range baseObj {
				cloned[k] = v
			}
			cloned[tc.key] = json.RawMessage(tc.value)
			payload, err := json.Marshal(cloned)
			if err != nil {
				t.Fatal(err)
			}
			var decoded Policy
			if err := json.Unmarshal(payload, &decoded); err == nil || !strings.Contains(err.Error(), "cognition_budget_v2_legacy_bands_unsupported") {
				t.Fatalf("json.Unmarshal must reject v2 with %s=%s, got: %v", tc.key, tc.value, err)
			}
			if _, err := DecodeStrictPolicy(payload); err == nil || !strings.Contains(err.Error(), "cognition_budget_v2_legacy_bands_unsupported") {
				t.Fatalf("DecodeStrictPolicy must reject v2 with %s=%s, got: %v", tc.key, tc.value, err)
			}
		})
	}

	// v1 must also reject explicit "fields": null at decode time.
	baseV1, err := json.Marshal(DefaultV1Policy(machinecontract.BudgetModeEnforce))
	if err != nil {
		t.Fatal(err)
	}
	var v1Obj map[string]json.RawMessage
	if err := json.Unmarshal(baseV1, &v1Obj); err != nil {
		t.Fatal(err)
	}
	v1Obj["fields"] = json.RawMessage("null")
	v1Payload, err := json.Marshal(v1Obj)
	if err != nil {
		t.Fatal(err)
	}
	var decodedV1 Policy
	if err := json.Unmarshal(v1Payload, &decodedV1); err == nil || !strings.Contains(err.Error(), "cognition_budget_v1_fields_unsupported") {
		t.Fatalf("json.Unmarshal must reject v1 with fields=null, got: %v", err)
	}
}

func TestStrictPolicyRejectsDuplicateFoldKeysAndOversizeAndBoundsV2Runes(t *testing.T) {
	baseV2, err := json.Marshal(DefaultPolicy(machinecontract.BudgetModeEnforce))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(baseV2)
	trimmed := strings.TrimSuffix(raw, "}")

	for _, tc := range []struct {
		name    string
		payload string
	}{
		{"duplicate_exact_mode", trimmed + `,"mode":"observe"}`},
		{"duplicate_ascii_case_Mode", trimmed + `,"Mode":"observe"}`},
		{"duplicate_unicode_long_s", `{"version":"cognition-budget-policy/v1","mode":"observe","s":[],"\u017f":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeStrictPolicy([]byte(tc.payload)); err == nil {
				t.Fatalf("DecodeStrictPolicy must reject %s", tc.name)
			}
			if _, err := ApplyStrictPolicyJSON([]byte(tc.payload), DefaultPolicy(machinecontract.BudgetModeEnforce)); err == nil {
				t.Fatalf("ApplyStrictPolicyJSON must reject %s", tc.name)
			}
		})
	}

	oversized := []byte(`{"mode":"observe","pad":"` + strings.Repeat("a", MaxPolicyFileBytes) + `"}`)
	if _, err := DecodeStrictPolicy(oversized); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("DecodeStrictPolicy must reject oversized payload, got: %v", err)
	}
	if _, err := ApplyStrictPolicyJSON(oversized, DefaultV1Policy(machinecontract.BudgetModeEnforce)); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("ApplyStrictPolicyJSON must reject oversized payload, got: %v", err)
	}

	// Custom v2 bands past the fixed structural load ceiling must be rejected
	// so every legally writable v2 Entry is guaranteed loadable.
	tooWideF := DefaultPolicy(machinecontract.BudgetModeEnforce)
	tooWideF.Fields.F[0].MaxRunes = machinecontract.ObjectFRASV2LoadMaxFRunes + 1
	tooWideF.Fields.F[0].MaxBytes = tooWideF.Fields.F[0].MaxRunes * 2
	if _, err := Normalize(tooWideF); err == nil || !strings.Contains(err.Error(), "cognition_budget_f_band_invalid") {
		t.Fatalf("v2 F band past fixed load cap must fail Normalize, got: %v", err)
	}
	tooWideS := DefaultPolicy(machinecontract.BudgetModeEnforce)
	tooWideS.Fields.S[0].MaxRunes = machinecontract.ObjectFRASV2LoadMaxSRunes + 1
	tooWideS.Fields.S[0].MaxBytes = tooWideS.Fields.S[0].MaxRunes * 2
	if _, err := Normalize(tooWideS); err == nil || !strings.Contains(err.Error(), "cognition_budget_s_band_invalid") {
		t.Fatalf("v2 S band past fixed load cap must fail Normalize, got: %v", err)
	}
}

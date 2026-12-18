package cognition

import (
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func parseSingleTestEntry(t *testing.T, line string) *index.Entry {
	t.Helper()
	doc, warnings := index.Parse("===/<repository>/===\n" + line + "\n")
	if len(warnings) != 0 || len(doc.Sections) != 1 || len(doc.Sections[0].Entries) != 1 {
		t.Fatalf("unexpected parse result: warnings=%+v sections=%d", warnings, len(doc.Sections))
	}
	return doc.Sections[0].Entries[0]
}

func TestWriteFRASLimitsAndValidateFRASV2Coverage(t *testing.T) {
	wideMeta := []byte("#S quota: C9-8≤5000 C7-4≤200 C3-1≤50\n")

	// 1. Load mode uses fixed readability ceilings and preserves wider Meta #S quota (>4096).
	loadLimits := loadFRASLimits(wideMeta)
	entry4500S := parseSingleTestEntry(t, "main.go[CD9T]: F:main | R:- | A:- | S:"+strings.Repeat("s", 4500))
	if findings := validateFRASV2(entry4500S, loadLimits); len(findings) != 0 {
		t.Fatalf("load mode must accept S within wider Meta quota (5000): %+v", findings)
	}
	entry5001S := parseSingleTestEntry(t, "main.go[CD9T]: F:main | R:- | A:- | S:"+strings.Repeat("s", 5001))
	if findings := validateFRASV2(entry5001S, loadLimits); len(findings) != 1 || findings[0].RuleCode != "fras_s_too_long" {
		t.Fatalf("load mode must reject S above wider Meta quota (5000): %+v", findings)
	}

	// 2. v2 observe write mode guards the load ceiling (4096) and ignores Meta #S quota.
	v2Observe := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve)
	obsLimits := writeFRASLimits(wideMeta, &v2Observe)
	entry200F := parseSingleTestEntry(t, "main.go[CD3T]: F:"+strings.Repeat("f", 200)+" | R:- | A:- | S:"+strings.Repeat("s", 100))
	if findings := validateFRASV2(entry200F, obsLimits); len(findings) != 0 {
		t.Fatalf("v2 observe write limits must allow F=200/S=100 under load ceiling: %+v", findings)
	}

	// 3. v2 enforce write mode uses the v2 policy bands as sole authority (including widened F/R/S).
	v2Wide := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
	v2Wide.Fields.F[0].MaxRunes = 200
	v2Wide.Fields.F[0].MaxBytes = 400
	v2Wide.Fields.R[0].MaxRunes = 400
	v2Wide.Fields.R[0].MaxBytes = 600
	v2Wide.Fields.S[2].MaxRunes = 100
	v2Wide.Fields.S[2].MaxBytes = 200
	wideLimits := writeFRASLimits([]byte("#S quota: C9-8≤600 C7-4≤200 C3-1≤50\n"), &v2Wide)

	entryWideC9 := parseSingleTestEntry(t, "main.go[CD9T]: F:"+strings.Repeat("f", 180)+" | R:"+strings.Repeat("r", 380)+" | A:- | S:-")
	if findings := validateFRASV2(entryWideC9, wideLimits); len(findings) != 0 {
		t.Fatalf("v2 wide enforce policy must allow widened F/R bands: %+v", findings)
	}
	entryWideC3S := parseSingleTestEntry(t, "main.go[CD3T]: F:main | R:- | A:- | S:"+strings.Repeat("s", 80))
	if findings := validateFRASV2(entryWideC3S, wideLimits); len(findings) != 0 {
		t.Fatalf("v2 wide enforce policy must allow S=80 under C3 max 100 even when Meta says 50: %+v", findings)
	}
	entryOverC3S := parseSingleTestEntry(t, "main.go[CD3T]: F:main | R:- | A:- | S:"+strings.Repeat("s", 101))
	if findings := validateFRASV2(entryOverC3S, wideLimits); len(findings) != 1 || findings[0].RuleCode != "fras_s_too_long" {
		t.Fatalf("v2 enforce must reject S above policy band: %+v", findings)
	}

	// 4. v1 write mode consults Meta #S quota and standard FRAS v2 limits.
	v1Policy := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
	v1Limits := writeFRASLimits([]byte("#S quota: C9-8≤600 C7-4≤200 C3-1≤50\n"), &v1Policy)
	if findings := validateFRASV2(entryWideC3S, v1Limits); len(findings) != 1 || findings[0].RuleCode != "fras_s_too_long" {
		t.Fatalf("v1 write limits must reject C3 S=80 above Meta 50: %+v", findings)
	}
}

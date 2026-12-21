package authoringcontract

import (
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

// Under an enforced budget the effective R rune and byte limits of every
// importance band are in the contract, derived from cognitionbudget's shared
// projection; observe mode adds nothing.
func TestTheContractStatesTheEnforcedRBudget(t *testing.T) {
	enforce := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
	rBands := cognitionbudget.EffectiveRFieldBands(enforce.R)
	wantEN := "C9<=360 runes/542 bytes, C8<=360 runes/422 bytes, C7-5<=272 runes/272 bytes, C4-1<=152 runes/152 bytes"
	if got := formatEffectiveRBands(rBands, textassets.DefaultLocale); got != wantEN {
		t.Fatalf("en-US R bands = %q, want %q", got, wantEN)
	}
	wantZH := "C9<=360字/542字节、C8<=360字/422字节、C7-5<=272字/272字节、C4-1<=152字/152字节"
	if got := formatEffectiveRBands(rBands, textassets.LegacyLocale); got != wantZH {
		t.Fatalf("zh-CN R bands = %q, want %q", got, wantZH)
	}
	for locale, want := range map[string]string{
		textassets.DefaultLocale: wantEN,
		textassets.LegacyLocale:  wantZH,
	} {
		template, err := textassets.Render(locale, textassets.TemplateVolumeMeta, machinecontract.NumericText())
		if err != nil {
			t.Fatal(err)
		}
		meta := []byte(template)
		with, err := BuildWithBudget(meta, []string{"code"}, locale, &enforce)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(with.Instructions, "\n"), want) {
			t.Fatalf("%s enforced R budget is missing %q: %v", locale, want, with.Instructions)
		}
		observe := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeObserve)
		without, err := BuildWithBudget(meta, []string{"code"}, locale, &observe)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := Build(meta, []string{"code"}, locale)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(without.Instructions, "\n") != strings.Join(plain.Instructions, "\n") {
			t.Fatalf("%s observe mode must not change the contract", locale)
		}
	}
}

func TestTheContractStatesTheUnifiedV2Budget(t *testing.T) {
	enforce := cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce)
	for locale, wants := range map[string][]string{
		textassets.DefaultLocale: {
			"F: C9-8<=160 runes/320 bytes, C7-5<=120 runes/240 bytes, C4-1<=80 runes/160 bytes",
			"R: C9<=360 runes/542 bytes, C8<=360 runes/422 bytes, C7-5<=272 runes/272 bytes, C4-1<=152 runes/152 bytes",
			"S: C9-8<=600 runes/1200 bytes, C7-4<=200 runes/400 bytes, C3-1<=50 runes/100 bytes",
		},
		textassets.LegacyLocale: {
			"F: C9-8<=160字/320字节、C7-5<=120字/240字节、C4-1<=80字/160字节",
			"R: C9<=360字/542字节、C8<=360字/422字节、C7-5<=272字/272字节、C4-1<=152字/152字节",
			"S: C9-8<=600字/1200字节、C7-4<=200字/400字节、C3-1<=50字/100字节",
		},
	} {
		template, err := textassets.Render(locale, textassets.TemplateVolumeMeta, machinecontract.NumericText())
		if err != nil {
			t.Fatal(err)
		}
		built, err := BuildWithBudget([]byte(template), []string{"code"}, locale, &enforce)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(built.Instructions, "\n")
		for _, want := range wants {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s v2 unified budget missing %q:\n%s", locale, want, joined)
			}
		}
		if strings.Contains(joined, "effective S token ceilings") || strings.Contains(joined, "S token 上限") {
			t.Fatalf("%s v2 contract must not emit legacy v1 S token line:\n%s", locale, joined)
		}
	}
}

func TestEnforcedRBudgetSaturatesLargeCustomTokens(t *testing.T) {
	policy := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
	policy.R[0].MaxTokens = int(int64(1) << 62)
	for locale, want := range map[string]string{
		textassets.DefaultLocale: "C9<=360 runes/1440 bytes",
		textassets.LegacyLocale:  "C9<=360字/1440字节",
	} {
		template, err := textassets.Render(locale, textassets.TemplateVolumeMeta, machinecontract.NumericText())
		if err != nil {
			t.Fatal(err)
		}
		built, err := BuildWithBudget([]byte(template), []string{"code"}, locale, &policy)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(built.Instructions, "\n")
		if !strings.Contains(joined, want) {
			t.Fatalf("%s huge custom R budget must saturate to %q, got:\n%s", locale, want, joined)
		}
		if strings.Contains(joined, "C9<=-") {
			t.Fatalf("%s huge custom R budget overflowed to negative limit:\n%s", locale, joined)
		}
	}
}

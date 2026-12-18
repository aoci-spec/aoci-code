package mcptools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/cognitionoptimization"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestV2BudgetEnforcesCBandedFAndUTF8Bytes(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	// Ensure C4 is declared in the fixture Meta dictionary so we test the C4 boundary directly.
	meta := volumeFileText(t, root, "aoci.meta.txt")
	meta = strings.ReplaceAll(meta, "9 8 7 5 3 1", "9 8 7 5 4 3 1")
	writeVolumeTestFile(t, root, "aoci.meta.txt", meta)
	activateEnforceBudgetPolicy(t, root, cognitionbudget.DefaultPolicy(machinecontract.BudgetModeEnforce))

	submit := func(c int, f, s string) autoResult {
		t.Helper()
		line := fmt.Sprintf("main.go[CD%dS]: F:%s | R:- | A:main | S:%s", c, f, s)
		return decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
			Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"), NewEntry: line,
		}}))
	}

	// C4 (low band): F <= 80 runes / 160 bytes.
	if res := submit(4, strings.Repeat("a", 80), "-"); res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("C4 F=80 ASCII must apply: %+v", res)
	}
	before := volumeFileText(t, root, "aoci.code.txt")
	res := submit(4, strings.Repeat("a", 81), "-")
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "F" || res.Findings[0].RuleCode != "entry_field_budget_exceeded" ||
		res.Findings[0].Expected != "max_runes=80,max_bytes=160" ||
		res.Findings[0].Actual != "actual_runes=81,actual_bytes=81" {
		t.Fatalf("C4 F=81 ASCII must fail with exact v2 rune/byte finding: %+v", res)
	}
	if volumeFileText(t, root, "aoci.code.txt") != before {
		t.Fatal("refused v2 F overrun must write nothing")
	}

	// C4 Chinese: 53 chars = 159 bytes passes; 54 chars = 162 bytes fails on UTF-8 bytes despite 54 <= 80 runes.
	if res := submit(4, strings.Repeat("汉", 53), "-"); res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("C4 F=53 CJK (159B) must apply: %+v", res)
	}
	res = submit(4, strings.Repeat("汉", 54), "-")
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "F" || res.Findings[0].Expected != "max_runes=80,max_bytes=160" ||
		res.Findings[0].Actual != "actual_runes=54,actual_bytes=162" {
		t.Fatalf("C4 F=54 CJK (162B) must fail UTF-8 byte ceiling: %+v", res)
	}

	// C change: upgrading C4 -> C8 allows F=140 ASCII; downgrading C8 -> C3 rejects F=140 ASCII.
	if res := submit(8, strings.Repeat("a", 140), "-"); res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("C8 F=140 ASCII must apply: %+v", res)
	}
	res = submit(3, strings.Repeat("a", 140), "-")
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "F" || res.Findings[0].Expected != "max_runes=80,max_bytes=160" {
		t.Fatalf("downgrading to C3 with F=140 must fail against C3 limit: %+v", res)
	}

	// S byte ceiling under v2: C3 S=34 CJK (102B > 100B) fails while 33 CJK (99B) passes.
	if res := submit(3, "ok", strings.Repeat("约", 33)); res.Status != autoStatusApplied {
		t.Fatalf("C3 S=33 CJK (99B) must apply: %+v", res)
	}
	res = submit(3, "ok", strings.Repeat("约", 34))
	if res.Status != autoStatusRepairRequired || res.FormalWritesStarted || len(res.Findings) != 1 ||
		res.Findings[0].Field != "S" || res.Findings[0].Expected != "max_runes=50,max_bytes=100" ||
		res.Findings[0].Actual != "actual_runes=34,actual_bytes=102" {
		t.Fatalf("C3 S=34 CJK (102B) must fail v2 S byte limit: %+v", res)
	}
}

func TestV2LoaderKeepsOldLongC3FAndOptimizationPrioritizesIt(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	// Author C3 F=140 under v1 policy (valid in 0.2.0).
	activateEnforceBudgetPolicy(t, root, cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce))
	longF := strings.Repeat("a", 140)
	line := "main.go[CD3S]: F:" + longF + " | R:- | A:main | S:-"
	res := decodeAutoResult(t, handleMCPUpdateBatch(root, "test-version", []updateEntryItemIn{{
		Path: "main.go", SourceSHA256: sourceSHA256(t, root, "main.go"), NewEntry: line,
	}}))
	if res.Status != autoStatusApplied || res.Applied != 1 {
		t.Fatalf("v1 repo must accept C3 F=140: %+v", res)
	}

	// cognition.Load must always load the existing index without rejecting C3 F=140.
	set, err := cognition.Load(root, "aoci.txt")
	if err != nil || set == nil {
		t.Fatalf("cognition.Load must never reject existing C3 F=140 entry: %v", err)
	}

	// Under v2 observe, cognitionoptimization.Select must rank the F-violating C3 entry above a compliant C9 entry.
	sha := sourceSHA256(t, root, "main.go")
	sel, err := cognitionoptimization.Select([]cognitionoptimization.AlignedEntry{
		{ObjectRef: "code:ok.go", Path: "ok.go", SourceSHA256: sha, ExistingEntry: "ok.go[CD9S]: F:short | R:- | A:- | S:short constraint"},
		{ObjectRef: "code:main.go", Path: "main.go", SourceSHA256: sha, ExistingEntry: line},
	}, cognitionbudget.DefaultPolicy(machinecontract.BudgetModeObserve), cognitionoptimization.SelectOptions{})
	if err != nil {
		t.Fatalf("optimization select under v2: %v", err)
	}
	if len(sel.Batch) != 2 || sel.Batch[0].Path != "main.go" || sel.Batch[0].MaxPressureBasisPoint == 0 {
		t.Fatalf("expected F-violating C3 entry ranked first with positive max pressure, got: %+v", sel.Batch)
	}
}

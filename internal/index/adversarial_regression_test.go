package index

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestEntryTagSpanMatchesBracketedColonFilename(t *testing.T) {
	line := "foo[bar]:baz.go[CG7T]: F:Handles bracketed colon names | R:- | A:- | S:-"
	nameEnd, tagStart, tagEnd, ok := EntryTagSpan(line)
	if !ok {
		t.Fatalf("EntryTagSpan failed on valid line: %q", line)
	}
	if gotName := line[:nameEnd]; gotName != "foo[bar]:baz.go" {
		t.Fatalf("name=%q, want %q", gotName, "foo[bar]:baz.go")
	}
	if gotTag := line[tagStart:tagEnd]; gotTag != "CG7T" {
		t.Fatalf("tag=%q, want %q", gotTag, "CG7T")
	}
}

func TestBatchEditorFirstEditNonEntryRebuildsIndexes(t *testing.T) {
	raw := "#AOCI-CODE-VOLUME: 1\n\n===/<repository>/===\na.go[CG7T]: F:Alpha | R:- | A:- | S:-\n"
	ed := NewBatchEditor(raw, "/repo")
	if err := ed.ReplaceForPath("a.go", "a.go[CG7T]: F:Alpha | R:- | A:- | S:-", "# comment replacing entry"); err != nil {
		t.Fatalf("ReplaceForPath failed: %v", err)
	}
	if ed.FindEntry("a.go") != nil {
		t.Fatalf("FindEntry still returned removed entry after first-edit non-Entry replacement")
	}
	if !strings.Contains(ed.Text(), "# comment replacing entry") {
		t.Fatalf("Text() missing replacement line: %q", ed.Text())
	}
}

func TestMultiBOMParityAcrossLocaleAndRelocate(t *testing.T) {
	raw := "\ufeff\ufeff#Locale: en-US\n===/old/root/===\na.go[CG7T]: F:Alpha | R:- | A:- | S:-\n"
	loc, explicit, err := DetectLocale(raw)
	if err != nil || !explicit || loc != "en-US" {
		t.Fatalf("DetectLocale(double BOM) = (%q, %v, %v), want (en-US, true, nil)", loc, explicit, err)
	}
	replaced, err := ReplaceLocaleMarker([]byte(raw), "zh-CN")
	if err != nil {
		t.Fatalf("ReplaceLocaleMarker(double BOM) failed: %v", err)
	}
	if !strings.HasPrefix(string(replaced), "\ufeff\ufeff#Locale: zh-CN\n") {
		t.Fatalf("ReplaceLocaleMarker lost double BOM or marker: %q", string(replaced))
	}
	relocated, changed, err := RelocateSectionRoots(raw, "/old/root")
	if err != nil || changed != 1 || !strings.HasPrefix(relocated, "\ufeff\ufeff#Locale: en-US\n===/<repository>/===\n") {
		t.Fatalf("RelocateSectionRoots(double BOM) = (%q, %d, %v)", relocated, changed, err)
	}
}

func TestSQuotaIgnoresNearMissAfterValidDeclaration(t *testing.T) {
	header := "#S配额: C9<=200 C7-8<=150\n#S配额说明: C9<=50\n"
	q := ExtractSQuotaThresholds(header)
	if q.unrecognizedName != "" {
		t.Fatalf("near-miss after valid #S quota overwrote unrecognizedName=%q", q.unrecognizedName)
	}
	if got, ok := q.quotas[9]; !ok || got != 200 {
		t.Fatalf("C9 quota = (%d, %v), want (200, true)", got, ok)
	}
}

func TestEScaleRejectsGreaterThanMaxIntOverflow(t *testing.T) {
	spec := fmt.Sprintf("L-large>%d", math.MaxInt)
	if _, ok := parseEScaleSpec(spec); ok {
		t.Fatalf("parseEScaleSpec(%q) should reject >MaxInt overflow", spec)
	}
}

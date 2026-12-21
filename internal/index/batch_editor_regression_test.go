package index

import (
	"strings"
	"testing"
)

func TestBatchEditorPruneEmptySectionsRefreshesRelPaths(t *testing.T) {
	initial := strings.Join([]string{
		"#AOCI-CODE-VOLUME: 1",
		"",
		"===/old/repo/a/===",
		"x.go[CG5T]: F:a | R:- | A:- | S:-",
		"",
		"===/old/repo/b/===",
		"y.go[CG5T]: F:b | R:- | A:- | S:-",
		"",
	}, "\n")
	repoRoot := "/new/checkout"
	ed := NewBatchEditor(initial, repoRoot)
	if err := ed.RemoveForPath("a/x.go", "x.go[CG5T]: F:a | R:- | A:- | S:-"); err != nil {
		t.Fatalf("RemoveForPath failed: %v", err)
	}
	// After pruning section a, compare BatchEditor output against sequential
	// RemoveEntryForPath + InsertEntry on the relocated single remaining section.
	seqText, err := RemoveEntryForPath(initial, repoRoot, "a/x.go", "x.go[CG5T]: F:a | R:- | A:- | S:-")
	if err != nil {
		t.Fatalf("RemoveEntryForPath failed: %v", err)
	}
	if ed.Text() != seqText {
		t.Fatalf("BatchEditor diverged after prune:\ngot:\n%s\nwant:\n%s", ed.Text(), seqText)
	}
	// Ensure FindEntry matches what a fresh Parse+ResolveRelPaths sees.
	freshDoc, _ := Parse(seqText)
	ResolveRelPaths(freshDoc, repoRoot)
	var wantRel string
	for _, s := range freshDoc.Sections {
		for _, e := range s.Entries {
			wantRel = e.RelPath
		}
	}
	if got := ed.FindEntry(wantRel); got == nil {
		t.Fatalf("BatchEditor.FindEntry(%q) returned nil after section prune", wantRel)
	}
}

func TestBatchEditorZeroMutationOnError(t *testing.T) {
	initial := strings.Join([]string{
		"#AOCI-CODE-VOLUME: 1",
		"",
		"===/<repository>/===",
		"#hash.go[CG5T]: F:old | R:- | A:- | S:-",
		"#hash.go[CG5T]: F:cur | R:- | A:- | S:-",
		"",
	}, "\n")
	ed := NewBatchEditor(initial, "/repo")
	if err := ed.ReplaceForPath("#hash.go", "wrong line", "#hash.go[CG5T]: F:new | R:- | A:- | S:-"); err == nil {
		t.Fatal("expected ReplaceForPath mismatch error")
	}
	if ed.Text() != initial {
		t.Fatalf("failed ReplaceForPath mutated editor text:\ngot:\n%s\nwant:\n%s", ed.Text(), initial)
	}
}

func TestParserBracketColonFilenameAndBareCR(t *testing.T) {
	line := "foo[bar]:baz.go[CG7T]: F:Handles route | R:- | A:- | S:-"
	m := matchEntryLine(line)
	if m == nil || m[1] != "foo[bar]:baz.go" || m[2] != "CG7T" {
		t.Fatalf("unexpected matchEntryLine result for bracket-colon filename: %#v", m)
	}
	vs := ValidateEntryLineWith("a.go", "a.go[CG7T]: F:ok\rbad | R:- | A:- | S:-", nil)
	if !HasError(vs) {
		t.Fatalf("expected bare CR to be rejected as error, got %#v", vs)
	}
}

func TestBOMLocaleAndRelocate(t *testing.T) {
	bomRoot := "\ufeff#Locale: en-US\n#AOCI-ROOT-MANIFEST: 1\n"
	loc, explicit, err := DetectLocale(bomRoot)
	if err != nil || !explicit || loc != "en-US" {
		t.Fatalf("DetectLocale with BOM failed: loc=%q explicit=%v err=%v", loc, explicit, err)
	}
	replaced, err := ReplaceLocaleMarker([]byte(bomRoot), "zh-CN")
	if err != nil {
		t.Fatalf("ReplaceLocaleMarker with BOM failed: %v", err)
	}
	if strings.Count(string(replaced), "#Locale:") != 1 || !strings.HasPrefix(string(replaced), "\ufeff#Locale: zh-CN") {
		t.Fatalf("ReplaceLocaleMarker corrupted BOM document: %q", string(replaced))
	}

	bomCode := "\ufeff===/old/repo/===\na.go[CG5T]: F:ok | R:- | A:- | S:-\n"
	relocated, changed, err := RelocateSectionRoots(bomCode, "/new/repo")
	if err != nil || changed != 1 || !strings.HasPrefix(relocated, "\ufeff===/<repository>/===") {
		t.Fatalf("RelocateSectionRoots with BOM failed: changed=%d err=%v out=%q", changed, err, relocated)
	}
}

func TestSContentLengthSpacesAndMultiDigitVariant(t *testing.T) {
	if n := sContentLength("a.go[CG5T]: F:x | R:- | A:- |  S:hello"); n != 5 {
		t.Fatalf("expected 5 runes for spaced S:, got %d", n)
	}
	if n := sContentLength("a.go[CG5T]: F:x | R:- | A:- | S10:hello"); n != 5 {
		t.Fatalf("expected 5 runes for S10:, got %d", n)
	}
}

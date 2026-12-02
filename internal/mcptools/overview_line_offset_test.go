package mcptools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/index"
)

// referenceOverviewObjectLineOffset preserves the original O(lineNumber) scan
// strictly as a test oracle for differential and fuzz verification.
func referenceOverviewObjectLineOffset(content string, lineNumber int, expectedLine string) (int, error) {
	if lineNumber < 1 {
		return 0, fmt.Errorf("overview_cognition_sequence_line_invalid")
	}
	offset := 0
	for line := 1; line < lineNumber; line++ {
		newline := strings.IndexByte(content[offset:], '\n')
		if newline < 0 {
			return 0, fmt.Errorf("overview_cognition_sequence_line_missing")
		}
		offset += newline + 1
	}
	end := len(content)
	if newline := strings.IndexByte(content[offset:], '\n'); newline >= 0 {
		end = offset + newline
	}
	actual := strings.TrimSuffix(content[offset:end], "\r")
	if actual != expectedLine {
		return 0, fmt.Errorf("overview_cognition_sequence_line_mismatch")
	}
	return offset, nil
}

func assertLineOffsetEqual(t *testing.T, label string, idx overviewLineIndex, content string, lineNumber int, expectedLine string) {
	t.Helper()
	gotOff, gotErr := idx.lineOffset(lineNumber, expectedLine)
	wantOff, wantErr := referenceOverviewObjectLineOffset(content, lineNumber, expectedLine)
	if (gotErr == nil) != (wantErr == nil) {
		t.Fatalf("%s line=%d: error presence mismatch: got %v, want %v", label, lineNumber, gotErr, wantErr)
	}
	if gotErr != nil && gotErr.Error() != wantErr.Error() {
		t.Fatalf("%s line=%d: error mismatch: got %q, want %q", label, lineNumber, gotErr.Error(), wantErr.Error())
	}
	if gotOff != wantOff {
		t.Fatalf("%s line=%d: offset mismatch: got %d, want %d", label, lineNumber, gotOff, wantOff)
	}
}

func TestOverviewLineIndexMatchesReference(t *testing.T) {
	longS := strings.Repeat("constraint-segment-", 3500) // > 64 KiB single line

	codeLF := strings.Join([]string{
		"#AOCI-CODE-VOLUME: 1",
		"===Sources/repo/pkg/===",
		"alpha.go[CM7S]: F:core parser | R:beta.go | A:Parse | S:keep deterministic order",
		"beta.go[DM5]: F:helper utils | R:- | A:- | S:-",
		"===Sources/repo/empty/===",
		"===Sources/repo/superseded/===",
		"#gamma.go[CM5]: F:old superseded copy | R:- | A:- | S:-",
		"gamma.go[CM6S]: F:active replacement | R:alpha.go | A:Run | S:replaces superseded copy",
		"===Sources/repo/long/===",
		"huge.go[CM8S]: F:wide line | R:- | A:Export | S:" + longS,
		"",
	}, "\n")

	codeCRLF := strings.ReplaceAll(codeLF, "\n", "\r\n")
	codeBOM := "\ufeff" + codeLF
	codeBOMCRLF := "\ufeff\ufeff" + codeCRLF
	codeNoTrailingLF := strings.TrimSuffix(codeLF, "\n")

	dbVolume := strings.Join([]string{
		"#AOCI-DATABASE-VOLUME: 1",
		"===DB:primary/public===",
		"#users[TB6]: F:superseded users copy | R:- | A:- | S:-",
		"users[TB8S]: F:account identity table | R:orders | A:id,email | S:unique email index",
		"===DB:primary/empty_schema===",
		"===DB:primary/audit===",
		"events[TB5]: F:append-only audit log | R:users | A:id,user_id | S:never delete rows",
	}, "\n") // intentionally no trailing newline

	cases := []struct {
		name string
		raw  string
	}{
		{name: "code_lf_with_empty_section_superseded_and_long_line", raw: codeLF},
		{name: "code_crlf", raw: codeCRLF},
		{name: "code_bom_lf", raw: codeBOM},
		{name: "code_double_bom_crlf", raw: codeBOMCRLF},
		{name: "code_no_trailing_lf", raw: codeNoTrailingLF},
		{name: "database_volume_no_trailing_lf", raw: dbVolume},
		{name: "database_volume_bom_crlf", raw: "\ufeff" + strings.ReplaceAll(dbVolume, "\n", "\r\n") + "\r\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, _ := index.Parse(tc.raw)
			index.ResolveRelPaths(doc, "/repo")
			idx := newOverviewLineIndex(tc.raw)

			entryCount := 0
			for _, section := range doc.Sections {
				for _, entry := range section.Entries {
					entryCount++
					assertLineOffsetEqual(t, tc.name, idx, tc.raw, entry.LineNo, entry.FullLine)
					// Mismatched expectedLine must produce the exact same mismatch error.
					assertLineOffsetEqual(t, tc.name+":mismatch", idx, tc.raw, entry.LineNo, entry.FullLine+"!")
				}
			}
			if entryCount == 0 {
				t.Fatalf("%s: expected parsed entries > 0", tc.name)
			}

			// Boundary error cases: invalid (<1), final line, and beyond EOF.
			assertLineOffsetEqual(t, tc.name+":zero", idx, tc.raw, 0, "")
			assertLineOffsetEqual(t, tc.name+":neg", idx, tc.raw, -5, "")
			totalLines := strings.Count(tc.raw, "\n") + 1
			assertLineOffsetEqual(t, tc.name+":eof_line", idx, tc.raw, totalLines, "")
			assertLineOffsetEqual(t, tc.name+":past_eof", idx, tc.raw, totalLines+1, "")
			assertLineOffsetEqual(t, tc.name+":way_past_eof", idx, tc.raw, totalLines+100, "")

			// Verify legacyOverviewSequence matches reference offsets end to end.
			seq, err := legacyOverviewSequence(doc, tc.raw)
			if err != nil {
				t.Fatalf("%s: legacyOverviewSequence failed: %v", tc.name, err)
			}
			if len(seq) != entryCount {
				t.Fatalf("%s: legacyOverviewSequence count=%d want=%d", tc.name, len(seq), entryCount)
			}
			pos := 0
			for _, section := range doc.Sections {
				if section.AbsPath == "" {
					continue
				}
				for _, entry := range section.Entries {
					wantOff, wantErr := referenceOverviewObjectLineOffset(tc.raw, entry.LineNo, entry.FullLine)
					if wantErr != nil {
						t.Fatalf("%s: reference failed unexpectedly: %v", tc.name, wantErr)
					}
					if seq[pos].ContentOffset != wantOff {
						t.Fatalf("%s: entry %d ContentOffset=%d want=%d", tc.name, pos, seq[pos].ContentOffset, wantOff)
					}
					pos++
				}
			}
		})
	}

	// Edge raw strings not shaped as full volumes.
	edgeStrings := []string{"", "\n", "\r\n", "\r\r\n", "single", "a\nb", "a\nb\n", "\ufeffonly"}
	for i, raw := range edgeStrings {
		label := fmt.Sprintf("edge_%d", i)
		idx := newOverviewLineIndex(raw)
		maxLine := strings.Count(raw, "\n") + 3
		for lineNo := -1; lineNo <= maxLine; lineNo++ {
			assertLineOffsetEqual(t, label, idx, raw, lineNo, "")
			assertLineOffsetEqual(t, label+":x", idx, raw, lineNo, "single")
		}
	}

	// Multi-volume buildVolumeOverviewBody concatenation: Root (0 objects) + Meta (0 objects)
	// + Code (BOM+CRLF, no trailing LF) + Database (LF, no trailing LF).
	codeDoc, _ := index.Parse(codeNoTrailingLF)
	index.ResolveRelPaths(codeDoc, "/repo")
	codeRaw := []byte("\ufeff" + strings.ReplaceAll(codeNoTrailingLF, "\n", "\r\n"))
	codeObjects := make([]cognition.Object, 0)
	for _, sec := range codeDoc.Sections {
		for _, entry := range sec.Entries {
			codeObjects = append(codeObjects, cognition.Object{
				VolumeID: "code", Kind: "code", Name: entry.Filename,
				CanonicalRef: entry.RelPath, Entry: entry, SourceLineNumber: entry.LineNo,
			})
		}
	}

	dbDoc, _ := index.Parse(dbVolume)
	index.ResolveRelPaths(dbDoc, "/repo")
	dbRaw := []byte(dbVolume)
	dbObjects := make([]cognition.Object, 0)
	for _, sec := range dbDoc.Sections {
		for _, entry := range sec.Entries {
			dbObjects = append(dbObjects, cognition.Object{
				VolumeID: "database", Kind: "database", Name: entry.Filename,
				CanonicalRef: "db:" + entry.Filename, Entry: entry, SourceLineNumber: entry.LineNo,
			})
		}
	}

	view := cognition.ScopeView{
		ObjectCount: len(codeObjects) + len(dbObjects),
		Assets: []*cognition.Asset{
			{Descriptor: cognition.Descriptor{ID: "root", Kind: "root", Path: "aoci.txt"}, SHA256: "rootsha", Raw: []byte("#AOCI-ROOT-MANIFEST: 1")},
			{Descriptor: cognition.Descriptor{ID: "meta", Kind: "meta", Path: "aoci.meta.txt"}, SHA256: "metasha", Raw: []byte("#AOCI-META: 1\n")},
			{Descriptor: cognition.Descriptor{ID: "code", Kind: "code", Path: "aoci.code.txt"}, SHA256: "codesha", Raw: codeRaw, ObjectCount: len(codeObjects), Objects: codeObjects},
			{Descriptor: cognition.Descriptor{ID: "database", Kind: "database", Path: "aoci.database.txt"}, SHA256: "dbsha", Raw: dbRaw, ObjectCount: len(dbObjects), Objects: dbObjects},
		},
	}

	body, seq, err := buildVolumeOverviewBody(view)
	if err != nil {
		t.Fatalf("buildVolumeOverviewBody failed: %v", err)
	}
	if len(seq) != view.ObjectCount {
		t.Fatalf("buildVolumeOverviewBody sequence len=%d want=%d", len(seq), view.ObjectCount)
	}

	// Recompute exact expected offsets using the reference function per asset.
	var refBuilder strings.Builder
	refPos := 0
	for _, asset := range view.Assets {
		fmt.Fprintf(&refBuilder, "──────────────────────────────\nAOCI Cognition Asset: id=%s kind=%s path=%s sha256=%s object_count=%d\n──────────────────────────────\n",
			asset.Descriptor.ID, asset.Descriptor.Kind, asset.Descriptor.Path, asset.SHA256, asset.ObjectCount)
		assetStart := refBuilder.Len()
		refBuilder.Write(asset.Raw)
		raw := string(asset.Raw)
		for _, obj := range asset.Objects {
			wantOff, wantErr := referenceOverviewObjectLineOffset(raw, obj.SourceLineNumber, obj.Entry.FullLine)
			if wantErr != nil {
				t.Fatalf("reference offset failed for %s: %v", obj.CanonicalRef, wantErr)
			}
			if seq[refPos].ContentOffset != assetStart+wantOff {
				t.Fatalf("multi-volume %s ContentOffset=%d want=%d", obj.CanonicalRef, seq[refPos].ContentOffset, assetStart+wantOff)
			}
			// Verify the slice at ContentOffset in body starts with the exact Entry line.
			gotSlice := body[seq[refPos].ContentOffset : seq[refPos].ContentOffset+len(obj.Entry.FullLine)]
			if gotSlice != obj.Entry.FullLine {
				t.Fatalf("multi-volume %s body slice=%q want=%q", obj.CanonicalRef, gotSlice, obj.Entry.FullLine)
			}
			refPos++
		}
		if len(asset.Raw) == 0 || asset.Raw[len(asset.Raw)-1] != '\n' {
			refBuilder.WriteByte('\n')
		}
	}
	if body != refBuilder.String() {
		t.Fatalf("buildVolumeOverviewBody output bytes differed from reference")
	}
}

// FuzzOverviewLineIndexMatchesReference proves that newOverviewLineIndex.lineOffset
// produces the exact same byte offset and error string as the original O(lineNumber)
// reference scan for arbitrary content, line numbers, and expected lines.
func FuzzOverviewLineIndexMatchesReference(f *testing.F) {
	f.Add("", 1, "")
	f.Add("", 0, "")
	f.Add("", 2, "")
	f.Add("alpha\nbeta\n", 1, "alpha")
	f.Add("alpha\nbeta\n", 2, "beta")
	f.Add("alpha\nbeta\n", 3, "")
	f.Add("alpha\nbeta\n", 4, "")
	f.Add("alpha\r\nbeta\r\n", 2, "beta")
	f.Add("alpha\r\r\nbeta", 1, "alpha\r")
	f.Add("\ufeff#AOCI-CODE-VOLUME: 1\r\n===dir===\r\n#old\r\na.go[CM5]: F:x | R:- | A:- | S:-", 4, "a.go[CM5]: F:x | R:- | A:- | S:-")
	f.Add("no-newline-at-end", 1, "no-newline-at-end")
	f.Add("no-newline-at-end", 2, "")
	f.Add(strings.Repeat("x", 4096)+"\nend", 2, "end")

	f.Fuzz(func(t *testing.T, content string, lineNumber int, expectedLine string) {
		idx := newOverviewLineIndex(content)
		assertLineOffsetEqual(t, "fuzz", idx, content, lineNumber, expectedLine)

		// Also probe exact matching lines from the fuzzed content so valid lookups
		// (not only random mismatches) are exercised heavily.
		totalLines := len(idx.starts)
		checkLine := func(ln int) {
			start := idx.starts[ln-1]
			end := len(content)
			if ln < totalLines {
				end = idx.starts[ln] - 1
			}
			exact := strings.TrimSuffix(content[start:end], "\r")
			assertLineOffsetEqual(t, "fuzz_exact", idx, content, ln, exact)
			assertLineOffsetEqual(t, "fuzz_miss", idx, content, ln, exact+"!")
		}
		if len(content) <= 4096 && totalLines <= 64 {
			for ln := 1; ln <= totalLines; ln++ {
				checkLine(ln)
			}
		} else if totalLines > 0 {
			checkLine(1)
			if totalLines > 2 {
				checkLine(totalLines / 2)
			}
			if totalLines > 1 {
				checkLine(totalLines)
			}
		}
		assertLineOffsetEqual(t, "fuzz_past_eof", idx, content, totalLines+1, "")
	})
}

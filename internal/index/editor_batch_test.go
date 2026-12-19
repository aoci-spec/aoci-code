package index

import (
	"fmt"
	"strings"
	"testing"
)

func TestBatchEditorByteIdenticalToSequentialPrimitives(t *testing.T) {
	type op struct {
		kind    string // "insert", "replace", "remove"
		rel     string
		oldLine string
		newLine string
	}

	cases := []struct {
		name    string
		root    string
		initial string
		ops     []op
	}{
		{
			name:    "fresh_empty_index_creates_root_anchor_and_sorted_sections",
			root:    "/work/repo",
			initial: "#AOCI-CODE-VOLUME: 1\n",
			ops: []op{
				{kind: "insert", rel: "pkg/z.go", newLine: "z.go[CG7T]: F:Handles z | R:- | A:- | S:-"},
				{kind: "insert", rel: "pkg/a.go", newLine: "a.go[CG7T]: F:Handles a | R:- | A:- | S:-"},
				{kind: "insert", rel: "pkg/m.go", newLine: "m.go[CG7T]: F:Handles m | R:- | A:- | S:-"},
				{kind: "insert", rel: "main.go", newLine: "main.go[CG8T]: F:Starts app | R:- | A:- | S:-"},
				{kind: "insert", rel: "cmd/run.go", newLine: "run.go[CG7T]: F:Runs command | R:- | A:- | S:-"},
			},
		},
		{
			name: "mixed_replace_insert_remove_with_empty_section_pruning_and_root_anchor",
			root: "/work/repo",
			initial: strings.Join([]string{
				"#AOCI-CODE-VOLUME: 1",
				"",
				"===/<repository>/===",
				"root.go[CG7T]: F:Root file | R:- | A:- | S:-",
				"",
				"===/<repository>/alpha/===",
				"a.go[CG7T]: F:Alpha a | R:- | A:- | S:-",
				"b.go[CG7T]: F:Alpha b | R:- | A:- | S:-",
				"",
				"===/<repository>/beta/===",
				"only.go[CG5T]: F:Beta only | R:- | A:- | S:-",
				"",
				"# trailing negative-space note",
			}, "\n") + "\n",
			ops: []op{
				{
					kind:    "replace",
					rel:     "alpha/a.go",
					oldLine: "a.go[CG7T]: F:Alpha a | R:- | A:- | S:-",
					newLine: "a.go[CG8T]: F:Alpha a updated | R:- | A:- | S:Updated constraint",
				},
				{kind: "remove", rel: "beta/only.go", oldLine: "only.go[CG5T]: F:Beta only | R:- | A:- | S:-"},
				{kind: "remove", rel: "root.go", oldLine: "root.go[CG7T]: F:Root file | R:- | A:- | S:-"},
				{kind: "insert", rel: "alpha/aa.go", newLine: "aa.go[CG7T]: F:Alpha aa | R:- | A:- | S:-"},
				{kind: "insert", rel: "gamma/new.go", newLine: "new.go[CG7T]: F:Gamma new | R:- | A:- | S:-"},
				{kind: "insert", rel: "beta/reborn.go", newLine: "reborn.go[CG5T]: F:Beta reborn | R:- | A:- | S:-"},
			},
		},
		{
			name: "crlf_and_identical_lines_in_two_sections",
			root: "/work/repo",
			initial: strings.Join([]string{
				"#AOCI-CODE-VOLUME: 1",
				"",
				"===/<repository>/===",
				"",
				"===/<repository>/a/===",
				"index.ts[CG5T]: F:Re-exports module | R:- | A:- | S:-",
				"",
				"===/<repository>/b/===",
				"index.ts[CG5T]: F:Re-exports module | R:- | A:- | S:-",
			}, "\r\n") + "\r\n",
			ops: []op{
				{
					kind:    "replace",
					rel:     "a/index.ts",
					oldLine: "index.ts[CG5T]: F:Re-exports module | R:- | A:- | S:-",
					newLine: "index.ts[CG5T]: F:Re-exports a | R:- | A:- | S:-",
				},
				{
					kind:    "remove",
					rel:     "b/index.ts",
					oldLine: "index.ts[CG5T]: F:Re-exports module | R:- | A:- | S:-",
				},
			},
		},
		{
			name: "utf8_bom_and_superseded_hash_named_copies",
			root: "/work/repo",
			initial: "\uFEFF" + strings.Join([]string{
				"#AOCI-CODE-VOLUME: 1",
				"",
				"===/<repository>/===",
				"#note.txt[CG3T]: F:Old superseded copy | R:- | A:- | S:-",
				"#note.txt[CG3T]: F:Latest copy | R:- | A:- | S:-",
				"app.go[CG7T]: F:Main app | R:- | A:- | S:-",
			}, "\n") + "\n",
			ops: []op{
				{
					kind:    "replace",
					rel:     "app.go",
					oldLine: "app.go[CG7T]: F:Main app | R:- | A:- | S:-",
					newLine: "app.go[CG8T]: F:Main app v2 | R:- | A:- | S:-",
				},
				{kind: "insert", rel: "util.go", newLine: "util.go[CG5T]: F:Utility helper | R:- | A:- | S:-"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seq := tc.initial
			for i, o := range tc.ops {
				var err error
				switch o.kind {
				case "insert":
					seq, err = InsertEntry(seq, o.rel, o.newLine, tc.root)
				case "replace":
					seq, err = ReplaceEntryForPath(seq, tc.root, o.rel, o.oldLine, o.newLine)
				case "remove":
					seq, err = RemoveEntryForPath(seq, tc.root, o.rel, o.oldLine)
				}
				if err != nil {
					t.Fatalf("sequential op %d (%+v) failed: %v", i, o, err)
				}
			}

			ed := NewBatchEditor(tc.initial, tc.root)
			for i, o := range tc.ops {
				var err error
				switch o.kind {
				case "insert":
					err = ed.Insert(o.rel, o.newLine)
				case "replace":
					err = ed.ReplaceForPath(o.rel, o.oldLine, o.newLine)
				case "remove":
					err = ed.RemoveForPath(o.rel, o.oldLine)
				}
				if err != nil {
					t.Fatalf("batch op %d (%+v) failed: %v", i, o, err)
				}
			}
			got := ed.Text()
			if got != seq {
				t.Fatalf("BatchEditor output diverged from sequential primitives:\n--- GOT ---\n%q\n--- WANT ---\n%q", got, seq)
			}
		})
	}
}

func BenchmarkBatchEditor24kEntries47Edits(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("#AOCI-CODE-VOLUME: 1\n\n===/<repository>/===\n")
	const sections = 50
	const perSection = 480 // 24,000 entries
	for s := 0; s < sections; s++ {
		fmt.Fprintf(&sb, "\n===/<repository>/svc%02d/===\n", s)
		for f := 0; f < perSection; f++ {
			fmt.Fprintf(&sb, "file_%04d.go[CG5T]: F:Implements service %02d handler %04d | R:- | A:Handle%04d | S:-\n", f, s, f, f)
		}
	}
	base := sb.String()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ed := NewBatchEditor(base, "/work/repo")
		for k := 0; k < 47; k++ {
			sec := k % sections
			rel := fmt.Sprintf("svc%02d/file_%04d.go", sec, k)
			oldLine := fmt.Sprintf("file_%04d.go[CG5T]: F:Implements service %02d handler %04d | R:- | A:Handle%04d | S:-", k, sec, k, k)
			newLine := fmt.Sprintf("file_%04d.go[CG5T]: F:Implements updated service %02d handler %04d | R:- | A:Handle%04d | S:-", k, sec, k, k)
			if err := ed.ReplaceForPath(rel, oldLine, newLine); err != nil {
				b.Fatal(err)
			}
		}
		_ = ed.Text()
	}
}

func BenchmarkSequentialEditor24kEntries47Edits(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("#AOCI-CODE-VOLUME: 1\n\n===/<repository>/===\n")
	const sections = 50
	const perSection = 480 // 24,000 entries
	for s := 0; s < sections; s++ {
		fmt.Fprintf(&sb, "\n===/<repository>/svc%02d/===\n", s)
		for f := 0; f < perSection; f++ {
			fmt.Fprintf(&sb, "file_%04d.go[CG5T]: F:Implements service %02d handler %04d | R:- | A:Handle%04d | S:-\n", f, s, f, f)
		}
	}
	base := sb.String()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		text := base
		for k := 0; k < 47; k++ {
			sec := k % sections
			rel := fmt.Sprintf("svc%02d/file_%04d.go", sec, k)
			oldLine := fmt.Sprintf("file_%04d.go[CG5T]: F:Implements service %02d handler %04d | R:- | A:Handle%04d | S:-", k, sec, k, k)
			newLine := fmt.Sprintf("file_%04d.go[CG5T]: F:Implements updated service %02d handler %04d | R:- | A:Handle%04d | S:-", k, sec, k, k)
			var err error
			text, err = ReplaceEntryForPath(text, "/work/repo", rel, oldLine, newLine)
			if err != nil {
				b.Fatal(err)
			}
		}
		_ = text
	}
}

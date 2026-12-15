package fs

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPathIgnoredByGitDistinguishesNegativeRules(t *testing.T) {
	for _, source := range []string{".gitignore", ".git/info/exclude", "core.excludesFile"} {
		t.Run(source, func(t *testing.T) {
			root := t.TempDir()
			gitCommand(t, root, "init", "-q")
			ruleFile := source
			if source == "core.excludesFile" {
				ruleFile = "global-ignore"
				gitCommand(t, root, "config", "core.excludesFile", filepath.Join(root, ruleFile))
			}
			mustWrite(t, root, ruleFile, "*.txt\n!visible.txt\n!reignored.txt\nreignored.txt\n\\!literal.txt\n")
			for _, test := range []struct {
				path string
				want bool
			}{
				{"hidden.txt", true},
				{"visible.txt", false},
				{"reignored.txt", true},
				{"!literal.txt", true},
				{"unmatched.go", false},
				{"tracked.txt", false},
			} {
				mustWrite(t, root, test.path, "fixture\n")
				if test.path == "tracked.txt" {
					gitCommand(t, root, "add", "-f", "--", test.path)
				}
				ignored, rule := PathIgnoredByGit(root, test.path)
				if ignored != test.want {
					t.Errorf("%s: ignored=%t, want %t (rule %q)", test.path, ignored, test.want, rule)
				}
				if !test.want && rule != "" {
					t.Errorf("%s: a visible path must not name an excluding rule: %q", test.path, rule)
				}
				if test.want && !strings.Contains(rule, ruleFile+":") {
					t.Errorf("%s: excluding rule must retain its source: %q", test.path, rule)
				}
			}
		})
	}
}

func TestPathIgnoredByGitUsesUnquotedPatternFields(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	for _, test := range []struct {
		pattern string
		want    bool
	}{
		{"!visible\tfile.txt", false},
		{"visible\tfile.txt", true},
	} {
		mustWrite(t, root, ".gitignore", "*.txt\n"+test.pattern+"\n")
		ignored, rule := PathIgnoredByGit(root, "visible\tfile.txt")
		if ignored != test.want {
			t.Errorf("pattern %q: ignored=%t, want %t (rule %q)", test.pattern, ignored, test.want, rule)
		}
		if test.want && rule != ".gitignore:2:"+test.pattern {
			t.Errorf("rule fields must remain intact: %q", rule)
		}
	}
}

func TestPathIgnoredByGitTreatsMagicPrefixAsFilename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("colon is unavailable in Windows file names")
	}
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, ".gitignore", "*.data.js\n!:(literal)keep.data.js\n")
	const hidden = ":(literal)future.data.js"
	const visible = ":(literal)keep.data.js"
	for _, path := range []string{hidden, visible} {
		t.Run(path, func(t *testing.T) {
			check := func() {
				ignored, rule := PathIgnoredByGit(root, path)
				if path == hidden && (!ignored || rule != ".gitignore:1:*.data.js") ||
					path == visible && (ignored || rule != "") {
					t.Errorf("unexpected ignore result for %s: ignored=%t rule=%q", path, ignored, rule)
				}
			}
			check()
			mustWrite(t, root, path, "fixture\n")
			check()
		})
	}
}

func TestPathIgnoredByGitWithoutGitFacts(t *testing.T) {
	if ignored, rule := PathIgnoredByGit(t.TempDir(), "aoci.txt"); ignored || rule != "" {
		t.Fatalf("a non-Git directory must not accuse an ignore rule: %t %q", ignored, rule)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte("[malformed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ignored, rule := PathIgnoredByGit(root, "aoci.txt"); ignored || rule != "" {
		t.Fatalf("failed Git lookup must not accuse an ignore rule: %t %q", ignored, rule)
	}
}

// -z hands back the rule source raw; a newline or carriage return in an
// excludes-file name must reach the terminal escaped, not as a line break.
func TestPathIgnoredByGitEscapesControlCharsInRuleSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file names cannot carry control characters on Windows")
	}
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	rules := filepath.Join(root, "rules\nfile\r")
	if err := os.WriteFile(rules, []byte("hidden.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, root, "config", "core.excludesFile", rules)
	mustWrite(t, root, "hidden.txt", "x")
	ignored, rule := PathIgnoredByGit(root, "hidden.txt")
	if !ignored {
		t.Fatal("the excludes file must hide the path")
	}
	if strings.ContainsAny(rule, "\n\r") || !strings.Contains(rule, `rules\nfile\r`) {
		t.Fatalf("control characters must be escaped in the rule source: %q", rule)
	}
}

func TestEscapeControlChars(t *testing.T) {
	for in, want := range map[string]string{
		"plain.go":                     "plain.go",
		"a\nb\rc\x01":                  `a\nb\rc\x01`,
		"tab\there":                    "tab\there",
		"名\u0085":                      `名\u0085`,
		"zwnj\u200c\u200d\u00ad\ufeff": "zwnj\u200c\u200d\u00ad\ufeff",
		"bidi\u202e\u2066":             "bidi\u202e\u2066",
	} {
		if got := EscapeControlChars(in); got != want {
			t.Errorf("EscapeControlChars(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEscapeTerminalDisplay(t *testing.T) {
	for in, want := range map[string]string{
		"plain.go":                     "plain.go",
		"a\nb\rc\x1b[31m":              `a\nb\rc\x1b[31m`,
		"tab\there":                    "tab\there",
		"bidi\u202a\u202e\u2066\u2069": `bidi\u202a\u202e\u2066\u2069`,
		"keep\u200c\u200d\u00ad\ufeff": "keep\u200c\u200d\u00ad\ufeff",
	} {
		if got := EscapeTerminalDisplay(in); got != want {
			t.Errorf("EscapeTerminalDisplay(%q) = %q, want %q", in, got, want)
		}
	}
}

// A root without its own .git is judged by no enclosing repository's rules:
// scan does not filter it by them either (audit G4-17).
func TestPathIgnoredByGitIgnoresAnEnclosingRepository(t *testing.T) {
	outer := t.TempDir()
	gitCommand(t, outer, "init", "-q")
	mustWrite(t, outer, ".gitignore", "*.txt\n")
	inner := filepath.Join(outer, "project")
	mustWrite(t, inner, "notes.txt", "fixture\n")
	if ignored, rule := PathIgnoredByGit(inner, "notes.txt"); ignored {
		t.Fatalf("an enclosing repository's rule applied to a non-Git root: %s", rule)
	}
	if ignored, _ := PathIgnoredByGit(outer, "project/notes.txt"); !ignored {
		t.Fatal("fixture: the outer repository does ignore the file")
	}
}

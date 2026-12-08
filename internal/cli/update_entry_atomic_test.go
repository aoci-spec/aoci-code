// The public single-entry CLI must reuse the source-bound atomic batch and the Baseline integrity terminal state.
package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestUpdateEntryCLIPreviewReturnsSharedRepairFindingJSON(t *testing.T) {
	root, _ := alignedVolumeCLIFixture(t, true, false)
	fingerprint, err := baseline.HashFile(filepath.Join(root, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	output, stderr, code := runCLI(t, root, "--json", "update-entry",
		"--path", "main.go",
		"--entry", "main.go[CD7S]: F:run the deterministic CLI fixture | R:- | A:a,b,c,d,e,f,g | S:-",
		"--source-sha256", fingerprint.SHA256,
		"--preview",
	)
	// A silent machine report: the exit code says invalid, the JSON says why,
	// and nothing reaches stderr.
	if code != ExitInvalid || stderr != "" {
		t.Fatalf("repair Preview must use the silent machine report: exit %d stderr=%q", code, stderr)
	}
	var report updateEntryRepairReport
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("repair Preview did not emit one JSON object: %v\n%s", err, output)
	}
	if report.Status != entriesAutoStatusRepairRequired || report.Attempted != 1 ||
		report.Applied != 0 || report.Remaining != 1 || report.FormalWritesStarted ||
		report.FindingCount != 1 || !report.PreserveOtherCandidates ||
		len(report.RetryScope) != 1 || report.RetryScope[0] != "code:main.go" {
		t.Fatalf("single Preview repair contract mismatch: %+v", report)
	}
	finding := report.Findings[0]
	if finding.CandidateIndex != 1 || finding.Path != "main.go" ||
		finding.CanonicalObjectIdentity != "code:main.go" || finding.Domain != "code" ||
		finding.Field != "A" || finding.RuleCode != "fras_a_too_many_items" ||
		finding.Expected != "max_items=6" || finding.Actual != "item_count=7" ||
		finding.Cause == "" || finding.SafeRepairAction == "" {
		t.Fatalf("single Preview Finding mismatch: %+v", finding)
	}
}

// Since 0.2.0 the Legacy single-file layout is read-only: the human update
// command answers the same machine token as the MCP tools, even for a
// preview, and writes nothing.
func TestUpdateEntryCLIRefusesLegacyLayout(t *testing.T) {
	root, _ := buildManualAtomicEntriesRepo(t)
	before, err := os.ReadFile(filepath.Join(root, "aoci.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--repo", root, "update-entry", "--path", "a.go", "--entry", manualAtomicNewA, "--preview"},
		{"--repo", root, "update-entry", "--path", "a.go", "--entry", manualAtomicNewA, "--source-sha256", strings.Repeat("0", 64)},
	} {
		var stdout, stderr bytes.Buffer
		code := executeCLI(args, &stdout, &stderr)
		blob := stdout.String() + stderr.String()
		if code == ExitOK || !strings.Contains(blob, machinecontract.StatusLegacyReadOnlyMigrateRequired) {
			t.Fatalf("%v: expected the read-only refusal, got exit %d:\n%s", args[2:], code, blob)
		}
	}
	after, err := os.ReadFile(filepath.Join(root, "aoci.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a refused Legacy update changed the index")
	}
}

// #191: --preview renders a proposed entry without writing, so it needs no
// --source-sha256 evidence binding, exactly as --help documents. The plan
// layer used to refuse the binding-less preview the CLI had already accepted.
func TestUpdateEntryCLIPreviewNeedsNoSourceBinding(t *testing.T) {
	root, _ := alignedVolumeCLIFixture(t, true, false)
	before, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runCLI(t, root, "update-entry",
		"--path", "main.go",
		"--entry", "main.go[CD7S]: F:preview the fixture without a binding | R:- | A:main | S:Preview writes nothing",
		"--preview",
	)
	if code != ExitOK {
		t.Fatalf("binding-less preview must succeed: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "main.go") {
		t.Fatalf("preview did not render the proposed entry:\n%s", stdout)
	}
	after, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a preview changed the index")
	}
}

// The binding-less allowance is the preview's alone: a formal write without
// --source-sha256 keeps the documented refusal.
func TestUpdateEntryCLIFormalWriteStillNeedsSourceBinding(t *testing.T) {
	root, _ := alignedVolumeCLIFixture(t, true, false)
	before, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, code := runCLI(t, root, "update-entry",
		"--path", "main.go",
		"--entry", "main.go[CD7S]: F:write the fixture without a binding | R:- | A:main | S:Formal writes keep the binding",
	)
	if code != ExitConfig {
		t.Fatalf("a formal write without --source-sha256 must be refused with exit %d, got %d", ExitConfig, code)
	}
	after, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a refused formal write changed the index")
	}
}

func TestHasObjectRefScheme(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"database://primary/ry-vue/sys_notice", true},
		{"DATABASE://primary/main/users", true},
		{"  database://primary/main/users  ", true},
		{"file:///etc/passwd", true},
		{"http://example.com/main.go", true},
		{"s3://bucket/key", true},
		{"custom+v1.0-ref://obj", true},
		{"main.go", false},
		{"internal/cli/update_entry.go", false},
		{"dir/with://colon/file.go", false},
		{"://missing-scheme", false},
		{"123://digit-scheme", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := hasObjectRefScheme(tc.raw); got != tc.want {
			t.Errorf("hasObjectRefScheme(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestUpdateEntryCLIRejectsDatabaseAndOtherSchemePaths(t *testing.T) {
	root, _ := alignedVolumeCLIFixture(t, true, false)
	before, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	prevLocale := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })

	for _, locale := range []struct {
		code        string
		wantSubstrs []string
	}{
		{textassets.DefaultLocale, []string{"Code Entries only", "aoci_update_entry", "aoci_maintain"}},
		{textassets.LegacyLocale, []string{"只写 Code 条目", "aoci_update_entry", "aoci_maintain"}},
	} {
		t.Run(locale.code, func(t *testing.T) {
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Locale = locale.code
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			if err := textassets.SetActiveLocale(locale.code); err != nil {
				t.Fatal(err)
			}
			for _, badPath := range []string{
				"database://primary/ry-vue/sys_notice",
				"  database://primary/ry-vue/sys_notice",
				"file:///etc/passwd",
				"http://example.com/main.go",
			} {
				_, stderr, code := runCLI(t, root, "update-entry",
					"--path", badPath,
					"--entry", "sys_notice[DT8H]: F:Notices | R:- | A:- | S:-",
					"--preview",
				)
				if code != ExitConfig {
					t.Fatalf("%s (%s): exit=%d, want %d; stderr=%q", locale.code, badPath, code, ExitConfig, stderr)
				}
				for _, want := range locale.wantSubstrs {
					if !strings.Contains(stderr, want) {
						t.Fatalf("%s (%s): stderr missing %q: %q", locale.code, badPath, want, stderr)
					}
				}
				for _, forbidden := range []string{"object_tag_dictionary_violation", "impact_candidate_tag_dictionary_violation", "code:database:"} {
					if strings.Contains(stderr, forbidden) {
						t.Fatalf("%s (%s): stderr must not leak Code-dictionary error %q: %q", locale.code, badPath, forbidden, stderr)
					}
				}
			}

			// Verify --json reports the explicit machine code and fails before requiring --entry.
			stdout, stderr, code := runCLI(t, root, "--json", "update-entry",
				"--path", "database://primary/ry-vue/sys_notice",
			)
			if code != ExitConfig {
				t.Fatalf("%s json: exit=%d, want %d; stdout=%q stderr=%q", locale.code, code, ExitConfig, stdout, stderr)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
				t.Fatalf("%s json decode failed: %v\nstdout=%q stderr=%q", locale.code, err, stdout, stderr)
			}
			if payload["error_code"] != "update_entry_code_only" {
				t.Fatalf("%s json error_code = %v, want update_entry_code_only", locale.code, payload["error_code"])
			}
		})
	}

	after, err := os.ReadFile(filepath.Join(root, "aoci.code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("refused database:// update-entry changed aoci.code.txt")
	}
}

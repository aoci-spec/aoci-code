package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestScopeAcknowledgeAndActivateRejectInvalidReviewerWithRuleAndExample(t *testing.T) {
	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			root := t.TempDir()
			for _, subcmd := range []string{"acknowledge", "activate"} {
				var out, errs bytes.Buffer
				code := executeCLI([]string{
					"--repo", root, "scope", subcmd, "--reviewed-by", "bad reviewer with spaces", "--json",
				}, &out, &errs)
				if code != ExitInvalid {
					t.Fatalf("scope %s with spaced reviewer must exit %d, got %d\nout=%s\nerr=%s",
						subcmd, ExitInvalid, code, out.String(), errs.String())
				}
				combined := out.String() + errs.String()
				if !strings.Contains(combined, "observe_review_reviewer_invalid") ||
					!strings.Contains(combined, cognitiontxn.AuditActorPattern) ||
					!strings.Contains(combined, "codex-agent") {
					t.Fatalf("scope %s invalid reviewer output must include error code, pattern, and example, got:\n%s",
						subcmd, combined)
				}
			}
		})
	}
}

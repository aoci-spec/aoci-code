package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoci-spec/aoci-code/textassets"
)

// CLI operators may type their own name (including spaces) into --reviewed-by.
// Pin that both scope acknowledge and scope activate accept a spaced reviewer
// and that subsequent Apply and verify succeed cleanly (#239 follow-up).
func TestCLIScopeAcknowledgeAndActivateAcceptSpacedReviewer(t *testing.T) {
	previousLocale := textassets.ActiveLocale()
	t.Cleanup(func() { textassets.SetActiveLocale(previousLocale) })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte("package pkg\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := executeCLI([]string{"--repo", root, "init"}, &out, &errs); code != ExitOK {
		t.Fatalf("init failed (%d): %s %s", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scan"}, &out, &errs); code != ExitOK {
		t.Fatalf("scan failed (%d): %s %s", code, out.String(), errs.String())
	}

	// 1. scope acknowledge with a spaced human reviewer name applies and clears observed_pending.
	if err := os.WriteFile(filepath.Join(root, "pkg", "a_test.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "acknowledge", "--reviewed-by", "Alice Smith", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope acknowledge with spaced reviewer must succeed, got %d:\nout=%s\nerr=%s", code, out.String(), errs.String())
	}
	var ackResult struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &ackResult); err != nil || ackResult.Status != "applied" {
		t.Fatalf("expected applied result, got err=%v out=%s", err, out.String())
	}
	// Verify runs cleanly after acknowledge (only ordinary missing-entry drift on pkg/a.go, no scope/observed blocker).
	out.Reset()
	errs.Reset()
	_ = executeCLI([]string{"--repo", root, "verify", "--json"}, &out, &errs)
	var verifyDoc struct {
		Governance struct {
			ManagedScope struct {
				Aligned               bool `json:"aligned"`
				ObservedPendingReview int  `json:"observed_pending_review"`
			} `json:"managed_scope"`
		} `json:"governance"`
	}
	if err := json.Unmarshal(out.Bytes(), &verifyDoc); err != nil {
		t.Fatalf("verify --json decode failed: %v\n%s", err, out.String())
	}
	if !verifyDoc.Governance.ManagedScope.Aligned || verifyDoc.Governance.ManagedScope.ObservedPendingReview != 0 {
		t.Fatalf("verify after spaced-reviewer acknowledge must show aligned scope and 0 pending observe: %+v", verifyDoc.Governance.ManagedScope)
	}

	// 2. scope activate with a spaced --reviewed-by also succeeds when an observe file changed alongside a scope rule.
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "rule", "add", "docs-obs", "--action", "observe", "--pattern-kind", "glob", "--pattern", "docs/*.md", "--reason", "observe docs"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope rule add failed (%d): %s %s", code, out.String(), errs.String())
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "b_test.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errs.Reset()
	if code := executeCLI([]string{"--repo", root, "scope", "activate", "--reviewed-by", "Alice Smith", "--json"}, &out, &errs); code != ExitOK {
		t.Fatalf("scope activate with spaced reviewer must succeed, got %d:\nout=%s\nerr=%s", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	_ = executeCLI([]string{"--repo", root, "verify", "--json"}, &out, &errs)
	verifyDoc = struct {
		Governance struct {
			ManagedScope struct {
				Aligned               bool `json:"aligned"`
				ObservedPendingReview int  `json:"observed_pending_review"`
			} `json:"managed_scope"`
		} `json:"governance"`
	}{}
	if err := json.Unmarshal(out.Bytes(), &verifyDoc); err != nil {
		t.Fatalf("verify --json decode failed: %v\n%s", err, out.String())
	}
	if !verifyDoc.Governance.ManagedScope.Aligned || verifyDoc.Governance.ManagedScope.ObservedPendingReview != 0 {
		t.Fatalf("verify after spaced-reviewer activate must show aligned scope and 0 pending observe: %+v", verifyDoc.Governance.ManagedScope)
	}
}

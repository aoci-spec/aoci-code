package cognition

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseProjectedRootEnforcesDetectLayoutLine1(t *testing.T) {
	trailingSpace := "#AOCI-ROOT-MANIFEST: 1 \n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: x\n#Global-Invariants: y\n#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=- state=enabled\n"
	_, findings := ParseProjectedRoot([]byte(trailingSpace))
	if !hasFinding(findings, "root_marker_invalid") {
		t.Fatalf("expected root_marker_invalid for trailing space on line 1, got %#v", findings)
	}

	line2 := "#Project: x\n#AOCI-ROOT-MANIFEST: 1\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Global-Invariants: y\n#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=- state=enabled\n"
	_, findings = ParseProjectedRoot([]byte(line2))
	if !hasFinding(findings, "root_marker_invalid") {
		t.Fatalf("expected root_marker_invalid for marker on line 2, got %#v", findings)
	}
}

func TestCodeVolumeRejectsTraversalPath(t *testing.T) {
	codeRaw := "#AOCI-CODE-VOLUME: 1\n\n===/<repository>/===\n../../../../etc/passwd[CG7T]: F:probe | R:- | A:- | S:-\n"
	_, _, findings := parseCodeVolume("/repo", []byte(codeRaw), frasValidationLimits{forLoad: true})
	if !hasFinding(findings, "code_object_path_unsafe") {
		t.Fatalf("expected code_object_path_unsafe for traversal path, got %#v", findings)
	}
}

func TestDisabledVolumeAbsentInScopeAndProjectedSet(t *testing.T) {
	rootTextWithDisabled := strings.ReplaceAll(rootText("meta", "code"), "depends=-", "depends=- state=enabled")
	rootTextWithDisabled = strings.ReplaceAll(rootTextWithDisabled, "depends=meta", "depends=meta state=disabled")
	root := writeFixture(t, map[string]string{
		"aoci.txt":      rootTextWithDisabled,
		"aoci.meta.txt": validMeta(),
	})
	set, err := Load(root, "aoci.txt")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	view, err := set.Scope(ScopeCode)
	if err != nil {
		t.Fatalf("Scope(code) failed: %v", err)
	}
	if view.Available || view.AssetState != AssetAbsent {
		t.Fatalf("disabled code volume must be unavailable/absent in Scope(code), got %+v", view)
	}
	allView, err := set.Scope(ScopeAll)
	if err != nil {
		t.Fatalf("Scope(all) failed: %v", err)
	}
	for _, a := range allView.Assets {
		if a.Descriptor.ID == ScopeCode {
			t.Fatalf("disabled code volume must not appear in Scope(all) assets")
		}
	}
	// BuildProjectedSet must also accept disabled volume without requiring bytes.
	projSet, findings := BuildProjectedSet(root, []byte(rootTextWithDisabled), map[string][]byte{
		"meta": []byte(validMeta()),
	})
	if len(findings) != 0 || projSet == nil || projSet.Volumes[ScopeCode].State != AssetAbsent {
		t.Fatalf("BuildProjectedSet rejected disabled volume: set=%v findings=%#v", projSet, findings)
	}
}

func TestLoadRejectsOutOfRepoSymlinkRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("===src/C:/repo/src/===\na.go[CD9S]: F:secret | R:- | A:- | S:-\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "aoci.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	set, err := Load(root, "aoci.txt")
	if err == nil || !hasFinding(set.Errors, "root_path_not_regular") {
		t.Fatalf("expected out-of-repo symlinked aoci.txt to be rejected, err=%v set=%+v", err, set)
	}
	if layout := RootLayout(root); layout != "" {
		t.Fatalf("RootLayout must ignore symlinked aoci.txt, got %q", layout)
	}

	// Non-regular (directory) aoci.txt and symlinked parent directory must fail closed.
	dirRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirRoot, "aoci.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if set, err := Load(dirRoot, "aoci.txt"); err == nil || !hasFinding(set.Errors, "root_path_not_regular") {
		t.Fatalf("expected directory aoci.txt to fail with root_path_not_regular, err=%v set=%+v", err, set)
	}
	if layout := RootLayout(dirRoot); layout != "" {
		t.Fatalf("RootLayout must ignore directory aoci.txt, got %q", layout)
	}
	parentLinkRoot := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(parentLinkRoot, "sub")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if set, err := Load(parentLinkRoot, "sub/secret.txt"); err == nil || !hasFinding(set.Errors, "root_path_not_regular") {
		t.Fatalf("expected symlinked parent directory to fail with root_path_not_regular, err=%v set=%+v", err, set)
	}
}

func TestCanonicalDatabaseRefSupportsEscapedNamesAndRejectsDots(t *testing.T) {
	for _, valid := range []string{
		"database://primary/public/users",
		"database://primary/public/order%20items",
		"database://primary/public/2026_events",
		"database://primary/public/v1.users",
	} {
		if !IsCanonicalDatabaseRef(valid) {
			t.Fatalf("expected valid canonical database ref %q", valid)
		}
	}
	for _, invalid := range []string{
		"database://primary/public/..",
		"database://primary/../users",
		"database://primary/public/.",
		"database://primary/public/order items",
	} {
		if IsCanonicalDatabaseRef(invalid) {
			t.Fatalf("expected invalid database ref %q to be rejected", invalid)
		}
	}
}

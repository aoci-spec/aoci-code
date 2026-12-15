package baseline

import (
	"testing"

	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// Locks that pre-existing Entries whose paths match AOCI's reserved atomic
// staging or CAS exchange filenames are NOT skipped by isExcludedRel, so both
// DetectWith and DetectManagedScope surface them as Orphans for normal removal
// instead of freezing them as unremovable phantom Entries.
func TestExistingAOCIAtomicArtifactEntriesSurfaceAsOrphans(t *testing.T) {
	root := t.TempDir()
	options := afs.WalkOptions{SensitiveNameRules: afs.SensitiveNameRulesV2}
	reserved := []string{
		".aoci-tmp-2806959385",
		"aoci.code.txt.aoci-cas.intent",
		"aoci.code.txt.aoci-cas.swap",
		".aoci-create-4242",
	}
	for _, rel := range reserved {
		if isExcludedRel(rel, options) {
			t.Fatalf("isExcludedRel(%q) = true, want false so existing Entry becomes Orphan", rel)
		}
	}
	// Files inside .aoci/ remain excluded even if they carry a staging name.
	if !isExcludedRel(".aoci/.aoci-tmp-12345", options) {
		t.Fatal("entries inside .aoci/ must remain excluded")
	}

	doc := &index.Document{
		Sections: []*index.Section{{
			Entries: []*index.Entry{
				{RelPath: "main.go"},
				{RelPath: ".aoci-tmp-2806959385"},
				{RelPath: "aoci.code.txt.aoci-cas.intent"},
			},
		}},
	}
	fpMain := Fingerprint{SHA256: "111", Role: machinecontract.ScopeRoleIndex}
	fpTmp := Fingerprint{SHA256: "222", Role: machinecontract.ScopeRoleIndex}
	fpIntent := Fingerprint{SHA256: "333", Role: machinecontract.ScopeRoleIndex}
	bl := NewBaseline(map[string]Fingerprint{
		"main.go":                       fpMain,
		".aoci-tmp-2806959385":          fpTmp,
		"aoci.code.txt.aoci-cas.intent": fpIntent,
	})
	// Safe Inventory excludes the reserved files, so snapshot contains only main.go.
	snapshot := map[string]Fingerprint{"main.go": fpMain}

	for name, res := range map[string]*DetectResult{
		"DetectWith":         DetectWith(root, doc, bl, snapshot, options, false),
		"DetectManagedScope": DetectManagedScope(root, doc, bl, snapshot, options, false),
	} {
		if len(res.Orphan) != 2 || res.Orphan[0] != ".aoci-tmp-2806959385" || res.Orphan[1] != "aoci.code.txt.aoci-cas.intent" {
			t.Fatalf("%s Orphan = %v, want [.aoci-tmp-2806959385 aoci.code.txt.aoci-cas.intent]", name, res.Orphan)
		}
		if len(res.Missing) != 0 || len(res.Stale) != 0 || len(res.Unbaselined) != 0 {
			t.Fatalf("%s unexpected drift: %+v", name, res)
		}
	}

	RemoveOne(bl, ".aoci-tmp-2806959385")
	if _, exists := bl.Files[".aoci-tmp-2806959385"]; exists {
		t.Fatal("RemoveOne did not delete the record from Baseline.Files")
	}
	RemoveOne(nil, ".aoci-tmp-2806959385") // nil-safe
}

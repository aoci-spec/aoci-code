package mcptools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
)

// A batch of removals alone is keyed by its paths, so the receipt archived by
// an earlier removal of the same orphan must not answer a later one (#176).
func TestRemovalOnlyBatchWalksReceiptGenerations(t *testing.T) {
	root := t.TempDir()
	items := []normalizedAtomicItem{{rel: "pkg/a.go", remove: true}}
	base := atomicBatchKey(items)
	sha := strings.Repeat("a", 64)
	present := &cognition.Set{Volumes: map[string]*cognition.Asset{
		cognition.ScopeCode: {Objects: []cognition.Object{{CanonicalRef: "code:pkg/a.go"}}},
	}}
	absent := &cognition.Set{Volumes: map[string]*cognition.Asset{cognition.ScopeCode: {}}}
	archive := func(key string) {
		t.Helper()
		if err := saveAtomicBatchRecovery(root, atomicBatchRecovery{Version: 1, BatchKey: key, PreIndexSHA256: sha, PostIndexSHA256: sha}); err != nil {
			t.Fatal(err)
		}
		target := archivedAtomicBatchRecoveryPath(root, key)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(atomicBatchRecoveryPath(root, key), target); err != nil {
			t.Fatal(err)
		}
	}

	key, recovery, err := resolveBatchRecovery(root, present, items)
	if key != base || recovery != nil || !os.IsNotExist(err) {
		t.Fatalf("a first removal must be fresh under the base key: %s %v %v", key, recovery, err)
	}

	archive(base)
	second, recovery, err := resolveBatchRecovery(root, present, items)
	if second == base || recovery != nil || !os.IsNotExist(err) {
		t.Fatalf("a recreated orphan must get the next generation, fresh: %s %v %v", second, recovery, err)
	}
	replayKey, recovery, err := resolveBatchRecovery(root, absent, items)
	if replayKey != base || recovery == nil || err != nil {
		t.Fatalf("with the Entry gone the archived receipt is this batch's replay: %s %v %v", replayKey, recovery, err)
	}

	archive(second)
	third, recovery, err := resolveBatchRecovery(root, present, items)
	if third == base || third == second || recovery != nil || !os.IsNotExist(err) {
		t.Fatalf("a third removal must get its own generation: %s %v %v", third, recovery, err)
	}
	replayKey, _, err = resolveBatchRecovery(root, absent, items)
	if replayKey != second || err != nil {
		t.Fatalf("the replay answer is the newest completed removal: %s %v", replayKey, err)
	}

	// An active receipt at any generation is this batch in flight, whether or
	// not the Volume still carries the Entry.
	if err := saveAtomicBatchRecovery(root, atomicBatchRecovery{Version: 1, BatchKey: third, PreIndexSHA256: sha, PostIndexSHA256: sha}); err != nil {
		t.Fatal(err)
	}
	for _, set := range []*cognition.Set{present, absent} {
		key, recovery, err = resolveBatchRecovery(root, set, items)
		if key != third || recovery == nil || err != nil {
			t.Fatalf("an in-flight receipt must be found: %s %v %v", key, recovery, err)
		}
	}

	// Legacy authored receipts still resolve under the base key.
	authored := []normalizedAtomicItem{{rel: "pkg/a.go", newEntry: "a.go[CG5T]: F:x | R:- | A:- | S:-", candidateID: "c", batchID: "b"}}
	authoredBase := atomicBatchKey(authored)
	archive(authoredBase)
	key, recovery, err = resolveBatchRecovery(root, present, authored)
	if key != authoredBase || recovery == nil || err != nil {
		t.Fatalf("a legacy authored batch keeps its one key: %s %v %v", key, recovery, err)
	}
}

// A newer attempt can have written its Volumes but not its Baseline. Its guards
// must still govern the retry even when the base archive matches the bytes.
func TestAuthoredBatchRecoveryGeneration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		mixed   bool
	}{
		{"code", 4, false}, {"mixed", 4, true},
		{"legacy-code", 2, false}, {"legacy-mixed", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			pre, post := indexTextHash("before"), indexTextHash("after")
			items := []normalizedAtomicItem{{rel: "main.go", candidateID: pre, batchID: post}}
			rec := atomicBatchRecovery{
				Version: tc.version, PreIndexSHA256: pre, PostIndexSHA256: post,
				Assets: []atomicBatchRecoveryAsset{{VolumeID: "code", Path: "aoci.code.txt", PreSHA256: pre, PostSHA256: post}},
			}
			if tc.mixed {
				const ref = "database://primary/public/users"
				items = append(items, normalizedAtomicItem{objectRef: ref, candidateID: post, batchID: pre})
				rec.DatabaseBatchID = pre
				rec.DatabaseBindings = []atomicBatchRecoveryDatabaseBinding{{
					ObjectRef: ref, SourceID: "primary", EvidenceVersion: dbevidence.EvidenceVersion,
					TableEvidenceSHA256: pre, EntrySHA256: post,
				}}
				rec.Assets = append(rec.Assets, atomicBatchRecoveryAsset{VolumeID: "database", Path: "aoci.database.txt", PreSHA256: pre, PostSHA256: post})
			}
			if tc.version == 4 {
				rec.CodeBatchID, rec.BaselinePreState = post, "absent"
				rec.Guards = []atomicBatchRecoveryGuard{
					{VolumeID: "meta", Path: "aoci.meta.txt", SHA256: pre},
					{VolumeID: "root", Path: "aoci.txt", SHA256: pre},
				}
				for i := range rec.Assets {
					rec.Assets[i].Preimage = []byte("before")
				}
			}
			base := atomicBatchKey(items)
			rec.BatchKey = base
			if err := saveValidatedAtomicBatchRecovery(root, rec); err != nil {
				t.Fatal(err)
			}
			if _, _, err := archiveAtomicBatchRecoveryByKey(root, base); err != nil {
				t.Fatal(err)
			}
			next, _, err := resolveNextEntriesBatchGeneration(root, base, nil)
			if err != nil {
				t.Fatal(err)
			}
			rec.BatchKey = next
			if err := saveValidatedAtomicBatchRecovery(root, rec); err != nil {
				t.Fatal(err)
			}
			key, got, err := resolveBatchRecovery(root, nil, items)
			want := base
			if tc.version == 4 {
				want = next
			}
			if err != nil || key != want || got == nil || got.BatchKey != want || got.archived != (want == base) {
				t.Fatalf("got key %s receipt %+v err %v, want %s", key, got, err, want)
			}
		})
	}
}

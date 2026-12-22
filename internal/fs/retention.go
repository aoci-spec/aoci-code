package fs

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ArchivedScopeTransactionRetention bounds archived Managed Scope
// transactions (#208): each holds a complete preview, megabytes on a large
// repository, and serves only a resume or replay of that same transaction.
// Candidate receipts and archived Entries transactions are not pruned: they
// prove idempotent replay of a batch for as long as its postimage stands.
const ArchivedScopeTransactionRetention = 30 * 24 * time.Hour

// VerifyHistoryRetention and VerifyHistoryMaxFiles bound the non-authoritative
// human verify snapshots under .aoci/verify_history/. Unlike ledger.jsonl and
// Entries receipts, these plain-text snapshots participate in no identity,
// baseline, or recovery proof, so bounding them prevents unbounded directory
// growth on active repositories.
const (
	VerifyHistoryRetention = 30 * 24 * time.Hour
	VerifyHistoryMaxFiles  = 200
)

// PruneAgedRecords removes the regular .json files directly in dir whose name
// starts with prefix, were last written more than age ago, and are not keep.
// It is best effort and reports nothing: retention never fails the write
// that triggered it, and a record it could not remove is tried again later.
func PruneAgedRecords(dir, prefix string, age time.Duration, keep string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-age)
	for _, entry := range entries {
		name := entry.Name()
		if name == keep || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// PruneVerifyHistory removes aged or excess regular .txt snapshots directly in
// dir while preserving keep and up to maxFiles newest non-expired snapshots.
// Symlinks, non-regular entries, and non-.txt files are never touched, and
// best-effort failures never fail the verify command that called it.
func PruneVerifyHistory(dir string, maxAge time.Duration, maxFiles int, keep string) {
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type candidate struct {
		name    string
		modTime time.Time
	}
	var txtFiles []candidate
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".txt") || !entry.Type().IsRegular() {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		txtFiles = append(txtFiles, candidate{name: name, modTime: info.ModTime()})
	}
	if len(txtFiles) == 0 {
		return
	}
	// Newest first by UTC timestamp filename (falling back to ModTime).
	sort.Slice(txtFiles, func(i, j int) bool {
		if txtFiles[i].name != txtFiles[j].name {
			return txtFiles[i].name > txtFiles[j].name
		}
		return txtFiles[i].modTime.After(txtFiles[j].modTime)
	})
	var cutoff time.Time
	if maxAge > 0 {
		cutoff = time.Now().Add(-maxAge)
	}
	kept := 0
	for _, item := range txtFiles {
		if item.name == keep {
			kept++
			continue
		}
		expired := !cutoff.IsZero() && item.modTime.Before(cutoff)
		overLimit := maxFiles > 0 && kept >= maxFiles
		if expired || overLimit {
			_ = os.Remove(filepath.Join(dir, item.name))
			continue
		}
		kept++
	}
}

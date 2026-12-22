package databasebootstrap

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// Rollback restores the exact Code-only preimage of an incomplete Database
// Bootstrap. Unknown or third-party bytes stop the operation.
func Rollback(root, transactionID string) (*Result, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	lock, err := afs.AcquireIndexLock(absRoot)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	if err := cognitiontxn.EnsureSafeDirectory(absRoot, ".aoci/transactions/history"); err != nil {
		return nil, err
	}
	if transactionID == "" {
		pending, err := Pending(absRoot)
		if err != nil || len(pending) != 1 {
			return nil, fmt.Errorf("database_bootstrap_transaction_id_required")
		}
		transactionID = pending[0]
	}
	intent, err := loadIntent(intentPath(absRoot, transactionID), transactionID)
	if err != nil {
		return nil, fmt.Errorf("database_bootstrap_incomplete_transaction_required")
	}
	// A transaction whose applied result is written finished its writes; a
	// crash before archiving leaves Resume to archive it. Rolling it back
	// left rolled-back files beside an applied result (audit G1-09).
	if result, resultErr := loadResult(absRoot, transactionID); resultErr == nil {
		if result.Status == StatusApplied {
			return nil, fmt.Errorf("database_bootstrap_completed_transaction_rollback_forbidden")
		}
		if result.Status == StatusRolledBack {
			if err := cognitiontxn.SettleTargets(absRoot, intent.Preview.DatabasePath, intent.Preview.RootPath, intent.Preview.BaselinePath); err != nil {
				return nil, err
			}
			for _, target := range []struct {
				path, pre, post string
				absent          bool
			}{
				{intent.Preview.DatabasePath, "", intent.Preview.DatabasePostimageSHA256, true},
				{intent.Preview.RootPath, intent.Preview.RootPreimageSHA256, intent.Preview.RootPostimageSHA256, false},
				{intent.Preview.BaselinePath, intent.Preview.BaselinePreimageSHA256, intent.Preview.BaselinePostimageSHA256, false},
			} {
				state, _, classifyErr := cognitiontxn.Classify(filepath.Join(absRoot, filepath.FromSlash(target.path)), target.pre, target.post, target.absent)
				if classifyErr != nil || state != cognitiontxn.StatePreimage {
					return nil, fmt.Errorf("database_bootstrap_recovery_conflict: %s", target.path)
				}
			}
			if err := archiveIntent(absRoot, intent); err != nil {
				return nil, err
			}
			return result, nil
		}
	}
	if err := cognitiontxn.RejectOtherPending(absRoot, filepath.Base(intentPath(absRoot, transactionID))); err != nil {
		return nil, err
	}
	preview := &intent.Preview
	if err := validateGuards(absRoot, preview); err != nil {
		return nil, err
	}
	if err := cognitiontxn.SettleTargets(absRoot, preview.DatabasePath, preview.RootPath, preview.BaselinePath); err != nil {
		return nil, err
	}
	type targetState struct {
		path  string
		state string
	}
	targets := []targetState{}
	for _, target := range []struct {
		path, pre, post string
		absent          bool
	}{
		{preview.DatabasePath, "", preview.DatabasePostimageSHA256, true},
		{preview.RootPath, preview.RootPreimageSHA256, preview.RootPostimageSHA256, false},
		{preview.BaselinePath, preview.BaselinePreimageSHA256, preview.BaselinePostimageSHA256, false},
	} {
		state, _, err := cognitiontxn.Classify(filepath.Join(absRoot, filepath.FromSlash(target.path)), target.pre, target.post, target.absent)
		if err != nil || (state != cognitiontxn.StatePreimage && state != cognitiontxn.StatePostimage) {
			return nil, fmt.Errorf("database_bootstrap_recovery_conflict: %s", target.path)
		}
		targets = append(targets, targetState{target.path, state})
	}
	stateFor := func(path string) string {
		for _, target := range targets {
			if target.path == path {
				return target.state
			}
		}
		return ""
	}
	// Prove the Root can be restored before the Baseline is: the other order
	// left the Baseline rolled back over a Root this rollback then could not
	// restore (audit G1-04).
	var rootRestore []byte
	if stateFor(preview.RootPath) == cognitiontxn.StatePostimage {
		rootRestore = rootPreimage(preview)
		if cognitiontxn.SHA256(rootRestore) != preview.RootPreimageSHA256 {
			return nil, fmt.Errorf("database_bootstrap_rollback_root_preimage_invalid")
		}
	}
	if stateFor(preview.BaselinePath) == cognitiontxn.StatePostimage {
		if err := afs.AtomicWriteCAS(filepath.Join(absRoot, filepath.FromSlash(preview.BaselinePath)), []byte(preview.BaselinePreimage), preview.BaselinePostimageSHA256); err != nil {
			return nil, fmt.Errorf("database_bootstrap_rollback_baseline_failed: %w", err)
		}
	}
	if rootRestore != nil {
		if err := afs.AtomicWriteCAS(filepath.Join(absRoot, filepath.FromSlash(preview.RootPath)), rootRestore, preview.RootPostimageSHA256); err != nil {
			return nil, fmt.Errorf("database_bootstrap_rollback_root_failed: %w", err)
		}
	}
	if stateFor(preview.DatabasePath) == cognitiontxn.StatePostimage {
		recoveredDir := filepath.Join(transactionDir(absRoot, transactionID), "recovered")
		if err := os.MkdirAll(recoveredDir, 0o700); err != nil {
			return nil, err
		}
		target := filepath.Join(recoveredDir, filepath.Base(preview.DatabasePath))
		dbPath := filepath.Join(absRoot, filepath.FromSlash(preview.DatabasePath))
		if existingRecovered, readErr := os.ReadFile(target); readErr == nil && cognitiontxn.SHA256(existingRecovered) == preview.DatabasePostimageSHA256 {
			if curDB, curErr := os.ReadFile(dbPath); curErr != nil || cognitiontxn.SHA256(curDB) != preview.DatabasePostimageSHA256 {
				return nil, fmt.Errorf("database_bootstrap_rollback_database_failed: target mismatch")
			}
			if remErr := os.Remove(dbPath); remErr != nil && !os.IsNotExist(remErr) {
				return nil, fmt.Errorf("database_bootstrap_rollback_database_failed: %w", remErr)
			}
		} else if err := afs.AtomicMoveCAS(dbPath, target, preview.DatabasePostimageSHA256); err != nil {
			return nil, fmt.Errorf("database_bootstrap_rollback_database_failed: %w", err)
		}
	}
	result := &Result{Version: machinecontract.DatabaseCognitionBootstrapResultV1,
		Operation: machinecontract.CognitionOperationDatabaseBootstrap, TransactionID: transactionID,
		Status: StatusRolledBack, DatabaseReady: false, DatabaseEntryCount: 0,
		CodeVolumeSHA256: preview.CodeVolumeSHA256, RootSHA256: preview.RootPreimageSHA256,
		BaselineSHA256: preview.BaselinePreimageSHA256, NetworkAccessed: false, BusinessDataRead: false,
		DDLDMLStatements: 0, NextAction: "database_bootstrap_may_be_replanned"}
	result.ResultDigest, err = resultDigest(result)
	if err != nil {
		return nil, err
	}
	if err := saveResult(absRoot, result); err != nil {
		return nil, err
	}
	if err := archiveIntent(absRoot, intent); err != nil {
		return nil, err
	}
	return result, nil
}

func rootPreimage(preview *Preview) []byte {
	post := []byte(preview.RootPostimage)
	// Try CRLF before LF and check against the exact RootPreimageSHA256 so a
	// mixed LF/CRLF aoci.txt restores its exact original bytes.
	var fallback []byte
	for _, descriptor := range [][]byte{
		[]byte(databaseDescriptor + "\r\n"),
		[]byte(databaseDescriptor + "\n"),
	} {
		if index := bytes.Index(post, descriptor); index >= 0 {
			candidate := append(append([]byte{}, post[:index]...), post[index+len(descriptor):]...)
			if preview.RootPreimageSHA256 == "" || cognitiontxn.SHA256(candidate) == preview.RootPreimageSHA256 {
				return candidate
			}
			if fallback == nil {
				fallback = candidate
			}
		}
	}
	// A Root without a final line break got the descriptor as its new last
	// line, after the separator addDatabaseDescriptor inserted.
	for _, separator := range []string{"\r\n", "\n"} {
		if tail := []byte(separator + databaseDescriptor); bytes.HasSuffix(post, tail) {
			candidate := append([]byte{}, post[:len(post)-len(tail)]...)
			if preview.RootPreimageSHA256 == "" || cognitiontxn.SHA256(candidate) == preview.RootPreimageSHA256 {
				return candidate
			}
			if fallback == nil {
				fallback = candidate
			}
		}
	}
	return fallback
}

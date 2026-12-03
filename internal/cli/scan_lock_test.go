package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestScanForceSharesBaselineWriteLock(t *testing.T) {
	root, _ := buildManualAtomicEntriesRepo(t)
	if err := os.WriteFile(
		filepath.Join(root, "a.go"),
		[]byte("package demo\n\nvar ScanChanged = true\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	lock, err := afs.AcquireIndexLock(root)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan int, 1)
	go func() {
		var stdout, stderr bytes.Buffer
		done <- executeCLI(
			[]string{"--repo", root, "--quiet", "scan", "--force"},
			&stdout,
			&stderr,
		)
	}()
	select {
	case code := <-done:
		_ = lock.Release()
		t.Fatalf("scan --force不得绕过共享Baseline锁: code=%d", code)
	case <-time.After(150 * time.Millisecond):
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != ExitOK {
		t.Fatalf("释放共享锁后scan应成功: code=%d", code)
	}

	state, exists, err := baseline.Load(root)
	current, hashErr := baseline.HashFile(filepath.Join(root, "a.go"))
	if err != nil || hashErr != nil || !exists || state.Files["a.go"] != current {
		t.Fatalf("scan完成后的Baseline必须绑定当前快照: exists=%v load=%v hash=%v", exists, err, hashErr)
	}
}

func TestCLILockTimeoutEnvelopeDistinguishesLiveAndDeadOwners(t *testing.T) {
	createdAt := time.Date(2026, 12, 3, 2, 3, 4, 0, time.UTC).Format(time.RFC3339)
	liveErr := &ExitError{
		Code:        ExitInternal,
		MachineCode: machinecontract.ErrorCodeIndexLockTimeout,
		Err: &afs.LockTimeoutError{
			Timeout:         10 * time.Second,
			LockPath:        "/repo/.aoci/lock",
			HolderPID:       12345,
			HolderCreatedAt: createdAt,
		},
	}
	deadErr := fmt.Errorf("index_relocate_lock_failed: %w", &afs.LockTimeoutError{
		Timeout:               10 * time.Second,
		LockPath:              "/repo/.aoci/lock",
		HolderPID:             54321,
		HolderDead:            true,
		StaleRemainingSeconds: 42,
	})
	deadNoWaitErr := &ExitError{
		Code: ExitInternal,
		Err: &afs.LockTimeoutError{
			Timeout:    10 * time.Second,
			LockPath:   "/repo/.aoci/lock",
			HolderPID:  54322,
			HolderDead: true,
		},
	}

	for _, locale := range []string{textassets.DefaultLocale, textassets.LegacyLocale} {
		t.Run(locale, func(t *testing.T) {
			previous := textassets.ActiveLocale()
			textassets.SetActiveLocale(locale)
			t.Cleanup(func() { textassets.SetActiveLocale(previous) })

			var liveOut bytes.Buffer
			if err := writeCLIJSONError(&liveOut, liveErr, ExitInternal); err != nil {
				t.Fatal(err)
			}
			var liveEnv cliJSONErrorEnvelope
			if err := json.Unmarshal(liveOut.Bytes(), &liveEnv); err != nil {
				t.Fatalf("invalid live JSON envelope: %v\n%s", err, liveOut.String())
			}
			if liveEnv.ExitCode != ExitInternal || liveEnv.ErrorCode != machinecontract.ErrorCodeIndexLockTimeout {
				t.Fatalf("unexpected live envelope classification: %+v", liveEnv)
			}
			if !strings.Contains(liveEnv.Message, "pid=12345") || !strings.Contains(liveEnv.Message, createdAt) {
				t.Fatalf("live CLI message missing holder facts: %q", liveEnv.Message)
			}
			if strings.Contains(liveEnv.Message, "no longer exists") || strings.Contains(liveEnv.Message, "已退出") {
				t.Fatalf("live CLI message must not claim holder exited: %q", liveEnv.Message)
			}

			var deadOut bytes.Buffer
			if err := writeCLIJSONError(&deadOut, deadErr, ExitInternal); err != nil {
				t.Fatal(err)
			}
			var deadEnv cliJSONErrorEnvelope
			if err := json.Unmarshal(deadOut.Bytes(), &deadEnv); err != nil {
				t.Fatalf("invalid dead JSON envelope: %v\n%s", err, deadOut.String())
			}
			if deadEnv.ExitCode != ExitInternal || deadEnv.ErrorCode != machinecontract.ErrorCodeIndexLockTimeout {
				t.Fatalf("wrapped lock timeout must classify as index_lock_timeout: %+v", deadEnv)
			}
			if !strings.Contains(deadEnv.Message, "pid=54321") || !strings.Contains(deadEnv.Message, "42") {
				t.Fatalf("dead CLI message missing pid or remaining seconds: %q", deadEnv.Message)
			}
			if locale == textassets.DefaultLocale && !strings.Contains(deadEnv.Message, "no longer exists") {
				t.Fatalf("en-US dead CLI message must state holder exited: %q", deadEnv.Message)
			}
			if locale == textassets.LegacyLocale && !strings.Contains(deadEnv.Message, "已退出") {
				t.Fatalf("zh-CN dead CLI message must state holder exited: %q", deadEnv.Message)
			}

			deadNoWaitMsg := localizedCLIErrorMessage(deadNoWaitErr, ExitInternal)
			if !strings.Contains(deadNoWaitMsg, "pid=54322") || strings.Contains(deadNoWaitMsg, "in about ") || strings.Contains(deadNoWaitMsg, "约 ") {
				t.Fatalf("dead CLI message without remaining time had unexpected text: %q", deadNoWaitMsg)
			}
		})
	}
}

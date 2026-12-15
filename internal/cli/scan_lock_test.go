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
			if locale == textassets.DefaultLocale && !strings.Contains(deadEnv.Message, "exited") {
				t.Fatalf("en-US dead CLI message must state holder exited: %q", deadEnv.Message)
			}
			if locale == textassets.LegacyLocale && !strings.Contains(deadEnv.Message, "已退出") {
				t.Fatalf("zh-CN dead CLI message must state holder exited: %q", deadEnv.Message)
			}

			deadNoWaitMsg := localizedCLIErrorMessage(deadNoWaitErr, ExitInternal)
			if !strings.Contains(deadNoWaitMsg, "pid=54322") || strings.Contains(deadNoWaitMsg, "in about ") || strings.Contains(deadNoWaitMsg, "约 ") {
				t.Fatalf("dead CLI message without remaining time had unexpected text: %q", deadNoWaitMsg)
			}
			// A30: ExitError wrapping ErrLockTimeout without MachineCode classifies as index_lock_timeout.
			if gotCode := classifyCLIErrorCode(deadNoWaitErr, ExitInternal); gotCode != machinecontract.ErrorCodeIndexLockTimeout {
				t.Fatalf("ExitError wrapping ErrLockTimeout without MachineCode must classify as %q, got %q", machinecontract.ErrorCodeIndexLockTimeout, gotCode)
			}

			// A34: Stale directory lock uses stale_dir wording pointing to .aoci/lock and never promises auto-reclaim.
			staleDirMsg := formatCLILockTimeoutMessage(&afs.LockTimeoutError{StaleDirNoCAS: true, LockPath: "/repo/.aoci/lock"})
			if !strings.Contains(staleDirMsg, ".aoci/lock") {
				t.Fatalf("stale-dir CLI message must point to .aoci/lock, got %q", staleDirMsg)
			}
			if strings.Contains(staleDirMsg, "Another session is writing") || strings.Contains(staleDirMsg, "另一会话正在写入") ||
				strings.Contains(staleDirMsg, "Wait for automatic") || strings.Contains(staleDirMsg, "等待自动回收") {
				t.Fatalf("stale-dir CLI message must not claim normal concurrency or auto-reclaim: %q", staleDirMsg)
			}

			// S3: Not-visible holder (ESRCH or hidden/unreadable /proc) uses honest view wording without asserting sole death or liveness.
			unobsErr := &afs.LockTimeoutError{
				Timeout:               10 * time.Second,
				LockPath:              "/repo/.aoci/lock",
				HolderPID:             77,
				HolderUnobservable:    true,
				StaleRemainingSeconds: 48,
			}
			unobsMsg := formatCLILockTimeoutMessage(unobsErr)
			if !strings.Contains(unobsMsg, "pid=77") || !strings.Contains(unobsMsg, "48") {
				t.Fatalf("unobservable CLI message missing pid/seconds: %q", unobsMsg)
			}
			if locale == textassets.DefaultLocale && (!strings.Contains(unobsMsg, "not running in this process's view") || !strings.Contains(unobsMsg, "another container/PID namespace")) {
				t.Fatalf("en-US unobservable CLI message must use honest container/namespace wording: %q", unobsMsg)
			}
			if locale == textassets.LegacyLocale && (!strings.Contains(unobsMsg, "在本进程视野里") || !strings.Contains(unobsMsg, "另一个容器/命名空间")) {
				t.Fatalf("zh-CN unobservable CLI message must use honest container/namespace wording: %q", unobsMsg)
			}

			// S4: Verified live holder over stale threshold escalates with minutes and terminate guidance.
			longErr := &afs.LockTimeoutError{
				Timeout:               10 * time.Second,
				LockPath:              "/repo/.aoci/lock",
				HolderPID:             88,
				HolderOverStale:       true,
				HolderIdentityMatched: true,
				HolderAgeMinutes:      10,
			}
			longMsg := formatCLILockTimeoutMessage(longErr)
			if !strings.Contains(longMsg, "pid=88") || !strings.Contains(longMsg, "10") {
				t.Fatalf("long-live CLI message missing pid/minutes: %q", longMsg)
			}
			if locale == textassets.DefaultLocale && !strings.Contains(longMsg, "terminate") {
				t.Fatalf("en-US long-live CLI message must mention terminate: %q", longMsg)
			}
			if locale == textassets.LegacyLocale && !strings.Contains(longMsg, "结束该进程") {
				t.Fatalf("zh-CN long-live CLI message must mention 结束该进程: %q", longMsg)
			}

			// Unverified long-held holder (no recorded identity or unparseable owner) must NOT claim "still running" or "terminate".
			unverifiedLongErr := &afs.LockTimeoutError{
				Timeout:               10 * time.Second,
				LockPath:              "/repo/.aoci/lock",
				HolderPID:             89,
				HolderOverStale:       true,
				HolderIdentityMatched: false,
				HolderAgeMinutes:      7,
			}
			unverifiedLongMsg := formatCLILockTimeoutMessage(unverifiedLongErr)
			if strings.Contains(unverifiedLongMsg, "still running") || strings.Contains(unverifiedLongMsg, "terminate") ||
				strings.Contains(unverifiedLongMsg, "仍在运行") || strings.Contains(unverifiedLongMsg, "结束该进程") {
				t.Fatalf("unverified long-held holder must not assert still running or terminate: %q", unverifiedLongMsg)
			}
			if !strings.Contains(unverifiedLongMsg, ".aoci/lock") || !strings.Contains(unverifiedLongMsg, "7") {
				t.Fatalf("unverified long-held holder must mention minutes and .aoci/lock: %q", unverifiedLongMsg)
			}

			// CLI hint for update-entry/remove-entry must never tell CLI users to call aoci_maintain.
			for _, candidate := range []error{liveErr.Err, unobsErr, longErr, unverifiedLongErr, &afs.LockTimeoutError{StaleDirNoCAS: true}} {
				hint := formatCLILockTimeoutHint(candidate)
				if strings.Contains(hint, "aoci_maintain") {
					t.Fatalf("CLI lock timeout hint must not tell CLI user to call aoci_maintain: %q", hint)
				}
			}
		})
	}
}

func TestCLILockTimeoutLocalizationOnConfigInitUpdateRemove(t *testing.T) {
	// Plant a stale directory lock so AcquireIndexLock returns ErrLockTimeout immediately (<10ms).
	plantStaleDir := func(t *testing.T, root string) {
		t.Helper()
		lockPath := filepath.Join(root, ".aoci", "lock")
		_ = os.RemoveAll(lockPath)
		if err := os.MkdirAll(lockPath, 0o700); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * time.Minute)
		if err := os.Chtimes(lockPath, old, old); err != nil {
			t.Fatal(err)
		}
	}

	previous := textassets.ActiveLocale()
	textassets.SetActiveLocale(textassets.LegacyLocale)
	t.Cleanup(func() { textassets.SetActiveLocale(previous) })

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package demo\n\nfunc Demo() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var setupOut, setupErr bytes.Buffer
	if rc := executeCLI([]string{"--repo", root, "--quiet", "init"}, &setupOut, &setupErr); rc != ExitOK {
		t.Fatalf("init failed rc=%d: %s %s", rc, setupOut.String(), setupErr.String())
	}
	if rc := executeCLI([]string{"--repo", root, "--quiet", "scan"}, &setupOut, &setupErr); rc != ExitOK {
		t.Fatalf("scan failed rc=%d: %s %s", rc, setupOut.String(), setupErr.String())
	}
	plantStaleDir(t, root)

	// config set locale: exit 3, error_code=config, localized zh-CN without raw English index_lock_timeout.
	var stdout, stderr bytes.Buffer
	rc := executeCLI([]string{"--repo", root, "--json", "config", "set", "locale", "en-US"}, &stdout, &stderr)
	if rc != ExitConfig {
		t.Fatalf("config set locale under lock must exit %d, got %d (out=%q err=%q)", ExitConfig, rc, stdout.String(), stderr.String())
	}
	var env cliJSONErrorEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, stdout.String())
	}
	if env.ErrorCode != "config" || strings.Contains(env.Message, "index_lock_timeout") || !strings.Contains(env.Message, ".aoci/lock") {
		t.Fatalf("config set locale zh-CN lock timeout unexpected envelope: %+v", env)
	}

	// index relocate: exit 3, error_code=config, localized zh-CN without raw English index_lock_timeout.
	stdout.Reset()
	stderr.Reset()
	rc = executeCLI([]string{"--repo", root, "--json", "index", "relocate"}, &stdout, &stderr)
	if rc != ExitConfig {
		t.Fatalf("index relocate under lock must exit %d, got %d (out=%q err=%q)", ExitConfig, rc, stdout.String(), stderr.String())
	}
	var relEnv cliJSONErrorEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &relEnv); err != nil {
		t.Fatalf("invalid index relocate json: %v (%s)", err, stdout.String())
	}
	if relEnv.ErrorCode != "config" || strings.Contains(relEnv.Message, "index_lock_timeout") || !strings.Contains(relEnv.Message, ".aoci/lock") {
		t.Fatalf("index relocate zh-CN lock timeout unexpected envelope: %+v", relEnv)
	}

	// update-entry: exit 3, error_code=config, [write_conflict], hint must NOT say aoci_maintain.
	stdout.Reset()
	stderr.Reset()
	sha, err := baseline.HashFile(filepath.Join(root, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	rc = executeCLI([]string{"--repo", root, "--json", "update-entry", "--path", "a.go", "--entry", "a.go[CG5T]: F:CLI lock test | R:- | A:- | S:-", "--source-sha256", sha.SHA256}, &stdout, &stderr)
	if rc != ExitConfig {
		t.Fatalf("update-entry under lock must exit %d, got %d (out=%q err=%q)", ExitConfig, rc, stdout.String(), stderr.String())
	}
	var updEnv cliJSONErrorEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &updEnv); err != nil {
		t.Fatalf("invalid update-entry json: %v (%s)", err, stdout.String())
	}
	if updEnv.ErrorCode != "config" || !strings.Contains(updEnv.Message, "[write_conflict]") || strings.Contains(updEnv.Message, "aoci_maintain") || !strings.Contains(updEnv.Message, ".aoci/lock") {
		t.Fatalf("update-entry lock timeout unexpected envelope: %+v", updEnv)
	}

	// init warning: localized zh-CN without raw English index_lock_timeout.
	warn := advanceInitBaseline(root, nil)
	if strings.Contains(warn, "index_lock_timeout") || !strings.Contains(warn, ".aoci/lock") {
		t.Fatalf("init lock warning in zh-CN must be localized without raw English: %q", warn)
	}

	// scope activate under held lock continues returning exit 2, error_code=managed_scope_invalid,
	// and message containing managed_scope_lock_failed (Must-Fix 2 spec contract).
	_ = os.RemoveAll(filepath.Join(root, ".aoci", "lock"))
	stdout.Reset()
	stderr.Reset()
	if rc := executeCLI([]string{"--repo", root, "--quiet", "scope", "budget", "set", "--target-tokens", "60000"}, &stdout, &stderr); rc != ExitOK {
		t.Fatalf("scope budget set failed rc=%d: %s %s", rc, stdout.String(), stderr.String())
	}
	plantStaleDir(t, root)
	stdout.Reset()
	stderr.Reset()
	rc = executeCLI([]string{"--repo", root, "--json", "scope", "activate"}, &stdout, &stderr)
	if rc != ExitInvalid {
		t.Fatalf("scope activate under lock must exit %d, got %d (out=%q err=%q)", ExitInvalid, rc, stdout.String(), stderr.String())
	}
	var scopeEnv cliJSONErrorEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &scopeEnv); err != nil {
		t.Fatalf("invalid scope activate json: %v (%s)", err, stdout.String())
	}
	if scopeEnv.ErrorCode != "managed_scope_invalid" || !strings.Contains(scopeEnv.Message, "managed_scope_lock_failed") {
		t.Fatalf("scope activate lock timeout must report managed_scope_invalid / managed_scope_lock_failed, got %+v", scopeEnv)
	}
}

package cognitiontxn

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/textassets"
)

// writeCutExchange leaves what a process stopped between an AtomicWriteCAS
// exchange and its cleanup leaves: the target holds target, the swap holds
// swap, and the intent names expected -> written.
func writeCutExchange(t *testing.T, path string, target, swap, expected, written []byte) {
	t.Helper()
	intent, err := json.Marshal(map[string]string{"expected_sha256": SHA256(expected), "new_sha256": SHA256(written)})
	if err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string][]byte{path: target, path + ".aoci-cas.swap": swap, path + ".aoci-cas.intent": intent} {
		if err := os.WriteFile(file, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Classify judges a cut exchange by the bytes settling it would leave and
// writes nothing, so a status stays read-only (rv34); SettleTargets, which
// resume and rollback call first, settles it: a completed exchange reads as
// the postimage with nothing left beside it, and one that captured
// third-party bytes restores them instead of reading as done (audit G1-02).
func TestClassifyReadsACutExchangeAndSettleTargetsSettlesIt(t *testing.T) {
	pre, post, third := []byte("pre\n"), []byte("post\n"), []byte("third party\n")

	dir := t.TempDir()
	completed := filepath.Join(dir, "aoci.code.txt")
	writeCutExchange(t, completed, post, pre, pre, post)
	state, _, err := Classify(completed, SHA256(pre), SHA256(post), false)
	if err != nil || state != StatePostimage {
		t.Fatalf("completed exchange: state=%s err=%v", state, err)
	}
	if _, err := os.Lstat(completed + ".aoci-cas.intent"); err != nil {
		t.Fatalf("Classify settled the exchange: %v", err)
	}
	if err := SettleTargets(dir, "aoci.code.txt"); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".aoci-cas.swap", ".aoci-cas.intent"} {
		if _, err := os.Lstat(completed + suffix); !os.IsNotExist(err) {
			t.Fatalf("%s left beside a settled target: %v", suffix, err)
		}
	}

	dir = t.TempDir()
	conflicted := filepath.Join(dir, "aoci.code.txt")
	writeCutExchange(t, conflicted, post, third, pre, post)
	state, _, err = Classify(conflicted, SHA256(pre), SHA256(post), false)
	if err != nil || state != StateUnknown {
		t.Fatalf("third-party exchange read as %s (err=%v), want unknown", state, err)
	}
	if data, _ := os.ReadFile(conflicted); string(data) != string(post) {
		t.Fatalf("Classify rewrote the target: %q", data)
	}
	if err := SettleTargets(dir, "aoci.code.txt"); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(conflicted); string(data) != string(third) {
		t.Fatalf("third-party bytes were not restored: %q", data)
	}
}

func TestSettleTargetsDeleteOnlyClearsProvableAndRefusesRollback(t *testing.T) {
	pre, post, third := []byte("pre\n"), []byte("post\n"), []byte("third party\n")

	dir := t.TempDir()
	completed := filepath.Join(dir, "aoci.code.txt")
	writeCutExchange(t, completed, post, pre, pre, post)
	if err := SettleTargetsDeleteOnly(dir, "  ", "aoci.code.txt"); err != nil {
		t.Fatalf("delete-only settle on provable post-exchange failed: %v", err)
	}
	for _, suffix := range []string{".aoci-cas.swap", ".aoci-cas.intent"} {
		if _, err := os.Lstat(completed + suffix); !os.IsNotExist(err) {
			t.Fatalf("%s left beside settled target: %v", suffix, err)
		}
	}
	if data, _ := os.ReadFile(completed); string(data) != string(post) {
		t.Fatalf("delete-only settle altered target: %q", data)
	}

	dir = t.TempDir()
	conflicted := filepath.Join(dir, "aoci.code.txt")
	writeCutExchange(t, conflicted, post, third, pre, post)
	for _, tc := range []struct {
		locale string
		want   string
	}{
		{locale: textassets.DefaultLocale, want: "aoci index agent guide --agent <host> --json"},
		{locale: textassets.LegacyLocale, want: "请先调用无参 aoci_maintain"},
	} {
		prev := textassets.ActiveLocale()
		if err := textassets.SetActiveLocale(tc.locale); err != nil {
			t.Fatal(err)
		}
		err := SettleTargetsDeleteOnly(dir, "aoci.code.txt")
		_ = textassets.SetActiveLocale(prev)
		if err == nil {
			t.Fatalf("locale %s: delete-only settle must refuse rollback-shaped exchange", tc.locale)
		}
		if !errors.Is(err, ErrPendingAtomicWrite) {
			t.Fatalf("locale %s: expected ErrPendingAtomicWrite, got %v", tc.locale, err)
		}
		if !strings.Contains(err.Error(), "pending_atomic_write") || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("locale %s: expected localized guidance containing %q, got %q", tc.locale, tc.want, err.Error())
		}
	}
	if data, _ := os.ReadFile(conflicted); string(data) != string(post) {
		t.Fatalf("delete-only refusal altered target: %q", data)
	}
}

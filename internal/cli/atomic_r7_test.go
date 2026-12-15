package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestCLIRemoveEntryRefusesReceiptlessRollbackSwapWithZeroWrites(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		code := executeCLI(append([]string{"--repo", root}, args...), &outBuf, &errBuf)
		return code, outBuf.String(), errBuf.String()
	}

	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "orphan.go"), []byte("package main\nfunc orphan() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("init", "--locale", textassets.DefaultLocale); code != 0 {
		t.Fatalf("init failed: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := run("scan"); code != 0 {
		t.Fatalf("scan failed: %d %s %s", code, out, errOut)
	}
	volPath := filepath.Join(root, "aoci.code.txt")
	volContent := cognition.CodeVolumeMarker + "\n===Go sources" + filepath.ToSlash(root) + "/===\n" +
		"main.go[CD9S]: F:main entry | R:- | A:main | S:Keep deterministic\n" +
		"orphan.go[CD5T]: F:orphan helper | R:- | A:- | S:-\n"
	if err := os.WriteFile(volPath, []byte(volContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		t.Fatal(err)
	}
	snap, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snap)); err != nil {
		t.Fatal(err)
	}
	// Remove orphan.go on disk so remove-entry has a legitimate target.
	if err := os.Remove(filepath.Join(root, "orphan.go")); err != nil {
		t.Fatal(err)
	}

	curVol, err := os.ReadFile(volPath)
	if err != nil {
		t.Fatal(err)
	}
	curSum := sha256.Sum256(curVol)
	oldSum := sha256.Sum256([]byte("older"))
	intentRaw, _ := json.Marshal(map[string]string{
		"target":          "aoci.code.txt",
		"expected_sha256": hex.EncodeToString(oldSum[:]),
		"new_sha256":      hex.EncodeToString(curSum[:]),
	})
	if err := os.WriteFile(volPath+".aoci-cas.intent", intentRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(volPath+".aoci-cas.swap", []byte(cognition.CodeVolumeMarker+"\nunplanned capture\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := run("remove-entry", "--path", "orphan.go")
	if code == 0 {
		t.Fatalf("CLI remove-entry must refuse rollback-shaped receiptless swap, got exit 0: %s %s", out, errOut)
	}
	afterVol, err := os.ReadFile(volPath)
	if err != nil || !bytes.Equal(afterVol, curVol) {
		t.Fatalf("CLI remove-entry must not modify aoci.code.txt on refusal")
	}
	for _, suffix := range []string{".aoci-cas.intent", ".aoci-cas.swap"} {
		if _, err := os.Lstat(volPath + suffix); err != nil {
			t.Fatalf("CLI remove-entry must preserve %s on refusal: %v", suffix, err)
		}
	}
	txEntries, _ := os.ReadDir(filepath.Join(root, ".aoci", "transactions"))
	for _, e := range txEntries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			t.Fatalf("CLI remove-entry left pending transaction receipt %s on refusal", e.Name())
		}
	}
}

func TestOversizeVsUnprovableGuideAndGovernanceWording(t *testing.T) {
	for _, tc := range []struct {
		locale       string
		wantOversize string
		forbidManual string
	}{
		{locale: textassets.DefaultLocale, wantOversize: "oversize", forbidManual: "unprovable"},
		{locale: textassets.LegacyLocale, wantOversize: "过大", forbidManual: "无法证明"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			root := t.TempDir()
			run := func(args ...string) (int, string, string) {
				t.Helper()
				var outBuf, errBuf bytes.Buffer
				code := executeCLI(append([]string{"--repo", root}, args...), &outBuf, &errBuf)
				return code, outBuf.String(), errBuf.String()
			}
			if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if code, out, errOut := run("init", "--locale", tc.locale); code != 0 {
				t.Fatalf("init failed: %d %s %s", code, out, errOut)
			}
			if code, out, errOut := run("scan"); code != 0 {
				t.Fatalf("scan failed: %d %s %s", code, out, errOut)
			}
			volPath := filepath.Join(root, "aoci.code.txt")
			curVol, _ := os.ReadFile(volPath)
			curSum := sha256.Sum256(curVol)
			zerosSum := sha256.Sum256(bytes.Repeat([]byte{0}, 17<<20))
			intentRaw, _ := json.Marshal(map[string]string{
				"target":          "aoci.code.txt",
				"expected_sha256": hex.EncodeToString(zerosSum[:]),
				"new_sha256":      hex.EncodeToString(curSum[:]),
			})
			if err := os.WriteFile(volPath+".aoci-cas.intent", intentRaw, 0o644); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(volPath + ".aoci-cas.swap")
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Truncate(17 << 20); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
			_ = f.Close()

			_, verifyOut, _ := run("verify")
			if !strings.Contains(strings.ToLower(verifyOut), strings.ToLower(tc.wantOversize)) {
				t.Fatalf("verify output must say %q for oversize swap:\n%s", tc.wantOversize, verifyOut)
			}
			_, guideOut, _ := run("index", "agent", "guide", "--agent", "claude-code", "--json")
			var guide struct {
				Instructions []string `json:"instructions"`
				Stop         struct {
					SafeNextAction string `json:"safe_next_action"`
				} `json:"stop"`
			}
			if err := json.Unmarshal([]byte(guideOut), &guide); err != nil {
				t.Fatalf("parse guide json: %v\n%s", err, guideOut)
			}
			if !strings.Contains(strings.ToLower(guide.Stop.SafeNextAction), strings.ToLower(tc.wantOversize)) || strings.Contains(strings.ToLower(guide.Stop.SafeNextAction), strings.ToLower(tc.forbidManual)) {
				t.Fatalf("guide stop.safe_next_action must distinguish oversize (%q) from unprovable (%q):\n%s", tc.wantOversize, tc.forbidManual, guide.Stop.SafeNextAction)
			}
			var foundSwapLine, foundIntentLine bool
			for _, inst := range guide.Instructions {
				lower := strings.ToLower(inst)
				if strings.HasPrefix(inst, "aoci.code.txt.aoci-cas.swap") {
					foundSwapLine = true
					if !strings.Contains(lower, strings.ToLower(tc.wantOversize)) {
						t.Fatalf("oversize swap instruction must mention %q:\n%s", tc.wantOversize, inst)
					}
				}
				if strings.HasPrefix(inst, "aoci.code.txt.aoci-cas.intent") {
					foundIntentLine = true
					if strings.Contains(lower, strings.ToLower(tc.wantOversize)) {
						t.Fatalf("small companion intent must NOT be labelled %q:\n%s", tc.wantOversize, inst)
					}
					if strings.Contains(lower, strings.ToLower(tc.forbidManual)) {
						t.Fatalf("small companion intent must NOT be labelled %q:\n%s", tc.forbidManual, inst)
					}
				}
			}
			if !foundSwapLine || !foundIntentLine {
				t.Fatalf("expected both swap and intent instructions, got: %#v", guide.Instructions)
			}
		})
	}
}

//go:build windows

package mcptools

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestMCPWindowsAtomicBatchReportsBlockedExchange(t *testing.T) {
	root := buildSingleCodeWriteRepo(t, false)
	setRepoLocale(t, root, textassets.DefaultLocale)
	rootText := volumeFileText(t, root, "aoci.txt")
	writeVolumeTestFile(t, root, "aoci.txt", strings.Replace(rootText, "#Locale: zh-CN", "#Locale: en-US", 1))

	const sourcePath = "model.pdm"
	const prefix = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n<schema label=\"資料\">"
	const suffix = "</schema>\r\n"
	writeVolumeTestFile(t, root, sourcePath, prefix+strings.Repeat("x", 754112-len(prefix)-len(suffix))+suffix)

	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}

	session := connectMCPClient(t, root)
	maintainText := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
	var maintain volumeMaintainResult
	if err := json.Unmarshal([]byte(maintainText), &maintain); err != nil {
		t.Fatal(err)
	}
	if maintain.CodePlan == nil || len(maintain.Candidates) != 1 || maintain.Candidates[0].Path != sourcePath {
		t.Fatalf("expected one issued Code candidate for the XML source: %s", maintainText)
	}
	candidate := maintain.Candidates[0]
	const entry = "model.pdm[CD9T]: F:Describes the fixture schema | R:- | A:- | S:-"
	request := map[string]any{
		"code_batch_id": maintain.CodePlan.BatchID,
		"entries": []map[string]any{{
			"path": candidate.Path, "candidate_id": candidate.CandidateID,
			"source_sha256": candidate.SourceSHA256, "new_entry": entry,
		}},
	}
	codeBefore := volumeFileText(t, root, "aoci.code.txt")
	baselineBefore := volumeFileText(t, root, ".aoci/baseline.json")
	target := filepath.Join(root, "aoci.code.txt")
	targetName, err := windows.UTF16PtrFromString(target)
	if err != nil {
		t.Fatal(err)
	}
	// Permit normal reads and writes. Omitting FILE_SHARE_DELETE forces the
	// native replace to refuse when it requests DELETE access to this target.
	handle, err := windows.CreateFile(targetName, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if handle != windows.InvalidHandle {
			_ = windows.CloseHandle(handle)
		}
	})

	rejected := callVolumeTool(t, session, "aoci_update_entry", request)
	var stopped autoResult
	if err := json.Unmarshal([]byte(rejected), &stopped); err != nil {
		t.Fatalf("rejected exchange did not return an Apply result: %v: %s", err, rejected)
	}
	if stopped.Status != autoStatusStopped || stopped.Applied != 0 || stopped.FormalWritesStarted || len(stopped.Findings) != 1 {
		t.Fatalf("unexpected zero-write stop: %s", rejected)
	}
	diagnostic := stopped.Findings[0].Cause
	for _, expected := range []string{"[internal]", "operation=exchange", "os_error=" + strconv.FormatUint(uint64(windows.ERROR_SHARING_VIOLATION), 10)} {
		if !strings.Contains(diagnostic, expected) {
			t.Fatalf("native write failure did not retain %q: %s", expected, diagnostic)
		}
	}
	if strings.Contains(diagnostic, root) || strings.Contains(diagnostic, filepath.ToSlash(root)) || strings.Contains(diagnostic, "ReplaceFileW") {
		t.Fatalf("write diagnostic leaked a native message or local path: %s", diagnostic)
	}
	if codeBefore != volumeFileText(t, root, "aoci.code.txt") || baselineBefore != volumeFileText(t, root, ".aoci/baseline.json") {
		t.Fatal("rejected exchange changed the Code Volume or Baseline")
	}
	for _, pattern := range []string{target + ".aoci-cas.*", filepath.Join(root, ".aoci", "transactions", "entries-*.json")} {
		if paths, err := filepath.Glob(pattern); err != nil || len(paths) != 0 {
			t.Fatalf("zero-write exchange left active recovery artifacts: paths=%v err=%v", paths, err)
		}
	}

	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	handle = windows.InvalidHandle
	retried := callVolumeTool(t, session, "aoci_update_entry", request)
	var result autoResult
	if err := json.Unmarshal([]byte(retried), &result); err != nil {
		t.Fatalf("retry did not return an Apply result: %v: %s", err, retried)
	}
	if result.Status != autoStatusApplied || result.Applied != 1 || !result.Aligned ||
		!strings.Contains(volumeFileText(t, root, "aoci.code.txt"), entry) {
		t.Fatalf("the same batch did not apply and align after release: %s", retried)
	}
}

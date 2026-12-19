package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEstimateBPETokensAndStreamingBoundaryParity(t *testing.T) {
	ascii := bytes.Repeat([]byte("func handler(ctx context.Context) error { return nil }\n"), 1200)
	lines, size, streamTokens, err := countLinesAndBPETokens(bytes.NewReader(ascii))
	if err != nil {
		t.Fatal(err)
	}
	if lines != 1200 || int(size) != len(ascii) {
		t.Fatalf("unexpected lines/size: got (%d, %d), want (1200, %d)", lines, size, len(ascii))
	}
	if direct := estimateBPETokens(ascii); streamTokens != direct {
		t.Fatalf("streaming BPE tokens %d != direct %d", streamTokens, direct)
	}
	// ASCII ~4 bytes/token, well below the UTF-8/3 budget estimate.
	if streamTokens >= len(ascii)/3 || streamTokens < len(ascii)/5 {
		t.Fatalf("ASCII BPE estimate out of expected band: %d for %d bytes", streamTokens, len(ascii))
	}

	// Place a 3-byte CJK character right across the 32 KiB streaming boundary.
	cjk := append(bytes.Repeat([]byte("a"), 32*1024-1), []byte("中文索引测试行\n")...)
	cjkLines, cjkSize, cjkStream, err := countLinesAndBPETokens(bytes.NewReader(cjk))
	if err != nil {
		t.Fatal(err)
	}
	if cjkLines != 1 || int(cjkSize) != len(cjk) {
		t.Fatalf("unexpected cjk lines/size: (%d, %d)", cjkLines, cjkSize)
	}
	if direct := estimateBPETokens(cjk); cjkStream != direct {
		t.Fatalf("cross-boundary streaming BPE tokens %d != direct %d", cjkStream, direct)
	}
}

func TestCoverageDualCompressionRatiosAndRootOverviewExtraction(t *testing.T) {
	root := buildVolumesRepo(t)
	// Add Global-Invariants to Root and grow main.go so ratios are clearly > 1.
	rootText := readFile(t, root, "aoci.txt")
	rootText = strings.Replace(rootText, "#Project: ui fixture\n", "#Project: UI showcase fixture\n#Global-Invariants: Read-only panel never writes\n", 1)
	if err := os.WriteFile(filepath.Join(root, "aoci.txt"), []byte(rootText), 0o644); err != nil {
		t.Fatal(err)
	}
	source := strings.Repeat("package main // deterministic line for ratio testing\n", 300)
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}

	handler := testServer(t, root).handler()
	resp := get(t, handler, "/api/state?repo="+root, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("state status %d: %s", resp.Code, resp.Body.String())
	}
	var snapshot Snapshot
	if err := json.Unmarshal(resp.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.ProjectSummary != "UI showcase fixture" {
		t.Fatalf("project_summary = %q", snapshot.ProjectSummary)
	}
	if snapshot.GlobalInvariants != "Read-only panel never writes" {
		t.Fatalf("global_invariants = %q", snapshot.GlobalInvariants)
	}
	c := snapshot.Coverage
	if c == nil {
		t.Fatal("coverage nil")
	}
	if c.Files != 1 || c.Lines != 300 || c.CodeIndexObjects != 1 || c.CodeIndexLines != 3 {
		t.Fatalf("unexpected coverage counts: %+v", c)
	}
	if c.TotalIndexLines != snapshot.Assets["root"].Lines+snapshot.Assets["meta"].Lines+snapshot.Assets["code"].Lines {
		t.Fatalf("total_index_lines=%d does not sum formal assets", c.TotalIndexLines)
	}
	if c.EstimatedBPETokens <= 0 || c.CodeIndexBPETokens <= 0 || c.IndexBPETokens < c.CodeIndexBPETokens {
		t.Fatalf("unexpected BPE tokens: %+v", c)
	}
	if c.TokenRatio <= 10 || c.LineRatio != 100.0 || c.EntryLineRatio != 300.0 {
		t.Fatalf("unexpected dual ratios: token=%.1f line=%.1f entry=%.1f", c.TokenRatio, c.LineRatio, c.EntryLineRatio)
	}
}

func TestCoverageStatCacheReusesAgedFilesAndDetectsEdits(t *testing.T) {
	root := buildVolumesRepo(t)
	mainPath := filepath.Join(root, "main.go")
	aged := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(mainPath, aged, aged); err != nil {
		t.Fatal(err)
	}

	stats := map[string]sourceStatEntry{}
	first, _ := buildSnapshotWithStats(root, Options{Locale: "en-US"}, nil, stats)
	if first.Coverage == nil || first.Coverage.Lines != 1 {
		t.Fatalf("unexpected first coverage: %+v", first.Coverage)
	}
	if _, ok := stats["main.go"]; !ok {
		t.Fatal("expected main.go cached in sourceStats")
	}
	// Backdate checkedAt past racy window to simulate reuse across refreshes.
	entry := stats["main.go"]
	entry.checkedAt = time.Now().Add(-5 * time.Second)
	stats["main.go"] = entry
	stats["deleted.go"] = sourceStatEntry{size: 10, lines: 1}

	second, _ := buildSnapshotWithStats(root, Options{Locale: "en-US"}, nil, stats)
	if second.Coverage == nil || second.Coverage.Lines != 1 {
		t.Fatalf("unexpected reused coverage: %+v", second.Coverage)
	}
	if _, stillThere := stats["deleted.go"]; stillThere {
		t.Fatal("expected unseen path pruned from sourceStats")
	}

	// Edit main.go and verify cache invalidates immediately.
	if err := os.WriteFile(mainPath, []byte("package main\nvar a = 1\nvar b = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	third, _ := buildSnapshotWithStats(root, Options{Locale: "en-US"}, nil, stats)
	if third.Coverage == nil || third.Coverage.Lines != 3 {
		t.Fatalf("expected updated line count 3, got %+v", third.Coverage)
	}
}

func TestEffectiveRootsMergesDynamicDiscoveryOnlyWhenEnabled(t *testing.T) {
	s := testServer(t, "/repo/a")
	discovered := []Instance{{PID: 123, Root: "/repo/b"}}
	if got := s.effectiveRoots(discovered); len(got) != 1 || got[0] != "/repo/a" {
		t.Fatalf("Discover=false must keep fixed roots: %v", got)
	}
	s.options.Discover = true
	if got := s.effectiveRoots(discovered); len(got) != 2 || got[1] != "/repo/b" {
		t.Fatalf("Discover=true must append discovered root: %v", got)
	}
}

package ui

import (
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
)

func TestMeasureCoverageSupportsDatabaseOnlyAndNilFactsString(t *testing.T) {
	set := &cognition.Set{
		Root:    cognition.Asset{Raw: []byte("#AOCI-ROOT-MANIFEST: 1\n")},
		Meta:    cognition.Asset{Raw: []byte("#AOCI-META-VOLUME: 1\n")},
		Volumes: map[string]*cognition.Asset{"database": {Raw: []byte("#AOCI-DATABASE-VOLUME: 1\n")}},
	}
	cov := measureCoverage(t.TempDir(), set, nil, 25, nil)
	if cov == nil {
		t.Fatal("measureCoverage returned nil for database-only cognition set (T4-13)")
	}
	if cov.TotalIndexLines != 3 || cov.IndexBPETokens == 0 {
		t.Fatalf("expected non-zero whole-index metrics for database-only set, got %+v", cov)
	}
	snap := Snapshot{Root: "/tmp/example"}
	if got := snap.String(); got != "/tmp/example: unavailable" {
		t.Fatalf("Snapshot.String() with nil Facts = %q, want unavailable (T4-16)", got)
	}
}

func TestParseServerCommandLineIgnoresFlagValueNamedMCP(t *testing.T) {
	if _, ok := parseServerCommandLine(42, []string{"/usr/local/bin/aoci", "--locale", "mcp", "status"}); ok {
		t.Fatal("parseServerCommandLine mistook --locale value 'mcp' for mcp subcommand (T4-15)")
	}
	inst, ok := parseServerCommandLine(43, []string{"/usr/local/bin/aoci", "--repo", "/tmp/myrepo", "mcp"})
	if !ok || inst.Root != "/tmp/myrepo" {
		t.Fatalf("valid aoci mcp invocation not parsed: ok=%v inst=%+v", ok, inst)
	}
}

package mcptools

import (
	"context"
	"os"
	"testing"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/testkit"
	"github.com/aoci-spec/aoci-code/textassets"
)

// TestServerReadsConfigurationWithoutWritingIt pins that the MCP server never
// writes the legacy Locale upgrade and never mutates process-wide ActiveLocale
// on construction. A Legacy repository with no team configuration, or with one
// that predates the Locale field, is served as zh-CN either way; a write here
// would drift the configuration bytes that a migration envelope or Scope
// preview prepared before the server started is bound to.
func TestServerReadsConfigurationWithoutWritingIt(t *testing.T) {
	testkit.PinLocale(t, textassets.DefaultLocale)
	root := t.TempDir()
	testkit.WriteFile(t, root, "aoci.txt", "# legacy\n")
	serve := func() *mcp.Server {
		t.Helper()
		srv, err := NewServerIsolated(root, "config-read-only-test")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = loadCognitionCtx(root)
		appendWriteFailEvent(root, "update_entries_batch", ledger.SourceAgent, &Fail{Code: errBadArgs, Msg: "probe"}, time.Now())
		appendAutoFinalizeEvent(root, autoStatusRepairRequired, autoMetrics{})
		return srv
	}

	srv := serve()
	if got := textassets.ActiveLocale(); got != textassets.DefaultLocale {
		t.Fatalf("NewServerIsolated mutated process ActiveLocale to %q, want %q", got, textassets.DefaultLocale)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "dev"}, nil)
	clientSession, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()
	listed, err := clientSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	hasHanDescription := false
	for _, tool := range listed.Tools {
		for _, r := range tool.Description {
			if unicode.Is(unicode.Han, r) {
				hasHanDescription = true
				break
			}
		}
	}
	if !hasHanDescription {
		t.Fatal("expected legacy repository MCP tool descriptions to be served in zh-CN")
	}
	if _, err := os.Lstat(config.FilePath(root)); !os.IsNotExist(err) {
		t.Fatalf("the server wrote a team configuration: %v", err)
	}

	original := "{\"version\":1,\"index_path\":\"aoci.txt\"}\n"
	testkit.WriteFile(t, root, ".aoci/config.json", original)
	_ = serve()
	after, err := os.ReadFile(config.FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != original {
		t.Fatalf("the server rewrote a pre-Locale configuration:\n%s", after)
	}
}

package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/aoci-spec/aoci-code/engine"
	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/index"
	"github.com/aoci-spec/aoci-code/textassets"
)

func buildLocaleVolumesFixture(t *testing.T, locale string) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.DefaultConfig()
	cfg.Locale = locale
	cfg.LedgerEnabled = false
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	write("app.go", "package main\nfunc main() {}\n")
	write("aoci.txt", cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: "+locale+"\n#Project: locale fixture\n"+
		"#Global-Invariants: keep invariant\n"+
		"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=- state=enabled\n"+
		"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta state=enabled\n")
	write("aoci.meta.txt", cognition.MetaVolumeMarker+"\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n#Object-Kinds: code=file database=table\n"+
		"#[Tag dictionary: code]\n#A Layer: E-EntryBoundary\n#B Module: G-CrossDomain\n#C Importance: 5-medium\n#E Scale: T-tiny<100\n"+
		"#[Tag dictionary: database]\n#A Layer: E-EntityMaster\n#B Module: G-CrossDomain\n#C Importance: 5-medium\n#E Scale: T-tiny<100\n")
	write("aoci.code.txt", cognition.CodeVolumeMarker+"\n\n===/"+index.NeutralRepositoryRoot+"/===\n"+
		"app.go[EG5T]: F:Starts app | R:- | A:main | S:-\n")
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	return root
}

func containsHan(text string) bool {
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestConcurrentMixedLocaleRepositories(t *testing.T) {
	prevLocale := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(prevLocale) })
	if err := textassets.SetActiveLocale(textassets.DefaultLocale); err != nil {
		t.Fatal(err)
	}

	enRoot := buildLocaleVolumesFixture(t, textassets.DefaultLocale)
	zhRoot := buildLocaleVolumesFixture(t, textassets.LegacyLocale)

	enRepo, err := engine.Open(enRoot)
	if err != nil {
		t.Fatal(err)
	}
	zhRepo, err := engine.Open(zhRoot)
	if err != nil {
		t.Fatal(err)
	}
	// Open must not mutate process-wide ActiveLocale.
	if got := textassets.ActiveLocale(); got != textassets.DefaultLocale {
		t.Fatalf("Open(zh-CN) mutated process ActiveLocale to %q, want %q", got, textassets.DefaultLocale)
	}

	ctx := context.Background()
	enSession, err := enRepo.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer enSession.Close()
	zhSession, err := zhRepo.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer zhSession.Close()

	const iterations = 12
	var wg sync.WaitGroup
	errCh := make(chan error, 4)

	runWorker := func(repo *engine.Repository, session *engine.Session, wantHan bool) {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			if _, err := repo.Cognition(); err != nil {
				errCh <- err
				return
			}
			if _, err := repo.Identity(); err != nil {
				errCh <- err
				return
			}
			if _, err := repo.Governance(); err != nil {
				errCh <- err
				return
			}
			if _, err := repo.Overview("all"); err != nil {
				errCh <- err
				return
			}
			rules, err := session.Call(ctx, "aoci_rules", nil)
			if err != nil {
				errCh <- err
				return
			}
			if containsHan(rules.Text) != wantHan {
				t.Errorf("locale %s aoci_rules Han=%v, want %v: %q", repo.Locale(), containsHan(rules.Text), wantHan, rules.Text[:min(80, len(rules.Text))])
				return
			}
			search, err := session.Call(ctx, "aoci_search", map[string]any{"keyword": "Starts"})
			if err != nil {
				errCh <- err
				return
			}
			if containsHan(search.Text) != wantHan {
				t.Errorf("locale %s aoci_search Han=%v, want %v: %q", repo.Locale(), containsHan(search.Text), wantHan, search.Text)
				return
			}
			if !strings.Contains(search.Text, "app.go") {
				t.Errorf("locale %s aoci_search missing app.go: %q", repo.Locale(), search.Text)
				return
			}
		}
	}

	wg.Add(2)
	go runWorker(enRepo, enSession, false)
	go runWorker(zhRepo, zhSession, true)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

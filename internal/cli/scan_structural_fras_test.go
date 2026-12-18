package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func TestFirstScanCountsExistingStructuralFRASRepairOnEmptyAndBinarySources(t *testing.T) {
	cases := []struct {
		name        string
		mainContent []byte
	}{
		{
			name:        "empty_file",
			mainContent: []byte{},
		},
		{
			name:        "binary_file",
			mainContent: []byte{0x00, 0x01, 0x02, 0xff, 'a', 'o', 'c', 'i'},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.DefaultConfig()
			cfg.Locale = "en-US"
			cfg.IndexPath = "aoci.txt"
			scope := cfg.EffectiveManagedScope()
			cfg.ManagedScope = &scope
			v1 := cognitionbudget.DefaultV1Policy(machinecontract.BudgetModeEnforce)
			cfg.CognitionBudget = &v1
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			write := func(rel string, data []byte) {
				t.Helper()
				full := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("main.go", tc.mainContent)
			// Keep one un-authored empty file beside main.go to verify ordinary
			// new-file curation classification is still preserved.
			write("unauthored_empty.txt", []byte{})
			write("aoci.txt", []byte(cognition.RootManifestMarker+"\n#Format-Version: cognition-volumes/v1\n#Locale: en-US\n#Project: scan-structural-test\n"+
				"#Volume: id=meta kind=meta path=aoci.meta.txt format=meta-v1 depends=-\n"+
				"#Volume: id=code kind=code path=aoci.code.txt format=object-fras-v2 depends=meta\n"))
			write("aoci.meta.txt", []byte(cognition.MetaVolumeMarker+"\n#Object-Protocol: repository-cognition-object/v2\n#FRAS-Discipline: 2\n"+
				"#FRAS-v2-Limits-Authority: machine-contract\n#S-Admission: non-inferable-and-error-preventing\n"+
				"#Object-Kinds: code=file database=table\n#S quota: C9-8≤600 C7-4≤200 C3-1≤50\n"+
				"#[Tag dictionary: code]\n#A Layer: C Code\n#B Module: D Domain\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"+
				"#[Tag dictionary: database]\n#A Layer: D Database\n#B Module: B Business\n#C Importance: 9 8 7 5 3 1\n#E Scale: L M S T\n"))
			write("aoci.code.txt", []byte(cognition.CodeVolumeMarker+"\n\n===/<repository>/===\n"+
				"main.go[CD5T]: F:"+strings.Repeat("f", 200)+" | R:- | A:main | S:-\n"))

			if _, err := cognition.Load(root, cfg.IndexPath); err != nil {
				t.Fatalf("fixture cognition.Load failed: %v", err)
			}

			skipped := classifyFirstBuildSources(root, cfg, []string{"main.go", "unauthored_empty.txt"})
			if skipped.Total != 1 || skipped.Empty != 1 || skipped.Binary != 0 {
				t.Fatalf("existing structural-repair entry must not be classified as skipped: got %+v", skipped)
			}
			if len(skipped.actionable) != 1 || skipped.actionable[0] != "main.go" {
				t.Fatalf("actionable = %v, want [main.go]", skipped.actionable)
			}
			estimate := estimateScanAuthoring(root, cfg, skipped)
			if estimate.Targets != 1 || estimate.Rounds != 1 {
				t.Fatalf("estimate = %+v, want Targets=1 Rounds=1", estimate)
			}
		})
	}
}

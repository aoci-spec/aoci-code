package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/testkit"
	"github.com/aoci-spec/aoci-code/internal/ui"
	"github.com/aoci-spec/aoci-code/textassets"
)

func TestUIEvidenceSuggestionsUseGuideActions(t *testing.T) {
	pinDefaultLocale(t)
	for _, tc := range []struct {
		name  string
		mode  string
		mixed bool
	}{
		{name: "bootstrap_review", mode: config.AutomationModeReview},
		{name: "bootstrap_auto", mode: config.AutomationModeAuto},
		{name: "only_sources_owing_evidence", mode: config.AutomationModeAuto, mixed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := scopeActivationFixture(t)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.SetAutomationMode(tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}
			configureDatabaseCLISource(t, root)
			manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
			if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
				t.Fatal(err)
			}
			if err := dbevidence.AcceptSnapshot(root, snapshot, snapshot.SourceSnapshotSHA256); err != nil {
				t.Fatal(err)
			}
			if tc.mixed {
				cfg, err := config.LoadBase(root)
				if err != nil {
					t.Fatal(err)
				}
				cfg.DatabaseSources = append(cfg.DatabaseSources,
					dbevidence.SourceConfig{SourceID: "missing", Engine: dbevidence.EngineSQLite, Path: "missing.db", Enabled: true},
					dbevidence.SourceConfig{SourceID: "invalid", Engine: dbevidence.EngineSQLite, Path: "invalid.db", Enabled: true},
					dbevidence.SourceConfig{SourceID: "disabled", Engine: dbevidence.EngineSQLite, Path: "disabled.db"},
					dbevidence.SourceConfig{SourceID: "declared", Engine: dbevidence.EngineMongoDB, Database: "app", Namespaces: []string{"app"}, CredentialEnv: "AOCI_DB_DECLARED_URI", Enabled: true},
				)
				if err := config.Save(root, cfg); err != nil {
					t.Fatal(err)
				}
				testkit.WriteFile(t, dbevidence.RuntimeEvidenceRoot(root), "invalid/source.json", "{broken")
			}
			state := fetchUIEvidenceState(t, root)
			if state.Facts == nil || state.Facts.Result != "evidence_required" || state.Facts.GovernanceAligned {
				t.Fatalf("expected unaligned evidence_required, got error=%s facts=%v", state.Error, state.Facts)
			}
			var guide struct {
				NextAction   string            `json:"next_action"`
				Commands     map[string]string `json:"commands"`
				Instructions []string          `json:"instructions"`
			}
			if err := json.Unmarshal(state.Guide, &guide); err != nil {
				t.Fatal(err)
			}
			if tc.mixed {
				wantStates := map[string]string{
					"primary":  machinecontract.DatabaseCognitionCurrent,
					"missing":  machinecontract.DatabaseCognitionEvidenceUnavailable,
					"invalid":  machinecontract.DatabaseCognitionEvidenceInvalid,
					"disabled": machinecontract.DatabaseCognitionSourceDisabled,
					"declared": machinecontract.DatabaseCognitionEvidenceUnavailable,
				}
				if len(state.Facts.DatabaseCognition.Sources) != len(wantStates) {
					t.Fatalf("fixture is missing database sources: %+v", state.Facts.DatabaseCognition.Sources)
				}
				for _, source := range state.Facts.DatabaseCognition.Sources {
					if source.State != wantStates[source.SourceID] {
						t.Fatalf("unexpected fixture source state: %+v", source)
					}
				}
			} else if guide.Commands["database_snapshot"] != "" || guide.Commands["database_baseline_accept"] != "" {
				t.Error("the bootstrap Guide still offers commands to collect and accept Evidence")
			}
			for _, locale := range []string{"en-US", "zh-CN"} {
				var commands []string
				var prompts []string
				for _, suggestion := range state.Suggestions[locale] {
					if suggestion.Command != "" {
						commands = append(commands, suggestion.Command)
					}
					if suggestion.Prompt != "" {
						prompts = append(prompts, suggestion.Prompt)
					}
				}
				if !tc.mixed && tc.mode == config.AutomationModeAuto {
					if state.Facts.NextRequiredAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch ||
						guide.NextAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch ||
						guide.Commands["database_bootstrap"] != "" || len(commands) != 0 {
						t.Errorf("%s auto-mode bootstrap must point to Maintain with no CLI command: facts=%s guide=%+v commands=%v",
							locale, state.Facts.NextRequiredAction, guide, commands)
					}
					if !strings.Contains(strings.Join(guide.Instructions, "\n"), "aoci_maintain") {
						t.Errorf("%s auto-mode bootstrap Guide must instruct calling aoci_maintain: %v", locale, guide.Instructions)
					}
					wantPrompt := "build the AOCI index"
					if locale == "zh-CN" {
						wantPrompt = "建立 AOCI 索引"
					}
					if !strings.Contains(strings.Join(prompts, "\n"), wantPrompt) {
						t.Errorf("%s auto-mode bootstrap UI must suggest agent prompt: %v", locale, prompts)
					}
					continue
				}
				if !tc.mixed {
					if state.Facts.NextRequiredAction != machinecontract.DatabaseCognitionActionBootstrapVolume ||
						guide.NextAction != machinecontract.DatabaseCognitionActionBootstrapVolume ||
						len(commands) != 1 || !strings.Contains(commands[0], "database cognition bootstrap") ||
						commands[0] != guide.Commands["database_bootstrap"] || strings.HasPrefix(commands[0], "aoci ") {
						t.Errorf("%s review-mode bootstrap did not use its bound Guide command: %v", locale, commands)
					}
					continue
				}
				snapshotCommand := guide.Commands["database_snapshot"]
				want := []string{
					strings.ReplaceAll(snapshotCommand, "{source}", "declared"),
					strings.ReplaceAll(snapshotCommand, "{source}", "invalid"),
					strings.ReplaceAll(snapshotCommand, "{source}", "missing"),
				}
				if snapshotCommand == "" || !slices.Equal(commands, want) {
					t.Errorf("%s expected only bound commands for declared, invalid, and missing Evidence: got %v want %v", locale, commands, want)
				}
			}
		})
	}
}

func TestAcceptedEvidenceBeforeCodeRoutesStatusPageToAuthoring(t *testing.T) {
	pinDefaultLocale(t)
	root := scopeActivationFixture(t)
	configureDatabaseCLISource(t, root)
	manifest, snapshot, files := databaseCLIFixtureSnapshot(t)
	if err := dbevidence.WriteSnapshot(root, manifest, snapshot, files); err != nil {
		t.Fatal(err)
	}
	// The fixture has an Entry already, but its source has changed.
	testkit.WriteFile(t, root, "main.go", "package main\n\nfunc main() {}\n")
	out := mustCLI(t, root, "database", "baseline", "accept", "--source", "primary", "--snapshot-sha", snapshot.SourceSnapshotSHA256)
	if !strings.Contains(out, "no-argument aoci_maintain") || !strings.Contains(out, "Database Volume") || strings.Contains(out, "cognition bootstrap") {
		t.Fatalf("accept did not explain auto-mode Maintain deferral without manual cognition bootstrap: %s", out)
	}
	for locale, checks := range map[string]struct {
		want   []string
		forbid []string
	}{
		"en-US": {
			want:   []string{"no-argument aoci_maintain", "Database Volume", "first Database batch"},
			forbid: []string{"cognition bootstrap", "in auto mode", "non-auto"},
		},
		"zh-CN": {
			want:   []string{"无参 aoci_maintain", "Database 卷", "第一批数据库条目"},
			forbid: []string{"cognition bootstrap", "auto 模式", "非 auto", "作者批次"},
		},
	} {
		msg, err := textassets.Message(locale, "database.bootstrap.deferred_code")
		if err != nil {
			t.Fatalf("load %s database.bootstrap.deferred_code: %v", locale, err)
		}
		for _, bad := range checks.forbid {
			if strings.Contains(msg, bad) {
				t.Errorf("%s database.bootstrap.deferred_code must not contain %q: %q", locale, bad, msg)
			}
		}
		for _, want := range checks.want {
			if !strings.Contains(msg, want) {
				t.Errorf("%s database.bootstrap.deferred_code missing %q: %q", locale, want, msg)
			}
		}
	}
	state := fetchUIEvidenceState(t, root)
	if state.Facts == nil || state.Facts.NextRequiredAction != machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch {
		t.Fatalf("status page did not route to authoring: error=%s facts=%+v", state.Error, state.Facts)
	}
	for locale, prompt := range map[string]string{"en-US": "build the AOCI index", "zh-CN": "建立 AOCI 索引"} {
		var hasAuthoringPrompt bool
		for _, suggestion := range state.Suggestions[locale] {
			if strings.Contains(suggestion.Command, "database cognition bootstrap") {
				t.Errorf("%s prematurely offered Bootstrap: %+v", locale, suggestion)
			}
			hasAuthoringPrompt = hasAuthoringPrompt || strings.Contains(suggestion.Prompt, prompt)
		}
		if !hasAuthoringPrompt {
			t.Errorf("%s did not suggest Code authoring: %+v", locale, state.Suggestions[locale])
		}
	}
}

func TestUIEvidenceSnapshotCommandsKeepRepositoryPlaceholders(t *testing.T) {
	pinDefaultLocale(t)
	parent := t.TempDir()
	root := filepath.Join(parent, "repo {source}")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	mustCLI(t, root, "--json", "init")
	mustCLI(t, root, "--json", "scan")
	dbPath := filepath.Join(parent, "fixture.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("CREATE TABLE item (id INTEGER PRIMARY KEY)")
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"invalid", "missing"} {
		mustCLI(t, root, "database", "source", "add", "--source-id", source, "--engine", "sqlite", "--path", dbPath)
	}
	testkit.WriteFile(t, dbevidence.RuntimeEvidenceRoot(root), "invalid/source.json", "{broken")
	state := fetchUIEvidenceState(t, root)
	var commands []string
	for _, suggestion := range state.Suggestions["en-US"] {
		if suggestion.Command != "" {
			commands = append(commands, suggestion.Command)
		}
	}
	if len(commands) != 2 {
		t.Fatalf("expected two source commands: %v", commands)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := agentCommandPrefixFor(runtime.GOOS, executable, root)
	if err != nil {
		t.Fatal(err)
	}
	for index, source := range []string{"invalid", "missing"} {
		command := commands[index]
		want := prefix + " database snapshot --source " + source + " --json"
		if command != want {
			t.Errorf("snapshot command must preserve the repository argument: got %q want %q", command, want)
		}
		if runtime.GOOS == "windows" {
			continue
		}
		// Parse the rendered command with the target shell, then dispatch the
		// actual arguments through aoci. The binary in a Go test is cli.test.
		raw, err := exec.Command("sh", "-c", "set -- "+command+"\nprintf '%s\\000' \"$@\"").Output()
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		var out, errOut bytes.Buffer
		if code := executeCLI(args[1:], &out, &errOut); code != ExitOK {
			t.Errorf("run suggested snapshot for %s: exit=%d stdout=%s stderr=%s", source, code, &out, &errOut)
		}
	}
}

type uiEvidenceState struct {
	ui.Snapshot
	Guide json.RawMessage `json:"guide"`
}

func fetchUIEvidenceState(t *testing.T, root string) uiEvidenceState {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	writes := baseline.FingerprintCacheWritesEnabled()
	ready := make(chan string, 1)
	done := make(chan error, 1)
	options := ui.Options{Roots: []string{root}, RegistryDir: t.TempDir(), Locale: "en-US",
		Guide: func(root string, cfg *config.Config, set *cognition.Set) (any, error) {
			return buildVolumeAgentGuide(root, cfg, set, "ui")
		}}
	go func() { done <- ui.Serve(ctx, options, func(address string, _ int) { ready <- address }) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		baseline.SetFingerprintCacheWrites(writes)
	})
	var address string
	select {
	case address = <-ready:
	case <-ctx.Done():
		t.Fatal("UI never became ready")
	}
	page, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(page.Fragment, "access_token=")
	page.Fragment, page.Path = "", "/api/state"
	page.RawQuery = url.Values{"repo": {root}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, page.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var state uiEvidenceState
	if err := json.NewDecoder(response.Body).Decode(&state); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("UI state status=%d decode=%v", response.StatusCode, err)
	}
	return state
}

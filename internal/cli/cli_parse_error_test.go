package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/testkit"
)

func TestCLIUnknownSubcommandAndFlagErrorsAreLocalized(t *testing.T) {
	for _, tc := range []struct {
		locale            string
		wantSubcmdPrefix  string
		wantFlagPrefix    string
		wantHelpHintToken string
	}{
		{
			locale:            "en-US",
			wantSubcmdPrefix:  `Unknown subcommand "check" for "aoci database source"`,
			wantFlagPrefix:    `Unknown flag --bogus-flag`,
			wantHelpHintToken: `aoci database source --help`,
		},
		{
			locale:            "zh-CN",
			wantSubcmdPrefix:  `未知子命令 "check"（父命令 "aoci database source"）`,
			wantFlagPrefix:    `未知参数 --bogus-flag`,
			wantHelpHintToken: `aoci database source --help`,
		},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			root := t.TempDir()
			testkit.PinLocale(t, tc.locale)
			if _, _, stderr, code := runCLIPrinted(t, root, "init", "--here", "--locale", tc.locale); code != ExitOK {
				t.Fatalf("init failed: code=%d stderr=%s", code, stderr)
			}

			// Cobra and the group preflight both quote unknown command names.
			// Check the decoded message, independently of JSON escaping.
			const path = `C:\work\new folder\test`
			for _, args := range [][]string{{path}, {"database", "source", path}} {
				stdout, stderr, code := runCLI(t, root, append(args, "--json")...)
				var result struct {
					Message string `json:"message"`
				}
				if code != ExitDrift || stderr != "" || json.Unmarshal([]byte(stdout), &result) != nil {
					t.Fatalf("%q: exit %d, stdout=%s stderr=%s", args, code, stdout, stderr)
				}
				if !strings.Contains(result.Message, `"C:\\work\\new folder\\test"`) {
					t.Errorf("%q: expected path quoted once, got %s", args, result.Message)
				}
			}

			// 1. Unknown subcommand followed by leaf-style flags must report the
			// unknown subcommand cleanly instead of misleading unknown flag or
			// opaque localized fallback.
			stdout, stderr, code := runCLI(t, root, "database", "source", "check", "--source", "primary", "--json")
			if code != ExitDrift {
				t.Fatalf("expected exit %d, got %d (stdout=%s stderr=%s)", ExitDrift, code, stdout, stderr)
			}
			type errorEnvelope struct {
				OK        bool   `json:"ok"`
				ExitCode  int    `json:"exit_code"`
				ErrorCode string `json:"error_code"`
				Message   string `json:"message"`
			}
			var env errorEnvelope
			if err := json.Unmarshal([]byte(stdout), &env); err != nil {
				t.Fatalf("expected JSON error envelope, got err=%v stdout=%q stderr=%q", err, stdout, stderr)
			}
			if env.OK || env.ExitCode != ExitDrift || env.ErrorCode != "command_failed" {
				t.Fatalf("unexpected envelope: %#v", env)
			}
			if !strings.Contains(env.Message, tc.wantSubcmdPrefix) || !strings.Contains(env.Message, tc.wantHelpHintToken) {
				t.Fatalf("unexpected localized subcommand message: %q", env.Message)
			}

			// 2. Unknown subcommand without extra flags must fail non-zero with
			// JSON error instead of silently printing help and exiting 0.
			stdout, stderr, code = runCLI(t, root, "database", "source", "nonexistent", "--json")
			if code != ExitDrift {
				t.Fatalf("expected exit %d for unknown subcommand, got %d (stdout=%s stderr=%s)", ExitDrift, code, stdout, stderr)
			}
			if err := json.Unmarshal([]byte(stdout), &env); err != nil {
				t.Fatalf("expected JSON error envelope, got err=%v stdout=%q", err, stdout)
			}
			if !strings.Contains(env.Message, `"nonexistent"`) {
				t.Fatalf("expected nonexistent subcommand name in message: %q", env.Message)
			}

			// 3. Unknown flag must report the flag name in the active locale.
			stdout, stderr, code = runCLI(t, root, "verify", "--bogus-flag", "--json")
			if code != ExitDrift {
				t.Fatalf("expected exit %d for unknown flag, got %d (stdout=%s stderr=%s)", ExitDrift, code, stdout, stderr)
			}
			if err := json.Unmarshal([]byte(stdout), &env); err != nil {
				t.Fatalf("expected JSON error envelope, got err=%v stdout=%q", err, stdout)
			}
			if !strings.Contains(env.Message, tc.wantFlagPrefix) {
				t.Fatalf("expected localized unknown flag message containing %q, got %q", tc.wantFlagPrefix, env.Message)
			}

			// 4. Bare parent command with no positional args still prints help
			// and exits 0.
			stdout, stderr, code = runCLI(t, root, "database", "source")
			if code != ExitOK || !strings.Contains(stdout, "access") {
				t.Fatalf("bare group command should still print help and exit 0: code=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			wantHelp := stdout
			group := []string{"database", "source", "--json"}
			for _, args := range [][]string{
				{"check", "--help"},
				{"check", "--help=true"},
				{"--help=true", "check"},
				{"check", "-h=true"},
				{"--help=false", "check", "--help"},
			} {
				got, stderr, code := runCLI(t, root, append(group, args...)...)
				if code != ExitOK || got != wantHelp || stderr != "" {
					t.Errorf("%q: expected group help, got exit %d, stderr=%s", args, code, stderr)
				}
			}

			// A disabled help flag, a flag value, or an argument after -- must
			// not turn an unknown subcommand into a successful help request.
			for _, args := range [][]string{
				{"--help=false", "check"},
				{"check", "--help=false"},
				{"-h=false", "check"},
				{"check", "--help", "--help=false"},
				{"--repo", "--help", "check"},
				{"check", "--", "--help"},
				{"--", "check", "-h"},
			} {
				got, stderr, code := runCLI(t, root, append(group, args...)...)
				var env errorEnvelope
				if code != ExitDrift || stderr != "" || json.Unmarshal([]byte(got), &env) != nil ||
					env.OK || env.ExitCode != ExitDrift || env.ErrorCode != "command_failed" ||
					!strings.Contains(env.Message, tc.wantSubcmdPrefix) {
					t.Errorf("%q: expected localized error envelope, got exit %d, stdout=%s stderr=%s", args, code, got, stderr)
				}
			}
		})
	}
}

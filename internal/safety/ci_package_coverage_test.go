package safety

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fast-ci's catch-all step excludes the packages later steps run on their
// own. An excluded package no later step names is tested by no PR at all;
// internal/cognitiontxn and internal/managedstate sat in that gap (audit
// G7-01).
func TestFastCIRunsEveryPackageItsCatchAllExcludes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(ciWorkflowDir(t), "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	match := regexp.MustCompile(`grep -Ev '/internal/\(([^)]*)\)\$`).FindStringSubmatch(text)
	if match == nil {
		t.Fatal("ci.yml no longer has the catch-all exclusion this test reads; update the test")
	}
	for _, name := range strings.Split(match[1], "|") {
		named := regexp.MustCompile(`go test [^\n]*\./internal/` + regexp.QuoteMeta(name) + `(\s|$)`)
		if !named.MatchString(text) {
			t.Errorf("internal/%s is excluded from the catch-all and run by no other fast-ci step", name)
		}
	}
}

// TestFullConfidencePushPathsCoverEveryCoverageFloorPackage enforces T6-03:
// every Go package guarded by scripts/coverage-floors.txt (and the floor
// contract files themselves) must trigger full-confidence.yml on push to main.
func TestFullConfidencePushPathsCoverEveryCoverageFloorPackage(t *testing.T) {
	repoRoot := filepath.Dir(filepath.Dir(ciWorkflowDir(t)))
	workflowRaw, err := os.ReadFile(filepath.Join(ciWorkflowDir(t), "full-confidence.yml"))
	if err != nil {
		t.Fatal(err)
	}
	floorsRaw, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "coverage-floors.txt"))
	if err != nil {
		t.Fatal(err)
	}
	pushPaths := extractWorkflowPushPaths(string(workflowRaw))
	if len(pushPaths) == 0 {
		t.Fatal("full-confidence.yml has no on.push.paths entries")
	}
	const modulePrefix = "github.com/aoci-spec/aoci-code/"
	requiredPaths := []string{
		"scripts/coverage-floors.txt",
		"scripts/check-coverage-floors.sh",
	}
	for _, line := range strings.Split(string(floorsRaw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 2 {
			continue
		}
		relPkg := strings.TrimPrefix(fields[0], modulePrefix)
		requiredPaths = append(requiredPaths, relPkg+"/example.go")
	}
	for _, samplePath := range requiredPaths {
		if !matchesAnyWorkflowPathPattern(pushPaths, samplePath) {
			t.Errorf("full-confidence.yml on.push.paths does not match %q", samplePath)
		}
	}
}

func extractWorkflowPushPaths(yamlText string) []string {
	var patterns []string
	inPush := false
	inPaths := false
	for _, raw := range strings.Split(yamlText, "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(raw, "  push:") {
			inPush = true
			inPaths = false
			continue
		}
		if inPush && !strings.HasPrefix(raw, "    ") {
			break
		}
		if inPush && strings.HasPrefix(raw, "    paths:") {
			inPaths = true
			continue
		}
		if inPaths {
			if !strings.HasPrefix(raw, "      - ") {
				break
			}
			pat := strings.TrimSpace(strings.TrimPrefix(raw, "      - "))
			pat = strings.Trim(pat, `"'`)
			if pat != "" {
				patterns = append(patterns, pat)
			}
		}
	}
	return patterns
}

func matchesAnyWorkflowPathPattern(patterns []string, relPath string) bool {
	for _, pat := range patterns {
		if pat == relPath {
			return true
		}
		if strings.HasSuffix(pat, "/**") {
			prefix := strings.TrimSuffix(pat, "/**")
			if relPath == prefix || strings.HasPrefix(relPath, prefix+"/") {
				return true
			}
		}
		if matched, err := filepath.Match(pat, relPath); err == nil && matched {
			return true
		}
	}
	return false
}

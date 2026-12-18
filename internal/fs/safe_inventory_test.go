package fs

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func gitCommand(t *testing.T, root string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, arguments...)...)
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=AOCI Test", "GIT_AUTHOR_EMAIL=aoci@example.invalid",
		"GIT_COMMITTER_NAME=AOCI Test", "GIT_COMMITTER_EMAIL=aoci@example.invalid", "GIT_OPTIONAL_LOCKS=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %s failed: %v: %s", strings.Join(arguments, " "), err, output)
	}
}

func exclusionCategory(report *SafeInventory, path string) string {
	for _, exclusion := range report.Exclusions {
		if exclusion.PathSummary == path {
			return exclusion.Category
		}
	}
	return ""
}

func TestSafeInventoryGitAwareBoundaries(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, ".gitignore", ".env\n.runtime/\nnode_modules/\n")
	mustWrite(t, root, "src/tracked.go", "package source\n")
	mustWrite(t, root, "tracked.pem", "must never be inventoried as content\n")
	mustWrite(t, root, "package-lock.json", "{}\n")
	gitCommand(t, root, "add", ".gitignore", "src/tracked.go", "tracked.pem", "package-lock.json")
	mustWrite(t, root, "src/new.go", "package source\r\n")
	mustWrite(t, root, ".env", "SECRET=redacted\n")
	mustWrite(t, root, ".runtime/mysql/data/file.ibd", "runtime\n")
	mustWrite(t, root, "node_modules/app.js", "generated\n")

	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	managed := map[string]bool{}
	for _, path := range report.ManagedCandidates {
		managed[path] = true
	}
	for _, path := range []string{".gitignore", "src/tracked.go", "src/new.go", "package-lock.json"} {
		if !managed[path] {
			t.Fatalf("expected managed path %s: %#v", path, report)
		}
	}
	for _, path := range []string{"tracked.pem", ".env", ".runtime/mysql/data/file.ibd", "node_modules/app.js"} {
		if managed[path] {
			t.Fatalf("unsafe path became managed: %s", path)
		}
	}
	if exclusionCategory(report, "tracked.pem") != SafetySensitive || report.Summary.RequiredHumanReview != 1 ||
		report.Summary.ReviewVisibleCount != 1 || report.Summary.AutoBlockerCount != 0 {
		t.Fatalf("tracked sensitive file did not fail closed visibly: %#v", report)
	}
	if report.Summary.Ignored != 3 || report.Summary.BuiltinSensitiveExcluded < 2 || report.Summary.RuntimeExcluded < 1 || report.Summary.GeneratedExcluded < 1 {
		t.Fatalf("ignored safety summary incomplete: %#v", report.Summary)
	}
	if report.Summary.NonignoredUntracked != 1 {
		t.Fatalf("new source must remain eligible: %#v", report.Summary)
	}
	optedIn, err := BuildSafeInventory(root, WalkOptions{HighRiskOptIn: []string{".env"}})
	if err != nil {
		t.Fatal(err)
	}
	if !containsPath(optedIn.ManagedCandidates, ".env") || optedIn.Summary.RequiredHumanReview != 2 ||
		optedIn.Summary.ReviewVisibleCount != 2 || optedIn.Summary.AutoBlockerCount != 1 {
		t.Fatalf("exact ignored sensitive opt-in was not visible and review-bound: %#v", optedIn)
	}
	if _, err := BuildSafeInventory(root, WalkOptions{HighRiskOptIn: []string{".runtime/mysql/data/file.ibd"}}); err == nil || err.Error() != "safe_inventory_high_risk_opt_in_forbidden" {
		t.Fatalf("runtime boundary was opt-in eligible: %v", err)
	}
}

func TestSameGitRootPathNormalizesWindowsGitOutput(t *testing.T) {
	if !sameGitRootPath(`D:/work/aoci`, `d:\work\aoci`, "windows") {
		t.Fatal("Windows Git and native path spellings must identify the same root")
	}
	if sameGitRootPath(`D:/work/foreign`, `D:\work\aoci`, "windows") {
		t.Fatal("a foreign Git root must not pass boundary validation")
	}
	root := t.TempDir()
	alias := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-alias")
	if err := os.Symlink(root, alias); err == nil {
		if !sameGitRootPath(alias, root, "windows") {
			t.Fatal("two Windows path aliases for one directory must pass file-identity validation")
		}
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
}

func createTestJunction(link, target string) error {
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		return fmt.Errorf("create test junction: %w: %s", err, output)
	}
	return nil
}

func TestSameGitRootPathResolvesDirectoryAliases(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-alias")
	var err error
	if runtime.GOOS == "windows" {
		// A directory junction exercises file identity without symlink privileges.
		err = createTestJunction(alias, root)
	} else {
		err = os.Symlink(root, alias)
	}
	if err != nil {
		t.Fatal(err)
	}
	// git prints the resolved toplevel, so a --repo spelled through the alias
	// must still be recognized as this repository rather than foreign.
	if !sameGitRootPath(root, alias, runtime.GOOS) {
		t.Fatal("a --repo directory alias must identify the same Git root")
	}
	foreign := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-foreign")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	if sameGitRootPath(foreign, root, runtime.GOOS) {
		t.Fatal("a different directory must not pass boundary validation")
	}
}

func TestSafeInventoryRejectsUnverifiableGitBoundary(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, ".git/HEAD", "not a repository\n")
	mustWrite(t, root, "src/main.go", "package main\n")

	_, err := BuildSafeInventory(root, WalkOptions{})
	if err == nil || err.Error() != "safe_inventory_git_query_failed" {
		t.Fatalf("an unverifiable Git boundary must fail closed: %v", err)
	}
}

func containsPath(paths []string, wanted string) bool {
	for _, path := range paths {
		if path == wanted {
			return true
		}
	}
	return false
}

func TestSafeInventoryNonGitAndHighRiskOptIn(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "src/main.go", "package main\n")
	mustWrite(t, root, ".env", "SECRET=redacted\n")
	mustWrite(t, root, ".env.example", "SECRET=\n")
	mustWrite(t, root, ".runtime/cache/state.db", "runtime\n")
	mustWrite(t, root, "node_modules/pkg/index.js", "generated\n")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(root, "src", "main.go"), filepath.Join(root, "source-link")); err != nil {
			t.Fatal(err)
		}
	}

	report, err := BuildSafeInventory(root, WalkOptions{HighRiskOptIn: []string{".env"}})
	if err != nil {
		t.Fatal(err)
	}
	managed := strings.Join(report.ManagedCandidates, "\n")
	for _, path := range []string{"src/main.go", ".env", ".env.example"} {
		if !strings.Contains(managed, path) {
			t.Fatalf("expected managed path %s: %#v", path, report)
		}
	}
	if report.Summary.RequiredHumanReview != 1 || report.Summary.ReviewVisibleCount != 1 || report.Summary.AutoBlockerCount != 1 ||
		report.Summary.RuntimeExcluded != 1 || report.Summary.GeneratedExcluded != 1 {
		t.Fatalf("non-Git safety summary unexpected: %#v", report.Summary)
	}
	if runtime.GOOS != "windows" && exclusionCategory(report, "source-link") != SafetyUnsafe {
		t.Fatalf("symlink must not be followed: %#v", report.Exclusions)
	}
	if _, err := BuildSafeInventory(root, WalkOptions{HighRiskOptIn: []string{"*.pem"}}); err == nil || err.Error() != "safe_inventory_high_risk_opt_in_invalid" {
		t.Fatalf("glob opt-in must fail closed: %v", err)
	}
}

func TestSafeInventoryNonGitRootIncludesNestedRepositories(t *testing.T) {
	root := t.TempDir()
	for _, service := range []string{"svc-a", "svc-b"} {
		serviceRoot := filepath.Join(root, service)
		if err := os.MkdirAll(serviceRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		gitCommand(t, serviceRoot, "init", "-q")
		mustWrite(t, root, service+"/main.go", "package main\n")
	}

	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.GitRepository {
		t.Fatal("a non-Git container must keep the traversal inventory path")
	}
	for _, path := range []string{"svc-a/main.go", "svc-b/main.go"} {
		if !containsPath(report.ManagedCandidates, path) {
			t.Fatalf("nested repository source %s was not inventoried: %#v", path, report.ManagedCandidates)
		}
	}
	for _, path := range []string{"svc-a/.git", "svc-b/.git"} {
		if exclusionCategory(report, path) != SafetyGenerated {
			t.Fatalf("nested repository metadata %s did not keep its VCS exclusion: %#v", path, report.Exclusions)
		}
	}
	for _, path := range report.ManagedCandidates {
		if strings.Contains(path, "/.git/") || strings.HasSuffix(path, "/.git") {
			t.Fatalf("nested repository metadata became managed: %s", path)
		}
	}
}

// Locks (#54): under a non-Git container root each child Git repository is
// listed through its own Git, so its .gitignore holds, its tracked paths are
// known, a gitlink inside it stays a boundary, and the files outside any child
// keep the name-only traversal; the child's .git keeps its VCS exclusion line
// and the container itself still reads as a non-Git root.
func TestSafeInventoryNonGitRootHonoursChildGitignore(t *testing.T) {
	root := t.TempDir()
	serviceRoot := filepath.Join(root, "svc-a")
	if err := os.MkdirAll(serviceRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, serviceRoot, "init", "-q")
	// The probe name is one no built-in rule touches: a name such as build/
	// is pruned by the safety boundary and would look like an honored ignore.
	mustWrite(t, root, "svc-a/.gitignore", "local-notes.txt\n")
	mustWrite(t, root, "svc-a/local-notes.txt", "ignored by the child repository\n")
	mustWrite(t, root, "svc-a/main.go", "package main\n")
	mustWrite(t, root, "svc-a/untracked.go", "package main\n")
	gitCommand(t, serviceRoot, "add", "main.go", ".gitignore")
	gitCommand(t, serviceRoot, "-c", "user.email=t@test.invalid", "-c", "user.name=t", "commit", "-q", "-m", "init")
	mustWrite(t, root, "tools/shared.sh", "#!/bin/sh\n")
	mustWrite(t, root, "README.md", "container\n")

	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.GitRepository || report.Summary.ChildRepositories != 1 || strings.Join(report.ChildRepositoryRoots, ",") != "svc-a" {
		t.Fatalf("the container stays non-Git and names its child repository: %+v %v", report.Summary, report.ChildRepositoryRoots)
	}
	for _, path := range []string{"svc-a/main.go", "svc-a/untracked.go", "svc-a/.gitignore", "tools/shared.sh", "README.md"} {
		if !containsPath(report.ManagedCandidates, path) {
			t.Fatalf("%s is missing from the container inventory: %#v", path, report.ManagedCandidates)
		}
	}
	if containsPath(report.ManagedCandidates, "svc-a/local-notes.txt") || exclusionCategory(report, "svc-a/local-notes.txt") != SafetyIgnored {
		t.Fatalf("the child .gitignore was not honoured: %#v", report.Exclusions)
	}
	if !containsPath(report.TrackedPaths, "svc-a/main.go") || containsPath(report.TrackedPaths, "svc-a/untracked.go") || report.Summary.GitTracked != 2 {
		t.Fatalf("the child's tracked set was not read: tracked=%v summary=%+v", report.TrackedPaths, report.Summary)
	}
	if exclusionCategory(report, "svc-a/.git") != SafetyGenerated {
		t.Fatalf("the child .git lost its VCS exclusion line: %#v", report.Exclusions)
	}

	// A project exclusion still applies on top of the child's listing.
	report, err = BuildSafeInventory(root, WalkOptions{ExcludeFiles: []string{"untracked.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if containsPath(report.ManagedCandidates, "svc-a/untracked.go") || exclusionCategory(report, "svc-a/untracked.go") != SafetyConfigured {
		t.Fatalf("exclude_files did not keep the path out: %#v", report.Exclusions)
	}
	if !containsPath(report.ManagedCandidates, "svc-a/main.go") {
		t.Fatalf("exclude_files removed an unrelated source: %#v", report.ManagedCandidates)
	}
}

// Locks: the container walk keeps the name-only boundary for what lies outside
// a child: a symlinked directory and a directory a built-in rule names are
// pruned without being entered, and a child whose .git is unusable fails the
// inventory closed instead of degrading to a walk of its tree.
func TestSafeInventoryContainerWalkBoundariesAndBrokenChild(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "tools/shared.sh", "#!/bin/sh\n")
	mustWrite(t, root, "elsewhere/target.go", "package elsewhere\n")
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(root, "linked-dir")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	mustWrite(t, root, ".git/HEAD", "ref: refs/heads/main\n")
	if err := os.Remove(filepath.Join(root, ".git", "HEAD")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if exclusionCategory(report, "linked-dir") != SafetyUnsafe || containsPath(report.ManagedCandidates, "linked-dir/target.go") {
		t.Fatalf("a symlinked directory must be pruned, not entered: %#v", report.Exclusions)
	}
	if !containsPath(report.ManagedCandidates, "elsewhere/target.go") || !containsPath(report.ManagedCandidates, "tools/shared.sh") {
		t.Fatalf("plain container files are candidates: %#v", report.ManagedCandidates)
	}

	broken := filepath.Join(root, "svc-broken")
	mustWrite(t, root, "svc-broken/.git", "gitdir: /nonexistent/aoci-container-probe\n")
	mustWrite(t, root, "svc-broken/main.go", "package main\n")
	if _, err := BuildSafeInventory(root, WalkOptions{}); err == nil {
		t.Fatal("a child whose .git cannot be read must fail the inventory closed")
	} else if !strings.Contains(err.Error(), "safe_inventory_git") {
		t.Fatalf("unexpected failure: %v", err)
	}
	if err := os.RemoveAll(broken); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildSafeInventory(root, WalkOptions{}); err != nil {
		t.Fatalf("removing the broken child restores the inventory: %v", err)
	}
}

// Locks: a child repository that is a Git worktree or carries a submodule is
// read by its own Git, so the submodule's gitlink names a boundary and the
// worktree's .git file is a repository, not a candidate.
func TestSafeInventoryContainerChildSubmoduleStaysABoundary(t *testing.T) {
	root := t.TempDir()
	library := filepath.Join(root, "lib")
	if err := os.MkdirAll(library, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, library, "init", "-q")
	mustWrite(t, root, "lib/lib.go", "package lib\n")
	gitCommand(t, library, "add", "lib.go")
	gitCommand(t, library, "-c", "user.email=t@test.invalid", "-c", "user.name=t", "commit", "-q", "-m", "lib")
	service := filepath.Join(root, "svc")
	if err := os.MkdirAll(service, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, service, "init", "-q")
	mustWrite(t, root, "svc/main.go", "package main\n")
	gitCommand(t, service, "add", "main.go")
	gitCommand(t, service, "-c", "protocol.file.allow=always", "-c", "user.email=t@test.invalid", "-c", "user.name=t", "submodule", "add", "-q", library, "vendor-lib")
	gitCommand(t, service, "-c", "user.email=t@test.invalid", "-c", "user.name=t", "commit", "-q", "-m", "svc")

	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.ChildRepositories != 2 || strings.Join(report.ChildRepositoryRoots, ",") != "lib,svc" {
		t.Fatalf("both child repositories are read through Git: %v", report.ChildRepositoryRoots)
	}
	if exclusionCategory(report, "svc/vendor-lib") != SafetyUnsafe {
		t.Fatalf("the submodule gitlink is a boundary: %#v", report.Exclusions)
	}
	for _, path := range report.ManagedCandidates {
		if strings.HasPrefix(path, "svc/vendor-lib/") {
			t.Fatalf("a submodule's files entered through the container walk: %s", path)
		}
	}
	if !containsPath(report.ManagedCandidates, "lib/lib.go") || !containsPath(report.ManagedCandidates, "svc/main.go") {
		t.Fatalf("child sources are missing: %#v", report.ManagedCandidates)
	}
}

func TestSafeInventoryExcludeOnlyArtifactsRemainAutoEligible(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{
		"logs/service.log", "build/app.js", "dist/app.js", "coverage/index.html",
		"uploads/blob.bin", "node_modules/pkg/index.js", "vendor/pkg/file.go", "backup/state.json",
		"artifacts/release.bin", "third-party-dist/library.min.js", "storage/.gitkeep",
	} {
		body := "excluded artifact\n"
		if strings.HasSuffix(path, ".gitkeep") {
			body = ""
		}
		mustWrite(t, root, path, body)
	}
	mustWrite(t, root, "src/main.go", "package main\n")
	// build, dist, coverage, uploads, vendor, backup and artifacts are
	// exclude_dirs entries, not built-in rules, so the options carry them as
	// init writes them into the team configuration.
	report, err := BuildSafeInventory(root, WalkOptions{ExcludeDirs: []string{"build", "dist", "coverage", "uploads", "vendor", "backup", "artifacts"}})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.AutoBlockerCount != 0 || report.Summary.FinalManagedCandidates != 1 ||
		!containsPath(report.ManagedCandidates, "src/main.go") {
		t.Fatalf("exclude-only artifacts blocked Fresh Auto: %#v", report)
	}
}

func TestSafeInventoryTrackedGitkeepIsReviewVisibleButNotAutoBlocking(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, "src/main.go", "package main\n")
	mustWrite(t, root, "storage/.gitkeep", "")
	gitCommand(t, root, "add", "src/main.go", "storage/.gitkeep")

	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if containsPath(report.ManagedCandidates, "storage/.gitkeep") ||
		exclusionCategory(report, "storage/.gitkeep") != SafetyGenerated ||
		report.Summary.ReviewVisibleCount != 1 || report.Summary.RequiredHumanReview != 1 ||
		report.Summary.AutoBlockerCount != 0 {
		t.Fatalf("tracked repository placeholder did not remain audit-only: %#v", report)
	}
}

func TestSafeInventoryCaseFoldConflictAndStableRuntimeIdentity(t *testing.T) {
	caseRoot := t.TempDir()
	mustWrite(t, caseRoot, "Code/A.go", "package code\n")
	mustWrite(t, caseRoot, "code/a.go", "package code\n")
	upperInfo, upperErr := os.Lstat(filepath.Join(caseRoot, "Code", "A.go"))
	lowerInfo, lowerErr := os.Lstat(filepath.Join(caseRoot, "code", "a.go"))
	caseSensitiveFixture := upperErr == nil && lowerErr == nil && !os.SameFile(upperInfo, lowerInfo)
	if !caseSensitiveFixture {
		seen := map[string]string{}
		if err := recordCasefoldPath(seen, "Code/A.go"); err != nil {
			t.Fatal(err)
		}
		if err := recordCasefoldPath(seen, "code/a.go"); err == nil || err.Error() != "safe_inventory_casefold_conflict" {
			t.Fatalf("case-fold collision must fail closed: %v", err)
		}
	} else {
		if _, err := BuildSafeInventory(caseRoot, WalkOptions{}); err == nil || err.Error() != "safe_inventory_casefold_conflict" {
			t.Fatalf("case-fold collision must fail closed: %v", err)
		}
	}

	root := t.TempDir()
	mustWrite(t, root, "src/main.go", "package main\n")
	first, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, root, ".aoci/ledger.jsonl", "audit\n")
	second, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Summary.InclusionExclusionIdentity != second.Summary.InclusionExclusionIdentity {
		t.Fatal("runtime audit creation changed managed content identity")
	}
}

func TestSafeInventoryRuntimeAndSecretMatrix(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{
		"service.log", "service.pid", "service.sock", "dump.rdb", "appendonly.aof",
		"mysql-data/table.ibd", "pgdata/PG_VERSION", ".pm2/dump.pm2", ".cache/result.bin",
		"credentials.json", "server.key", ".env.production", ".aoci/evidence/cache.json",
	} {
		mustWrite(t, root, path, "excluded body must not be inventoried\n")
	}
	mustWrite(t, root, "package-lock.json", "{}\n")
	mustWrite(t, root, ".env.template", "TOKEN=\n")
	mustWrite(t, root, ".env.production.example", "TOKEN=\n")
	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	managed := strings.Join(report.ManagedCandidates, "\n")
	if !strings.Contains(managed, "package-lock.json") || !strings.Contains(managed, ".env.template") || !strings.Contains(managed, ".env.production.example") {
		t.Fatalf("policy-controlled lockfile or safe template was hard excluded: %#v", report)
	}
	for _, forbidden := range []string{"service.log", "service.pid", "service.sock", "dump.rdb", "appendonly.aof", "mysql-data/table.ibd", "pgdata/PG_VERSION", "credentials.json", "server.key", ".env.production", ".aoci/evidence/cache.json"} {
		if containsPath(report.ManagedCandidates, forbidden) {
			t.Fatalf("runtime/secret candidate leaked into managed set: %s", forbidden)
		}
	}
	if report.Summary.BuiltinSensitiveExcluded < 3 || report.Summary.RuntimeExcluded < 7 || report.Summary.GeneratedExcluded < 1 {
		t.Fatalf("safety categories not fully counted: %#v", report.Summary)
	}
}

// #97: git used to enumerate every file under an ignored directory on every
// scan, and a pnpm workspace whose node_modules links form a cycle never
// finished on Windows. A git-ignored directory whose every file is a hard
// exclusion anyway (built-in name such as node_modules, or an exclude_dirs
// component) is now one exclusion line; growing it changes nothing else.
func TestSafeInventoryCollapsesHardExcludedIgnoredDirectories(t *testing.T) {
	for _, includeIgnored := range []bool{false, true} {
		root := t.TempDir()
		gitCommand(t, root, "init", "-q")
		mustWrite(t, root, ".gitignore", "node_modules/\n.venv/\n*.local.txt\n")
		mustWrite(t, root, "src/main.go", "package main\n")
		gitCommand(t, root, "add", ".gitignore", "src/main.go")
		mustWrite(t, root, "node_modules/a/b/x.js", "x\n")
		mustWrite(t, root, ".venv/lib/site.py", "x = 1\n")
		mustWrite(t, root, "notes.local.txt", "local notes\n")
		options := WalkOptions{IncludeIgnoredCandidates: includeIgnored, ExcludeDirs: []string{".venv"}}
		before, err := BuildSafeInventory(root, options)
		if err != nil {
			t.Fatal(err)
		}
		if exclusionCategory(before, "node_modules/") != SafetyGenerated || exclusionCategory(before, ".venv/") != SafetyConfigured {
			t.Fatalf("includeIgnored=%v: hard-excluded ignored directories must be one line each with their category: %#v", includeIgnored, before.Exclusions)
		}
		for _, path := range []string{"node_modules/a/b/x.js", ".venv/lib/site.py"} {
			if containsPath(before.ManagedCandidates, path) || containsPath(before.IgnoredPaths, path) || hasExclusion(before, path) {
				t.Fatalf("includeIgnored=%v: %s sits under a collapsed directory and must not be enumerated: %#v", includeIgnored, path, before)
			}
		}
		if includeIgnored != containsPath(before.ManagedCandidates, "notes.local.txt") {
			t.Fatalf("includeIgnored=%v: a loose ignored file keeps its rc17 treatment: %#v", includeIgnored, before)
		}
		for i := 0; i < 300; i++ {
			mustWrite(t, root, fmt.Sprintf("node_modules/pkg%03d/index.js", i), "module.exports = 1\n")
		}
		after, err := BuildSafeInventory(root, options)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(after.ManagedCandidates, before.ManagedCandidates) || !reflect.DeepEqual(after.Exclusions, before.Exclusions) ||
			after.Summary.InclusionExclusionIdentity != before.Summary.InclusionExclusionIdentity || after.Summary.Ignored != before.Summary.Ignored {
			t.Fatalf("includeIgnored=%v: growing a collapsed directory changed the inventory: before=%#v after=%#v", includeIgnored, before.Summary, after.Summary)
		}
	}
}

// The collapse may only hide paths that were hard exclusions in rc17. Over a
// tree with every ignored shape, the collapsed inventory and the full rc17
// listing must agree on every candidate, tracked path, ignored candidate and
// selection identity; the exclusion lists may differ only by collapsed lines
// standing in for the per-file lines beneath them.
func TestSafeInventoryCollapseKeepsTheRc17CandidateSet(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, ".gitignore", "node_modules/\ngen/\nout/\nsecrets/\n*.log\n.env\npublic/\n")
	mustWrite(t, root, "src/main.go", "package main\n")
	mustWrite(t, root, "mixed/keep.txt", "tracked\n")
	gitCommand(t, root, "add", ".gitignore", "src/main.go", "mixed/keep.txt")
	for _, rel := range []string{
		"node_modules/a/b/x.js", "node_modules/c.js", "app/node_modules/d.js", "gen/api.go", "gen/sub/model.go",
		"out/x.go", "secrets/prod.pem", "app/.env", "app/src/x.log", "src/newpkg/y.log", "mixed/b.log",
		"public/app.js.map", "public/fonts/a.woff", "dist/bundle.js",
	} {
		mustWrite(t, root, rel, "content\n")
	}
	for _, options := range []WalkOptions{
		{},
		{IncludeIgnoredCandidates: true},
		{IncludeIgnoredCandidates: true, HighRiskOptIn: []string{"secrets/prod.pem", "app/.env"}},
	} {
		collapseIgnoredDirectories = false
		full, err := BuildSafeInventory(root, options)
		collapseIgnoredDirectories = true
		if err != nil {
			t.Fatal(err)
		}
		collapsed, err := BuildSafeInventory(root, options)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(collapsed.ManagedCandidates, full.ManagedCandidates) ||
			!reflect.DeepEqual(collapsed.TrackedPaths, full.TrackedPaths) ||
			!reflect.DeepEqual(collapsed.IgnoredPaths, full.IgnoredPaths) ||
			collapsed.Summary.InclusionExclusionIdentity != full.Summary.InclusionExclusionIdentity ||
			collapsed.Summary.RulesIdentity != full.Summary.RulesIdentity ||
			collapsed.Summary.AutoBlockerCount != full.Summary.AutoBlockerCount {
			t.Fatalf("options=%#v: collapsing changed the candidate set:\nfull=%#v\ncollapsed=%#v", options, full, collapsed)
		}
		collapsedDirs := []string{}
		for _, exclusion := range collapsed.Exclusions {
			if strings.HasSuffix(exclusion.PathSummary, "/") {
				collapsedDirs = append(collapsedDirs, exclusion.PathSummary)
			}
		}
		if !reflect.DeepEqual(collapsedDirs, []string{"app/node_modules/", "node_modules/"}) {
			t.Fatalf("only the built-in ignored directories may collapse: %v", collapsedDirs)
		}
		for _, exclusion := range full.Exclusions {
			under := false
			for _, dir := range collapsedDirs {
				under = under || strings.HasPrefix(exclusion.PathSummary, dir)
			}
			if !under && !hasExclusion(collapsed, exclusion.PathSummary) {
				t.Fatalf("an exclusion outside the collapsed directories disappeared: %#v", exclusion)
			}
			if under && exclusion.Category != SafetyGenerated {
				t.Fatalf("a path under a collapsed directory was not a hard exclusion in the full listing: %#v", exclusion)
			}
		}
		if options.HighRiskOptIn != nil && (!containsPath(collapsed.ManagedCandidates, "secrets/prod.pem") || !containsPath(collapsed.ManagedCandidates, "app/.env")) {
			t.Fatalf("an opt-in inside an ignored, non-built-in directory must still work: %#v", collapsed.ManagedCandidates)
		}
	}
}

// Ignored files inside untracked, non-ignored directories are listed one by
// one, as before; `--directory --no-empty-directory` had hidden them.
func TestSafeInventoryListsIgnoredFilesInsideUntrackedDirectories(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, ".gitignore", "*.log\n")
	gitCommand(t, root, "add", ".gitignore")
	mustWrite(t, root, "app/src/x.log", "log\n")
	mustWrite(t, root, "src/newpkg/y.log", "log\n")
	report, err := BuildSafeInventory(root, WalkOptions{IncludeIgnoredCandidates: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"app/src/x.log", "src/newpkg/y.log"} {
		if !hasExclusion(report, path) {
			t.Fatalf("ignored file %s inside an untracked directory must stay listed: %#v", path, report.Exclusions)
		}
	}
}

// A directory that matches an ignore pattern but still holds tracked files is
// not a hard exclusion unless its name is built in: its loose ignored files
// are listed as before.
func TestSafeInventoryKeepsIgnoredFilesBesideTrackedOnes(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, ".gitignore", "output/\n")
	mustWrite(t, root, "output/keep.txt", "tracked on purpose\n")
	gitCommand(t, root, "add", "-f", ".gitignore", "output/keep.txt")
	mustWrite(t, root, "output/out.js", "generated\n")

	report, err := BuildSafeInventory(root, WalkOptions{IncludeIgnoredCandidates: true})
	if err != nil {
		t.Fatal(err)
	}
	if hasExclusion(report, "output/") || !containsPath(report.ManagedCandidates, "output/keep.txt") {
		t.Fatalf("a non-built-in directory must not be collapsed: %#v", report)
	}
	if !containsPath(report.IgnoredPaths, "output/out.js") {
		t.Fatalf("the loose ignored file beside a tracked one must still be listed: %#v", report)
	}
}

// When the collapsed listing fails the inventory falls back to the rc17
// listing instead of failing.
func TestGitIgnoredPathsFallsBackWhenStatusMatchingIsUnavailable(t *testing.T) {
	calls := [][]string{}
	run := func(args ...string) ([]byte, error) {
		calls = append(calls, args)
		if args[len(args)-1] == "--directory" {
			return nil, &GitQueryError{Code: "safe_inventory_git_query_failed", Stderr: "error: unknown option `directory'"}
		}
		return []byte("gen/api.go\x00node_modules/x.js\x00"), nil
	}
	files, collapsed, untracked, listed, err := gitIgnoredPaths(run, func(string) bool { return true })
	if err != nil || len(collapsed) != 0 || !reflect.DeepEqual(files, []string{"gen/api.go", "node_modules/x.js"}) {
		t.Fatalf("fallback must return the full listing: files=%v collapsed=%v err=%v calls=%v", files, collapsed, err, calls)
	}
	if listed || untracked != nil {
		t.Fatalf("fallback lists nothing untracked, the caller runs ls-files for them: listed=%v untracked=%v", listed, untracked)
	}
	if len(calls) != 2 || calls[1][0] != "ls-files" {
		t.Fatalf("fallback must run the rc17 ls-files listing: %v", calls)
	}
}

// The untracked paths now come from the status listing the inventory already
// runs. A verdict decides a path's role, so the set must equal what
// `ls-files --others --exclude-standard` listed until 0.2.0-rc1: nested
// untracked directories, ignored files beside untracked ones, names with
// spaces, CJK and glob characters, and a modified tracked file that is a
// status record but never untracked.
func TestSafeInventoryUntrackedPathsMatchTheLsFilesListing(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, ".gitignore", "*.log\nbuild/\nnode_modules/\n")
	mustWrite(t, root, "src/main.go", "package main\n")
	gitCommand(t, root, "add", ".gitignore", "src/main.go")
	gitCommand(t, root, "commit", "-qm", "base")
	mustWrite(t, root, "src/new.go", "package main\n")
	mustWrite(t, root, "pkg/deep/er/file.txt", "x\n")
	mustWrite(t, root, "pkg/deep/er/trace.log", "ignored\n")
	mustWrite(t, root, "docs/with space.md", "x\n")
	mustWrite(t, root, "docs/中文 名.md", "x\n")
	mustWrite(t, root, "build/out.js", "generated\n")
	mustWrite(t, root, "node_modules/x/index.js", "dep\n")
	mustWrite(t, root, "src/main.go", "package main // modified\n")
	if runtime.GOOS != "windows" {
		mustWrite(t, root, "a*b/q?.txt", "x\n")
	}
	collapsible := func(dir string) bool {
		_, _, hard := HardExcludedDirectory(dir, WalkOptions{})
		return hard
	}
	_, untracked, _, _, _, _, err := gitInventory(root, collapsible)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("git", "-C", root, "-c", "core.quotepath=false", "ls-files", "-z", "--others", "--exclude-standard")
	data, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := splitNULPaths(data)
	if !reflect.DeepEqual(untracked, want) {
		t.Fatalf("untracked paths from status differ from ls-files:\n got %v\nwant %v", untracked, want)
	}
	if !containsPath(untracked, "docs/中文 名.md") || !containsPath(untracked, "pkg/deep/er/file.txt") ||
		containsPath(untracked, "pkg/deep/er/trace.log") || containsPath(untracked, "src/main.go") || containsPath(untracked, "build/out.js") {
		t.Fatalf("unexpected untracked set: %v", untracked)
	}
}

// Expansion pathspecs are literal: a directory named with glob characters
// means itself.
func TestLiteralPathspecBatchesAreLiteralAndBounded(t *testing.T) {
	batches := literalPathspecBatches([]string{"gen", "a[b]*"})
	if !reflect.DeepEqual(batches, [][]string{{":(literal)gen/", ":(literal)a[b]*/"}}) {
		t.Fatalf("unexpected pathspecs: %v", batches)
	}
	many := []string{}
	for i := 0; i < 3000; i++ {
		many = append(many, fmt.Sprintf("directory-with-a-long-name-%04d", i))
	}
	total := 0
	for _, batch := range literalPathspecBatches(many) {
		size := 0
		for _, spec := range batch {
			size += len(spec) + 1
		}
		if size > 16<<10+64 {
			t.Fatalf("a batch exceeds the command-line bound: %d bytes", size)
		}
		total += len(batch)
	}
	if total != len(many) {
		t.Fatalf("batches lost directories: %d of %d", total, len(many))
	}
}

func TestTailWriterKeepsABoundedRuneSafeTail(t *testing.T) {
	w := &tailWriter{limit: 8}
	for i := 0; i < 1000; i++ {
		_, _ = w.Write([]byte("warning: Filename too long\n"))
	}
	if len(w.data) > 8 {
		t.Fatalf("tail grew past its limit: %d", len(w.data))
	}
	w = &tailWriter{limit: 5}
	_, _ = w.Write([]byte("ab错误"))
	if tail := gitStderrTail(w); !utf8.ValidString(tail) || tail != "误" {
		t.Fatalf("tail must start on a rune boundary: %q", tail)
	}
}

// The ls-files enumeration is where #97 failed; its stderr must reach the
// error, not only the rev-parse probe's.
func TestSafeInventoryListingFailureCarriesGitStderr(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, "src/main.go", "package main\n")
	gitCommand(t, root, "add", "src/main.go")
	if err := os.WriteFile(filepath.Join(root, ".git", "index"), []byte("DIRC garbage that is not an index"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := BuildSafeInventory(root, WalkOptions{})
	var query *GitQueryError
	if !errors.As(err, &query) || query.Error() != "safe_inventory_git_query_failed" || !strings.Contains(strings.ToLower(query.Stderr), "index") {
		t.Fatalf("a failed listing must carry git's stderr: %v", err)
	}
}

func TestSafeInventoryGitFailureCarriesGitStderr(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, ".git/HEAD", "not a repository\n")
	mustWrite(t, root, "src/main.go", "package main\n")

	_, err := BuildSafeInventory(root, WalkOptions{})
	var query *GitQueryError
	if !errors.As(err, &query) || query.Error() != "safe_inventory_git_query_failed" {
		t.Fatalf("a failed git query must be a GitQueryError with the stable code: %v", err)
	}
	if strings.TrimSpace(query.Stderr) == "" {
		t.Fatalf("the failure must carry git's own stderr so an operator can tell why: %#v", query)
	}
}

func hasExclusion(report *SafeInventory, path string) bool {
	for _, exclusion := range report.Exclusions {
		if exclusion.PathSummary == path {
			return true
		}
	}
	return false
}

// #100: a directory named backup, cache, build or coverage is a feature or
// module name as often as an artifact name, so the name alone is no longer a
// built-in safety rule. Such a path is a candidate unless exclude_dirs names
// the component, and then the exclusion says which entry to remove.
func TestSafeInventoryAmbiguousDirectoryNamesAreGovernedByExcludeDirs(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	for _, path := range []string{
		"src/pages/Settings/Backups/index.tsx", "src/backup/restore.go", "src/cache/store.rs",
		"tests/api/coverage/matcher.ts", "views/tool/build/index.vue", "src/main.go",
	} {
		mustWrite(t, root, path, "source\n")
	}
	mustWrite(t, root, "node_modules/pkg/index.js", "module.exports = 1\n")
	gitCommand(t, root, "add", ".")

	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"src/pages/Settings/Backups/index.tsx", "src/backup/restore.go", "src/cache/store.rs", "tests/api/coverage/matcher.ts", "views/tool/build/index.vue"} {
		if !containsPath(report.ManagedCandidates, path) {
			t.Fatalf("%s is source but was dropped (category=%q): %#v", path, exclusionCategory(report, path), report.Exclusions)
		}
	}
	if exclusionCategory(report, "node_modules/pkg/index.js") != SafetyGenerated {
		t.Fatalf("node_modules stays a built-in rule: %#v", report.Exclusions)
	}

	report, err = BuildSafeInventory(root, WalkOptions{ExcludeDirs: []string{"backup", "build"}})
	if err != nil {
		t.Fatal(err)
	}
	if containsPath(report.ManagedCandidates, "src/backup/restore.go") || containsPath(report.ManagedCandidates, "views/tool/build/index.vue") {
		t.Fatalf("exclude_dirs no longer keeps the named components out: %#v", report.ManagedCandidates)
	}
	if !containsPath(report.ManagedCandidates, "src/pages/Settings/Backups/index.tsx") || !containsPath(report.ManagedCandidates, "src/cache/store.rs") {
		t.Fatalf("exclude_dirs matching is exact per component: %#v", report.ManagedCandidates)
	}
	for path, source := range map[string]string{"src/backup/restore.go": "exclude_dirs:backup", "views/tool/build/index.vue": "exclude_dirs:build"} {
		if exclusionCategory(report, path) != SafetyConfigured || exclusionSource(report, path) != source {
			t.Fatalf("%s must report the exclude_dirs entry that removes it: %#v", path, report.Exclusions)
		}
	}
	report, err = BuildSafeInventory(root, WalkOptions{ExcludeFiles: []string{"*.vue"}})
	if err != nil {
		t.Fatal(err)
	}
	if exclusionSource(report, "views/tool/build/index.vue") != "exclude_files:*.vue" {
		t.Fatalf("an exclude_files match must name its pattern: %#v", report.Exclusions)
	}
}

func TestSafeInventoryRootOnlyArtifactDirectories(t *testing.T) {
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	for _, rel := range []string{"build/bundle.js", "cache/object", "src/build/tool.go", "src/cache/store.go", "src/vendor/parser.go"} {
		mustWrite(t, root, rel, "source\n")
	}
	gitCommand(t, root, "add", ".")
	opt := WalkOptions{ExcludeRootDirs: []string{"build", "cache", "vendor"}}
	report, err := BuildSafeInventory(root, opt)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"build/bundle.js", "cache/object"} {
		if source := exclusionSource(report, rel); source != "exclude_root_dirs:"+strings.Split(rel, "/")[0] {
			t.Errorf("%s exclusion source = %q", rel, source)
		}
	}
	for _, rel := range []string{"src/build/tool.go", "src/cache/store.go", "src/vendor/parser.go"} {
		if !containsPath(report.ManagedCandidates, rel) {
			t.Errorf("tracked nested source %s was excluded", rel)
		}
	}
	if _, _, hard := HardExcludedDirectory("build", opt); !hard {
		t.Fatal("root build directory should be collapsible when git-ignored")
	}
	// HardExcludedDirectory only ever sees git-ignored directories: an ignored
	// nested build/ is an artifact like a root one and collapses to one line
	// (#97), while the tracked src/build/tool.go above stays a candidate.
	if _, source, hard := HardExcludedDirectory("src/build", opt); !hard || source != "exclude_root_dirs:build" {
		t.Fatalf("a git-ignored nested build directory must collapse under its exclude_root_dirs name: hard=%v source=%q", hard, source)
	}
	if _, _, hard := HardExcludedDirectory("src/lib", opt); hard {
		t.Fatal("a nested directory without an artifact name must not be collapsed")
	}
	if safeInventoryRulesIdentity(opt) == safeInventoryRulesIdentity(WalkOptions{}) {
		t.Fatal("root-only policy must enter the scope identity")
	}
	if safeInventoryRulesIdentity(WalkOptions{ExcludeRootDirs: []string{}}) != safeInventoryRulesIdentity(WalkOptions{}) {
		t.Fatal("an absent policy must retain the legacy rules identity")
	}
}

// .codegraph is a tool's per-project runtime state, rewritten by its watcher
// while an agent works (#101); it is hard excluded like .aoci, whether or not
// the repository ignores it, so it can never become an index candidate.
func TestSafeInventoryCodeGraphStateIsToolRuntime(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "src/main.go", "package main\n")
	mustWrite(t, root, ".codegraph/codegraph.lock", "pid 1\n")
	mustWrite(t, root, ".codegraph/codegraph.db", "sqlite\n")
	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A non-Git root prunes the directory itself; a Git root lists or
	// collapses what is under it. Either way the line is a tool runtime one.
	found := false
	for _, exclusion := range report.Exclusions {
		if strings.HasPrefix(exclusion.PathSummary, ".codegraph") {
			found = true
			if exclusion.Category != SafetyRuntime || exclusion.RuleSource != "builtin_tool_runtime" {
				t.Fatalf(".codegraph must be a built-in tool runtime exclusion: %#v", exclusion)
			}
		}
	}
	if !found {
		t.Fatalf(".codegraph was not excluded at all: %#v", report.Exclusions)
	}
	if containsPath(report.ManagedCandidates, ".codegraph/codegraph.lock") {
		t.Fatalf("a tool lock file became a candidate: %#v", report.ManagedCandidates)
	}
}

func exclusionSource(report *SafeInventory, path string) string {
	for _, exclusion := range report.Exclusions {
		if exclusion.PathSummary == path {
			return exclusion.RuleSource
		}
	}
	return ""
}

// logs and run are feature and module names as often as runtime directories
// (internal/logs, cmd/run), so like the #100 names they are governed by the
// team configuration and never hard excluded; the log, pid and socket files
// such directories usually hold stay excluded by suffix, and pids stays a
// runtime name (#158).
func TestLogsAndRunDirectoriesAreConfiguredNotBuiltIn(t *testing.T) {
	for _, rel := range []string{"internal/logs/writer.go", "cmd/run/main.go", "logs/README.md", "run/launch.sh"} {
		if category, source := BuiltInSafetyCategory(rel, SensitiveNameRulesV1); category != "" {
			t.Fatalf("%s is still a built-in exclusion: %s via %s", rel, category, source)
		}
	}
	for rel, want := range map[string]string{"logs/service.log": "builtin_runtime_file", "run/app.pid": "builtin_runtime_file",
		"run/app.sock": "builtin_runtime_file", "pids/app.txt": "builtin_runtime_directory"} {
		if _, source := BuiltInSafetyCategory(rel, SensitiveNameRulesV1); source != want {
			t.Fatalf("%s: source=%s want %s", rel, source, want)
		}
	}
	root := t.TempDir()
	mustWrite(t, root, "logs/collector.go", "package logs\n")
	mustWrite(t, root, "logs/today.log", "line\n")
	mustWrite(t, root, "src/main.go", "package main\n")
	report, err := BuildSafeInventory(root, WalkOptions{ExcludeRootDirs: []string{"logs"}})
	if err != nil {
		t.Fatal(err)
	}
	if containsPath(report.ManagedCandidates, "logs/collector.go") || !containsPath(report.ManagedCandidates, "src/main.go") {
		t.Fatalf("the new-project root list does not keep a root logs/ out: %#v", report.ManagedCandidates)
	}
	report, err = BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !containsPath(report.ManagedCandidates, "logs/collector.go") || containsPath(report.ManagedCandidates, "logs/today.log") {
		t.Fatalf("without the configured name a logs/ module is source and its log file is not: %#v", report.ManagedCandidates)
	}
}

// A path Git still lists under a directory that became a symbolic link is a
// filesystem boundary, not a candidate: reading it would read outside the
// repository (audit G4-02).
func TestSafeInventoryRefusesAPathUnderALinkedDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs a privilege on Windows")
	}
	root := t.TempDir()
	gitCommand(t, root, "init", "-q")
	mustWrite(t, root, "sub/file.go", "package sub\n")
	mustWrite(t, root, "main.go", "package main\n")
	gitCommand(t, root, "add", "-A")
	outside := t.TempDir()
	mustWrite(t, outside, "file.go", "package sub // outside\n")
	if err := os.RemoveAll(filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	report, err := BuildSafeInventory(root, WalkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range report.ManagedCandidates {
		if candidate == "sub/file.go" {
			t.Fatal("a path under a linked directory must not be a managed candidate")
		}
	}
	found := false
	for _, exclusion := range report.Exclusions {
		found = found || (exclusion.PathSummary == "sub/file.go" && exclusion.Category == SafetyUnsafe)
	}
	if !found {
		t.Fatalf("the path must be reported as a filesystem boundary: %+v", report.Exclusions)
	}
}

func TestChildRepositoryBoundaryUnchangedDetectsDirectoryGitReplacement(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, "sub", ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	before, ok, err := submoduleWorkTree(root, "sub")
	if err != nil || !ok {
		t.Fatalf("expected initialized child .git directory to be recognized, ok=%v err=%v", ok, err)
	}
	if !childRepositoryBoundaryUnchanged(root, "sub", before) {
		t.Fatal("unchanged child .git directory must pass boundary recheck")
	}
	// Replace .git with a brand-new directory at the same path. On Windows,
	// submoduleWorkTree must prime os.SameFile(info, info) before the swap so
	// before retains the original FileIndex rather than lazily reading the new one.
	// Keep the old directory alive at a sibling path so the OS cannot recycle its
	// inode / FileIndex for the replacement directory.
	oldDir := filepath.Join(root, "sub", ".git-old")
	if err := os.Rename(gitDir, oldDir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if childRepositoryBoundaryUnchanged(root, "sub", before) {
		t.Fatal("replacing child .git directory with a new directory must fail boundary recheck")
	}
}

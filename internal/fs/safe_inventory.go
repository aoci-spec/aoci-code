package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// GitQueryError is the failure of one Git inventory command. Error() stays the
// bare machine code so every caller that matches on it keeps working; Stderr
// carries the tail of what git itself said, which is the one fact an
// operator needs to tell a killed git from a refusing one (#97 was diagnosed
// with an external shim because the code alone said nothing).
type GitQueryError struct {
	Code   string
	Stderr string
}

func (e *GitQueryError) Error() string { return e.Code }

// gitStderrTailBytes bounds how much of git's stderr a failure keeps. A
// runaway enumeration can print tens of megabytes of warnings; the last lines
// are the ones that explain the exit.
const gitStderrTailBytes = 2048

// tailWriter keeps only the last limit bytes written to it, so capturing a
// git process's stderr costs O(limit) memory whatever git prints.
type tailWriter struct {
	limit int
	data  []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	if len(p) >= w.limit {
		w.data = append(w.data[:0], p[len(p)-w.limit:]...)
		return len(p), nil
	}
	if overflow := len(w.data) + len(p) - w.limit; overflow > 0 {
		w.data = append(w.data[:0], w.data[overflow:]...)
	}
	w.data = append(w.data, p...)
	return len(p), nil
}

// gitStderrTail returns the captured tail starting at a rune boundary, so a
// cut through a multi-byte character never yields invalid UTF-8.
func gitStderrTail(w *tailWriter) string {
	data := w.data
	for len(data) > 0 && !utf8.RuneStart(data[0]) {
		data = data[1:]
	}
	return strings.TrimSpace(string(data))
}

const SafeInventoryVersion = machinecontract.SafeInventoryV2

const (
	SafetySensitive  = "sensitive"
	SafetyRuntime    = "runtime"
	SafetyGenerated  = "generated"
	SafetyConfigured = "configured"
	SafetyIgnored    = "git_ignored"
	SafetyUnsafe     = "unsafe_filesystem_object"
)

type SafeInventoryExclusion struct {
	PathSummary string `json:"path_summary"`
	Category    string `json:"category"`
	RuleSource  string `json:"rule_source"`
	GitTracked  bool   `json:"git_tracked"`
}

type SafeInventorySummary struct {
	Version                  string `json:"version"`
	GitRepository            bool   `json:"git_repository"`
	GitTracked               int    `json:"git_tracked"`
	NonignoredUntracked      int    `json:"nonignored_untracked"`
	Ignored                  int    `json:"ignored"`
	BuiltinSensitiveExcluded int    `json:"builtin_sensitive_excluded"`
	RuntimeExcluded          int    `json:"runtime_excluded"`
	GeneratedExcluded        int    `json:"generated_excluded"`
	ConfiguredExcluded       int    `json:"configured_excluded"`
	CurationExcluded         int    `json:"curation_excluded"`
	UnsafeFilesystemExcluded int    `json:"unsafe_filesystem_excluded"`
	FinalManagedCandidates   int    `json:"final_managed_candidates"`
	ReviewVisibleCount       int    `json:"review_visible_count"`
	AutoBlockerCount         int    `json:"auto_blocker_count"`
	// RequiredHumanReview is retained for Safe Inventory v2 compatibility and is
	// audit visibility only: it counts every tracked path a built-in rule
	// excluded, and an excluded path is never opened. Authorization must key on
	// AutoBlockerCount instead, which counts only paths whose content an explicit
	// opt-in will read.
	RequiredHumanReview int    `json:"required_human_review"`
	RulesIdentity       string `json:"rules_identity"`
	// SensitiveNameRules is the rule set the identity above was computed with.
	SensitiveNameRules         string `json:"sensitive_name_rules"`
	InclusionExclusionIdentity string `json:"inclusion_exclusion_identity"`
	// ChildRepositories counts the Git repositories found below a non-Git
	// container root; each one's tracked, untracked, and ignored paths come
	// from its own Git, so its .gitignore holds (#54). Zero under a Git root.
	ChildRepositories int `json:"child_repositories,omitempty"`
}

type SafeInventory struct {
	Summary           SafeInventorySummary     `json:"summary"`
	ManagedCandidates []string                 `json:"managed_candidates"`
	TrackedPaths      []string                 `json:"tracked_paths,omitempty"`
	IgnoredPaths      []string                 `json:"ignored_paths,omitempty"`
	Exclusions        []SafeInventoryExclusion `json:"exclusions"`
	// ChildRepositoryRoots lists, container-relative, the child Git roots a
	// non-Git container inventory read through their own Git.
	ChildRepositoryRoots []string `json:"child_repository_roots,omitempty"`
}

// BuildSafeInventory discovers path facts without opening excluded content.
// Git repositories use Git's tracked/ignore authority; non-Git repositories
// retain secure traversal. Both routes apply the same hard safety boundary.
func BuildSafeInventory(root string, opt WalkOptions) (*SafeInventory, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("safe_inventory_root_invalid")
	}
	optIn := make(map[string]bool, len(opt.HighRiskOptIn))
	for _, path := range opt.HighRiskOptIn {
		if strings.ContainsAny(path, "*?[") {
			return nil, fmt.Errorf("safe_inventory_high_risk_opt_in_invalid")
		}
		clean, ok := safeRelativePath(path)
		if !ok {
			return nil, fmt.Errorf("safe_inventory_high_risk_opt_in_invalid")
		}
		category, _ := BuiltInSafetyCategory(clean, opt.SensitiveNameRules)
		if category != SafetySensitive {
			return nil, fmt.Errorf("safe_inventory_high_risk_opt_in_forbidden")
		}
		optIn[clean] = true
	}
	collapsible := func(dir string) bool {
		_, _, hard := HardExcludedDirectory(dir, opt)
		return hard && collapseIgnoredDirectories
	}
	tracked, untracked, ignored, ignoredDirs, gitlinks, gitRepository, err := gitInventory(absRoot, collapsible)
	if err != nil {
		return nil, err
	}
	var pruned []SafeInventoryExclusion
	var childRoots []string
	var childBoundaries map[string]os.FileInfo
	if !gitRepository {
		// A non-Git container: the directories below it that are Git
		// repositories are read through their own Git, so each child's
		// .gitignore holds and its tracked set is known; everything outside
		// a child keeps the secure name-only traversal (#54).
		var container containerInventory
		container, err = traverseContainer(absRoot, opt, collapsible)
		if err != nil {
			return nil, err
		}
		tracked, untracked, ignored, ignoredDirs = container.tracked, container.untracked, container.ignored, container.ignoredDirs
		gitlinks, pruned, childRoots, childBoundaries = container.gitlinks, container.pruned, container.childRoots, container.childBoundaries
	}
	if gitRepository && opt.RecurseSubmodules && len(gitlinks) > 0 {
		var modules containerInventory
		modules, err = recurseSubmodules(absRoot, gitlinks, opt, collapsible)
		if err != nil {
			return nil, err
		}
		// A recursed gitlink is a directory whose files are listed below it,
		// not a candidate path of its own.
		tracked = withoutPaths(tracked, append(append([]string{}, modules.childRoots...), modules.prunedRoots...))
		tracked = append(tracked, modules.tracked...)
		untracked = append(untracked, modules.untracked...)
		ignored = append(ignored, modules.ignored...)
		ignoredDirs = append(ignoredDirs, modules.ignoredDirs...)
		gitlinks, pruned, childRoots, childBoundaries = modules.gitlinks, append(pruned, modules.pruned...), modules.childRoots, modules.childBoundaries
	}

	report := &SafeInventory{Summary: SafeInventorySummary{
		Version: SafeInventoryVersion, GitRepository: gitRepository,
		GitTracked: len(tracked), NonignoredUntracked: len(untracked), Ignored: len(ignored) + len(ignoredDirs),
		ChildRepositories: len(childRoots),
	}, ManagedCandidates: []string{}, TrackedPaths: []string{}, IgnoredPaths: []string{}, Exclusions: []SafeInventoryExclusion{}, ChildRepositoryRoots: childRoots}
	// A path Git still lists under a directory that is now a link reads a file
	// outside the repository through that link: only the last component was
	// checked (audit G4-02).
	parents := parentBoundary{root: absRoot, seen: map[string]bool{}}
	for _, exclusion := range pruned {
		report.addExclusion(exclusion.PathSummary, exclusion.Category, exclusion.RuleSource, false)
	}
	{
		// A collapsed ignored directory is one audit line. Only a directory
		// whose every file was already a hard exclusion is collapsed (see
		// gitIgnoredPaths), so the line carries that same category and
		// nothing a rule or an opt-in could reach is hidden behind it.
		for _, dir := range ignoredDirs {
			category, source, _ := HardExcludedDirectory(dir, opt)
			report.addExclusion(dir+"/", category, source, false)
		}
		// Git ignored names are classified before any content read. Consumers
		// that request policy evaluation may retain otherwise-safe names as
		// candidates; ordinary Safe Inventory continues to exclude them.
		// Precedence mirrors the candidate loop below: a built-in category
		// unless the path is opted in, then a configured exclusion, which no
		// opt-in or rule overrides.
		for _, rel := range ignored {
			if category, source := BuiltInSafetyCategory(rel, opt.SensitiveNameRules); category != "" && !optIn[rel] {
				report.addExclusion(rel, category, source, false)
				continue
			}
			if source, artifact := IgnoredArtifactSource(rel, opt); artifact {
				// An ignored file under an exclude_root_dirs name at any depth
				// is an artifact, never a candidate a rule could pull in; the
				// exclude_dirs names reach ConfiguredExclusionSource below.
				report.addExclusion(rel, SafetyConfigured, source, false)
				continue
			}
			if optIn[rel] {
				untracked = append(untracked, rel)
				continue
			}
			if opt.IncludeIgnoredCandidates {
				untracked = append(untracked, rel)
				report.IgnoredPaths = append(report.IgnoredPaths, rel)
			} else {
				report.addExclusion(rel, SafetyIgnored, "gitignore", false)
			}
		}
	}
	trackedSet := make(map[string]bool, len(tracked))
	for _, path := range tracked {
		trackedSet[path] = true
	}
	candidates := append(append([]string{}, tracked...), untracked...)
	sort.Strings(candidates)
	seen := map[string]bool{}
	casefold := map[string]string{}
	for _, rel := range candidates {
		rel, ok := safeRelativePath(rel)
		if !ok || seen[rel] {
			continue
		}
		seen[rel] = true
		trackedPath := trackedSet[rel]
		if gitlinks[rel] {
			// A gitlink is a repository boundary, whatever its name: the
			// superproject tracks the submodule's commit, never its files, so
			// the line names the boundary instead of an unsafe object.
			report.addExclusion(rel, SafetyUnsafe, "git_submodule", trackedPath)
			continue
		}
		category, source := BuiltInSafetyCategory(rel, opt.SensitiveNameRules)
		if category != "" && !optIn[rel] {
			report.addExclusion(rel, category, source, trackedPath)
			continue
		}
		if source, excluded := ConfiguredExclusionSource(rel, opt); excluded {
			report.addExclusion(rel, SafetyConfigured, source, trackedPath)
			continue
		}
		info, statErr := os.Lstat(filepath.Join(absRoot, filepath.FromSlash(rel)))
		if statErr != nil || unsafePlatformObject(filepath.Join(absRoot, filepath.FromSlash(rel))) || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
			parents.linked(rel) {
			report.addExclusion(rel, SafetyUnsafe, "filesystem_boundary", trackedPath)
			continue
		}
		if err := recordCasefoldPath(casefold, rel); err != nil {
			return nil, err
		}
		if category != "" {
			// Explicit high-risk opt-in is a managed candidate but remains visible
			// and blocks policy-bound Auto because its body will be read.
			report.Summary.addReviewVisible(1)
			report.Summary.AutoBlockerCount++
		}
		report.ManagedCandidates = append(report.ManagedCandidates, rel)
		if trackedPath {
			report.TrackedPaths = append(report.TrackedPaths, rel)
		}
	}
	sort.Strings(report.ManagedCandidates)
	sort.Strings(report.TrackedPaths)
	sort.Strings(report.IgnoredPaths)
	sort.Slice(report.Exclusions, func(i, j int) bool { return report.Exclusions[i].PathSummary < report.Exclusions[j].PathSummary })
	report.Summary.FinalManagedCandidates = len(report.ManagedCandidates)
	report.Summary.RulesIdentity = safeInventoryRulesIdentity(opt)
	report.Summary.SensitiveNameRules = NormalizeSensitiveNameRules(opt.SensitiveNameRules)
	report.Summary.InclusionExclusionIdentity = safeInventorySelectionIdentity(report)
	// Re-verify every expanded child repository boundary (non-Git container
	// children #54 and recursed submodules #107) with metadata identity checks
	// only, without re-running Git: if a child's .git disappeared, changed type,
	// or was replaced with another Git pointer during the queries above, fail
	// closed rather than returning a torn inventory.
	for _, childRoot := range childRoots {
		if !childRepositoryBoundaryUnchanged(absRoot, childRoot, childBoundaries[childRoot]) {
			return nil, fmt.Errorf("safe_inventory_git_boundary_unavailable")
		}
	}
	return report, nil
}

func recordCasefoldPath(seen map[string]string, path string) error {
	folded := strings.ToLower(path)
	if previous, exists := seen[folded]; exists && previous != path {
		return fmt.Errorf("safe_inventory_casefold_conflict")
	}
	seen[folded] = path
	return nil
}

func (report *SafeInventory) addExclusion(path, category, source string, tracked bool) {
	report.Exclusions = append(report.Exclusions, SafeInventoryExclusion{PathSummary: path, Category: category, RuleSource: source, GitTracked: tracked})
	switch category {
	case SafetySensitive:
		report.Summary.BuiltinSensitiveExcluded++
	case SafetyRuntime:
		report.Summary.RuntimeExcluded++
	case SafetyGenerated:
		report.Summary.GeneratedExcluded++
	case SafetyConfigured:
		report.Summary.ConfiguredExcluded++
	case SafetyUnsafe:
		report.Summary.UnsafeFilesystemExcluded++
	}
	if tracked {
		report.Summary.addReviewVisible(1)
	}
}

// AddReviewVisible records an audit-visible inventory decision while keeping
// the historical required_human_review projection byte-for-byte meaningful.
func (summary *SafeInventorySummary) AddReviewVisible(count int) {
	summary.addReviewVisible(count)
}

func (summary *SafeInventorySummary) addReviewVisible(count int) {
	if summary == nil || count <= 0 {
		return
	}
	summary.ReviewVisibleCount += count
	summary.RequiredHumanReview += count
}

func gitInventory(root string, collapsible func(dir string) bool) (tracked, untracked, ignored, collapsed []string, gitlinks map[string]bool, gitRepository bool, err error) {
	dotGitInfo, hasDotGit, dotGitErr := lstatSafeDotGit(root)
	if dotGitErr != nil {
		return nil, nil, nil, nil, nil, false, dotGitErr
	}
	if !hasDotGit {
		return nil, nil, nil, nil, nil, false, nil
	}
	if dotGitInfo.Mode().IsRegular() {
		if !safeGitFileBoundary(root) {
			return nil, nil, nil, nil, nil, false, fmt.Errorf("safe_inventory_git_boundary_unavailable")
		}
	}
	probe := UntrustedRepositoryGitCommand(root, "rev-parse", "--show-toplevel")
	probeStderr := &tailWriter{limit: gitStderrTailBytes}
	probe.Stderr = probeStderr
	probeOutput, probeErr := probe.Output()
	var executableError *exec.Error
	if errors.As(probeErr, &executableError) {
		return nil, nil, nil, nil, nil, true, fmt.Errorf("safe_inventory_git_unavailable")
	}
	if probeErr != nil {
		return nil, nil, nil, nil, nil, true, &GitQueryError{Code: "safe_inventory_git_query_failed", Stderr: gitStderrTail(probeStderr)}
	}
	if !sameGitRootPath(strings.TrimSpace(string(probeOutput)), root, runtime.GOOS) {
		// Once a .git boundary is present, an unverifiable or foreign repository
		// root must not silently downgrade to non-Git traversal. Doing so could
		// hide tracked sensitive files from the required-review signal.
		return nil, nil, nil, nil, nil, true, fmt.Errorf("safe_inventory_git_boundary_mismatch")
	}
	run := func(args ...string) ([]byte, error) {
		command := UntrustedRepositoryGitCommand(root, append([]string{"-c", "core.quotepath=false"}, args...)...)
		stderr := &tailWriter{limit: gitStderrTailBytes}
		command.Stderr = stderr
		data, commandErr := command.Output()
		if commandErr != nil {
			return nil, &GitQueryError{Code: "safe_inventory_git_query_failed", Stderr: gitStderrTail(stderr)}
		}
		return data, nil
	}
	data, err := run("ls-files", "-z", "--cached", "--stage")
	if err != nil {
		return nil, nil, nil, nil, nil, true, err
	}
	tracked, gitlinks = splitNULStageEntries(data)
	var listed bool
	ignored, collapsed, untracked, listed, err = gitIgnoredPaths(run, collapsible)
	if err != nil {
		return nil, nil, nil, nil, nil, true, err
	}
	if !listed {
		// A git without --ignored=matching listed nothing untracked above:
		// the rc17 listing names them as before.
		if data, err = run("ls-files", "-z", "--others", "--exclude-standard"); err != nil {
			return nil, nil, nil, nil, nil, true, err
		}
		untracked = splitNULPaths(data)
	}
	return tracked, untracked, ignored, collapsed, gitlinks, true, nil
}

// safeGitFileBoundary verifies that a regular .git gitfile has a bounded
// "gitdir:" line whose resolved target is an existing real directory (not a
// symbolic link or non-directory), preserving valid worktrees, submodules, and
// --separate-git-dir checkouts while refusing symlinked gitdir indirection.
func safeGitFileBoundary(root string) bool {
	dotGitPath := filepath.Join(root, ".git")
	file, info, err := openRegularFileNoFollow(dotGitPath)
	if err != nil {
		return false
	}
	defer file.Close()
	if info.Size() > 4096 {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(raw) > 4096 {
		return false
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return false
	}
	target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if target == "" {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	targetInfo, statErr := os.Lstat(filepath.Clean(target))
	if statErr != nil || targetInfo.Mode()&os.ModeSymlink != 0 || !targetInfo.IsDir() {
		return false
	}
	return true
}

// gitIgnoredPaths lists git-ignored files without walking the ignored
// directories whose every file is a hard exclusion anyway (#97).
//
// Until rc18 the inventory ran `git ls-files --others --ignored`, which lists
// every file under every ignored directory: a node_modules with tens of
// thousands of files cost seconds on every scan, verify and Maintain, and a
// pnpm workspace whose package links form a cycle never finished on Windows.
// Yet every one of those files was then excluded by its built-in directory
// category (node_modules, dist, target, ...) or by exclude_dirs, before any
// rule could see it. `git status --ignored=matching` reports a directory that
// matches an ignore pattern as one "dir/" entry without listing what is under
// it, and lists every other ignored file individually, including ignored files
// inside untracked directories. A matched directory is collapsed only when
// collapsible says every path beneath it is a hard exclusion; any other
// matched directory (gen/, out/, public/) is expanded with the rc17 listing
// restricted to it, so its files stay policy candidates exactly as before and
// no persisted role or identity changes. A git too old for --ignored=matching
// (before 2.16) falls back to the rc17 listing.
//
// The same status listing names every untracked file git does not ignore,
// one "??" record each under --untracked-files=all, which is exactly what
// `ls-files --others --exclude-standard` listed in a process of its own until
// 0.2.0-rc1; since then the untracked paths come from here (listed=true) and
// that process is gone from every governance call, which on Windows paid for
// each one (#127). The fallback path lists nothing untracked (listed=false)
// and the caller runs the rc17 listing for them.
func gitIgnoredPaths(run func(args ...string) ([]byte, error), collapsible func(dir string) bool) (files, collapsed, untracked []string, listed bool, err error) {
	// Path-only queries: `git status` would also compare every tracked file
	// whose stat moved against the index, reading its content, including a
	// file Safe Inventory excludes (a `.env` placeholder edited in place).
	// `ls-files --others` reads directory entries and ignore rules, never a
	// tracked file's bytes.
	data, ignoredErr := run("ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if ignoredErr != nil {
		data, err = run("ls-files", "-z", "--others", "--ignored", "--exclude-standard")
		if err != nil {
			return nil, nil, nil, false, err
		}
		return splitNULPaths(data), nil, nil, false, nil
	}
	untrackedData, err := run("ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, nil, nil, false, err
	}
	seen := map[string]bool{}
	seenUntracked := map[string]bool{}
	expand := []string{}
	for _, value := range splitNULPaths(untrackedData) {
		if clean, ok := safeRelativePath(value); ok && !seenUntracked[clean] {
			seenUntracked[clean] = true
			untracked = append(untracked, clean)
		}
	}
	// Raw records: the trailing "/" that marks a directory must survive until
	// safeRelativePath below, which drops it.
	for _, value := range ignoredMatches(strings.Split(string(data), "\x00")) {
		isDirectory := strings.HasSuffix(value, "/")
		clean, ok := safeRelativePath(value)
		if !ok {
			continue
		}
		switch {
		case isDirectory && collapsible(clean):
			collapsed = append(collapsed, clean)
		case isDirectory:
			expand = append(expand, clean)
		case !seen[clean]:
			seen[clean] = true
			files = append(files, clean)
		}
	}
	for _, batch := range literalPathspecBatches(expand) {
		data, err = run(append([]string{"ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--"}, batch...)...)
		if err != nil {
			return nil, nil, nil, false, err
		}
		for _, path := range splitNULPaths(data) {
			if !seen[path] {
				seen[path] = true
				files = append(files, path)
			}
		}
	}
	sort.Strings(files)
	sort.Strings(collapsed)
	sort.Strings(untracked)
	return files, collapsed, untracked, true, nil
}

// ignoredMatches turns `ls-files --others --ignored --directory` output into
// the records `git status --ignored=matching` printed: an ignored directory
// that matches a pattern as one "dir/" entry, every other ignored file by
// name. ls-files also prints a directory that merely holds ignored entries,
// followed by those entries; such an aggregate line is always followed in
// byte order by a path beneath it, and a matched directory never is, which is
// the one difference dropped here.
func ignoredMatches(paths []string) []string {
	sorted := append([]string{}, paths...)
	sort.Strings(sorted)
	result := make([]string, 0, len(sorted))
	for index, value := range sorted {
		if value == "" {
			continue
		}
		if strings.HasSuffix(value, "/") && index+1 < len(sorted) && strings.HasPrefix(sorted[index+1], value) {
			continue
		}
		result = append(result, value)
	}
	return result
}

// literalPathspecBatches turns directories into literal pathspecs (so a
// directory named with *, ? or [ means itself) and splits them so no single
// git command line grows past what Windows accepts.
func literalPathspecBatches(dirs []string) [][]string {
	const maxBatchBytes = 16 << 10
	batches := [][]string{}
	current, size := []string{}, 0
	for _, dir := range dirs {
		spec := ":(literal)" + dir + "/"
		if len(current) > 0 && size+len(spec) > maxBatchBytes {
			batches = append(batches, current)
			current, size = []string{}, 0
		}
		current = append(current, spec)
		size += len(spec) + 1
	}
	if len(current) > 0 {
		batches = append(batches, current)
	}
	return batches
}

// collapseIgnoredDirectories lets tests compare the collapsed inventory with
// the full rc17 listing over the same tree; production never turns it off.
var collapseIgnoredDirectories = true

// collapsedCategoryProbe is a neutral file name: no built-in file rule and no
// sensitive-name rule matches it, so the category it gets under a directory
// comes from the directory's own path alone, which is the category every file
// beneath that directory gets.
const collapsedCategoryProbe = "aoci-collapse-probe"

// HardExcludedDirectory reports whether every path beneath dir is a hard
// exclusion: a built-in safety category that follows from the directory path
// itself, or a project exclude_dirs component. Only such a git-ignored
// directory may be collapsed without changing any candidate.
func HardExcludedDirectory(dir string, opt WalkOptions) (category, source string, ok bool) {
	if category, source := BuiltInSafetyCategory(dir+"/"+collapsedCategoryProbe, opt.SensitiveNameRules); category != "" {
		return category, source, true
	}
	// dir is a git-ignored directory by construction, and an ignored directory
	// carrying an exclude_root_dirs name is an artifact at any depth (#104: a
	// name counts as an artifact at the root or when git ignores it), so
	// packages/*/dist collapses to one line like a root dist/ does (#97).
	if source, ok := IgnoredArtifactSource(dir+"/"+collapsedCategoryProbe, opt); ok {
		return SafetyConfigured, source, true
	}
	for _, part := range strings.Split(dir, "/") {
		for _, excluded := range opt.ExcludeDirs {
			if part == strings.TrimSpace(excluded) {
				return SafetyConfigured, "exclude_dirs:" + part, true
			}
		}
	}
	return "", "", false
}

// IgnoredArtifactSource names the exclude_root_dirs entry that keeps a path
// already known to be Git-ignored out at any depth.
func IgnoredArtifactSource(rel string, opt WalkOptions) (source string, ok bool) {
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		for _, entry := range opt.ExcludeRootDirs {
			if part == strings.TrimSpace(entry) {
				return "exclude_root_dirs:" + part, true
			}
		}
	}
	return "", false
}

func sameGitRootPath(gitRoot, inventoryRoot, goos string) bool {
	if goos == "windows" {
		canonical := func(value string) string {
			value = strings.ReplaceAll(strings.TrimSpace(value), `\`, "/")
			return strings.ToLower(filepath.ToSlash(filepath.Clean(filepath.FromSlash(value))))
		}
		if canonical(gitRoot) == canonical(inventoryRoot) {
			return true
		}
		// Windows may present the Temp directory through an 8.3 short name while
		// Git reports its long-name alias. Compare directory identity before
		// rejecting that spelling as a foreign repository boundary.
		gitInfo, gitErr := os.Stat(filepath.FromSlash(strings.ReplaceAll(strings.TrimSpace(gitRoot), `\`, "/")))
		rootInfo, rootErr := os.Stat(inventoryRoot)
		return gitErr == nil && rootErr == nil && os.SameFile(gitInfo, rootInfo)
	}
	if filepath.Clean(strings.TrimSpace(gitRoot)) == filepath.Clean(inventoryRoot) {
		return true
	}
	// A --repo spelled through a symlinked component (/tmp on macOS is
	// /private/tmp) names the same directory but not the same string: git
	// prints the resolved toplevel, so the lexical comparison above rejects a
	// repository the operator is standing in. Compare directory identity
	// before calling the boundary foreign. The .git probe already proved a
	// boundary exists here, so this only settles which path spells it.
	gitInfo, gitErr := os.Stat(filepath.Clean(strings.TrimSpace(gitRoot)))
	rootInfo, rootErr := os.Stat(filepath.Clean(inventoryRoot))
	return gitErr == nil && rootErr == nil && os.SameFile(gitInfo, rootInfo)
}

// splitNULStageEntries reads `git ls-files -z --stage` records
// ("<mode> <object> <stage>\t<path>") into the tracked path list and the set
// of gitlinks (mode 160000). A submodule is its own repository: the
// superproject tracks only its commit, so none of its files are listed here,
// and the gitlink itself is reported as a submodule boundary (#107).
func splitNULStageEntries(data []byte) (paths []string, gitlinks map[string]bool) {
	gitlinks = map[string]bool{}
	for _, record := range strings.Split(string(data), "\x00") {
		tab := strings.IndexByte(record, '\t')
		if tab < 0 {
			continue
		}
		clean, ok := safeRelativePath(record[tab+1:])
		if !ok {
			continue
		}
		paths = append(paths, clean)
		if strings.HasPrefix(record, "160000 ") {
			gitlinks[clean] = true
		}
	}
	sort.Strings(paths)
	return paths, gitlinks
}

func splitNULPaths(data []byte) []string {
	parts := strings.Split(string(data), "\x00")
	result := make([]string, 0, len(parts))
	for _, value := range parts {
		if clean, ok := safeRelativePath(value); ok {
			result = append(result, clean)
		}
	}
	sort.Strings(result)
	return result
}

// containerInventory is what a non-Git container root yields: the walk's
// files outside any child repository as untracked, and each child Git
// repository's own listing, container-relative.
type containerInventory struct {
	tracked, untracked, ignored, ignoredDirs []string
	gitlinks                                 map[string]bool
	pruned                                   []SafeInventoryExclusion
	childRoots                               []string
	childBoundaries                          map[string]os.FileInfo
	// prunedRoots are recursed gitlinks PruneSubmodule excluded whole.
	prunedRoots []string
}

// traverseContainer walks a non-Git root by name, never opening a file; a
// directory below it that holds a .git entry is a child repository: its
// tree is not walked, its own Git lists it (through the hardened command,
// with the same boundary checks as a root repository), and every listed path
// is prefixed with the child's container-relative path. The child's .git
// keeps the VCS exclusion line the walk would have written.
func traverseContainer(root string, opt WalkOptions, collapsible func(dir string) bool) (containerInventory, error) {
	result := containerInventory{tracked: []string{}, untracked: []string{}, ignored: []string{}, ignoredDirs: []string{}, gitlinks: map[string]bool{}, childRoots: []string{}, childBoundaries: map[string]os.FileInfo{}}
	var childErr error
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		rules := opt.SensitiveNameRules
		if entry.IsDir() {
			rules = SensitiveNameRulesV1
		}
		category, source := BuiltInSafetyCategory(rel, rules)
		if unsafePlatformObject(path) {
			result.pruned = append(result.pruned, SafeInventoryExclusion{PathSummary: rel, Category: SafetyUnsafe, RuleSource: "filesystem_boundary"})
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if category != "" && !IsAOCIAtomicArtifactPath(rel) {
				result.pruned = append(result.pruned, SafeInventoryExclusion{PathSummary: rel, Category: category, RuleSource: source})
				return filepath.SkipDir
			}
			if entry.Type()&os.ModeSymlink != 0 {
				result.pruned = append(result.pruned, SafeInventoryExclusion{PathSummary: rel, Category: SafetyUnsafe, RuleSource: "filesystem_boundary"})
				return filepath.SkipDir
			}
			if dotGitInfo, hasDotGit, dotGitErr := lstatSafeDotGit(path); dotGitErr != nil {
				childErr = dotGitErr
				return filepath.SkipAll
			} else if hasDotGit {
				if childErr = result.addChildRepository(root, rel, path, dotGitInfo, opt, collapsible); childErr != nil {
					return filepath.SkipAll
				}
				return filepath.SkipDir
			}
			return nil
		}
		result.untracked = append(result.untracked, rel)
		return nil
	})
	if childErr != nil {
		return containerInventory{}, childErr
	}
	for _, list := range []*[]string{&result.tracked, &result.untracked, &result.ignored, &result.ignoredDirs, &result.childRoots} {
		sort.Strings(*list)
	}
	sort.Slice(result.pruned, func(i, j int) bool { return result.pruned[i].PathSummary < result.pruned[j].PathSummary })
	return result, err
}

func (result *containerInventory) addChildRepository(root, rel, path string, dotGitInfo os.FileInfo, opt WalkOptions, collapsible func(dir string) bool) error {
	prefixed := func(child string) string { return rel + "/" + child }
	childCollapsible := func(dir string) bool { return collapsible(prefixed(dir)) }
	tracked, untracked, ignored, ignoredDirs, gitlinks, isRepository, err := gitInventory(path, childCollapsible)
	if err != nil {
		return err
	}
	if !isRepository {
		return fmt.Errorf("safe_inventory_git_boundary_unavailable")
	}
	result.childRoots = append(result.childRoots, rel)
	result.childBoundaries[rel] = dotGitInfo
	gitCategory, gitSource := BuiltInSafetyCategory(prefixed(".git"), SensitiveNameRulesV1)
	result.pruned = append(result.pruned, SafeInventoryExclusion{PathSummary: prefixed(".git"), Category: gitCategory, RuleSource: gitSource})
	for _, child := range tracked {
		result.tracked = append(result.tracked, prefixed(child))
	}
	for _, child := range untracked {
		result.untracked = append(result.untracked, prefixed(child))
	}
	for _, child := range ignored {
		result.ignored = append(result.ignored, prefixed(child))
	}
	for _, child := range ignoredDirs {
		result.ignoredDirs = append(result.ignoredDirs, prefixed(child))
	}
	for child := range gitlinks {
		result.gitlinks[prefixed(child)] = true
	}
	return nil
}

// recurseSubmodules reads every initialized submodule below a Git root
// through its own Git, with the hardened command and the show-toplevel
// boundary check a container child gets (addChildRepository), so its
// .gitignore holds and its .git file stays a VCS exclusion (#107). A nested
// submodule is read the same way once its parent has listed it. A gitlink
// whose work tree holds no .git entry is uninitialized: it stays a
// git_submodule boundary. A gitlink reached through a symbolic link, or that
// is not a directory, is never entered: Git would read a repository outside
// the root through that link.
func recurseSubmodules(root string, gitlinks map[string]bool, opt WalkOptions, collapsible func(dir string) bool) (containerInventory, error) {
	result := containerInventory{tracked: []string{}, untracked: []string{}, ignored: []string{}, ignoredDirs: []string{}, gitlinks: map[string]bool{}, childRoots: []string{}, childBoundaries: map[string]os.FileInfo{}}
	pending := make([]string, 0, len(gitlinks))
	for rel := range gitlinks {
		pending = append(pending, rel)
	}
	sort.Strings(pending)
	read := map[string]bool{}
	for len(pending) > 0 {
		rel := pending[0]
		pending = pending[1:]
		if read[rel] {
			continue
		}
		read[rel] = true
		dotGitInfo, ok, dotGitErr := submoduleWorkTree(root, rel)
		if dotGitErr == nil && !ok {
			result.gitlinks[rel] = true
			continue
		}
		if category, source, ok := hardExcludedSubmodule(rel, opt); ok {
			// Every path below is a hard exclusion (a built-in directory,
			// exclude_root_dirs, exclude_dirs): its Git is never started, so
			// stale metadata there cannot fail the inventory.
			result.prunedRoots = append(result.prunedRoots, rel)
			result.pruned = append(result.pruned, SafeInventoryExclusion{PathSummary: rel + "/", Category: category, RuleSource: source, GitTracked: true})
			continue
		}
		if source, ok := prunableSubmodule(rel, opt); ok {
			// Every path below would be excluded by the caller's policy:
			// one line stands for the subtree, and its Git is never run.
			result.prunedRoots = append(result.prunedRoots, rel)
			result.pruned = append(result.pruned, SafeInventoryExclusion{PathSummary: rel + "/", Category: SafetyConfigured, RuleSource: source, GitTracked: true})
			continue
		}
		if dotGitErr != nil {
			return containerInventory{}, dotGitErr
		}
		nested := result.gitlinks
		result.gitlinks = map[string]bool{}
		if err := result.addChildRepository(root, rel, filepath.Join(root, filepath.FromSlash(rel)), dotGitInfo, opt, collapsible); err != nil {
			return containerInventory{}, err
		}
		children := make([]string, 0, len(result.gitlinks))
		for child := range result.gitlinks {
			children = append(children, child)
		}
		sort.Strings(children)
		result.gitlinks = nested
		pending = append(pending, children...)
	}
	// The child's listing named each nested gitlink as a tracked path. Only
	// the ones actually expanded (read, or pruned as one exclusion line) are
	// replaced by what stands for them; an uninitialized one stays tracked,
	// so the inventory keeps it a git_submodule boundary like a top-level one.
	result.tracked = withoutPaths(result.tracked, append(append([]string{}, result.childRoots...), result.prunedRoots...))
	for _, list := range []*[]string{&result.tracked, &result.untracked, &result.ignored, &result.ignoredDirs, &result.childRoots, &result.prunedRoots} {
		sort.Strings(*list)
	}
	sort.Slice(result.pruned, func(i, j int) bool { return result.pruned[i].PathSummary < result.pruned[j].PathSummary })
	return result, nil
}

// hardExcludedSubmodule reports the hard exclusion that already covers every
// path below rel, judged by name before any Git runs there: a built-in
// directory category, exclude_root_dirs at the root, or an exclude_dirs
// component. A built-in sensitive directory with an exact opt-in below it is
// still read, as the opt-in lifts exactly that file.
func hardExcludedSubmodule(rel string, opt WalkOptions) (category, source string, ok bool) {
	probe := rel + "/" + collapsedCategoryProbe
	if category, source := BuiltInSafetyCategory(probe, opt.SensitiveNameRules); category != "" {
		if category == SafetySensitive && optInBelow(rel, opt) {
			return "", "", false
		}
		return category, source, true
	}
	if source, excluded := ConfiguredExclusionSource(probe, opt); excluded {
		return SafetyConfigured, source, true
	}
	return "", "", false
}

func optInBelow(rel string, opt WalkOptions) bool {
	for _, path := range opt.HighRiskOptIn {
		if clean, ok := safeRelativePath(path); ok && strings.HasPrefix(clean, rel+"/") {
			return true
		}
	}
	return false
}

// prunableSubmodule asks the caller's PruneSubmodule, except when an exact
// high-risk opt-in lies below rel: that path must stay visible to the
// approval accounting, so the submodule is read as usual.
func prunableSubmodule(rel string, opt WalkOptions) (string, bool) {
	if opt.PruneSubmodule == nil || optInBelow(rel, opt) {
		return "", false
	}
	return opt.PruneSubmodule(rel)
}

// isSafeDotGitInfo reports whether an Lstat result for a repository's .git
// entry is a real directory or a regular gitfile, never a symbolic link,
// Windows reparse point, or special file.
func isSafeDotGitInfo(dotGit string, info os.FileInfo) bool {
	if info == nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 || unsafePlatformObject(dotGit) {
		return false
	}
	return info.IsDir() || info.Mode().IsRegular()
}

// lstatSafeDotGit inspects dir/.git without following links. When .git is
// absent it returns (nil, false, nil); when .git is unreadable, a symbolic
// link, an unsafe platform object, or neither a directory nor a regular file,
// it fails closed with safe_inventory_git_boundary_unavailable.
func lstatSafeDotGit(dir string) (os.FileInfo, bool, error) {
	dotGit := filepath.Join(dir, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("safe_inventory_git_boundary_unavailable")
	}
	if !isSafeDotGitInfo(dotGit, info) {
		return nil, false, fmt.Errorf("safe_inventory_git_boundary_unavailable")
	}
	// On Windows, os.SameFile loads FileIndex lazily on first comparison;
	// priming it here captures the pre-query identity before any directory swap.
	_ = os.SameFile(info, info)
	return info, true, nil
}

// submoduleWorkTree reports whether rel names an initialized submodule work
// tree inside root: every component is a real directory, never a link, and
// the last one holds a safe .git directory or regular gitfile, returning its
// Lstat metadata identity.
func submoduleWorkTree(root, rel string) (os.FileInfo, bool, error) {
	path := root
	for _, part := range strings.Split(rel, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || unsafePlatformObject(path) {
			return nil, false, nil
		}
	}
	return lstatSafeDotGit(path)
}

// childRepositoryBoundaryUnchanged verifies that an expanded child repository
// still has the same .git metadata identity recorded before its Git queries ran.
func childRepositoryBoundaryUnchanged(root, rel string, before os.FileInfo) bool {
	if before == nil {
		return false
	}
	after, ok, err := submoduleWorkTree(root, rel)
	if err != nil || !ok || !os.SameFile(before, after) || before.Mode().Type() != after.Mode().Type() {
		return false
	}
	if before.Mode().IsRegular() && (before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime())) {
		return false
	}
	return true
}

// withoutPaths returns paths minus every exact entry of drop.
func withoutPaths(paths, drop []string) []string {
	if len(drop) == 0 {
		return paths
	}
	skip := make(map[string]bool, len(drop))
	for _, path := range drop {
		skip[path] = true
	}
	kept := paths[:0:0]
	for _, path := range paths {
		if !skip[path] {
			kept = append(kept, path)
		}
	}
	return kept
}

// Sensitive-name rule sets. V1 is the rc22 built-in; V2 adds the credential
// shapes of #148. The selected set is persisted team configuration
// (sensitive_name_rules) and enters the Safe Inventory rules identity, so an
// absent value keeps the exact rc22 identity and a change is a Scope Change.
const (
	SensitiveNameRulesV1 = "v1"
	SensitiveNameRulesV2 = "v2"
)

// NormalizeSensitiveNameRules maps the configured value to a rule set; an
// absent value is V1 so old repositories keep their identity.
func NormalizeSensitiveNameRules(rules string) string {
	if rules == SensitiveNameRulesV2 {
		return SensitiveNameRulesV2
	}
	return SensitiveNameRulesV1
}

// ValidSensitiveNameRules reports whether a configured value names a rule set.
func ValidSensitiveNameRules(rules string) bool {
	return rules == "" || rules == SensitiveNameRulesV1 || rules == SensitiveNameRulesV2
}

// BuiltInSafetyCategory classifies only names and never opens the target.
// rules selects the sensitive-name rule set (NormalizeSensitiveNameRules).
func BuiltInSafetyCategory(rel string, rules string) (category, source string) {
	clean, ok := safeRelativePath(rel)
	if !ok {
		return SafetyUnsafe, "path_boundary"
	}
	lower := strings.ToLower(clean)
	parts := strings.Split(lower, "/")
	base := parts[len(parts)-1]
	for _, part := range parts {
		switch part {
		case ".git":
			return SafetyGenerated, "builtin_vcs"
		case ".aoci":
			return SafetyRuntime, "builtin_aoci_runtime"
		case ".runtime", ".pm2", "pm2", "pids", "mysql-data", "postgres-data", "postgresql-data", "pgdata", "pg_wal", "pg_xact", "redis-data":
			return SafetyRuntime, "builtin_runtime_directory"
		case ".codegraph":
			// CodeGraph's per-project state (SQLite graph, lock), rewritten by
			// its watcher while an agent works; a tool runtime like .aoci.
			return SafetyRuntime, "builtin_tool_runtime"
		// Only names that never denote source are a built-in rule. backup,
		// build, cache, coverage, dist, target, tmp, uploads, vendor and the
		// like are feature and module names as often as artifact names (#100:
		// src/backup, views/monitor/cache, tests/api/coverage), so they are
		// governed by exclude_dirs, which init writes into the team
		// configuration and a Scope Change can edit. logs and run left the
		// runtime set above for the same reason (#158: internal/logs is a
		// package, cmd/run a command); log, pid and socket files stay
		// excluded by name below, and new repositories exclude root logs/
		// and run/ through exclude_root_dirs.
		case "node_modules", "__pycache__", ".cache", ".next", ".nuxt", ".output", "third-party-dist", "third_party_dist":
			return SafetyGenerated, "builtin_generated_directory"
		}
	}
	if strings.Contains(lower, "/mysql/data/") || strings.Contains(lower, "/postgres/data/") || strings.Contains(lower, "/postgresql/data/") || strings.Contains(lower, "/redis/data/") {
		return SafetyRuntime, "builtin_database_runtime"
	}
	if IsAOCIAtomicArtifactPath(rel) {
		return SafetyRuntime, "builtin_aoci_runtime"
	}
	if sensitiveBase(base, rules) {
		return SafetySensitive, "builtin_sensitive_name"
	}
	if strings.HasSuffix(base, ".log") || strings.HasSuffix(base, ".pid") || strings.HasSuffix(base, ".sock") || strings.HasSuffix(base, ".socket") ||
		base == "dump.rdb" || strings.HasSuffix(base, ".rdb") || strings.HasSuffix(base, ".aof") ||
		base == "ibdata1" || strings.HasSuffix(base, ".ibd") || strings.HasSuffix(base, ".frm") ||
		strings.HasSuffix(base, ".sqlite") || strings.HasSuffix(base, ".sqlite3") || strings.HasSuffix(base, ".db") {
		return SafetyRuntime, "builtin_runtime_file"
	}
	if base == ".gitkeep" || base == ".ds_store" || base == "thumbs.db" || base == "desktop.ini" || strings.HasSuffix(base, ".tmp") || strings.HasSuffix(base, ".swp") || strings.HasSuffix(base, "~") ||
		strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".class") || strings.HasSuffix(base, ".o") || strings.HasSuffix(base, ".dll") || strings.HasSuffix(base, ".dylib") || strings.HasSuffix(base, ".so") || strings.HasSuffix(base, ".exe") {
		return SafetyGenerated, "builtin_generated_file"
	}
	return "", ""
}

// IsAOCIAtomicArtifactPath reports whether rel names a file (not a trailing-slash
// directory) whose exact lowercase base name is one of AOCI's reserved atomic
// staging or CAS exchange filenames at any directory depth:
//   - .aoci-tmp-<digits>[.bak]
//   - .aoci-tmp-<12 lowercase hex>-<digits>[.bak]
//   - .aoci-create-<digits>
//   - <name>.aoci-cas.intent
//   - <name>.aoci-cas.swap
//   - <name>.aoci-cas.swap.capture
//   - <name>.aoci-cas.swap.exchange-backup
//
// Rollback conflict quarantines (<name>.aoci-cas-conflict.*) are intentionally
// not matched so they stay visible for human decision.
func IsAOCIAtomicArtifactPath(rel string) bool {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || strings.HasSuffix(trimmed, "/") || strings.HasSuffix(trimmed, "\\") {
		return false
	}
	clean, ok := safeRelativePath(trimmed)
	if !ok {
		return false
	}
	rawBase := clean
	if i := strings.LastIndex(clean, "/"); i >= 0 {
		rawBase = clean[i+1:]
	}
	return isAOCIAtomicArtifactBase(rawBase)
}

func isAOCIAtomicArtifactBase(rawBase string) bool {
	if strings.HasPrefix(rawBase, ".aoci-tmp-") {
		rest := strings.TrimSuffix(rawBase[len(".aoci-tmp-"):], ".bak")
		if isAllASCIIDigits(rest) {
			return true
		}
		if len(rest) > 13 && rest[12] == '-' && isAllLowerHex(rest[:12]) && isAllASCIIDigits(rest[13:]) {
			return true
		}
		return false
	}
	if strings.HasPrefix(rawBase, ".aoci-create-") {
		return isAllASCIIDigits(rawBase[len(".aoci-create-"):])
	}
	for _, suffix := range []string{
		".aoci-cas.intent",
		".aoci-cas.swap",
		".aoci-cas.swap.capture",
		".aoci-cas.swap.exchange-backup",
	} {
		if len(rawBase) > len(suffix) && strings.HasSuffix(rawBase, suffix) {
			return true
		}
	}
	return false
}

// sensitiveBase classifies a lower-cased file name under the selected rule
// set. v1 is the rc22 rule byte for byte: it is part of every existing
// repository's scope identity, so it never changes; v2 (#148) is the
// superset below.
func sensitiveBase(base string, rules string) bool {
	if NormalizeSensitiveNameRules(rules) == SensitiveNameRulesV2 {
		return sensitiveBaseV2(base)
	}
	return sensitiveBaseV1(base)
}

func sensitiveBaseV1(base string) bool {
	if strings.HasPrefix(base, ".env.") && (strings.HasSuffix(base, ".example") || strings.HasSuffix(base, ".sample") || strings.HasSuffix(base, ".template")) {
		return false
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	if base == ".netrc" || base == ".npmrc" || base == ".pypirc" || base == "credentials" || base == "credentials.json" || base == "credential.json" || strings.HasPrefix(base, "secrets.") {
		return true
	}
	for _, suffix := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return base == "id_rsa" || base == "id_ed25519"
}

// sensitiveNameTemplateSuffixes end a name that is a template of a secret, not
// a secret: prod.env.example documents the shape and carries no value.
var sensitiveNameTemplateSuffixes = []string{".example", ".sample", ".template", ".dist"}

// sensitiveNameDataExtensions are the extensions the keyword rule applies to:
// configuration and data files, where a credential word names the content.
// Source files are left alone (password_hasher.go, tokenizer.py, secret_test.go
// are code), as is any extension outside this set.
var sensitiveNameDataExtensions = map[string]bool{
	"env": true, "yaml": true, "yml": true, "json": true, "toml": true, "ini": true, "cfg": true, "conf": true,
	"config": true, "properties": true, "txt": true, "secret": true, "secrets": true, "xml": true, "csv": true,
	"list": true, "lst": true, "cred": true, "creds": true, "auth": true, "token": true, "tokens": true,
}

// sensitiveNameKeywords are matched as whole words of the base name, split on
// '.', '-' and '_': token.txt and api_token.json match, tokenizer.cfg does not.
var sensitiveNameKeywords = map[string]bool{
	"credential": true, "credentials": true, "secret": true, "secrets": true, "password": true, "passwords": true,
	"passwd": true, "apikey": true, "apikeys": true, "token": true, "tokens": true,
}

// sensitiveBaseV2 is the #148 rule set, evaluated on the lower-cased file
// name only. A name ending in a template suffix is a template whatever
// precedes it (secrets.yaml.example, prod.env.dist), where v1 exempts only
// .env.<name> templates. Otherwise every v1 name is sensitive, and so is:
//   - a name whose dot-separated components after the first include "env"
//     (prod.env, manager-login.env, api.env.local);
//   - a credential keyword as a whole word (credentials, secret, password,
//     passwd, apikey, token, or the pair api-key / api_key) in a name whose
//     extension is a data or configuration extension, or that has no
//     extension.
func sensitiveBaseV2(base string) bool {
	for _, suffix := range sensitiveNameTemplateSuffixes {
		if strings.HasSuffix(base, suffix) {
			return false
		}
	}
	if sensitiveBaseV1(base) {
		return true
	}
	components := strings.Split(base, ".")
	for _, component := range components[1:] {
		if component == "env" {
			return true
		}
	}
	extension := ""
	if len(components) > 1 {
		extension = components[len(components)-1]
	}
	if extension != "" && !sensitiveNameDataExtensions[extension] {
		return false
	}
	words := strings.FieldsFunc(base, func(r rune) bool { return r == '.' || r == '-' || r == '_' })
	for index, word := range words {
		if sensitiveNameKeywords[word] {
			return true
		}
		if word == "api" && index+1 < len(words) && words[index+1] == "key" {
			return true
		}
	}
	return false
}

// SensitiveNameUpgradeCandidates returns, in input order, the paths the V2
// rule set classifies as built-in sensitive while V1 does not. It reads no
// content; doctor uses it to show what a sensitive_name_rules upgrade would
// take out of the index before the operator asks for the Scope Change.
func SensitiveNameUpgradeCandidates(paths []string) []string {
	var result []string
	for _, rel := range paths {
		v1, _ := BuiltInSafetyCategory(rel, SensitiveNameRulesV1)
		v2, _ := BuiltInSafetyCategory(rel, SensitiveNameRulesV2)
		if v1 == "" && v2 == SafetySensitive {
			result = append(result, rel)
		}
	}
	return result
}

func configuredPathExcluded(rel string, opt WalkOptions) bool {
	_, excluded := ConfiguredExclusionSource(rel, opt)
	return excluded
}

// ConfiguredExclusionSource names the project configuration entry that keeps
// rel out: "exclude_root_dirs:<name>" at the repository root,
// "exclude_dirs:<name>" at any depth, or "exclude_files:<pattern>" for a file.
func ConfiguredExclusionSource(rel string, opt WalkOptions) (source string, excluded bool) {
	parts := strings.Split(rel, "/")
	if len(parts) > 1 {
		for _, entry := range opt.ExcludeRootDirs {
			if parts[0] == strings.TrimSpace(entry) {
				return "exclude_root_dirs:" + parts[0], true
			}
		}
	}
	for _, part := range parts[:len(parts)-1] {
		for _, entry := range opt.ExcludeDirs {
			if part == strings.TrimSpace(entry) {
				return "exclude_dirs:" + part, true
			}
		}
	}
	for _, pattern := range opt.ExcludeFiles {
		if MatchExcludePattern(rel, []string{pattern}) {
			return "exclude_files:" + strings.TrimSpace(pattern), true
		}
	}
	return "", false
}

// PathExcludedByConfig reports project policy exclusions without reading the
// target. It is shared by Scope Refresh diagnostics and candidate discovery.
func PathExcludedByConfig(rel string, opt WalkOptions) bool {
	return configuredPathExcluded(rel, opt)
}

func safeRelativePath(value string) (string, bool) {
	value = filepath.ToSlash(strings.TrimSpace(value))
	clean := filepath.ToSlash(filepath.Clean(value))
	return clean, value != "" && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../") && !filepath.IsAbs(value)
}

// safeInventoryRulesIdentity enters every repository's applied Managed Scope
// identity (managedscope.evaluationIdentity), so the built-in rule tokens must
// not move when a built-in rule changes: bumping one turns every existing
// repository into scope_change_required on upgrade (the rc19 axis run that
// tried generated-v4 failed 80 checks). A built-in change is drift the next
// Maintain surfaces as Missing or Orphan Entries, never a policy edit the
// operator must re-approve; the tokens change only with the inventory version.
// SafeInventoryRulesIdentity returns the deterministic hash of the inventory
// filtering and rule-set options without walking the repository tree.
func SafeInventoryRulesIdentity(opt WalkOptions) string {
	return safeInventoryRulesIdentity(opt)
}

func safeInventoryRulesIdentity(opt WalkOptions) string {
	// "sensitive-v1" is the rc22 spelling: an absent sensitive_name_rules keeps it.
	values := []string{SafeInventoryVersion, "sensitive-" + NormalizeSensitiveNameRules(opt.SensitiveNameRules), "runtime-v1", "generated-v3", fmt.Sprint(opt.IncludeIgnoredCandidates)}
	values = append(values, opt.ExcludeDirs...)
	values = append(values, opt.ExcludeFiles...)
	values = append(values, opt.HighRiskOptIn...)
	// An absent field is the exact pre-rc20 identity, including its hash.
	if len(opt.ExcludeRootDirs) > 0 {
		values = append(values, "exclude_root_dirs:v1")
		values = append(values, opt.ExcludeRootDirs...)
	}
	// Likewise absent unless enabled: turning it on changes which paths
	// exist, so it is a governed Scope Change (#107).
	if opt.RecurseSubmodules {
		values = append(values, "recurse_submodules:v1")
	}
	return digestStrings(values)
}

func safeInventorySelectionIdentity(report *SafeInventory) string {
	return ManagedSelectionIdentity(report.Summary.RulesIdentity, report.ManagedCandidates)
}

// ManagedSelectionIdentity derives a scope identity for a consumer-defined
// subset of Safe Inventory candidates. Cognition planning uses this to keep
// formal AOCI assets outside the business-source guard while Baseline scanning
// can continue to use the complete managed candidate set.
func ManagedSelectionIdentity(rulesIdentity string, paths []string) string {
	stable := append([]string{}, paths...)
	sort.Strings(stable)
	values := []string{rulesIdentity}
	values = append(values, stable...)
	return digestStrings(values)
}

func digestStrings(values []string) string {
	hash := sha256.New()
	for _, value := range values {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// parentBoundary reports whether any directory between the root and a path is
// a symbolic link or another object the walk does not descend, caching each
// directory's answer.
type parentBoundary struct {
	root string
	seen map[string]bool
}

func (p parentBoundary) linked(rel string) bool {
	dir := path.Dir(rel)
	if dir == "." || dir == "/" || dir == "" {
		return false
	}
	if value, known := p.seen[dir]; known {
		return value
	}
	value := p.linked(dir)
	if !value {
		full := filepath.Join(p.root, filepath.FromSlash(dir))
		info, err := os.Lstat(full)
		value = err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || unsafePlatformObject(full)
	}
	p.seen[dir] = value
	return value
}

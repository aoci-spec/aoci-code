package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitionbudget"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/hooks"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/mcptools"
	"github.com/aoci-spec/aoci-code/internal/volumegovernance"
	"github.com/aoci-spec/aoci-code/textassets"
)

// GuideFunc assembles the Volumes Guide for one repository. The CLI owns the
// Guide builder; injecting it here keeps ui free of an import cycle and keeps
// the page reading the same Guide the CLI prints.
type GuideFunc func(root string, cfg *config.Config, set *cognition.Set) (any, error)

// Options configure one page process.
type Options struct {
	Roots         []string
	Discover      bool
	Host          string
	Port          int
	Locale        string
	BinaryVersion string
	Guide         GuideFunc
	RegistryDir   string
}

// AssetInfo describes one formal cognition asset as the page shows it.
type AssetInfo struct {
	Path    string `json:"path"`
	State   string `json:"state"`
	SHA256  string `json:"sha256,omitempty"`
	Bytes   int    `json:"bytes"`
	Lines   int    `json:"lines"`
	Objects int    `json:"objects"`
}

// Suggestion is one next step the page offers: a command to run, a prompt to
// send to an agent, or a note. Labels are localized server-side.
type Suggestion struct {
	Label   string `json:"label"`
	Command string `json:"command,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
	Note    string `json:"note,omitempty"`
}

// Snapshot is the complete read-only picture of one repository.
type Snapshot struct {
	Root              string                      `json:"root"`
	Name              string                      `json:"name"`
	GeneratedAt       string                      `json:"generated_at"`
	BinaryVersion     string                      `json:"binary_version"`
	Layout            string                      `json:"layout,omitempty"`
	Error             string                      `json:"error,omitempty"`
	CompositeIdentity string                      `json:"composite_identity,omitempty"`
	Facts             *volumegovernance.Facts     `json:"facts,omitempty"`
	Assets            map[string]AssetInfo        `json:"assets,omitempty"`
	RootText          string                      `json:"root_text,omitempty"`
	MetaText          string                      `json:"meta_text,omitempty"`
	ProjectSummary    string                      `json:"project_summary,omitempty"`
	GlobalInvariants  string                      `json:"global_invariants,omitempty"`
	OverviewText      string                      `json:"-"`
	ChunkPlan         *mcptools.OverviewChunkPlan `json:"chunk_plan,omitempty"`
	Guide             any                         `json:"guide,omitempty"`
	Integrations      map[string]bool             `json:"integrations"`
	Running           []Instance                  `json:"running"`
	Coverage          *Coverage                   `json:"coverage,omitempty"`
	Suggestions       map[string][]Suggestion     `json:"suggestions"`
	volumeBytes       map[string][]byte
}

// buildSnapshot reads the repository exactly as the read-only CLI commands do:
// configuration, the cognition set, the shared governance facts, and the
// Guide. It takes no lock and writes nothing, so it may run beside a live MCP
// server at any time.
func buildSnapshot(root string, options Options, running []Instance) (Snapshot, []EntryView) {
	return buildSnapshotWithStats(root, options, running, nil)
}

func buildSnapshotWithStats(root string, options Options, running []Instance, sourceStats map[string]sourceStatEntry) (Snapshot, []EntryView) {
	snapshot := Snapshot{Root: root, Name: filepath.Base(root), GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		BinaryVersion: options.BinaryVersion, Integrations: map[string]bool{}, Running: running, Suggestions: map[string][]Suggestion{}}
	snapshot.Integrations = map[string]bool{
		"claude_mcp": hooks.IsClaudeMCPInstalled(root), "claude_hook": hooks.IsClaudeHookInstalled(root),
		"codex_mcp": hooks.IsCodexMCPInstalled(root), "opencode_mcp": hooks.IsOpenCodeMCPInstalled(root),
		// Qoder CLI reads the same project .mcp.json Claude Code does, so its
		// row shares the Claude Code check, as the doctor row does.
		"qoder_mcp":       hooks.IsClaudeMCPInstalled(root),
		"antigravity_mcp": hooks.IsAntigravityMCPInstalled(root),
		"agents_block":    hooks.IsAgentsBlockPresent(root),
	}
	// The viewer observes; it must not record a legacy Locale upgrade in this
	// or any discovered repository.
	cfg, err := config.LoadReadOnly(root)
	if err != nil {
		snapshot.Error = "config_unavailable: " + err.Error()
		return snapshot, nil
	}
	set, err := cognition.Load(root, cfg.IndexPath)
	if err != nil {
		snapshot.Error = "cognition_unavailable: " + err.Error()
		if set != nil {
			snapshot.Layout = set.LayoutMode
		}
		return snapshot, nil
	}
	snapshot.Layout = set.LayoutMode
	snapshot.CompositeIdentity = set.CompositeIdentity
	if set.LayoutMode != cognition.LayoutVolumesV1 {
		snapshot.Error = "layout_not_volumes_v1"
		return snapshot, nil
	}
	snapshot.RootText = string(set.Root.Raw)
	snapshot.MetaText = string(set.Meta.Raw)
	snapshot.ProjectSummary, snapshot.GlobalInvariants = extractRootOverview(set.Root.Raw)
	snapshot.Assets = map[string]AssetInfo{"root": assetInfo(set.Root), "meta": assetInfo(set.Meta)}
	snapshot.volumeBytes = map[string][]byte{}
	for _, id := range []string{cognition.ScopeCode, cognition.ScopeDatabase} {
		if asset := set.Volumes[id]; asset != nil {
			snapshot.Assets[id] = assetInfo(*asset)
			snapshot.volumeBytes[id] = asset.Raw
		}
	}
	facts, err := volumegovernance.Assess(root, cfg, set)
	if err != nil {
		snapshot.Error = "governance_unavailable: " + err.Error()
		return snapshot, entryViews(set)
	}
	snapshot.Facts = facts
	if plan, planErr := mcptools.PlanOverviewChunks(root, set, cognition.ScopeAll, cfg.OverviewDelivery.ChunkTokens); planErr == nil {
		snapshot.ChunkPlan = &plan
	}
	if body, bodyErr := mcptools.OverviewBody(set, cognition.ScopeAll); bodyErr == nil {
		snapshot.OverviewText = body
	}
	if options.Guide != nil {
		if guide, guideErr := options.Guide(root, cfg, set); guideErr == nil {
			snapshot.Guide = guide
		}
	}
	indexTokens := facts.Budget.WholeIndexTokens
	if snapshot.ChunkPlan != nil && snapshot.ChunkPlan.EstimatedTokens > 0 {
		indexTokens = snapshot.ChunkPlan.EstimatedTokens
	}
	snapshot.Coverage = measureCoverage(root, set, facts, indexTokens, sourceStats)
	// Every official locale gets its own suggestion set so the page can switch
	// language without a round trip; the server's locale is only the default.
	snapshot.Suggestions = map[string][]Suggestion{}
	for _, locale := range pageLocales() {
		snapshot.Suggestions[locale] = suggestions(locale, facts, snapshot.Guide)
	}
	return snapshot, entryViews(set)
}

// pageLocales lists the locales the page ships. Every official locale carries
// the complete catalog, so a missing one would blank a live panel.
func pageLocales() []string {
	if manifest, err := textassets.ReadManifest(); err == nil && len(manifest.OfficialLocales) > 0 {
		return manifest.OfficialLocales
	}
	return []string{textassets.DefaultLocale}
}

// Coverage measures the source the Code Volume stands for: each Code object's
// file on disk, lines counted, budget tokens (UTF-8 bytes / 3) preserved for
// governance alignment, and language-aware BPE token estimates computed on the
// same footing for both source and Code Volume so cross-language indexes do not
// distort the token compression ratio.
type Coverage struct {
	Files              int     `json:"files"`
	Lines              int     `json:"lines"`
	Bytes              int     `json:"bytes"`
	EstimatedTokens    int     `json:"estimated_tokens"`
	EstimatedBPETokens int     `json:"estimated_bpe_tokens"`
	Unreadable         int     `json:"unreadable"`
	ObserveFiles       int     `json:"observe_files"`
	IndexTokens        int     `json:"index_tokens"`
	IndexBPETokens     int     `json:"index_bpe_tokens"`
	CodeIndexObjects   int     `json:"code_index_objects"`
	CodeIndexLines     int     `json:"code_index_lines"`
	CodeIndexBytes     int     `json:"code_index_bytes"`
	CodeIndexTokens    int     `json:"code_index_tokens"`
	CodeIndexBPETokens int     `json:"code_index_bpe_tokens"`
	TotalIndexLines    int     `json:"total_index_lines"`
	TotalIndexBytes    int     `json:"total_index_bytes"`
	Ratio              float64 `json:"ratio"`
	TokenRatio         float64 `json:"token_ratio"`
	LineRatio          float64 `json:"line_ratio"`
	EntryLineRatio     float64 `json:"entry_line_ratio"`
}

const sourceStatRacyWindow = 2 * time.Second

// measureCoverage reads only: it stats and streams each indexed source, reusing
// in-memory per-file stats when size and mtime remain unchanged past the racy
// window. A file that cannot be read is counted as unreadable rather than
// guessed, so the published line count is never larger than what was measured.
func measureCoverage(root string, set *cognition.Set, facts *volumegovernance.Facts, indexTokens int, sourceStats map[string]sourceStatEntry) *Coverage {
	asset := set.Volumes[cognition.ScopeCode]
	if asset == nil {
		return nil
	}
	codeInfo := assetInfo(*asset)
	cov := &Coverage{
		IndexTokens:        indexTokens,
		CodeIndexObjects:   codeInfo.Objects,
		CodeIndexLines:     codeInfo.Lines,
		CodeIndexBytes:     codeInfo.Bytes,
		CodeIndexTokens:    cognitionbudget.EstimateTokensOfSize(codeInfo.Bytes),
		CodeIndexBPETokens: estimateBPETokens(asset.Raw),
	}
	if facts != nil {
		cov.ObserveFiles = facts.ManagedScope.ObserveCount
	}
	for _, formal := range []*cognition.Asset{&set.Root, &set.Meta, set.Volumes[cognition.ScopeCode], set.Volumes[cognition.ScopeDatabase]} {
		if formal == nil || len(formal.Raw) == 0 {
			continue
		}
		info := assetInfo(*formal)
		cov.TotalIndexLines += info.Lines
		cov.TotalIndexBytes += info.Bytes
		cov.IndexBPETokens += estimateBPETokens(formal.Raw)
	}
	now := time.Now()
	dirOK := map[string]bool{}
	seen := make(map[string]struct{}, len(asset.Objects))
	for _, object := range asset.Objects {
		rel := strings.TrimPrefix(object.CanonicalRef, "code:")
		seen[rel] = struct{}{}
		lines, size, bpeTokens, err := measureSourceFileInRoot(root, rel, dirOK, sourceStats, now)
		if err != nil {
			cov.Unreadable++
			continue
		}
		cov.Files++
		cov.Lines += lines
		cov.Bytes += int(size)
		cov.EstimatedBPETokens += bpeTokens
	}
	for rel := range sourceStats {
		if _, ok := seen[rel]; !ok {
			delete(sourceStats, rel)
		}
	}
	cov.EstimatedTokens = cognitionbudget.EstimateTokensOfSize(cov.Bytes)
	cov.Ratio = roundOneDecimal(cov.EstimatedTokens, indexTokens)
	cov.TokenRatio = roundOneDecimal(cov.EstimatedBPETokens, cov.CodeIndexBPETokens)
	cov.LineRatio = roundOneDecimal(cov.Lines, cov.CodeIndexLines)
	cov.EntryLineRatio = roundOneDecimal(cov.Lines, cov.CodeIndexObjects)
	return cov
}

func roundOneDecimal(numerator, denominator int) float64 {
	if numerator <= 0 || denominator <= 0 {
		return 0
	}
	return float64(int(float64(numerator)/float64(denominator)*10+0.5)) / 10
}

// estimateBPETokens provides a deterministic, zero-dependency language-aware
// token approximation (ASCII ~4 bytes/token, non-ASCII UTF-8 rune ~1.1 tokens),
// closely tracking modern BPE tokenizers across English code and CJK prose.
func estimateBPETokens(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	var asciiBytes, nonASCIIRunes int
	for _, b := range data {
		if b < 0x80 {
			asciiBytes++
		} else if b&0xC0 == 0xC0 {
			nonASCIIRunes++
		}
	}
	tokens := (asciiBytes+2)/4 + (nonASCIIRunes*11+5)/10
	if tokens == 0 {
		return 1
	}
	return tokens
}

func countLinesAndBPETokens(r io.Reader) (int, int64, int, error) {
	var buf [32 * 1024]byte
	var lines int
	var totalBytes int64
	var asciiBytes, nonASCIIRunes int64
	var lastByte byte
	for {
		n, err := r.Read(buf[:])
		if n > 0 {
			chunk := buf[:n]
			totalBytes += int64(n)
			lastByte = chunk[n-1]
			for _, b := range chunk {
				if b == '\n' {
					lines++
				}
				if b < 0x80 {
					asciiBytes++
				} else if b&0xC0 == 0xC0 {
					nonASCIIRunes++
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, 0, 0, err
		}
	}
	if totalBytes > 0 && lastByte != '\n' {
		lines++
	}
	tokens := int((asciiBytes+2)/4 + (nonASCIIRunes*11+5)/10)
	if totalBytes > 0 && tokens == 0 {
		tokens = 1
	}
	return lines, totalBytes, tokens, nil
}

func measureSourceFileInRoot(root, rel string, dirOK map[string]bool, sourceStats map[string]sourceStatEntry, now time.Time) (int, int64, int, error) {
	cleanRel, err := fs.NormalizeRelPath(rel)
	if err != nil {
		return 0, 0, 0, err
	}
	if sourceStats != nil {
		dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(cleanRel)))
		ok, checked := dirOK[dir]
		if !checked {
			ok = dir == "." || fs.CheckDirInRoot(root, dir) == nil
			dirOK[dir] = ok
		}
		if ok {
			if cached, found := sourceStats[rel]; found {
				if info, statErr := os.Lstat(filepath.Join(root, filepath.FromSlash(cleanRel))); statErr == nil &&
					info.Mode().IsRegular() &&
					info.Size() == cached.size &&
					info.ModTime().UnixNano() == cached.mtimeNS &&
					now.Sub(info.ModTime()) >= sourceStatRacyWindow &&
					cached.checkedAt.Sub(info.ModTime()) >= sourceStatRacyWindow {
					return cached.lines, cached.size, cached.bpeTokens, nil
				}
			}
		}
	}
	file, info, err := fs.OpenRegularFileInRoot(root, cleanRel)
	if err != nil {
		return 0, 0, 0, err
	}
	defer file.Close()
	lines, size, bpeTokens, err := countLinesAndBPETokens(file)
	if err != nil {
		return 0, 0, 0, err
	}
	if sourceStats != nil && info != nil && info.Mode().IsRegular() {
		sourceStats[rel] = sourceStatEntry{
			size:      size,
			mtimeNS:   info.ModTime().UnixNano(),
			lines:     lines,
			bpeTokens: bpeTokens,
			checkedAt: now,
		}
	}
	return lines, size, bpeTokens, nil
}

func extractRootOverview(raw []byte) (project, invariants string) {
	text := strings.TrimPrefix(string(raw), "\ufeff")
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if val, ok := strings.CutPrefix(line, "#Project:"); ok {
			val = strings.TrimSpace(val)
			if val != "" && val != "-" {
				project = val
			}
		} else if val, ok := strings.CutPrefix(line, "#Global-Invariants:"); ok {
			val = strings.TrimSpace(val)
			if val != "" && val != "-" {
				invariants = val
			}
		}
	}
	return project, invariants
}

func assetInfo(asset cognition.Asset) AssetInfo {
	info := AssetInfo{Path: asset.Descriptor.Path, State: asset.State, SHA256: asset.SHA256,
		Bytes: len(asset.Raw), Objects: asset.ObjectCount}
	if len(asset.Raw) > 0 {
		info.Lines = bytes.Count(asset.Raw, []byte{'\n'})
		if asset.Raw[len(asset.Raw)-1] != '\n' {
			info.Lines++
		}
	}
	return info
}

func message(locale, key string, args ...any) string {
	text, err := textassets.Message(locale, key, args...)
	if err != nil {
		return key
	}
	return text
}

// suggestions turns the governance result into the next step a user can
// take. Commands come from the Guide, which already carries the runtime-bound
// absolute spellings; prompts are the same three the README publishes.
func suggestions(locale string, facts *volumegovernance.Facts, guide any) []Suggestion {
	list := []Suggestion{}
	commands, stop, batch := guideProjection(guide)
	switch {
	case facts.RecoveryPending:
		list = append(list, Suggestion{Label: message(locale, "ui.suggest.recovery"), Note: stop["safe_next_action"]})
	case facts.Result == volumegovernance.ResultBlocked:
		for _, key := range []string{"scan", "scope_status", "scope_acknowledge", "scope_budget"} {
			if command := commands[key]; command != "" {
				list = append(list, Suggestion{Label: message(locale, "ui.suggest.blocked"), Command: command})
			}
		}
		if stop["safe_next_action"] != "" {
			list = append(list, Suggestion{Label: message(locale, "ui.suggest.blocked"), Note: stop["safe_next_action"]})
		}
	case facts.Result == volumegovernance.ResultEvidenceRequired:
		if facts.AutoBootstrapDatabaseOnMaintain() {
			list = append(list, Suggestion{Label: message(locale, "ui.suggest.build_index"), Prompt: message(locale, "ui.prompt.build_index")})
			break
		}
		bootstrap, sources := facts.DatabaseEvidenceRemediation()
		if bootstrap {
			command := commands["database_bootstrap"]
			if command == "" {
				command = "aoci " + machinecontract.RemediationCommandDatabaseBootstrap
			}
			list = append(list, Suggestion{Label: message(locale, "cli.short.database_cognition_bootstrap"), Command: command})
			break
		}
		// The snapshot prints the accept command with the digest it binds
		// filled in, so the page suggests the snapshot alone rather than an
		// accept command with a {snapshot_sha} the person cannot fill.
		// Guide binds the executable and --repo before the machine command
		// suffix. Only that suffix contains a source placeholder to fill.
		const suffix = " " + machinecontract.RemediationCommandDatabaseSnapshot
		prefix, ok := strings.CutSuffix(commands["database_snapshot"], suffix)
		if !ok {
			prefix = "aoci"
		}
		for _, source := range sources {
			list = append(list, Suggestion{Label: message(locale, "ui.suggest.evidence"),
				Command: prefix + strings.Replace(suffix, "{source}", source, 1)})
		}
	case facts.Result == volumegovernance.ResultAuthoringRequired:
		note := ""
		if batch != nil {
			note = message(locale, "ui.suggest.batch", batch.Included, batch.TotalTargets, batch.Remaining)
		}
		list = append(list, Suggestion{Label: message(locale, "ui.suggest.build_index"), Prompt: message(locale, "ui.prompt.build_index"), Note: note})
	}
	if facts.DatabaseCognition.ConfiguredSources == 0 {
		list = append(list, Suggestion{Label: message(locale, "ui.suggest.database"), Prompt: message(locale, "ui.prompt.database")})
	}
	list = append(list, Suggestion{Label: message(locale, "ui.suggest.recall"), Prompt: message(locale, "ui.prompt.recall")})
	return list
}

type guideBatch struct {
	TotalTargets int `json:"total_targets"`
	Included     int `json:"included"`
	Remaining    int `json:"remaining"`
}

// guideProjection reads the few Guide fields the page acts on through JSON,
// so ui depends on the Guide's public shape rather than on the CLI's types.
func guideProjection(guide any) (commands map[string]string, stop map[string]string, batch *guideBatch) {
	commands, stop = map[string]string{}, map[string]string{}
	if guide == nil {
		return commands, stop, nil
	}
	raw, err := json.Marshal(guide)
	if err != nil {
		return commands, stop, nil
	}
	var projected struct {
		Commands       map[string]string `json:"commands"`
		Stop           map[string]string `json:"stop"`
		AuthoringBatch *guideBatch       `json:"authoring_batch"`
	}
	if err := json.Unmarshal(raw, &projected); err != nil {
		return commands, stop, nil
	}
	if projected.Commands != nil {
		commands = projected.Commands
	}
	if projected.Stop != nil {
		stop = projected.Stop
	}
	return commands, stop, projected.AuthoringBatch
}

// String renders a one-line summary for logs and tests.
func (s Snapshot) String() string {
	if s.Error != "" {
		return fmt.Sprintf("%s: %s", s.Root, s.Error)
	}
	return fmt.Sprintf("%s: %s aligned=%v", s.Root, s.Facts.Result, s.Facts.GovernanceAligned)
}

// entryViews projects every Code and Database object into the table shape.
func entryViews(set *cognition.Set) []EntryView {
	views := []EntryView{}
	for _, id := range set.DeclaredOrder {
		asset := set.Volumes[id]
		if asset == nil {
			continue
		}
		for _, object := range asset.Objects {
			view := EntryView{Path: strings.TrimPrefix(object.CanonicalRef, "code:"), Kind: object.Kind, Section: object.SourceSection}
			if entry := object.Entry; entry != nil {
				view.Tag, view.F, view.R, view.A, view.S = entry.TagsRaw, entry.F, entry.R, entry.Api, entry.S
				view.C, view.E = entry.TagsParsed["C"], entry.TagsParsed["E"]
			}
			views = append(views, view)
		}
	}
	return views
}

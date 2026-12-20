package index

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// BatchEditor applies a sequence of path-bound Entry inserts, replacements,
// and removals over one parsed Document without re-parsing or re-joining the
// whole index on each operation. Its output is byte-for-byte identical to
// running DropSupersededCopies + InsertEntry / ReplaceEntryForPath /
// RemoveEntryForPath in order.
type BatchEditor struct {
	repoRoot         string
	origText         string
	lines            []string
	eol              string
	trailingNL       bool
	doc              *Document
	sectionByRelDir  map[string]*Section
	entriesByPath    map[string][]*Entry
	entriesByTrimmed map[string][]*Entry
	rawLineCounts    map[string]int
	mutated          bool
}

// NewBatchEditor parses text once and builds O(1) lookup tables for path-bound
// edits. No bytes are changed until a mutating method succeeds.
func NewBatchEditor(text, repoRoot string) *BatchEditor {
	lines, eol, trailingNL := splitPreserve(text)
	doc, _ := Parse(strings.Join(lines, "\n"))
	ResolveRelPaths(doc, repoRoot)
	ed := &BatchEditor{
		repoRoot:   repoRoot,
		origText:   text,
		lines:      lines,
		eol:        eol,
		trailingNL: trailingNL,
		doc:        doc,
	}
	ed.rebuildIndexes()
	return ed
}

// Text returns the current whole index text, preserving original line endings
// and trailing-newline shape.
func (ed *BatchEditor) Text() string {
	if !ed.mutated {
		return ed.origText
	}
	return joinPreserve(ed.lines, ed.eol, ed.trailingNL)
}

// FindEntry looks up the first formal Entry matching relPath in O(1) time,
// equivalent to FindEntry(doc, relPath).
func (ed *BatchEditor) FindEntry(relPath string) *Entry {
	want := strings.ReplaceAll(relPath, "\\", "/")
	if list := ed.entriesByPath[want]; len(list) > 0 {
		return list[0]
	}
	return nil
}

func (ed *BatchEditor) rebuildIndexes() {
	ed.sectionByRelDir = make(map[string]*Section, len(ed.doc.Sections))
	ed.entriesByPath = make(map[string][]*Entry)
	ed.entriesByTrimmed = make(map[string][]*Entry)
	ed.rawLineCounts = make(map[string]int, len(ed.lines))
	for _, line := range ed.lines {
		ed.rawLineCounts[strings.TrimSpace(line)]++
	}
	rels := resolveSectionRels(ed.doc, ed.repoRoot)
	for _, sec := range ed.doc.Sections {
		if secRel, ok := rels[sec]; ok {
			if _, exists := ed.sectionByRelDir[secRel]; !exists {
				ed.sectionByRelDir[secRel] = sec
			}
		}
		for _, entry := range sec.Entries {
			if entry.RelPath != "" {
				ed.entriesByPath[entry.RelPath] = append(ed.entriesByPath[entry.RelPath], entry)
			}
			trimmed := strings.TrimSpace(entry.FullLine)
			ed.entriesByTrimmed[trimmed] = append(ed.entriesByTrimmed[trimmed], entry)
		}
	}
}

func (ed *BatchEditor) dropSupersededIfNeeded() (restore func()) {
	if len(ed.doc.SupersededLines) == 0 {
		return func() {}
	}
	origLines := append([]string(nil), ed.lines...)
	origMutated := ed.mutated
	drop := make(map[int]bool, len(ed.doc.SupersededLines))
	for _, lineNo := range ed.doc.SupersededLines {
		drop[lineNo-1] = true
	}
	kept := make([]string, 0, len(ed.lines))
	for pos, line := range ed.lines {
		if !drop[pos] {
			kept = append(kept, line)
		}
	}
	ed.lines = kept
	ed.doc, _ = Parse(strings.Join(ed.lines, "\n"))
	ResolveRelPaths(ed.doc, ed.repoRoot)
	ed.rebuildIndexes()
	ed.mutated = true
	return func() {
		ed.lines = origLines
		ed.doc, _ = Parse(strings.Join(ed.lines, "\n"))
		ResolveRelPaths(ed.doc, ed.repoRoot)
		ed.rebuildIndexes()
		ed.mutated = origMutated
	}
}

func (ed *BatchEditor) shiftLineNumbersAfter(afterLine1Based, delta int) {
	if delta == 0 {
		return
	}
	for _, sec := range ed.doc.Sections {
		if sec.StartLine > afterLine1Based {
			sec.StartLine += delta
		}
		for _, entry := range sec.Entries {
			if entry.LineNo > afterLine1Based {
				entry.LineNo += delta
			}
		}
	}
}

func removeEntryPtr(list []*Entry, target *Entry) []*Entry {
	for i, item := range list {
		if item == target {
			copy(list[i:], list[i+1:])
			return list[:len(list)-1]
		}
	}
	return list
}

// ReplaceForPath replaces the unique formal Entry at relPath matching oldLine
// with newLine, enforcing the same safety checks as ReplaceEntryForPath.
func (ed *BatchEditor) ReplaceForPath(relPath, oldLine, newLine string) (retErr error) {
	if strings.Contains(newLine, "\n") || strings.Contains(newLine, "\r") {
		return errors.New("新条目必须为单行")
	}
	restore := ed.dropSupersededIfNeeded()
	defer func() {
		if retErr != nil {
			restore()
		}
	}()
	normRel := strings.ReplaceAll(relPath, "\\", "/")
	wantOld := strings.TrimSpace(oldLine)

	allOldEntries := ed.entriesByTrimmed[wantOld]
	seenOldPaths := make(map[string]struct{}, len(allOldEntries))
	for _, entry := range allOldEntries {
		if entry.RelPath == "" {
			return fmt.Errorf("旧条目正文存在无法解析路径的副本: 拒绝替换%s", relPath)
		}
		if _, duplicatePath := seenOldPaths[entry.RelPath]; duplicatePath {
			return fmt.Errorf("旧条目在路径%s重复: 拒绝替换", entry.RelPath)
		}
		seenOldPaths[entry.RelPath] = struct{}{}
	}
	rawOldCount := ed.rawLineCounts[wantOld]
	if rawOldCount != len(allOldEntries) {
		return fmt.Errorf("旧条目正文有%d处但仅%d处属于可解析正式Entry: 拒绝替换", rawOldCount, len(allOldEntries))
	}

	matches := ed.entriesByPath[normRel]
	if len(matches) != 1 {
		return fmt.Errorf("路径%s对应 %d 条正式Entry: 拒绝猜测替换", relPath, len(matches))
	}
	target := matches[0]
	if strings.TrimSpace(target.FullLine) != wantOld {
		return fmt.Errorf("路径%s的旧条目已变化: 拒绝应用陈旧候选", relPath)
	}
	position := target.LineNo - 1
	if position < 0 || position >= len(ed.lines) || strings.TrimSpace(ed.lines[position]) != wantOld {
		return fmt.Errorf("路径%s的Entry行号与正文不一致: 拒绝替换", relPath)
	}

	newTrimmed := strings.TrimSpace(newLine)
	ed.lines[position] = newLine
	ed.rawLineCounts[wantOld]--
	if ed.rawLineCounts[wantOld] <= 0 {
		delete(ed.rawLineCounts, wantOld)
	}
	ed.rawLineCounts[newTrimmed]++

	ed.entriesByTrimmed[wantOld] = removeEntryPtr(ed.entriesByTrimmed[wantOld], target)
	if len(ed.entriesByTrimmed[wantOld]) == 0 {
		delete(ed.entriesByTrimmed, wantOld)
	}
	if parsed, ok := ParseEntryLine(newLine, target.LineNo); ok {
		parsed.RelPath = target.RelPath
		*target = *parsed
		ed.entriesByTrimmed[newTrimmed] = append(ed.entriesByTrimmed[newTrimmed], target)
	} else {
		// T2-12: Replacing an Entry with a non-Entry line removes it from the
		// parsed Entry universe; re-parse and rebuild lookup indexes to match Parse(Text()).
		ed.doc, _ = Parse(ed.Text())
		ResolveRelPaths(ed.doc, ed.repoRoot)
		ed.rebuildIndexes()
	}
	ed.mutated = true
	return nil
}

// Insert places newLine into the owning directory section (or appends a new
// directory section) with identical placement and validation to InsertEntry.
func (ed *BatchEditor) Insert(relPath, newLine string) (retErr error) {
	if strings.Contains(newLine, "\n") || strings.Contains(newLine, "\r") {
		return errors.New("新条目必须为单行")
	}
	restore := ed.dropSupersededIfNeeded()
	defer func() {
		if retErr != nil {
			restore()
		}
	}()
	normRel := strings.ReplaceAll(relPath, "\\", "/")
	relDir := path.Dir(normRel)
	if relDir == "." {
		relDir = ""
	}
	sec := ed.sectionByRelDir[relDir]
	if sec != nil {
		insertAfter := sec.StartLine
		entryInsertPos := len(sec.Entries)
		if n := len(sec.Entries); n > 0 {
			insertAfter = sec.Entries[n-1].LineNo
			for i, existing := range sec.Entries {
				if existing.RelPath != "" && existing.RelPath > normRel {
					insertAfter = existing.LineNo - 1
					entryInsertPos = i
					break
				}
			}
		}
		idx := insertAfter
		if idx > len(ed.lines) {
			idx = len(ed.lines)
		}
		ed.lines = append(ed.lines, "")
		copy(ed.lines[idx+1:], ed.lines[idx:])
		ed.lines[idx] = newLine
		ed.shiftLineNumbersAfter(idx, 1)

		lineNo := idx + 1
		newTrimmed := strings.TrimSpace(newLine)
		ed.rawLineCounts[newTrimmed]++
		if parsed, ok := ParseEntryLine(newLine, lineNo); ok {
			if strings.HasPrefix(newTrimmed, "#") && len(ed.entriesByPath[normRel]) > 0 {
				// Inserting a duplicate #-named Entry supersedes the earlier
				// copy under Parse; re-parse once so SupersededLines matches
				// sequential DropSupersededCopies + InsertEntry byte-for-byte.
				ed.doc, _ = Parse(strings.Join(ed.lines, "\n"))
				ResolveRelPaths(ed.doc, ed.repoRoot)
				ed.rebuildIndexes()
			} else {
				parsed.RelPath = normRel
				sec.Entries = append(sec.Entries, nil)
				copy(sec.Entries[entryInsertPos+1:], sec.Entries[entryInsertPos:])
				sec.Entries[entryInsertPos] = parsed
				ed.entriesByPath[normRel] = append(ed.entriesByPath[normRel], parsed)
				ed.entriesByTrimmed[newTrimmed] = append(ed.entriesByTrimmed[newTrimmed], parsed)
			}
		}
		ed.mutated = true
		return nil
	}

	headers, planErr := planNewSection(ed.doc, ed.repoRoot, relPath)
	if planErr != nil {
		return planErr
	}
	idx := appendIndexForNewSection(ed.lines, ed.doc)
	addedCount := 2*len(headers) + 1
	inserted := make([]string, 0, addedCount)
	for _, header := range headers {
		inserted = append(inserted, "", header)
	}
	inserted = append(inserted, newLine)

	out := make([]string, len(ed.lines)+addedCount)
	copy(out[:idx], ed.lines[:idx])
	copy(out[idx:idx+addedCount], inserted)
	copy(out[idx+addedCount:], ed.lines[idx:])
	ed.lines = out
	ed.shiftLineNumbersAfter(idx, addedCount)

	for _, line := range inserted {
		ed.rawLineCounts[strings.TrimSpace(line)]++
	}
	var lastSection *Section
	for i, header := range headers {
		_, legacyPath, absPath, _ := matchDirHeader(header)
		lastSection = &Section{
			StartLine:     idx + 2*i + 2,
			AbsPath:       absPath,
			LegacyAbsPath: legacyPath,
		}
		ed.doc.Sections = append(ed.doc.Sections, lastSection)
	}
	entryLineNo := idx + addedCount
	if parsed, ok := ParseEntryLine(newLine, entryLineNo); ok && lastSection != nil {
		parsed.RelPath = normRel
		lastSection.Entries = append(lastSection.Entries, parsed)
		ed.entriesByPath[normRel] = append(ed.entriesByPath[normRel], parsed)
		newTrimmed := strings.TrimSpace(newLine)
		ed.entriesByTrimmed[newTrimmed] = append(ed.entriesByTrimmed[newTrimmed], parsed)
	}
	ResolveRelPaths(ed.doc, ed.repoRoot)
	ed.rebuildIndexes()
	ed.mutated = true
	return nil
}

// RemoveForPath deletes the unique formal Entry at relPath matching oldLine
// and prunes any purely empty non-anchoring directory sections, matching
// RemoveEntryForPath.
func (ed *BatchEditor) RemoveForPath(relPath, oldLine string) (retErr error) {
	want := strings.TrimSpace(oldLine)
	if want == "" || strings.ContainsAny(want, "\r\n") {
		return errors.New("删除目标须为非空单行条目")
	}
	restore := ed.dropSupersededIfNeeded()
	defer func() {
		if retErr != nil {
			restore()
		}
	}()
	normRel := strings.ReplaceAll(relPath, "\\", "/")
	matches := ed.entriesByPath[normRel]
	if len(matches) > 1 {
		return fmt.Errorf("路径 %s 对应多个条目,拒绝删除", relPath)
	}
	if len(matches) == 0 {
		return fmt.Errorf("路径 %s 未找到目标条目", relPath)
	}
	target := matches[0]
	if strings.TrimSpace(target.FullLine) != want {
		return fmt.Errorf("路径 %s 的目标条目已变化", relPath)
	}
	lineIndex := target.LineNo - 1
	if lineIndex < 0 || lineIndex >= len(ed.lines) || strings.TrimSpace(ed.lines[lineIndex]) != want {
		return fmt.Errorf("路径 %s 的条目坐标无效", relPath)
	}

	delete(ed.entriesByPath, normRel)
	ed.entriesByTrimmed[want] = removeEntryPtr(ed.entriesByTrimmed[want], target)
	if len(ed.entriesByTrimmed[want]) == 0 {
		delete(ed.entriesByTrimmed, want)
	}
	ed.rawLineCounts[want]--
	if ed.rawLineCounts[want] <= 0 {
		delete(ed.rawLineCounts, want)
	}
	for _, sec := range ed.doc.Sections {
		sec.Entries = removeEntryPtr(sec.Entries, target)
	}

	copy(ed.lines[lineIndex:], ed.lines[lineIndex+1:])
	ed.lines = ed.lines[:len(ed.lines)-1]
	ed.shiftLineNumbersAfter(lineIndex+1, -1)

	ed.pruneEmptySections()
	ed.mutated = true
	return nil
}

func (ed *BatchEditor) pruneEmptySections() {
	if len(ed.doc.Sections) == 0 {
		return
	}
	removeLine := make([]bool, len(ed.lines))
	removedSec := make([]bool, len(ed.doc.Sections))
	prunedAny := false
	for sectionIndex, section := range ed.doc.Sections {
		if section.AbsPath == "" || len(section.Entries) != 0 {
			continue
		}
		if anchorsOtherSections(ed.doc, section) {
			continue
		}
		start := section.StartLine - 1
		end := len(ed.lines)
		if sectionIndex+1 < len(ed.doc.Sections) {
			end = ed.doc.Sections[sectionIndex+1].StartLine - 1
		}
		if start < 0 || start >= len(ed.lines) {
			continue
		}
		if end > len(ed.lines) {
			end = len(ed.lines)
		}
		pureEmpty := true
		for lineIndex := start + 1; lineIndex < end; lineIndex++ {
			trimmed := strings.TrimSpace(ed.lines[lineIndex])
			if trimmed != "" && !IsSectionCommentLine(ed.lines[lineIndex]) {
				pureEmpty = false
				break
			}
		}
		if !pureEmpty {
			continue
		}
		prunedAny = true
		removedSec[sectionIndex] = true
		for lineIndex := start; lineIndex < end; lineIndex++ {
			removeLine[lineIndex] = true
		}
	}
	if !prunedAny {
		return
	}
	// Compute cumulative line shifts so every surviving section and entry keeps
	// its exact 1-based line coordinate without re-parsing the file.
	removedBefore := make([]int, len(ed.lines)+1)
	keptLines := make([]string, 0, len(ed.lines))
	removedSoFar := 0
	for i, line := range ed.lines {
		removedBefore[i] = removedSoFar
		if removeLine[i] {
			removedSoFar++
			trimmed := strings.TrimSpace(line)
			ed.rawLineCounts[trimmed]--
			if ed.rawLineCounts[trimmed] <= 0 {
				delete(ed.rawLineCounts, trimmed)
			}
			continue
		}
		keptLines = append(keptLines, line)
	}
	removedBefore[len(ed.lines)] = removedSoFar
	ed.lines = keptLines

	keptSections := make([]*Section, 0, len(ed.doc.Sections))
	for i, sec := range ed.doc.Sections {
		if removedSec[i] {
			continue
		}
		if sec.StartLine > 0 && sec.StartLine-1 < len(removedBefore) {
			sec.StartLine -= removedBefore[sec.StartLine-1]
		}
		for _, entry := range sec.Entries {
			if entry.LineNo > 0 && entry.LineNo-1 < len(removedBefore) {
				entry.LineNo -= removedBefore[entry.LineNo-1]
			}
		}
		keptSections = append(keptSections, sec)
	}
	ed.doc.Sections = keptSections
	ResolveRelPaths(ed.doc, ed.repoRoot)
	ed.rebuildIndexes()
}

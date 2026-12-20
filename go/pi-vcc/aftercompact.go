package pivcc

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// v0.3.0 `vcc_recall` after_compact:true recovery pack. It is the one-shot
// primitive a model calls right after a compaction: the original task, the
// last non-injected user messages before the compaction, the touched files
// with their #N refs, and the recent failed/non-zero commands (never stdout).
// The whole pack is capped at AfterCompactMaxBytes UTF-8 bytes.

const (
	// AfterCompactMaxBytes is the hard UTF-8 ceiling for one recovery pack
	// (v0.3.1: 10 * 1024, strict 10 KB).
	AfterCompactMaxBytes = 10240
	// AfterCompactTaskMaxBytes caps the [Original Task] body.
	AfterCompactTaskMaxBytes = 5700
	// AfterCompactRecentUsersKeep is how many pre-compaction user messages show.
	AfterCompactRecentUsersKeep = 5
	// AfterCompactUserMsgMaxBytes caps one recent user message line.
	AfterCompactUserMsgMaxBytes = 280
	// AfterCompactTouchedFilesCap is how many touched files the pack lists.
	AfterCompactTouchedFilesCap = 15
	// AfterCompactFailedCmdsCap is how many failed commands the pack lists.
	AfterCompactFailedCmdsCap = 8
	// afterCompactCommandMaxBytes caps one failed command's text.
	afterCompactCommandMaxBytes = 120
	// afterCompactPathMaxBytes caps one file path in the touched list.
	afterCompactPathMaxBytes = 80
	// afterCompactEntriesPerFile is how many #N refs one file line keeps.
	afterCompactEntriesPerFile = 3
)

// Section byte budgets that sum (with separators and the tail line) under
// AfterCompactMaxBytes, so the pack is bounded by construction.
const (
	afterCompactTaskSectionBudget    = 5850
	afterCompactRecentSectionBudget  = 1500
	afterCompactTouchedSectionBudget = 1400
	afterCompactFailedSectionBudget  = 1300
)

const afterCompactTailLine = "--- Next: query:\"keywords\" or mode:\"touched\" to locate #N; " +
	"expand:[N] or query:\"#N:path:0:40\" to inspect ---"

// exitedWithCodeRe matches a tool result reporting a non-zero exit code.
var exitedWithCodeRe = compileIgnoreCase(`exited with code` + jsSpace + `+([1-9]\d*)`)

// clipUTF8Bytes truncates text to at most maxBytes without splitting a rune.
func clipUTF8Bytes(text string, maxBytes int) (string, bool) {
	if maxBytes < 0 {
		maxBytes = 0
	}
	if len(text) <= maxBytes {
		return text, false
	}
	cut := 0
	for cut < len(text) {
		_, size := utf8.DecodeRuneInString(text[cut:])
		if size == 0 || cut+size > maxBytes {
			break
		}
		cut += size
	}
	return text[:cut], true
}

// runAfterCompact builds the four-section recovery pack.
func runAfterCompact(view *RecallView) string {
	loaded := view.Load(true)
	boundary, hasCompaction := findLatestCompactionBoundary(view.SessionFile, view.lineageIDs)
	if !hasCompaction {
		boundary = lastIndexExcludingTurn(loaded.Rendered, view.CurrentTurn())
	}
	taskBody, taskIndex, hasTask := afterCompactOriginalTask(loaded)
	taskTitle := "Original Task"
	if hasTask {
		taskTitle = "Original Task (#" + jsNumberString(float64(taskIndex)) + ")"
	}
	taskSection := afterCompactTaskSection(taskTitle, taskBody, hasTask)

	recentLines := afterCompactRecentUserLines(loaded, boundary, taskIndex, hasTask)
	if len(recentLines) == 0 {
		recentLines = []string{"- (none beyond original task)"}
	}
	recentSection := buildAfterCompactSection("Recent User Messages", recentLines, afterCompactRecentSectionBudget, true)

	touchedSection := afterCompactTouchedSection(loaded, afterCompactTouchedSectionBudget)
	failedLines := afterCompactFailedCommandLines(loaded)
	if len(failedLines) == 0 {
		failedLines = []string{"- (none)"}
	}
	failedSection := buildAfterCompactSection("Recent Failed / Non-Zero Commands", failedLines, afterCompactFailedSectionBudget, true)

	out := strings.Join([]string{taskSection, recentSection, touchedSection, failedSection, afterCompactTailLine}, "\n\n")
	if len(out) > AfterCompactMaxBytes {
		clipped, _ := clipUTF8Bytes(out, AfterCompactMaxBytes)
		out = clipped
	}
	return out
}

// afterCompactTaskSection renders [Original Task (#N)] within its budget.
func afterCompactTaskSection(title, body string, hasTask bool) string {
	header := "[" + title + "]\n"
	if !hasTask {
		return header + "- (none)"
	}
	budget := afterCompactTaskSectionBudget - len(header)
	if budget < 0 {
		budget = 0
	}
	clipped, _ := clipUTF8Bytes(body, budget)
	return header + clipped
}

// buildAfterCompactSection renders "[title]\n" plus as many lines as fit the
// budget. keepTail keeps the newest lines when the budget bites.
func buildAfterCompactSection(title string, lines []string, maxBytes int, keepTail bool) string {
	header := "[" + title + "]\n"
	budget := maxBytes - len(header)
	if budget < 0 {
		budget = 0
	}
	kept := make([]string, 0, len(lines))
	if keepTail {
		for i := len(lines) - 1; i >= 0; i-- {
			cost := len(lines[i])
			if len(kept) > 0 {
				cost++
			}
			if cost > budget {
				break
			}
			budget -= cost
			kept = append(kept, lines[i])
		}
		for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
			kept[i], kept[j] = kept[j], kept[i]
		}
	} else {
		for _, line := range lines {
			cost := len(line)
			if len(kept) > 0 {
				cost++
			}
			if cost > budget {
				break
			}
			budget -= cost
			kept = append(kept, line)
		}
	}
	if len(kept) == 0 && len(lines) > 0 && budget > 0 {
		clipped, _ := clipUTF8Bytes(lines[0], budget)
		kept = append(kept, clipped)
	}
	return header + strings.Join(kept, "\n")
}

// findLatestCompactionBoundary streams the session file and returns the global
// #N watermark at the last compaction entry on the active branch, plus whether
// any compaction entry exists at all.
func findLatestCompactionBoundary(sessionFile string, lineageIDs map[string]bool) (int, bool) {
	places := newGlobalIndexBuilder()
	boundary := -1
	hasCompaction := false
	_, _ = ForEachJSONLLine(sessionFile, func(line []byte) {
		if len(line) == 0 {
			return
		}
		entry, ok := decodeJSONObject(line)
		if !ok {
			return
		}
		place := places.addPlace(entry)
		if kind, _ := entry["type"].(string); kind != "compaction" {
			return
		}
		id, _ := entry["id"].(string)
		if lineageIDs != nil && id != "" && !lineageIDs[id] {
			return
		}
		hasCompaction = true
		if place.HasAfter {
			boundary = place.After
		} else {
			boundary = -1
		}
	})
	return boundary, hasCompaction
}

// lastIndexExcludingTurn is the fallback boundary when no compaction entry is
// in the file: the last counted message outside the turn in progress.
func lastIndexExcludingTurn(rendered []RenderedEntry, turn map[int]bool) int {
	last := -1
	for _, entry := range rendered {
		if entry.Attached || turn[entry.Index] {
			continue
		}
		if entry.Index > last {
			last = entry.Index
		}
	}
	return last
}

// afterCompactUserText is the user's own text with skill cards folded and
// synthetic noise removed; ok is false when the message is not a real task.
func afterCompactUserText(raw map[string]any) (string, bool) {
	if messageRole(raw) != "user" {
		return "", false
	}
	if injected, _ := raw["injected"].(bool); injected {
		return "", false
	}
	text := Sanitize(TextOf(raw["content"]))
	text, _ = replaceSkillBlocks(text, func(string) string { return " " })
	text = cleanUserText(text)
	text = collapseProjectConstraints(text)
	trimmed := jsTrimSpace(text)
	if trimmed == "" || isNoiseUserBlock(text) || toolInjectedTagRe.MatchString(trimmed) {
		return "", false
	}
	return trimmed, true
}

// afterCompactOriginalTask finds the first real user message and clips it.
func afterCompactOriginalTask(loaded *LoadedMessages) (string, int, bool) {
	for i, entry := range loaded.Rendered {
		if entry.Attached || i >= len(loaded.RawMessages) {
			continue
		}
		body, ok := afterCompactUserText(loaded.RawMessages[i])
		if !ok {
			continue
		}
		clipped, wasClipped := clipUTF8Bytes(body, AfterCompactTaskMaxBytes)
		if wasClipped {
			clipped += "\n... [clipped at " + jsNumberString(float64(len(clipped))) + " of " +
				jsNumberString(float64(len(body))) + " bytes; call vcc_recall({\"expand\":[" +
				jsNumberString(float64(entry.Index)) + "]}) for full task]"
		}
		return clipped, entry.Index, true
	}
	return "", -1, false
}

// afterCompactRecentUserLines lists the newest pre-compaction user messages.
func afterCompactRecentUserLines(loaded *LoadedMessages, boundary, taskIndex int, hasTask bool) []string {
	type recentUser struct {
		index int
		text  string
	}
	items := make([]recentUser, 0, AfterCompactRecentUsersKeep+2)
	for i, entry := range loaded.Rendered {
		if entry.Attached || i >= len(loaded.RawMessages) {
			continue
		}
		if entry.Index > boundary || (hasTask && entry.Index == taskIndex) {
			continue
		}
		body, ok := afterCompactUserText(loaded.RawMessages[i])
		if !ok {
			continue
		}
		line, _ := clipUTF8Bytes(collapseWhitespace(body), AfterCompactUserMsgMaxBytes)
		items = append(items, recentUser{index: entry.Index, text: line})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].index < items[j].index })
	if len(items) > AfterCompactRecentUsersKeep {
		items = items[len(items)-AfterCompactRecentUsersKeep:]
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, "- #"+jsNumberString(float64(item.index))+": "+item.text)
	}
	return lines
}

// afterCompactFileTouch is one touched file's classified activity.
type afterCompactFileTouch struct {
	Path      string
	Action    string
	Rank      int
	Entries   []string
	LastIndex int
}

// afterCompactShortPath keeps the last three path components.
func afterCompactShortPath(path string) string {
	normalized := strings.ReplaceAll(path, "\\", "/")
	parts := strings.Split(normalized, "/")
	if len(parts) > 3 {
		normalized = ".../" + strings.Join(parts[len(parts)-3:], "/")
	}
	if len(normalized) > afterCompactPathMaxBytes {
		normalized, _ = clipUTF8Bytes(normalized, afterCompactPathMaxBytes)
	}
	return normalized
}

// collectAfterCompactFiles aggregates tool-call file activity across the path.
func collectAfterCompactFiles(loaded *LoadedMessages) []*afterCompactFileTouch {
	order := make([]string, 0, 8)
	byPath := make(map[string]*afterCompactFileTouch, 8)
	for i, raw := range loaded.RawMessages {
		if i >= len(loaded.Rendered) {
			break
		}
		index := loaded.Rendered[i].Index
		for _, call := range ToolCallsOf(raw) {
			rank, action := afterCompactToolRank(call.Name)
			if rank == 0 {
				continue
			}
			for _, path := range ExtractPaths(call.Args) {
				if path == "" {
					continue
				}
				file, ok := byPath[path]
				if !ok {
					file = &afterCompactFileTouch{Path: path}
					byPath[path] = file
					order = append(order, path)
				}
				if rank > file.Rank {
					file.Rank = rank
					file.Action = action
				}
				file.Entries = append(file.Entries, "#"+jsNumberString(float64(index))+" ("+call.Name+")")
				if len(file.Entries) > afterCompactEntriesPerFile {
					file.Entries = file.Entries[len(file.Entries)-afterCompactEntriesPerFile:]
				}
				if index > file.LastIndex {
					file.LastIndex = index
				}
			}
		}
	}
	files := make([]*afterCompactFileTouch, 0, len(order))
	for _, path := range order {
		files = append(files, byPath[path])
	}
	return files
}

// afterCompactToolRank classifies a tool name: created(3) / modified(2) / read(1).
func afterCompactToolRank(name string) (int, string) {
	lower := strings.ToLower(name)
	switch {
	case fileCreateTools[lower]:
		return 3, "created"
	case fileWriteTools[lower]:
		return 2, "modified"
	case fileReadTools[lower]:
		return 1, "read"
	}
	return 0, ""
}

// selectAfterCompactFiles sorts writes ahead of reads, keeps the newest
// AfterCompactTouchedFilesCap and reports how many files were dropped.
func selectAfterCompactFiles(files []*afterCompactFileTouch) ([]*afterCompactFileTouch, int) {
	sort.SliceStable(files, func(i, j int) bool {
		wi, wj := files[i].Rank >= 2, files[j].Rank >= 2
		if wi != wj {
			return wi
		}
		return files[i].LastIndex < files[j].LastIndex
	})
	if len(files) <= AfterCompactTouchedFilesCap {
		return files, 0
	}
	writes := make([]*afterCompactFileTouch, 0, len(files))
	reads := make([]*afterCompactFileTouch, 0, len(files))
	for _, file := range files {
		if file.Rank >= 2 {
			writes = append(writes, file)
		} else {
			reads = append(reads, file)
		}
	}
	selected := make([]*afterCompactFileTouch, 0, AfterCompactTouchedFilesCap)
	if len(writes) >= AfterCompactTouchedFilesCap {
		selected = append(selected, writes[len(writes)-AfterCompactTouchedFilesCap:]...)
		return selected, len(files) - len(selected)
	}
	selected = append(selected, writes...)
	room := AfterCompactTouchedFilesCap - len(writes)
	if len(reads) > room {
		selected = append(selected, reads[len(reads)-room:]...)
	} else {
		selected = append(selected, reads...)
	}
	return selected, len(files) - len(selected)
}

// afterCompactTouchedSection renders [Touched Files] within its budget.
func afterCompactTouchedSection(loaded *LoadedMessages, maxBytes int) string {
	header := "[Touched Files]\n"
	files := collectAfterCompactFiles(loaded)
	if len(files) == 0 {
		return header + "- (none)"
	}
	selected, earlier := selectAfterCompactFiles(files)
	renderLines := func() []string {
		lines := make([]string, 0, len(selected)+1)
		if earlier > 0 {
			lines = append(lines, "- (+"+jsNumberString(float64(earlier))+" earlier files; use mode:'touched' for full list)")
		}
		for _, file := range selected {
			lines = append(lines, "- "+afterCompactShortPath(file.Path)+" ["+file.Action+"] — "+strings.Join(file.Entries, ", "))
		}
		return lines
	}
	lines := renderLines()
	for len(selected) > 0 && len(header)+len(strings.Join(lines, "\n")) > maxBytes {
		// Drop the lowest-priority kept line: the earliest read, else the
		// earliest write.
		dropAt := 0
		for i, file := range selected {
			if file.Rank < 2 {
				dropAt = i
				break
			}
		}
		selected = append(selected[:dropAt:dropAt], selected[dropAt+1:]...)
		earlier = len(files) - len(selected)
		lines = renderLines()
	}
	if len(selected) == 0 {
		return header + "- (none)"
	}
	return header + strings.Join(lines, "\n")
}

// afterCompactCommandText compresses a command to one bounded line.
func afterCompactCommandText(command string) string {
	compressed := collapseWhitespace(CompressBash(command))
	clipped, _ := clipUTF8Bytes(compressed, afterCompactCommandMaxBytes)
	return clipped
}

// exitCodeField reads an exitCode number from a message or its details.
func exitCodeField(object map[string]any, key string) (int, bool) {
	switch value := object[key].(type) {
	case float64:
		return int(value), true
	case int:
		return value, true
	}
	return 0, false
}

// afterCompactFailedCommandLines lists the newest failed/non-zero commands,
// never including stdout bodies.
func afterCompactFailedCommandLines(loaded *LoadedMessages) []string {
	type failure struct {
		index int
		line  string
	}
	failures := make([]failure, 0, AfterCompactFailedCmdsCap+2)
	add := func(index int, line string) {
		failures = append(failures, failure{index: index, line: line})
	}
	indexText := func(index int) string { return "#" + jsNumberString(float64(index)) }
	pending := map[string]struct {
		callIndex int
		command   string
	}{}
	for i, raw := range loaded.RawMessages {
		if i >= len(loaded.Rendered) {
			break
		}
		index := loaded.Rendered[i].Index
		switch messageRole(raw) {
		case "bashExecution":
			code, hasCode := exitCodeField(raw, "exitCode")
			cancelled, _ := raw["cancelled"].(bool)
			if (hasCode && code != 0) || cancelled {
				label := "cancelled"
				if hasCode && code != 0 {
					label = "exit " + jsNumberString(float64(code))
				}
				command, _ := raw["command"].(string)
				add(index, "- "+indexText(index)+" ["+label+"]: "+afterCompactCommandText(command))
			}
		case "assistant":
			for _, part := range toolCallParts(raw["content"]) {
				id, _ := part["id"].(string)
				if id == "" {
					continue
				}
				args, _ := part["arguments"].(map[string]any)
				texts := commandTextsOf(args)
				if len(texts) == 0 || texts[0] == "" {
					continue
				}
				pending[id] = struct {
					callIndex int
					command   string
				}{callIndex: index, command: texts[0]}
			}
		case "toolResult":
			for _, nested := range NestedCallsOf(raw) {
				if nested.Status != "error" {
					continue
				}
				detail := ""
				if texts := commandTextsOf(nested.Args); len(texts) > 0 {
					detail = texts[0]
				}
				if detail == "" {
					detail = nested.Error
				}
				add(index, "- "+indexText(index)+" [nested "+nested.Name+" error]: "+afterCompactCommandText(detail))
			}
			id, _ := raw["toolCallId"].(string)
			call, ok := pending[id]
			if !ok {
				continue
			}
			delete(pending, id)
			if line, failed := afterCompactFailedCallLine(raw, index, call.callIndex, call.command, indexText); failed {
				add(index, line)
			}
		}
	}
	sort.SliceStable(failures, func(i, j int) bool { return failures[i].index < failures[j].index })
	if len(failures) > AfterCompactFailedCmdsCap {
		failures = failures[len(failures)-AfterCompactFailedCmdsCap:]
	}
	lines := make([]string, 0, len(failures))
	for _, item := range failures {
		lines = append(lines, item.line)
	}
	return lines
}

// afterCompactFailedCallLine renders one command tool call's failure line, or
// false when the paired result succeeded.
func afterCompactFailedCallLine(raw map[string]any, resultIndex, callIndex int, command string, indexText func(int) string) (string, bool) {
	isError, _ := raw["isError"].(bool)
	code, hasCode := 0, false
	if details, _ := raw["details"].(map[string]any); details != nil {
		code, hasCode = exitCodeField(details, "exitCode")
	}
	outputCode, hasOutputCode := 0, false
	output := TextOf(raw["content"])
	if !isError && hasCode && code == 0 {
		lines := jsSplitLines(jsTrimSpace(output))
		output = lines[len(lines)-1]
	}
	if match := exitedWithCodeRe.FindStringSubmatch(output); match != nil {
		if parsed, ok := toIndex(match[1]); ok {
			outputCode, hasOutputCode = parsed, true
		}
	}
	if !isError && !(hasCode && code != 0) && !hasOutputCode {
		return "", false
	}
	label := "error"
	switch {
	case hasCode && code != 0:
		label = "exit " + jsNumberString(float64(code))
	case hasOutputCode:
		label = "exit " + jsNumberString(float64(outputCode))
	}
	return "- " + indexText(callIndex) + " (result " + indexText(resultIndex) + ") [" + label + "]: " +
		afterCompactCommandText(command), true
}

package pivcc

import (
	"strings"
)

// FailedCommandsCap is how many failed / non-zero command lines a
// [Failed Commands] section keeps, newest last.
const FailedCommandsCap = 8

// failedCommandMaxBytes caps one failed command's text.
const failedCommandMaxBytes = 120

// ExtractFailedCommands builds the [Failed Commands] directory: a single
// line per failed bash execution, failed command tool call, or error-status
// nested call, never including stdout bodies. It returns nil when nothing
// failed, so a clean session renders no section at all. Results are
// de-duplicated by their label-and-command (source indices are not part of
// the key) keeping the newest occurrence, then capped to the newest
// FailedCommandsCap.
type pendingFailedCall struct {
	block   NormalizedBlock
	command string
}

func ExtractFailedCommands(blocks []NormalizedBlock) []string {
	type pendingCall = pendingFailedCall
	byID := make(map[string]*pendingCall)
	var unpaired []*pendingCall
	var failures []string

	add := func(line string) {
		failures = append(failures, line)
	}

	for _, b := range blocks {
		switch b.Kind {
		case KindBash:
			if b.HasExit && b.ExitCode != 0 {
				add(failedBashLine(b, "exit "+jsNumberString(float64(b.ExitCode))))
			} else if b.Cancelled {
				add(failedBashLine(b, "cancelled"))
			}
		case KindToolCall:
			if texts := commandTextsOf(b.Args); len(texts) > 0 && texts[0] != "" {
				pc := &pendingCall{block: b, command: texts[0]}
				if b.ToolCallID != "" {
					byID[b.ToolCallID] = pc
				} else {
					unpaired = append(unpaired, pc)
				}
			}
		case KindToolResult:
			for _, n := range b.Nested {
				if n.Status != "error" {
					continue
				}
				if line, ok := failedNestedLine(b, n); ok {
					add(line)
				}
			}
			if pc := failedPairedCall(b, byID, &unpaired); pc != nil {
				if line := failedPairedLine(pc.block, b, pc.command); line != "" {
					add(line)
				}
			}
		}
	}
	if len(failures) == 0 {
		return nil
	}
	return capFailedCommands(dedupFailedCommands(failures))
}

// failedPairedCall resolves a tool result to its pending command call and
// removes the call from the pending sets. Pairing is by ToolCallID; when
// either side lacks an id, the most recent unpaired same-name command call
// is the pair. Mismatched ids on both sides never pair.
func failedPairedCall(res NormalizedBlock, byID map[string]*pendingFailedCall, unpaired *[]*pendingFailedCall) *pendingFailedCall {
	if res.ToolCallID != "" {
		if pc, ok := byID[res.ToolCallID]; ok {
			delete(byID, res.ToolCallID)
			return pc
		}
	}
	// Fallback: only when the result carries no id, or the only candidate
	// carries no id. A call with an id that does not match the result's id
	// is never consumed here.
	for i := len(*unpaired) - 1; i >= 0; i-- {
		pc := (*unpaired)[i]
		if pc.block.Name == res.Name && (res.ToolCallID == "" || pc.block.ToolCallID == "") {
			*unpaired = append((*unpaired)[:i:i], (*unpaired)[i+1:]...)
			return pc
		}
	}
	return nil
}

// failedPairedLine renders a paired failure, or "" when the result does not
// establish failure.
func failedPairedLine(call NormalizedBlock, res NormalizedBlock, command string) string {
	// Mirror afterCompactFailedCallLine's last-line-only restriction for a
	// success-marked result: a mid-body exit-code line in a successful
	// result's output is quoted source, not a failure.
	outputCode, hasOutputCode := 0, false
	if res.IsError || res.HasExit && res.ExitCode != 0 {
		if match := exitedWithCodeRe.FindStringSubmatch(res.Text); match != nil {
			if parsed, ok := toIndex(match[1]); ok {
				outputCode, hasOutputCode = parsed, true
			}
		}
	} else if res.HasExit && res.ExitCode == 0 {
		if text := lastNonEmptyLine(res.Text); text != "" {
			if match := exitedWithCodeRe.FindStringSubmatch(text); match != nil {
				if parsed, ok := toIndex(match[1]); ok {
					outputCode, hasOutputCode = parsed, true
				}
			}
		}
	} else {
		if match := exitedWithCodeRe.FindStringSubmatch(res.Text); match != nil {
			if parsed, ok := toIndex(match[1]); ok {
				outputCode, hasOutputCode = parsed, true
			}
		}
	}
	if !res.IsError && !(res.HasExit && res.ExitCode != 0) && !hasOutputCode {
		return ""
	}
	label := "error"
	switch {
	case res.HasExit && res.ExitCode != 0:
		label = "exit " + jsNumberString(float64(res.ExitCode))
	case hasOutputCode:
		label = "exit " + jsNumberString(float64(outputCode))
	}
	return failedCommandRef(call, res) + "[" + label + "]: " + failedCommandText(command)
}

func failedBashLine(b NormalizedBlock, label string) string {
	ref := ""
	if b.HasSource {
		ref = "(#" + jsNumberString(float64(b.SourceIndex)) + ") "
	}
	return ref + "[" + label + "]: " + failedCommandText(b.Command)
}

func failedNestedLine(res NormalizedBlock, n NestedCall) (string, bool) {
	detail := ""
	if texts := commandTextsOf(n.Args); len(texts) > 0 && texts[0] != "" {
		detail = texts[0]
	} else if n.Error != "" {
		detail = n.Error
	}
	if detail == "" {
		return "", false
	}
	clipped, _ := clipUTF8Bytes(collapseWhitespace(CompressBash(detail)), failedCommandMaxBytes)
	if clipped == "" {
		return "", false
	}
	ref := ""
	if res.HasSource {
		ref = "(#" + jsNumberString(float64(res.SourceIndex)) + ") "
	}
	return ref + "[nested " + n.Name + " error]: " + clipped, true
}

func failedCommandRef(call, res NormalizedBlock) string {
	if !call.HasSource || !res.HasSource {
		return ""
	}
	return "(#" + jsNumberString(float64(call.SourceIndex)) +
		", result #" + jsNumberString(float64(res.SourceIndex)) + ") "
}

// failedCommandText compresses a command to one bounded line, never
// including stdout.
func failedCommandText(command string) string {
	clipped, _ := clipUTF8Bytes(collapseWhitespace(CompressBash(command)), failedCommandMaxBytes)
	return clipped
}

func lastNonEmptyLine(text string) string {
	lines := jsSplitLines(jsTrimSpace(text))
	for i := len(lines) - 1; i >= 0; i-- {
		if jsTrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return ""
}

// failedCommandDedupKey strips the "- " item marker and any source-index
// reference so the same failure reported with different #N still dedups.
func failedCommandDedupKey(line string) string {
	s := strings.TrimPrefix(line, "- ")
	if strings.HasPrefix(s, "(") {
		if idx := strings.IndexByte(s, ')'); idx >= 0 {
			return strings.TrimPrefix(s[idx+1:], " ")
		}
	}
	return s
}

// dedupFailedCommands keeps one line per dedup key, newest occurrence last.
func dedupFailedCommands(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		key := failedCommandDedupKey(line)
		for i, existing := range out {
			if failedCommandDedupKey(existing) == key {
				out = append(out[:i:i], out[i+1:]...)
				break
			}
		}
		out = append(out, line)
	}
	return out
}

func capFailedCommands(lines []string) []string {
	if len(lines) > FailedCommandsCap {
		return lines[len(lines)-FailedCommandsCap:]
	}
	return lines
}

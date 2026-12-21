package pivcc

import (
	"strings"
	"unicode"
)

// Ports src/extract/user-messages.ts: what the user actually wrote, verbatim and
// clipped, for the [Early Session Requests] and [User Messages] sections.

const (
	// userMessageChars is user-messages.ts USER_MESSAGE_CHARS: each user
	// message becomes one item, clipped to this many characters.
	userMessageChars = 300
	// EarlyRequestsKept is user-messages.ts EARLY_REQUESTS_KEPT: how many of
	// the first messages [Early Session Requests] keeps.
	EarlyRequestsKept = 3
	// userMessagesKept is user-messages.ts USER_MESSAGES_KEPT: how many of the
	// newest messages [User Messages] keeps.
	userMessagesKept = 15
	// OriginalTaskMaxChars caps [Original Task] in UTF-16 code units.
	OriginalTaskMaxChars = 4800
)

// toolInjectedTagRe matches synthetic non-user tool/peer wrappers that are not
// the user's task prompt. <USER_REQUEST>, <task>, <context>, etc. are allowed.
var toolInjectedTagRe = mustCompile(`^<(?:peer_message|local-command-stdout|local-command-stderr|local-command-caveat|bash-input|bash-stdout|bash-stderr)\b`)

// projectConstraintsRe matches one injected ==== PROJECT CONSTRAINTS (...) ====
// block, header line through the END marker. Multiple blocks each match once.
var projectConstraintsRe = mustCompile(`(?m)^==== PROJECT CONSTRAINTS \(([^)\n]*)\) ====\r?\n[\s\S]*?^==== END PROJECT CONSTRAINTS ====[ \t]*$`)

// projectConstraintsBoilerplate is the standalone preamble line dispatch-agent
// prepends to a constraint bundle; it is dropped together with the blocks it
// introduces.
const projectConstraintsBoilerplate = "多份约束冲突时，以更深层（更靠近工作目录）为准"

// collapseProjectConstraints folds injected PROJECT CONSTRAINTS blocks into a
// one-line reference — `[project constraints: <path>]` when the header names a
// `source: <path>` (ended by "," or the closing paren), otherwise
// `[project constraints omitted]` — and strips the boilerplate preamble line.
// Text without a match is returned untouched, so budgets go to the task body.
func collapseProjectConstraints(text string) string {
	out := projectConstraintsRe.ReplaceAllStringFunc(text, func(block string) string {
		header := projectConstraintsRe.FindStringSubmatch(block)[1]
		if source, ok := strings.CutPrefix(strings.TrimSpace(header), "source:"); ok {
			path, _, _ := strings.Cut(source, ",")
			return "[project constraints: " + strings.TrimSpace(path) + "]"
		}
		return "[project constraints omitted]"
	})
	if out == text {
		return text
	}
	lines := jsSplitLines(out)
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == projectConstraintsBoilerplate {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// userMessageWordCount is user-messages.ts wordCount(): the number of
// `new Intl.Segmenter(undefined, { granularity: "word" })` segments that contain
// a letter or a digit. TS leaves the locale to the runtime; on this host that
// resolves to zh-CN, so ICU breaks CJK with its Chinese dictionary.
//
// Go has no ICU and no dictionary data, so the segments are counted from the
// character classes UAX#29 would assign:
//
//   - a run of letters/digits is one word, joined across the separators that
//     join words in UAX#29 (an apostrophe between two alphanumerics, "." or ","
//     between two digits);
//   - each contiguous run of Han ideographs counts ceil(n/2) words, the average
//     of ICU's dictionary output (a two-character Chinese word is one segment,
//     and an odd character falls out as its own);
//   - Hiragana and Katakana count one word per character, which is what ICU
//     does for them once the dictionary has no entry.
//
// The measured calibration table lives in extract_test.go
// (TestUserMessageWordCount_IntlSegmenterCalibration). The count only decides
// whether a message has at least two words, so a ±1 on a long message never
// changes an outcome; the known divergences are the short Chinese replies ICU
// reads as one word and this approximation also reads as one, and the
// two-character replies ICU splits into two.
func userMessageWordCount(text string) int {
	count := 0
	runes := []rune(text)
	for i := 0; i < len(runes); {
		if !isWordLikeLetterOrNumber(runes[i]) {
			i++
			continue
		}
		if isSyllabicScript(runes[i]) {
			// Hiragana and Katakana are one word each: ICU's dictionary has no
			// entry for them, so it falls back to one segment per character.
			i++
			count++
			continue
		}
		if isIdeographicScript(runes[i]) {
			start := i
			for i < len(runes) && isWordLikeLetterOrNumber(runes[i]) && isIdeographicScript(runes[i]) {
				i++
			}
			// ceil(n/2): ICU's Chinese dictionary averages two characters per
			// word, and a lone character is a word of its own.
			count += (i - start + 1) / 2
			continue
		}
		for {
			i++
			if i >= len(runes) {
				break
			}
			if isWordLikeLetterOrNumber(runes[i]) && !isIdeographicScript(runes[i]) {
				continue
			}
			if joinsWordRunes(runes[i-1], runes[i], nextRune(runes, i)) {
				continue
			}
			break
		}
		count++
	}
	return count
}

// nextRune is the rune after i, or 0 past the end.
func nextRune(runes []rune, i int) rune {
	if i+1 >= len(runes) {
		return 0
	}
	return runes[i+1]
}

// joinsWordRunes reports whether the separator sep keeps a word going in
// UAX#29: an apostrophe (MidLetter/Single_Quote) or a "." / "," (MidNum) with the
// right neighbours.
func joinsWordRunes(before, sep, after rune) bool {
	if after == 0 {
		return false
	}
	switch sep {
	case '\'', '’':
		return isWordLikeLetterOrNumber(before) && isWordLikeLetterOrNumber(after)
	case '.', ',', '，', '．':
		return unicode.IsDigit(before) && unicode.IsDigit(after)
	}
	return false
}

// isIdeographicScript reports whether r is a Han ideograph, which ICU's Chinese
// dictionary breaks into words of about two characters.
func isIdeographicScript(r rune) bool {
	return unicode.In(r, unicode.Han)
}

// isSyllabicScript reports whether r is Hiragana or Katakana, which ICU counts
// one segment per character.
func isSyllabicScript(r rune) bool {
	return unicode.In(r, unicode.Hiragana, unicode.Katakana)
}

// userLine is user-messages.ts userLine(): the user's own words in a message, on
// one line. An expanded skill alone is not the user's words: a skill with text
// keeps the text behind a `[skill: name]` tag. Text that opens with a tag
// (`<peer_message …>`, `<local-command-stdout>`) was put there by a tool, and a
// one-word reply ("ok", "好的") says little: both are dropped.
func userLine(text string) string {
	rest, skills := replaceSkillBlocks(text, func(string) string { return " " })
	rest = collapseWhitespace(rest)
	// A dispatch-agent task book often opens with <USER_REQUEST>; only the
	// synthetic tool/peer wrappers are dropped.
	if (strings.HasPrefix(rest, "<") && !strings.HasPrefix(rest, "<USER_REQUEST")) || userMessageWordCount(rest) < 2 {
		return ""
	}
	if len(skills) > 0 {
		rest = "[skill: " + strings.Join(skills, ", ") + "] " + rest
	}
	return Clip(rest, userMessageChars)
}

// KeepNewestUserMessages is user-messages.ts keepNewestUserMessages(): the newest
// userMessagesKept lines, oldest first. A repeated line counts as new: it moves
// to the end.
func KeepNewestUserMessages(lines []string) []string {
	seq := make([]string, 0, len(lines))
	for _, line := range lines {
		for i, existing := range seq {
			if existing == line {
				seq = append(seq[:i:i], seq[i+1:]...)
				break
			}
		}
		seq = append(seq, line)
	}
	if len(seq) > userMessagesKept {
		seq = seq[len(seq)-userMessagesKept:]
	}
	return seq
}

// ExtractOriginalTask returns the session's first real user task, formatted as
// the [Original Task] section's items (v0.3.0). It skips injected blocks,
// pure image placeholders and synthetic tool/peer wrappers, but never filters
// a task book that opens with <USER_REQUEST>. Each returned item is one
// non-empty line; the first line keeps the (#N) ref and any [skill: ...] tag.
// The total is capped at OriginalTaskMaxChars UTF-16 code units.
func ExtractOriginalTask(blocks []NormalizedBlock) []string {
	for _, block := range blocks {
		if block.Kind != KindUser || block.Injected {
			continue
		}
		rest, skills := replaceSkillBlocks(block.Text, func(string) string { return " " })
		rest = collapseProjectConstraints(rest)
		trimmed := jsTrimSpace(rest)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[image: ") && strings.HasSuffix(trimmed, "]") {
			continue
		}
		if toolInjectedTagRe.MatchString(trimmed) {
			continue
		}
		if userMessageWordCount(trimmed) < 2 {
			continue
		}
		return formatOriginalTask(rest, skills, block)
	}
	return nil
}

// formatOriginalTask renders one task block as section items: one trimmed line
// per item, no blank lines (a blank line would cut the section at sectionOf),
// with the (#N) ref and [skill: ...] tag pinned to the first line so truncation
// can never lose them.
func formatOriginalTask(rest string, skills []string, block NormalizedBlock) []string {
	lines := make([]string, 0, 8)
	for _, rawLine := range jsSplitLines(rest) {
		line := jsTrimSpace(horizontalSpaceRe.ReplaceAllString(rawLine, " "))
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	indexText := ""
	if len(skills) > 0 {
		lines[0] = "[skill: " + strings.Join(skills, ", ") + "] " + lines[0]
	}
	if block.HasSource && block.SourceIndex >= 0 {
		indexText = jsNumberString(float64(block.SourceIndex))
		lines[0] = "(#" + indexText + ") " + lines[0]
	}

	out := make([]string, 0, len(lines)+1)
	used := 0
	truncated := false
	for i, line := range lines {
		cost := jsLen(line)
		if i > 0 {
			cost++
		}
		if used+cost <= OriginalTaskMaxChars {
			out = append(out, line)
			used += cost
			continue
		}
		remaining := OriginalTaskMaxChars - used
		if i > 0 {
			remaining--
		}
		if remaining >= 40 {
			out = append(out, Clip(line, remaining))
		}
		truncated = true
		break
	}
	if truncated {
		if indexText != "" {
			out = append(out, "… (truncated at "+jsNumberString(float64(OriginalTaskMaxChars))+" chars; call vcc_recall with after_compact:true or expand:["+indexText+"] for full task)")
		} else {
			out = append(out, "… (truncated at "+jsNumberString(float64(OriginalTaskMaxChars))+" chars; call vcc_recall with after_compact:true for full task)")
		}
	}
	return out
}

// ExtractUserMessages is user-messages.ts extractUserMessages(): what the user
// wrote, oldest first, verbatim and clipped. Messages the user did not write
// (`injected`) are left out. No wording is interpreted, so this works the same
// in every language.
func ExtractUserMessages(blocks []NormalizedBlock) []string {
	lines := make([]string, 0, 8)
	for _, block := range blocks {
		if block.Kind != KindUser || block.Injected {
			continue
		}
		if line := userLine(block.Text); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

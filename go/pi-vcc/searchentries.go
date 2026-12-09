package pivcc

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Ports src/core/search-entries.ts: ranked recall search with BM25-lite
// scoring, a regex fast path, a relative noise floor and a hard cap.

// SearchHit is search-entries.ts SearchHit: a rendered entry plus its match
// context.
type SearchHit struct {
	RenderedEntry
	// Snippet is the context around the first matched term (only with a query).
	Snippet    string
	HasSnippet bool
	// MatchCount is how many query terms matched.
	MatchCount int
}

// SearchResult is search-entries.ts SearchResult.
type SearchResult struct {
	Hits           []SearchHit
	TotalBeforeCap int
	Truncated      bool
}

// FileTouch is search-entries.ts FileTouch.
type FileTouch struct {
	Index    int
	ToolName string
	// Drillable is TS's `drillable !== false`: false when the call names the
	// file but carries no file content to drill into (a multi-path script edit),
	// true otherwise (absent in TS).
	Drillable bool
}

// TouchedFile is search-entries.ts TouchedFile.
type TouchedFile struct {
	Path    string
	Entries []FileTouch
}

// quantifierAt is search-entries.ts quantifierAt(): a quantifier starting at
// index i, if any, and whether it is unbounded.
func quantifierAt(pattern string, i int) (length int, unbounded bool) {
	if i >= len(pattern) {
		return 0, false
	}
	switch pattern[i] {
	case '+', '*':
		return 1, true
	case '{':
		end := strings.IndexByte(pattern[i:], '}')
		if end < 0 {
			return 0, false
		}
		end += i
		body := pattern[i+1 : end]
		if braceQuantifierRe.MatchString(body) {
			return end - i + 1, strings.HasSuffix(body, ",")
		}
	}
	return 0, false
}

// braceQuantifierRe is search-entries.ts's `/^\d+(,\d*)?$/`.
var braceQuantifierRe = mustCompile(`^\d+(,\d*)?$`)

// hasNestedQuantifier is search-entries.ts hasNestedQuantifier(): whether an
// unbounded quantifier applies to a group that already contains one, e.g.
// `(a+)+` or `(\w*)*`.
func hasNestedQuantifier(pattern string) bool {
	groups := make([]bool, 0, 4) // per open group: contains an unbounded quantifier
	inClass := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c == '\\' {
			i++
			continue
		}
		if inClass {
			if c == ']' {
				inClass = false
			}
			continue
		}
		switch c {
		case '[':
			inClass = true
		case '(':
			groups = append(groups, false)
		case ')':
			inner := false
			if len(groups) > 0 {
				inner = groups[len(groups)-1]
				groups = groups[:len(groups)-1]
			}
			length, unbounded := quantifierAt(pattern, i+1)
			if inner && unbounded {
				return true
			}
			if len(groups) > 0 {
				groups[len(groups)-1] = groups[len(groups)-1] || inner || unbounded
			}
			i += length
		default:
			length, unbounded := quantifierAt(pattern, i)
			if unbounded && len(groups) > 0 {
				groups[len(groups)-1] = true
				i += length - 1
			}
		}
	}
	return false
}

// safeRegex is search-entries.ts safeRegex(): compile as a regex, falling back
// to an escaped literal. A pattern with nested unbounded quantifiers is treated
// as a literal rather than compiled.
func safeRegex(pattern string) *regexp.Regexp {
	if hasNestedQuantifier(pattern) {
		return compileIgnoreCase(escapeRegexp(pattern))
	}
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		return compileIgnoreCase(escapeRegexp(pattern))
	}
	return re
}

// searchBudgetMillis is search-entries.ts SEARCH_BUDGET_MS.
const searchBudgetMillis = 3000

// looksLikeRegexRe is search-entries.ts's `/[|*+?{}()[\]\\^$.]/`.
var looksLikeRegexRe = mustCompile(`[|*+?{}()\[\]\\^$.]`)

// looksLikeRegex is search-entries.ts looksLikeRegex().
func looksLikeRegex(query string) bool {
	return looksLikeRegexRe.MatchString(query)
}

// searchStopwords is search-entries.ts STOPWORDS.
var searchStopwords = map[string]bool{
	"the": true, "a": true, "an": true, "is": true, "are": true, "was": true, "were": true,
	"be": true, "been": true, "being": true,
	"have": true, "has": true, "had": true, "do": true, "does": true, "did": true,
	"will": true, "would": true, "could": true,
	"should": true, "may": true, "might": true, "can": true, "shall": true, "of": true, "in": true,
	"to": true, "for": true,
	"with": true, "on": true, "at": true, "from": true, "by": true, "as": true, "into": true,
	"through": true, "during": true,
	"before": true, "after": true, "above": true, "below": true, "between": true, "out": true,
	"off": true, "over": true,
	"under": true, "again": true, "further": true, "then": true, "once": true, "here": true,
	"there": true, "when": true,
	"where": true, "why": true, "how": true, "all": true, "both": true, "each": true, "few": true,
	"more": true, "most": true,
	"other": true, "some": true, "such": true, "no": true, "nor": true, "not": true, "only": true,
	"own": true, "same": true,
	"so": true, "than": true, "too": true, "very": true, "just": true, "about": true, "it": true,
	"its": true, "that": true,
	"this": true, "what": true, "which": true, "who": true, "whom": true, "these": true, "those": true,
}

// ── Query terms for text written without spaces (#75) ─────────────────────

func isPairedScriptRune(r rune) bool {
	return r == '\u30FC' ||
		unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func isWordScriptRune(r rune) bool {
	return unicode.In(r, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

func charPairs(run string) []string {
	runes := []rune(run)
	if len(runes) <= 2 {
		return []string{run}
	}
	out := make([]string, 0, len(runes)-1)
	for i := 0; i < len(runes)-1; i++ {
		out = append(out, string(runes[i:i+2]))
	}
	return out
}

// tokenPieces splits a space-free token: CJK runs into overlapping character
// pairs; Thai/Lao/Khmer/Myanmar runs kept whole (intentional divergence from
// JS Intl.Segmenter: pure Go has no dictionary word segmenter without cgo);
// interleaved Latin/ASCII runs kept as-is.
func tokenPieces(token string) []string {
	var pieces []string
	runes := []rune(token)
	for i := 0; i < len(runes); {
		switch {
		case isPairedScriptRune(runes[i]):
			j := i + 1
			for j < len(runes) && isPairedScriptRune(runes[j]) {
				j++
			}
			pieces = append(pieces, charPairs(string(runes[i:j]))...)
			i = j
		case isWordScriptRune(runes[i]):
			j := i + 1
			for j < len(runes) && isWordScriptRune(runes[j]) {
				j++
			}
			pieces = append(pieces, string(runes[i:j]))
			i = j
		default:
			j := i + 1
			for j < len(runes) && !isPairedScriptRune(runes[j]) && !isWordScriptRune(runes[j]) {
				j++
			}
			pieces = append(pieces, string(runes[i:j]))
			i = j
		}
	}
	return pieces
}

func hasNoSpaceScript(token string) bool {
	for _, r := range token {
		if isPairedScriptRune(r) || isWordScriptRune(r) {
			return true
		}
	}
	return false
}

// queryTerms expands tokens containing CJK/Thai-like scripts into sub-terms
// while keeping the whole token first (#75).
func queryTerms(query string) []string {
	tokens := jsSplitWhitespace(query)
	terms := make([]string, 0, len(tokens))
	seen := make(map[string]bool, len(tokens)*2)
	for _, tok := range tokens {
		terms = append(terms, tok)
		seen[tok] = true
		if !hasNoSpaceScript(tok) {
			continue
		}
		for _, piece := range tokenPieces(tok) {
			if seen[piece] {
				continue
			}
			seen[piece] = true
			terms = append(terms, piece)
		}
	}
	return terms
}

// filterStopwords is search-entries.ts filterStopwords().
func filterStopwords(terms []string) []string {
	meaningful := make([]string, 0, len(terms))
	for _, term := range terms {
		if searchStopwords[strings.ToLower(term)] || jsLen(term) <= 1 {
			continue
		}
		meaningful = append(meaningful, term)
	}
	if len(meaningful) > 0 {
		return meaningful
	}
	return terms
}

const (
	bm25K = 1.2
	bm25B = 0.75
	// bm25RelativeFloor is search-entries.ts BM25_RELATIVE_FLOOR.
	bm25RelativeFloor = 0.2
	// searchResultCap is search-entries.ts SEARCH_RESULT_CAP.
	searchResultCap = 50
	// toolArgsBudget is search-entries.ts TOOL_ARGS_BUDGET.
	toolArgsBudget = 2000
	// recallToolName is the recall tool's own name, excluded from search.
	recallToolName = "vcc_recall"
)

// term is one compiled query term.
type term struct {
	text   string
	re     *regexp.Regexp
	global *regexp.Regexp
}

func compileTerms(terms []string) []term {
	out := make([]term, 0, len(terms))
	for _, text := range terms {
		re := safeRegex(text)
		out = append(out, term{text: text, re: re, global: compileIgnoreCase(re.String()[len("(?i)"):])})
	}
	return out
}

func (t term) freqOf(text string) int {
	return len(t.global.FindAllStringIndex(text, -1))
}

// wordCount is search-entries.ts wordCount().
func wordCount(doc string) int {
	return len(jsSplitWhitespace(doc))
}

// base64RunRe is search-entries.ts BASE64_RUN: a run of base64 characters this
// long can be encoded data (an image, a file). Shorter ones (keys, tokens)
// rarely hold a chance match: a 3-letter term hits about once per 32k random
// chars. JSON, code and paths break a run with punctuation.
var base64RunRe = mustCompile(`[A-Za-z0-9+/=]{1000,}`)

// looksEncoded is search-entries.ts looksEncoded(): encoded data mixes digits
// and both cases (random base64: ~16% / 40% / 40%). Joined identifiers, hex
// and `=====` runs do not, and stay searchable. The run is all ASCII, so a
// byte walk counts the same characters TS's charCodeAt loop does.
func looksEncoded(run string) bool {
	digits, upper, lower := 0, 0, 0
	for i := 0; i < len(run); i++ {
		c := run[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'A' && c <= 'Z':
			upper++
		case c >= 'a' && c <= 'z':
			lower++
		}
	}
	n := float64(len(run))
	return float64(digits) >= n*0.05 && float64(upper) >= n*0.15 && float64(lower) >= n*0.15
}

// searchableText is search-entries.ts searchableText(): an entry's text as
// search sees it, with encoded data dropped as search engines drop overlong
// tokens. Terms match as substrings, so a short term would hit inside it
// hundreds of times, and it would count as one word of length. Only the
// search/score/snippet corpus is rewritten; storage and expand keep the
// original text.
func searchableText(msg map[string]any, entry RenderedEntry) string {
	text := entry.Summary
	if msg != nil {
		text = fullText(msg)
	}
	return jsReplaceRegexp(text, base64RunRe, func(run string, _ []string) string {
		if looksEncoded(run) {
			return "\u2026"
		}
		return run
	})
}

// bm25Context is search-entries.ts BM25Context.
type bm25Context struct {
	n       int
	avgDL   float64
	df      map[string]int
	matched [][]term
}

func buildBM25Context(docs []string, docLens []int, inStats []bool, terms []term, checkBudget func() error) (*bm25Context, error) {
	df := make(map[string]int, len(terms))
	matched := make([][]term, len(docs))
	n := 0
	totalLen := 0
	for i := 0; i < len(docs); i++ {
		if err := checkBudget(); err != nil {
			return nil, err
		}
		if inStats[i] {
			n++
			totalLen += docLens[i]
		}
		here := make([]term, 0, len(terms))
		for _, t := range terms {
			if t.re.MatchString(docs[i]) {
				if inStats[i] {
					df[t.text]++
				}
				here = append(here, t)
			}
		}
		matched[i] = here
	}
	avg := 0.0
	if n > 0 {
		avg = float64(totalLen) / float64(n)
	}
	return &bm25Context{n: n, avgDL: avg, df: df, matched: matched}, nil
}

func bm25Score(doc string, dl int, terms []term, ctx *bm25Context) float64 {
	score := 0.0
	for _, t := range terms {
		tf := t.freqOf(doc)
		if tf == 0 {
			continue
		}
		docFreq := ctx.df[t.text]
		idf := jsLog((float64(ctx.n-docFreq)+0.5)/(float64(docFreq)+0.5) + 1)
		lengthNorm := 1 - bm25B + bm25B*float64(dl)/ctx.avgDL
		tfNorm := float64(tf) * (bm25K + 1) / (float64(tf) + bm25K*lengthNorm)
		score += idf * tfNorm
	}
	return score
}

// snippetLineChars is search-entries.ts SNIPPET_LINE_CHARS: the longest
// snippet line; a longer one is cut to a window around the match, or to its
// start. A character is a UTF-16 code unit, as String.prototype.length counts
// them.
const snippetLineChars = 300

// clipLine is search-entries.ts clipLine(): a 300-unit window of a line,
// centered on `at` (a UTF-16 code-unit index) when possible, with an ellipsis
// on each cut side.
func clipLine(line string, at int) string {
	units := jsUnits(line)
	if len(units) <= snippetLineChars {
		return line
	}
	start := at - snippetLineChars/2
	if limit := len(units) - snippetLineChars; start > limit {
		start = limit
	}
	if start < 0 {
		start = 0
	}
	end := start + snippetLineChars
	out := jsFromUnits(units[start:end])
	if start > 0 {
		out = "\u2026" + out
	}
	if end < len(units) {
		out += "\u2026"
	}
	return out
}

// lineSnippet is search-entries.ts lineSnippet(): ±contextLines around the first
// matching line, each line windowed by clipLine.
func lineSnippet(text string, re *regexp.Regexp, contextLines int) (string, bool) {
	lines := jsSplitLines(text)
	matchIdx := -1
	matchAt := 0
	for i, line := range lines {
		if loc := re.FindStringIndex(line); loc != nil {
			matchIdx = i
			// `at` is the match start as a UTF-16 code-unit index, like the
			// index String.prototype.search reports.
			matchAt = jsLen(line[:loc[0]])
			break
		}
	}
	if matchIdx == -1 {
		return "", false
	}
	start := matchIdx - contextLines
	if start < 0 {
		start = 0
	}
	end := matchIdx + contextLines + 1
	if end > len(lines) {
		end = len(lines)
	}
	parts := make([]string, 0, end-start+2)
	if start > 0 {
		parts = append(parts, "...("+jsNumberString(float64(start))+" lines above)")
	}
	for i := start; i < end; i++ {
		at := 0
		if i == matchIdx {
			at = matchAt
		}
		parts = append(parts, clipLine(lines[i], at))
	}
	if end < len(lines) {
		parts = append(parts, "...("+jsNumberString(float64(len(lines)-end))+" lines below)")
	}
	return strings.Join(parts, "\n"), true
}

// toolCallArgsText is search-entries.ts toolCallArgsText(): every toolCall's
// argument text, bounded once in aggregate and excluding the recall tool's own
// arguments.
func toolCallArgsText(content any) string {
	parts := toolCallParts(content)
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		name, _ := part["name"].(string)
		if strings.ToLower(name) == recallToolName {
			continue
		}
		args, _ := part["arguments"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		if text := ExtractToolCallArgsText(args); text != "" {
			texts = append(texts, text)
		}
	}
	return Clip(strings.Join(texts, "\n"), toolArgsBudget)
}

// fullText is search-entries.ts fullText(): the searchable text of a message.
func fullText(msg map[string]any) string {
	if messageRole(msg) == "bashExecution" {
		command, _ := msg["command"].(string)
		output, _ := msg["output"].(string)
		return command + " " + output
	}
	if messageRole(msg) == "toolResult" {
		toolName, _ := msg["toolName"].(string)
		if strings.ToLower(toolName) == recallToolName {
			return ""
		}
	}
	text := TextOf(msg["content"])
	argsText := toolCallArgsText(msg["content"])
	if argsText != "" {
		return text + "\n" + argsText
	}
	return text
}

// FileIndicator is search-entries.ts's getFileIndicators() element: one
// content-bearing file call of a message plus its non-empty content line count.
type FileIndicator struct {
	ToolName  string
	Path      string
	LineCount int
	// Drillable is false when the call carries no per-file content (a
	// multi-path script edit): there is nothing to drill into.
	Drillable bool
}

// GetFileIndicators is search-entries.ts getFileIndicators(): the file calls of
// one message with their non-empty content line counts. A multi-path edit names
// its files in args.paths and carries no per-file content, so it yields one
// non-drillable indicator per path.
func GetFileIndicators(msg map[string]any) []FileIndicator {
	out := make([]FileIndicator, 0, 2)
	for _, part := range ToolCallsOf(msg) {
		args := part.Args
		drillable := IsContentBearing(args)
		_, hasCode := args["code"].(string)
		_, hasPaths := args["paths"].([]any)
		if !drillable && !(hasCode && hasPaths) {
			continue
		}
		totalText := ExtractToolCallText(args)
		nonEmpty := 0
		for _, line := range jsSplitLines(totalText) {
			if jsTrimSpace(line) != "" {
				nonEmpty++
			}
		}
		for _, path := range ExtractPaths(args) {
			out = append(out, FileIndicator{ToolName: part.Name, Path: path, LineCount: nonEmpty, Drillable: drillable})
		}
	}
	return out
}

// GetTouchedFiles is search-entries.ts getTouchedFiles(): file operations
// aggregated across entries for mode:touched.
func GetTouchedFiles(messages []map[string]any, rendered []RenderedEntry) []TouchedFile {
	order := make([]string, 0, len(messages))
	byPath := make(map[string]*TouchedFile, len(messages))
	for i, msg := range messages {
		for _, fm := range GetFileIndicators(msg) {
			index := i
			if i < len(rendered) {
				index = rendered[i].Index
			}
			file, present := byPath[fm.Path]
			if !present {
				file = &TouchedFile{Path: fm.Path}
				byPath[fm.Path] = file
				order = append(order, fm.Path)
			}
			file.Entries = append(file.Entries, FileTouch{Index: index, ToolName: fm.ToolName, Drillable: fm.Drillable})
		}
	}
	out := make([]TouchedFile, 0, len(order))
	for _, path := range order {
		out = append(out, *byPath[path])
	}
	return out
}

// capHits is search-entries.ts capHits(): bound hits to cap, reporting the
// pre-cap count so truncation is reported honestly.
func capHits(hits []SearchHit, cap int) SearchResult {
	total := len(hits)
	capped := hits
	if total > cap {
		capped = hits[:cap]
	}
	return SearchResult{Hits: capped, TotalBeforeCap: total, Truncated: len(capped) < total}
}

// SearchTuning is search-entries.ts SearchTuning.
type SearchTuning struct {
	RelativeFloor float64
	Cap           int
}

// SearchEntriesDetailed is search-entries.ts searchEntriesDetailed().
func SearchEntriesDetailed(entries []RenderedEntry, messages []map[string]any, query string, tuning SearchTuning) (SearchResult, error) {
	if jsTrimSpace(query) == "" {
		return SearchResult{Hits: renderAll(entries), TotalBeforeCap: len(entries)}, nil
	}
	relativeFloor := tuning.RelativeFloor
	if relativeFloor == 0 {
		relativeFloor = bm25RelativeFloor
	}
	cap := tuning.Cap
	if cap == 0 {
		cap = searchResultCap
	}
	rawQuery := jsTrimSpace(query)
	deadline := nowMillis() + searchBudgetMillis
	nudges := 0
	checkBudget := func() error {
		nudges++
		// Checking the clock per entry would dominate the scan, so the
		// deadline is sampled every 64 entries (a documented deviation).
		if nudges%64 != 0 {
			return nil
		}
		if nowMillis() > deadline {
			return fmt.Errorf("Search aborted: query exceeded %dms. Use fewer or more specific words; "+
				"for a regex, avoid nested quantifiers such as (a+)+.", searchBudgetMillis)
		}
		return nil
	}

	if looksLikeRegex(rawQuery) {
		re := safeRegex(rawQuery)
		hits := make([]SearchHit, 0, len(entries))
		for i, entry := range entries {
			if err := checkBudget(); err != nil {
				return SearchResult{}, err
			}
			var msg map[string]any
			if i < len(messages) {
				msg = messages[i]
			}
			text := searchableText(msg, entry)
			filePart := strings.Join(entry.Files, " ")
			hay := entry.Role + " " + text + " " + filePart
			if re.MatchString(hay) {
				hit := SearchHit{RenderedEntry: entry, MatchCount: 1}
				if snip, ok := lineSnippet(text, re, 2); ok {
					hit.Snippet = snip
					hit.HasSnippet = true
				}
				hits = append(hits, hit)
			}
		}
		if len(hits) > 0 {
			return capHits(hits, cap), nil
		}
	}

	rawTerms := queryTerms(rawQuery)
	terms := filterStopwords(rawTerms)
	snipRe := snippetRegex(terms)

	docs := make([]string, 0, len(entries))
	for i, entry := range entries {
		var msg map[string]any
		if i < len(messages) {
			msg = messages[i]
		}
		text := searchableText(msg, entry)
		filePart := strings.Join(entry.Files, " ")
		docs = append(docs, entry.Role+" "+text+" "+filePart)
	}

	compiled := compileTerms(terms)
	docLens := make([]int, len(docs))
	inStats := make([]bool, len(entries))
	for i, doc := range docs {
		docLens[i] = wordCount(doc)
		inStats[i] = !entries[i].Attached
	}
	ctx, err := buildBM25Context(docs, docLens, inStats, compiled, checkBudget)
	if err != nil {
		return SearchResult{}, err
	}

	scored := make([]scoredHit, 0, len(entries))
	for i, entry := range entries {
		if err := checkBudget(); err != nil {
			return SearchResult{}, err
		}
		here := ctx.matched[i]
		if len(here) == 0 {
			continue
		}
		score := bm25Score(docs[i], docLens[i], here, ctx)
		var msg map[string]any
		if i < len(messages) {
			msg = messages[i]
		}
		text := searchableText(msg, entry)
		hit := SearchHit{RenderedEntry: entry, MatchCount: len(here)}
		if snip, ok := lineSnippet(text, snipRe, 2); ok {
			hit.Snippet = snip
			hit.HasSnippet = true
		}
		scored = append(scored, scoredHit{hit: hit, score: score})
	}

	stableSortByScore(scored)

	effective := make(map[string]bool, len(terms))
	for _, t := range terms {
		effective[strings.ToLower(t)] = true
	}
	filtered := scored
	if len(effective) >= 2 {
		filtered = applyRelativeFloor(scored, relativeFloor)
	}
	hits := make([]SearchHit, 0, len(filtered))
	for _, item := range filtered {
		hits = append(hits, item.hit)
	}
	return capHits(hits, cap), nil
}

// renderAll turns entries into hits with no query.
func renderAll(entries []RenderedEntry) []SearchHit {
	out := make([]SearchHit, 0, len(entries))
	for _, entry := range entries {
		out = append(out, SearchHit{RenderedEntry: entry})
	}
	return out
}

// SearchEntries is search-entries.ts searchEntries(): the hits only.
func SearchEntries(entries []RenderedEntry, messages []map[string]any, query string) []SearchHit {
	result, err := SearchEntriesDetailed(entries, messages, query, SearchTuning{})
	if err != nil {
		return nil
	}
	return result.Hits
}

// applyRelativeFloor is search-entries.ts applyRelativeFloor().
func applyRelativeFloor(scored []scoredHit, floor float64) []scoredHit {
	if len(scored) == 0 {
		return scored
	}
	top := scored[0].score
	if top <= 0 {
		return scored
	}
	out := make([]scoredHit, 0, len(scored))
	for _, item := range scored {
		if item.score >= top*floor {
			out = append(out, item)
		}
	}
	return out
}

// snippetRegex is search-entries.ts snippetRegex(): any term, case-insensitive.
func snippetRegex(terms []string) *regexp.Regexp {
	alternatives := make([]string, 0, len(terms))
	for _, t := range terms {
		source := safeRegex(t).String()
		alternatives = append(alternatives, strings.TrimPrefix(source, "(?i)"))
	}
	re, err := regexp.Compile("(?i)" + strings.Join(alternatives, "|"))
	if err != nil {
		return compileIgnoreCase(escapeRegexp(strings.Join(terms, " ")))
	}
	return re
}

// utf8Len is the rune count, used where the TS code counts characters.
func utf8Len(s string) int { return utf8.RuneCountInString(s) }

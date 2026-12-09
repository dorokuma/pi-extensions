// Package toolguard — bash read-only abuse guard.
//
// Goal (v1): stop the recurring failure mode where a `pig` agent uses the bash
// tool for read-only file access / text search (cat/sed -n/head/tail/nl/rg/...)
// despite native read/grep/codemode tools being available. The guard is a hard
// engineering guard, not a prompt hint: on a confident match it returns a
// tool_call block map with an actionable reason.
//
// Policy, not a sandbox: this guard is an intentional Fail-Open policy guard
// that corrects model inertia toward native tools. It is NOT an adversarial
// security sandbox. It deliberately lets through constructs that are hard to
// classify safely and are not the targeted failure mode, including: `find`;
// shell control flow (`if`/`for`/`while`/`case`/...); `eval`/`exec`;
// `python -c`; process substitution `<(...)`/`>(...)`; heredoc script bodies
// fed to a shell (`bash <<EOF`); arithmetic-embedded substitutions
// (`$(( $(...) ))`); and commands with non-helper sibling segments such as
// `git status && head` or `cat a.go; date`.
//
// Design invariants:
//   - Fail-Open: anything the lexer/analyser cannot confidently classify is
//     allowed. Parsing errors, unclosed quotes, control flow, process
//     substitution, `python -c`, `find`, and complex nested structures pass.
//   - Zero external dependencies, pure Go lexical analysis. No substring
//     matching: the command WORD decides (git grep -> "git", allowed).
//   - Hot path (tool_call) issues NO host RPC: once a local session snapshot
//     exists the session id comes from the SDK's lock-held ctx.GetSessionID()
//     (no RPC), and the active-tool snapshot / codemode-degradation bit are
//     looked up per session under an RWMutex. Before any snapshot exists the
//     guard uses conservative defaults without consulting the host. State is
//     refreshed/updated only on session_start/before_agent_start/tool_result.
//   - Role/mode switches are read ONLY from the extension process environment
//     (os.Getenv); a command-line prefix such as `DISPATCH_ROLE=verifier cat f`
//     is a VAR=val assignment stripped during analysis and cannot grant an
//     exemption.
//
// Residual boundary (deliberately NOT blocked): `find` (native find is
// allowed), `if`/`for`/`while`/`case` shells, `python -c`, bare parens, brace
// groups / function bodies, process substitution `<(...)` / `>(...)`, and any
// multi-layer nesting. These are detected and Fail-Open on purpose.
package toolguard

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// ===== MODE / ROLE SWITCHES =====

type guardMode int

const (
	// modeFailOpen means the guard is disabled (off/0/false/disabled), the env
	// value is unrecognised, or a verifier is exempt by default.
	modeFailOpen        guardMode = iota
	modeAudit                     // classify, log, but always allow
	modeEnforce                   // default enforce (non-verifier)
	modeEnforceExplicit           // PIG_BASH_READ_GUARD explicitly == "enforce"; overrides verifier exemption
)

// parseGuardMode reads only the extension process environment. It never looks
// at the command text, so a `DISPATCH_ROLE=verifier cat f` prefix cannot spoof
// the verifier exemption.
func parseGuardMode() guardMode {
	raw := os.Getenv("PIG_BASH_READ_GUARD")
	v := strings.ToLower(strings.TrimSpace(raw))
	verifier := os.Getenv("DISPATCH_ROLE") == "verifier"
	switch v {
	case "off", "0", "false", "disabled":
		return modeFailOpen
	case "audit":
		if verifier {
			return modeFailOpen
		}
		return modeAudit
	case "enforce":
		return modeEnforceExplicit
	case "":
		// Default is enforce, but a verifier is exempt unless enforce was
		// set explicitly (the case above).
		if verifier {
			return modeFailOpen
		}
		return modeEnforce
	default:
		// Unrecognised value: Fail-Open.
		return modeFailOpen
	}
}

// ===== ACTIVE-TOOL SNAPSHOT & CODEMDEGRADED STATE =====

type toolFlags struct {
	read     bool
	grep     bool
	codemode bool
}

// defaultToolFlags is the conservative fallback when no snapshot exists yet:
// assume the native read tool is available, grep/codemode are not.
func defaultToolFlags() toolFlags {
	return toolFlags{read: true, grep: false, codemode: false}
}

func flagsFromActive(active []string) toolFlags {
	f := toolFlags{}
	for _, name := range active {
		switch name {
		case "read":
			f.read = true
		case "grep":
			f.grep = true
		case "codemode":
			f.codemode = true
		}
	}
	return f
}

// sessionState holds the tool snapshot and codemode-degradation bit for one
// session. It is never shared across sessions: a tool_call handler uses the
// session id from its own sdk.Context to look up exactly this record.
type sessionState struct {
	snap     toolFlags
	hasSnap  bool
	degraded bool
}

// maxTrackedSessions bounds the per-instance session map. A long-lived
// extension must not accumulate an unbounded number of session records: once
// more than this many distinct ids are tracked, the oldest slots are evicted
// (FIFO by insertion) so the map cannot grow without limit. Eviction only drops
// idle records; a session that is refreshed again re-creates its slot.
const maxTrackedSessions = 256

// guardState is the extension-instance state shared by event handlers. Every
// field is protected by mu; there is no instance-wide "current" session or
// shared snapshot, so two interleaved sessions cannot cross-contaminate.
type guardState struct {
	mu       sync.RWMutex
	sessions map[string]*sessionState
	// order records insertion order for FIFO eviction when the map exceeds
	// maxTrackedSessions. Caller must hold g.mu for writing.
	order []string
}

func newGuardState() *guardState {
	return &guardState{sessions: make(map[string]*sessionState)}
}

// sessionRecord returns the mutable state for sessionID, creating it on first
// use and evicting the oldest slots when the map grows past the cap. A HIT on
// an already-tracked session moves it to the tail of order (LRU touch): a
// session that keeps refreshing is never evicted by the FIFO sweep of idle
// records. Caller must hold g.mu for writing.
func (g *guardState) sessionRecord(sessionID string) *sessionState {
	s, ok := g.sessions[sessionID]
	if ok {
		// LRU touch: rebuild order with the hit moved to the tail (O(n),
		// n <= maxTrackedSessions; correctness first).
		order := g.order[:0]
		for _, id := range g.order {
			if id != sessionID {
				order = append(order, id)
			}
		}
		g.order = append(order, sessionID)
		return s
	}
	s = &sessionState{}
	g.sessions[sessionID] = s
	g.order = append(g.order, sessionID)
	if len(g.sessions) > maxTrackedSessions {
		g.evictOverflow()
	}
	return s
}

// evictOverflow drops the oldest session slots until the map is back at the
// cap. Caller must hold g.mu for writing.
func (g *guardState) evictOverflow() {
	for len(g.sessions) > maxTrackedSessions && len(g.order) > 0 {
		oldest := g.order[0]
		g.order = g.order[1:]
		if _, ok := g.sessions[oldest]; ok {
			delete(g.sessions, oldest)
		}
	}
}

// refresh is called from session_start / before_agent_start. It records the
// active-tool snapshot for THIS session only; an empty session id is ignored
// (never written under the "" key, so unknown sessions cannot be confused).
func (g *guardState) refresh(snapshot toolFlags, sessionID string) {
	if sessionID == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessionRecord(sessionID)
	s.snap = snapshot
	s.hasSnap = true
}

// hasAnySession reports whether any refresh has been seen. When it is false
// the guard has never recorded a session, so a tool_call uses the conservative
// default snapshot without consulting the context (and never asks the host).
func (g *guardState) hasAnySession() bool {
	g.mu.RLock()
	n := len(g.sessions)
	g.mu.RUnlock()
	return n > 0
}

// readForSession returns the snapshot and degradation flag for sessionID.
// When the id is empty (session cannot be determined), it returns the
// conservative defaults and never touches any shared slot. When the tracked
// session has no snapshot yet (hasSnap == false), it also uses the
// conservative defaults, but a degradation already recorded for the session is
// kept (never silently drops a sandbox failure just because the tool snapshot
// has not been refreshed yet).
func (g *guardState) readForSession(sessionID string) (toolFlags, bool) {
	if sessionID == "" {
		return defaultToolFlags(), false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	s, ok := g.sessions[sessionID]
	if !ok || !s.hasSnap {
		if ok {
			return defaultToolFlags(), s.degraded
		}
		return defaultToolFlags(), false
	}
	return s.snap, s.degraded
}

// onCodemodeResult implements the degradation state machine:
//   - isError AND the host "Script error:" diagnostic section opens with
//     "Script sandbox failed:" -> degraded = true
//   - next result on the same session: not error AND text starts with
//     "Script completed" -> degraded = false
//
// Ordinary failures (syntax errors/timeouts/OOM: a bare "Script failed",
// "Script timed out", "Script aborted") and script-output text never set
// the flag.
func (g *guardState) onCodemodeResult(sessionID string, isError bool, text string) {
	if sessionID == "" {
		return // unknown session: never write a degraded[""] shared slot
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessionRecord(sessionID)
	s.degraded = computeDegraded(s.degraded, isError, text)
}

// computeDegraded is the pure transition, kept separate for table tests.
//
// The real PiG codemode sandbox failure text is ordered:
//
//	Script failed
//	Wall time ...
//	Output:
//	... (optional <console_output>...</console_output>) ...
//	Script error:
//	Script sandbox failed: ...
//
// A sandbox failure is recognised only when isError is true and
// "Script sandbox failed:" opens the host "Script error:" diagnostic section
// (its first non-blank line). When the text carries no such diagnostic
// section, the marker must open the text's first line and the text must have
// no console-output/Output block. Text printed by the script (through
// text()/console.log()), an exception stack deeper in the diagnostics, or a
// message that merely mentions the phrase never degrades.
func computeDegraded(current bool, isError bool, text string) bool {
	if isError && hasSandboxFailureDiagnostic(text) {
		return true
	}
	if !isError && strings.HasPrefix(strings.TrimSpace(text), "Script completed") {
		return false
	}
	return current
}

// hasSandboxFailureDiagnostic reports whether "Script sandbox failed:" opens
// the host "Script error:" diagnostic section of a failed-codemode text.
// The host emits exactly ONE line-start "Script error:" section. We count
// markers over the WHOLE text, never truncating at the last "</console_output>"
// or "Output:": an ordinary exception stack can embed such a separator and a
// forged "Script error:\nScript sandbox failed:" section, and truncating to
// the last separator would isolate that fake section as the sole marker and
// wrongly degrade. Counting all markers keeps both visible. If more than one
// appears the origin is ambiguous (a forged section mixed with a real
// diagnostic), so the caller conservatively keeps the previous state. With
// exactly one marker, only a "Script sandbox failed:" opener on its first
// non-blank line degrades — an ordinary "Error: ..." exception never does.
func hasSandboxFailureDiagnostic(text string) bool {
	const marker = "Script sandbox failed:"
	starts := scriptErrorStarts(text)
	if len(starts) > 1 {
		// More than one line-start "Script error:" anywhere in the full text
		// (output, console block, or exception stack) is ambiguous: stay
		// conservative and keep the previous degraded state.
		return false
	}
	if len(starts) == 1 {
		return firstNonBlankLineHasPrefix(text[starts[0]:], marker)
	}
	if strings.Contains(text, "<console_output>") || strings.Contains(text, "Output:") {
		return false
	}
	// Bare single-line fixture (no host diagnostic section, no output block):
	// the text's FIRST line must start with "Script failed" (so a prefix of
	// noise never matches) AND carry the marker, e.g. the compact table
	// fixture "Script failed: Script sandbox failed: oom".
	line := text
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "Script failed") &&
		strings.Contains(line, marker)
}

// firstNonBlankLineHasPrefix reports whether the first non-blank line of s
// (whitespace-trimmed) starts with prefix. The section-opener line itself
// ("Script error:" when s starts there) is skipped, as are blank lines
// between it and the diagnostic text; the marker must open one of the
// remaining lines, never sit mid-message.
func firstNonBlankLineHasPrefix(s, prefix string) bool {
	const label = "Script error:"
	for len(s) > 0 {
		nl := strings.IndexByte(s, '\n')
		var line string
		if nl >= 0 {
			line, s = s[:nl], s[nl+1:]
		} else {
			line, s = s, ""
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed == label {
			continue
		}
		return strings.HasPrefix(trimmed, prefix)
	}
	return false
}

// scriptErrorStarts returns the byte offsets of every line-start
// "Script error:" marker in the WHOLE text (offset 0 included), regardless of
// console/output separators. The host writes exactly one such marker at the
// end of a failed result; more than one means a forged section is mixed with a
// real diagnostic and the origin is ambiguous.
func scriptErrorStarts(text string) []int {
	const label = "Script error:"
	var starts []int
	for i := 0; i < len(text); {
		nl := strings.IndexByte(text[i:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = len(text)
		} else {
			lineEnd = i + nl
		}
		line := text[i:lineEnd]
		trimmed := strings.TrimLeft(line, " \t\r")
		if strings.HasPrefix(trimmed, label) {
			starts = append(starts, i+(len(line)-len(trimmed)))
		}
		if nl < 0 {
			break
		}
		i = lineEnd + 1
	}
	return starts
}

// ===== SHELL LEXER =====

type tokenKind int

const (
	tokWord tokenKind = iota
	tokPipe
	tokAndAnd
	tokOrOr
	tokSemi
	tokAmp
	tokNewline
	tokRedirIn
	tokRedirOut
	tokRedirAppend
	tokRedirAll
	tokHeredoc    // `<<EOF` / `<<-EOF`: input is a heredoc, NOT a file read
	tokHereString // `<<<word`
	tokProcSub    // `<(...)`
)

type shellToken struct {
	kind   tokenKind
	text   string   // word literal, or operator source text
	subs   []string // `$()` / backtick bodies found inside this word
	end    int      // source position just after this token (for fd-prefix adjacency)
	quoted bool     // word contained a quote char (a quoted digit is not an fd prefix)
}

// pendingHeredoc is one `<<`/`<<-` declaration awaiting its body after the
// next newline. delim is the raw terminator word (quotes already resolved),
// stripTabs reports the `<<-` form (leading tabs are ignored on the terminator).
type pendingHeredoc struct {
	delim     string
	stripTabs bool
}

type lexer struct {
	in              string
	pos             int
	failed          bool             // unclosed quote/paren: Fail-Open
	unsupported     bool             // unsupported shell construct: Fail-Open
	pendingHeredocs []pendingHeredoc // FIFO of heredoc bodies to consume at newline
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isWordBreak reports characters that end a bare word at top level.
// '(' and ')' are breaks so the tokenize main loop can see bare parens and
// fail open instead of silently folding them into the previous word.
func isWordBreak(c byte) bool {
	return isSpace(c) || c == '\n' || c == ';' || c == '|' || c == '&' || c == '<' || c == '>' || c == '(' || c == ')' || c == '{' || c == '}'
}

func (l *lexer) scanDollarParen() (string, bool) {
	// l.pos points at '$', l.pos+1 == '('.
	start := l.pos + 2
	depth := 1
	i := start
	quote := byte(0)
	for i < len(l.in) {
		c := l.in[i]
		if quote != 0 {
			if quote == '"' && c == '\\' {
				i += 2
				continue
			}
			if c == quote {
				quote = 0
			}
			i++
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			i++
		case '\\':
			i += 2
		case '(':
			depth++
			i++
		case ')':
			depth--
			if depth == 0 {
				sub := l.in[start:i]
				l.pos = i + 1
				return sub, true
			}
			i++
		default:
			i++
		}
	}
	return "", false // unclosed: caller falls back to literal
}

func (l *lexer) scanBacktick() (string, bool) {
	start := l.pos + 1
	i := start
	for i < len(l.in) {
		c := l.in[i]
		if c == '\\' {
			i += 2
			continue
		}
		if c == '`' {
			sub := l.in[start:i]
			l.pos = i + 1
			return sub, true
		}
		i++
	}
	return "", false
}

// scanWord reads one word, resolving quotes/escapes and collecting nested
// command bodies.
func (l *lexer) scanWord() shellToken {
	var w shellToken
	var buf strings.Builder
	for l.pos < len(l.in) {
		c := l.in[l.pos]
		switch c {
		case '\\':
			// An escape sequence is a quoted construct: a digit reached
			// through `\1` is a filename, never an fd prefix.
			w.quoted = true
			l.pos++
			if l.pos < len(l.in) {
				buf.WriteByte(l.in[l.pos])
				l.pos++
			} else {
				buf.WriteByte('\\')
			}
		case '\'':
			// Single quotes: everything literal, including $()/backticks.
			w.quoted = true
			l.pos++
			start := l.pos
			for l.pos < len(l.in) && l.in[l.pos] != '\'' {
				l.pos++
			}
			buf.WriteString(l.in[start:l.pos])
			if l.pos < len(l.in) {
				l.pos++ // closing quote
			} else {
				l.failed = true
			}
		case '"':
			w.quoted = true
			l.pos++
			for l.pos < len(l.in) && l.in[l.pos] != '"' {
				d := l.in[l.pos]
				if d == '\\' {
					l.pos++
					if l.pos < len(l.in) {
						buf.WriteByte(l.in[l.pos])
						l.pos++
					}
					continue
				}
				if d == '$' && l.pos+1 < len(l.in) && l.in[l.pos+1] == '(' {
					// Arithmetic expansion inside double quotes is likewise a
					// literal value, not a command substitution.
					if l.pos+2 < len(l.in) && l.in[l.pos+2] == '(' {
						buf.WriteString("$(")
						l.pos += 2
						depth := 1
						for l.pos < len(l.in) {
							switch l.in[l.pos] {
							case '(':
								depth++
							case ')':
								depth--
							}
							buf.WriteByte(l.in[l.pos])
							l.pos++
							if depth == 0 {
								break
							}
						}
						if depth != 0 {
							l.failed = true
						}
						continue
					}
					if sub, ok := l.scanDollarParen(); ok {
						w.subs = append(w.subs, sub)
						continue
					}
					l.failed = true
				}
				if d == '`' {
					if sub, ok := l.scanBacktick(); ok {
						w.subs = append(w.subs, sub)
						continue
					}
					l.failed = true
				}
				buf.WriteByte(l.in[l.pos])
				l.pos++
			}
			if l.pos < len(l.in) {
				l.pos++ // closing quote
			} else {
				l.failed = true
			}
		case '$':
			if l.pos+1 < len(l.in) && l.in[l.pos+1] == '(' {
				// Arithmetic expansion `$((...))` is a literal value, NOT a
				// command substitution. Consume it verbatim into the word and
				// never collect it into subs.
				if l.pos+2 < len(l.in) && l.in[l.pos+2] == '(' {
					buf.WriteString("$(")
					l.pos += 2
					depth := 1
					for l.pos < len(l.in) {
						switch l.in[l.pos] {
						case '(':
							depth++
						case ')':
							depth--
						}
						buf.WriteByte(l.in[l.pos])
						l.pos++
						if depth == 0 {
							break
						}
					}
					if depth != 0 {
						l.failed = true // unclosed arithmetic expansion
					}
					continue
				}
				if sub, ok := l.scanDollarParen(); ok {
					w.subs = append(w.subs, sub)
					continue
				}
				l.failed = true
			}
			buf.WriteByte('$')
			l.pos++
		case '`':
			if sub, ok := l.scanBacktick(); ok {
				w.subs = append(w.subs, sub)
				continue
			}
			l.failed = true
			buf.WriteByte('`')
			l.pos++
		default:
			if isWordBreak(c) {
				w.text = buf.String()
				w.end = l.pos
				return w
			}
			buf.WriteByte(c)
			l.pos++
		}
	}
	w.text = buf.String()
	w.end = l.pos
	return w
}

// consumeHeredocs consumes the bodies of all queued heredocs, one line at a
// time, FIFO. It must be called with l.pos just after the declaration-line
// newline. A `<<` terminator must match the delimiter exactly; `<<-` strips
// only leading tabs before comparing. No TrimSpace is applied, so a body line
// with a leading space (`  EOF`) never ends a `<<EOF` heredoc.
func (l *lexer) consumeHeredocs() {
	for _, h := range l.pendingHeredocs {
		found := false
		for l.pos < len(l.in) {
			start := l.pos
			for l.pos < len(l.in) && l.in[l.pos] != '\n' {
				l.pos++
			}
			line := l.in[start:l.pos]
			if l.pos < len(l.in) {
				l.pos++ // consume the newline, keep statement semantics
			}
			candidate := line
			if h.stripTabs {
				candidate = strings.TrimLeft(candidate, "\t")
			}
			if candidate == h.delim {
				found = true
				break
			}
		}
		if !found {
			l.failed = true // unterminated heredoc: Fail-Open
			return
		}
	}
	l.pendingHeredocs = nil
}

// fdDupTailLen reports the length of the fd-duplication tail starting at
// in[pos] (e.g. "&1", "&2", "&10", "&-"), or 0 when there is none. The
// target is consumed by the tokenizer and must not become a filename operand.
func fdDupTailLen(in string, pos int) int {
	if pos >= len(in) || in[pos] != '&' {
		return 0
	}
	if pos+1 < len(in) && in[pos+1] == '-' {
		return 2
	}
	j := pos + 1
	for j < len(in) && isDigit(in[j]) {
		j++
	}
	if j > pos+1 {
		return j - pos
	}
	return 0
}

// tokenize performs a single pass, emitting words and operators. It returns
// ok=false when the input has an unclosed quote/paren/heredoc, an unsupported
// shell construct, or when a loop iteration makes no forward progress; in all
// those cases the caller fails open.
func tokenize(command string) ([]shellToken, bool) {
	l := &lexer{in: command}
	var out []shellToken
	push := func(k tokenKind) { out = append(out, shellToken{kind: k}) }

	for l.pos < len(l.in) {
		startPos := l.pos
		c := l.in[l.pos]
		if isSpace(c) {
			l.pos++ // explicit forward progress
			continue
		}
		switch c {
		case '\n':
			push(tokNewline)
			l.pos++
			if len(l.pendingHeredocs) > 0 {
				l.consumeHeredocs()
			}
		case '#':
			// Comment: skip to end of line (only at a token boundary, which is
			// where the main loop sits).
			for l.pos < len(l.in) && l.in[l.pos] != '\n' {
				l.pos++
			}
		case ';':
			push(tokSemi)
			l.pos++
		case '&':
			if l.pos+1 < len(l.in) && l.in[l.pos+1] == '&' {
				push(tokAndAnd)
				l.pos += 2
			} else if l.pos+1 < len(l.in) && l.in[l.pos+1] == '>' {
				push(tokRedirAll)
				l.pos += 2
			} else {
				push(tokAmp)
				l.pos++
			}
		case '|':
			if l.pos+1 < len(l.in) && l.in[l.pos+1] == '|' {
				push(tokOrOr)
				l.pos += 2
			} else {
				push(tokPipe)
				l.pos++
			}
		case '(', ')', '{', '}':
			// Bare subshells, brace groups and function bodies are unsupported
			// structures: consume the character and Fail-Open immediately.
			l.unsupported = true
			l.pos++
		case '<':
			switch {
			case l.pos+1 < len(l.in) && l.in[l.pos+1] == '<':
				if l.pos+2 < len(l.in) && l.in[l.pos+2] == '<' {
					dropTrailingFdWord(&out, l.pos)
					push(tokHereString)
					l.pos += 3
					break
				}
				// heredoc: <<EOF / <<-EOF. Queue the delimiter and keep scanning
				// the declaration line; the body is consumed at the newline.
				// A directly-adjacent unquoted decimal word before `<<` is an fd
				// prefix (`10<<<x`), not a filename operand.
				dropTrailingFdWord(&out, l.pos)
				l.pos += 2
				stripTabs := false
				if l.pos < len(l.in) && l.in[l.pos] == '-' {
					stripTabs = true
					l.pos++
				}
				for l.pos < len(l.in) && isSpace(l.in[l.pos]) {
					l.pos++
				}
				delim := l.scanWord().text
				if delim == "" {
					l.failed = true
					break
				}
				l.pendingHeredocs = append(l.pendingHeredocs, pendingHeredoc{delim: delim, stripTabs: stripTabs})
				push(tokHeredoc)
			case l.pos+1 < len(l.in) && l.in[l.pos+1] == '(':
				// <(...) process substitution: unsupported -> Fail-Open.
				l.unsupported = true
				l.pos += 2
			case fdDupTailLen(l.in, l.pos+1) > 0:
				// <&3 / <&10 : fd duplication, no filename operand follows.
				dropTrailingFdWord(&out, l.pos)
				l.pos++
				l.pos += fdDupTailLen(l.in, l.pos)
			default:
				// optional fd prefix (0< file) — drop the pending numeric word.
				dropTrailingFdWord(&out, l.pos)
				push(tokRedirIn)
				l.pos++
			}
		case '>':
			if l.pos+1 < len(l.in) && l.in[l.pos+1] == '(' {
				// >(...) process substitution: unsupported -> Fail-Open.
				l.unsupported = true
				l.pos += 2
				break
			}
			// optional fd prefix (2> err / 2>&1) — drop a directly-adjacent,
			// unquoted numeric word; a spaced or quoted digit is a filename.
			dropTrailingFdWord(&out, l.pos)
			fdDup := false
			if l.pos+1 < len(l.in) && l.in[l.pos+1] == '>' {
				l.pos += 2
				if n := fdDupTailLen(l.in, l.pos); n > 0 {
					fdDup = true
					l.pos += n
				}
				if !fdDup {
					push(tokRedirAppend)
				}
			} else {
				l.pos++
				if n := fdDupTailLen(l.in, l.pos); n > 0 {
					fdDup = true
					l.pos += n
				}
				if !fdDup {
					push(tokRedirOut)
				}
			}
		default:
			w := l.scanWord()
			out = append(out, w)
		}
		if l.failed || l.unsupported {
			return nil, false
		}
		// Anti-infinite-loop guard: every iteration must move forward.
		if l.pos <= startPos {
			return nil, false
		}
	}
	// A declaration whose body never terminated is a Fail-Open boundary.
	if l.failed || len(l.pendingHeredocs) > 0 {
		return nil, false
	}
	return out, true
}

// dropTrailingFdWord removes a trailing all-decimal word token that is an fd
// prefix for a redirection (e.g. "2" in "2>err", "10" in "10>out"). It is
// only a prefix when the digits are DIRECTLY adjacent to the operator in the
// source (redirPos is the operator's position, so last.end == redirPos means
// no whitespace) and the word was not quoted. A spaced ("10" >out), escaped
// ("\1>out") or quoted digit is a filename operand. This keeps `cat 1 >out`
// and `cat \1>out` blocking while recognising `cat 2>&1 a.go` and `cat 10>out`
// fd redirection without swallowing a real operand.
func dropTrailingFdWord(toks *[]shellToken, redirPos int) {
	n := len(*toks)
	if n == 0 {
		return
	}
	last := (*toks)[n-1]
	if last.kind != tokWord || last.text == "" || last.quoted || last.end != redirPos {
		return
	}
	if !allDigits(last.text) {
		return
	}
	*toks = (*toks)[:n-1]
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

// ===== STATEMENT / PIPELINE SPLITTING =====

type statement struct {
	stages [][]shellToken // split by '|'
}

func splitStatements(toks []shellToken) []statement {
	var stmts []statement
	cur := statement{}
	cur.stages = append(cur.stages, nil)
	flush := func() {
		stmts = append(stmts, cur)
		cur = statement{}
		cur.stages = append(cur.stages, nil)
	}
	for _, t := range toks {
		switch t.kind {
		case tokSemi, tokAndAnd, tokOrOr, tokAmp, tokNewline:
			flush()
		case tokPipe:
			cur.stages = append(cur.stages, nil)
		default:
			idx := len(cur.stages) - 1
			cur.stages[idx] = append(cur.stages[idx], t)
		}
	}
	// Flush the trailing statement (no trailing separator).
	stmts = append(stmts, cur)
	// Only keep statements that hold at least one token.
	var kept []statement
	for _, s := range stmts {
		has := false
		for _, st := range s.stages {
			if len(st) > 0 {
				has = true
			}
		}
		if has {
			kept = append(kept, s)
		}
	}
	return kept
}

// ===== STAGE ANALYSIS =====

type stageRole int

const (
	roleUnknown stageRole = iota // passthrough: build/test/git/system/unknown
	roleBannedRead
	roleBannedSearch
	roleHelper             // echo/printf/true/cd/pwd/ls/: (not a laundering stage)
	roleSideEffectExternal // psql/mysql/sqlite3/nc/curl/ssh/... downstream: allow the pipeline (never tee/xargs)
	roleControlFlow        // if/for/while/case/... : allow the whole command
)

type guardHit struct {
	read bool
	cmd  string
	// Deliberately no raw command text: hits must never carry user input,
	// so no secret/search term can leak into a reason or audit line.
}

type stageAnalysis struct {
	role      stageRole
	available bool // tool replacement available in the snapshot
	hit       guardHit
}

type parsedStage struct {
	words        []string
	subs         []string
	inputFile    bool
	heredoc      bool
	outputTarget string
	procSub      bool
	controlFlow  bool
	pendingInput bool // set by tokRedirIn, consumed by the next word
}

func parseStage(toks []shellToken) parsedStage {
	var p parsedStage
	redirTarget := false
	for _, t := range toks {
		switch t.kind {
		case tokWord:
			if redirTarget {
				if p.outputTarget != "" {
					// a second redirection target in the same stage: still an
					// output redirect, keep the first for /dev/null checks.
					_ = t.text
				}
				// Distinguish input vs output target via the flag below.
				if p.pendingInput {
					p.inputFile = true
					p.pendingInput = false
				} else {
					if p.outputTarget == "" {
						p.outputTarget = t.text
					}
				}
				redirTarget = false
				continue
			}
			p.words = append(p.words, t.text)
			p.subs = append(p.subs, t.subs...)
		case tokRedirIn:
			redirTarget = true
			p.pendingInput = true
		case tokRedirOut, tokRedirAppend, tokRedirAll, tokHereString:
			redirTarget = true
		case tokHeredoc:
			// The lexer already dropped a directly-adjacent fd prefix via
			// dropTrailingFdWord. Do NOT drop a decimal word here: a spaced
			// file operand (`cat 1 <<EOF`) is a real filename, not an fd.
			p.heredoc = true
		case tokProcSub:
			p.procSub = true
		}
	}
	return p
}

func isVarAssign(w string) bool {
	eq := strings.IndexByte(w, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := w[i]
		switch {
		case c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// stripWrappers removes leading VAR=val assignments and well-known wrappers
// (sudo/env/command/time/nohup with their common flags).
func stripWrappers(words []string) []string {
	// Drop empty words ('' / ""): path.Base("") is ".", which the old
	// code treated as a control-flow `source` and used to waive the whole
	// command. Empty words are never commands and never control flow.
	for len(words) > 0 && (words[0] == "" || isVarAssign(words[0])) {
		words = words[1:]
	}
	for {
		if len(words) == 0 {
			return words
		}
		base := path.Base(words[0])
		switch base {
		case "sudo":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				if (words[0] == "-u" || words[0] == "--user") && len(words) > 1 {
					words = words[2:]
				} else {
					words = words[1:]
				}
			}
		case "env":
			words = words[1:]
			for len(words) > 0 && (isVarAssign(words[0]) || strings.HasPrefix(words[0], "-")) {
				if (words[0] == "-u" || words[0] == "--unset") && len(words) > 1 {
					words = words[2:]
				} else {
					words = words[1:]
				}
			}
		case "command":
			// Only `command`'s OWN immediately-following options are scanned: the
			// first non-option word (or `--`) ends the option region. `command -v` /
			// `-V` are built-in tool queries (e.g. `command -v grep`): a trusted
			// query sentinel. A later command's own flags (`command grep -v p a.go`,
			// `command cat -v a.go`) belong to grep/cat, NOT to `command`, so they are
			// stripped normally and the wrapped command is analysed.
			words = words[1:]
			for len(words) > 0 {
				a := words[0]
				if !strings.HasPrefix(a, "-") {
					break // first positional: `command`'s option region ended
				}
				if a == "--" {
					words = words[1:] // option terminator; the next word is the command
					break
				}
				if strings.ContainsRune(a, 'v') || strings.ContainsRune(a, 'V') {
					return nil // trustedQuery sentinel: command -v/-V
				}
				words = words[1:]
			}
		case "time":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				// GNU time's -f/--format and -o/--output take a value; never
				// mistake that value (e.g. `cat`) for the wrapped command.
				if (words[0] == "-f" || words[0] == "-o" ||
					words[0] == "--format" || words[0] == "--output") && len(words) > 1 {
					words = words[2:]
				} else {
					words = words[1:]
				}
			}
		case "builtin":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
		case "nohup":
			words = words[1:]
		default:
			return words
		}
		// after stripping a wrapper, more empty/VAR=val words may appear.
		for len(words) > 0 && (words[0] == "" || isVarAssign(words[0])) {
			words = words[1:]
		}
	}
}

// valueOpts describes which options of a command consume a following value.
// The set is command-specific: e.g. -n takes a value for head/tail but is a
// boolean for sed/grep; -f takes a value for grep/sed/awk but means --follow
// for tail. Keeping the sets distinct is what lets one cursor serve every
// family without misreading an option's value as a flag or a filename.
type valueOpts struct {
	short []byte
	long  map[string]bool
}

var searchLongValueNames = map[string]bool{
	"--glob": true, "--type": true, "--max-count": true,
	"--include": true, "--exclude": true, "--max-depth": true,
	"--regexp": true, "--file": true,
}

// rgLongValueNames is rg-only: --type-not consumes a type value. It must NOT
// join searchLongValueNames (grep -T is --initial-tab, not a value-taking flag).
var rgLongValueNames = map[string]bool{
	"--glob": true, "--type": true, "--max-count": true,
	"--include": true, "--exclude": true, "--max-depth": true,
	"--regexp": true, "--file": true,
	"--type-not": true,
}

func valueOptsFor(base string) valueOpts {
	switch {
	case base == "grep" || base == "egrep" || base == "fgrep":
		// -G is GNU grep's boolean --basic-regexp and -T is --initial-tab:
		// neither consumes a value. (`rg -T <type>` does, so rg keeps 'T'.)
		return valueOpts{short: []byte("efmABCg"), long: searchLongValueNames}
	case base == "rg":
		return valueOpts{short: []byte("efmABCgtT"), long: rgLongValueNames}
	case sedFamily[base]:
		return valueOpts{short: []byte("ef"), long: map[string]bool{"--expression": true, "--file": true}}
	case awkFamily[base]:
		return valueOpts{short: []byte("Fvf"), long: map[string]bool{
			"--file": true, "--field-separator": true, "--assign": true,
		}}
	case base == "nl":
		// Every nl flag is a boolean or an attached value (`nl -ba`); only
		// these standalone options consume the next word (`nl -w 3`).
		return valueOpts{
			short: []byte("bdfhilnswv"),
			long: map[string]bool{
				"--body-numbering": true, "--header-numbering": true,
				"--footer-numbering": true, "--section-delimiter": true,
				"--line-increment": true, "--join-blank-lines": true,
				"--number-format": true, "--number-separator": true,
				"--starting-line-number": true, "--number-width": true,
			},
		}
	case headFamily[base], tailFamily[base]:
		return valueOpts{short: []byte("nc"), long: map[string]bool{"--lines": true, "--bytes": true}}
	default:
		// Plain readers (cat/bat/less/more/tac/...) have no value-taking
		// options on this path. Never borrow the search-family cursor here.
		return valueOpts{}
	}
}

func shortTakesValue(short []byte, ch byte) bool {
	for _, c := range short {
		if c == ch {
			return true
		}
	}
	return false
}

// programFromOpt reports whether this family reads its pattern/program from an
// option value (-e/-f for grep/sed, -f for awk), which decides whether the
// first positional word is a program/pattern or already an operand.
func programFromOpt(base string, nameOrLetter string) bool {
	switch {
	case searchFamily[base]:
		return nameOrLetter == "e" || nameOrLetter == "f" ||
			nameOrLetter == "--regexp" || nameOrLetter == "--file" || nameOrLetter == "--expression"
	case sedFamily[base]:
		return nameOrLetter == "e" || nameOrLetter == "f" ||
			nameOrLetter == "--expression" || nameOrLetter == "--file"
	case awkFamily[base]:
		return nameOrLetter == "f" || nameOrLetter == "--file"
	}
	return false
}

// argScan is the result of a single left-to-right pass over a command's args
// with a per-family option cursor. positional holds every non-option word
// (values consumed by options removed; everything after `--` included).
// patternFromOpt records -e/-f/-F-style program/pattern options. queryOnly
// records a genuine version/help/files probe seen at a real option slot.
type argScan struct {
	positional     []string
	patternFromOpt bool
	queryOnly      bool
	// filesFromOpt records `rg --files`: it is an operand probe, so later
	// positional words are files, not patterns.
	filesFromOpt bool
	// options records every option consumed at its real option slot, so
	// flag-presence checks never read letters out of option values.
	options []optionSlot
}

// optionSlot is one consumed option, recorded at its REAL option position.
// Letters seen here (and long option names) are genuine flags; letters inside
// an option VALUE (e.g. the `i` of `-e/limit/p`) are never flags. valueSet
// reports whether the option consumed a separate value word.
type optionSlot struct {
	name     string // long name ("--expression") or the single letter ("e")
	valueSet bool   // the option consumed the next word as its value
}

// scanCommandArgs consumes each option together with its attached or separate
// value so that a value looking like a flag (`-eVALUE` -> V, `-e --help` ->
// --help) is never mistaken for a query probe or a flag letter, and a word
// after `--` is never read as an option. Unlike the old region-only scan it
// walks ALL args, so a trailing `-A 2` / `-g '*.go'` after the pattern is still
// consumed. A bare `-` is stdin: it is never a positional operand, and when it
// directly follows `--` the terminator itself is dropped (`grep -- x` reads
// stdin, while `tail -- -f` still has the file operand `-f`).
func scanCommandArgs(base string, args []string) argScan {
	vo := valueOptsFor(base)
	var s argScan
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			s.positional = append(s.positional, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' && a[1] == '-' {
			name := a
			eq := strings.IndexByte(a, '=')
			if eq >= 0 {
				name = a[:eq]
			}
			switch name {
			case "--version", "--help":
				s.queryOnly = true
			case "--files":
				if base == "rg" {
					s.queryOnly = true
				}
			}
			if name == "--files" {
				s.filesFromOpt = true
			}
			if programFromOpt(base, name) {
				s.patternFromOpt = true
			}
			takes := eq < 0 && vo.long[name] && i+1 < len(args)
			if takes {
				i++ // separate long-option value
			}
			s.options = append(s.options, optionSlot{name: name, valueSet: takes})
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			cluster := a[1:]
			eq := strings.IndexByte(cluster, '=')
			scan := cluster
			if eq >= 0 {
				scan = cluster[:eq]
			}
			for j := 0; j < len(scan); j++ {
				ch := scan[j]
				if ch == 'V' {
					s.queryOnly = true
				}
				if ch == 'h' && base == "rg" {
					s.queryOnly = true // grep -h is --no-filename, not help
				}
				if programFromOpt(base, string(ch)) {
					s.patternFromOpt = true
				}
				if shortTakesValue(vo.short, ch) {
					// Value is attached when '=' is used or when letters follow
					// this option in the same token; otherwise it is the next word.
					takes := eq < 0 && j == len(scan)-1 && i+1 < len(args)
					if takes {
						i++ // separate short-option value
					}
					s.options = append(s.options, optionSlot{name: string(ch), valueSet: takes})
					break
				}
				s.options = append(s.options, optionSlot{name: string(ch)})
			}
			continue
		}
		s.positional = append(s.positional, a)
	}
	return s
}

// shortFlagAtOptionSlot reports whether any SHORT option letter (a short
// cluster such as -ne/-i.bak; long options are checked separately) is one of
// letters. Letters inside an option VALUE are never options.
func shortFlagAtOptionSlot(opts []optionSlot, letters string) bool {
	for _, o := range opts {
		name := o.name
		if strings.HasPrefix(name, "--") {
			continue // a long option's name is checked exactly, not letter-wise
		}
		for _, ch := range name {
			if strings.ContainsRune(letters, ch) {
				return true
			}
		}
	}
	return false
}

// longFlagAtOptionSlot reports whether any consumed long option is one of
// names (option values are not options, so they never match).
func longFlagAtOptionSlot(opts []optionSlot, names ...string) bool {
	for _, o := range opts {
		for _, n := range names {
			if o.name == n {
				return true
			}
		}
	}
	return false
}

// hasQueryOnlyFlag reports a metadata/version/help/files probe seen at a real
// option slot: option values and `--`-terminated positionals are skipped.
func hasQueryOnlyFlag(base string, args []string) bool {
	return scanCommandArgs(base, args).queryOnly
}

// NOTE: `.` and `source` are intentionally NOT in this map. They are matched
// only as the raw non-empty command word in analyzeStage, so path.Base("/.")=="."
// cannot turn a directory operand into a control-flow launder.
var controlFlowWords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"for": true, "while": true, "until": true, "do": true, "done": true,
	"case": true, "esac": true, "select": true, "function": true,
	"eval": true, "exec": true,
	"set": true, "unset": true, "export": true, "trap": true,
	"return": true, "break": true, "continue": true, "local": true,
	"declare": true, "readonly": true,
}

var helperWords = map[string]bool{
	"echo": true, "printf": true, "true": true, "false": true,
	"cd": true, "pwd": true, "ls": true, ":": true, "noop": true,
}

var sideEffectExternal = map[string]bool{
	"psql": true, "mysql": true, "mariadb": true,
	"sqlite3": true, "redis-cli": true, "mongosh": true,
	"kubectl": true, "docker": true, "ssh": true, "scp": true,
	"rsync": true, "nc": true, "netcat": true, "curl": true,
	// tee and xargs deliberately excluded: both echo stdin back to stdout
	// and must not launder `cat a.go | tee /dev/null` / `cat a.go | xargs`.
}

var readFamily = map[string]bool{
	"cat": true, "less": true, "more": true, "bat": true, "tac": true, "nl": true,
}
var headFamily = map[string]bool{"head": true}
var tailFamily = map[string]bool{"tail": true}
var sedFamily = map[string]bool{"sed": true}
var awkFamily = map[string]bool{"awk": true, "gawk": true, "mawk": true}
var searchFamily = map[string]bool{"grep": true, "egrep": true, "fgrep": true, "rg": true}
var shellFamily = map[string]bool{"bash": true, "sh": true, "dash": true, "zsh": true, "ksh": true}

var reAwkLineSlice = regexp.MustCompile(`NR\s*(==|>=|<=|>|<)\s*[0-9]+`)
var reAwkAggregate = regexp.MustCompile(`(END\s*\{|\+=|-=|\bsum\b|\btotal\b|histogram|s\s*=)`)

// hasFileOperand reports whether any word is a file/dir operand. scanCommandArgs
// has already consumed options and their values, so every word here is an
// operand: a bare `-` is stdin and skipped, but `-f`/`-e` after `--` IS a
// filename operand (e.g. `tail -- -f`).
func hasFileOperand(args []string) bool {
	for _, a := range args {
		if a == "" || a == "-" {
			continue
		}
		return true
	}
	return false
}

// analyzeStage classifies one pipeline stage. depth guards single-layer
// nesting; stageIdx distinguishes the pipe head (0) from a downstream filter.
func analyzeStage(toks []shellToken, snap toolFlags, depth, stageIdx int) stageAnalysis {
	p := parseStage(toks)
	if p.procSub {
		return stageAnalysis{role: roleControlFlow, available: true}
	}
	words := stripWrappers(p.words)
	// A nil slice from stripWrappers means `command -v/-V` (a trusted tool
	// query). nil and an empty command both have len 0; both execute no file
	// read of their own, so both are a helper (never a control-flow launder).
	if len(words) == 0 {
		// Pure assignment substitution judgments are confined to a single
		// layer: only at depth 0 does `x=$(cat a.go)` count. A nested
		// `x=$(y=$(cat a.go))` fails open at depth > 0.
		if depth == 0 {
			switch subSetHit(p.subs, snap, depth+1) {
			case subBanned:
				hit := subBannedHit(p.subs, snap, depth+1)
				return stageAnalysis{role: bannedRoleOf([]guardHit{hit}), available: true, hit: hit}
			case subComplex:
				return stageAnalysis{role: roleUnknown, available: true}
			default:
				return stageAnalysis{role: roleHelper, available: true}
			}
		}
		// depth > 0 with substitutions: a pure assignment carrying a nested
		// replacement (e.g. `y=$(git status)` inside `echo $(cat a.go) $(...)`)
		// is unknown, NOT a pure helper — treating it as a helper would let
		// the pipeline treat the sibling `$(cat a.go)` as a laundering stage.
		if len(p.subs) > 0 {
			return stageAnalysis{role: roleUnknown, available: true}
		}
		return stageAnalysis{role: roleHelper, available: true}
	}
	base := path.Base(words[0])
	args := words[1:]

	// Single-layer nested command bodies run BEFORE the query-flag early
	// return: `rg --version $(cat a.go)` / `echo --help $(sed ... a.go)` carry a
	// query flag yet still perform a banned read in a substitution. A complex
	// (unknown) substitution sibling makes the whole set Fail-Open (roleUnknown).
	if depth == 0 {
		if shellFamily[base] {
			if cmd, ok := shellCommandArg(args); ok {
				v, hits := analyzeCommand(cmd, snap, depth+1)
				if v == verdictBlock {
					return stageAnalysis{role: bannedRoleOf(hits), available: true, hit: hits[0]}
				}
				return stageAnalysis{role: roleUnknown, available: true}
			}
		}
		if base == "echo" || base == "printf" || helperWords[base] ||
			readFamily[base] || headFamily[base] || tailFamily[base] ||
			sedFamily[base] || awkFamily[base] || searchFamily[base] {
			switch subSetHit(p.subs, snap, depth+1) {
			case subBanned:
				hit := subBannedHit(p.subs, snap, depth+1)
				return stageAnalysis{role: bannedRoleOf([]guardHit{hit}), available: true, hit: hit}
			case subComplex:
				return stageAnalysis{role: roleUnknown, available: true}
			}
		}
	}

	// Metadata/help/version probes read no file contents on any read/search
	// tool (grep -h excluded — it is --no-filename, not help). Their option
	// cursor skips values and `--` positionals.
	if hasQueryOnlyFlag(base, args) {
		return stageAnalysis{role: roleHelper, available: true}
	}

	// `.` and `source` are recognised ONLY as the raw non-empty command word.
	// path.Base would turn "/.", "./.", "foo/." into ".", which is a directory
	// operand, not the source builtin; only the literal word counts.
	if words[0] == "." || words[0] == "source" {
		return stageAnalysis{role: roleControlFlow, available: true}
	}
	if controlFlowWords[base] {
		return stageAnalysis{role: roleControlFlow, available: true}
	}
	if sideEffectExternal[base] {
		return stageAnalysis{role: roleSideEffectExternal, available: true}
	}

	// One option cursor feeds both families: option values and scripts are
	// consumed, leaving only operands in scan.positional.
	scan := scanCommandArgs(base, args)

	switch {
	case readFamily[base] || headFamily[base] || tailFamily[base] || sedFamily[base] || awkFamily[base]:
		// Operands are positional words after deducting the sed/awk program
		// argument (unless it came from -e/-f/-f=progfile).
		operands := scan.positional
		if sedFamily[base] && !scan.patternFromOpt && len(operands) > 0 {
			operands = operands[1:] // first positional is the sed script
		}
		if awkFamily[base] && !scan.patternFromOpt && len(operands) > 0 {
			operands = operands[1:] // first positional is the awk program
		}
		// After the option cursor and the program/script deduction every
		// positional is an operand: `--`-terminated words included (`tail -- -f`),
		// while a bare `-` is stdin. hasData is judged only from real file
		// operands plus an explicit input redirect — there is no separate
		// terminator count to second-guess (e.g. `echo x | grep -- x` stays a
		// stdin filter because its pattern was deducted and nothing remains).
		hasData := hasFileOperand(operands) || p.inputFile
		ok := false
		switch {
		case sedFamily[base]:
			ok = hasSedQuiet(scan) && !hasSedInPlace(scan) && hasData
		case tailFamily[base]:
			ok = !hasTailFollow(scan) && hasData
		case awkFamily[base]:
			// With -f/--file the program lives in a script file, which may carry
			// side effects; this stage is NOT a pure helper, so its role is
			// roleUnknown. Per the package Fail-Open policy a non-helper segment
			// with a sibling (e.g. `awk -f script.awk input; cat a.go`) makes the
			// whole command pass — that is why roleUnknown is used here instead of
			// roleHelper (which would mislabel this stage as a pure helper).
			if scan.patternFromOpt {
				return stageAnalysis{role: roleUnknown, available: true}
			}
			// No inline program positional (e.g. `awk <input`,
			// `gawk --source='...' <input`): nothing to classify — pass, never
			// index positional[0] (that would panic).
			if len(scan.positional) == 0 {
				return stageAnalysis{role: roleUnknown, available: true}
			}
			// The program text is the first positional after the option cursor
			// deducted -F/-v values (never re-guessed from raw args, which would
			// pick `-F`'s value `:` for `awk -F :`).
			prog := scan.positional[0]
			ok = hasData && prog != "" && reAwkLineSlice.MatchString(prog) && !reAwkAggregate.MatchString(prog)
		default:
			ok = hasData
		}
		if ok {
			return stageAnalysis{role: roleBannedRead, available: snap.read,
				hit: guardHit{read: true, cmd: base}}
		}
		return stageAnalysis{role: roleHelper, available: true}

	case searchFamily[base]:
		// With -e/-f every positional is an operand; otherwise the first is
		// the pattern. A pipe head with no explicit operand but a valid pattern
		// (or `< file`) still searches the cwd/file and is banned; a downstream
		// filter with only a pattern reads stdin and is a harmless helper.
		operands := scan.positional
		if !scan.patternFromOpt && len(operands) > 0 {
			operands = operands[1:] // drop pattern
		}
		hasPattern := scan.patternFromOpt || scan.filesFromOpt || len(scan.positional) > 0
		hasOperand := hasFileOperand(operands)
		if p.inputFile || hasOperand || (stageIdx == 0 && hasPattern) {
			return stageAnalysis{role: roleBannedSearch, available: snap.grep,
				hit: guardHit{read: false, cmd: base}}
		}
		return stageAnalysis{role: roleHelper, available: true}

	default:
		if helperWords[base] {
			if (base == "echo" || base == "printf") && p.outputTarget != "" && p.outputTarget != "/dev/null" {
				return stageAnalysis{role: roleUnknown, available: true}
			}
			return stageAnalysis{role: roleHelper, available: true}
		}
		return stageAnalysis{role: roleUnknown, available: true}
	}
}

func bannedRoleOf(hits []guardHit) stageRole {
	if len(hits) == 0 {
		return roleUnknown
	}
	if hits[0].read {
		return roleBannedRead
	}
	return roleBannedSearch
}

// Flag-presence checks read ONLY the real option slots recorded by
// scanCommandArgs. Letters inside an option VALUE (e.g. the `i` of
// `-e/limit/p`) are never flags, and words after `--` are operands.
func hasSedQuiet(s argScan) bool {
	return shortFlagAtOptionSlot(s.options, "n") || longFlagAtOptionSlot(s.options, "--quiet", "--silent")
}

func hasSedInPlace(s argScan) bool {
	return shortFlagAtOptionSlot(s.options, "i") || longFlagAtOptionSlot(s.options, "--in-place")
}

func hasTailFollow(s argScan) bool {
	return shortFlagAtOptionSlot(s.options, "fF") || longFlagAtOptionSlot(s.options, "--follow")
}

// shellCommandArg finds the command string of a `sh/bash -c` invocation,
// including combined short flags such as -lc / -ec and option pairs that take
// a separate value word: -o/+o (set option), -O/+O (shopt option),
// --rcfile/--init-file. It scans ONLY the shell's own immediately-following
// option region: a `--` terminator or the first non-option, non-`+` positional
// word (a script name, e.g. `bash script.sh -c '...'`) ends the scan, so a
// script's own `-c` argument is never mistaken for the shell's. A `+`-prefixed
// shell option (e.g. `+o`, `+x`) is consumed without ending the region; value-
// less long options such as --noprofile are skipped without eating a word.
func shellCommandArg(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if strings.HasPrefix(a, "+") {
				// +o <opt> / +O <opt> / +x: shell options, not script names.
				// +o and +O take the following word as their option name.
				if (a == "+o" || a == "+O") && i+1 < len(args) {
					i++
				}
				continue
			}
			break // first positional word (script name): shell option region ended
		}
		if a == "--" {
			break // option terminator: no shell -c follows
		}
		if a == "-o" || a == "-O" || a == "--rcfile" || a == "--init-file" {
			// Option name is a separate value word; skipping it keeps e.g.
			// `extglob`/`/dev/null` from looking like a script name.
			if i+1 < len(args) {
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--") {
			continue // other long option without a value (e.g. --noprofile)
		}
		// short cluster such as -c / -lc / -ec.
		if strings.Contains(a[1:], "c") && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// ===== COMBINED DECISION =====

type pipelineVerdict int

const (
	verdictPass pipelineVerdict = iota
	verdictBlock
)

func evalPipeline(stages [][]shellToken, snap toolFlags, depth int) (pipelineVerdict, []guardHit) {
	if len(stages) == 0 {
		return verdictPass, nil
	}
	// Scan the WHOLE pipeline before deciding. An explicit side-effecting sink
	// anywhere downstream (psql/mysql/sqlite3/nc/curl/ssh/... — never tee/xargs)
	// means the data is consumed by a real external tool, so the pipeline is a
	// legitimate data flow and is allowed regardless of an upstream reader:
	// `true | cat a.sql | psql`, `echo x | cat a.sql | psql`.
	analyses := make([]stageAnalysis, len(stages))
	for i, st := range stages {
		analyses[i] = analyzeStage(st, snap, depth, i)
	}
	for _, sa := range analyses[1:] {
		if sa.role == roleSideEffectExternal {
			return verdictPass, nil
		}
	}

	first := analyses[0]
	switch first.role {
	case roleBannedRead, roleBannedSearch:
		if !first.available {
			return verdictPass, nil // replacement tool inactive -> Fail-Open
		}
		// Downstream pure filters (grep/rg on stdin, wc/jq/...) do not launder
		// an upstream read/search; with no side-effecting sink the read remains
		// blocked (cat a.go | wc -l, cat a.go | tee /dev/null).
		return verdictBlock, []guardHit{first.hit}
	default:
		// A pure helper prefix (echo x |, true |, printf |) does not consume a
		// file: keep checking downstream stages for a banned reader/searcher with
		// its own file/dir operand (echo x | cat a.go, true | rg foo src/).
		// A searcher on stdin (echo x | grep x) is a helper and does not block.
		if first.role == roleHelper {
			for _, sa := range analyses[1:] {
				switch sa.role {
				case roleBannedRead, roleBannedSearch:
					if !sa.available {
						return verdictPass, nil
					}
					return verdictBlock, []guardHit{sa.hit}
				case roleUnknown:
					return verdictPass, nil // real build/unknown command downstream
				}
			}
		}
		// Other first stages (build/test/git/system/unknown/control-flow)
		// pass the pipeline as a whole (git diff | grep foo, make | tail...).
		return verdictPass, nil
	}
}

// analyzeCommand is the pure top-level classifier used by both the handler and
// the tests. It returns verdictBlock only when at least one segment is a
// confident banned read/search and every other segment is either banned or a
// pure helper.
func analyzeCommand(command string, snap toolFlags, depth int) (pipelineVerdict, []guardHit) {
	if strings.TrimSpace(command) == "" {
		return verdictPass, nil
	}
	toks, ok := tokenize(command)
	if !ok {
		return verdictPass, nil // lexer failure -> Fail-Open
	}
	// Any process substitution anywhere is an explicit Fail-Open boundary.
	for _, t := range toks {
		if t.kind == tokProcSub {
			return verdictPass, nil
		}
	}
	stmts := splitStatements(toks)
	var hits []guardHit
	for _, stmt := range stmts {
		// A control-flow stage anywhere in the statement passes the whole
		// command (if/for/while/case/source/eval...).
		for i, st := range stmt.stages {
			if analyzeStage(st, snap, depth, i).role == roleControlFlow {
				return verdictPass, nil
			}
		}
		v, h := evalPipeline(stmt.stages, snap, depth)
		if v == verdictBlock {
			hits = append(hits, h...)
			continue
		}
		// A passing segment launders the whole command UNLESS it is a pure
		// helper segment (echo/printf/true/cd/pwd/ls/:).
		if !statementIsPureHelper(stmt, snap, depth) {
			return verdictPass, nil
		}
	}
	if len(hits) > 0 {
		return verdictBlock, hits
	}
	return verdictPass, nil
}

func statementIsPureHelper(stmt statement, snap toolFlags, depth int) bool {
	for i, st := range stmt.stages {
		if len(st) == 0 {
			continue
		}
		if analyzeStage(st, snap, depth, i).role != roleHelper {
			return false
		}
	}
	return true
}

// subState is the three-way judgment of a set of single-layer command
// substitutions:
//   - subNone: every sub is a pure helper (no file read at all);
//   - subBanned: at least one sub is a banned read/search and every other sub
//     is banned or a pure helper -> the set is a confident read abuse;
//   - subComplex: at least one sub is unknown/complex (e.g. `git status`, a
//     nested substitution) -> Fail-Open, the whole command is allowed.
type subState int

const (
	subNone subState = iota
	subBanned
	subComplex
)

// judgeSubSet performs the three-way set judgment and returns the first
// banned hit alongside the state (zero hit for non-banned states).
func judgeSubSet(subs []string, snap toolFlags, depth int) (subState, guardHit) {
	var blockedHit guardHit
	banned := false
	for _, sub := range subs {
		v, hits := analyzeCommand(sub, snap, depth)
		if v == verdictBlock {
			if !banned && len(hits) > 0 {
				blockedHit = hits[0]
			}
			banned = true
			continue
		}
		if !subIsPureHelper(sub, snap, depth) {
			return subComplex, guardHit{} // unknown/complex sibling: whole set passes
		}
	}
	if banned && blockedHit.cmd != "" {
		return subBanned, blockedHit
	}
	return subNone, guardHit{}
}

// subSetHit is the state-only view used by analyzeStage.
func subSetHit(subs []string, snap toolFlags, depth int) subState {
	state, _ := judgeSubSet(subs, snap, depth)
	return state
}

// subBannedHit returns the first banned hit of a subBanned set (zero value
// otherwise). analyzeCommand is pure, so re-evaluating here is deterministic.
func subBannedHit(subs []string, snap toolFlags, depth int) guardHit {
	_, hit := judgeSubSet(subs, snap, depth)
	return hit
}

// subIsPureHelper reports whether a single-layer substitution body is a pure
// helper command (echo/true/cd/pwd/ls/...): a non-empty tokenizable command
// whose every stage is a pure helper. A lexer failure or an empty body is not
// a pure helper (it is unknown/complex), so the surrounding set is not blocked.
func subIsPureHelper(sub string, snap toolFlags, depth int) bool {
	if strings.TrimSpace(sub) == "" {
		return false
	}
	toks, ok := tokenize(sub)
	if !ok {
		return false
	}
	stmts := splitStatements(toks)
	if len(stmts) == 0 {
		return false
	}
	for _, stmt := range stmts {
		if !statementIsPureHelper(stmt, snap, depth) {
			return false
		}
	}
	return true
}

// ===== DECISION + REASON =====

type guardDecision struct {
	block  bool
	reason string
}

// decideGuard is the pure decision used by the tool_call handler and tests.
// It never calls os.Getenv; mode is parsed once by parseGuardMode().
func decideGuard(command, parentToolCallID string, snap toolFlags, degraded bool, mode guardMode) guardDecision {
	if mode == modeFailOpen || strings.TrimSpace(command) == "" {
		return guardDecision{}
	}
	v, hits := analyzeCommand(command, snap, 0)
	if v != verdictBlock {
		return guardDecision{}
	}
	reason := buildReason(hits, parentToolCallID != "", snap, degraded)
	if mode == modeAudit {
		auditLog(reason)
		return guardDecision{} // audit: log but allow
	}
	return guardDecision{block: true, reason: reason}
}

func auditLog(reason string) {
	fmt.Fprintf(os.Stderr, "[tool-guard:bash-audit] %s\n", reason)
}

func buildReason(hits []guardHit, nested bool, snap toolFlags, degraded bool) string {
	reads, searches := 0, 0
	for _, h := range hits {
		if h.read {
			reads++
		} else {
			searches++
		}
	}
	// No raw command text, no Command: echo — reasons and audit lines carry
	// only sanitized, non-sensitive summaries (families and counts).
	useCodemode := snap.codemode && !degraded
	if nested {
		// Nested single search/read obeys the same codemode gate: suggest the
		// in-codemode tool only when codemode is active and not degraded.
		// Otherwise use a neutral native-tool hint with no codemode mention.
		if searches > 0 && reads == 0 {
			if useCodemode {
				return "tool-guard: 当前嵌套调用中检测到 bash 文本搜索；请直接用 grep 工具（或 codemode 内 tools.grep），不要新开 codemode。"
			}
			return "tool-guard: 当前嵌套调用中检测到 bash 文本搜索；请直接用原生 grep 工具。"
		}
		if useCodemode {
			return "tool-guard: 当前嵌套调用中检测到 bash 读取文件；请直接用 read 工具（或 codemode 内 tools.read），不要新开 codemode。"
		}
		return "tool-guard: 当前嵌套调用中检测到 bash 读取文件；请直接用原生 read 工具。"
	}
	if searches > 0 && reads == 0 && searches == 1 {
		s := "tool-guard: 检测到用 bash 做单次文本搜索；请直接使用原生 grep 工具"
		if useCodemode {
			s += "（多处聚合可用 codemode）"
		}
		return s + "。"
	}
	if reads == 1 && searches == 0 {
		return "tool-guard: 检测到用 bash 读取文件；请直接使用原生 read 工具（支持 offset/limit 行号切片）。"
	}
	// >=2 segments, or a mix of reads/searches.
	if useCodemode {
		return "tool-guard: 检测到多处 bash 只读操作；请用 codemode 批量聚合 tools.read / tools.grep 后一次返回。"
	}
	return "tool-guard: 检测到多处 bash 只读操作；请分别使用原生 read / grep 工具（codemode 未激活或已降级）。"
}

// newExtension builds the tool-guard extension instance around a caller-supplied
// guard state. The public Extension() uses a fresh state; tests construct their
// own so they can drive the real handlers against a known guardState without a
// package-level map holding a strong reference to every extension instance.
func newExtension(guard *guardState) *sdk.Extension {
	e := sdk.New("tool-guard")

	// session_start: enforce tool exclusions on session startup and refresh the
	// active-tool snapshot used by the bash read guard hot path.
	e.OnEvent(sdk.EventSessionStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		isSubagent := IsSubagentSession()
		if _, err := EnforceToolExclusions(ctx, isSubagent); err != nil {
			reportEnforceError("session_start", err)
		}
		refreshToolSnapshot(ctx, guard)
		return nil, nil
	})

	// before_agent_start: second defense at each turn start (against session
	// resumption / mid-way activation) and strips leaked appendSystemPrompt /
	// <addendum> blocks from subagent sessions.
	e.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		isSubagent := IsSubagentSession()
		if _, err := EnforceToolExclusions(ctx, isSubagent); err != nil {
			reportEnforceError("before_agent_start", err)
		}
		refreshToolSnapshot(ctx, guard)
		if !isSubagent {
			return nil, nil
		}
		if data != nil {
			if options, ok := data["systemPromptOptions"].(map[string]any); ok && options != nil {
				CleanPromptOptions(options)
			}
		}
		return nil, nil
	})

	// bash read-only abuse guard: tool_call(bash) + tool_result(codemode) only.
	installBashGuard(e, guard)

	return e
}

// ===== EVENT HANDLERS (wired from Extension in extension.go) =====

// installBashGuard wires ONLY tool_call (bash) and tool_result (codemode).
// It deliberately does NOT register EventUserBash: manual `!` commands are
// never intercepted.
func installBashGuard(e *sdk.Extension, g *guardState) {
	e.OnEvent(sdk.EventToolCall, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !sdk.IsToolCallEventType("bash", data) {
			return nil, nil
		}
		input, _ := data["input"].(map[string]any)
		command, _ := input["command"].(string)
		if command == "" {
			return nil, nil
		}
		parent, _ := data["parentToolCallId"].(string)
		mode := parseGuardMode()
		if mode == modeFailOpen {
			return nil, nil
		}
		// No reflection into SDK private fields. With no registered session
		// yet (no session_start/before_agent_start refresh) the cold path
		// issues ZERO RPCs and uses the conservative default snapshot
		// (read=true, grep=false, codemode=false, degraded=false). For a
		// normal event context ctx.GetSessionID() is the official lock-held
		// read: it answers from the SDK's replicated local copy with ZERO
		// RPCs; only a stale/error context (or an empty id) falls back to
		// the conservative default.
		var snap toolFlags
		var degraded bool
		if g.hasAnySession() {
			sessionID, err := ctx.GetSessionID()
			if err == nil && sessionID != "" {
				snap, degraded = g.readForSession(sessionID)
			} else {
				snap = defaultToolFlags()
			}
		} else {
			snap = defaultToolFlags()
		}
		d := decideGuard(command, parent, snap, degraded, mode)
		if !d.block {
			return nil, nil
		}
		return map[string]any{"block": true, "reason": d.reason}, nil
	})

	e.OnEvent(sdk.EventToolResult, func(ctx sdk.Context, data map[string]any) (any, error) {
		name, _ := data["toolName"].(string)
		if name != "codemode" {
			return nil, nil
		}
		sessionID, _ := ctx.GetSessionID()
		isError, _ := data["isError"].(bool)
		g.onCodemodeResult(sessionID, isError, contentText(data["content"]))
		return nil, nil
	})
}

// contentText extracts the textual parts of a tool_result content block.
func contentText(raw any) string {
	blocks, ok := raw.([]any)
	if !ok {
		if s, ok := raw.(string); ok {
			return s
		}
		return ""
	}
	var b strings.Builder
	for _, block := range blocks {
		switch m := block.(type) {
		case map[string]any:
			if text, ok := m["text"].(string); ok {
				b.WriteString(text)
				b.WriteByte('\n')
			}
		case string:
			b.WriteString(m)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// refreshToolSnapshot is called from session_start / before_agent_start. It is
// the only place on our path that calls ctx.GetActiveTools (a host RPC), and
// it is NOT on the tool_call hot path.
func refreshToolSnapshot(ctx sdk.Context, g *guardState) {
	flags := defaultToolFlags()
	if active, err := ctx.GetActiveTools(); err == nil {
		flags = flagsFromActive(active)
	}
	sessionID, _ := ctx.GetSessionID()
	g.refresh(flags, sessionID)
}

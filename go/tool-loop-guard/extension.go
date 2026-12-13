// Package toolloopguard implements an in-place tool-call loop circuit breaker for PiG.
package toolloopguard

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	extensionName     = "tool-loop-guard"
	defaultSessionKey = "__default__"
	maxActiveSessions = 64

	defaultExactLimit     = 3
	defaultWindowSize     = 12
	defaultWindowLimit    = 4
	defaultSkeletonWindow = 16
	defaultSkeletonLimit  = 6

	minSkeletonLenWithTmp = 8
	minSkeletonLenPlain   = 24
)

var (
	reTempWriteBase = regexp.MustCompile(`(?i)^(dbg|tmp|probe|temp|scratch)[_-]?\d+`)
	reTmpFileToken  = regexp.MustCompile(`(^|[^A-Za-z0-9._/-])(/tmp/[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*|/?(?:(?:\.{1,2}|[A-Za-z0-9._-]+)/)*(?i:(?:dbg|tmp|probe|temp|scratch)[_-]?\d+[A-Za-z0-9._-]*))`)
	reHexToken      = regexp.MustCompile(`\b[0-9a-fA-F]{7,64}\b`)
	reIntToken      = regexp.MustCompile(`\b\d+\b`)

	reReadPathArg   = regexp.MustCompile(`(?:^|[{,\s])["']?(?:path|file_?[Pp]ath)["']?\s*:\s*["']([^"']+)["']`)
	reReadOffsetArg = regexp.MustCompile(`(?:^|[{,\s])["']?(?:offset|start(?:_?[Ll]ine)?)["']?\s*:\s*["']?(\d+)["']?`)
	reReadLimitArg  = regexp.MustCompile(`(?:^|[{,\s])["']?limit["']?\s*:\s*["']?(\d+)["']?`)
)

type guardConfig struct {
	disabled       bool
	exactLimit     int
	windowSize     int
	windowLimit    int
	skeletonWindow int
	skeletonLimit  int
}

type writeSig struct {
	tool     string
	argsHash [32]byte
}

type exactSig struct {
	tool     string
	argsHash [32]byte
	epoch    uint64
}

type skeletonSig struct {
	tool  string
	hash  [32]byte
	epoch uint64
}

// readPageRecord tracks the latest pure tools.read pagination page of one path.
type readPageRecord struct {
	path     string
	offset   int
	limit    int
	hasLimit bool
}

type skeletonSlot struct {
	valid bool
	sig   skeletonSig
}

type sessionState struct {
	lastTouch        uint64
	mutationEpoch    uint64
	hasLastWrite     bool
	lastWrite        writeSig
	hasLastExact     bool
	lastExact        exactSig
	consecutiveCount int
	exactWindow      []exactSig
	skeletonWindow   []skeletonSlot
	lastReadPages    map[string]readPageRecord
}

type loopGuard struct {
	mu       sync.Mutex
	seq      uint64
	sessions map[string]*sessionState
}

func newLoopGuard() *loopGuard {
	return &loopGuard{
		sessions: make(map[string]*sessionState),
	}
}

func isGuardDisabled(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "0", "false", "disabled", "no":
		return true
	default:
		return false
	}
}

func parseEnvLimit(name string, fallback, minVal int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal {
		return fallback
	}
	return v
}

func loadConfig() guardConfig {
	exactLimit := parseEnvLimit("PIG_TOOL_LOOP_EXACT_LIMIT", defaultExactLimit, 2)
	windowLimit := parseEnvLimit("PIG_TOOL_LOOP_WINDOW_LIMIT", defaultWindowLimit, 2)
	windowSize := parseEnvLimit("PIG_TOOL_LOOP_WINDOW_SIZE", defaultWindowSize, windowLimit)
	skeletonLimit := parseEnvLimit("PIG_TOOL_LOOP_SKELETON_LIMIT", defaultSkeletonLimit, 2)
	skeletonWindow := parseEnvLimit("PIG_TOOL_LOOP_SKELETON_WINDOW", defaultSkeletonWindow, skeletonLimit)
	return guardConfig{
		disabled:       isGuardDisabled(os.Getenv("PIG_TOOL_LOOP_GUARD")),
		exactLimit:     exactLimit,
		windowSize:     windowSize,
		windowLimit:    windowLimit,
		skeletonWindow: skeletonWindow,
		skeletonLimit:  skeletonLimit,
	}
}

func firstNonEmptyField(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		s, _ := m[k].(string)
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveSessionKey(data map[string]any) string {
	if key := firstNonEmptyField(data, "sessionId", "sessionFile"); key != "" {
		return key
	}
	return defaultSessionKey
}

func decodeRawJSONInput(raw any) (map[string]any, any, bool) {
	var rawBytes []byte
	switch v := raw.(type) {
	case string:
		rawBytes = []byte(v)
	case []byte:
		rawBytes = v
	case json.RawMessage:
		rawBytes = v
	default:
		return nil, nil, false
	}
	if len(rawBytes) == 0 {
		return nil, nil, false
	}
	var parsed any
	if json.Unmarshal(rawBytes, &parsed) != nil || parsed == nil {
		return nil, nil, false
	}
	m, _ := parsed.(map[string]any)
	return m, parsed, true
}

func extractToolInput(data map[string]any) (map[string]any, any) {
	var raw any
	for _, k := range []string{"input", "args", "parameters"} {
		if v, ok := data[k]; ok {
			raw = v
			break
		}
	}
	if raw == nil {
		empty := map[string]any{}
		return empty, empty
	}
	if m, ok := raw.(map[string]any); ok {
		return m, m
	}
	if m, parsed, ok := decodeRawJSONInput(raw); ok {
		return m, parsed
	}
	return nil, raw
}

func canonicalArgsHash(raw any) [32]byte {
	encoded, err := json.Marshal(raw)
	if err != nil {
		encoded = []byte(fmt.Sprintf("%#v", raw))
	}
	return sha256.Sum256(encoded)
}

func isDeterministicWriteTool(toolKey string) bool {
	switch toolKey {
	case "edit", "write", "apply_patch", "notebook_edit":
		return true
	default:
		return false
	}
}

func isReadOnlyProbeTool(toolKey string, input map[string]any) bool {
	switch toolKey {
	case "read", "grep", "find", "ls", "vcc_recall":
		return true
	}
	if !strings.HasPrefix(toolKey, "codegraph") {
		return false
	}
	switch toolKey {
	case "codegraph_store_fact", "codegraph_index", "codegraph_reindex":
		return false
	}
	action := strings.ToLower(firstNonEmptyField(input, "action"))
	return action != "store_fact" && action != "index" && action != "reindex"
}

func isTempWriteTarget(targetPath string) bool {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return false
	}
	cleaned := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
	if cleaned == "/tmp" || strings.HasPrefix(cleaned, "/tmp/") {
		return true
	}
	return reTempWriteBase.MatchString(path.Base(cleaned))
}

func extractSkeletonSource(toolKey string, input map[string]any) (string, bool) {
	if input == nil {
		return "", false
	}
	switch toolKey {
	case "bash":
		cmd := firstNonEmptyField(input, "command")
		return cmd, cmd != ""
	case "codemode":
		code := firstNonEmptyField(input, "code", "script")
		return code, code != ""
	case "write":
		target := firstNonEmptyField(input, "path", "file_path", "filePath")
		if !isTempWriteTarget(target) {
			return "", false
		}
		content, _ := input["content"].(string)
		return target + "\n" + content, true
	default:
		return "", false
	}
}

// skipJSNonCode skips a quoted string or comment starting at start. It returns
// start unchanged for code, allowing tool and parenthesis scanners to share the
// same lexical boundaries. Backtick literals are skipped as a whole.
func skipJSNonCode(code string, start int) int {
	switch code[start] {
	case '\'', '"', '`':
		quote := code[start]
		for i := start + 1; i < len(code); i++ {
			if code[i] == '\\' {
				i++
			} else if code[i] == quote {
				return i + 1
			}
		}
		return len(code)
	case '/':
		if start+1 < len(code) {
			switch code[start+1] {
			case '/':
				if end := strings.IndexAny(code[start+2:], "\r\n"); end >= 0 {
					return start + 2 + end
				}
				return len(code)
			case '*':
				if end := strings.Index(code[start+2:], "*/"); end >= 0 {
					return start + 2 + end + 2
				}
				return len(code)
			}
		}
	}
	return start
}

func isJSIdentifierByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c >= '0' && c <= '9' || c == '_' || c == '$' || c >= 0x80
}

func skipJSTrivia(code string, start int) int {
	for start < len(code) {
		if strings.ContainsRune(" \t\r\n\v\f", rune(code[start])) {
			start++
			continue
		}
		if code[start] == '/' {
			if next := skipJSNonCode(code, start); next > start {
				start = next
				continue
			}
		}
		break
	}
	return start
}

// findCallArgSpan returns the argument text between balanced call parentheses.
// Comments and string literals cannot alter the parenthesis depth.
func findCallArgSpan(code string, openIdx int) (string, bool) {
	depth := 0
	for i := openIdx; i < len(code); i++ {
		if next := skipJSNonCode(code, i); next > i {
			i = next - 1
			continue
		}
		switch code[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return code[openIdx+1 : i], true
			}
		}
	}
	return "", false
}

func parseReadPageArgs(argsText string) (readPageRecord, bool) {
	pathM := reReadPathArg.FindStringSubmatch(argsText)
	if pathM == nil {
		return readPageRecord{}, false
	}
	offsetM := reReadOffsetArg.FindStringSubmatch(argsText)
	if offsetM == nil {
		return readPageRecord{}, false
	}
	offset, err := strconv.Atoi(offsetM[1])
	if err != nil || offset <= 0 {
		return readPageRecord{}, false
	}
	rec := readPageRecord{path: pathM[1], offset: offset}
	if limitM := reReadLimitArg.FindStringSubmatch(argsText); limitM != nil {
		if n, lerr := strconv.Atoi(limitM[1]); lerr == nil && n > 0 {
			rec.limit = n
			rec.hasLimit = true
		}
	}
	return rec, true
}

// backtickHasTemplateInterpolation reports whether the backtick literal
// starting at start contains an unescaped ${ interpolation expression.
// Escapes (\\ and \`) are skipped; the literal ends at its closing backtick.
func backtickHasTemplateInterpolation(code string, start int) bool {
	for i := start + 1; i < len(code); i++ {
		switch code[i] {
		case '\\':
			i++
		case '$':
			if i+1 < len(code) && code[i+1] == '{' {
				return true
			}
		case '`':
			return false
		}
	}
	return false
}

// extractCodemodeReadPaging collects valid pages from a script whose tool
// accesses are exclusively tools.read(...). Comments and quoted strings are
// ignored; computed, optional and other tool accesses invalidate all pages.
// Backtick literals containing template interpolation (${...}) may hide
// arbitrary expressions, so they invalidate all pages conservatively.
func extractCodemodeReadPaging(code string) []readPageRecord {
	var pages []readPageRecord
	for i := 0; i < len(code); {
		if code[i] == '`' && backtickHasTemplateInterpolation(code, i) {
			return nil
		}
		if next := skipJSNonCode(code, i); next > i {
			i = next
			continue
		}
		if !isJSIdentifierByte(code[i]) {
			i++
			continue
		}
		start := i
		for i < len(code) && isJSIdentifierByte(code[i]) {
			i++
		}
		if code[start:i] != "tools" {
			continue
		}
		j := skipJSTrivia(code, i)
		if j >= len(code) || code[j] != '.' {
			return nil
		}
		j = skipJSTrivia(code, j+1)
		if !strings.HasPrefix(code[j:], "read") {
			return nil
		}
		j = skipJSTrivia(code, j+len("read"))
		if j >= len(code) || code[j] != '(' {
			return nil
		}
		argsText, ok := findCallArgSpan(code, j)
		if !ok {
			return nil
		}
		if page, ok := parseReadPageArgs(argsText); ok {
			pages = append(pages, page)
		}
	}
	return pages
}

func normalizeSkeleton(raw string) (string, bool) {
	s := reTmpFileToken.ReplaceAllString(raw, "${1}<TMPFILE>")
	s = reHexToken.ReplaceAllString(s, "<HEX>")
	s = reIntToken.ReplaceAllString(s, "<NUM>")
	s = strings.Join(strings.Fields(s), " ")
	minLen := minSkeletonLenPlain
	if strings.Contains(s, "<TMPFILE>") {
		minLen = minSkeletonLenWithTmp
	}
	if len(s) < minLen {
		return "", false
	}
	return s, true
}

func buildSkeletonSlot(toolKey string, input map[string]any, epoch uint64) skeletonSlot {
	src, ok := extractSkeletonSource(toolKey, input)
	if !ok {
		return skeletonSlot{}
	}
	norm, valid := normalizeSkeleton(src)
	if !valid {
		return skeletonSlot{}
	}
	return skeletonSlot{
		valid: true,
		sig:   skeletonSig{tool: toolKey, hash: sha256.Sum256([]byte(norm)), epoch: epoch},
	}
}

func pushAndCountExact(window []exactSig, sig exactSig, maxLen int) ([]exactSig, int) {
	window = append(window, sig)
	if len(window) > maxLen {
		window = window[len(window)-maxLen:]
	}
	hits := 0
	for _, item := range window {
		if item == sig {
			hits++
		}
	}
	return window, hits
}

func pushAndCountSkeleton(window []skeletonSlot, slot skeletonSlot, maxLen int) ([]skeletonSlot, int) {
	window = append(window, slot)
	if len(window) > maxLen {
		window = window[len(window)-maxLen:]
	}
	if !slot.valid {
		return window, 0
	}
	hits := 0
	for _, item := range window {
		if item.valid && item.sig == slot.sig {
			hits++
		}
	}
	return window, hits
}

func formatBlockReason(toolName, detail string) string {
	return fmt.Sprintf(
		"[tool-loop-guard] 已触发工具死循环熔断（%s，工具：%s）。禁止继续重试相同调用或仅微调脚本/临时文件名数字后缀；请立即停止重复调用，基于已有上下文归纳结论、彻底更换解决思路，或直接汇报当前阻塞点。",
		detail,
		toolName,
	)
}

func (s *sessionState) advanceExact(exact exactSig) {
	if s.hasLastExact && s.lastExact == exact {
		s.consecutiveCount++
		return
	}
	s.hasLastExact = true
	s.lastExact = exact
	s.consecutiveCount = 1
}

func (s *sessionState) advanceWriteEpoch(toolKey string, input map[string]any, argsHash [32]byte) {
	if toolKey == "write" && isTempWriteTarget(firstNonEmptyField(input, "path", "file_path", "filePath")) {
		return
	}
	if !isDeterministicWriteTool(toolKey) {
		return
	}
	ws := writeSig{tool: toolKey, argsHash: argsHash}
	if !s.hasLastWrite || s.lastWrite != ws {
		s.hasLastWrite = true
		s.lastWrite = ws
		s.mutationEpoch++
	}
}

// handleCodemodeReadPaging tracks per-path read pagination for pure tools.read
// codemode scripts and reports whether the current call is a legitimate page
// jump that must skip the Detector 3 skeleton count. Fine-grained offsets on the
// same path (|delta| < minStep) are NOT exempted, so fake-pagination loops still
// trip Detector 3; repeat/ping-pong pages remain covered by Detectors 1/2.
func (s *sessionState) handleCodemodeReadPaging(input map[string]any) bool {
	code := firstNonEmptyField(input, "code", "script")
	if code == "" {
		return false
	}
	pages := extractCodemodeReadPaging(code)
	// Merge same-path pages first, keeping the largest offset as the
	// representative page, so a second read in the same script is never
	// compared against the first read's write-back value (fake delta).
	merged := make(map[string]readPageRecord, len(pages))
	for _, page := range pages {
		if prev, ok := merged[page.path]; !ok || page.offset > prev.offset {
			merged[page.path] = page
		}
	}
	exempt := false
	for pagePath, page := range merged {
		prev, seen := s.lastReadPages[pagePath]
		minStep := 20
		if page.hasLimit {
			half := page.limit / 2
			if half > 100 {
				half = 100
			}
			if half > minStep {
				minStep = half
			}
		}
		if seen {
			delta := page.offset - prev.offset
			if delta < 0 {
				delta = -delta
			}
			if delta >= minStep {
				exempt = true
			}
		}
	}
	for pagePath, page := range merged {
		s.lastReadPages[pagePath] = page
	}
	return exempt
}

// recordNested handles a nested child tool event (parentToolCallId set): it may
// advance the write epoch for deterministic writes, but never touches the
// top-level exact/skeleton windows or the consecutive counter.
func (s *sessionState) recordNested(toolKey string, input map[string]any, argsHash [32]byte) {
	s.advanceWriteEpoch(toolKey, input, argsHash)
}

func (s *sessionState) recordAndCheck(toolName, toolKey string, input map[string]any, rawInput any, cfg guardConfig) (bool, string) {
	argsHash := canonicalArgsHash(rawInput)
	var epoch uint64
	if isReadOnlyProbeTool(toolKey, input) {
		epoch = s.mutationEpoch
	}
	exact := exactSig{tool: toolKey, argsHash: argsHash, epoch: epoch}

	s.advanceExact(exact)
	var windowHits int
	s.exactWindow, windowHits = pushAndCountExact(s.exactWindow, exact, cfg.windowSize)

	skelEpoch := uint64(0)
	if !isDeterministicWriteTool(toolKey) {
		skelEpoch = s.mutationEpoch
	}
	skelSlot := buildSkeletonSlot(toolKey, input, skelEpoch)
	if toolKey == "codemode" && s.handleCodemodeReadPaging(input) {
		skelSlot = skeletonSlot{}
	}
	var skelHits int
	s.skeletonWindow, skelHits = pushAndCountSkeleton(s.skeletonWindow, skelSlot, cfg.skeletonWindow)

	if s.consecutiveCount >= cfg.exactLimit {
		detail := fmt.Sprintf("连续精确复读：连续重复调用 %d 次，阈值 %d", s.consecutiveCount, cfg.exactLimit)
		return true, formatBlockReason(toolName, detail)
	}
	if windowHits >= cfg.windowLimit {
		detail := fmt.Sprintf("滑窗周期/乒乓复读：最近 %d 次调用内重复出现 %d 次，阈值 %d", cfg.windowSize, windowHits, cfg.windowLimit)
		return true, formatBlockReason(toolName, detail)
	}
	if skelHits >= cfg.skeletonLimit {
		detail := fmt.Sprintf("骨架归一化递增脚本复读：最近 %d 次调用内同类脚本骨架出现 %d 次，阈值 %d", cfg.skeletonWindow, skelHits, cfg.skeletonLimit)
		return true, formatBlockReason(toolName, detail)
	}

	s.advanceWriteEpoch(toolKey, input, argsHash)
	return false, ""
}

func (g *loopGuard) getOrCreateSession(key string) *sessionState {
	g.seq++
	if s, ok := g.sessions[key]; ok {
		s.lastTouch = g.seq
		return s
	}
	if len(g.sessions) >= maxActiveSessions {
		var oldestKey string
		var oldestTouch uint64
		for k, st := range g.sessions {
			if oldestKey == "" || st.lastTouch < oldestTouch {
				oldestKey = k
				oldestTouch = st.lastTouch
			}
		}
		delete(g.sessions, oldestKey)
	}
	s := &sessionState{lastTouch: g.seq, lastReadPages: make(map[string]readPageRecord)}
	g.sessions[key] = s
	return s
}

func (g *loopGuard) handleReset(_ sdk.Context, data map[string]any) (any, error) {
	key := resolveSessionKey(data)
	g.mu.Lock()
	delete(g.sessions, key)
	g.mu.Unlock()
	return nil, nil
}

func (g *loopGuard) handleToolCall(_ sdk.Context, data map[string]any) (any, error) {
	if data == nil {
		return nil, nil
	}
	cfg := loadConfig()
	if cfg.disabled {
		return nil, nil
	}
	rawName, _ := data["toolName"].(string)
	toolName := strings.TrimSpace(rawName)
	toolKey := strings.ToLower(toolName)
	if toolKey == "" || toolKey == "ask_user_question" {
		return nil, nil
	}

	inputMap, rawInput := extractToolInput(data)
	sessionKey := resolveSessionKey(data)

	g.mu.Lock()
	st := g.getOrCreateSession(sessionKey)
	var blocked bool
	var reason string
	if firstNonEmptyField(data, "parentToolCallId", "parentToolCallID") != "" {
		st.recordNested(toolKey, inputMap, canonicalArgsHash(rawInput))
	} else {
		blocked, reason = st.recordAndCheck(toolName, toolKey, inputMap, rawInput, cfg)
	}
	g.mu.Unlock()

	if !blocked {
		return nil, nil
	}
	return map[string]any{
		"block":  true,
		"reason": reason,
	}, nil
}

// Extension constructs and returns the tool-loop-guard extension instance for PiG.
func Extension() *sdk.Extension {
	e := sdk.New(extensionName)
	g := newLoopGuard()

	resetEvents := []string{
		sdk.EventSessionStart,
		sdk.EventSessionBeforeSwitch,
		sdk.EventSessionBeforeFork,
		sdk.EventSessionBeforeTree,
		sdk.EventBeforeAgentStart,
		sdk.EventUIPromptStart,
	}
	for _, ev := range resetEvents {
		e.OnEvent(ev, g.handleReset)
	}
	e.OnEvent(sdk.EventToolCall, g.handleToolCall)
	return e
}

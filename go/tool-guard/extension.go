// Package toolguard implements the tool-guard extension for PiG in Go.
//
// It carries forward the exclude-tools-guard identity/exclusion core: subagent
// identity resolution, per-role tool exclusion and <addendum> prompt cleanup.
// It deliberately performs no post-hoc interception of bash commands: keeping
// agents off bash for read-only reads/searches is handled structurally by
// codemode.mode = "only" plus the fully unlocked native grep/find/ls tools, not
// by a tool_call guard.
//
// Background & Motivation:
// Global tool exclusion guard:
// Ensures that in all sessions (interactive TUI, --print, -p, --mode json, RPC, session resume),
// Native tools (grep, find, ls, bash) are open for direct use; no tools are globally excluded.
//
// In subagent sessions (C1), additionally excludes main-agent dedicated tools jev_check and ask_user_question,
// and clears main-agent dedicated APPEND_SYSTEM.md (<addendum> block):
//
//	Although dispatch layers use --exclude-tools and --append-system-prompt '', side channels like
//	a `hc run --bg` terminal or running bin/pi directly omit these flags, so this extension acts as
//	a runtime fail-closed guard based on session identity.
//
// Alignment & Differences with TypeScript Implementation:
// 1. Identity Resolution (SUBAGENT-IDENTITY block):
//   - TS: Connects to the terminal-host unix socket using node:net, parses JSON-RPC reply, inspects /proc/<pid>/stat and /proc/<pid>/cmdline.
//   - Go: Implements unix socket protocol and kernel inspection using Go standard library net, os, and bufio (Linux/macOS only).
//     Zero-configuration fail-closed semantics: any failure, timeout, or missing proof resolves as subagent.
//     Host anchoring is derived from the process topology only: the subprocess form is recognised from
//     the extension transport environment (PIG_EXT_SOCKET for an isolated process, a PIG_EXT_SOCKET_<NAME>
//     entry for every packed cell member, PIG_EXT_PACKED_CELL / PIG_EXT_ACTIVE_MEMBERS for the cell
//     itself), and the host is the first agent-runtime ancestor above self (subprocess) or self itself
//     (fused). Terminal naming is never a criterion; the herdr-core terminal id is only the
//     lookup key and auxiliary evidence in the reason string.
//
// 2. Tool Exclusion:
//   - TS: EXCLUDED_TOOLS = Set(["grep", "find", "ls", "bash"]), SUBAGENT_EXCLUDED_TOOLS = Set(["jev_check", "ask_user_question"]).
//     Filters currentActive = pi.getActiveTools(); if length changed, calls pi.setActiveTools(filtered).
//   - Go: FilterActiveTools pure function filters slice while strictly preserving relative ordering.
//     EnforceToolExclusions only calls ctx.SetActiveTools when the active set actually changes ("only removes, never adds").
//
// 3. System Prompt Sanitization:
//   - TS: On before_agent_start, if isSubagent, clears appendSystemPrompt and replaces <addendum> block in forceSystemPrompt.
//   - Go: CleanPromptOptions and StripAddendumBlock reproduce the exact replaceAll semantics:
//     first removes "\n\n<addendum>...\n</addendum>", then "<addendum>...\n</addendum>".
//
// 4. Hook Registration:
//   - TS: pi.on("session_start", ...), pi.on("before_agent_start", ...)
//   - Go: e.OnEvent(sdk.EventSessionStart, ...), e.OnEvent(sdk.EventBeforeAgentStart, ...)
package toolguard

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// ===== SUBAGENT-IDENTITY CONSTANTS =====

// HcSocketFile is the unix domain socket path to the herdr-core (hc) server.
// Hardcoded constant: HC_TERMINAL_SOCKET is deliberately never read from the
// environment (it would be one more forgeable variable); tests inject a path
// via IdentityEnv.HcSocketPath.
const HcSocketFile = "/run/user/0/herdr-core/default.sock"

// IdentityQueryTimeout is the single socket query timeout (1500ms).
// Queries that time out are treated as subagents (fail-closed) and logged once
// (deduplicated via sync.Once); the budget is deliberately NOT extended and no
// blocking retry layer is stacked on top.
const IdentityQueryTimeout = 1500 * time.Millisecond

// IdentityAncestorMaxHops is the maximum traversal depth in /proc ancestry chain (defense against cycles/malformed stat).
const IdentityAncestorMaxHops = 32

// Extension transport environment (see ref/PiG coding/extension/host/subprocess/doc.go:11-12).
// An isolated extension process receives PIG_EXT_SOCKET; a packed cell process receives one
// PIG_EXT_SOCKET_<NAME> per member instead and never receives PIG_EXT_SOCKET.
const (
	// socketEnvName is the isolated-extension transport variable.
	socketEnvName = "PIG_EXT_SOCKET"
	// socketEnvNamePrefix prefixes the per-member socket variable of a packed cell
	// (runtimecell.SocketEnvName, go_packed.go:844-846: "PIG_EXT_SOCKET_" + the name with
	// non-[A-Za-z0-9_] upper-cased to "_"; this component's key is
	// PIG_EXT_SOCKET_TOOL_GUARD).
	socketEnvNamePrefix = "PIG_EXT_SOCKET_"
	// packedCellEnvName is the packed cell key, written only into a packed cell process
	// (subprocess/packed_go.go:495).
	packedCellEnvName = "PIG_EXT_PACKED_CELL"
	// activeMembersEnvName lists the packed cell's members (subprocess/packed_go.go:497).
	activeMembersEnvName = "PIG_EXT_ACTIVE_MEMBERS"
)

// ===== EXCLUDED TOOLS CONSTANTS =====

// excludedTools defines tools excluded in all sessions (main & subagent).
// Native tools (grep, find, ls, bash) are open for direct use.
var excludedTools = map[string]bool{}

// subagentExcludedTools defines tools additionally excluded in subagent sessions.
// jev_check is the gating signal for main agents; ask_user_question is the user inquiry channel.
var subagentExcludedTools = map[string]bool{
	"jev_check":         true,
	"ask_user_question": true,
}

// ExcludedTools returns a read-only copy of tools excluded in all sessions.
func ExcludedTools() map[string]bool {
	cp := make(map[string]bool, len(excludedTools))
	for k, v := range excludedTools {
		cp[k] = v
	}
	return cp
}

// SubagentExcludedTools returns a read-only copy of tools additionally excluded in subagent sessions.
func SubagentExcludedTools() map[string]bool {
	cp := make(map[string]bool, len(subagentExcludedTools))
	for k, v := range subagentExcludedTools {
		cp[k] = v
	}
	return cp
}

// ===== TOOL FILTERING =====

// FilterActiveTools filters active tool names according to whether the session is a subagent.
// Main agent excludes nothing beyond excludedTools (currently empty; native grep, find, ls, bash remain available).
// Subagent additionally excludes: jev_check, ask_user_question.
// Preserves the original ordering of remaining tools ("only removes, never adds").
// Returns the filtered list and a boolean indicating whether the active list changed.
func FilterActiveTools(currentActive []string, isSubagent bool) ([]string, bool) {
	filtered := make([]string, 0, len(currentActive))
	changed := false
	for _, tool := range currentActive {
		if excludedTools[tool] {
			changed = true
			continue
		}
		if isSubagent && subagentExcludedTools[tool] {
			changed = true
			continue
		}
		filtered = append(filtered, tool)
	}
	return filtered, changed
}

// ToolManager represents the minimal tool querying and modification interface from sdk.Context.
type ToolManager interface {
	GetActiveTools() ([]string, error)
	SetActiveTools([]string)
	GetAllTools() ([]sdk.ToolInfo, error)
}

// EnforceToolExclusions retrieves current active tools from ctx, filters them,
// and invokes SetActiveTools only if the active set changed.
// "No change means SetActiveTools is not called."
// If GetActiveTools fails, it does NOT pretend filtering succeeded, logs a diagnostic
// to stderr when PI_IDENTITY_DEBUG=1, and returns the error without panicking.
func EnforceToolExclusions(ctx ToolManager, isSubagent bool) (bool, error) {
	currentActive, err := ctx.GetActiveTools()
	if err != nil {
		if os.Getenv("PI_IDENTITY_DEBUG") == "1" {
			fmt.Fprintf(os.Stderr, "[subagent-identity] warning: GetActiveTools failed: %v\n", err)
		}
		return isSubagent, err
	}
	filtered, changed := FilterActiveTools(currentActive, isSubagent)
	if changed {
		ctx.SetActiveTools(filtered)
		if os.Getenv("PI_IDENTITY_DEBUG") == "1" {
			fmt.Fprintf(os.Stderr, "[subagent-identity] debug: SetActiveTools applied: %v (excluded %d tools)\n", filtered, len(currentActive)-len(filtered))
		}
	}
	return isSubagent, nil
}

// ===== SYSTEM PROMPT SANITIZATION =====

// StripAddendumBlock removes <addendum>\n...\n</addendum> blocks from forceSystemPrompt.
// Matches TS replaceAll semantics:
// first replaces "\n\n<addendum>...\n</addendum>" with ""
// then replaces "<addendum>...\n</addendum>" with ""
func StripAddendumBlock(forcePrompt, leakedAppend string) string {
	if leakedAppend == "" || forcePrompt == "" {
		return forcePrompt
	}
	addendumBlock := fmt.Sprintf("<addendum>\n%s\n</addendum>", leakedAppend)
	withNewlines := "\n\n" + addendumBlock
	res := strings.ReplaceAll(forcePrompt, withNewlines, "")
	res = strings.ReplaceAll(res, addendumBlock, "")
	return res
}

// addendumSectionName is the system prompt section Pi builds from the appended text
// (ref/PiG internal/codingagent/prompts/coding.go:124-131). A custom section of this name is
// wrapped in the same <addendum>...</addendum> tag when the prompt renders.
const addendumSectionName = "addendum"

// DeleteAddendumSection removes the "addendum" entry from systemPromptOptions["sections"].
//
// RenderSystemPrompt builds the base sections from appendSystemPrompt and then overlays the
// custom sections (inproc/runner.go:2569-2582 -> prompts.ApplyCustomSystemPromptSections, which
// replaces or appends a non-empty custom section of the same name). Clearing appendSystemPrompt
// alone therefore does not remove an addendum that also exists as a custom section: it would be
// re-wrapped and emitted again. This closes that second path.
//
// The SDK hands before_agent_start a *sdk.SystemPromptSections (sdk.preparePromptOptions), so
// only that shape is mutated; any other shape is left untouched rather than guessed at.
// Returns true when a section was removed.
func DeleteAddendumSection(options map[string]any) bool {
	if options == nil {
		return false
	}
	sections, ok := options["sections"].(*sdk.SystemPromptSections)
	if !ok || sections == nil {
		return false
	}
	before := len(*sections)
	sections.Delete(addendumSectionName)
	return len(*sections) != before
}

// CleanPromptOptions cleans systemPromptOptions for subagent sessions.
//  1. Clears appendSystemPrompt (sets to "").
//  2. Deletes the addendum custom section, which the prompt renderer would otherwise re-wrap
//     and emit on its own.
//  3. If leaked appendSystemPrompt was non-empty and forceSystemPrompt is present,
//     strips the <addendum> block from forceSystemPrompt.
//
// Returns true if any modification was performed.
func CleanPromptOptions(options map[string]any) bool {
	if options == nil {
		return false
	}
	leakedAppend, _ := options["appendSystemPrompt"].(string)
	options["appendSystemPrompt"] = ""

	modified := (leakedAppend != "")
	if DeleteAddendumSection(options) {
		modified = true
	}
	if leakedAppend != "" {
		if rawForce, ok := options["forceSystemPrompt"]; ok && rawForce != nil {
			if forceStr, isStr := rawForce.(string); isStr {
				cleaned := StripAddendumBlock(forceStr, leakedAppend)
				if cleaned != forceStr {
					options["forceSystemPrompt"] = cleaned
					modified = true
				}
			}
		}
	}
	return modified
}

// ===== SUBAGENT IDENTITY RESOLUTION (fail-closed) =====

// AncestorProcess captures process metadata along the /proc ancestry chain.
type AncestorProcess struct {
	PID     int
	PPID    int
	Cmdline string
	Argv    []string
	Env     map[string]string
}

// HcTerminalInfo is the herdr-core terminal record S2 needs: the terminal's
// own address, its parent address ("" = JSON null = top-level terminal; a
// `hc run --bg` subagent terminal always carries its parent's address), and
// its shell pid.
type HcTerminalInfo struct {
	Address string
	Parent  string
	PID     int
}

// hcTerminalIDPattern is the herdr-core terminal address shape ("t12t").
// Only the env-provided terminal id itself is validated; socket parameters
// are never derived from it.
var hcTerminalIDPattern = regexp.MustCompile(`^t[0-9a-z]+$`)

// QueryHcTerminalInfo asks the herdr-core server for a terminal's record via
// the JSON-RPC 2.0 terminal.get method. Any failure (connect, timeout,
// non-JSON, mismatched reply id, missing or non-object result, mismatched
// address, a "state" present but not "live", a "parent" key absent/
// non-string/non-null/empty-string, non-positive pid) is (zero, false).
//
// The result is decoded as a raw key map rather than a struct: Parent any
// conflates a missing "parent" key, parent:"" and parent:null into the same
// zero value, and only the JSON literal null marks a top-level terminal.
func QueryHcTerminalInfo(socketPath, termID string, timeout time.Duration) (HcTerminalInfo, bool) {
	deadline := time.Now().Add(timeout)
	dialTimeout := time.Until(deadline)
	if dialTimeout <= 0 {
		return HcTerminalInfo{}, false
	}
	conn, err := net.DialTimeout("unix", socketPath, dialTimeout)
	if err != nil {
		return HcTerminalInfo{}, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)

	req := map[string]any{
		"id":      "pi-identity",
		"jsonrpc": "2.0",
		"method":  "terminal.get",
		"params":  map[string]any{"caller": termID, "terminal": termID},
	}
	data, err := json.Marshal(req)
	if err != nil {
		return HcTerminalInfo{}, false
	}
	data = append(data, '\n')
	if _, err := conn.Write(data); err != nil {
		return HcTerminalInfo{}, false
	}

	reader := bufio.NewReader(io.LimitReader(conn, 1048576))
	line, err := reader.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return HcTerminalInfo{}, false
	}

	var reply struct {
		ID     string                     `json:"id"`
		Result map[string]json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(line, &reply); err != nil {
		return HcTerminalInfo{}, false
	}
	if reply.ID != "pi-identity" || reply.Result == nil {
		return HcTerminalInfo{}, false
	}
	var address string
	rawAddress, hasAddress := reply.Result["address"]
	if !hasAddress || json.Unmarshal(rawAddress, &address) != nil || address != termID {
		return HcTerminalInfo{}, false
	}
	// "state" is optional on the wire but fail-closed when present: a record
	// advertising anything but "live" ("finished", a wrong type, a bare
	// literal) can never prove a live terminal.
	if rawState, hasState := reply.Result["state"]; hasState {
		var state string
		if json.Unmarshal(rawState, &state) != nil || state != "live" {
			return HcTerminalInfo{}, false
		}
	}
	// "parent" is required and must be the JSON literal null (top-level
	// terminal) or a non-empty string (a `hc run --bg` parent's address).
	// A missing key, an empty string or any other type cannot prove the
	// top-level shape, so the whole record fails closed.
	rawParent, hasParent := reply.Result["parent"]
	if !hasParent {
		return HcTerminalInfo{}, false
	}
	var parent *string
	if err := json.Unmarshal(rawParent, &parent); err != nil {
		return HcTerminalInfo{}, false
	}
	info := HcTerminalInfo{Address: address}
	if parent != nil {
		if *parent == "" {
			return HcTerminalInfo{}, false
		}
		// A parent address (e.g. "t9t") marks a `hc run --bg` subagent
		// terminal; the caller treats it as fail-closed.
		info.Parent = *parent
	}
	var pidValue any
	rawPid, hasPid := reply.Result["pid"]
	if !hasPid || json.Unmarshal(rawPid, &pidValue) != nil {
		return HcTerminalInfo{}, false
	}
	switch pid := pidValue.(type) {
	case float64:
		info.PID = int(pid)
		if float64(info.PID) != pid {
			return HcTerminalInfo{}, false
		}
	case int:
		info.PID = pid
	default:
		return HcTerminalInfo{}, false
	}
	if info.PID <= 0 {
		return HcTerminalInfo{}, false
	}
	return info, true
}

// ReadProcPpid reads /proc/<pid>/stat and extracts ppid from after the final ')'.
// Returns (0, false) on missing file, unparseable stat, or negative ppid.
func ReadProcPpid(pid int) (int, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	stat := string(data)
	closeIdx := strings.LastIndex(stat, ")")
	if closeIdx < 0 || closeIdx+1 >= len(stat) {
		return 0, false
	}
	rest := strings.TrimSpace(stat[closeIdx+1:])
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil || ppid < 0 {
		return 0, false
	}
	return ppid, true
}

// parseProcArgv splits raw /proc/<pid>/cmdline bytes on NUL while preserving
// internal (and trailing) empty arguments and dropping only the kernel's single
// trailing NUL terminator. Returns nil on empty or all-NUL input.
func parseProcArgv(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	if raw[len(raw)-1] == 0 {
		raw = raw[:len(raw)-1]
	}
	parts := bytes.Split(raw, []byte{0})
	allEmpty := true
	for _, token := range parts {
		if len(token) > 0 {
			allEmpty = false
			break
		}
	}
	if allEmpty {
		return nil
	}
	argv := make([]string, 0, len(parts))
	for _, token := range parts {
		argv = append(argv, string(token))
	}
	return argv
}

// ReadProcArgv reads /proc/<pid>/cmdline as NUL-separated raw argv tokens,
// preserving internal empty arguments. Returns nil on error or empty cmdline.
func ReadProcArgv(pid int) []string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil
	}
	return parseProcArgv(data)
}

// ReadProcCmdline reads /proc/<pid>/cmdline (NUL-separated), returning parts joined by space.
func ReadProcCmdline(pid int) string {
	return strings.Join(ReadProcArgv(pid), " ")
}

// ReadProcEnviron parses /proc/<pid>/environ (NUL-separated KEY=VALUE); returns nil on error.
func ReadProcEnviron(pid int) map[string]string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil
	}
	env := make(map[string]string)
	for _, entry := range strings.Split(string(data), "\x00") {
		eq := strings.Index(entry, "=")
		if eq <= 0 {
			continue
		}
		env[entry[:eq]] = entry[eq+1:]
	}
	return env
}

// ReadAncestorChain traces process ancestry starting from pid up to maxHops levels.
func ReadAncestorChain(pid int, maxHops int, readStat func(int) (int, bool), readCmdline func(int) string) []AncestorProcess {
	return readAncestorChainFull(pid, maxHops, readStat, readCmdline, nil, nil)
}

func readAncestorChainFull(pid int, maxHops int, readStat func(int) (int, bool), readCmdline func(int) string, readArgv func(int) []string, readEnviron func(int) map[string]string) []AncestorProcess {
	var chain []AncestorProcess
	seen := make(map[int]bool)
	current := pid
	for hop := 0; hop < maxHops; hop++ {
		if current <= 0 || seen[current] {
			break
		}
		seen[current] = true
		ppid, ok := readStat(current)
		if !ok {
			break
		}
		entry := AncestorProcess{PID: current, PPID: ppid, Cmdline: readCmdline(current)}
		if readArgv != nil {
			entry.Argv = readArgv(current)
		}
		if readEnviron != nil {
			entry.Env = readEnviron(current)
		}
		chain = append(chain, entry)
		if ppid == 0 || ppid == current {
			break
		}
		current = ppid
	}
	return chain
}

var (
	reAgentRuntime      = regexp.MustCompile(`pi-coding-agent|bundle/cli\.js|(?:^|/)claude/versions/`)
	reS4ForbiddenPath   = regexp.MustCompile(`pi-coding-agent|bundle/cli\.js|(?:^|/)dispatch-agent$|/antigravity-cli/bin/agy$|(?:^|/)claude/versions/`)
	reS4VersionedPython = regexp.MustCompile(`^python\d+(?:\.\d+)*$`)
	reS4ShellVariant    = regexp.MustCompile(`^(?:ba|da|z|k|a)?sh$`)
	agentRuntimeBases   = map[string]bool{
		"pi":          true,
		"pig":         true,
		"claude":      true,
		"claude-code": true,
		"claude-pty":  true,
	}
	s4ForbiddenExecBases = map[string]bool{
		"pi":                true,
		"pig":               true,
		"claude":            true,
		"claude-code":       true,
		"claude-pty":        true,
		"agy":               true,
		"antigravity":       true,
		"codex":             true,
		"grok":              true,
		"dispatch-agent":    true,
		"dispatch-agent-go": true,
	}
	nodeInterpreterBases = map[string]bool{
		"node": true, "nodejs": true, "bun": true, "deno": true,
	}
	pythonInterpreterBases = map[string]bool{
		"python": true, "python3": true,
	}
	shellInterpreterBases = map[string]bool{
		"sh": true, "bash": true,
	}
	nodeInlineTextFlags = map[string]bool{
		"-e": true, "--eval": true, "-p": true, "--print": true,
	}
	pythonInlineTextFlags = map[string]bool{
		"-c": true, "--command": true,
	}
	shellInlineTextFlags = map[string]bool{
		"-c": true, "--command": true, "-s": true,
	}
	nodeFlagsWithArgument = map[string]bool{
		"-r": true, "--require": true, "--import": true, "--loader": true,
		"--experimental-loader": true, "--conditions": true, "-C": true,
		"--input-type": true, "--watch-path": true,
		"--env-file": true, "--env-file-if-exists": true,
		"--title": true, "--redirect-warnings": true,
		"--diagnostic-dir": true, "--heapsnapshot-signal": true,
		"--max-http-header-size": true, "--openssl-config": true,
		"--icu-data-dir": true, "--inspect-publish-uid": true,
		"--cpu-prof-dir": true, "--cpu-prof-name": true, "--cpu-prof-interval": true,
		"--heap-prof-dir": true, "--heap-prof-name": true, "--heap-prof-interval": true,
		"--report-dir": true, "--report-directory": true, "--report-filename": true, "--report-signal": true,
		"--dns-result-order": true, "--trace-event-categories": true, "--trace-event-file-pattern": true,
		"--v8-pool-size": true, "--es-module-specifier-resolution": true, "--experimental-specifier-resolution": true,
		"--preload": true, "--cwd": true, "--config": true,
	}
	pythonFlagsWithArgument = map[string]bool{
		"-W": true, "-X": true, "--check-hash-based-pycs": true,
	}
	shellFlagsWithArgument = map[string]bool{
		"-o": true, "+o": true, "-O": true, "+O": true,
		"--rcfile": true, "--init-file": true,
	}
)

type interpreterFamily int

const (
	interpreterNone interpreterFamily = iota
	interpreterNode
	interpreterPython
	interpreterShell
)

const maxTokenUnwrapDepth = 8

func interpreterFamilyOf(base string) interpreterFamily {
	if base == "" {
		return interpreterNone
	}
	if nodeInterpreterBases[base] {
		return interpreterNode
	}
	if pythonInterpreterBases[base] || reS4VersionedPython.MatchString(base) {
		return interpreterPython
	}
	if shellInterpreterBases[base] || reS4ShellVariant.MatchString(base) {
		return interpreterShell
	}
	return interpreterNone
}

func splitS4CmdlineTokens(cmdline string) []string {
	if cmdline == "" {
		return nil
	}
	var tokens []string
	for _, chunk := range strings.Split(cmdline, "\x00") {
		var cur strings.Builder
		started := false
		var quote rune
		for _, ch := range chunk {
			if quote != 0 {
				if ch == quote {
					quote = 0
					continue
				}
				cur.WriteRune(ch)
				continue
			}
			if ch == '"' || ch == '\'' {
				quote = ch
				started = true
				continue
			}
			if ch == ' ' || ch == '\t' {
				if started {
					tokens = append(tokens, cur.String())
					cur.Reset()
					started = false
				}
				continue
			}
			cur.WriteRune(ch)
			started = true
		}
		if started {
			tokens = append(tokens, cur.String())
		}
	}
	return tokens
}

func tokensOf(entry AncestorProcess) []string {
	if len(entry.Argv) > 0 {
		return entry.Argv
	}
	return splitS4CmdlineTokens(entry.Cmdline)
}

func s4BaseName(token string) string {
	if slash := strings.LastIndex(token, "/"); slash >= 0 {
		return token[slash+1:]
	}
	return token
}

func isAgentRuntimeToken(token string) bool {
	if token == "" {
		return false
	}
	return agentRuntimeBases[s4BaseName(token)] || reAgentRuntime.MatchString(token)
}

func isS4ForbiddenToken(token string) bool {
	if token == "" {
		return false
	}
	return s4ForbiddenExecBases[s4BaseName(token)] || reS4ForbiddenPath.MatchString(token)
}

func isS4EnvAssign(token string) bool {
	eq := strings.Index(token, "=")
	if eq <= 0 {
		return false
	}
	for i, ch := range token[:eq] {
		if ch == '_' || (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (i > 0 && ch >= '0' && ch <= '9') {
			continue
		}
		return false
	}
	return true
}

func isModuleFlagToken(token string) bool {
	return token == "-m" || token == "--module"
}

func moduleValueFromToken(token string) (string, bool) {
	if strings.HasPrefix(token, "--module=") {
		return token[len("--module="):], true
	}
	if strings.HasPrefix(token, "-m=") {
		return token[len("-m="):], true
	}
	if strings.HasPrefix(token, "-m") && len(token) > 2 {
		return token[2:], true
	}
	return "", false
}

// GNU env(1) option model (aligned with go/jev-gate/identity.go).
type envArgClass int

const (
	envArgNone envArgClass = iota
	envArgRequired
	envArgOptional
	envArgTerminal
)

var envLongOptions = map[string]envArgClass{
	"argv0":                envArgRequired,
	"ignore-environment":   envArgNone,
	"null":                 envArgNone,
	"unset":                envArgRequired,
	"chdir":                envArgRequired,
	"split-string":         envArgRequired,
	"block-signal":         envArgOptional,
	"default-signal":       envArgOptional,
	"ignore-signal":        envArgOptional,
	"list-signal-handling": envArgNone,
	"debug":                envArgNone,
	"help":                 envArgTerminal,
	"version":              envArgTerminal,
}

func resolveEnvLongOption(name string) (string, envArgClass, bool) {
	if class, exact := envLongOptions[name]; exact {
		return name, class, true
	}
	var match string
	var class envArgClass
	matches := 0
	for candidate, candidateClass := range envLongOptions {
		if strings.HasPrefix(candidate, name) {
			match = candidate
			class = candidateClass
			matches++
		}
	}
	if matches == 1 {
		return match, class, true
	}
	return "", 0, false
}

func envOnlyOperands(tail []string) bool {
	operandPhase := false
	for _, token := range tail {
		if !operandPhase && (token == "--" || token == "-") {
			operandPhase = true
			continue
		}
		if isS4EnvAssign(token) {
			operandPhase = true
			continue
		}
		return false
	}
	return true
}

func envSplitString(str string) ([]string, bool) {
	var args []string
	var cur strings.Builder
	sep := true
	dq, sq := false, false
	for i := 0; i < len(str); {
		switch ch := str[i]; {
		case ch == '\'':
			if dq {
				cur.WriteByte(ch)
				i++
				continue
			}
			sq = !sq
			sep = false
			i++
			continue
		case ch == '"':
			if sq {
				cur.WriteByte(ch)
				i++
				continue
			}
			dq = !dq
			sep = false
			i++
			continue
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\v' || ch == '\f' || ch == '\r':
			if sq || dq {
				cur.WriteByte(ch)
				i++
				continue
			}
			if !sep {
				args = append(args, cur.String())
				cur.Reset()
				sep = true
			}
			i++
			continue
		case ch == '#':
			if sep {
				return args, true
			}
			cur.WriteByte(ch)
			i++
			continue
		case ch == '\\':
			if sq && i+1 < len(str) && str[i+1] != '\\' && str[i+1] != '\'' {
				cur.WriteByte(ch)
				i++
				continue
			}
			if i+1 >= len(str) {
				return nil, false
			}
			switch next := str[i+1]; next {
			case '"', '#', '$', '\'', '\\':
				sep = false
				cur.WriteByte(next)
				i += 2
				continue
			case '_':
				if !dq {
					if !sep {
						args = append(args, cur.String())
						cur.Reset()
						sep = true
					}
					i += 2
					continue
				}
				sep = false
				cur.WriteByte(' ')
				i += 2
				continue
			case 'c':
				if dq {
					return nil, false
				}
				if !sep {
					args = append(args, cur.String())
				}
				return args, true
			case 'f':
				sep = false
				cur.WriteByte('\f')
				i += 2
				continue
			case 'n':
				sep = false
				cur.WriteByte('\n')
				i += 2
				continue
			case 'r':
				sep = false
				cur.WriteByte('\r')
				i += 2
				continue
			case 't':
				sep = false
				cur.WriteByte('\t')
				i += 2
				continue
			case 'v':
				sep = false
				cur.WriteByte('\v')
				i += 2
				continue
			default:
				return nil, false
			}
		case ch == '$':
			if sq {
				sep = false
				cur.WriteByte(ch)
				i++
				continue
			}
			if i+2 < len(str) && str[i+1] == '{' &&
				(str[i+2] == '_' || (str[i+2] >= 'A' && str[i+2] <= 'Z') || (str[i+2] >= 'a' && str[i+2] <= 'z')) {
				end := i + 3
				for end < len(str) && (str[end] == '_' ||
					(str[end] >= '0' && str[end] <= '9') ||
					(str[end] >= 'A' && str[end] <= 'Z') ||
					(str[end] >= 'a' && str[end] <= 'z')) {
					end++
				}
				if end < len(str) && str[end] == '}' {
					sep = false
					cur.WriteString(str[i : end+1])
					i = end + 1
					continue
				}
			}
			return nil, false
		default:
			sep = false
			cur.WriteByte(ch)
			i++
		}
	}
	if dq || sq {
		return nil, false
	}
	if !sep {
		args = append(args, cur.String())
	}
	return args, true
}

func envCommandTokens(tail []string, depth int) ([]string, bool) {
	if depth > maxTokenUnwrapDepth {
		return nil, false
	}
	optionsDone := false
	for len(tail) > 0 {
		token := tail[0]
		if !optionsDone && (token == "-" || token == "--") {
			optionsDone = true
			tail = tail[1:]
			continue
		}
		if optionsDone || isS4EnvAssign(token) || !strings.HasPrefix(token, "-") {
			if isS4EnvAssign(token) {
				tail = tail[1:]
				optionsDone = true
				continue
			}
			return tail, true
		}
		if strings.HasPrefix(token, "--") {
			name := token[2:]
			inline := ""
			hasInline := false
			if eq := strings.Index(name, "="); eq >= 0 {
				inline, name, hasInline = name[eq+1:], name[:eq], true
			}
			if name == "" {
				return nil, false
			}
			resolved, class, ok := resolveEnvLongOption(name)
			if !ok {
				return nil, false
			}
			switch class {
			case envArgTerminal:
				return nil, false
			case envArgNone:
				if hasInline {
					return nil, false
				}
				if resolved == "null" {
					if envOnlyOperands(tail[1:]) {
						return nil, true
					}
					return nil, false
				}
				tail = tail[1:]
				continue
			case envArgOptional:
				tail = tail[1:]
				continue
			default: // envArgRequired
				if hasInline {
					if resolved == "split-string" {
						pieces, ok := envSplitString(inline)
						if !ok {
							return nil, false
						}
						tail = append(pieces, tail[1:]...)
						continue
					}
					tail = tail[1:]
					continue
				}
				if len(tail) < 2 {
					return nil, false
				}
				if resolved == "split-string" {
					pieces, ok := envSplitString(tail[1])
					if !ok {
						return nil, false
					}
					tail = append(pieces, tail[2:]...)
					continue
				}
				tail = tail[2:]
				continue
			}
		}
		cluster := token
		consume := 1
		for pos := 1; pos < len(cluster); pos++ {
			switch cluster[pos] {
			case 'i', 'v':
				continue
			case '0':
				if envOnlyOperands(tail[1:]) {
					return nil, true
				}
				return nil, false
			case 'a', 'u', 'C':
				if pos+1 < len(cluster) {
					pos = len(cluster)
					continue
				}
				if len(tail) < 2 {
					return nil, false
				}
				consume = 2
				pos = len(cluster)
			case 'S':
				if pos+1 < len(cluster) {
					pieces, ok := envSplitString(cluster[pos+1:])
					if !ok {
						return nil, false
					}
					tail = append(pieces, tail[1:]...)
				} else if len(tail) >= 2 {
					pieces, ok := envSplitString(tail[1])
					if !ok {
						return nil, false
					}
					tail = append(pieces, tail[2:]...)
				} else {
					return nil, false
				}
				optionsDone = false
				consume = 0
				pos = len(cluster)
			default:
				return nil, false
			}
		}
		tail = tail[consume:]
	}
	return nil, true
}

func unwrapEnvLoop(tokens []string, depth int) ([]string, int, bool) {
	for len(tokens) > 0 {
		if s4BaseName(tokens[0]) == "env" {
			if depth > maxTokenUnwrapDepth {
				return nil, depth, false
			}
			residual, ok := envCommandTokens(tokens[1:], depth)
			if !ok || len(residual) == 0 {
				return nil, depth, false
			}
			tokens = residual
			depth++
			continue
		}
		if isS4EnvAssign(tokens[0]) {
			tokens = tokens[1:]
			continue
		}
		return tokens, depth, true
	}
	return nil, depth, false
}

func unwrapInterpreterTail(tokens []string, family interpreterFamily) (tail []string, isModule bool, ok bool) {
	base := s4BaseName(tokens[0])
	for index := 1; index < len(tokens); index++ {
		token := tokens[index]
		if token == "--" {
			if index+1 < len(tokens) {
				return tokens[index+1:], false, true
			}
			return nil, false, false
		}
		switch family {
		case interpreterNode:
			if nodeInlineTextFlags[token] ||
				strings.HasPrefix(token, "--eval=") || strings.HasPrefix(token, "--print=") ||
				strings.HasPrefix(token, "-e=") || strings.HasPrefix(token, "-p=") {
				return nil, false, false
			}
			if nodeFlagsWithArgument[token] || (base == "bun" && token == "-c") {
				index++
				continue
			}
			if strings.HasPrefix(token, "-") {
				continue
			}
			return tokens[index:], false, true
		case interpreterPython:
			if isModuleFlagToken(token) {
				if index+1 < len(tokens) {
					return []string{tokens[index+1]}, true, true
				}
				return nil, false, false
			}
			if value, hasMod := moduleValueFromToken(token); hasMod {
				return []string{value}, true, true
			}
			if pythonInlineTextFlags[token] ||
				strings.HasPrefix(token, "-c") || strings.HasPrefix(token, "--command=") {
				return nil, false, false
			}
			if pythonFlagsWithArgument[token] {
				index++
				continue
			}
			if strings.HasPrefix(token, "-") {
				continue
			}
			return tokens[index:], false, true
		case interpreterShell:
			if shellInlineTextFlags[token] || strings.HasPrefix(token, "--command=") {
				return nil, false, false
			}
			if shellFlagsWithArgument[token] {
				index++
				continue
			}
			if strings.HasPrefix(token, "--") {
				continue
			}
			if (strings.HasPrefix(token, "-") || strings.HasPrefix(token, "+")) && len(token) > 1 {
				cluster := token[1:]
				if strings.HasPrefix(token, "-") && strings.ContainsAny(cluster, "cs") {
					return nil, false, false
				}
				last := cluster[len(cluster)-1]
				if last == 'o' || last == 'O' {
					index++
				}
				continue
			}
			return tokens[index:], false, true
		}
	}
	return nil, false, false
}

func matchExecutableTokens(tokens []string, match func(string) bool, depth int) bool {
	for depth <= maxTokenUnwrapDepth && len(tokens) > 0 {
		unwrapped, nextDepth, ok := unwrapEnvLoop(tokens, depth)
		if !ok || len(unwrapped) == 0 {
			return false
		}
		tokens = unwrapped
		depth = nextDepth
		if match(tokens[0]) {
			return true
		}
		family := interpreterFamilyOf(s4BaseName(tokens[0]))
		if family == interpreterNone {
			return false
		}
		tail, isModule, ok := unwrapInterpreterTail(tokens, family)
		if !ok || len(tail) == 0 {
			return false
		}
		if isModule {
			return match(tail[0])
		}
		tokens = tail
		depth++
	}
	return false
}

func isAgentRuntimeTokens(tokens []string) bool {
	return matchExecutableTokens(tokens, isAgentRuntimeToken, 0)
}

// IsAgentRuntimeCmdline determines if a cmdline indicates an agent runtime process
// (pi, pig, claude/claude-code/claude-pty, or env/interpreter-wrapped runtime).
func IsAgentRuntimeCmdline(cmdline string) bool {
	if cmdline == "" {
		return false
	}
	return isAgentRuntimeTokens(splitS4CmdlineTokens(cmdline))
}

func isS4ForbiddenAncestorTokens(tokens []string) bool {
	if len(tokens) == 0 {
		// Fail closed on empty/unreadable ancestor cmdline.
		return true
	}
	return matchExecutableTokens(tokens, isS4ForbiddenToken, 0)
}

// isS4ForbiddenAncestorCmdline detects any active agent or dispatch runtime in
// intermediate S4 ancestors (fail-closed on empty cmdline).
func isS4ForbiddenAncestorCmdline(cmdline string) bool {
	if strings.TrimSpace(cmdline) == "" {
		return true
	}
	return isS4ForbiddenAncestorTokens(splitS4CmdlineTokens(cmdline))
}

// ArgvCache caches parsed arguments from PIG_HARNESS_ARGV_FILE across turns within a session.
type ArgvCache struct {
	mu       sync.Mutex
	cached   bool
	fileArgs []string
}

// Reset clears the cached arguments.
func (c *ArgvCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cached = false
	c.fileArgs = nil
}

// Get returns the cached file arguments and true if previously cached.
func (c *ArgvCache) Get() ([]string, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cached {
		return nil, false
	}
	res := make([]string, len(c.fileArgs))
	copy(res, c.fileArgs)
	return res, true
}

// Set stores the file arguments into cache.
func (c *ArgvCache) Set(args []string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cached = true
	c.fileArgs = make([]string, len(args))
	copy(c.fileArgs, args)
}

var (
	defaultArgvCacheMu sync.Mutex
	defaultArgvCache   = &ArgvCache{}
)

// ResetDefaultArgvCache resets the package-level default argv cache for testing purposes.
func ResetDefaultArgvCache() {
	defaultArgvCacheMu.Lock()
	defer defaultArgvCacheMu.Unlock()
	defaultArgvCache.Reset()
}

// LoadEffectiveArgs merges baseArgs (typically os.Args) with arguments read from PIG_HARNESS_ARGV_FILE.
// In PiG, Go extension subprocesses are launched with empty arguments (only the binary path);
// PiG points PIG_HARNESS_ARGV_FILE to a JSON array of harness CLI arguments (aligned with
// runtime-node/process-identity.mjs:21-22 and harness_identity.go:24).
//
// Fail-closed policy (M2):
// If PIG_HARNESS_ARGV_FILE is set but the file cannot be read or contains invalid JSON,
// it returns an error so caller fails closed to subagent (defense against attacker tampering
// or suppressing argv-based negative markers like --name role-).
// Only when PIG_HARNESS_ARGV_FILE is completely unset/empty does it safely fall back to baseArgs.
//
// Post-use environment (packed cell):
// PIG_HARNESS_ARGV_FILE is deliberately NOT deleted after the read. Extensions inside one
// packed cell share the process environment, so a single-extension unset would destroy the
// file path for every sibling that resolves its identity later (e.g. at EventSessionStart).
// The variable stays readable and is only ever an additional NEGATIVE marker source: it can
// push the verdict toward subagent, it can never elevate a session to main.
//
// Caching across turns:
// Successful parse results are stored in the ArgvCache so subsequent turns within the same
// process still retain effective arguments even if the variable disappears (harness cleanup,
// a re-export pointing at a missing path, etc.).
// Three states are distinguished deliberately:
//  1. env unset and nothing cached (legitimate fallback to os.Args) - NOT cached, so a later turn
//     that does see an env var still reads it.
//  2. env set and parse succeeded - cached; later turns reuse it.
//  3. env set but read/parse failed - error is returned and the failure is NOT cached, so
//     fail-closed is re-evaluated on every call instead of being frozen into "always subagent".
func LoadEffectiveArgs(getenv func(string) string, baseArgs []string) ([]string, error) {
	return LoadEffectiveArgsWithCache(getenv, baseArgs, defaultArgvCache)
}

// LoadEffectiveArgsWithCache merges baseArgs with arguments read from PIG_HARNESS_ARGV_FILE,
// utilizing the provided ArgvCache (or default package cache if nil).
//
// The environment variable is kept after the read (see LoadEffectiveArgs): inside a packed
// cell it is shared state that sibling extensions also consume; removing it from one
// extension would silently blind the others to the launch markers it carries.
func LoadEffectiveArgsWithCache(getenv func(string) string, baseArgs []string, cache *ArgvCache) ([]string, error) {
	if cache == nil {
		cache = defaultArgvCache
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	argvFile := strings.TrimSpace(getenv("PIG_HARNESS_ARGV_FILE"))
	if argvFile == "" {
		if cachedArgs, ok := cache.Get(); ok {
			return mergeArgs(baseArgs, cachedArgs), nil
		}
		return baseArgs, nil
	}

	data, err := os.ReadFile(argvFile)
	if err != nil {
		if getenv("PI_IDENTITY_DEBUG") == "1" {
			fmt.Fprintf(os.Stderr, "[subagent-identity] warning: failed to read PIG_HARNESS_ARGV_FILE %q: %v\n", argvFile, err)
		}
		return nil, fmt.Errorf("read PIG_HARNESS_ARGV_FILE %q failed: %w", argvFile, err)
	}

	var fileArgs []string
	if err := json.Unmarshal(data, &fileArgs); err != nil {
		if getenv("PI_IDENTITY_DEBUG") == "1" {
			fmt.Fprintf(os.Stderr, "[subagent-identity] warning: failed to parse PIG_HARNESS_ARGV_FILE %q: %v\n", argvFile, err)
		}
		return nil, fmt.Errorf("parse PIG_HARNESS_ARGV_FILE %q failed: %w", argvFile, err)
	}

	cache.Set(fileArgs)
	return mergeArgs(baseArgs, fileArgs), nil
}

func mergeArgs(baseArgs, fileArgs []string) []string {
	seen := make(map[string]bool, len(baseArgs)+len(fileArgs))
	combined := make([]string, 0, len(baseArgs)+len(fileArgs))
	for _, a := range baseArgs {
		if !seen[a] {
			seen[a] = true
			combined = append(combined, a)
		}
	}
	for _, a := range fileArgs {
		if !seen[a] {
			seen[a] = true
			combined = append(combined, a)
		}
	}
	return combined
}

func negativeEnvMarker(env map[string]string) (string, bool) {
	if strings.TrimSpace(env["DISPATCH_ROLE"]) != "" {
		return "DISPATCH_ROLE=" + env["DISPATCH_ROLE"], true
	}
	if env["PI_SUBAGENT"] == "1" {
		return "PI_SUBAGENT=1", true
	}
	if strings.TrimSpace(env["PI_ROLE"]) != "" {
		return "PI_ROLE=" + env["PI_ROLE"], true
	}
	return "", false
}

// StripPromptArgTokens removes prompt-carrying flags (-i/-p/--prompt/--print)
// and the prompt text argument each consumes, so main-agent prompt text that
// mentions "--agent", "--name role-", or "/tmp/dispatch-..." is not mistaken
// for a subagent launch marker. Aligned with go/jev-gate/identity.go.
func StripPromptArgTokens(tokens []string) []string {
	structural := make([]string, 0, len(tokens))
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if token == "-i" || token == "-p" || token == "--prompt" || token == "--print" {
			if index+1 < len(tokens) {
				next := tokens[index+1]
				if !strings.HasPrefix(next, "@") &&
					(!strings.HasPrefix(next, "-") || strings.HasPrefix(next, "---")) {
					index++
				}
			}
			continue
		}
		if strings.HasPrefix(token, "-i=") || strings.HasPrefix(token, "-p=") ||
			strings.HasPrefix(token, "--prompt=") || strings.HasPrefix(token, "--print=") {
			continue
		}
		structural = append(structural, token)
	}
	return structural
}

// HasSubagentCliFlags reports whether argv carries a dispatch launch marker:
// --agent <val> / --agent=*, --name role-* / --name=role-*, or a token
// containing /tmp/herdr-role-sessions or /tmp/dispatch-. Prompt args are
// stripped first.
func HasSubagentCliFlags(tokens []string) bool {
	_, hit := argvMarkerDescription(tokens)
	return hit
}

func argvMarkerDescription(args []string) (string, bool) {
	tokens := StripPromptArgTokens(args)
	for index, token := range tokens {
		if token == "--agent" && index+1 < len(tokens) {
			return "argv has --agent", true
		}
		if strings.HasPrefix(token, "--agent=") {
			return "argv has --agent", true
		}
		if token == "--name" && index+1 < len(tokens) && strings.HasPrefix(tokens[index+1], "role-") {
			return "argv has --name role-", true
		}
		if strings.HasPrefix(token, "--name=role-") {
			return "argv has --name role-", true
		}
		if strings.Contains(token, "/tmp/herdr-role-sessions") {
			return "argv has /tmp/herdr-role-sessions", true
		}
		if strings.Contains(token, "/tmp/dispatch-") {
			return "argv has /tmp/dispatch-", true
		}
	}
	return "", false
}

// SubagentLaunchMarker inspects environment and argv for negative markers.
// If any matches, returns the marker description and true (immediately subagent).
func SubagentLaunchMarker(getenv func(string) string, args []string) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if val := getenv("DISPATCH_ROLE"); strings.TrimSpace(val) != "" {
		return "DISPATCH_ROLE=" + val, true
	}
	if getenv("PI_SUBAGENT") == "1" {
		return "PI_SUBAGENT=1", true
	}
	if strings.TrimSpace(getenv("PI_ROLE")) != "" {
		return "PI_ROLE is set", true
	}
	if marker, hit := argvMarkerDescription(args); hit {
		return marker, true
	}
	return "", false
}

// IdentityEnv encapsulates environmental inputs for testing and production identity resolution.
type IdentityEnv struct {
	Getenv      func(string) string
	Args        []string
	PID         int
	Timeout     time.Duration
	ReadStat    func(int) (int, bool)
	ReadCmdline func(int) string
	ReadArgv    func(int) []string
	ReadEnviron func(int) map[string]string
	// Environ lists the process environment as "KEY=VALUE" entries. It is only used to
	// enumerate PIG_EXT_SOCKET_<NAME> keys, whose names are not known in advance; every
	// value is re-read through Getenv, so an entry listed but empty is not proof.
	Environ func() []string
	// HcSocketPath overrides the herdr-core socket for tests; the production
	// value is the hard-coded HcSocketFile, never HC_TERMINAL_SOCKET.
	HcSocketPath string
	// QueryHcSocket is the herdr-core terminal.get query; the hc record also
	// carries the parent address, the top-level check a plain (pid, ok)
	// answer cannot express.
	QueryHcSocket func(socketPath, termID string, timeout time.Duration) (HcTerminalInfo, bool)
	ArgvCache     *ArgvCache
}

// DetectSubprocessForm reports whether this process runs the extension out of process
// (isolated subprocess or packed cell member) and which environment entry proves it.
//
// PiG transports an extension out of process in three shapes, and only the first sets
// PIG_EXT_SOCKET:
//   - isolated process: PIG_EXT_SOCKET and PIG_EXT_NAME (subprocess/host.go:3189, doc.go:11);
//   - packed cell member: one PIG_EXT_SOCKET_<NAME> per member, no PIG_EXT_SOCKET at all
//     (subprocess/packed_go.go:422, doc.go:11-12). A Go extension under PiG runs as a packed
//     cell member by default, so this is the ordinary production shape;
//   - packed cell process: PIG_EXT_PACKED_CELL and PIG_EXT_ACTIVE_MEMBERS
//     (subprocess/packed_go.go:495-497).
//
// Keys are matched by prefix against the enumerated environment and then re-validated through
// getenv: a listed key whose value is empty ("PIG_EXT_SOCKET_X=") is not proof, and the key
// is queried exactly as enumerated (Linux environment names are case-sensitive, so no case
// folding is applied).
func DetectSubprocessForm(getenv func(string) string, environ func() []string) (bool, string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(getenv(socketEnvName)) != "" {
		return true, socketEnvName
	}
	if strings.TrimSpace(getenv(packedCellEnvName)) != "" {
		return true, packedCellEnvName
	}
	if strings.TrimSpace(getenv(activeMembersEnvName)) != "" {
		return true, activeMembersEnvName
	}
	if environ == nil {
		return false, ""
	}
	for _, entry := range environ() {
		key, _, hasValue := strings.Cut(entry, "=")
		if !hasValue || !strings.HasPrefix(key, socketEnvNamePrefix) {
			continue
		}
		if strings.TrimSpace(getenv(key)) != "" {
			return true, key
		}
	}
	return false, ""
}

// DefaultIdentityEnv constructs standard production identity environment.
func DefaultIdentityEnv() IdentityEnv {
	return IdentityEnv{
		Getenv:        os.Getenv,
		Args:          os.Args,
		PID:           os.Getpid(),
		Timeout:       IdentityQueryTimeout,
		ReadStat:      ReadProcPpid,
		ReadCmdline:   ReadProcCmdline,
		ReadArgv:      ReadProcArgv,
		ReadEnviron:   ReadProcEnviron,
		Environ:       os.Environ,
		HcSocketPath:  HcSocketFile,
		QueryHcSocket: QueryHcTerminalInfo,
		ArgvCache:     defaultArgvCache,
	}
}

// identityWarnOnce deduplicates the single stderr warning emitted when identity cannot be
// verified (S1/S2/S3/S4) and resolution therefore fails closed to subagent.
// The 1500ms budget is never extended and no blocking retry layer is stacked on top:
// one line per process, that is the whole observability contract.
//
// Known limitation: PiG redirects an extension subprocess's stderr to a temporary file that it
// normally does not keep (ref/PiG coding/extension/host/subprocess/host.go:3238-3248, D56), so in the
// deployed shape this line may be invisible. It is a best-effort signal, not a delivery channel.
var identityWarnOnce sync.Once

// ResetIdentityWarnOnce resets identityWarnOnce for testing purposes.
func ResetIdentityWarnOnce() {
	identityWarnOnce = sync.Once{}
}

// reportIdentityWarn emits exactly one warning line per process for an identity that could not
// be verified (fail-closed to subagent). The branch (S1/S2/S3/S4) is named in reason.
// Additional detail is only printed when PI_IDENTITY_DEBUG=1.
func reportIdentityWarn(reason string) {
	identityWarnOnce.Do(func() {
		fmt.Fprintf(os.Stderr, "[subagent-identity] warning: identity not verified, fail-closed to subagent: %s\n", reason)
	})
	if os.Getenv("PI_IDENTITY_DEBUG") == "1" {
		fmt.Fprintf(os.Stderr, "[subagent-identity] debug: identity not verified (%s)\n", reason)
	}
}

// failClosed logs the deduplicated warning for a failed identity check and returns the
// fail-closed verdict (subagent) with the caller's reason. Every fail-closed branch (S1-S4)
// returns through here, so a degraded identity is always observable once, never silently.
func failClosed(reason string) (bool, string) {
	reportIdentityWarn(reason)
	return true, reason
}

// describeAncestorChain renders the /proc ancestry chain for diagnostics (oldest-last).
func describeAncestorChain(chain []AncestorProcess) string {
	parts := make([]string, 0, len(chain))
	for _, entry := range chain {
		cmd := entry.Cmdline
		if len(cmd) > 40 {
			cmd = cmd[:40]
		}
		if cmd != "" {
			parts = append(parts, fmt.Sprintf("%d(%s)", entry.PID, cmd))
		} else {
			parts = append(parts, strconv.Itoa(entry.PID))
		}
	}
	return strings.Join(parts, " <- ")
}

// ResolveAgentIdentityWithEnv performs fail-closed identity resolution.
// Returns isSubagent (true = subagent or unverified) and reason string.
//
// Identity criteria (S1-S4), all of which must hold to be recognised as the main agent:
//   - S1: HC_TERMINAL_ID must be a valid herdr-core terminal address (^t[0-9a-z]+$) and
//     its terminal.get record must be top-level (parent is the JSON literal null).
//   - S2: the running herdr-core server must answer terminal.get with a matching,
//     live record carrying a positive pid.
//     Failure/timeout -> fail-closed subagent plus one deduplicated warning line.
//   - S3: the terminal's pid must be a strict ancestor of the resolved host process.
//   - S4: no other agent runtime may sit between the host and the terminal shell.
//
// Host resolution is anchored on the process topology, never on terminal naming:
//   - subprocess form (DetectSubprocessForm: PIG_EXT_SOCKET, a PIG_EXT_SOCKET_<NAME> entry, or
//     PIG_EXT_PACKED_CELL / PIG_EXT_ACTIVE_MEMBERS): walk upward from self and take the FIRST
//     agent-runtime cmdline as the host; none below the terminal shell -> fail-closed subagent.
//   - fused form (none of those): self is the host; an unrecognisable self cmdline
//     -> fail-closed subagent.
func ResolveAgentIdentityWithEnv(env IdentityEnv) (bool, string) {
	customProcReaders := env.ReadStat != nil || env.ReadCmdline != nil || env.ReadArgv != nil
	if env.Getenv == nil {
		env.Getenv = os.Getenv
	}
	if env.ReadStat == nil {
		env.ReadStat = ReadProcPpid
	}
	if env.ReadCmdline == nil {
		env.ReadCmdline = ReadProcCmdline
	}
	if env.ReadArgv == nil && !customProcReaders {
		env.ReadArgv = ReadProcArgv
	}
	if env.ReadEnviron == nil && !customProcReaders {
		env.ReadEnviron = ReadProcEnviron
	}
	if env.Environ == nil {
		env.Environ = os.Environ
	}
	if env.HcSocketPath == "" {
		env.HcSocketPath = HcSocketFile
	}
	if env.QueryHcSocket == nil {
		env.QueryHcSocket = QueryHcTerminalInfo
	}
	if env.Timeout <= 0 {
		env.Timeout = IdentityQueryTimeout
	}

	// Merge os.Args with PIG_HARNESS_ARGV_FILE arguments if present.
	// Fail-closed policy (M2): if PIG_HARNESS_ARGV_FILE is set but read/parse fails,
	// resolve as subagent immediately.
	//
	// Isolation (test-fix R2): a nil env.ArgvCache must NOT fall back to the
	// package-level defaultArgvCache — that global is shared with the host
	// process and can already hold a --name role- marker read from a real
	// harness PIG_HARNESS_ARGV_FILE, which would poison every mocked identity
	// resolution. Only DefaultIdentityEnv (production) passes the global cache.
	argvCache := env.ArgvCache
	if argvCache == nil {
		argvCache = &ArgvCache{}
	}
	effectiveArgs, err := LoadEffectiveArgsWithCache(env.Getenv, env.Args, argvCache)
	if err != nil {
		return true, fmt.Sprintf("argv bridge failed: %v", err)
	}

	// Negative launch markers
	if marker, hit := SubagentLaunchMarker(env.Getenv, effectiveArgs); hit {
		return true, fmt.Sprintf("launch marker: %s", marker)
	}

	// S1/S2 (hc shape): HC_TERMINAL_ID must match ^t[0-9a-z]+$ and
	// terminal.get must return a live top-level record — a "state" present
	// but not "live" fails; parent must be the JSON literal null, since a
	// `hc run --bg` subagent terminal always carries its parent's address —
	// plus a matching address and a positive pid that becomes the shell_pid
	// S3/S4 run against.
	var shellPID int
	termID := strings.TrimSpace(env.Getenv("HC_TERMINAL_ID"))
	if termID == "" {
		return failClosed("S1: HC_TERMINAL_ID unset or empty")
	}
	if !hcTerminalIDPattern.MatchString(termID) {
		return failClosed(fmt.Sprintf("S1: HC_TERMINAL_ID=%s is not a terminal address (no ^t[0-9a-z]+$ match)", termID))
	}
	info, ok := env.QueryHcSocket(env.HcSocketPath, termID, env.Timeout)
	if !ok || info.Address != termID || info.PID <= 0 {
		return failClosed(fmt.Sprintf("S2: hc terminal.get for %s failed, timed out or mismatched", termID))
	}
	if info.Parent != "" {
		return failClosed(fmt.Sprintf("S1: HC_TERMINAL_ID=%s has parent=%s (subagent terminal)", termID, info.Parent))
	}
	shellPID = info.PID

	// S3: /proc ancestry chain must contain shellPID, and every hop up to the
	// shell must have a readable cmdline/argv (empty cmdline fails closed).
	chain := readAncestorChainFull(env.PID, IdentityAncestorMaxHops, env.ReadStat, env.ReadCmdline, env.ReadArgv, env.ReadEnviron)
	if len(chain) == 0 {
		return failClosed("S3: /proc ancestry for this process is unreadable")
	}
	for idx := range chain {
		if len(chain[idx].Argv) == 0 {
			chain[idx].Argv = splitS4CmdlineTokens(chain[idx].Cmdline)
		}
	}

	shellIndex := -1
	for idx, entry := range chain {
		if entry.PID == shellPID {
			shellIndex = idx
			break
		}
	}
	if shellIndex < 0 {
		return failClosed(fmt.Sprintf("S3: terminal %s shell_pid=%d is not in this process ancestry [%s]", termID, shellPID, describeAncestorChain(chain)))
	}
	for hop := 0; hop <= shellIndex; hop++ {
		entry := chain[hop]
		if len(entry.Argv) == 0 && strings.TrimSpace(entry.Cmdline) == "" {
			return failClosed(fmt.Sprintf("S3: ancestor pid=%d at hop=%d has an empty or unreadable cmdline", entry.PID, hop))
		}
	}

	// S4a: scan hops 0..shellIndex-1 for negative environment markers and
	// subagent CLI flags (with prompt argument tokens stripped).
	for hop := 0; hop < shellIndex; hop++ {
		ancestor := chain[hop]
		ancestorEnv := ancestor.Env
		if ancestorEnv == nil && hop == 0 {
			ancestorEnv = map[string]string{
				"DISPATCH_ROLE": env.Getenv("DISPATCH_ROLE"),
				"PI_SUBAGENT":   env.Getenv("PI_SUBAGENT"),
				"PI_ROLE":       env.Getenv("PI_ROLE"),
			}
		}
		if marker, hit := negativeEnvMarker(ancestorEnv); hit {
			return failClosed(fmt.Sprintf("S4: ancestor pid=%d at hop=%d has %s", ancestor.PID, hop, marker))
		}
		if HasSubagentCliFlags(tokensOf(ancestor)) {
			cmd := ancestor.Cmdline
			if cmd == "" {
				cmd = strings.Join(ancestor.Argv, " ")
			}
			if len(cmd) > 60 {
				cmd = cmd[:60]
			}
			return failClosed(fmt.Sprintf("S4: subagent CLI flag in ancestor pid=%d %q", ancestor.PID, cmd))
		}
	}

	// Host process topology determination.
	subprocessForm, subprocessProof := DetectSubprocessForm(env.Getenv, env.Environ)

	hostIndex := -1
	if subprocessForm {
		// Walk upward from self and take the FIRST agent-runtime ancestor as the host.
		for idx := 0; idx < shellIndex; idx++ {
			if isAgentRuntimeTokens(tokensOf(chain[idx])) {
				hostIndex = idx
				break
			}
		}
		if hostIndex < 0 {
			return failClosed(fmt.Sprintf("S3: no agent-runtime ancestor for subprocess pid=%d below terminal shell pid=%d (form: %s) [%s]", chain[0].PID, shellPID, subprocessProof, describeAncestorChain(chain)))
		}
	} else {
		// Fused form: self is the host; an unrecognisable cmdline cannot be proven to be one.
		if !isAgentRuntimeTokens(tokensOf(chain[0])) {
			return failClosed(fmt.Sprintf("S3: fused form but self pid=%d cmdline %q is not an agent runtime [%s]", chain[0].PID, chain[0].Cmdline, describeAncestorChain(chain)))
		}
		hostIndex = 0
	}

	if shellIndex < hostIndex {
		return failClosed(fmt.Sprintf("S3: terminal shell_pid=%d at hop=%d is below host pid=%d at hop=%d (shell is a descendant of this process's host)", shellPID, shellIndex, chain[hostIndex].PID, hostIndex))
	}
	if shellIndex == hostIndex {
		return failClosed(fmt.Sprintf("S3: terminal shell_pid=%d at hop=%d is the same process as host pid=%d (expected a strict ancestor, got self)", shellPID, shellIndex, chain[hostIndex].PID))
	}

	// S4b: between hop 0 and shell_pid, no other agent or dispatch runtime
	// (pi/pig/claude/agy/antigravity/codex/grok/dispatch-agent) may appear
	// besides the resolved host itself.
	for hop := 0; hop < shellIndex; hop++ {
		if hop == hostIndex {
			continue
		}
		ancestor := chain[hop]
		if isS4ForbiddenAncestorTokens(tokensOf(ancestor)) {
			cmd := ancestor.Cmdline
			if cmd == "" {
				cmd = strings.Join(ancestor.Argv, " ")
			}
			if len(cmd) > 60 {
				cmd = cmd[:60]
			}
			return failClosed(fmt.Sprintf("S4: agent runtime ancestor pid=%d %q between host and terminal shell", ancestor.PID, cmd))
		}
	}

	return false, fmt.Sprintf("S1-S4 hold: terminal=%s shell_pid=%d hop=%d", termID, shellPID, shellIndex)
}

// ResolveAgentIdentity resolves identity using DefaultIdentityEnv.
func ResolveAgentIdentity() (bool, string) {
	return ResolveAgentIdentityWithEnv(DefaultIdentityEnv())
}

// IsSubagentSession returns true if current session is a subagent (or cannot be proven as main).
// Honors PI_IDENTITY_DEBUG=1 for diagnostic logging to stderr.
func IsSubagentSession() bool {
	isSubagent, reason := ResolveAgentIdentity()
	if os.Getenv("PI_IDENTITY_DEBUG") == "1" {
		status := "main"
		if isSubagent {
			status = "subagent"
		}
		fmt.Fprintf(os.Stderr, "[subagent-identity] %s: %s\n", status, reason)
	}
	return isSubagent
}

// ===== EXTENSION ENTRYPOINT & EVENT WIRING =====

var enforceWarnOnce sync.Once

func reportEnforceError(stage string, err error) {
	if err == nil {
		return
	}
	enforceWarnOnce.Do(func() {
		fmt.Fprintf(os.Stderr, "[subagent-identity] warning: failed to enforce tool exclusions on %s: %v\n", stage, err)
	})
	if os.Getenv("PI_IDENTITY_DEBUG") == "1" {
		fmt.Fprintf(os.Stderr, "[subagent-identity] debug: failed to enforce tool exclusions on %s: %v\n", stage, err)
	}
}

// ResetEnforceWarnOnce resets the enforceWarnOnce sync.Once for testing purposes.
func ResetEnforceWarnOnce() {
	enforceWarnOnce = sync.Once{}
}

// Extension constructs and returns the tool-guard extension instance for PiG.
func Extension() *sdk.Extension {
	e := sdk.New("tool-guard")

	// session_start: enforce tool exclusions on session startup
	e.OnEvent(sdk.EventSessionStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		isSubagent := IsSubagentSession()
		if _, err := EnforceToolExclusions(ctx, isSubagent); err != nil {
			reportEnforceError("session_start", err)
		}
		return nil, nil
	})

	// before_agent_start: second defense at each turn start (against session resumption / mid-way activation)
	// and strips leaked appendSystemPrompt / <addendum> blocks from subagent sessions.
	e.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		isSubagent := IsSubagentSession()
		if _, err := EnforceToolExclusions(ctx, isSubagent); err != nil {
			reportEnforceError("before_agent_start", err)
		}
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

	return e
}

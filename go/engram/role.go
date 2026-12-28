// Package engram is the PiG native Go extension that exposes the single
// multiplexed `engram` MCP tool of the external engram binary.
package engram

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Dispatch argv traces. A dispatched pig session carries its role on the
// command line even when the environment was scrubbed, so the launch-time argv
// is part of the role evidence.
const (
	dispatchNameFlag        = "--name"
	dispatchNamePrefix      = "--name="
	dispatchRoleArgPfx      = "role-"
	dispatchArgvPathMark    = "/tmp/dispatch-"
	subagentAgentFlag       = "--agent"
	subagentAgentFlagPrefix = "--agent="
	herdrRoleSessionsMark   = "/tmp/herdr-role-sessions"
	harnessArgvFileEnv      = "PIG_HARNESS_ARGV_FILE"
)

// roleSnapshot is the immutable launch identity of one extension instance.
//
// Every field is captured once, when Extension() builds the extension, and the
// decision derived from it is never re-evaluated against the live process
// environment: a later os.Unsetenv("DISPATCH_ROLE") (or any other in-process
// environment rewrite) must not be able to promote a read-only session to a
// writable one. Tests inject a snapshot directly instead of touching os.Environ.
type roleSnapshot struct {
	DispatchRole string
	ReportPath   string
	ReportParent string
	PISubagent   string
	PIRole       string
	Args         []string
	// HarnessArgs is the harness CLI argv read once from the
	// PIG_HARNESS_ARGV_FILE bridge PiG hands to extension subprocesses, which
	// are started with no argv of their own.
	HarnessArgs []string
	// ArgvLoadErr records a failure to read or parse PIG_HARNESS_ARGV_FILE. A
	// non-empty value fails closed: an empty DISPATCH_ROLE session must not be
	// promoted to writable while the argv bridge cannot be trusted.
	ArgvLoadErr string
}

// snapshotFromOS captures the current process identity. It is the only place in
// this extension that reads DISPATCH_* / PI_* / PIG_HARNESS_ARGV_FILE or
// os.Args.
func snapshotFromOS() roleSnapshot {
	snapshot := roleSnapshot{
		DispatchRole: os.Getenv("DISPATCH_ROLE"),
		ReportPath:   os.Getenv("DISPATCH_REPORT_PATH"),
		ReportParent: os.Getenv("DISPATCH_REPORT_PARENT"),
		PISubagent:   os.Getenv("PI_SUBAGENT"),
		PIRole:       os.Getenv("PI_ROLE"),
		Args:         append([]string(nil), os.Args...),
	}
	harnessArgs, err := loadHarnessArgv()
	if err != nil {
		snapshot.ArgvLoadErr = err.Error()
	} else {
		snapshot.HarnessArgs = harnessArgs
	}
	return snapshot
}

// loadHarnessArgv reads the harness argv bridge PiG exposes through
// PIG_HARNESS_ARGV_FILE (a JSON array of strings), matching tool-guard's
// LoadEffectiveArgs semantics:
//
//   - Unset or empty: no error, callers fall back to os.Args alone.
//   - Set but unreadable, invalid JSON, JSON null, or an array with non-string
//     elements: an error, so the snapshot fails closed instead of silently
//     trusting the marker-free os.Args.
//
// The environment variable is deliberately NOT unset or modified: inside one
// packed cell sibling extensions read the same PIG_HARNESS_ARGV_FILE.
func loadHarnessArgv() ([]string, error) {
	argvFile := strings.TrimSpace(os.Getenv(harnessArgvFileEnv))
	if argvFile == "" {
		return nil, nil
	}
	data, err := os.ReadFile(argvFile)
	if err != nil {
		return nil, fmt.Errorf("read %s %q failed: %w", harnessArgvFileEnv, argvFile, err)
	}
	var args []string
	if err := json.Unmarshal(data, &args); err != nil {
		return nil, fmt.Errorf("parse %s %q failed: %w", harnessArgvFileEnv, argvFile, err)
	}
	if args == nil {
		return nil, fmt.Errorf("parse %s %q failed: JSON null is not an argument array", harnessArgvFileEnv, argvFile)
	}
	return args, nil
}

// stripPromptArgTokens removes prompt-carrying flags and the single argument
// token each may consume, matching jev-gate's StripPromptArgTokens consumption
// rule: the next token counts as prompt text only when it does not start with
// "@" and is not flag-shaped, except that a "---"-led token is prompt text.
// A standalone "--" outside a flag value slot ends option parsing, so it and
// every following token are kept verbatim as positional arguments.
func stripPromptArgTokens(tokens []string) []string {
	structural := make([]string, 0, len(tokens))
	inValueSlot := false
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if inValueSlot {
			structural = append(structural, token)
			inValueSlot = false
			continue
		}
		if token == "--" {
			structural = append(structural, tokens[index:]...)
			break
		}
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
		next := ""
		if index+1 < len(tokens) {
			next = tokens[index+1]
		}
		inValueSlot = consumesNextArg(token, next, index+1 < len(tokens))
		structural = append(structural, token)
	}
	return structural
}

// dispatchArgvTraces lists the argv entries that prove a dispatched session.
// The returned slice is empty for an interactive launch.
//
// os.Args and the bridged harness argv are stripped and scanned separately so
// the last token of one slice can never swallow the first token of the other.
func (s roleSnapshot) dispatchArgvTraces() []string {
	traces := scanDispatchArgv(s.Args)
	traces = append(traces, scanDispatchArgv(s.HarnessArgs)...)
	return traces
}

// extractAgentDirArgs mirrors pig's ApplyAgentDirArg pre-scan: before parseArgs
// it walks tokens left to right without looking at other flags' value slots,
// removes every exact "--agent-dir" and its following token (when present),
// and keeps a standalone "--" plus everything after it verbatim. A missing or
// empty value makes pig exit before starting a session; it is still omitted
// here without reporting an error.
func extractAgentDirArgs(tokens []string) (rest []string, agentDirs []string) {
	rest = make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if token == "--" {
			rest = append(rest, tokens[i:]...)
			break
		}
		if token != "--agent-dir" {
			rest = append(rest, token)
			continue
		}
		if i+1 < len(tokens) {
			i++
			agentDirs = append(agentDirs, tokens[i])
		}
	}
	return rest, agentDirs
}

// scanDispatchArgv returns the dispatch markers found in one argv slice.
func scanDispatchArgv(tokens []string) []string {
	rest, agentDirs := extractAgentDirArgs(tokens)
	var traces []string
	for _, dir := range agentDirs {
		if pathMarkerToken(dir, true, false) {
			traces = append(traces, dir)
		}
	}
	args := stripPromptArgTokens(rest)
	inValueSlot := false
	afterDoubleDash := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		valueSlot := inValueSlot
		switch {
		case afterDoubleDash || valueSlot:
			inValueSlot = false
		case arg == "--":
			afterDoubleDash = true
			inValueSlot = false
		default:
			next := ""
			if i+1 < len(args) {
				next = args[i+1]
			}
			inValueSlot = consumesNextArg(arg, next, i+1 < len(args))
		}
		switch {
		case !valueSlot && !afterDoubleDash && (arg == dispatchNameFlag || arg == "-n") && i+1 < len(args) && strings.HasPrefix(args[i+1], dispatchRoleArgPfx):
			traces = append(traces, arg+" "+args[i+1])
			i++
			inValueSlot = false
		case !valueSlot && !afterDoubleDash && strings.HasPrefix(arg, dispatchNamePrefix) && strings.HasPrefix(strings.TrimPrefix(arg, dispatchNamePrefix), dispatchRoleArgPfx):
			traces = append(traces, arg)
		case !valueSlot && !afterDoubleDash && arg == subagentAgentFlag && i+1 < len(args):
			traces = append(traces, arg+" "+args[i+1])
			i++
			inValueSlot = false
		case !valueSlot && !afterDoubleDash && strings.HasPrefix(arg, subagentAgentFlagPrefix):
			traces = append(traces, arg)
		case pathMarkerToken(arg, valueSlot, afterDoubleDash):
			traces = append(traces, arg)
		}
	}
	return traces
}

// isPigValuelessFlag lists the boolean flags pig --help declares without a
// value argument. They consume no following token, so the next token must not
// be treated as a flag value slot. Flags that may take an argument (including
// --list-models and --export) are deliberately absent; consumesNextArg applies
// pig parseArgs' lookahead rules to value and unknown long flags.
func isPigValuelessFlag(arg string) bool {
	switch arg {
	case "--no-stdin", "--listen-share-extensions", "--continue", "-c",
		"--resume", "-r", "--no-session", "--no-tools", "-nt",
		"--no-builtin-tools", "-nbt", "--no-extensions", "-ne",
		"--no-mcp", "--no-skills", "-ns", "--no-prompt-templates", "-np",
		"--no-themes", "--no-context-files", "-nc", "--verbose",
		"--approve", "-a", "--no-approve", "-na", "--offline",
		"--help", "-h", "--version", "-v":
		return true
	}
	return false
}

// isPigUnconditionalValueFlag lists flags that consume the next token
// whenever it exists, even if that token starts with "-" or "@". It covers
// parseArgs' 23 unconditional value flags plus --piglet and --agent;
// --agent-dir is handled before the single-pass parser by extractAgentDirArgs,
// mirroring pig's ApplyAgentDirArg pre-scan.
func isPigUnconditionalValueFlag(arg string) bool {
	switch arg {
	case "--model", "--provider", "--api-key", "--system-prompt",
		"--append-system-prompt", "--thinking", "--session", "--fork",
		"--session-dir", "--session-id", "--name", "-n",
		"--tools", "-t", "--exclude-tools", "-xt", "--models",
		"--extension", "-e", "--skill", "--prompt-template", "--theme",
		"--export", "--piglet", "--agent":
		return true
	}
	return false
}

// isPigDashGuardedValueFlag lists flags that consume the next token only when
// it does not start with "-" (an "@" prefix does not prevent consumption).
func isPigDashGuardedValueFlag(arg string) bool {
	switch arg {
	case "--listen", "--use-theme", "--tui-mode", "--mode":
		return true
	}
	return false
}

// consumesNextArg matches pig parseArgs' lookahead consumption rules: known
// value flags consume unconditionally or guard a "-" prefix; boolean flags
// consume nothing; optional/unknown long flags guard both "-" and "@" prefixes.
// Inline values, unknown short flags and non-flags never open a value slot.
// Prompt flags are handled separately by stripPromptArgTokens, and "---"-led
// prompt text is deliberately excluded from long flags.
func consumesNextArg(arg, next string, hasNext bool) bool {
	if !hasNext {
		return false
	}
	if isPigUnconditionalValueFlag(arg) {
		return true
	}
	if isPigDashGuardedValueFlag(arg) {
		return !strings.HasPrefix(next, "-")
	}
	if isPigValuelessFlag(arg) {
		return false
	}
	if strings.HasPrefix(arg, "--") && len(arg) > 2 &&
		!strings.HasPrefix(arg, "---") && !strings.Contains(arg, "=") {
		return !strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "@")
	}
	return false
}

// isFlagShapedToken reports whether arg is flag-shaped for dispatch tracing:
// a single "-"/"--" and "---"-led prompt text are not flags, and a token
// whose flag name carries whitespace is bare prompt text. Inline "=" forms are
// judged by the name before "=", so "--session-dir=/tmp/herdr-role-sessions/s 1"
// remains flag-shaped evidence.
func isFlagShapedToken(arg string) bool {
	if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" || strings.HasPrefix(arg, "---") {
		return false
	}
	name := arg
	if before, _, found := strings.Cut(arg, "="); found {
		name = before
	}
	return len(name) > 1 && !strings.ContainsAny(name, " \t\n\r")
}

// pathMarkerToken reports whether arg carries a dispatch path marker.
//
// Any whitespace-free token containing a dispatch path marker is evidence
// ("/tmp/dispatch-task.md", "@/tmp/dispatch-task.md",
// "--session-dir=/tmp/herdr-role-sessions/s1", ...), as are "@" file references
// (including whitespace and after "--"), flag value slots, and flag-shaped
// tokens before option parsing ends. Other whitespace-bearing tokens are bare
// positional prompt text, not dispatch path evidence.
func pathMarkerToken(arg string, valueSlot bool, afterDoubleDash bool) bool {
	if !strings.Contains(arg, herdrRoleSessionsMark) && !strings.Contains(arg, dispatchArgvPathMark) {
		return false
	}
	if valueSlot {
		return true
	}
	if strings.HasPrefix(arg, "@") {
		return true
	}
	if !afterDoubleDash && isFlagShapedToken(arg) {
		return true
	}
	return !strings.ContainsAny(arg, " \t\n\r")
}

// writable reports whether this session may call mutating engram actions.
//
//   - DISPATCH_ROLE == "worker" is the only role that writes.
//   - An interactive main pig session (no DISPATCH_ROLE, no dispatch report
//     env, no subagent env marker, no dispatch argv trace) writes.
//   - Everything else fails closed: every other role (scout, planner,
//     researcher, verifier, reviewer, oracle, ...), any unknown non-empty
//     DISPATCH_ROLE, PI_SUBAGENT=1, a non-empty PI_ROLE, an unreadable or
//     malformed PIG_HARNESS_ARGV_FILE bridge (ArgvLoadErr), and an empty
//     environment that still carries a dispatch argv trace in os.Args or the
//     bridged harness argv (including --agent/--agent=... and
//     /tmp/herdr-role-sessions).
func (s roleSnapshot) writable() bool {
	if s.DispatchRole == "worker" {
		return true
	}
	if s.DispatchRole != "" {
		return false
	}
	if s.ReportPath != "" || s.ReportParent != "" {
		return false
	}
	if s.PISubagent == "1" {
		return false
	}
	if strings.TrimSpace(s.PIRole) != "" {
		return false
	}
	if s.ArgvLoadErr != "" {
		return false
	}
	return len(s.dispatchArgvTraces()) == 0
}

// readOnly is the fail-closed complement of writable.
func (s roleSnapshot) readOnly() bool { return !s.writable() }

// mode is the human-readable access mode shown by /engram-info.
func (s roleSnapshot) mode() string {
	if s.readOnly() {
		return "read-only"
	}
	return "writable"
}

// basis explains, without touching the environment, which snapshot evidence
// decided the mode. /engram-info prints it so the operator can tell why a
// session is read-only.
func (s roleSnapshot) basis() string {
	switch {
	case s.DispatchRole == "worker":
		return "DISPATCH_ROLE=worker"
	case s.DispatchRole != "":
		return "DISPATCH_ROLE=" + s.DispatchRole + " (only \"worker\" may write)"
	case s.ReportPath != "" || s.ReportParent != "":
		return "dispatch report env present with empty DISPATCH_ROLE (DISPATCH_REPORT_PATH/DISPATCH_REPORT_PARENT)"
	case s.PISubagent == "1":
		return "PI_SUBAGENT=1 with empty DISPATCH_ROLE (subagent launch marker)"
	case strings.TrimSpace(s.PIRole) != "":
		return "PI_ROLE=" + s.PIRole + " with empty DISPATCH_ROLE (subagent launch marker)"
	case s.ArgvLoadErr != "":
		return "PIG_HARNESS_ARGV_FILE load failed (fail-closed): " + s.ArgvLoadErr
	case len(s.dispatchArgvTraces()) > 0:
		return "dispatch argv trace: " + strings.Join(s.dispatchArgvTraces(), ", ")
	default:
		return "interactive main session (no DISPATCH_ROLE, no dispatch report env, no subagent env marker, no dispatch argv trace)"
	}
}

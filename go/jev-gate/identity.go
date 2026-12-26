package jevgate

// ===== SUBAGENT-IDENTITY (fail-closed) =====
//
// Shared S1–S4 identity core for the PiG extension and the jev-mcp MCP server.
// The extension-facing rules are the Go-family port of the TS
// SUBAGENT-IDENTITY block that exclude-tools-guard.ts and jev-gate.ts share;
// the MCP-facing rules mirror jev-mcp.mjs (token-boundary argv, interpreter
// penetration, one-layer host cap) and add Magpie Hub host-instance verification.
//
// A session is the main agent only when every positive proof holds; any proof
// that is missing, unverifiable, failed or timed out resolves as subagent.
// The classic herdr branch (herdr.sock / HERDR_PANE_ID) was removed with the
// herdr retirement: for the extension and the MCP direct mode herdr-core (hc)
// is the only positive-proof path, aligned with the original go/exclude-tools-guard
// (now go/tool-guard) v0.2.0+
// (the MCP Magpie Hub mode below proves a different claim — the host service
// instance, never the calling client — from the kernel):
//   S1: HC_TERMINAL_ID is non-empty AND matches ^t[0-9a-z]+$.
//   S2: the hc server answers terminal.get with a record whose address
//       echoes the terminal id, whose parent is null — the top-level
//       terminal, since a subagent spawned via `hc run --bg` always
//       carries its parent's address — whose state is "live" when present,
//       and whose pid > 0 becomes the shell_pid. The socket path is a
//       hard-coded constant, never read from HC_TERMINAL_SOCKET.
//   S3: the shell_pid is a strict ancestor of this process, and every
//       ancestor's /proc cmdline is readable — an empty argv is fail-closed,
//       it can never sneak past the S4 scans.
//   S4: no negative launch marker (env or argv) and no second agent/tool
//       runtime sits on the ancestry between this process and the terminal
//       shell, except — extension mode only — the one resolved host.
//
// Negative launch markers can only push the verdict toward subagent (there is
// no "fake it into main" direction): DISPATCH_ROLE non-empty, PI_SUBAGENT=1,
// a non-empty PI_ROLE, and the argv markers --agent, "--name role-",
// "/tmp/herdr-role-sessions", "/tmp/dispatch-" — scanned on this process's
// environment + bridged argv AND on every ancestor's /proc environ + cmdline.
// The -i/-p/--prompt/--print argument tokens are stripped before the argv
// scan (PiG consumption rule: no @file, no flag token except "---"-led text)
// so a main-agent prompt that merely mentions a dispatch path is not a marker.
//
// Three call modes share this core:
//   - extension mode (IsSubagentSession): the host is the first pi/pig
//     ancestor below the pane shell (subprocess form) or self (fused form);
//     nothing else agent-runtime-like may sit between hop 0 and the shell.
//     Only the hc S1–S4 path can prove this mode.
//   - MCP direct mode (ResolveMCPAgentIdentity with HC_TERMINAL_ID set): at
//     most one host layer (agy/antigravity or pi/pig) may appear in
//     hop 1..shellIndex-1 and every other hop must be that host — a second
//     host layer or any unknown intermediate (dispatch-agent, claude, an
//     extra shell, ...) is fail-closed, mirroring jev-mcp.mjs. This is the
//     only MCP mode that also publishes the lazy agy schema.
//   - MCP Magpie Hub mode (mcpMode && HC_TERMINAL_ID == "" — the RAW
//     value, so an all-whitespace id such as " " never enters here): the
//     resident magpie.service daemon hosts jev-mcp on the main agent's
//     behalf, so no terminal id exists to query and no hc connection is
//     ever made. This mode does NOT walk S1–S4 and does NOT prove the
//     calling client: it verifies the host service instance from /proc
//     alone — the direct parent's /proc/<pid>/exe must resolve to
//     magpieDaemonPath, its /proc/<pid>/cgroup must carry the exact
//     unified line "0::/system.slice/magpie.service" (byte-exact, LF
//     split, nothing trimmed), this process's and the daemon's raw argv
//     plus the daemon's environ must all be readable, the daemon's raw
//     argv[1] must be a magpie service subcommand, and the topology must
//     reach PID 1 — for which ONLY /proc/1/stat is read, as the endpoint:
//     PID 1's cmdline/argv/environ are never read. The first two hops must
//     carry no negative launch marker. The environment supplies no
//     positive proof here — it only selects the branch and feeds the
//     negative markers, which can only push the verdict toward subagent —
//     so no exported variable can forge it; this mode also skips the
//     independent lazy-schema write.
//
// Residual surface (known, not covered here): anything that can put another
// process into a top-level terminal's shell makes the tree look like "shell
// starts an agent directly". Closing that needs herdr-core to inject a
// non-inheritable credential at terminal start.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// HcSocketFile is the herdr-core server socket; hard-coded on purpose.
	// HC_TERMINAL_SOCKET is deliberately never read: it would be one more
	// forgeable variable. Tests may inject a path via IdentityEnv.HcSocketPath.
	HcSocketFile = "/run/user/0/herdr-core/default.sock"
	// identityQueryTimeout bounds one socket query; a timeout resolves as subagent.
	identityQueryTimeout = 1500 * time.Millisecond
	// identityAncestorMaxHops bounds the /proc walk (cycles, malformed stat).
	identityAncestorMaxHops = 32

	// socketEnvName is the isolated-extension transport variable (PiG ships the
	// extension out of process).
	socketEnvName = "PIG_EXT_SOCKET"
	// socketEnvNamePrefix prefixes a packed cell member's socket variable.
	socketEnvNamePrefix = "PIG_EXT_SOCKET_"
	// packedCellEnvName is the packed cell key of a cell process.
	packedCellEnvName = "PIG_EXT_PACKED_CELL"
	// activeMembersEnvName lists the packed cell's members.
	activeMembersEnvName = "PIG_EXT_ACTIVE_MEMBERS"
)

// AncestorProcess is one /proc entry of the ancestry chain.
type AncestorProcess struct {
	PID     int
	PPID    int
	Cmdline string
	// Argv keeps the \0 token boundaries of /proc/<pid>/cmdline so task text
	// cannot smuggle marker words across what a space-joined cmdline would
	// read as one token. resolveIdentity fills it from splitCmdlineTokens when
	// a test only injects Cmdline.
	Argv []string
	// Env is the process's own environment as parsed from /proc/<pid>/environ
	// (nil when unreadable); tests may inject it directly.
	Env map[string]string
}

// HcTerminalInfo is the herdr-core terminal record S2 needs: the terminal's
// own address, its parent address ("" = JSON null = top-level terminal), and
// its shell pid.
type HcTerminalInfo struct {
	Address string
	Parent  string
	PID     int
}

// queryHcTerminalInfo asks the herdr-core server for a terminal's record via
// the JSON-RPC 2.0 terminal.get method. Any failure (connect, timeout,
// non-JSON, mismatched reply id, missing or non-object result, mismatched
// address, a "state" present but not "live", a "parent" key absent/
// non-string/non-null/empty-string, non-positive pid) is (zero, false).
//
// The result is decoded as a raw key map rather than a struct: Parent any
// conflates a missing "parent" key, parent:"" and parent:null into the same
// zero value, and only the JSON literal null marks a top-level terminal.
func queryHcTerminalInfo(socketPath, termID string, timeout time.Duration) (HcTerminalInfo, bool) {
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
	if err := conn.SetDeadline(deadline); err != nil {
		return HcTerminalInfo{}, false
	}

	request, err := json.Marshal(map[string]any{
		"id":      "pi-identity",
		"jsonrpc": "2.0",
		"method":  "terminal.get",
		"params":  map[string]any{"caller": termID, "terminal": termID},
	})
	if err != nil {
		return HcTerminalInfo{}, false
	}
	request = append(request, '\n')
	if _, err := conn.Write(request); err != nil {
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

// hcTerminalIDPattern is the herdr-core terminal address shape ("t12t").
// Only the env-provided terminal id itself is validated; socket parameters
// are never derived from it.
var hcTerminalIDPattern = regexp.MustCompile(`^t[0-9a-z]+$`)

// readProcPpid reads ppid from /proc/<pid>/stat (after the last ')').
func readProcPpid(pid int) (int, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	stat := string(data)
	closeIndex := strings.LastIndex(stat, ")")
	if closeIndex < 0 || closeIndex+1 >= len(stat) {
		return 0, false
	}
	fields := strings.Fields(strings.TrimSpace(stat[closeIndex+1:]))
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil || ppid < 0 {
		return 0, false
	}
	return ppid, true
}

// parseProcArgv splits a raw /proc/<pid>/cmdline into argv, preserving every
// internal empty argument (a real process can pass an empty string, and
// dropping it would silently shift every later argument left — exactly the
// token-boundary loss the marker scan must never suffer).
//
// Kernel convention (verified on this host: /proc/<pid>/cmdline holds each
// argument followed by one NUL, with a final NUL terminator), so the last
// byte is the terminator and not an argument: "a\x00\x00b\x00" is argv
// [a "" b]. Only that one trailing terminator is removed; an empty argument
// that happens to sit at the end is preserved ("a\x00\x00" -> [a ""]).
//
// Returns nil for an unreadable/empty cmdline (a kernel thread's cmdline is
// empty) and for a cmdline that carries no argument at all (nothing but NUL
// bytes): an all-empty argv can never prove anything, so it is reported as
// unreadable rather than as a list of empty arguments. Every argv that has at
// least one non-empty argument keeps its internal (and trailing) empty
// arguments exactly as the kernel wrote them.
func parseProcArgv(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	if raw[len(raw)-1] == 0 {
		// Drop the kernel's final NUL terminator, never any argument.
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
		// No argument at all: an all-empty argv cannot prove anything, so it is
		// reported as unreadable instead of as a list of empty strings.
		return nil
	}
	argv := make([]string, 0, len(parts))
	for _, token := range parts {
		argv = append(argv, string(token))
	}
	return argv
}

// readProcArgv reads /proc/<pid>/cmdline as the \0-separated argv, keeping
// internal empty arguments (nil on error or for a kernel thread's empty
// cmdline).
func readProcArgv(pid int) []string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil
	}
	return parseProcArgv(data)
}

// readProcCmdline reads /proc/<pid>/cmdline (NUL separated) as one line.
func readProcCmdline(pid int) string {
	return strings.Join(readProcArgv(pid), " ")
}

// readProcEnviron parses /proc/<pid>/environ (NUL separated KEY=VALUE); nil on
// error (permission, exited process, kernel thread).
func readProcEnviron(pid int) map[string]string {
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

// readProcExe resolves /proc/<pid>/exe to the binary the kernel is actually
// running for that pid (the symlink target, already fully resolved). Unlike
// argv[0] it cannot be masked by env's -a/--argv0 or by a rewritten cmdline,
// which is why the kernel-level identity checks read it.
func readProcExe(pid int) (string, error) {
	return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
}

// readProcCgroup reads /proc/<pid>/cgroup verbatim (one line per hierarchy;
// the unified line is what the magpie.service check matches on).
func readProcCgroup(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	return string(b), err
}

// readAncestorChain walks from pid outward, stopping at the first unreadable
// hop. readArgv/readEnviron are optional: a nil reader leaves Argv/Env empty so
// resolveIdentity can fall back to splitCmdlineTokens(Cmdline) or skip the
// ancestor env scan for that hop.
func readAncestorChain(pid, maxHops int, readStat func(int) (int, bool), readCmdline func(int) string, readArgv func(int) []string, readEnviron func(int) map[string]string) []AncestorProcess {
	var chain []AncestorProcess
	seen := map[int]bool{}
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

// ---------------------------------------------------------------------------
// Token-aware cmdline classification (port of jev-mcp.mjs: splitCmdlineTokens,
// env/interpreter penetration, executable and runtime predicates).
// ---------------------------------------------------------------------------

var (
	// forbiddenExecutableBases is the set of executable basenames that must
	// never appear between this process and the pane shell. pi/pig are NOT
	// here: they are the host-runtime set (isPiPigTokens), which the MCP mode
	// counts separately and the extension mode resolves as the host anchor.
	// claude 全家族（claude / claude-code / claude-pty，另加 /claude/versions/
	// 路径段见 forbiddenPathPattern）同样不得作为祖先层出现。
	forbiddenExecutableBases = map[string]bool{
		"claude":            true,
		"claude-code":       true,
		"claude-pty":        true,
		"codex":             true,
		"dispatch-agent":    true,
		"dispatch-agent-go": true,
		"grok":              true,
	}
	// Per-family interpreter basenames. `env` is deliberately NOT here: it is
	// unwrapped with GNU env(1) semantics (envCommandTokens / unwrapEnvLoop)
	// before interpreter classification so `env VAR=1 node ...` never treats
	// `VAR=1` as a script path.
	nodeInterpreterBases = map[string]bool{
		"node": true, "nodejs": true, "bun": true, "deno": true,
	}
	pythonInterpreterBases = map[string]bool{
		"python": true, "python3": true,
	}
	shellInterpreterBases = map[string]bool{
		"sh": true, "bash": true,
	}
	// Per-family inline-text flags end the script-path scan because the
	// following token is inline code/command text rather than a script path.
	nodeInlineTextFlags = map[string]bool{
		"-e": true, "--eval": true, "-p": true, "--print": true,
	}
	pythonInlineTextFlags = map[string]bool{
		"-c": true, "--command": true,
	}
	shellInlineTextFlags = map[string]bool{
		"-c": true, "--command": true, "-s": true,
	}
	// Per-family flags that consume one following argument token during the
	// interpreter script-path scan (the flag's value, not the script).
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

var (
	// versionedPythonPattern matches python3.12-style interpreter names.
	versionedPythonPattern = regexp.MustCompile(`^python\d+(?:\.\d+)*$`)
	// shellVariantPattern matches bash/dash/zsh/ksh/ash-style shells.
	shellVariantPattern = regexp.MustCompile(`^(?:ba|da|z|k|a)?sh$`)
	// forbiddenPathPattern matches forbidden runtimes reached by path or
	// module name (mirrors jev-mcp.mjs FORBIDDEN_PATH_PATTERN).
	forbiddenPathPattern = regexp.MustCompile(`pi-coding-agent|bundle/cli\.js|(?:^|/)dispatch-agent$|(?:^|/)claude/versions/`)
	// agyPathPattern matches the antigravity-cli agy entry reached via a
	// node-wrapped script path.
	agyPathPattern = regexp.MustCompile(`/antigravity-cli/bin/agy$`)
)

// splitCmdlineTokens splits a literal cmdline on \0 and unquoted whitespace,
// honouring single/double quotes (a real /proc cmdline is already \0-separated
// and unquoted; this keeps a space-joined test cmdline's token semantics).
func splitCmdlineTokens(cmdline string) []string {
	if cmdline == "" {
		return nil
	}
	var tokens []string
	for _, chunk := range strings.Split(cmdline, "\x00") {
		var current strings.Builder
		started := false
		var quote rune
		for _, ch := range chunk {
			if quote != 0 {
				if ch == quote {
					quote = 0
					continue
				}
				current.WriteRune(ch)
				continue
			}
			if ch == '"' || ch == '\'' {
				quote = ch
				started = true
				continue
			}
			if ch == ' ' || ch == '\t' {
				if started {
					tokens = append(tokens, current.String())
					current.Reset()
					started = false
				}
				continue
			}
			current.WriteRune(ch)
			started = true
		}
		if started {
			tokens = append(tokens, current.String())
		}
	}
	return tokens
}

// argv0Base is the basename of the first cmdline token ("" on empty input).
func argv0Base(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	argv0 := tokens[0]
	if slash := strings.LastIndex(argv0, "/"); slash >= 0 {
		return argv0[slash+1:]
	}
	return argv0
}

func isForbiddenExecutablePath(token string) bool {
	if token == "" {
		return false
	}
	if forbiddenExecutableBases[argv0Base([]string{token})] {
		return true
	}
	return forbiddenPathPattern.MatchString(token)
}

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
	if pythonInterpreterBases[base] || versionedPythonPattern.MatchString(base) {
		return interpreterPython
	}
	if shellInterpreterBases[base] || shellVariantPattern.MatchString(base) {
		return interpreterShell
	}
	return interpreterNone
}

func isInterpreterBase(base string) bool {
	return interpreterFamilyOf(base) != interpreterNone
}

func isEnvAssignment(token string) bool {
	if token == "" {
		return false
	}
	eq := strings.Index(token, "=")
	if eq <= 0 {
		return false
	}
	for index, ch := range token[:eq] {
		if ch == '_' || (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (index > 0 && ch >= '0' && ch <= '9') {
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

// ---------------------------------------------------------------------------
// GNU env(1) option model (coreutils 9.7, verified against `env --help` /
// `env --version` and live probes on this host).
//
// Token phases are strict: [options] [NAME=VALUE]* [command args...] — the
// first non-option token switches to the operand phase for good, so
// `env FOO=1 -a m cmd` runs `-a` as the command, and `env --` still parses
// assignments after the terminator. `-S/--split-string` is the one exception
// with real bite: its string is re-split and the pieces are prepended to the
// remaining argv, then the whole thing is re-parsed through the same option
// phase (a shebang line carries options inside it).
//
// Long options accept unambiguous prefix abbreviations (`--argv` → `--argv0`,
// `--un` → `--unset`); ambiguous or unknown options make env(1) exit(125)
// without running anything, so the scan must return "no executable" rather
// than guessing — an ambiguous option must never consume the next token as
// its argument, and that token must never be read as the wrapped executable
// either (e.g. `env --argv mask-name dispatch-agent` resolves `--argv` → `--argv0`
// and consumes mask-name; it must NOT leave mask-name as the executable).
//
// envArgClass is the GNU argument class of one env option.
type envArgClass int

const (
	envArgNone     envArgClass = iota // takes no argument (`=value` → error 125)
	envArgRequired                    // needs a value: `=v` or the next token
	envArgOptional                    // only `=v` is a value; next token is free
	envArgTerminal                    // prints and exits: --help / --version
)

// envLongOptions is the long-option table of coreutils 9.7 env.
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

// resolveEnvLongOption resolves the name part of a `--name[=value]` token to
// the full long option via GNU unambiguous-prefix matching (`--argv` →
// `--argv0`, `--un` → `--unset`). ok=false means the token is not a valid
// option — unknown or an ambiguous abbreviation (`--d`, `--ig`, `--a`): env
// exits(125) without executing anything in that shape, so the caller treats
// the whole hop as "no executable" and must not touch the following token.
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

// envOnlyOperands reports whether every remaining token is operand-phase
// filler — `-` (which itself begins the operand phase), `--`, or an
// assignment — i.e. env reaches the end without a command. Used only to
// decide whether `-0/--null` saw a command; anything option-shaped that
// remains is conservatively treated as a would-be command (env would error
// on `-0` + command anyway).
func envOnlyOperands(tail []string) bool {
	operandPhase := false
	for _, token := range tail {
		if !operandPhase && (token == "--" || token == "-") {
			operandPhase = true
			continue
		}
		if isEnvAssignment(token) {
			operandPhase = true
			continue
		}
		return false
	}
	return true
}

// envCommandTokens unwraps the option/assignment phases of env's argv tail
// (the tokens after `env` itself) and returns the command argv env would
// exec. ok=false means env cannot produce an executable at all: a missing
// required argument (`env -a`, `env --argv0`, cluster tail `-a`, `-u/-C/-S`
// at the end), an unknown or ambiguous long option, `=`-values on
// no-argument options, a terminal option, or `-0/--null` combined with a
// command — env itself errors out (or prints) in every one of those shapes,
// and pretending the hop resolves to anything would misclassify it. ok=true
// with an empty result is a clean "no command" invocation (`env FOO=1`).
//
// Token phases are strict: [options] [NAME=VALUE]* [command args...] — the
// first non-option token switches to the operand phase for good (verified:
// `env FOO=1 -a m cmd` execs `-a` as the command; `env -- FOO=1 cmd` still
// parses the assignment after `--`). `-S/--split-string` is the exception
// with real bite: its string is re-split by envSplitString (the GNU
// build_argv quote/escape rules, not strings.Fields) and the pieces replace
// its argument slot, then the stream is re-parsed through the option phase
// (a shebang line carries options inside it — verified: `-S '-a mask cmd'`
// honours the argv0 mask).
func envCommandTokens(tail []string, depth int) ([]string, bool) {
	if depth > 8 {
		return nil, false
	}
	optionsDone := false
	for len(tail) > 0 {
		token := tail[0]
		if !optionsDone && (token == "-" || token == "--") {
			// `--` ends the option phase; a lone `-` implies -i and — verified
			// on this host — ALSO begins the operand phase (`env - -a m cmd`
			// execs `-a`, `env - -` errors on the second `-`).
			optionsDone = true
			tail = tail[1:]
			continue
		}
		if optionsDone || isEnvAssignment(token) || !strings.HasPrefix(token, "-") {
			// Operand phase: assignments are consumed; the first other token
			// is the command. An assignment permanently ends option parsing
			// (env does not permute): `env FOO=1 -a m cmd` execs `-a`.
			if isEnvAssignment(token) {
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
				// --help/--version print and exit: nothing is ever exec'd.
				return nil, false
			case envArgNone:
				if hasInline {
					// "option doesn't allow an argument" — env exits(125).
					return nil, false
				}
				if resolved == "null" {
					// --null prints the environment and refuses a command.
					if envOnlyOperands(tail[1:]) {
						return nil, true
					}
					return nil, false
				}
				tail = tail[1:]
				continue
			case envArgOptional:
				// Optional-argument options take their value only via `=`;
				// the next token stays free (it may be the command).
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
					// Missing required argument: env exits(125), no exec.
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
		// Short-option cluster: -a/-u/-C/-S take an argument — the rest of
		// the cluster when present, else the next token. The cluster loop
		// resolves how far the tail advances before it is consumed.
		cluster := token
		consume := 1 // 1 = just this token, 2 = this token + its argument token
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
					// The rest of the cluster is this letter's argument.
					pos = len(cluster)
					continue
				}
				if len(tail) < 2 {
					return nil, false // missing required argument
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
					return nil, false // missing required argument
				}
				// The split pieces re-enter the option phase in place.
				optionsDone = false
				consume = 0
				pos = len(cluster)
			default:
				return nil, false // unknown short option
			}
		}
		tail = tail[consume:]
	}
	return nil, true
}

// envSplitString splits one -S/--split-string value into argument tokens
// with the quote/escape rules of GNU coreutils build_argv (verified against
// `env --debug` on coreutils 9.7). ok=false mirrors an env error(125): a
// malformed -S string can never reach exec, so the env hop resolves to no
// executable instead of tokenising it wrongly.
//
// Verified semantics: single and double quotes group one argument and can
// abut (a'x'"y" = ax"y"...); unclosed quotes error; C-locale whitespace
// separates outside quotes; `#` starts a comment only where a separator
// precedes it (never inside quotes); `\c` truncates the rest of the string;
// outside quotes `\_` separates while inside double quotes it is a space;
// `\\`, `\"`, `\'`, `\#`, `\$` are literal and `\f \n \r \t \v` map to
// their control characters anywhere outside single quotes (single quotes
// additionally honour `\\` and `\'`, every other backslash stays
// literal); any other escape is an env error. `${VAR}` outside single
// quotes is GNU's expansion syntax: the model keeps the literal text as one
// opaque argument — the ancestor's environment is unavailable, and the
// token can never be mistaken for an option argument it masks. A bare `$`
// GNU rejects outright is a parse error here too.
func envSplitString(str string) ([]string, bool) {
	var args []string
	var cur strings.Builder
	// sep is true when no argument is in progress: at the start, after a
	// whitespace run or a `\_` separator, and right after an opening or
	// closing quote at an argument boundary.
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
			// '#' as first char after a separator terminates the string
			// (a comment); anywhere else it is literal.
			if sep {
				return args, true
			}
			cur.WriteByte(ch)
			i++
			continue
		case ch == '\\':
			// Backslash inside single quotes is literal unless it precedes
			// `\` or `'`, which GNU still escapes.
			if sq && i+1 < len(str) && str[i+1] != '\\' && str[i+1] != '\'' {
				cur.WriteByte(ch)
				i++
				continue
			}
			if i+1 >= len(str) {
				return nil, false // invalid backslash at end of string
			}
			switch next := str[i+1]; next {
			case '"', '#', '$', '\'', '\\':
				sep = false
				cur.WriteByte(next)
				i += 2
				continue
			case '_':
				if !dq {
					// `\_` outside double quotes is an argument separator.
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
					return nil, false // '\c' must not appear in double quotes
				}
				// '\c' truncates the rest of the -S string.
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
				return nil, false // invalid escape sequence
			}
		case ch == '$':
			// ${VAR} is not expanded inside single quotes; outside them GNU
			// expands it into the current argument (an unset variable adds
			// nothing). The ancestor's environment is out of reach, so the
			// model keeps the `${...}` text as one opaque argument — the
			// same token count GNU produces for a set variable, and it can
			// never be mistaken for a masked option argument. A `$` GNU
			// rejects (not `${NAME}`) is a parse error here too.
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
			return nil, false // unsupported $ form: env errors out
		default:
			sep = false
			cur.WriteByte(ch)
			i++
		}
	}
	if dq || sq {
		return nil, false // no terminating quote in -S string
	}
	if !sep {
		args = append(args, cur.String())
	}
	return args, true
}

// unwrapEnvLoop peels off leading `env` wrappers (honouring GNU options, -S,
// and KEY=VAL assignments via envCommandTokens) and any leading KEY=VAL
// assignments. ok=false means an env invocation cannot exec or exceeded depth.
func unwrapEnvLoop(tokens []string, depth int) ([]string, int, bool) {
	for len(tokens) > 0 {
		if argv0Base(tokens) == "env" {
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
		if isEnvAssignment(tokens[0]) {
			tokens = tokens[1:]
			continue
		}
		return tokens, depth, true
	}
	return nil, depth, false
}

// unwrapInterpreterTail advances past an interpreter's flags to the script (or
// Python -m module) it executes. Family-specific flag tables ensure node,
// python, and shell argument-consuming and inline-text flags are handled
// accurately. When isModule is true, tail holds the single module name and must
// not be unwrapped further as an executable.
func unwrapInterpreterTail(tokens []string, family interpreterFamily) (tail []string, isModule bool, ok bool) {
	base := argv0Base(tokens)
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

// matchExecutableTokens resolves argv through env wrappers, leading KEY=VAL
// assignments, and nested interpreters (bounded by maxTokenUnwrapDepth),
// returning true if any unwrapped executable or script/module satisfies match.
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
		family := interpreterFamilyOf(argv0Base(tokens))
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

// checkExecutableTokens reports whether the argv resolves — through env
// wrappers and interpreters — to a forbidden agent/tool runtime.
func checkExecutableTokens(tokens []string, depth int) bool {
	return matchExecutableTokens(tokens, isForbiddenExecutablePath, depth)
}

// executableTokenOf unwraps env wrappers (KEY=VAL, flags, -S/--split-string,
// -- terminator) and returns the token of the executable actually run. The
// env hop shares envCommandTokens with checkExecutableTokens so the argv0
// mask, abbreviations and no-exec shapes can never drift apart: an env
// invocation that cannot exec resolves to "".
func executableTokenOf(tokens []string, depth int) string {
	unwrapped, _, ok := unwrapEnvLoop(tokens, depth)
	if !ok || len(unwrapped) == 0 {
		return ""
	}
	return unwrapped[0]
}

// isForbiddenTokens reports whether tokens run a forbidden agent/tool runtime
// (claude, codex, dispatch-agent, grok, pi-coding-agent, bundle/cli.js).
func isForbiddenTokens(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	return checkExecutableTokens(tokens, 0)
}

func isAgyExecutableToken(token string) bool {
	if token == "" {
		return false
	}
	base := token
	if slash := strings.LastIndex(token, "/"); slash >= 0 {
		base = token[slash+1:]
	}
	if base == "agy" || base == "antigravity" {
		return true
	}
	return agyPathPattern.MatchString(token)
}

// isAgyTokens reports whether tokens run agy/antigravity (directly, env-wrapped,
// or through one or more interpreter layers).
func isAgyTokens(tokens []string) bool {
	return matchExecutableTokens(tokens, isAgyExecutableToken, 0)
}

// tokensOf prefers a hop's \0-separated Argv and falls back to the
// quote-aware tokenisation of its joined cmdline.
func tokensOf(entry AncestorProcess) []string {
	if len(entry.Argv) > 0 {
		return entry.Argv
	}
	return splitCmdlineTokens(entry.Cmdline)
}

var agentRuntimePattern = regexp.MustCompile(`pi-coding-agent|bundle/cli\.js`)

// ---------------------------------------------------------------------------
// Negative launch markers (env + argv, prompt arguments stripped).
// ---------------------------------------------------------------------------

// StripPromptArgTokens removes the prompt-carrying flags and the one
// argument token each may consume, so a main agent's prompt text that merely
// mentions "--agent" or "/tmp/dispatch-..." is not mistaken for a launch
// marker. Exported for the MCP layer and tests.
//
// Consumption rule (PiG, verified against ref/PiG/coding/cli/args.go:258-270,
// the "--print" || "-p" case): the next token counts as prompt text only when
// it does NOT start with "@" (an @file inclusion stays visible to the
// marker scan) and is NOT flag-shaped — where a token starting with "---"
// counts as prompt text, not a flag (PiG lets "---"-led positionals be
// messages). A plain "-"-prefixed token is an option and stays visible, so
// `pi -p --name role-x` still trips the marker scan (F-2).
//
// PiG's parser defines no -i/--prompt option (verified: no such case in
// args.go); both remain in the strip set for the agy-side flag family whose
// consumption semantics are unverified — the same conservative rule is
// applied so neither can ever swallow a structural marker token. The
// "=value" inline forms always carry their own argument.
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
// --agent <val> / --agent=*, "--name role-*" (separate or = form), or a token
// containing /tmp/herdr-role-sessions or /tmp/dispatch-. Prompt argument
// tokens are stripped first. Exported for the MCP layer and tests.
func HasSubagentCliFlags(tokens []string) bool {
	tokens = StripPromptArgTokens(tokens)
	for index, token := range tokens {
		if token == "--agent" {
			if index+1 < len(tokens) {
				return true
			}
			continue
		}
		if strings.HasPrefix(token, "--agent=") {
			return true
		}
		if token == "--name" {
			if index+1 < len(tokens) && strings.HasPrefix(tokens[index+1], "role-") {
				return true
			}
			continue
		}
		if strings.HasPrefix(token, "--name=role-") {
			return true
		}
		if strings.Contains(token, "/tmp/herdr-role-sessions") {
			return true
		}
		if strings.Contains(token, "/tmp/dispatch-") {
			return true
		}
	}
	return false
}

// negativeEnvMarker returns the first negative environment marker in env
// (nil-safe): DISPATCH_ROLE non-empty, PI_SUBAGENT=1, or PI_ROLE non-empty.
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

// subagentLaunchMarker returns the first negative marker that matched on this
// process (environment + bridged argv). The argv half uses the token-boundary
// scan so prompt text is not mistaken for a launch flag.
func subagentLaunchMarker(getenv func(string) string, args []string) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if marker, hit := negativeEnvMarker(map[string]string{
		"DISPATCH_ROLE": getenv("DISPATCH_ROLE"),
		"PI_SUBAGENT":   getenv("PI_SUBAGENT"),
		"PI_ROLE":       getenv("PI_ROLE"),
	}); hit {
		return marker, true
	}
	if marker, hit := argvMarkerDescription(args); hit {
		return marker, true
	}
	return "", false
}

// argvMarkerDescription mirrors HasSubagentCliFlags and reports a stable
// reason fragment per marker kind (kept identical to the previous join-based
// wording so diagnostics stay greppable).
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

// ArgvCache keeps the argv read from PIG_HARNESS_ARGV_FILE across turns of one
// process. The variable is deliberately NOT unset after the first read: inside
// one packed cell several extensions share the environment, and a sibling that
// resolves its identity later (e.g. at EventSessionStart) must still be able
// to read the file. The cache stays as defence in depth for a caller that
// arrives after the file variable was removed by the harness or a restart.
type ArgvCache struct {
	// mu guards the cached argv itself.
	mu sync.Mutex
	// loadMu serialises one whole bridge load (cache probe, environment read,
	// file read, cache fill): concurrent callers all observe either the
	// still-set variable or the filled cache, never a torn middle state.
	loadMu   sync.Mutex
	cached   bool
	fileArgs []string
}

// Reset clears the cache.
func (c *ArgvCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cached = false
	c.fileArgs = nil
}

// Get returns a copy of the cached argv.
func (c *ArgvCache) Get() ([]string, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cached {
		return nil, false
	}
	return append([]string(nil), c.fileArgs...), true
}

// Set stores the file argv.
func (c *ArgvCache) Set(args []string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cached = true
	c.fileArgs = append([]string(nil), args...)
}

// defaultArgvCache is the process-wide cache of the harness argv file.
var defaultArgvCache = &ArgvCache{}

// loadEffectiveArgs merges os.Args-style base arguments with the harness argv
// file. PiG starts a Go extension subprocess with no arguments and points
// PIG_HARNESS_ARGV_FILE at the harness CLI arguments.
//
// The variable is deliberately left in the environment after the read: packed
// cell members share the process environment, and a sibling extension must be
// able to read the same file whenever it resolves its identity. It is only an
// additional NEGATIVE marker source — it never elevates a session to main.
//
// Fail-closed: a set but unreadable/unparseable file is an error, so the caller
// resolves as subagent instead of silently losing the argv markers.
func loadEffectiveArgs(getenv func(string) string, baseArgs []string, cache *ArgvCache) ([]string, error) {
	if cache == nil {
		cache = defaultArgvCache
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	cache.loadMu.Lock()
	defer cache.loadMu.Unlock()
	if cached, ok := cache.Get(); ok {
		return mergeArgs(baseArgs, cached), nil
	}
	argvFile := strings.TrimSpace(getenv("PIG_HARNESS_ARGV_FILE"))
	if argvFile == "" {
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

// mergeArgs unions both argument lists, keeping first-seen order and dropping
// duplicates.
func mergeArgs(baseArgs, fileArgs []string) []string {
	seen := make(map[string]bool, len(baseArgs)+len(fileArgs))
	merged := make([]string, 0, len(baseArgs)+len(fileArgs))
	for _, list := range [][]string{baseArgs, fileArgs} {
		for _, arg := range list {
			if seen[arg] {
				continue
			}
			seen[arg] = true
			merged = append(merged, arg)
		}
	}
	return merged
}

// IdentityEnv is every input of one identity resolution. Tests fill it in;
// defaultIdentityEnv is the production value.
type IdentityEnv struct {
	Getenv      func(string) string
	Args        []string
	PID         int
	Timeout     time.Duration
	ReadStat    func(int) (int, bool)
	ReadCmdline func(int) string
	// ReadArgv reads /proc/<pid>/cmdline as tokens (nil keeps a hop's Argv as
	// injected, or derives it from Cmdline via splitCmdlineTokens).
	ReadArgv func(int) []string
	// ReadEnviron reads /proc/<pid>/environ (nil keeps a hop's injected Env).
	ReadEnviron func(int) map[string]string
	// ReadExe resolves /proc/<pid>/exe to the binary the kernel runs for that
	// pid. Only the Magpie Hub branch reads it: argv[0] can be masked, the
	// kernel's own exe link cannot.
	ReadExe func(pid int) (string, error)
	// ReadCgroup reads /proc/<pid>/cgroup. Only the Magpie Hub branch reads
	// it: the cgroup names the systemd unit the pid really belongs to.
	ReadCgroup func(pid int) (string, error)
	// ReadUID optionally reads /proc/<pid>/status Uid: (real == effective >= 0).
	// Kept outside hubReadersComplete so existing 5-reader unit tests stay compatible.
	ReadUID func(pid int) (int, bool)
	// LookupUIDHome optionally resolves a numeric UID's home directory via the
	// system account database (never $HOME).
	LookupUIDHome func(uid int) (string, bool)
	// VerifyAdminOwnedSystemMagpieExe optionally verifies that /usr/local/bin/magpie
	// and every ancestor directory (/, /usr, /usr/local, /usr/local/bin) are
	// non-symlink, root-owned (Uid == 0), and non-group/world-writable (Perm&0o022 == 0).
	// Required whenever parentUID > 0; nil fails closed for non-root daemons.
	VerifyAdminOwnedSystemMagpieExe func(exe string) bool
	// VerifyAdminOwnedReadOnlyDir optionally verifies that a custom system directory
	// (such as an admin-locked XDG_CONFIG_HOME or XDG_CONFIG_DIRS component) and
	// every ancestor from / down to it exist and are non-symlink, root-owned (Uid == 0),
	// and non-group/world-writable.
	VerifyAdminOwnedReadOnlyDir func(dir string) bool
	// VerifyAdminOwnedXDGDataDir optionally verifies non-standard XDG_DATA_DIRS
	// entries (allowing the 60-flatpak user export dir only when its systemd
	// subdirectory does not exist, and package-registered system paths such as
	// /var/lib/snapd/desktop whose deepest existing ancestor at depth >= 2 is
	// root-owned and non-writable). Nil in pure in-memory test fixtures restricts
	// XDG_DATA_DIRS to /usr/local/share and /usr/share.
	VerifyAdminOwnedXDGDataDir func(cleanDir, cleanedHome string) bool
	// VerifyAdminProvisionedUserMagpieUnit optionally verifies that a user-level
	// systemd --user magpie.service is backed by a root-owned non-writable static
	// unit (/etc/systemd/user, /usr/lib/systemd/user, or /lib/systemd/user) with
	// zero transient (/run/user/<uid>/systemd/transient) or user-writable unit/drop-in/alias
	// overrides and a clean ~/.config/environment.d (no sensitive path/binary redirect keys).
	// When nil (e.g. partial test fixtures), user-level magpie.service fails closed.
	VerifyAdminProvisionedUserMagpieUnit func(uid int, uidHome string) bool
	// Environ enumerates the environment for the PIG_EXT_SOCKET_<NAME> keys,
	// whose names are not known in advance.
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

// defaultIdentityEnv is the production identity environment.
func defaultIdentityEnv() IdentityEnv {
	return IdentityEnv{
		Getenv:                               os.Getenv,
		Args:                                 os.Args,
		PID:                                  os.Getpid(),
		Timeout:                              identityQueryTimeout,
		ReadStat:                             readProcPpid,
		ReadCmdline:                          readProcCmdline,
		ReadArgv:                             readProcArgv,
		ReadEnviron:                          readProcEnviron,
		ReadExe:                              readProcExe,
		ReadCgroup:                           readProcCgroup,
		ReadUID:                              readProcUID,
		LookupUIDHome:                        lookupUIDHome,
		VerifyAdminOwnedSystemMagpieExe:      verifyAdminOwnedSystemMagpieExe,
		VerifyAdminOwnedReadOnlyDir:          verifyAdminOwnedReadOnlyDir,
		VerifyAdminOwnedXDGDataDir:           verifyAdminOwnedXDGDataDir,
		VerifyAdminProvisionedUserMagpieUnit: verifyAdminProvisionedUserMagpieUnit,
		Environ:                              os.Environ,
		HcSocketPath:                         HcSocketFile,
		QueryHcSocket:                        queryHcTerminalInfo,
		ArgvCache:                            defaultArgvCache,
	}
}

// detectSubprocessForm reports whether the extension runs out of process and
// which environment entry proves it: PIG_EXT_SOCKET (isolated process),
// PIG_EXT_PACKED_CELL / PIG_EXT_ACTIVE_MEMBERS (packed cell), or any non-empty
// PIG_EXT_SOCKET_<NAME> (packed cell member — the ordinary Go shape).
func detectSubprocessForm(getenv func(string) string, environ func() []string) (bool, string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, name := range []string{socketEnvName, packedCellEnvName, activeMembersEnvName} {
		if strings.TrimSpace(getenv(name)) != "" {
			return true, name
		}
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

// identityWarnOnce deduplicates the single stderr warning emitted when identity
// cannot be verified. The 1500ms budget is never extended and no retry layer is
// added: one line per process is the whole observability contract.
var identityWarnOnce sync.Once

// reportIdentityWarn emits at most one warning line per process.
func reportIdentityWarn(reason string) {
	identityWarnOnce.Do(func() {
		fmt.Fprintf(os.Stderr, "[subagent-identity] warning: identity not verified, fail-closed to subagent: %s\n", reason)
	})
	if os.Getenv("PI_IDENTITY_DEBUG") == "1" {
		fmt.Fprintf(os.Stderr, "[subagent-identity] debug: identity not verified (%s)\n", reason)
	}
}

// failClosed reports the reason once and returns the fail-closed verdict.
func failClosed(reason string) (bool, string) {
	reportIdentityWarn(reason)
	return true, reason
}

// describeAncestorChain renders the chain for diagnostics (oldest last).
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

// fillIdentityDefaults installs the production readers for every field the
// caller left unset. ReadArgv/ReadEnviron default to the real /proc readers
// only when the caller did not inject its own ReadStat/ReadCmdline: a test
// chain built from synthetic pids must never reach out to the host's real
// /proc/<synthetic_pid>/cmdline or environ — a nil reader leaves the hop's
// injected Argv/Env (or the Cmdline fallback) authoritative instead.
func fillIdentityDefaults(env *IdentityEnv) {
	customProcReaders := env.ReadStat != nil || env.ReadCmdline != nil
	if env.Getenv == nil {
		env.Getenv = os.Getenv
	}
	if env.ReadStat == nil {
		env.ReadStat = readProcPpid
	}
	if env.ReadCmdline == nil {
		env.ReadCmdline = readProcCmdline
	}
	if env.ReadArgv == nil && !customProcReaders {
		env.ReadArgv = readProcArgv
	}
	if env.ReadEnviron == nil && !customProcReaders {
		env.ReadEnviron = readProcEnviron
	}
	if env.ReadExe == nil {
		env.ReadExe = readProcExe
	}
	if env.ReadCgroup == nil {
		env.ReadCgroup = readProcCgroup
	}
	if env.ReadUID == nil && !customProcReaders {
		env.ReadUID = readProcUID
	}
	if env.LookupUIDHome == nil && !customProcReaders {
		env.LookupUIDHome = lookupUIDHome
	}
	if env.VerifyAdminOwnedSystemMagpieExe == nil && !customProcReaders {
		env.VerifyAdminOwnedSystemMagpieExe = verifyAdminOwnedSystemMagpieExe
	}
	if env.VerifyAdminOwnedReadOnlyDir == nil && !customProcReaders {
		env.VerifyAdminOwnedReadOnlyDir = verifyAdminOwnedReadOnlyDir
	}
	if env.VerifyAdminOwnedXDGDataDir == nil && !customProcReaders {
		env.VerifyAdminOwnedXDGDataDir = verifyAdminOwnedXDGDataDir
	}
	if env.VerifyAdminProvisionedUserMagpieUnit == nil && !customProcReaders {
		env.VerifyAdminProvisionedUserMagpieUnit = verifyAdminProvisionedUserMagpieUnit
	}
	if env.Environ == nil {
		env.Environ = os.Environ
	}
	if env.HcSocketPath == "" {
		env.HcSocketPath = HcSocketFile
	}
	if env.QueryHcSocket == nil {
		env.QueryHcSocket = queryHcTerminalInfo
	}
	if env.Timeout <= 0 {
		env.Timeout = identityQueryTimeout
	}
}

// resolveIdentity is the shared S1–S4 walk. The negative markers (environment and
// argv) are collected once for every mode; the positive proof then splits: only
// the extension mode and MCP-direct mode walk hc S1–S4, while the MCP Magpie Hub
// branch (MCP mode with a raw-empty HC_TERMINAL_ID) is allowed earlier, on its own
// kernel-level host-service proof, and never reaches the hc walk at all. The
// ancestor scan afterwards branches on extension vs MCP host topology.
func resolveIdentity(env IdentityEnv, mcpMode bool) (bool, string) {
	// Record whether the caller assembled every reader the MCP Magpie Hub branch
	// needs, BEFORE fillIdentityDefaults installs any default. That branch proves
	// the host service instance from the kernel, so a nil reader must fail closed
	// rather than be backfilled: fillIdentityDefaults would install the real /proc
	// reader, which would read the HOST's true ancestry — exactly the fact the
	// branch is supposed to prove, not something a default may conjure. The
	// production entry defaultIdentityEnv() assembles all five readers, so the
	// production path always has hubReadersComplete == true; only a test or an
	// injected entry that deliberately omits one gets false, and that falls to the
	// ordinary S1 fail-closed verdict below without calling any reader at all.
	hubReadersComplete := env.ReadStat != nil &&
		env.ReadArgv != nil &&
		env.ReadEnviron != nil &&
		env.ReadExe != nil &&
		env.ReadCgroup != nil
	uidReaderInjected := env.ReadUID != nil
	fillIdentityDefaults(&env)

	effectiveArgs, err := loadEffectiveArgs(env.Getenv, env.Args, env.ArgvCache)
	if err != nil {
		return true, fmt.Sprintf("argv bridge failed: %v", err)
	}
	if marker, hit := subagentLaunchMarker(env.Getenv, effectiveArgs); hit {
		return true, "launch marker: " + marker
	}

	// S1/S2 (hc shape): HC_TERMINAL_ID must match ^t[0-9a-z]+$ and
	// terminal.get must return a live top-level record — a "state" present
	// but not "live" fails; parent must be the JSON literal null, since a
	// `hc run --bg` subagent terminal always carries its parent's address —
	// plus a matching address and a positive pid that becomes the shell_pid
	// S3/S4 run against.
	//
	// The branch split is on the RAW value being the empty string, never on the
	// trimmed one: an id that is present but all whitespace (" ") is still a
	// present id, so it stays on the hc path and is rejected by the dedicated S1
	// blank rejection below (which precedes the ^t[0-9a-z]+$ shape check, and
	// which sees the trimmed value, preserving hc's normalization of whitespace
	// around a valid id). Only a genuinely absent id lets the MCP Magpie Hub
	// branch in — that is the only shape the resident daemon produces.
	rawTermID := env.Getenv("HC_TERMINAL_ID")
	termID := strings.TrimSpace(rawTermID)
	if termID == "" {
		if rawTermID != "" {
			return failClosed("S1: HC_TERMINAL_ID is blank, not a terminal address")
		}
		// MCP mode has one non-hc host shape: the resident Magpie Hub daemon
		// (magpie.service) hosts jev-mcp on the main agent's behalf, so no
		// HC_TERMINAL_ID is present in its environment. That branch proves the
		// host SERVICE INSTANCE from /proc (exe + exact unified cgroup line +
		// PID 1 topology endpoint + readable raw argv on both of the first two
		// hops and readable environ on hop 1 (the daemon) only — hop 0 environ
		// falls back to this process's three variables — all free of negative
		// markers); it never queries hc and never claims anything about the
		// calling client. Extension mode never takes it. The environment
		// supplies no positive proof here: HC_TERMINAL_ID only selects the
		// branch, and the negative markers can only push toward subagent, never
		// toward the hub allow, so an exported variable cannot forge it. An
		// incomplete reader set (hubReadersComplete == false, i.e. an injected
		// env that omitted one of the five readers) never enters the branch at
		// all and never touches a reader: it drops straight to the S1 verdict
		// below.
		if mcpMode && hubReadersComplete {
			if reason, ok := resolveMagpieHubParentWithUIDMode(env, uidReaderInjected); ok {
				return false, reason
			}
		}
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
	shellPID := info.PID

	// S3: the terminal shell must be in this ancestry, and every hop's argv
	// must be readable — an empty cmdline fails closed, it must not slip
	// past S4.
	chain := readAncestorChain(env.PID, identityAncestorMaxHops, env.ReadStat, env.ReadCmdline, env.ReadArgv, env.ReadEnviron)
	if len(chain) == 0 {
		return failClosed("S3: /proc ancestry for this process is unreadable")
	}
	for index := range chain {
		if len(chain[index].Argv) == 0 {
			chain[index].Argv = splitCmdlineTokens(chain[index].Cmdline)
		}
	}
	shellIndex := -1
	for index, entry := range chain {
		if entry.PID == shellPID {
			shellIndex = index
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

	// The negative-marker scan covers this process's own environment + bridged
	// argv (done above) and every ancestor hop 0..shellIndex-1: the environ and
	// cmdline of an ancestor can reveal the launch just as well.
	if _, hit := negativeAncestorMarker(env, chain, shellIndex); hit != "" {
		return failClosed(fmt.Sprintf("S4: %s", hit))
	}

	if mcpMode {
		return resolveMCPHostTopology(chain, shellIndex, termID, shellPID)
	}
	return resolveExtensionHostTopology(env, chain, shellIndex, termID, shellPID)
}

// negativeAncestorMarker scans hops 0..limit-1 of a chain for a negative launch
// marker (ancestor /proc environ or argv) and returns the first one's reason
// fragment. Hop 0's own process environment is already checked by the caller
// via env.Getenv; its /proc environ adds nothing new but an injected Env is
// honoured, so the hop-0 map is rebuilt from the environment exactly as the
// original inline scan did. Returns (0, "") when every hop is clean.
func negativeAncestorMarker(env IdentityEnv, chain []AncestorProcess, limit int) (int, string) {
	for hop := 0; hop < limit && hop < len(chain); hop++ {
		entry := chain[hop]
		ancestorEnv := entry.Env
		if ancestorEnv == nil && hop == 0 {
			ancestorEnv = map[string]string{
				"DISPATCH_ROLE": env.Getenv("DISPATCH_ROLE"),
				"PI_SUBAGENT":   env.Getenv("PI_SUBAGENT"),
				"PI_ROLE":       env.Getenv("PI_ROLE"),
			}
		}
		if marker, hit := negativeEnvMarker(ancestorEnv); hit {
			return hop, fmt.Sprintf("ancestor pid=%d at hop=%d has %s", entry.PID, hop, marker)
		}
		if HasSubagentCliFlags(tokensOf(entry)) {
			cmd := entry.Cmdline
			if len(cmd) > 60 {
				cmd = cmd[:60]
			}
			return hop, fmt.Sprintf("subagent CLI flag in ancestor pid=%d %q", entry.PID, cmd)
		}
	}
	return 0, ""
}

// magpieDaemonPath is the legacy root-only Magpie Hub daemon executable;
// magpieSystemDaemonPath is the root-owned system-wide install path required
// whenever parentUID > 0 (user-writable <home>/.local/bin/magpie is never trusted).
const (
	magpieDaemonPath       = "/root/.local/bin/magpie"
	magpieSystemDaemonPath = "/usr/local/bin/magpie"
)

// parseProcStatusUID parses the Uid: line of /proc/<pid>/status and returns the
// UID only when real UID == effective UID and >= 0.
func parseProcStatusUID(raw string) (int, bool) {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "Uid:") {
			continue
		}
		fields := strings.Fields(line[len("Uid:"):])
		if len(fields) < 2 {
			return 0, false
		}
		ruid, err1 := strconv.Atoi(fields[0])
		euid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || ruid < 0 || ruid != euid {
			return 0, false
		}
		return ruid, true
	}
	return 0, false
}

// readProcUID reads /proc/<pid>/status and returns the verified process UID.
func readProcUID(pid int) (int, bool) {
	if pid <= 0 {
		return 0, false
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, false
	}
	return parseProcStatusUID(string(b))
}

// lookupUIDHome resolves uid's home directory from the system account database
// (os/user.LookupId), never from $HOME. Rejects empty, relative, or "/" paths.
func lookupUIDHome(uid int) (string, bool) {
	if uid < 0 {
		return "", false
	}
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil || u == nil {
		return "", false
	}
	home := strings.TrimSpace(u.HomeDir)
	if home == "" || !filepath.IsAbs(home) {
		return "", false
	}
	cleaned := filepath.Clean(home)
	if cleaned == "/" {
		return "", false
	}
	return cleaned, true
}

func isTrustedMagpieExe(exe string, parentUID int, uidOK, uidReaderInjected bool) bool {
	if uidReaderInjected {
		if !uidOK || parentUID < 0 {
			return false
		}
		if parentUID == 0 {
			return exe == magpieSystemDaemonPath || exe == magpieDaemonPath
		}
		return exe == magpieSystemDaemonPath
	}
	return !uidOK && (exe == magpieSystemDaemonPath || exe == magpieDaemonPath)
}

// magpieServiceCgroupPath is the cgroup the resident system magpie.service unit
// puts its processes in. /proc/<pid>/cgroup carries one line per hierarchy; the
// unified line's path is the third colon-separated field.
const magpieServiceCgroupPath = "/system.slice/magpie.service"

// isMagpieServiceCgroup reports whether raw (the content of /proc/<pid>/cgroup)
// carries the unified-hierarchy line naming the system magpie.service cgroup.
//
// The match is per line and byte-exact: the line must be exactly
// "0::/system.slice/magpie.service". Nothing is trimmed.
func isMagpieServiceCgroup(raw string) bool {
	want := "0::" + magpieServiceCgroupPath
	for _, line := range strings.Split(raw, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

// isMagpieUserServiceCgroup reports whether raw carries one of the three
// standard systemd --user cgroup v2 unified lines for magpie.service owned by
// the exact verified parent UID (byte-exact per LF, nothing trimmed).
func isMagpieUserServiceCgroup(raw string, uid int) bool {
	if uid < 0 {
		return false
	}
	u := strconv.Itoa(uid)
	prefix := "0::/user.slice/user-" + u + ".slice/user@" + u + ".service/"
	wantApp := prefix + "app.slice/magpie.service"
	wantSession := prefix + "session.slice/magpie.service"
	wantDirect := prefix + "magpie.service"
	for _, line := range strings.Split(raw, "\n") {
		if line == wantApp || line == wantSession || line == wantDirect {
			return true
		}
	}
	return false
}

// isSystemdUserInitCgroup reports whether raw carries the exact unified cgroup
// v2 line of the user@<uid>.service systemd --user manager init.scope.
func isSystemdUserInitCgroup(raw string, uid int) bool {
	if uid < 0 {
		return false
	}
	u := strconv.Itoa(uid)
	want := "0::/user.slice/user-" + u + ".slice/user@" + u + ".service/init.scope"
	for _, line := range strings.Split(raw, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

func isSystemdManagerExe(exe string) bool {
	return exe == "/usr/lib/systemd/systemd" || exe == "/lib/systemd/systemd"
}

func isAdminOwnedReadOnlyInfo(info os.FileInfo, adminUID uint32) bool {
	if info == nil || info.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st != nil && st.Uid == adminUID
}

func joinUnderRoot(rootDir, absPath string) string {
	if rootDir == "" || rootDir == "/" {
		return absPath
	}
	return filepath.Join(rootDir, strings.TrimPrefix(absPath, "/"))
}

func ancestorChainOfAbs(clean string) []string {
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	chain := make([]string, 0, len(parts)+1)
	chain = append(chain, "/")
	cur := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		cur += "/" + p
		chain = append(chain, cur)
	}
	return chain
}

func verifyAdminSystemdSubtreeIfPresent(rootDir, cleanDir string, adminUID uint32) bool {
	sysSub := joinUnderRoot(rootDir, filepath.Join(cleanDir, "systemd"))
	sInfo, err := os.Lstat(sysSub)
	if err != nil {
		return os.IsNotExist(err)
	}
	if sInfo.Mode()&os.ModeSymlink != 0 || !sInfo.IsDir() || !isAdminOwnedReadOnlyInfo(sInfo, adminUID) {
		return false
	}
	userSub := filepath.Join(sysSub, "user")
	uInfo, err := os.Lstat(userSub)
	if err != nil {
		return os.IsNotExist(err)
	}
	if uInfo.Mode()&os.ModeSymlink != 0 || !uInfo.IsDir() || !isAdminOwnedReadOnlyInfo(uInfo, adminUID) {
		return false
	}
	if mInfo, err := os.Lstat(filepath.Join(userSub, "magpie.service")); err == nil {
		if !mInfo.Mode().IsRegular() || !isAdminOwnedReadOnlyInfo(mInfo, adminUID) {
			return false
		}
	} else if !os.IsNotExist(err) {
		return false
	}
	return verifyAdminStaticUnitDirEntries(filepath.Join(userSub, "magpie.service.d"), adminUID) &&
		verifyAdminStaticUnitDirEntries(filepath.Join(userSub, "service.d"), adminUID)
}

func verifyAdminOwnedReadOnlyDirWith(rootDir string, adminUID uint32, dir string) bool {
	if dir == "" || !filepath.IsAbs(dir) {
		return false
	}
	clean := filepath.Clean(dir)
	if clean == "/" {
		return false
	}
	for _, anc := range ancestorChainOfAbs(clean) {
		info, err := os.Lstat(joinUnderRoot(rootDir, anc))
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !isAdminOwnedReadOnlyInfo(info, adminUID) {
			return false
		}
	}
	return verifyAdminSystemdSubtreeIfPresent(rootDir, clean, adminUID)
}

func verifyAdminOwnedReadOnlyDir(dir string) bool {
	return verifyAdminOwnedReadOnlyDirWith("/", 0, dir)
}

func verifyUserFlatpakExportNoSystemd(flatpakShare string) bool {
	if info, err := os.Lstat(flatpakShare); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	} else if !os.IsNotExist(err) {
		return false
	}
	_, err := os.Lstat(filepath.Join(flatpakShare, "systemd"))
	return err != nil && os.IsNotExist(err)
}

func verifyAdminOwnedXDGDataDirWith(rootDir string, adminUID uint32, cleanDir, cleanedHome string) bool {
	if cleanDir == "" || !filepath.IsAbs(cleanDir) || cleanDir == "/" {
		return false
	}
	if isUnderHomeDir(cleanDir, cleanedHome) {
		if cleanDir != filepath.Join(cleanedHome, ".local", "share", "flatpak", "exports", "share") {
			return false
		}
		return verifyUserFlatpakExportNoSystemd(cleanDir)
	}
	verifiedDepth := 0
	for i, anc := range ancestorChainOfAbs(cleanDir) {
		info, err := os.Lstat(joinUnderRoot(rootDir, anc))
		if err != nil {
			if os.IsNotExist(err) {
				return verifiedDepth >= 2
			}
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !isAdminOwnedReadOnlyInfo(info, adminUID) {
			return false
		}
		verifiedDepth = i
	}
	return verifyAdminSystemdSubtreeIfPresent(rootDir, cleanDir, adminUID)
}

func verifyAdminOwnedXDGDataDir(cleanDir, cleanedHome string) bool {
	return verifyAdminOwnedXDGDataDirWith("/", 0, cleanDir, cleanedHome)
}

func verifyAdminOwnedSystemMagpieExeWith(rootDir string, adminUID uint32, exe string) bool {
	if exe != magpieSystemDaemonPath {
		return false
	}
	if !verifyAdminOwnedReadOnlyDirWith(rootDir, adminUID, "/usr/local/bin") {
		return false
	}
	binInfo, err := os.Lstat(joinUnderRoot(rootDir, magpieSystemDaemonPath))
	return err == nil && binInfo.Mode().IsRegular() && isAdminOwnedReadOnlyInfo(binInfo, adminUID)
}

func verifyAdminOwnedSystemMagpieExe(exe string) bool {
	return verifyAdminOwnedSystemMagpieExeWith("/", 0, exe)
}

func verifyAdminStaticUnitDirEntries(dPath string, adminUID uint32) bool {
	info, err := os.Lstat(dPath)
	if err != nil {
		return os.IsNotExist(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !isAdminOwnedReadOnlyInfo(info, adminUID) {
		return false
	}
	entries, err := os.ReadDir(dPath)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		eInfo, err := os.Lstat(filepath.Join(dPath, entry.Name()))
		if err != nil || !eInfo.Mode().IsRegular() || !isAdminOwnedReadOnlyInfo(eInfo, adminUID) {
			return false
		}
	}
	return true
}

func verifyAdminStaticMagpieUnits(rootDir string, adminUID uint32) bool {
	found := false
	for _, sysDir := range []string{"/etc/systemd/user", "/usr/lib/systemd/user", "/lib/systemd/user"} {
		dir := joinUnderRoot(rootDir, sysDir)
		unitPath := filepath.Join(dir, "magpie.service")
		info, err := os.Lstat(unitPath)
		if err == nil {
			if !info.Mode().IsRegular() || !isAdminOwnedReadOnlyInfo(info, adminUID) {
				return false
			}
			dirInfo, dirErr := os.Lstat(dir)
			if dirErr != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() || !isAdminOwnedReadOnlyInfo(dirInfo, adminUID) {
				return false
			}
			found = true
		} else if !os.IsNotExist(err) {
			return false
		}
		if !verifyAdminStaticUnitDirEntries(filepath.Join(dir, "magpie.service.d"), adminUID) {
			return false
		}
		if !verifyAdminStaticUnitDirEntries(filepath.Join(dir, "service.d"), adminUID) {
			return false
		}
	}
	return found
}

func symlinkTargetsMagpieUnit(linkPath string) bool {
	target, err := os.Readlink(linkPath)
	if err != nil {
		return true
	}
	if strings.Contains(target, "magpie.service") {
		return true
	}
	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		return !os.IsNotExist(err)
	}
	return strings.Contains(resolved, "magpie.service")
}

func isForbiddenUserSystemdEntry(dir, name string) bool {
	if strings.HasPrefix(name, "magpie.service") || name == "service.d" || strings.HasSuffix(name, ".service.d") {
		return true
	}
	fullPath := filepath.Join(dir, name)
	info, err := os.Lstat(fullPath)
	if err != nil {
		return true
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return symlinkTargetsMagpieUnit(fullPath)
	}
	return false
}

func scanUserWritableSystemdDir(dir string) bool {
	for _, fixed := range []string{"magpie.service", "magpie.service.d"} {
		if _, err := os.Lstat(filepath.Join(dir, fixed)); err == nil || !os.IsNotExist(err) {
			return false
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return os.IsNotExist(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if isForbiddenUserSystemdEntry(dir, entry.Name()) {
			return false
		}
	}
	return true
}

func userWritableSystemdDirs(rootDir string, uid int, cleanedHome string) []string {
	runSystemd := joinUnderRoot(rootDir, fmt.Sprintf("/run/user/%d/systemd", uid))
	return []string{
		filepath.Join(runSystemd, "transient"),
		filepath.Join(runSystemd, "user"),
		filepath.Join(runSystemd, "user.control"),
		filepath.Join(runSystemd, "generator"),
		filepath.Join(runSystemd, "generator.early"),
		filepath.Join(runSystemd, "generator.late"),
		filepath.Join(cleanedHome, ".config", "systemd", "user"),
		filepath.Join(cleanedHome, ".config", "systemd", "user.control"),
		filepath.Join(cleanedHome, ".local", "share", "systemd", "user"),
	}
}

func isValidEnvIdentifier(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

func isForbiddenMagpieRedirectKey(k string) bool {
	return k == "APPIMAGE" ||
		k == "APPDIR" ||
		k == "MAGPIE_BIN_DIR" ||
		k == "MAGPIE_EXECUTABLE" ||
		strings.HasPrefix(k, "MAGPIE_CONFIG") ||
		strings.HasPrefix(k, "MAGPIE_HOME") ||
		strings.HasPrefix(k, "MAGPIE_DATA")
}

func isForbiddenEnvironmentDKey(k string) bool {
	if isForbiddenMagpieRedirectKey(k) {
		return true
	}
	return k == "HOME" ||
		k == "XDG_RUNTIME_DIR" ||
		strings.HasPrefix(k, "SYSTEMD_") ||
		strings.HasPrefix(k, "LD_") ||
		strings.HasPrefix(k, "XDG_CONFIG_") ||
		strings.HasPrefix(k, "XDG_DATA_")
}

func auditEnvironmentDLine(rawLine string) bool {
	if strings.HasSuffix(rawLine, "\\") {
		return false
	}
	trimmed := strings.TrimSpace(rawLine)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
		return true
	}
	if strings.HasPrefix(trimmed, "export") && len(trimmed) > len("export") &&
		(trimmed[len("export")] == ' ' || trimmed[len("export")] == '\t') {
		trimmed = strings.TrimSpace(trimmed[len("export"):])
	}
	keyRaw, _, hasEq := strings.Cut(trimmed, "=")
	if !hasEq {
		return false
	}
	key := strings.TrimSpace(keyRaw)
	if !isValidEnvIdentifier(key) {
		return false
	}
	return !isForbiddenEnvironmentDKey(key)
}

func auditEnvironmentDContent(raw string) bool {
	if strings.ContainsRune(raw, '\x00') {
		return false
	}
	raw = strings.TrimPrefix(raw, "\xef\xbb\xbf")
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		if !auditEnvironmentDLine(line) {
			return false
		}
	}
	return true
}

func scanUserEnvironmentD(envDir string) bool {
	info, err := os.Lstat(envDir)
	if err != nil {
		return os.IsNotExist(err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(envDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		fullPath := filepath.Join(envDir, entry.Name())
		eInfo, err := os.Lstat(fullPath)
		if err != nil || !eInfo.Mode().IsRegular() {
			return false
		}
		data, err := os.ReadFile(fullPath)
		if err != nil || !auditEnvironmentDContent(string(data)) {
			return false
		}
	}
	return true
}

func verifyAdminProvisionedUserMagpieUnitWith(rootDir string, adminUID uint32, uid int, uidHome string) bool {
	if uid < 0 {
		return false
	}
	uidHome = strings.TrimSpace(uidHome)
	if uidHome == "" || !filepath.IsAbs(uidHome) {
		return false
	}
	cleanedHome := filepath.Clean(uidHome)
	if cleanedHome == "/" {
		return false
	}
	if !scanUserEnvironmentD(filepath.Join(cleanedHome, ".config", "environment.d")) {
		return false
	}
	if !verifyUserFlatpakExportNoSystemd(filepath.Join(cleanedHome, ".local", "share", "flatpak", "exports", "share")) {
		return false
	}
	for _, dir := range userWritableSystemdDirs(rootDir, uid, cleanedHome) {
		if !scanUserWritableSystemdDir(dir) {
			return false
		}
	}
	return verifyAdminStaticMagpieUnits(rootDir, adminUID)
}

// verifyAdminProvisionedUserMagpieUnit enforces that user-level systemd --user
// magpie.service is backed by a root-owned (Uid == 0), non-group/world-writable
// static unit under /etc/systemd/user, /usr/lib/systemd/user, or /lib/systemd/user,
// with zero transient/runtime/user systemd unit, alias, or drop-in overrides and
// no sensitive path/binary redirect keys in ~/.config/environment.d.
func verifyAdminProvisionedUserMagpieUnit(uid int, uidHome string) bool {
	return verifyAdminProvisionedUserMagpieUnitWith("/", 0, uid, uidHome)
}

func hasMagpieConfigOverrideArg(args []string) bool {
	for _, arg := range args {
		if arg == "--config" || arg == "--config-file" || arg == "-config-file" ||
			strings.HasPrefix(arg, "--config=") ||
			strings.HasPrefix(arg, "--config-file=") ||
			strings.HasPrefix(arg, "-config-file=") {
			return true
		}
		if strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--") {
			return true
		}
	}
	return false
}

func isUnderHomeDir(cleanPath, cleanedHome string) bool {
	return cleanPath == cleanedHome || strings.HasPrefix(cleanPath, cleanedHome+"/")
}

func isDecimalPID(v string) bool {
	pid, err := strconv.Atoi(v)
	return err == nil && pid > 0
}

func isCleanXDGConfigDirs(v, cleanedHome string, verifyAdminDir func(string) bool) bool {
	if v == "" {
		return true
	}
	for _, part := range strings.Split(v, ":") {
		if part == "" || !filepath.IsAbs(part) {
			return false
		}
		clean := filepath.Clean(part)
		if isUnderHomeDir(clean, cleanedHome) {
			return false
		}
		if clean == "/etc/xdg" || strings.HasPrefix(clean, "/etc/xdg/") {
			continue
		}
		if verifyAdminDir == nil || !verifyAdminDir(clean) {
			return false
		}
	}
	return true
}

func isCleanXDGDataDirs(v, cleanedHome string, verifyXDGDataDir func(cleanDir, cleanedHome string) bool) bool {
	if v == "" {
		return true
	}
	userFlatpakShare := filepath.Join(cleanedHome, ".local", "share", "flatpak", "exports", "share")
	for _, part := range strings.Split(v, ":") {
		if part == "" || !filepath.IsAbs(part) {
			return false
		}
		clean := filepath.Clean(part)
		if clean == "/usr/local/share" || clean == "/usr/share" {
			continue
		}
		if isUnderHomeDir(clean, cleanedHome) && clean != userFlatpakShare {
			return false
		}
		if verifyXDGDataDir == nil || !verifyXDGDataDir(clean, cleanedHome) {
			return false
		}
	}
	return true
}

func isCleanAbsPathOrEmpty(v, wantClean string) bool {
	if v == "" {
		return true
	}
	return filepath.IsAbs(v) && filepath.Clean(v) == wantClean
}

func isCleanXDGConfigHome(v, cleanedHome string, verifyAdminDir func(string) bool) bool {
	if v == "" {
		return true
	}
	if !filepath.IsAbs(v) {
		return false
	}
	clean := filepath.Clean(v)
	if clean == filepath.Join(cleanedHome, ".config") {
		return true
	}
	if isUnderHomeDir(clean, cleanedHome) || verifyAdminDir == nil {
		return false
	}
	return verifyAdminDir(clean)
}

func isForbiddenLiveProcEnvEntry(k, v string) bool {
	if isForbiddenMagpieRedirectKey(k) {
		return true
	}
	if strings.HasPrefix(k, "LD_") && v != "" {
		return true
	}
	if strings.HasPrefix(k, "SYSTEMD_") && v != "" {
		if k == "SYSTEMD_EXEC_PID" {
			return !isDecimalPID(v)
		}
		return true
	}
	return false
}

func isCleanNonRootMagpieEnv(procEnv map[string]string, uid int, cleanedHome string, verifyAdminDir func(string) bool, verifyXDGDataDir func(string, string) bool) bool {
	if procEnv == nil {
		return false
	}
	for k, v := range procEnv {
		if isForbiddenLiveProcEnvEntry(k, v) {
			return false
		}
	}
	if !isCleanAbsPathOrEmpty(procEnv["HOME"], cleanedHome) {
		return false
	}
	if !isCleanXDGConfigHome(procEnv["XDG_CONFIG_HOME"], cleanedHome, verifyAdminDir) {
		return false
	}
	if !isCleanAbsPathOrEmpty(procEnv["XDG_DATA_HOME"], filepath.Join(cleanedHome, ".local", "share")) {
		return false
	}
	if !isCleanAbsPathOrEmpty(procEnv["XDG_RUNTIME_DIR"], fmt.Sprintf("/run/user/%d", uid)) {
		return false
	}
	return isCleanXDGConfigDirs(procEnv["XDG_CONFIG_DIRS"], cleanedHome, verifyAdminDir) &&
		isCleanXDGDataDirs(procEnv["XDG_DATA_DIRS"], cleanedHome, verifyXDGDataDir)
}

func resolveVerifiedUIDHome(env IdentityEnv, uid int) (string, bool) {
	if env.LookupUIDHome == nil {
		return "", false
	}
	uidHome, ok := env.LookupUIDHome(uid)
	if !ok || uidHome == "" || !filepath.IsAbs(uidHome) {
		return "", false
	}
	cleaned := filepath.Clean(uidHome)
	if cleaned == "/" {
		return "", false
	}
	return cleaned, true
}

func verifyNonRootMagpieDaemonCommon(env IdentityEnv, parentUID int, exe string, hop1Argv []string, hop1Env map[string]string) (string, bool) {
	if env.VerifyAdminOwnedSystemMagpieExe == nil || !env.VerifyAdminOwnedSystemMagpieExe(exe) {
		return "", false
	}
	if len(hop1Argv) > 2 && hasMagpieConfigOverrideArg(hop1Argv[2:]) {
		return "", false
	}
	cleanedHome, ok := resolveVerifiedUIDHome(env, parentUID)
	if !ok || !isCleanNonRootMagpieEnv(hop1Env, parentUID, cleanedHome, env.VerifyAdminOwnedReadOnlyDir, env.VerifyAdminOwnedXDGDataDir) {
		return "", false
	}
	return cleanedHome, true
}

func verifySystemdUserManagerHop(env IdentityEnv, grandPID, parentPID, parentUID int, uidHome string) (AncestorProcess, bool) {
	if env.ReadUID == nil || grandPID <= 1 || grandPID == env.PID || grandPID == parentPID {
		return AncestorProcess{}, false
	}
	greatGrandPID, ok := env.ReadStat(grandPID)
	if !ok || greatGrandPID != 1 {
		return AncestorProcess{}, false
	}
	grandUID, ok := env.ReadUID(grandPID)
	if !ok || grandUID != parentUID {
		return AncestorProcess{}, false
	}
	grandCg, err := env.ReadCgroup(grandPID)
	if err != nil || !isSystemdUserInitCgroup(grandCg, parentUID) {
		return AncestorProcess{}, false
	}
	grandExe, err := env.ReadExe(grandPID)
	if err != nil || !isSystemdManagerExe(grandExe) {
		return AncestorProcess{}, false
	}
	grandArgv := env.ReadArgv(grandPID)
	if len(grandArgv) == 0 {
		return AncestorProcess{}, false
	}
	grandEnv := env.ReadEnviron(grandPID)
	if grandEnv == nil || !isCleanNonRootMagpieEnv(grandEnv, parentUID, uidHome, env.VerifyAdminOwnedReadOnlyDir, env.VerifyAdminOwnedXDGDataDir) {
		return AncestorProcess{}, false
	}
	return AncestorProcess{
		PID:     grandPID,
		PPID:    greatGrandPID,
		Argv:    grandArgv,
		Env:     grandEnv,
		Cmdline: strings.Join(grandArgv, " "),
	}, true
}

func verifyUserMagpieServiceBranch(env IdentityEnv, parentPID, grandPID, parentUID int, cleanedHome string, hop1Argv []string, hop1Env map[string]string) ([]AncestorProcess, bool) {
	if len(hop1Argv) > 2 && hasMagpieConfigOverrideArg(hop1Argv[2:]) {
		return nil, false
	}
	if env.VerifyAdminProvisionedUserMagpieUnit == nil {
		return nil, false
	}
	if cleanedHome == "" {
		var ok bool
		cleanedHome, ok = resolveVerifiedUIDHome(env, parentUID)
		if !ok {
			return nil, false
		}
	}
	if !isCleanNonRootMagpieEnv(hop1Env, parentUID, cleanedHome, env.VerifyAdminOwnedReadOnlyDir, env.VerifyAdminOwnedXDGDataDir) {
		return nil, false
	}
	if !env.VerifyAdminProvisionedUserMagpieUnit(parentUID, cleanedHome) {
		return nil, false
	}
	if grandPID == 1 {
		return nil, true
	}
	hop2, ok := verifySystemdUserManagerHop(env, grandPID, parentPID, parentUID, cleanedHome)
	if !ok {
		return nil, false
	}
	return []AncestorProcess{hop2}, true
}

// magpieDaemonSubcommands are the long-running magpie subcommands: only these
// can be the daemon process hosting an MCP server. A one-shot subcommand
// (`install`, `upgrade`, a bare `magpie` ...) is never a trusted host.
var magpieDaemonSubcommands = map[string]bool{
	"web": true, "serve": true, "daemon": true, "tray": true,
}

// resolveMagpieHubParent resolves the one MCP-mode host shape that carries no
// HC_TERMINAL_ID: a resident Magpie Hub daemon (system magpie.service or
// admin-provisioned static user systemd --user magpie.service) that hosts
// jev-mcp for the main agent.
func resolveMagpieHubParent(env IdentityEnv) (string, bool) {
	return resolveMagpieHubParentWithUIDMode(env, env.ReadUID != nil)
}

func resolveMagpieHubParentWithUIDMode(env IdentityEnv, uidReaderInjected bool) (string, bool) {
	if env.ReadStat == nil || env.ReadArgv == nil || env.ReadEnviron == nil || env.ReadExe == nil || env.ReadCgroup == nil {
		return "", false
	}

	// ---- hop 0: this jev-mcp process ----
	parentPID, ok := env.ReadStat(env.PID)
	if !ok || parentPID <= 1 {
		return "", false
	}
	hop0Argv := env.ReadArgv(env.PID)
	if len(hop0Argv) == 0 {
		return "", false
	}
	hop0Env := env.ReadEnviron(env.PID)

	// ---- hop 1: the daemon that must be the direct parent ----
	grandPID, ok := env.ReadStat(parentPID)
	if !ok || grandPID < 1 || grandPID == env.PID || grandPID == parentPID {
		return "", false
	}
	hop1Argv := env.ReadArgv(parentPID)
	if len(hop1Argv) < 2 || !magpieDaemonSubcommands[hop1Argv[1]] {
		return "", false
	}
	hop1Env := env.ReadEnviron(parentPID)
	if hop1Env == nil {
		return "", false
	}
	exe, err := env.ReadExe(parentPID)
	if err != nil || exe == "" || hop1Argv[0] != exe {
		return "", false
	}
	parentUID, uidOK := 0, false
	if uidReaderInjected && env.ReadUID != nil {
		parentUID, uidOK = env.ReadUID(parentPID)
	}
	if !isTrustedMagpieExe(exe, parentUID, uidOK, uidReaderInjected) {
		return "", false
	}
	cleanedHome := ""
	if uidOK && parentUID > 0 {
		cleanedHome, ok = verifyNonRootMagpieDaemonCommon(env, parentUID, exe, hop1Argv, hop1Env)
		if !ok {
			return "", false
		}
	}

	cg, err := env.ReadCgroup(parentPID)
	if err != nil {
		return "", false
	}

	auditedHops := []AncestorProcess{
		{PID: env.PID, PPID: parentPID, Argv: hop0Argv, Env: hop0Env, Cmdline: strings.Join(hop0Argv, " ")},
		{PID: parentPID, PPID: grandPID, Argv: hop1Argv, Env: hop1Env, Cmdline: strings.Join(hop1Argv, " ")},
	}

	switch {
	case isMagpieServiceCgroup(cg):
		if grandPID != 1 {
			return "", false
		}
	case uidOK && parentUID >= 0 && isMagpieUserServiceCgroup(cg, parentUID):
		extraHops, ok := verifyUserMagpieServiceBranch(env, parentPID, grandPID, parentUID, cleanedHome, hop1Argv, hop1Env)
		if !ok {
			return "", false
		}
		auditedHops = append(auditedHops, extraHops...)
	default:
		return "", false
	}

	// ---- PID 1 endpoint: stat ONLY ----
	if _, ok := env.ReadStat(1); !ok {
		return "", false
	}
	if _, hit := negativeAncestorMarker(env, auditedHops, len(auditedHops)); hit != "" {
		return "", false
	}
	return fmt.Sprintf("mcp-hub: hosted by magpie daemon pid=%d", parentPID), true
}

// resolveMCPHostTopology is the MCP-mode S4: between jev-mcp and the pane
// shell, at most one host layer (agy/antigravity or pi/pig) is allowed and
// every other hop must be that host. Forbidden tool runtimes, a second host
// layer, or any unknown intermediate fail closed (jev-mcp.mjs behaviour).
func resolveMCPHostTopology(chain []AncestorProcess, shellIndex int, termID string, shellPID int) (bool, string) {
	hostLayers := 0
	for hop := 1; hop < shellIndex; hop++ {
		entry := chain[hop]
		tokens := tokensOf(entry)
		cmd := entry.Cmdline
		if len(cmd) > 60 {
			cmd = cmd[:60]
		}
		if isAgyTokens(tokens) || isPiPigTokens(tokens) {
			hostLayers++
			if hostLayers > 1 {
				return failClosed(fmt.Sprintf("S4: nested second host runtime ancestor pid=%d %q between this process and terminal shell", entry.PID, cmd))
			}
			continue
		}
		if isForbiddenTokens(tokens) {
			return failClosed(fmt.Sprintf("S4: agent/tool runtime ancestor pid=%d %q between this process and terminal shell", entry.PID, cmd))
		}
		return failClosed(fmt.Sprintf("S4: unexpected intermediate ancestor pid=%d %q between this process and terminal shell", entry.PID, cmd))
	}
	return false, fmt.Sprintf("S1-S4 hold: terminal=%s shell_pid=%d hop=%d host_layers=%d", termID, shellPID, shellIndex, hostLayers)
}

// isPiPigTokens reports whether tokens run pi or pig (directly, env-wrapped, or
// through one or more interpreter layers) — the host-runtime half the MCP mode
// counts apart from agy/antigravity.
func isPiPigTokens(tokens []string) bool {
	return matchExecutableTokens(tokens, isPiPigOrAgentRuntimeToken, 0)
}

// isPiPigOrAgentRuntimeToken reports whether a script-path token names pi/pig
// (by basename) or a forbidden agent runtime path.
func isPiPigOrAgentRuntimeToken(token string) bool {
	tokenBase := token
	if slash := strings.LastIndex(token, "/"); slash >= 0 {
		tokenBase = token[slash+1:]
	}
	if tokenBase == "pi" || tokenBase == "pig" {
		return true
	}
	return agentRuntimePattern.MatchString(token)
}

// resolveExtensionHostTopology is the extension-mode host anchoring + S4: the
// host is the first pi/pig ancestor below the pane shell (subprocess form) or
// self (fused form), and no other agent/tool runtime may sit between hop 0
// and the shell except the host itself.
func resolveExtensionHostTopology(env IdentityEnv, chain []AncestorProcess, shellIndex int, termID string, shellPID int) (bool, string) {
	subprocessForm, subprocessProof := detectSubprocessForm(env.Getenv, env.Environ)
	hostIndex := -1
	if subprocessForm {
		// The host is the first pi/pig (main-agent) runtime below the pane
		// shell; dispatch-agent/claude/codex/grok are never a legitimate host.
		for index := 0; index < shellIndex; index++ {
			if isPiPigTokens(tokensOf(chain[index])) {
				hostIndex = index
				break
			}
		}
		if hostIndex < 0 {
			return failClosed(fmt.Sprintf("S3: no agent-runtime ancestor for subprocess pid=%d below terminal shell pid=%d (form: %s) [%s]",
				chain[0].PID, shellPID, subprocessProof, describeAncestorChain(chain)))
		}
	} else {
		if !isPiPigTokens(tokensOf(chain[0])) {
			return failClosed(fmt.Sprintf("S3: fused form but self pid=%d cmdline %q is not a pi/pig agent runtime [%s]",
				chain[0].PID, chain[0].Cmdline, describeAncestorChain(chain)))
		}
		hostIndex = 0
	}
	if shellIndex < hostIndex {
		return failClosed(fmt.Sprintf("S3: terminal shell_pid=%d at hop=%d is below host pid=%d at hop=%d (shell is a descendant of this process's host)",
			shellPID, shellIndex, chain[hostIndex].PID, hostIndex))
	}
	if shellIndex == hostIndex {
		return failClosed(fmt.Sprintf("S3: terminal shell_pid=%d at hop=%d is the same process as host pid=%d (expected a strict ancestor, got self)",
			shellPID, shellIndex, chain[hostIndex].PID))
	}

	// S4: no agent/tool runtime between hop 0 and the pane shell other than the
	// resolved host (pi/pig/claude/codex/dispatch-agent/grok/agy/antigravity,
	// interpreter-penetrated).
	for hop := 0; hop < shellIndex; hop++ {
		if hop == hostIndex {
			continue
		}
		entry := chain[hop]
		tokens := tokensOf(entry)
		if isForbiddenTokens(tokens) || isAgyTokens(tokens) || isPiPigTokens(tokens) {
			cmd := entry.Cmdline
			if len(cmd) > 60 {
				cmd = cmd[:60]
			}
			return failClosed(fmt.Sprintf("S4: agent runtime ancestor pid=%d %q between host and terminal shell", entry.PID, cmd))
		}
	}

	return false, fmt.Sprintf("S1-S4 hold: terminal=%s shell_pid=%d hop=%d", termID, shellPID, shellIndex)
}

// resolveAgentIdentityWithEnv resolves against the given environment in
// extension mode (kept for the identity tests).
func resolveAgentIdentityWithEnv(env IdentityEnv) (bool, string) {
	return resolveIdentity(env, false)
}

// ResolveAgentIdentity resolves against the production environment in
// extension mode and returns (isSubagent, reason).
func ResolveAgentIdentity() (bool, string) {
	return resolveIdentity(defaultIdentityEnv(), false)
}

// ResolveAgentIdentityWithEnv is the exported extension-mode resolver so
// sibling packages and cross-extension tests can exercise the same verdict
// with an injected environment.
func ResolveAgentIdentityWithEnv(env IdentityEnv) (bool, string) {
	return resolveIdentity(env, false)
}

// ResolveMCPAgentIdentity resolves the fail-closed identity for the jev-mcp
// MCP server against the production environment (MCP mode).
func ResolveMCPAgentIdentity() (bool, string) {
	return resolveIdentity(defaultIdentityEnv(), true)
}

// ResolveMCPAgentIdentityWithEnv is the MCP-mode resolver with an injected
// environment (tests).
func ResolveMCPAgentIdentityWithEnv(env IdentityEnv) (bool, string) {
	return resolveIdentity(env, true)
}

// IsSubagentSession reports whether this session is a subagent, or cannot be
// proven to be the main agent (fail-closed).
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

package engram

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// Version is this extension's SemVer version (see CHANGELOG.md).
	Version = "0.1.0"

	// protocolVersion pins the MCP revision this client speaks. The handshake
	// fails unless the server answers with the same revision.
	protocolVersion = "2025-06-18"

	// allowedRootsArg confines every project_path the backend resolves.
	allowedRootsArg = "/root/workspace"

	// clientInfoName identifies this client in the MCP handshake.
	clientInfoName = "pi-engram"

	defaultCallTimeout = 30 * time.Second
	startTimeout       = 30 * time.Second
	writeTimeout       = 10 * time.Second

	// scannerMaxLine is the largest single JSON-RPC line this client accepts.
	// bufio.Scanner's default (64 KiB) is far below a realistic recall payload,
	// so the limit is raised; a line beyond it is treated as a broken stream.
	scannerMaxLine = 64 << 20

	// stderrTail* bound the diagnostic tail kept per subprocess.
	stderrTailLines  = 8
	stderrTailBytes  = 512
	stderrCarryBytes = 4096
	stderrLineRunes  = 200

	// termGrace bounds SIGTERM -> SIGKILL escalation; drainGrace bounds how
	// long the reaper waits for the stdout reader after the child exits.
	termGrace  = time.Second
	killGrace  = time.Second
	drainGrace = 300 * time.Millisecond
)

// defaultBinCandidates returns the fixed, trusted absolute paths this extension
// will execute, in priority order.
//
// exec.LookPath is deliberately never used: PATH is inherited from whatever
// launched pig, and a hostile `engram` placed earlier in PATH must not become
// the binary this extension spawns. A binary that is not at one of these exact
// paths simply does not exist as far as this extension is concerned.
func defaultBinCandidates() []string {
	seen := make(map[string]bool, 3)
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		p = filepath.Clean(p)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		add(filepath.Join(home, ".local", "bin", "engram"))
	}
	add("/usr/local/bin/engram")
	add("/root/.local/bin/engram")
	return out
}

// resolveBinary returns the first candidate that is an executable regular file.
func resolveBinary(candidates []string) string {
	for _, p := range candidates {
		info, err := os.Stat(p)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// procArgs is the backend argv. The read-only flag is defense in depth: the
// extension's own latch already refuses writes before this process exists.
func procArgs(readOnly bool) []string {
	args := []string{"mcp"}
	if readOnly {
		args = append(args, "--read-only")
	}
	return append(args, "--allowed-roots", allowedRootsArg, "--require-project-path")
}

// ── MCP wire shapes ──────────────────────────────────────────────────────────

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []contentBlock `json:"content"`
	IsError bool           `json:"isError"`
}

// ── bounded stderr tail ──────────────────────────────────────────────────────

// stderrTail keeps at most stderrTailLines lines and never renders more than
// stderrTailBytes, so a chatty or hostile child cannot grow an error message
// without bound.
type stderrTail struct {
	mu    sync.Mutex
	lines []string
}

func (t *stderrTail) add(line string) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, truncateRunes(line, stderrLineRunes))
	if len(t.lines) > stderrTailLines {
		t.lines = t.lines[len(t.lines)-stderrTailLines:]
	}
}

func (t *stderrTail) String() string {
	t.mu.Lock()
	lines := append([]string(nil), t.lines...)
	t.mu.Unlock()
	if len(lines) == 0 {
		return ""
	}
	text := strings.Join(lines, "\n")
	if len(text) <= stderrTailBytes {
		return text
	}
	return "…" + truncateBytesTail(text, stderrTailBytes)
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if max <= 0 || len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// truncateBytesTail keeps the tail of s within budget bytes without cutting a
// UTF-8 sequence; a leading ellipsis marks the dropped head.
func truncateBytesTail(s string, budget int) string {
	if budget <= 0 {
		return ""
	}
	if len(s) <= budget {
		return s
	}
	if budget <= len("…") {
		return s[len(s)-budget:]
	}
	s = s[len(s)-(budget-len("…")):]
	for len(s) > 0 && (s[0]&0xC0) == 0x80 {
		s = s[1:]
	}
	return s
}

// ── subprocess ───────────────────────────────────────────────────────────────

type proc struct {
	cmd   *exec.Cmd
	pid   int
	stdin atomic.Pointer[os.File]

	// writeMu serializes whole-line writes so two concurrent calls cannot
	// interleave bytes past PIPE_BUF.
	writeMu sync.Mutex

	// done closes once, after pending requests were failed: it is the signal
	// that this process can no longer answer anything.
	done       chan struct{}
	retireOnce sync.Once
	// readDone closes when the stdout reader has finished, so the reaper can
	// drain a response the child wrote just before exiting.
	readDone chan struct{}
	// stderrDone closes when the stderr reader has finished, so an exit report
	// built after the child died carries its last stderr.
	stderrDone chan struct{}
	// exitCh closes once cmd.Wait has returned, so a reader that saw EOF can
	// report the child's own exit status instead of a bare disconnect.
	exitCh chan struct{}

	mu      sync.Mutex
	waitErr error
	waited  bool

	tail stderrTail

	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse
}

func (p *proc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *proc) reaped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waited
}

// exitError is the bounded diagnostic surfaced when the child is gone: the
// Wait outcome plus at most stderrTailLines/stderrTailBytes of stderr.
func (p *proc) exitError() error {
	p.mu.Lock()
	waitErr, waited := p.waitErr, p.waited
	p.mu.Unlock()
	msg := "engram: MCP subprocess exited"
	if waited && waitErr != nil {
		msg += ": " + waitErr.Error()
	}
	if tail := p.tail.String(); tail != "" {
		msg += "\nstderr tail:\n" + tail
	}
	return errors.New(msg)
}

// spawn starts the child on a dedicated locked OS thread and reaps it there.
//
// Go #27505: Pdeathsig is delivered when the *thread* that forked the child
// exits, so a Start() from an ordinary goroutine can have the child killed when
// that goroutine's thread is retired. Pinning an OS thread and keeping the
// goroutine alive until Wait() returns removes that failure mode; it also means
// the child is reaped exactly once, by the goroutine that owns it.
func (p *proc) spawn(onExit func()) error {
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := p.cmd.Start(); err != nil {
			runtime.UnlockOSThread()
			started <- err
			return
		}
		p.pid = p.cmd.Process.Pid
		started <- nil
		err := p.cmd.Wait()
		p.mu.Lock()
		p.waitErr = err
		p.waited = true
		p.mu.Unlock()
		close(p.exitCh)
		runtime.UnlockOSThread()
		onExit()
	}()
	return <-started
}

// ── client ───────────────────────────────────────────────────────────────────

// client is a multiplexing JSON-RPC 2.0 client over a single backend process.
// It is safe for concurrent use: requests are matched to responses by id, and
// a broken transport is retired instead of reused.
type client struct {
	readOnly bool
	bins     []string
	command  func(name string, args ...string) *exec.Cmd
	lineMax  int

	mu   sync.Mutex
	proc *proc
	// stopGen is incremented by every stop(). A start records the generation
	// it began under and must not publish its process once the generation has
	// moved on, so a stop can never return while a startup it raced slips
	// through unnoticed.
	stopGen  uint64
	nextID   int
	starting chan struct{}
	// startingProc is the process whose handshake is still in flight, so a
	// session shutdown can stop it too instead of orphaning it.
	startingProc *proc
	spawns       int
}

// errStartupStopped reports that stop() advanced the generation while this
// startup was in flight: the freshly spawned process must not be published.
var errStartupStopped = errors.New("engram: MCP subprocess startup cancelled by session shutdown")

func newClient(readOnly bool, bins []string, command func(string, ...string) *exec.Cmd) *client {
	if command == nil {
		command = exec.Command
	}
	return &client{readOnly: readOnly, bins: bins, command: command, lineMax: scannerMaxLine}
}

func (c *client) lineLimit() int {
	if c.lineMax > 0 {
		return c.lineMax
	}
	return scannerMaxLine
}

// spawnCount reports how many backend processes this client has started. Tests
// use it to prove a refused call never reached a subprocess.
func (c *client) spawnCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spawns
}

// running reports whether a live backend process is currently attached.
func (c *client) running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.proc != nil && !c.proc.exited()
}

// ensure returns the live process, starting (and handshaking) one if needed.
// Concurrent callers share a single start: the handshake runs once.
func (c *client) ensure(ctx context.Context) (*proc, error) {
	for {
		c.mu.Lock()
		if p := c.proc; p != nil && !p.exited() {
			c.mu.Unlock()
			return p, nil
		}
		if ch := c.starting; ch != nil {
			c.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		ch := make(chan struct{})
		c.starting = ch
		gen := c.stopGen
		c.mu.Unlock()

		p, err := c.start(ctx, gen)

		c.mu.Lock()
		c.starting = nil
		close(ch)
		c.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return p, nil
	}
}

func (c *client) start(ctx context.Context, gen uint64) (*proc, error) {
	bin := resolveBinary(c.bins)
	if bin == "" {
		return nil, fmt.Errorf("engram: no executable engram binary under [%s]", strings.Join(c.bins, ", "))
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("engram: stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		return nil, fmt.Errorf("engram: stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		stdoutR.Close()
		stdoutW.Close()
		return nil, fmt.Errorf("engram: stderr pipe: %w", err)
	}

	cmd := c.command(bin, procArgs(c.readOnly)...)
	cmd.SysProcAttr = procSysProcAttr()
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	p := &proc{
		cmd:        cmd,
		done:       make(chan struct{}),
		readDone:   make(chan struct{}),
		stderrDone: make(chan struct{}),
		exitCh:     make(chan struct{}),
		pending:    make(map[string]chan rpcResponse),
	}
	p.stdin.Store(stdinW)

	if err := p.spawn(func() { c.reap(p) }); err != nil {
		stdinR.Close()
		stdinW.Close()
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return nil, fmt.Errorf("engram: cannot start %s: %w", bin, err)
	}
	// The child owns its ends now; dropping ours makes EOF observable when it
	// exits, and keeps our descriptor set honest.
	stdinR.Close()
	stdoutW.Close()
	stderrW.Close()

	c.mu.Lock()
	c.spawns++
	if c.stopGen != gen {
		c.mu.Unlock()
		// The reader goroutines were never started on this path, so close the
		// parent's read ends and their done channels before reaping.
		stdoutR.Close()
		stderrR.Close()
		close(p.readDone)
		close(p.stderrDone)
		c.abort(p, errStartupStopped)
		return nil, errStartupStopped
	}
	c.startingProc = p
	c.mu.Unlock()

	go c.readLoop(p, stdoutR)
	go c.stderrLoop(p, stderrR)

	if err := c.handshake(ctx, p); err != nil {
		c.abort(p, err)
		c.mu.Lock()
		if c.startingProc == p {
			c.startingProc = nil
		}
		c.mu.Unlock()
		return nil, err
	}

	// Publish the process and drop the starting marker in one critical
	// section, re-checking the generation: a stop that landed during the
	// handshake wins, and no observer can see neither proc nor startingProc
	// while this start is still in flight.
	c.mu.Lock()
	if c.startingProc == p {
		c.startingProc = nil
	}
	if c.stopGen != gen {
		c.mu.Unlock()
		c.abort(p, errStartupStopped)
		return nil, errStartupStopped
	}
	c.proc = p
	c.mu.Unlock()
	return p, nil
}

// handshake performs the fixed MCP sequence initialize -> notifications/
// initialized. tools/call is the only request this client ever sends after it.
func (c *client) handshake(ctx context.Context, p *proc) error {
	params := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": clientInfoName, "version": Version},
	}
	raw, err := c.request(ctx, p, "initialize", params, startTimeout)
	if err != nil {
		return fmt.Errorf("engram: MCP initialize failed: %w", err)
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &result); err != nil {
			return fmt.Errorf("engram: cannot decode initialize result: %w", err)
		}
	}
	if result.ProtocolVersion != protocolVersion {
		return fmt.Errorf("engram: MCP server negotiated protocolVersion %q, this client requires %q", result.ProtocolVersion, protocolVersion)
	}
	if err := c.notify(p, "notifications/initialized", nil); err != nil {
		return fmt.Errorf("engram: MCP initialized notification failed: %w", err)
	}
	return nil
}

// reap runs once the child has been waited for: it gives the stdout reader a
// bounded grace to drain what the child wrote before exiting, then retires the
// process so every in-flight request fails with this process's own outcome.
func (c *client) reap(p *proc) {
	select {
	case <-p.readDone:
	case <-time.After(drainGrace):
	}
	select {
	case <-p.stderrDone:
	case <-time.After(drainGrace):
	}
	c.retire(p, p.exitError())
}

// retire marks the process unusable exactly once: it is detached from the
// client and its stdin closed first, so a retry after being woken never
// observes it through ensure(); in-flight requests are failed before done is
// closed so a waiter woken by done never misses its real error.
func (c *client) retire(p *proc, err error) {
	if err == nil {
		err = errors.New("engram: MCP subprocess stopped")
	}
	p.retireOnce.Do(func() {
		c.mu.Lock()
		if c.proc == p {
			c.proc = nil
		}
		c.mu.Unlock()
		if f := p.stdin.Swap(nil); f != nil {
			f.Close()
		}
		p.pendingMu.Lock()
		for key, ch := range p.pending {
			delete(p.pending, key)
			select {
			case ch <- rpcResponse{err: err}:
			default:
			}
		}
		p.pendingMu.Unlock()
		close(p.done)
	})
}

// abort tears the process down now: the whole process group is killed and every
// in-flight request fails with err.
func (c *client) abort(p *proc, err error) {
	c.killGroup(p)
	c.retire(p, err)
}

// killGroup kills the child's process group. It is skipped once the child has
// been reaped, because the pid (and its group id) may already be recycled.
func (c *client) killGroup(p *proc) {
	if p.pid <= 0 || p.reaped() {
		return
	}
	_ = syscall.Kill(-p.pid, syscall.SIGKILL)
}

// stop shuts the current process down within a bounded time: close stdin, give
// it termGrace to exit on SIGTERM, then SIGKILL the whole group. A process whose
// handshake is still in flight is stopped as well, so a session shutdown during
// startup leaves nothing behind.
func (c *client) stop() {
	c.mu.Lock()
	c.stopGen++
	p := c.proc
	c.proc = nil
	starting := c.startingProc
	c.startingProc = nil
	c.mu.Unlock()
	if p != nil {
		c.shutdownProc(p)
	}
	if starting != nil && starting != p {
		c.shutdownProc(starting)
	}
}

func (c *client) shutdownProc(p *proc) {
	if f := p.stdin.Swap(nil); f != nil {
		f.Close()
	}
	if !p.exited() && !p.reaped() {
		_ = syscall.Kill(-p.pid, syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(termGrace):
			c.killGroup(p)
			select {
			case <-p.done:
			case <-time.After(killGrace):
			}
		}
	}
	c.retire(p, errors.New("engram: MCP subprocess stopped by session shutdown"))
}

// ── transport ────────────────────────────────────────────────────────────────

// readLoop consumes newline-delimited JSON-RPC from stdout.
//
// Any end of the stream — EOF, a read error, or a line over the limit — means
// the pipe can no longer be trusted to carry complete messages, so the process
// group is killed and every in-flight request fails. The desynchronized pipe is
// never reused: the next call starts a fresh process.
func (c *client) readLoop(p *proc, r *os.File) {
	defer close(p.readDone)
	defer r.Close()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), c.lineLimit())
	for scanner.Scan() {
		c.dispatch(p, scanner.Bytes())
	}
	err := scanner.Err()
	if err == nil {
		// Clean EOF: the child closed stdout, normally because it is exiting.
		// Give the reaper a bounded moment so the failure carries the real
		// exit status and stderr tail instead of a bare disconnect.
		select {
		case <-p.exitCh:
			select {
			case <-p.stderrDone:
			case <-time.After(drainGrace):
			}
			c.retire(p, p.exitError())
			return
		case <-time.After(drainGrace):
		}
	}
	reason := "engram: MCP stream closed (subprocess disconnected)"
	switch {
	case errors.Is(err, bufio.ErrTooLong):
		reason = fmt.Sprintf("engram: MCP response line exceeded the %d-byte limit; subprocess terminated", c.lineLimit())
	case err != nil:
		reason = "engram: MCP stream read failed: " + err.Error()
	}
	c.killGroup(p)
	c.retire(p, errors.New(reason))
}

// dispatch routes one decoded message: responses by id, server-initiated
// requests to -32601 MethodNotFound, notifications dropped.
func (c *client) dispatch(p *proc, line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return
	}
	if msg.Method != "" {
		key := idKey(msg.ID)
		if key == "" {
			return // notification: no id, nothing to answer
		}
		// A server-initiated request. This client exposes no MCP client
		// methods (no sampling, no roots, no elicitation), so answering
		// MethodNotFound is the only correct reply and keeps the server
		// from waiting on a response that will never come.
		_ = c.writeMessage(p, map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(msg.ID),
			"error":   map[string]any{"code": -32601, "message": "Method not found: " + msg.Method},
		})
		return
	}
	key := idKey(msg.ID)
	if key == "" {
		return
	}
	p.pendingMu.Lock()
	ch := p.pending[key]
	delete(p.pending, key)
	p.pendingMu.Unlock()
	if ch == nil {
		return
	}
	resp := rpcResponse{result: msg.Result}
	if msg.Error != nil {
		resp.err = fmt.Errorf("engram: MCP error %d: %s", msg.Error.Code, msg.Error.Message)
	}
	select {
	case ch <- resp:
	default:
	}
}

// idKey normalizes a JSON-RPC id so the id this client sent and the id the
// server echoes compare equal regardless of numeric formatting.
func idKey(raw json.RawMessage) string {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return ""
	}
	if n, err := strconv.ParseFloat(text, 64); err == nil && !math.IsInf(n, 0) && n == math.Trunc(n) {
		return strconv.FormatInt(int64(n), 10)
	}
	return text
}

// lineSplitter turns an unbounded byte stream into complete lines of bounded
// size. An over-long line contributes its bounded head once and the remainder
// is discarded up to the next newline, so a flooding child can never grow the
// buffer without bound.
type lineSplitter struct {
	carry      string
	carryTrunc bool
}

func (s *lineSplitter) consume(text string) []string {
	var lines []string
	for len(text) > 0 {
		if s.carryTrunc {
			i := strings.IndexByte(text, '\n')
			if i < 0 {
				return lines
			}
			s.carryTrunc = false
			text = text[i+1:]
			continue
		}
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			s.carry += text
			if len(s.carry) > stderrCarryBytes {
				lines = append(lines, truncateBytesTail(s.carry, stderrCarryBytes))
				s.carry = ""
				s.carryTrunc = true
			}
			return lines
		}
		line := s.carry + text[:i]
		s.carry = ""
		text = text[i+1:]
		if len(line) > stderrCarryBytes {
			lines = append(lines, truncateBytesTail(line, stderrCarryBytes))
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

func (c *client) stderrLoop(p *proc, r *os.File) {
	defer close(p.stderrDone)
	defer r.Close()
	var splitter lineSplitter
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			for _, line := range splitter.consume(string(buf[:n])) {
				p.tail.add(line)
			}
		}
		if err != nil {
			return
		}
	}
}

// writeMessage marshals one JSON-RPC message and writes it as a single line.
// A write failure means the pipe is broken, so the process is aborted.
func (c *client) writeMessage(p *proc, v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("engram: cannot encode MCP message: %w", err)
	}
	payload = append(payload, '\n')
	p.writeMu.Lock()
	file := p.stdin.Load()
	if file == nil {
		p.writeMu.Unlock()
		return errors.New("engram: MCP subprocess stdin is closed")
	}
	_ = file.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = file.Write(payload)
	p.writeMu.Unlock()
	if err != nil {
		wrapped := fmt.Errorf("engram: cannot write to MCP subprocess: %w", err)
		c.abort(p, wrapped)
		return wrapped
	}
	return nil
}

func (c *client) notify(p *proc, method string, params any) error {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	return c.writeMessage(p, msg)
}

// request sends one request and waits for its response, the process dying, or
// the deadline. Responses are matched by id, so a late answer to a timed-out
// call is simply dropped.
func (c *client) request(ctx context.Context, p *proc, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	if timeout <= 0 {
		timeout = defaultCallTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.mu.Unlock()
	key := strconv.Itoa(id)

	ch := make(chan rpcResponse, 1)
	p.pendingMu.Lock()
	if p.exited() {
		p.pendingMu.Unlock()
		return nil, p.exitError()
	}
	p.pending[key] = ch
	p.pendingMu.Unlock()
	defer func() {
		p.pendingMu.Lock()
		delete(p.pending, key)
		p.pendingMu.Unlock()
	}()

	payload := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		payload["params"] = params
	}
	if err := c.writeMessage(p, payload); err != nil {
		return nil, err
	}

	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-tctx.Done():
		return nil, fmt.Errorf("engram: %s failed: %w", method, tctx.Err())
	case <-p.done:
		select {
		case resp := <-ch:
			return resp.result, resp.err
		default:
		}
		return nil, p.exitError()
	}
}

// callTool runs the single multiplexed engram tool and decodes its MCP result.
func (c *client) callTool(ctx context.Context, args map[string]any, timeout time.Duration) (*toolCallResult, error) {
	p, err := c.ensure(ctx)
	if err != nil {
		return nil, err
	}
	params := map[string]any{"name": toolName, "arguments": args}
	raw, err := c.request(ctx, p, "tools/call", params, timeout)
	if err != nil {
		return nil, err
	}
	var out toolCallResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("engram: cannot decode tools/call result: %w", err)
	}
	return &out, nil
}

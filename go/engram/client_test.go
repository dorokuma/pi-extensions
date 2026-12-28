package engram

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// waitGone waits until pid no longer exists (or is a zombie waiting to be
// reaped), so a test can assert teardown without sleeping blindly.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if processGone(pid) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d is still alive", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	// The state character follows the (comm) field, which may contain spaces.
	text := string(raw)
	if i := strings.LastIndex(text, ")"); i >= 0 && i+2 < len(text) {
		return text[i+2] == 'Z'
	}
	return false
}

func toolText(t *testing.T, res any) (string, bool) {
	t.Helper()
	result, ok := res.(toolResult)
	if !ok {
		t.Fatalf("unexpected result type %T", res)
	}
	if len(result.Content) != 1 {
		t.Fatalf("expected one content block, got %+v", result.Content)
	}
	return result.Content[0].Text, result.IsError
}

// The client speaks exactly initialize -> notifications/initialized ->
// tools/call, with protocolVersion pinned to 2025-06-18.
func TestHandshakeSequenceAndProtocolVersion(t *testing.T) {
	harness := newStubHarness(t, "echo")
	rt := harness.engine(writableRole)

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "prime"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError := toolText(t, res)
	if isError {
		t.Fatalf("unexpected tool error: %s", text)
	}

	want := []string{
		"initialize protocolVersion=" + protocolVersion,
		"notifications/initialized",
		"tools/call",
	}
	got := harness.records(t)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("handshake sequence:\n got %q\nwant %q", got, want)
	}
}

// A server that negotiates another MCP revision is refused, and the process is
// torn down rather than left running half-handshaken.
func TestHandshakeRejectsOtherProtocolVersion(t *testing.T) {
	harness := newStubHarness(t, "badversion")
	rt := harness.engine(writableRole)

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "prime"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError := toolText(t, res)
	if !isError || !strings.Contains(text, `negotiated protocolVersion "2024-11-05"`) {
		t.Fatalf("expected a protocol version refusal, got isError=%v text=%q", isError, text)
	}
	pid := harness.readPid(t, harness.pidFile)
	waitGone(t, pid)
}

// A single 70 KB JSON line — well past bufio.Scanner's 64 KiB default — must be
// delivered intact.
func TestLargeSingleLineResponseIsAccepted(t *testing.T) {
	harness := newStubHarness(t, "big")
	rt := harness.engine(writableRole)

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "recall"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError := toolText(t, res)
	if isError {
		t.Fatalf("unexpected tool error: %s", text)
	}
	if len(text) != 70000 {
		t.Fatalf("large response truncated: got %d bytes, want 70000", len(text))
	}
}

// A line over the limit is a desynchronized stream: the in-flight call fails,
// the process group is killed, and the next call starts a fresh process.
func TestOversizedLineKillsProcessAndNextCallRecovers(t *testing.T) {
	harness := newStubHarness(t, "toobig")
	rt := harness.engine(writableRole)
	rt.client().lineMax = 8192

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "recall"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError := toolText(t, res)
	if !isError || !strings.Contains(text, "8192-byte limit") {
		t.Fatalf("expected an oversized-line refusal, got isError=%v text=%q", isError, text)
	}
	firstPid := harness.readPid(t, harness.pidFile)
	waitGone(t, firstPid)

	harness.setScenario("echo")
	res, err = rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "recall"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError = toolText(t, res)
	if isError || !strings.HasPrefix(text, "echo:recall") {
		t.Fatalf("recovery call failed: isError=%v text=%q", isError, text)
	}
	if got := rt.client().spawnCount(); got != 2 {
		t.Fatalf("spawn count = %d, want 2 (a fresh process after the broken pipe)", got)
	}
	if secondPid := harness.readPid(t, harness.pidFile); secondPid == firstPid {
		t.Fatalf("recovery reused the killed pid %d", firstPid)
	}
}

// A backend that dies mid-request fails that request and is replaced on the
// next call instead of poisoning the session.
func TestBackendCrashFailsCallAndNextCallRecovers(t *testing.T) {
	harness := newStubHarness(t, "crash")
	rt := harness.engine(writableRole)

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "recall"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError := toolText(t, res)
	if !isError || !strings.Contains(text, "MCP subprocess exited") {
		t.Fatalf("expected an exit diagnostic, got isError=%v text=%q", isError, text)
	}
	if !strings.Contains(text, "stub: crashing now") {
		t.Fatalf("the exit diagnostic must carry the bounded stderr tail, got %q", text)
	}

	harness.setScenario("echo")
	res, err = rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "recall"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError = toolText(t, res)
	if isError || !strings.HasPrefix(text, "echo:recall") {
		t.Fatalf("recovery call failed: isError=%v text=%q", isError, text)
	}
	if got := rt.client().spawnCount(); got != 2 {
		t.Fatalf("spawn count = %d, want 2", got)
	}
}

// MCP result.isError=true becomes a PiG tool error, with the backend's message
// preserved rather than swallowed.
func TestBackendIsErrorMapsToPiGToolError(t *testing.T) {
	harness := newStubHarness(t, "toolerror")
	rt := harness.engine(writableRole)

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "recall"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError := toolText(t, res)
	if !isError {
		t.Fatalf("result.isError=true must map to IsError=true, got %+v", res)
	}
	if text != "boom: invariant violated" {
		t.Fatalf("backend error text lost: %q", text)
	}
}

// Server notifications are ignored and a server-initiated request is answered
// with -32601 instead of being left unanswered; the real response still lands.
func TestServerNotificationIgnoredAndRequestAnsweredMethodNotFound(t *testing.T) {
	harness := newStubHarness(t, "chatty")
	rt := harness.engine(writableRole)

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "recall"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text, isError := toolText(t, res)
	if isError || !strings.HasPrefix(text, "echo:recall") {
		t.Fatalf("response lost around the server chatter: isError=%v text=%q", isError, text)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		if strings.Contains(strings.Join(harness.records(t), "\n"), "response id=4242 code=-32601") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server request was not answered -32601; records: %q", harness.records(t))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Two overlapping calls whose responses arrive out of order are delivered to
// the right caller, and share one subprocess.
func TestConcurrentCallsAreMatchedByID(t *testing.T) {
	harness := newStubHarness(t, "reorder")
	rt := harness.engine(writableRole)

	payload := strings.Repeat("z", 8192) // > PIPE_BUF: the stdin write must not interleave
	tags := []string{"first", "second"}
	results := make([]toolResult, len(tags))
	errs := make([]error, len(tags))

	var wg sync.WaitGroup
	for i, tag := range tags {
		wg.Add(1)
		go func(i int, tag string) {
			defer wg.Done()
			res, err := rt.call(context.Background(), "/root/workspace/demo", map[string]any{
				"action": "recall",
				"detail": tag + ":" + payload,
			})
			if err != nil {
				errs[i] = err
				return
			}
			result, ok := res.(toolResult)
			if !ok {
				errs[i] = errors.New("unexpected result type")
				return
			}
			results[i] = result
		}(i, tag)
	}
	wg.Wait()

	for i, tag := range tags {
		if errs[i] != nil {
			t.Fatalf("call %d failed: %v", i, errs[i])
		}
		if results[i].IsError {
			t.Fatalf("call %d returned an error result: %+v", i, results[i].Content)
		}
		want := "echo:" + tag + ":" + payload
		if got := results[i].Content[0].Text; got != want {
			t.Fatalf("call %d got the wrong response: got %d bytes, want %d", i, len(got), len(want))
		}
	}
	if got := rt.client().spawnCount(); got != 1 {
		t.Fatalf("concurrent calls spawned %d subprocesses, want 1", got)
	}
}

// PATH is attacker-controlled in a subagent session: a hostile `engram` earlier
// in PATH must never be selected.
func TestBinaryResolutionIgnoresPath(t *testing.T) {
	dir := t.TempDir()
	evilDir := filepath.Join(dir, "evil")
	if err := os.MkdirAll(evilDir, 0o755); err != nil {
		t.Fatal(err)
	}
	evil := filepath.Join(evilDir, "engram")
	if err := os.WriteFile(evil, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", evilDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if lp, err := exec.LookPath("engram"); err != nil || lp != evil {
		t.Fatalf("fixture: LookPath should resolve the hostile engram, got %q (%v)", lp, err)
	}

	// No trusted candidate exists: resolution yields nothing even though PATH
	// holds a runnable `engram`.
	missing := []string{filepath.Join(dir, "trusted", "engram")}
	if got := resolveBinary(missing); got != "" {
		t.Fatalf("resolveBinary fell back to %q", got)
	}

	// A trusted candidate wins over the hostile PATH entry, and the argv the
	// client builds names that path.
	trustedDir := filepath.Join(dir, "trusted")
	if err := os.MkdirAll(trustedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trusted := filepath.Join(trustedDir, "engram")
	if err := os.WriteFile(trusted, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveBinary([]string{trusted}); got != trusted {
		t.Fatalf("resolveBinary = %q, want %q", got, trusted)
	}

	harness := newStubHarness(t, "echo")
	rt := newEngine(writableRole, []string{trusted})
	rt.command = harness.command
	t.Cleanup(rt.shutdown)
	if _, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "prime"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	spawns := harness.spawns()
	if len(spawns) != 1 || spawns[0][0] != trusted {
		t.Fatalf("client spawned %q, want the trusted %q", spawns, trusted)
	}
}

// defaultBinCandidates is a fixed absolute list: it never consults PATH.
func TestDefaultBinCandidatesAreAbsoluteAndPathFree(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("PATH", filepath.Join(dir, "evil")+string(os.PathListSeparator)+os.Getenv("PATH"))

	candidates := defaultBinCandidates()
	if len(candidates) == 0 {
		t.Fatal("expected at least one default candidate")
	}
	for _, candidate := range candidates {
		if !filepath.IsAbs(candidate) {
			t.Fatalf("candidate %q is not absolute", candidate)
		}
		if strings.Contains(candidate, "evil") {
			t.Fatalf("candidate %q came from PATH", candidate)
		}
	}
	want := []string{
		filepath.Join(dir, "home", ".local", "bin", "engram"),
		"/usr/local/bin/engram",
		"/root/.local/bin/engram",
	}
	if strings.Join(candidates, "|") != strings.Join(want, "|") {
		t.Fatalf("defaultBinCandidates() = %q, want %q", candidates, want)
	}
}

// Session shutdown tears the whole process group down — the backend and any
// helper it spawned — within the bounded grace.
func TestShutdownKillsProcessGroup(t *testing.T) {
	harness := newStubHarness(t, "echo").withGrandchild()
	rt := harness.engine(writableRole)

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "prime"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if text, isError := toolText(t, res); isError {
		t.Fatalf("unexpected tool error: %s", text)
	}

	pid := harness.readPid(t, harness.pidFile)
	grandchild := harness.readPid(t, harness.grandFile)
	if processGone(pid) || processGone(grandchild) {
		t.Fatalf("fixture: stub %d / grandchild %d exited before shutdown", pid, grandchild)
	}
	if !rt.client().running() {
		t.Fatal("client should report a running subprocess")
	}

	started := time.Now()
	rt.shutdown()
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("shutdown took %v, must stay bounded", elapsed)
	}

	waitGone(t, pid)
	waitGone(t, grandchild)
	if rt.client().running() {
		t.Fatal("client still reports a running subprocess after shutdown")
	}
}

// A call is bounded: it fails on its own deadline, and a cancelled host request
// aborts the wait instead of hanging the tool.
func TestCallTimeoutAndContextCancellation(t *testing.T) {
	harness := newStubHarness(t, "hang")
	cl := newClient(false, []string{harness.bin}, harness.command)
	t.Cleanup(cl.stop)

	started := time.Now()
	if _, err := cl.callTool(context.Background(), map[string]any{"action": "prime"}, 200*time.Millisecond); err == nil {
		t.Fatal("expected a timeout error from a silent backend")
	} else if !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("timeout error = %v, want a deadline error", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("timed-out call took %v", elapsed)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	started = time.Now()
	if _, err := cl.callTool(ctx, map[string]any{"action": "prime"}, 10*time.Second); err == nil {
		t.Fatal("expected a cancellation error")
	} else if !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("cancellation error = %v, want context canceled", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("cancelled call took %v", elapsed)
	}
}

// The stderr tail is bounded: at most 8 lines and 512 bytes reach an error
// message, however chatty the backend is.
func TestStderrTailIsBounded(t *testing.T) {
	var tail stderrTail
	for i := 0; i < 50; i++ {
		tail.add("line-" + strconv.Itoa(i) + "-" + strings.Repeat("w", 300))
	}
	text := tail.String()
	if lines := strings.Count(text, "\n") + 1; lines > stderrTailLines {
		t.Fatalf("stderr tail kept %d lines, limit is %d", lines, stderrTailLines)
	}
	if len(text) > stderrTailBytes+len("…") {
		t.Fatalf("stderr tail is %d bytes, limit is %d", len(text), stderrTailBytes)
	}
	if !strings.Contains(text, "line-49-") {
		t.Fatalf("the newest line must survive truncation: %q", text)
	}
	if strings.Contains(text, "line-0-") {
		t.Fatalf("old lines must be dropped: %q", text)
	}
}

// A session shutdown that lands while the handshake is still in flight stops
// that process too, and the waiting call fails instead of hanging.
func TestShutdownDuringHandshakeStopsTheStartingProcess(t *testing.T) {
	harness := newStubHarness(t, "hanginit")
	cl := newClient(false, []string{harness.bin}, harness.command)
	t.Cleanup(cl.stop)

	done := make(chan error, 1)
	go func() {
		_, err := cl.callTool(context.Background(), map[string]any{"action": "prime"}, 20*time.Second)
		done <- err
	}()

	// Wait for both the child and the published startingProc rather than
	// sleeping a fixed time: the pidfile can appear before start() publishes
	// startingProc, and stopping in that gap would test a different path.
	deadline := time.Now().Add(5 * time.Second)
	for {
		cl.mu.Lock()
		published := cl.startingProc != nil
		cl.mu.Unlock()
		if published {
			if _, err := os.Stat(harness.pidFile); err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("stub subprocess never started with startingProc published")
		}
		time.Sleep(10 * time.Millisecond)
	}
	pid := harness.readPid(t, harness.pidFile)

	cl.stop()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected the handshake to fail after shutdown")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("call did not return after the subprocess was stopped")
	}
	waitGone(t, pid)
}

// A stop that lands while start() is blocked in the subprocess factory must
// cancel that startup generation: the child that appears after the factory
// returns is killed immediately, the waiting call fails, and the next call can
// still bring up a fresh backend (a stop is not a permanent off switch).
func TestStopDuringSpawnCancelsStartupByGeneration(t *testing.T) {
	harness := newStubHarness(t, "echo")
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	base := harness.command
	cl := newClient(false, []string{harness.bin}, func(name string, args ...string) *exec.Cmd {
		enteredOnce.Do(func() { close(entered) })
		<-release
		return base(name, args...)
	})
	t.Cleanup(cl.stop)

	done := make(chan error, 1)
	go func() {
		_, err := cl.callTool(context.Background(), map[string]any{"action": "prime"}, 20*time.Second)
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("client never reached the subprocess factory")
	}

	cl.stop()

	// Hold the client lock across the release so the generation check cannot
	// run until the child has published its pid; this makes the death
	// assertion deterministic instead of racing the stub's startup.
	cl.mu.Lock()
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(harness.pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cl.mu.Unlock()
			t.Fatal("stub subprocess never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	pid := harness.readPid(t, harness.pidFile)
	if processGone(pid) {
		cl.mu.Unlock()
		t.Fatalf("fixture: stub %d exited before the generation check", pid)
	}
	cl.mu.Unlock()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected the startup to be cancelled by the stop generation")
		}
		if !strings.Contains(err.Error(), "session shutdown") {
			t.Fatalf("cancellation error = %v, want a session shutdown cause", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("call did not return after the cancelled startup")
	}

	deadline = time.Now().Add(2 * time.Second)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d survived the cancelled startup for more than 2s", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cl.running() {
		t.Fatal("client still reports a running subprocess after the cancelled startup")
	}
	if got := cl.spawnCount(); got != 1 {
		t.Fatalf("spawn count = %d, want 1 after the cancelled startup", got)
	}

	res, err := cl.callTool(context.Background(), map[string]any{"action": "prime"}, 20*time.Second)
	if err != nil {
		t.Fatalf("call after shutdown must restart the backend: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error after restart: %+v", res.Content)
	}
	if got := cl.spawnCount(); got != 2 {
		t.Fatalf("spawn count = %d, want 2 after the recovery call", got)
	}
}

package engram

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// The stub backend is this test binary re-executed: TestStubServer runs the
// fake MCP server when the harness sets GO_WANT_ENGRAM_STUB, and returns
// immediately in an ordinary test run.
const stubTestName = "TestStubServer"

const (
	envStubWant       = "GO_WANT_ENGRAM_STUB"
	envStubScenario   = "ENGRAM_STUB_SCENARIO"
	envStubPidFile    = "ENGRAM_STUB_PIDFILE"
	envStubGrandchild = "ENGRAM_STUB_GRANDCHILD_PIDFILE"
	envStubRecord     = "ENGRAM_STUB_RECORD"
)

type stubRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type stubToolCall struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// TestStubServer is the fake engram MCP server. It is a no-op unless the
// harness re-executed this binary with GO_WANT_ENGRAM_STUB=1.
func TestStubServer(_ *testing.T) {
	if os.Getenv(envStubWant) != "1" {
		return
	}
	os.Exit(runStubServer())
}

func runStubServer() int {
	scenario := os.Getenv(envStubScenario)
	recordPath := os.Getenv(envStubRecord)
	record := func(format string, args ...any) {
		if recordPath == "" {
			return
		}
		file, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		fmt.Fprintf(file, format+"\n", args...)
		file.Close()
	}

	if path := os.Getenv(envStubPidFile); path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	if path := os.Getenv(envStubGrandchild); path != "" {
		if cmd := exec.Command("sleep", "60"); cmd.Start() == nil {
			_ = os.WriteFile(path, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
		}
	}

	write := func(value any) {
		payload, err := json.Marshal(value)
		if err != nil {
			return
		}
		_, _ = os.Stdout.Write(append(payload, '\n'))
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var held []stubRequest

	for scanner.Scan() {
		var msg stubRequest
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			continue
		}
		if msg.Method == "" {
			// A reply to a server-initiated request.
			if msg.Error != nil {
				record("response id=%s code=%d", string(msg.ID), msg.Error.Code)
			} else {
				record("response id=%s code=0", string(msg.ID))
			}
			continue
		}
		switch msg.Method {
		case "initialize":
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(msg.Params, &params)
			record("initialize protocolVersion=%s", params.ProtocolVersion)
			if scenario == "hanginit" {
				continue // never complete the handshake
			}
			version := protocolVersion
			if scenario == "badversion" {
				version = "2024-11-05"
			}
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(msg.ID),
				"result": map[string]any{
					"protocolVersion": version,
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "engram-stub", "version": "0.0.0"},
				},
			})
		case "notifications/initialized":
			record("notifications/initialized")
		case "tools/call":
			record("tools/call")
			var call stubToolCall
			_ = json.Unmarshal(msg.Params, &call)
			text := fmt.Sprintf("echo:%v|%v|%v", call.Arguments["action"], call.Arguments["project_path"], call.Arguments["detail"])
			switch scenario {
			case "crash":
				_, _ = os.Stderr.WriteString("stub: crashing now\n")
				return 1
			case "hang":
				// never answer: exercises the client timeout
			case "reorder":
				held = append(held, msg)
				if len(held) == 2 {
					for i := len(held) - 1; i >= 0; i-- {
						var heldCall stubToolCall
						_ = json.Unmarshal(held[i].Params, &heldCall)
						write(stubResult(held[i], fmt.Sprintf("echo:%v", heldCall.Arguments["detail"]), false))
					}
					held = nil
				}
			case "big":
				write(stubResult(msg, strings.Repeat("x", 70000), false))
			case "toobig":
				write(stubResult(msg, strings.Repeat("y", 200000), false))
			case "toolerror":
				write(stubResult(msg, "boom: invariant violated", true))
			case "chatty":
				// A server notification (no id) must be ignored, and a
				// server-initiated request must be answered -32601.
				write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "notifications/message",
					"params":  map[string]any{"level": "info", "data": "hello"},
				})
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      4242,
					"method":  "sampling/createMessage",
					"params":  map[string]any{},
				})
				write(stubResult(msg, text, false))
			default:
				write(stubResult(msg, text, false))
			}
		default:
			record("unexpected method=%s", msg.Method)
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(msg.ID),
				"error":   map[string]any{"code": -32601, "message": "Method not found"},
			})
		}
	}
	return 0
}

func stubResult(req stubRequest, text string, isError bool) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(req.ID),
		"result": map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isError,
		},
	}
}

// stubHarness owns one fake backend binary plus the files it reports into.
type stubHarness struct {
	bin        string
	pidFile    string
	grandFile  string
	recordFile string

	mu       sync.Mutex
	scenario string
	spawned  [][]string
	engines  []*engine
	// grandchild makes the stub spawn a helper in its own process group, so a
	// teardown can be shown to kill the whole group. Off by default: a test
	// that does not assert on it must not leave a helper behind.
	grandchild bool
}

// withGrandchild enables the stub's helper process for this harness.
func (h *stubHarness) withGrandchild() *stubHarness {
	h.mu.Lock()
	h.grandchild = true
	h.mu.Unlock()
	return h
}

func newStubHarness(t *testing.T, scenario string) *stubHarness {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "engram")
	// The seam replaces the real command, so the file only has to be an
	// executable regular file for resolveBinary to accept it.
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 127\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := &stubHarness{
		bin:        bin,
		pidFile:    filepath.Join(dir, "stub.pid"),
		grandFile:  filepath.Join(dir, "grandchild.pid"),
		recordFile: filepath.Join(dir, "record.log"),
		scenario:   scenario,
	}
	t.Cleanup(h.stopAll)
	return h
}

// stopAll tears every engine down and removes the stub's grandchildren, so a
// failing test never leaves a process behind.
func (h *stubHarness) stopAll() {
	h.mu.Lock()
	engines := append([]*engine(nil), h.engines...)
	h.mu.Unlock()
	for _, rt := range engines {
		rt.shutdown()
	}
	// Safety net: whatever the test did, no helper outlives it.
	for _, path := range []string{h.pidFile, h.grandFile} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func (h *stubHarness) setScenario(scenario string) {
	h.mu.Lock()
	h.scenario = scenario
	h.mu.Unlock()
}

// command is the subprocess seam: it records the argv the client asked for and
// re-executes this test binary as the stub server instead.
func (h *stubHarness) command(name string, args ...string) *exec.Cmd {
	h.mu.Lock()
	scenario := h.scenario
	grandchild := h.grandchild
	h.spawned = append(h.spawned, append([]string{name}, args...))
	h.mu.Unlock()

	argv := append([]string{"-test.run=^" + stubTestName + "$"}, args...)
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Env = append(os.Environ(),
		envStubWant+"=1",
		envStubScenario+"="+scenario,
		envStubPidFile+"="+h.pidFile,
		envStubRecord+"="+h.recordFile,
	)
	if grandchild {
		cmd.Env = append(cmd.Env, envStubGrandchild+"="+h.grandFile)
	}
	return cmd
}

// engine builds an extension engine wired to the stub backend.
func (h *stubHarness) engine(role roleSnapshot) *engine {
	rt := newEngine(role, []string{h.bin})
	rt.command = h.command
	h.mu.Lock()
	h.engines = append(h.engines, rt)
	h.mu.Unlock()
	return rt
}

func (h *stubHarness) spawns() [][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][]string(nil), h.spawned...)
}

func (h *stubHarness) records(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(h.recordFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func (h *stubHarness) readPid(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("stub pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("stub pid file %s: %v", path, err)
	}
	return pid
}

var writableRole = roleSnapshot{DispatchRole: "worker"}

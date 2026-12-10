package toolloopguard

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func clearLoopEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"PIG_TOOL_LOOP_GUARD",
		"PIG_TOOL_LOOP_EXACT_LIMIT",
		"PIG_TOOL_LOOP_WINDOW_SIZE",
		"PIG_TOOL_LOOP_WINDOW_LIMIT",
		"PIG_TOOL_LOOP_SKELETON_WINDOW",
		"PIG_TOOL_LOOP_SKELETON_LIMIT",
	} {
		t.Setenv(k, "")
	}
}

func assertBlocked(t *testing.T, res any, err error, wantBlocked bool, wantSubstr string) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !wantBlocked {
		if res != nil {
			t.Fatalf("expected allow (nil), got %#v", res)
		}
		return
	}
	m, ok := res.(map[string]any)
	if !ok || m["block"] != true {
		t.Fatalf("expected block=true map, got %#v", res)
	}
	reason, _ := m["reason"].(string)
	if !strings.Contains(reason, "[tool-loop-guard]") || !strings.Contains(reason, wantSubstr) {
		t.Fatalf("unexpected block reason %q (want substring %q)", reason, wantSubstr)
	}
}

func TestDetector1_ConsecutiveExactBypassAndExemption(t *testing.T) {
	clearLoopEnv(t)
	g := newLoopGuard()

	for i := 0; i < 5; i++ {
		res, err := g.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "ask_user_question",
			"input":    map[string]any{"question": "same?"},
		})
		assertBlocked(t, res, err, false, "")
	}

	t.Setenv("PIG_TOOL_LOOP_GUARD", "off")
	for i := 0; i < 4; i++ {
		res, err := g.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "ls",
			"input":    map[string]any{"path": "."},
		})
		assertBlocked(t, res, err, false, "")
	}

	t.Setenv("PIG_TOOL_LOOP_GUARD", "")
	res, err := g.handleToolCall(sdk.Context{}, map[string]any{
		"toolName": "grep",
		"input":    `{"pattern":"foo","path":"pkg"}`,
	})
	assertBlocked(t, res, err, false, "")
	res, err = g.handleToolCall(sdk.Context{}, map[string]any{
		"toolName": "grep",
		"args":     json.RawMessage(`{"path":"pkg","pattern":"foo"}`),
	})
	assertBlocked(t, res, err, false, "")
	res, err = g.handleToolCall(sdk.Context{}, map[string]any{
		"toolName":   "grep",
		"parameters": []byte(`{"pattern": "foo", "path": "pkg"}`),
	})
	assertBlocked(t, res, err, true, "连续精确复读")

	t.Setenv("PIG_TOOL_LOOP_EXACT_LIMIT", "4")
	g2 := newLoopGuard()
	for i := 1; i <= 4; i++ {
		res, err = g2.handleToolCall(sdk.Context{}, map[string]any{"toolName": "ls"})
		assertBlocked(t, res, err, i == 4, "阈值 4")
	}
}

func TestDetector2_WindowPingPongAndMutationEpoch(t *testing.T) {
	clearLoopEnv(t)
	g := newLoopGuard()

	// Paginated reads on the same file with distinct offsets must never trigger.
	for page := 0; page < 8; page++ {
		res, err := g.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "read",
			"input":    map[string]any{"path": "main.go", "offset": page*50 + 1, "limit": 50},
		})
		assertBlocked(t, res, err, false, "")
	}

	// Read -> distinct deterministic writes -> re-read same file + codegraph read-only must never trigger.
	writes := []struct {
		tool  string
		input map[string]any
	}{
		{"edit", map[string]any{"path": "a.go", "old": "1", "new": "2"}},
		{"apply_patch", map[string]any{"patch": "@@ -1 +1 @@\n-2\n+3"}},
		{"notebook_edit", map[string]any{"path": "n.ipynb", "cell": 1}},
		{"write", map[string]any{"path": "src/out.go", "content": "package src"}},
	}
	for _, w := range writes {
		res, err := g.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "read",
			"input":    map[string]any{"path": "a.go"},
		})
		assertBlocked(t, res, err, false, "")
		res, err = g.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "codegraph",
			"input":    map[string]any{"action": "callers", "name": "Foo"},
		})
		assertBlocked(t, res, err, false, "")
		res, err = g.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": w.tool,
			"input":    w.input,
		})
		assertBlocked(t, res, err, false, "")
	}

	// Repeating the exact same deterministic write must not advance mutationEpoch.
	gSameWrite := newLoopGuard()
	sameEdit := map[string]any{"path": "a.go", "old": "x", "new": "y"}
	for i := 0; i < 3; i++ {
		res, err := gSameWrite.handleToolCall(sdk.Context{}, map[string]any{"toolName": "edit", "input": sameEdit})
		assertBlocked(t, res, err, false, "")
		res, err = gSameWrite.handleToolCall(sdk.Context{}, map[string]any{"toolName": "read", "input": map[string]any{"path": "a.go"}})
		assertBlocked(t, res, err, false, "")
	}
	res, err := gSameWrite.handleToolCall(sdk.Context{}, map[string]any{"toolName": "edit", "input": sameEdit})
	assertBlocked(t, res, err, true, "滑窗周期/乒乓复读")

	// Pure read-only ping-pong A-B-A-B and read(A)-bash(test)-read(A) without file write must block on 4th hit.
	gPing := newLoopGuard()
	for i := 0; i < 3; i++ {
		res, err := gPing.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "read",
			"input":    map[string]any{"path": "a.go"},
		})
		assertBlocked(t, res, err, false, "")
		res, err = gPing.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "bash",
			"input":    map[string]any{"command": "go test ./..."},
		})
		assertBlocked(t, res, err, false, "")
	}
	res, err = gPing.handleToolCall(sdk.Context{}, map[string]any{
		"toolName": "read",
		"input":    map[string]any{"path": "a.go"},
	})
	assertBlocked(t, res, err, true, "滑窗周期/乒乓复读")
}

func TestDetector3_SkeletonIncrementingScriptsAndSourceSafety(t *testing.T) {
	clearLoopEnv(t)
	g := newLoopGuard()

	// Normal source files part1.go..part8.go across read/edit/write must never trigger Detector 3.
	for i := 1; i <= 8; i++ {
		p := fmt.Sprintf("pkg/part%d.go", i)
		for _, call := range []map[string]any{
			{"toolName": "read", "input": map[string]any{"path": p}},
			{"toolName": "edit", "input": map[string]any{"path": p, "old": "a", "new": fmt.Sprintf("b%d", i)}},
			{"toolName": "write", "input": map[string]any{"path": p, "content": fmt.Sprintf("package pkg // %d", i)}},
		} {
			res, err := g.handleToolCall(sdk.Context{}, call)
			assertBlocked(t, res, err, false, "")
		}
	}

	// Short plain bash commands (< 24 chars without <TMPFILE>) must not trigger Detector 3.
	gShort := newLoopGuard()
	for i := 1; i <= 7; i++ {
		res, err := gShort.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "bash",
			"input":    map[string]any{"command": fmt.Sprintf("echo %d", i)},
		})
		assertBlocked(t, res, err, false, "")
	}

	// Incrementing debug filenames (dbg251.mjs..dbg256.mjs) in bash must block on 6th call.
	gBash := newLoopGuard()
	for i := 251; i <= 256; i++ {
		res, err := gBash.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "bash",
			"input":    map[string]any{"command": fmt.Sprintf("node   dbg%d.mjs", i)},
		})
		assertBlocked(t, res, err, i == 256, "骨架归一化递增脚本复读")
	}

	// Incrementing /tmp write + codemode with hex/int variations must block on 6th occurrence.
	gTmpWrite := newLoopGuard()
	for i := 1; i <= 6; i++ {
		res, err := gTmpWrite.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "write",
			"input": map[string]any{
				"path":    fmt.Sprintf("/tmp/probe_%d.py", i),
				"content": fmt.Sprintf("commit = '%07x'\nprint(%d)\n", 0xabcde0+i, i),
			},
		})
		assertBlocked(t, res, err, i == 6, "骨架归一化递增脚本复读")
	}

	gCodemode := newLoopGuard()
	for i := 1; i <= 6; i++ {
		res, err := gCodemode.handleToolCall(sdk.Context{}, map[string]any{
			"toolName": "codemode",
			"input":    map[string]any{"code": fmt.Sprintf("const items = await tools.grep({ pattern: 'item', limit: %d }); return items;", i*10)},
		})
		assertBlocked(t, res, err, i == 6, "骨架归一化递增脚本复读")
	}
}

type sdkFrames struct{ conn net.Conn }

func (f sdkFrames) Encode(v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	hdr := make([]byte, 4, 4+len(body))
	binary.BigEndian.PutUint32(hdr, uint32(len(body)))
	_, err = f.conn.Write(append(hdr, body...))
	return err
}

func (f sdkFrames) Decode(v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(f.conn, hdr[:]); err != nil {
		return err
	}
	body := make([]byte, binary.BigEndian.Uint32(hdr[:]))
	if _, err := io.ReadFull(f.conn, body); err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

func TestSessionEvictionAndSDKWireLifecycleReset(t *testing.T) {
	clearLoopEnv(t)
	g := newLoopGuard()
	for i := 0; i < maxActiveSessions+10; i++ {
		sid := fmt.Sprintf("sess-%03d", i)
		_, _ = g.handleToolCall(sdk.Context{}, map[string]any{
			"sessionId": sid,
			"toolName":  "ls",
		})
	}
	if len(g.sessions) != maxActiveSessions {
		t.Fatalf("expected session cap %d, got %d", maxActiveSessions, len(g.sessions))
	}
	if _, exists := g.sessions["sess-000"]; exists {
		t.Fatalf("expected oldest session sess-000 to be evicted")
	}

	host, child := net.Pipe()
	defer host.Close()
	ext := Extension()
	go func() { _ = ext.RunWithConn(child) }()
	_ = host.SetDeadline(time.Now().Add(5 * time.Second))
	enc, dec := sdkFrames{host}, sdkFrames{host}

	var regFrame map[string]any
	if err := dec.Decode(&regFrame); err != nil {
		t.Fatal(err)
	}
	reg := regFrame["register"].(map[string]any)
	if reg["name"] != "tool-loop-guard" {
		t.Fatalf("unexpected extension name: %v", reg["name"])
	}
	handlers := reg["handlers"].([]any)
	handlerIDs := make(map[string]int, len(handlers))
	for _, rawH := range handlers {
		hm := rawH.(map[string]any)
		ev := hm["event"].(string)
		handlerIDs[ev] = int(hm["handler_id"].(float64))
	}
	wantEvents := []string{
		sdk.EventSessionStart,
		sdk.EventSessionBeforeSwitch,
		sdk.EventSessionBeforeFork,
		sdk.EventSessionBeforeTree,
		sdk.EventBeforeAgentStart,
		sdk.EventUIPromptStart,
		sdk.EventToolCall,
	}
	if len(handlerIDs) != len(wantEvents) {
		t.Fatalf("expected %d registered events, got %v", len(wantEvents), handlerIDs)
	}
	for _, ev := range wantEvents {
		if handlerIDs[ev] == 0 {
			t.Fatalf("missing handler for %q", ev)
		}
	}

	if err := enc.Encode(map[string]any{
		"type":  "ready",
		"ready": map[string]any{"cwd": "/tmp", "mode": "rpc", "sessionId": "wire-sess-1"},
	}); err != nil {
		t.Fatal(err)
	}

	sendEvent := func(reqID, event string, payload map[string]any) map[string]any {
		t.Helper()
		err := enc.Encode(map[string]any{
			"type": "request",
			"id":   reqID,
			"request": map[string]any{
				"method":     "event",
				"event":      event,
				"handler_id": handlerIDs[event],
				"args":       payload,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		for {
			var respFrame map[string]any
			if err := dec.Decode(&respFrame); err != nil {
				t.Fatal(err)
			}
			if respFrame["type"] != "response" || respFrame["id"] != reqID {
				continue
			}
			resp := respFrame["response"].(map[string]any)
			if resp["error"] != nil {
				t.Fatalf("event %s returned error: %v", event, resp["error"])
			}
			res, _ := resp["result"].(map[string]any)
			return res
		}
	}

	callPayload := map[string]any{"toolName": "ls", "input": map[string]any{"path": "."}}
	for i := 1; i <= 2; i++ {
		res := sendEvent(fmt.Sprintf("tc-%d", i), sdk.EventToolCall, callPayload)
		if res["_pigToolCallResult"] != nil {
			t.Fatalf("call %d unexpectedly blocked: %v", i, res)
		}
	}

	// New turn before_agent_start resets state without altering prompt options.
	resetRes := sendEvent("rst-1", sdk.EventBeforeAgentStart, map[string]any{
		"prompt":              "next turn",
		"systemPromptOptions": map[string]any{},
	})
	if resetRes["_pigPromptResult"] != nil {
		t.Fatalf("expected nil _pigPromptResult, got %v", resetRes)
	}

	// After reset, 2 more identical calls are allowed and the 3rd blocks.
	for i := 3; i <= 5; i++ {
		res := sendEvent(fmt.Sprintf("tc-%d", i), sdk.EventToolCall, callPayload)
		got := res["_pigToolCallResult"]
		if i < 5 && got != nil {
			t.Fatalf("post-reset call %d unexpectedly blocked: %v", i, got)
		}
		if i == 5 {
			bm, _ := got.(map[string]any)
			if bm == nil || bm["block"] != true {
				t.Fatalf("expected 3rd post-reset call to block, got %v", res)
			}
		}
	}
}

func TestConcurrentSessionsRaceSafe(t *testing.T) {
	clearLoopEnv(t)
	g := newLoopGuard()
	var wg sync.WaitGroup
	for worker := 0; worker < 12; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sfile := fmt.Sprintf("/tmp/sess-%d.jsonl", id%4)
			for step := 0; step < 30; step++ {
				if step%10 == 0 {
					_, _ = g.handleReset(sdk.Context{}, map[string]any{"sessionFile": sfile})
				}
				_, _ = g.handleToolCall(sdk.Context{}, map[string]any{
					"sessionFile": sfile,
					"toolName":    "bash",
					"input":       map[string]any{"command": fmt.Sprintf("node dbg%d.mjs", step)},
				})
			}
		}(worker)
	}
	wg.Wait()
}

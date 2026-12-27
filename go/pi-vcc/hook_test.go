package pivcc

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

func TestSoftCompact_Decisions(t *testing.T) {
	settings := DefaultSettings()
	for _, tc := range []struct{ window, cap int }{{128000, 89600}, {200000, 140000}, {1000000, 300000}} {
		d := EvaluateSoftCompact(SoftCompactEvalInput{Settings: settings, ContextWindow: tc.window, ContextTokens: tc.cap + 1, HasTokens: true, StopReason: "stop", LiveMessages: 4})
		if d.SoftCap != tc.cap || !d.Trigger {
			t.Fatalf("window %d: %+v", tc.window, d)
		}
	}
	base := SoftCompactEvalInput{Settings: settings, ContextWindow: 200000, ContextTokens: 150000, HasTokens: true, StopReason: "length", LiveMessages: 4, LeafID: "leaf"}
	cases := []struct {
		name   string
		change func(*SoftCompactEvalInput)
	}{
		{"disabled", func(i *SoftCompactEvalInput) { i.Settings.SoftCompactEnabled = false }},
		{"override-disabled", func(i *SoftCompactEvalInput) { i.Settings.OverrideDefaultCompaction = false }},
		{"provider-skipped", func(i *SoftCompactEvalInput) {
			i.Provider = "Skipped"
			i.Settings.SkipForProviders = []string{"skipped"}
		}},
		{"unknown-window", func(i *SoftCompactEvalInput) { i.ContextWindow = 0 }},
		{"unknown-usage", func(i *SoftCompactEvalInput) { i.HasTokens = false; i.State.awaitingPostUsage = true }},
		{"zero-usage", func(i *SoftCompactEvalInput) { i.ContextTokens = 0 }},
		{"toolUse", func(i *SoftCompactEvalInput) { i.StopReason = "toolUse" }},
		{"error", func(i *SoftCompactEvalInput) { i.StopReason = "error" }},
		{"aborted", func(i *SoftCompactEvalInput) { i.StopReason = "aborted" }},
		{"empty-stop", func(i *SoftCompactEvalInput) { i.StopReason = "" }},
		{"host-hard-line", func(i *SoftCompactEvalInput) { i.ContextTokens = 183617 }},
		{"configured-reserve", func(i *SoftCompactEvalInput) { i.HostReserveTokens = 60000 }},
		{"soft-equality", func(i *SoftCompactEvalInput) { i.ContextTokens = 140000 }},
		{"structural-floor", func(i *SoftCompactEvalInput) { i.SystemTokens = 114000 }},
		{"floor-at-hard-line", func(i *SoftCompactEvalInput) { i.SystemTokens = 150000 }},
		{"dynamic-floor", func(i *SoftCompactEvalInput) { i.State.dynamicFloorTokens = 155000 }},
		{"same-leaf", func(i *SoftCompactEvalInput) {
			i.State.lastCompactedLeafID = "leaf"
			i.CompactedLeafInBranch = true
		}},
		{"cancel-backoff", func(i *SoftCompactEvalInput) { i.State.lastCancelledTokens = 140000 }},
		{"too-few-live", func(i *SoftCompactEvalInput) { i.LiveMessages = 3 }},
		{"inflight", func(i *SoftCompactEvalInput) { i.State.inFlight = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			i := base
			tc.change(&i)
			d := EvaluateSoftCompact(i)
			if d.Trigger {
				t.Fatalf("guard did not veto: %+v", d)
			}
			if !i.HasTokens && !d.State.awaitingPostUsage {
				t.Fatal("nil usage consumed post-compaction flag")
			}
		})
	}
	base.State.awaitingPostUsage = true
	d := EvaluateSoftCompact(base)
	if d.Trigger || d.State.awaitingPostUsage || d.State.dynamicFloorTokens != 175000 {
		t.Fatalf("post usage: %+v", d)
	}
	base.State = d.State
	base.ContextTokens = 175001
	if !EvaluateSoftCompact(base).Trigger {
		t.Fatal("growth above dynamic floor never retriggers")
	}
	base.ContextTokens = 130000
	base.State = sessionSoftCompactState{awaitingPostUsage: true}
	d = EvaluateSoftCompact(base)
	if d.State.awaitingPostUsage || d.State.dynamicFloorTokens != 0 {
		t.Fatalf("low post usage: %+v", d)
	}
	parsed := mergeSettings(settings, map[string]any{"softCompactEnabled": false, "softCompactRatio": 99.0, "softCompactMaxTokens": 1e100})
	if parsed.SoftCompactEnabled || parsed.SoftCompactRatio != .95 || parsed.SoftCompactMaxTokens != 2000000 {
		t.Fatalf("settings clamps: %+v", parsed)
	}
	parsed = mergeSettings(settings, map[string]any{"softCompactEnabled": "on", "softCompactRatio": .01, "softCompactMaxTokens": 1.0})
	if !parsed.SoftCompactEnabled || parsed.SoftCompactRatio != .25 || parsed.SoftCompactMaxTokens != 32000 {
		t.Fatalf("settings low clamps: %+v", parsed)
	}
}

func TestSoftCompact_ModelReserveOverride(t *testing.T) {
	h := newHost(t, func(ext *sdk.Extension) {
		ext.OnEvent("reserve_probe", func(ctx sdk.Context, _ map[string]any) (any, error) {
			reserve := hostReserveOf(ctx)
			d := EvaluateSoftCompact(SoftCompactEvalInput{Settings: DefaultSettings(), ContextWindow: 200000, ContextTokens: 150000, HasTokens: true, StopReason: "stop", LiveMessages: 4, HostReserveTokens: reserve})
			return map[string]any{"reserve": reserve, "hardCap": 200000 - reserve, "trigger": d.Trigger}, nil
		})
	})
	h.setModel("anthropic", "claude-opus")
	for _, tc := range []struct {
		name     string
		global   any
		override map[string]any
		reserve  int
		trigger  bool
	}{
		{name: "model-override", global: 16384, override: map[string]any{"anthropic/claude-opus": map[string]any{"reserveTokens": 120000}}, reserve: 120000},
		{name: "other-model-falls-back", global: 20000, override: map[string]any{"anthropic/other": map[string]any{"reserveTokens": 120000}}, reserve: 20000, trigger: true},
		{name: "fractional-override-falls-back", global: 16384, override: map[string]any{"anthropic/claude-opus": map[string]any{"reserveTokens": 120000.5}}, reserve: 16384, trigger: true},
		{name: "default", global: 0, reserve: DefaultHostReserveTokens, trigger: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.send(map[string]any{"type": "notify", "notify": map[string]any{"method": "state_update", "args": map[string]any{"state": map[string]any{"settings": map[string]any{"compaction": map[string]any{"reserveTokens": tc.global, "modelOverrides": tc.override}}}}}})
			r := h.event("reserve_probe", map[string]any{})
			if r["error"] != nil {
				t.Fatal(r["error"])
			}
			result, _ := r["result"].(map[string]any)
			if result["reserve"] != float64(tc.reserve) || result["hardCap"] != float64(200000-tc.reserve) || result["trigger"] != tc.trigger {
				t.Fatalf("reserve/hardCap/trigger: %v, want %d/%d/%v", result, tc.reserve, 200000-tc.reserve, tc.trigger)
			}
		})
	}
}

func TestSoftCompact_PostUsageGenerationRegression(t *testing.T) {
	base := SoftCompactEvalInput{Settings: DefaultSettings(), ContextWindow: 200000, ContextTokens: 150000, HasTokens: true, StopReason: "stop", LiveMessages: 8, LeafID: "branch-B"}
	t.Run("tree-switch", func(t *testing.T) {
		input := base
		input.State = sessionSoftCompactState{awaitingPostUsage: true, dynamicFloorTokens: 175000, lastCancelledTokens: 180000, lastCompactedLeafID: "branch-A"}
		d := EvaluateSoftCompact(input)
		if !d.Trigger || d.State.awaitingPostUsage || d.State.dynamicFloorTokens != 0 || d.State.lastCancelledTokens != 0 {
			t.Fatalf("branch B inherited branch A observation/backoff: %+v", d)
		}
	})
	t.Run("cancelled-tree-switch", func(t *testing.T) {
		input := base
		input.LeafID = "leaf-B"
		input.CancelledLeafInBranch = false
		input.State = sessionSoftCompactState{awaitingPostUsage: false, dynamicFloorTokens: 0, lastCancelledTokens: 180000, lastCancelledLeafID: "leaf-A"}
		d := EvaluateSoftCompact(input)
		if !d.Trigger || d.State.lastCancelledTokens != 0 || d.State.lastCancelledLeafID != "" {
			t.Fatalf("branch B inherited branch A cancellation: %+v", d)
		}
	})
	t.Run("observed-tree-switch", func(t *testing.T) {
		input := base
		input.ContextTokens, input.LeafID = 160000, "leaf-B"
		input.CompactedLeafInBranch = false
		input.State = sessionSoftCompactState{awaitingPostUsage: false, dynamicFloorTokens: 175000, lastCompactedLeafID: "compact-A"}
		d := EvaluateSoftCompact(input)
		if !d.Trigger || d.State.dynamicFloorTokens != 0 || d.State.lastCompactedLeafID != "" {
			t.Fatalf("branch B inherited branch A landed observation: %+v", d)
		}
	})
	t.Run("low-post-usage", func(t *testing.T) {
		input := base
		input.ContextTokens = 90000
		input.State = sessionSoftCompactState{awaitingPostUsage: true, dynamicFloorTokens: 175000}
		d := EvaluateSoftCompact(input)
		if d.Trigger || d.State.awaitingPostUsage || d.State.dynamicFloorTokens != 0 {
			t.Fatalf("low usage kept old floor: %+v", d)
		}
		input.State, input.ContextTokens = d.State, 150000
		if d = EvaluateSoftCompact(input); !d.Trigger {
			t.Fatalf("growth after low post usage suppressed: %+v", d)
		}
	})
}

func TestSoftCompact_Events(t *testing.T) {
	h := newHost(t)
	entries := []json.RawMessage{}
	parent := ""
	for _, e := range transcript(3) {
		e["parentId"] = parent
		parent = e["id"].(string)
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, b)
	}
	h.setSession("", entries)
	pushHostState(h, "soft-session", "", 0, "")
	h.mu.Lock()
	h.contextUsage = &sdk.ContextUsage{Tokens: intPtr(150000), ContextWindow: 200000}
	var firstLeaf struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(entries[len(entries)-1], &firstLeaf); err != nil {
		t.Fatal(err)
	}
	h.leafID = firstLeaf.ID
	h.mu.Unlock()
	turn := func(stop string) {
		t.Helper()
		r := h.event(sdk.EventTurnEnd, map[string]any{"message": map[string]any{"stopReason": stop, "content": "done："}})
		if r["error"] != nil {
			t.Fatalf("turn error: %v", r["error"])
		}
	}
	settle := func() {
		t.Helper()
		r := h.event(sdk.EventAgentSettled, map[string]any{})
		if r["error"] != nil {
			t.Fatalf("settled error: %v", r["error"])
		}
	}
	for _, stop := range []string{"toolUse", "error", "aborted"} {
		turn(stop)
		settle()
		if len(h.callsOf("compact")) != 0 {
			t.Fatalf("compact on %s", stop)
		}
	}
	turn("stop")
	if len(h.callsOf("compact")) != 0 {
		t.Fatal("turn_end started compaction")
	}
	settle()
	if len(h.callsOf("compact")) != 0 {
		t.Fatal("busy agent compacted")
	}
	h.mu.Lock()
	h.idle = true
	h.pendingMessages = true
	h.mu.Unlock()
	settle()
	if len(h.callsOf("compact")) != 0 {
		t.Fatal("queued messages compacted")
	}
	h.mu.Lock()
	h.pendingMessages = false
	h.mu.Unlock()
	state := extStateOf(h.ext)
	state.mu.Lock()
	state.softFor("id:soft-session").dynamicFloorTokens = 175000
	state.softFor("id:soft-session").lastCancelledTokens = 180000
	state.softFor("id:soft-session").lastCancelledLeafID = "cancelled-before"
	state.mu.Unlock()
	settle()
	h.waitForCalls("compact", 1)
	waitComplete := func() {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			state.mu.Lock()
			busy := state.softFor("id:soft-session").inFlight
			state.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("compact callback did not finish")
	}
	waitComplete()
	state.mu.Lock()
	completed := *state.softFor("id:soft-session")
	state.mu.Unlock()
	if completed.lastCancelledTokens != 0 || completed.lastCancelledLeafID != "" || completed.dynamicFloorTokens != 0 || !completed.awaitingPostUsage {
		t.Fatalf("successful callback retained old generation: %+v", completed)
	}
	if len(h.callsOf("compact")) != 1 {
		t.Fatal("not exactly one compact")
	}
	h.event(sdk.EventSessionCompact, map[string]any{})
	turn("stop")
	settle()
	state.mu.Lock()
	floor := state.softFor("id:soft-session").dynamicFloorTokens
	state.mu.Unlock()
	if floor != 175000 || len(h.callsOf("compact")) != 1 {
		t.Fatalf("post compact reentry: floor=%d calls=%d", floor, len(h.callsOf("compact")))
	}
	h.mu.Lock()
	h.contextUsage = &sdk.ContextUsage{ContextWindow: 200000}
	h.mu.Unlock()
	turn("stop")
	settle()
	if len(h.callsOf("compact")) != 1 {
		t.Fatal("nil usage compacted")
	}
	// The cancellation leaf must exist on the host's branch, as in a real session.
	entry, err := json.Marshal(map[string]any{"type": "message", "id": "leaf-2", "parentId": firstLeaf.ID, "message": map[string]any{"role": "assistant", "content": "done"}})
	if err != nil {
		t.Fatal(err)
	}
	h.setSession("", append(entries, entry))
	h.send(map[string]any{"type": "notify", "notify": map[string]any{"method": "state_update", "args": map[string]any{"state": map[string]any{
		"session": map[string]any{"sessionId": "soft-session", "leafId": "leaf-2", "entriesAppended": []json.RawMessage{entry}, "entryCount": len(entries) + 1},
	}}}})
	h.mu.Lock()
	h.contextUsage = &sdk.ContextUsage{Tokens: intPtr(180000), ContextWindow: 200000}
	h.leafID = "leaf-2"
	h.compactError = "Compaction cancelled"
	h.mu.Unlock()
	turn("length")
	settle()
	h.waitForCalls("compact", 2)
	waitComplete()
	state.mu.Lock()
	cancelled := *state.softFor("id:soft-session")
	state.mu.Unlock()
	if cancelled.lastCancelledTokens != 180000 || cancelled.lastCancelledLeafID != "leaf-2" {
		t.Fatalf("error channel did not set branch backoff: %+v", cancelled)
	}
	turn("stop")
	settle()
	if len(h.callsOf("compact")) != 2 {
		t.Fatal("cancelled compact retried without growth")
	}
	if r := h.event(sdk.EventSessionCompactFailed, map[string]any{"error": "Compaction cancelled"}); r["error"] != nil {
		t.Fatal(r["error"])
	}
	state.mu.Lock()
	soft := *state.softFor("id:soft-session")
	state.mu.Unlock()
	if soft.inFlight || soft.pending || soft.lastCancelledTokens != 180000 || soft.lastCancelledLeafID != "leaf-2" {
		t.Fatalf("failed lifecycle: %+v", soft)
	}
	// A successful manual compact must discard both kinds of old backoff.
	if r := h.event(sdk.EventSessionCompact, map[string]any{}); r["error"] != nil {
		t.Fatal(r["error"])
	}
	state.mu.Lock()
	soft = *state.softFor("id:soft-session")
	state.mu.Unlock()
	if soft.lastCancelledTokens != 0 || soft.lastCancelledLeafID != "" || soft.dynamicFloorTokens != 0 || !soft.awaitingPostUsage {
		t.Fatalf("successful event retained old generation: %+v", soft)
	}
	h.mu.Lock()
	h.compactError = ""
	h.contextUsage = &sdk.ContextUsage{Tokens: intPtr(90000), ContextWindow: 200000}
	h.mu.Unlock()
	turn("stop")
	if len(h.callsOf("compact")) != 2 {
		t.Fatal("low post-compaction usage compacted")
	}
	h.mu.Lock()
	h.contextUsage = &sdk.ContextUsage{Tokens: intPtr(140001), ContextWindow: 200000}
	h.leafID = "leaf-3"
	h.mu.Unlock()
	turn("stop")
	settle()
	h.waitForCalls("compact", 3)
	waitComplete()
	if len(h.callsOf("compact")) != 3 {
		t.Fatal("failure -> success -> softCap+1 did not compact exactly once")
	}
}

func TestRareCues_FirewallAndTail(t *testing.T) {
	good := []string{"beforecompact.go", "--no-cache", "v0.4.0", "dynamicFloorTokens", "snake_case", "PascalCase"}
	// Synthetic tokens are assembled without weakening the runtime samples.
	// Each would match a path/flag/code-symbol candidate WITHOUT the firewall.
	bad := []string{"sk-" + "SecretValue.go", "ghp_SyntheticKey", "github_pat_SyntheticKey", "AKIASyntheticKey", "AIzaSyntheticKey", "xoxb-" + "SyntheticKey.go", "eyJSyntheticKey", "BearerCase", "REDACTED_case", "fake@host/path.go", "https://host/path.go", "value=/tmp/assignedCase.go", "api_key_aB2cD3eF4", "token_aB2cD3eF4", "secret_aB2cD3eF4", "passwd_aB2cD3eF4", "password_aB2cD3eF4", "credential_aB2cD3eF4", "private_key_aB2cD3eF4", "aB3dE5gH7jK9mN2pQ4sT6vW8yZ1"}
	bad = append(bad, "npm_0123456789abcdef0123456789abcdef")
	for _, token := range bad {
		t.Run(token, func(t *testing.T) {
			cues := ExtractSummaryRareCues(token + " beforecompact.go")
			if !reflect.DeepEqual(cues, []string{"beforecompact.go"}) {
				t.Fatalf("secret became candidate: %q", cues)
			}
		})
	}
	t.Run("low-entropy-directory", func(t *testing.T) {
		if cues := ExtractSummaryRareCues("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/AbCdEfGhIjKlMnOpQrStUv0123456789.json"); len(cues) != 0 {
			t.Fatalf("directory diluted unsafe basename: %q", cues)
		}
	})
	if cues := ExtractSummaryRareCues("Bearer assignedCase key = assignedCase key= assignedCase"); len(cues) != 0 {
		t.Fatalf("spaced assignment/bearer leak: %q", cues)
	}
	if cues := ExtractSummaryRareCues(strings.Join(good, " ") + " dynamicFloorTokens"); !reflect.DeepEqual(cues, good) || len(strings.Join(cues, ", ")) > 160 {
		t.Fatalf("golden cues: %q", cues)
	}
	if cues := ExtractSummaryRareCues(strings.Repeat("VeryLongCompoundSymbolForLengthBudgetTest ", 10) + strings.Join(good, " ")); len(cues) > 6 || len(strings.Join(cues, ", ")) > 160 {
		t.Fatalf("budget: %q", cues)
	}
	for _, role := range []string{"user", "assistant", "toolResult", "custom", "compactionSummary", "branchSummary", "system", "developer", "instructions", "tools"} {
		t.Run(role, func(t *testing.T) {
			m := map[string]any{"role": role, "content": "original", "summary": "original"}
			before, _ := json.Marshal(m)
			out := appendPostCompactReminder([]any{m}, "REMINDER")
			after, _ := json.Marshal(m)
			if string(before) != string(after) {
				t.Fatal("mutated original")
			}
			protected := role == "system" || role == "developer" || role == "instructions" || role == "tools"
			if protected {
				if out != nil {
					t.Fatal("protected prefix changed")
				}
				return
			}
			if len(out) != 1 {
				t.Fatal("added role")
			}
			b, _ := json.Marshal(out)
			if !strings.Contains(string(b), "REMINDER") {
				t.Fatal("tail lost reminder")
			}
		})
	}
}

func intPtr(n int) *int { return &n }

// Tests for the hook assembly in hook.go: what session_before_compact returns
// for a real session, and when it declines or cancels instead.

// hookBranch builds the branchEntries payload a session_before_compact event
// carries: three user turns' worth of live messages on one branch.
func hookBranch() []map[string]any {
	entries := transcript(3)
	// One assistant turn carries a tool call, so the summary has a file to
	// report and the stats have a tool call to count.
	entries[1]["message"].(map[string]any)["content"] = toolCallContent("call-1", "edit", map[string]any{
		"path": "/root/workspace/pi-extensions/go/pi-vcc/format.go", "content": "package pivcc",
	})
	return entries
}

// toolCallContent is an assistant message's content: one tool call.
func toolCallContent(id, name string, args map[string]any) any {
	return []any{map[string]any{"type": "toolCall", "id": id, "name": name, "arguments": args}}
}

// hookEvent is the event data a session_before_compact request carries.
func hookEvent(reason string, branchEntries []map[string]any, customInstructions string, preparation map[string]any) map[string]any {
	data := map[string]any{
		"reason":        reason,
		"branchEntries": branchEntries,
	}
	if customInstructions != "" {
		data["customInstructions"] = customInstructions
	}
	if preparation != nil {
		data["preparation"] = preparation
	}
	return data
}

// compactionOf reads the compaction a successful handler returned.
func compactionOf(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	if response["error"] != nil {
		t.Fatalf("session_before_compact failed: %#v", response["error"])
	}
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("result = %#v, want the compaction payload", response["result"])
	}
	compaction, ok := result["compaction"].(map[string]any)
	if !ok {
		t.Fatalf("result = %#v, want a compaction", result)
	}
	return compaction
}

// TestHook_SessionBeforeCompactProducesSummary is the happy path: /pi-vcc asks
// for a compaction and the hook answers with pi-vcc's summary and details.
func TestHook_SessionBeforeCompactProducesSummary(t *testing.T) {
	h := newHost(t)
	h.setState(true)
	response := h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), PiVccCompactInstruction, map[string]any{
		"previousSummary": "",
		"tokensBefore":    float64(4000),
		"fileOps": map[string]any{
			"read":    []any{"/root/workspace/pi-extensions/go/pi-vcc/format.go"},
			"written": []any{"/root/workspace/pi-extensions/go/pi-vcc/report.go"},
		},
	}))
	compaction := compactionOf(t, response)

	summary, _ := compaction["summary"].(string)
	if summary == "" {
		t.Fatal("the hook returned no summary")
	}
	if !strings.Contains(summary, "[User Messages]") {
		t.Fatalf("the summary has no user messages:\n%s", summary)
	}
	details, _ := compaction["details"].(map[string]any)
	if details["compactor"] != CompactionDetailsCompactor {
		t.Fatalf("details = %#v, want the pi-vcc stamp", details)
	}
	if details["version"] != float64(CompactionDetailsVersion) {
		t.Fatalf("details.version = %v, want %d", details["version"], CompactionDetailsVersion)
	}
	if details["sourceMessageCount"] == nil {
		t.Fatalf("details = %#v, want sourceMessageCount", details)
	}
	// The kept tail's first entry id is reported so pi knows where to cut.
	if firstKept, _ := compaction["firstKeptEntryId"].(string); firstKept == "" {
		t.Fatalf("compaction = %#v, want firstKeptEntryId", compaction)
	}
	if compaction["tokensBefore"] != float64(4000) {
		t.Fatalf("tokensBefore = %v", compaction["tokensBefore"])
	}
	// The stats the /pi-vcc command's toast reads were recorded.
	state := extStateOf(h.ext)
	if _, ok := state.lastStatsRead(); !ok {
		t.Fatal("the hook recorded no stats")
	}
	if !state.getLastCompactWasPiVcc() {
		t.Fatal("the hook did not record that this was a /pi-vcc compaction")
	}
}

// TestHook_SessionBeforeCompactDeclinesWithoutOverride is the default path: a
// plain /compact is left to pi unless the settings say otherwise.
func TestHook_SessionBeforeCompactDeclinesWithoutOverride(t *testing.T) {
	h := newHost(t)
	h.setState(true)
	h.setSettings(map[string]any{"overrideDefaultCompaction": false})

	response := h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), "", nil))
	if response["error"] != nil {
		t.Fatalf("session_before_compact failed: %#v", response["error"])
	}
	if response["result"] != nil {
		t.Fatalf("result = %#v, want nil (decline to pi)", response["result"])
	}
}

// TestHook_SessionBeforeCompactHonoursOverride pins the opposite setting: with
// overrideDefaultCompaction on, a plain /compact is handled by pi-vcc too.
func TestHook_SessionBeforeCompactHonoursOverride(t *testing.T) {
	h := newHost(t)
	h.setState(true)
	h.setSettings(map[string]any{"overrideDefaultCompaction": true})

	response := h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), "", nil))
	compaction := compactionOf(t, response)
	if summary, _ := compaction["summary"].(string); summary == "" {
		t.Fatal("no summary for an overridden default compaction")
	}
}

// TestHook_SessionBeforeCompactSkipsProvider pins the provider opt-out (#27):
// a provider in skipForProviders is left to pi, while /pi-vcc still runs.
func TestHook_SessionBeforeCompactSkipsProvider(t *testing.T) {
	h := newHost(t)
	h.setState(true)
	h.setModel("github-copilot", "gpt-5")
	h.setSettings(map[string]any{"skipForProviders": []any{"GitHub-Copilot"}})

	response := h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), "", nil))
	if response["result"] != nil {
		t.Fatalf("result = %#v, want nil for a skipped provider", response["result"])
	}

	// An explicit /pi-vcc bypasses the skip.
	response = h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), PiVccCompactInstruction, nil))
	compaction := compactionOf(t, response)
	if summary, _ := compaction["summary"].(string); summary == "" {
		t.Fatal("an explicit /pi-vcc produced no summary")
	}
}

// TestHook_SessionBeforeCompactCancelsNothingToCompact pins the cancel path: a
// session with no live messages cancels the compaction and warns.
func TestHook_SessionBeforeCompactCancelsNothingToCompact(t *testing.T) {
	h := newHost(t)
	h.setState(true)

	response := h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", nil, PiVccCompactInstruction, nil))
	if response["error"] != nil {
		t.Fatalf("session_before_compact failed: %#v", response["error"])
	}
	result, _ := response["result"].(map[string]any)
	if result == nil || result["cancel"] != true {
		t.Fatalf("result = %#v, want a cancel", response["result"])
	}
	h.waitForCalls("ui.notify", 1)
	if !strings.Contains(h.notes(), "Nothing to compact") {
		t.Fatalf("notifications = %q", h.notes())
	}
}

// TestHook_SessionCompactToastPinsStats pins the /compact path's success toast:
// only a compaction the persisted entry attributes to pi-vcc notifies, and the
// recorded stats are shown.
func TestHook_SessionCompactToastPinsStats(t *testing.T) {
	h := newHost(t)
	h.setState(true)

	// First let pi-vcc compact, so the stats exist.
	h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), PiVccCompactInstruction, map[string]any{
		"tokensBefore": float64(4000),
	}))
	state := extStateOf(h.ext)
	state.setLastCompactWasPiVcc(false) // /compact, not /pi-vcc

	// fromExtension without a pi-vcc compaction entry: nothing happens.
	h.event(sdk.EventSessionCompact, map[string]any{"fromExtension": true, "reason": "manual"})
	if len(h.callsOf("ui.notify")) != 0 {
		t.Fatalf("notifications = %q, want none", h.notes())
	}

	// With the pi-vcc stamp on the compaction entry, the toast fires.
	h.event(sdk.EventSessionCompact, map[string]any{
		"fromExtension": true,
		"reason":        "manual",
		"compactionEntry": map[string]any{
			"details": map[string]any{"compactor": CompactionDetailsCompactor},
		},
	})
	h.waitForCalls("ui.notify", 1)
	if !strings.Contains(h.notes(), "pi-vcc: kept") {
		t.Fatalf("notifications = %q, want the compaction stats toast", h.notes())
	}

	// Not from an extension at all: no toast.
	before := len(h.callsOf("ui.notify"))
	h.event(sdk.EventSessionCompact, map[string]any{"reason": "manual"})
	if len(h.callsOf("ui.notify")) != before {
		t.Fatalf("notifications = %q, want no new toast", h.notes())
	}
}

// TestHook_SessionCompactSendsPendingFollowUp pins the follow-up prompt a
// compaction request carries: it is sent once the compaction lands.
func TestHook_SessionCompactSendsPendingFollowUp(t *testing.T) {
	h := newHost(t)
	h.setState(true)

	// A plain /compact with a prompt argument: pi-vcc takes it over (the
	// default settings override the core compaction) and records the prompt.
	h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), "keep:2 now run the tests", map[string]any{
		"tokensBefore": float64(4000),
	}))
	state := extStateOf(h.ext)
	if prompt, ok := state.takePendingFollowUp(); !ok || prompt != "now run the tests" {
		t.Fatalf("pending follow-up = %q (ok=%v), want the prompt argument", prompt, ok)
	}
	// Re-arm: the take above consumed the prompt the first compaction recorded,
	// so a second compaction request puts it back.
	h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", hookBranch(), "keep:2 now run the tests", map[string]any{
		"tokensBefore": float64(4000),
	}))

	h.event(sdk.EventSessionCompact, map[string]any{
		"fromExtension": true,
		"reason":        "manual",
		"compactionEntry": map[string]any{
			"details": map[string]any{"compactor": CompactionDetailsCompactor},
		},
	})
	h.waitForCalls("sendUserMessage", 1)
	sends := h.callsOf("sendUserMessage")
	content, _ := sends[0].Args["content"].(string)
	if content != "now run the tests" {
		t.Fatalf("follow-up = %q, want the prompt argument", content)
	}
	// The pending prompt is consumed, not repeated.
	if _, ok := state.takePendingFollowUp(); ok {
		t.Fatal("the pending follow-up survived the compaction")
	}
}

// TestHook_ProviderSkippedIsCaseInsensitive pins the comparison the TS code
// makes: both sides are lower-cased.
func TestHook_ProviderSkippedIsCaseInsensitive(t *testing.T) {
	if !providerSkipped("GitHub-Copilot", []string{"github-copilot"}) {
		t.Fatal("a differently-cased provider was not skipped")
	}
	if !providerSkipped("anthropic", []string{"Anthropic"}) {
		t.Fatal("a differently-cased skip entry did not match")
	}
	if providerSkipped("anthropic", []string{"github-copilot"}) {
		t.Fatal("an unrelated provider was skipped")
	}
	if providerSkipped("", []string{"github-copilot"}) {
		t.Fatal("an unknown provider was skipped")
	}
}

// TestHook_CompactionEntryIsPiVcc pins the persisted-entry guard the
// session_compact handler reads.
func TestHook_CompactionEntryIsPiVcc(t *testing.T) {
	if !compactionEntryIsPiVcc(map[string]any{
		"compactionEntry": map[string]any{"details": map[string]any{"compactor": "pi-vcc"}},
	}) {
		t.Fatal("the pi-vcc stamp was not recognised")
	}
	for _, data := range []map[string]any{
		{},
		{"compactionEntry": map[string]any{}},
		{"compactionEntry": map[string]any{"details": map[string]any{"compactor": "other"}}},
		{"compactionEntry": "not an object"},
	} {
		if compactionEntryIsPiVcc(data) {
			t.Fatalf("%#v was read as a pi-vcc compaction", data)
		}
	}
}

// TestHook_GlobalIndexForRecoversHostPanic pins H1: globalIndexFor's recover
// must cover the host calls themselves, not an inner function that has already
// returned. A Context with no host attached panics inside GetEntries; the
// lookup must degrade to nil instead of letting that panic kill the handler.
func TestHook_GlobalIndexForRecoversHostPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("globalIndexFor let a host panic escape: %v", r)
		}
	}()
	if index := globalIndexFor(sdk.Context{}); index != nil {
		t.Fatalf("globalIndexFor = %v, want nil after a host panic", index)
	}
}

// TestHook_DebugSnapshotWrittenWhenEnabled pins dbg(): the snapshot is written
// only when the setting is on, and it describes a real compaction.
func TestHook_DebugSnapshotWrittenWhenEnabled(t *testing.T) {
	path := t.TempDir() + "/pi-vcc-debug.json"
	WriteDebugSnapshot(path, false, map[string]any{"x": 1})
	if _, err := readFileForTest(path); err == nil {
		t.Fatal("a disabled debug setting wrote a snapshot")
	}
	WriteDebugSnapshot(path, true, map[string]any{"usedOwnCut": true})
	data, err := readFileForTest(path)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("snapshot is not JSON: %v", err)
	}
	if decoded["usedOwnCut"] != true {
		t.Fatalf("snapshot = %#v", decoded)
	}
}

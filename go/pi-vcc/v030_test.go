package pivcc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// v0.3.0 tests: the immutable [Original Task] anchor, the contextWindow-adaptive
// tail budget, the vcc_recall after_compact recovery pack, the 16 KB recall
// guard, and the post-compaction recall reminder closed loop.

// v030Line marshals one session JSONL line.
func v030Line(t *testing.T, value map[string]any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal session line: %v", err)
	}
	return string(data)
}

// v030SessionMessage is one "message" entry.
func v030SessionMessage(id, parentID, role string, content any) map[string]any {
	return map[string]any{
		"type":     "message",
		"id":       id,
		"parentId": parentID,
		"message":  map[string]any{"role": role, "content": content},
	}
}

// ── 1. [Original Task] anchor ───────────────────────────────────────────────

func TestOriginalTask_PreservesUserRequestTagAndSurvivesCascadingMerges(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": "extension note", "injected": true},
		{"role": "user", "content": "<local-command-stdout>done</local-command-stdout>"},
		{"role": "user", "content": []any{map[string]any{"type": "image", "mimeType": "image/png"}}},
		{"role": "user", "content": "<USER_REQUEST>\nFix the OAuth refresh bug in auth.ts\n- keep the session alive across restarts\n</USER_REQUEST>"},
		{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "on it"}}},
	}
	for i := 0; i < 20; i++ {
		messages = append(messages, map[string]any{
			"role":    "user",
			"content": "follow up request " + jsNumberString(float64(i)) + " keep going",
		})
	}
	summary := CompileRanked(RankedCompileInput{CompileInput: CompileInput{Messages: messages}})
	if !strings.HasPrefix(summary, "[Original Task]") {
		t.Fatalf("the summary does not open with [Original Task]:\n%s", summary)
	}
	// A <USER_REQUEST> task book is not dropped from [User Messages] either.
	firstBlocks := FilterNoise(Normalize(messages, nil))
	userLines := ExtractUserMessages(firstBlocks)
	foundRequest := false
	for _, line := range userLines {
		if strings.Contains(line, "<USER_REQUEST>") {
			foundRequest = true
			break
		}
	}
	if !foundRequest {
		t.Fatalf("userLine dropped the <USER_REQUEST> task book: %#v", userLines)
	}
	for round := 1; round <= 4; round++ {
		section := sectionOf(summary, "Original Task")
		if !strings.Contains(section, "Fix the OAuth refresh bug in auth.ts") ||
			!strings.Contains(section, "(#3)") {
			t.Fatalf("round %d lost the original task anchor:\n%s", round, section)
		}
		if strings.Contains(section, "extension note") ||
			strings.Contains(section, "local-command-stdout") ||
			strings.Contains(section, "[image:") {
			t.Fatalf("round %d let a non-task block claim the anchor:\n%s", round, section)
		}
		if round == 4 {
			break
		}
		summary = CompileRanked(RankedCompileInput{CompileInput: CompileInput{
			Messages: []map[string]any{
				{"role": "user", "content": "another round " + jsNumberString(float64(round)) + " request"},
				{"role": "assistant", "content": "ok"},
			},
			PreviousSummary:    summary,
			HasPreviousSummary: true,
		}})
	}

	unicodeTask := strings.Repeat("中", 117) + "🚀" + strings.Repeat("中", 50)
	t.Run("wrapPreservesSurrogatePair", func(t *testing.T) {
		wrapped := WrapLongLinesDefault("- " + unicodeTask)
		if strings.Contains(wrapped, "\uFFFD") || !strings.Contains(wrapped, "🚀") {
			t.Errorf("wrapping split the surrogate pair: %q", wrapped)
		}
	})
	t.Run("cascadingMergesPreserveSurrogatePair", func(t *testing.T) {
		unicodeSummary := "[Original Task]\n- " + unicodeTask
		for round := 1; round <= 3; round++ {
			unicodeSummary = CompileRanked(RankedCompileInput{CompileInput: CompileInput{
				Messages:           []map[string]any{{"role": "user", "content": "continue the unicode task"}},
				PreviousSummary:    unicodeSummary,
				HasPreviousSummary: true,
			}})
			original := sectionOf(unicodeSummary, "Original Task")
			if strings.Contains(unicodeSummary, "\uFFFD") || !strings.Contains(original, "🚀") {
				t.Errorf("round %d lost the surrogate pair: %q", round, original)
			}
		}
	})

	// A task longer than OriginalTaskMaxChars is clipped and points at expand.
	longTask := "Please do the following long task: " + strings.Repeat("alpha ", 1000)
	blocks := FilterNoise(Normalize([]map[string]any{{"role": "user", "content": longTask}}, nil))
	items := ExtractOriginalTask(blocks)
	if len(items) < 2 {
		t.Fatalf("a long task produced %d items: %#v", len(items), items)
	}
	if !strings.HasPrefix(items[0], "(#0) ") {
		t.Fatalf("the (#N) ref is not pinned to the first line: %q", items[0])
	}
	last := items[len(items)-1]
	if !strings.Contains(last, "truncated at 4800 chars") || !strings.Contains(last, "expand:[0]") {
		t.Fatalf("the truncation hint is missing: %q", last)
	}
	body := items[:len(items)-1]
	if used := jsLen(strings.Join(body, "\n")); used > OriginalTaskMaxChars {
		t.Fatalf("the clipped body is %d units, over %d", used, OriginalTaskMaxChars)
	}

	// A <skill> card folds into the first-line tag without hiding the task.
	skillBlocks := FilterNoise(Normalize([]map[string]any{{
		"role":    "user",
		"content": "<skill name=\"pdf\">a long card body</skill>\nplease read the PDF report",
	}}, nil))
	skillItems := ExtractOriginalTask(skillBlocks)
	if len(skillItems) == 0 || !strings.HasPrefix(skillItems[0], "(#0) [skill: pdf] ") {
		t.Fatalf("the skill tag was lost: %#v", skillItems)
	}
}

// ── 2. legacy v0.2.0 summary upgrade ────────────────────────────────────────

func TestHook_UpgradesLegacyV020SummaryWithRootOriginalTask(t *testing.T) {
	h := newHost(t)
	h.setState(true)

	branchEntries := []map[string]any{
		messageEntry("u0", "user", "<USER_REQUEST>\nRoot task: migrate the billing service\n</USER_REQUEST>"),
		messageEntry("a0", "assistant", "starting"),
		{"id": "c1", "type": "compaction", "summary": "[Files And Changes]\n- Modified: legacy.go",
			"firstKeptEntryId": "u1", "details": map[string]any{"compactor": "pi-vcc"}},
		messageEntry("u1", "user", "now add the regression test"),
		messageEntry("a1", "assistant", "on it"),
		messageEntry("u2", "user", "and update the docs"),
		messageEntry("a2", "assistant", "done"),
	}
	legacySummary := "[Files And Changes]\n- Modified: legacy.go\n\n[User Messages]\n- old msg"
	response := h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", branchEntries, PiVccCompactInstruction,
		map[string]any{"previousSummary": legacySummary, "tokensBefore": float64(4000)}))
	compaction := compactionOf(t, response)
	summary, _ := compaction["summary"].(string)
	section := sectionOf(summary, "Original Task")
	if !strings.Contains(section, "Root task: migrate the billing service") {
		t.Fatalf("the legacy summary was not upgraded with the root task:\n%s", summary)
	}
	if strings.Contains(section, "now add the regression test") {
		t.Fatalf("a later turn claimed the original task anchor:\n%s", section)
	}
}

// ── 3. adaptive tail budget ─────────────────────────────────────────────────

func TestTailBudgetPolicy_Adaptive128kVs200kAndConfigOverride(t *testing.T) {
	defaults := DefaultSettings()
	for _, test := range []struct {
		window int
		max    int
		factor float64
		min    int
	}{
		{131072, 16384, 1.5, 5000},
		{128000, 16000, 1.5, 5000},
		{200000, 25000, 2.5, 5000},
		{1000000, 25000, 2.5, 5000},
		{0, 25000, 2.5, 5000},
		{32000, 4000, 1.5, 2000},
	} {
		policy := ResolveTailBudgetPolicy(test.window, defaults)
		if policy.MaxTokens != test.max || policy.OversizedFactor != test.factor || policy.MinTokens != test.min {
			t.Fatalf("policy(%d) = %+v, want max=%d factor=%v min=%d",
				test.window, policy, test.max, test.factor, test.min)
		}
	}

	// Settings parsing: valid optional keys override, invalid ones fail closed.
	path := filepath.Join(t.TempDir(), "pi-vcc-config.json")
	valid := `{"maxSmartTailTokens": 12000, "oversizedTailFactor": 2.0, "recallOutputBytes": 32768, "pairedResultChars": 1500}`
	if err := os.WriteFile(path, []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded := LoadSettings(path)
	if loaded.MaxSmartTailTokens != 12000 || loaded.OversizedTailFactor != 2.0 ||
		loaded.RecallOutputBytes != 32768 || loaded.PairedResultChars != 1500 {
		t.Fatalf("optional settings were not parsed: %+v", loaded)
	}
	overridden := ResolveTailBudgetPolicy(131072, loaded)
	if overridden.MaxTokens != 12000 || overridden.OversizedFactor != 2.0 {
		t.Fatalf("config override did not win: %+v", overridden)
	}
	invalid := `{"maxSmartTailTokens": "big", "oversizedTailFactor": true, "recallOutputBytes": -5, "pairedResultChars": 0}`
	if err := os.WriteFile(path, []byte(invalid), 0o644); err != nil {
		t.Fatal(err)
	}
	fallback := LoadSettings(path)
	if fallback.MaxSmartTailTokens != 0 || fallback.OversizedTailFactor != 0 ||
		fallback.RecallOutputBytes != RecallOutputBytes || fallback.PairedResultChars != PairedResultChars {
		t.Fatalf("invalid optional settings were not fail-closed: %+v", fallback)
	}

	// End to end through the hook: a 30k-token tail is re-cut on a 131072
	// window and kept whole on a 200000 window.
	entries := make([]map[string]any, 0, 8)
	for i := 0; i < 4; i++ {
		n := jsNumberString(float64(i))
		entries = append(entries, messageEntry("u"+n, "user", strings.Repeat("q", 4000)))
		entries = append(entries, messageEntry("a"+n, "assistant", strings.Repeat("r", 116000)))
	}
	h := newHost(t)
	pushHostState(h, "tail-session", "worker-model", 131072, "")
	response := h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", entries, PiVccCompactInstruction,
		map[string]any{"previousSummary": ""}))
	compactionOf(t, response)
	stats, ok := extStateOf(h.ext).lastStatsRead()
	if !ok {
		t.Fatal("the hook recorded no stats")
	}
	if stats.BudgetCut != string(BudgetCutOversizedTail) {
		t.Fatalf("128k window did not re-cut the oversized tail: %+v", stats)
	}

	h = newHost(t)
	pushHostState(h, "tail-session", "oracle-model", 200000, "")
	response = h.event(sdk.EventSessionBeforeCompact, hookEvent("manual", entries, PiVccCompactInstruction,
		map[string]any{"previousSummary": ""}))
	compactionOf(t, response)
	stats, ok = extStateOf(h.ext).lastStatsRead()
	if !ok {
		t.Fatal("the hook recorded no stats")
	}
	if stats.BudgetCut != "" {
		t.Fatalf("200k window should keep the 30k tail whole: %+v", stats)
	}
}

// ── 4. vcc_recall after_compact ─────────────────────────────────────────────

func afterCompactSession(t *testing.T) (string, []json.RawMessage) {
	t.Helper()
	lines := []string{
		v030Line(t, v030SessionMessage("m0", "", "user",
			"<system-reminder>REMINDER_NOISE_SHOULD_NOT_APPEAR</system-reminder>\n"+
				"<USER_REQUEST>\nBuild the v0.3.0 recovery pack\n</USER_REQUEST>")),
		v030Line(t, map[string]any{
			"type": "message", "id": "m1", "parentId": "m0",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{
					"type": "toolCall", "id": "call-w", "name": "write",
					"arguments": map[string]any{"path": "/root/workspace/proj/newfile.go", "content": "package p"},
				},
				map[string]any{
					"type": "toolCall", "id": "call-deep", "name": "read",
					"arguments": map[string]any{"path": "/root/workspace/.wt/pi-extensions/feat-pi-vcc-v030-context-recall/go/pi-vcc/aftercompact.go"},
				},
			}},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m2", "parentId": "m1",
			"message": map[string]any{"role": "toolResult", "toolName": "write", "toolCallId": "call-w", "content": "wrote file"},
		}),
	}
	parent := "m2"
	for i := 3; i <= 7; i++ {
		id := "m" + jsNumberString(float64(i))
		text := "user turn " + jsNumberString(float64(i)) + " details"
		if i == 3 {
			text = "<ide_opened_file>IDE_NOISE_SHOULD_NOT_APPEAR</ide_opened_file>\n" + text
		}
		lines = append(lines, v030Line(t, v030SessionMessage(id, parent, "user", text)))
		parent = id
	}
	lines = append(lines, v030Line(t, map[string]any{
		"type": "message", "id": "m8", "parentId": parent,
		"message": map[string]any{"role": "user", "content": "extension note", "injected": true},
	}))
	lines = append(lines,
		v030Line(t, map[string]any{
			"type": "message", "id": "m9", "parentId": "m8",
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
				"type": "toolCall", "id": "call-e", "name": "edit",
				"arguments": map[string]any{"path": "/root/workspace/proj/main.go", "content": "package main"},
			}}},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m10", "parentId": "m9",
			"message": map[string]any{"role": "toolResult", "toolName": "edit", "toolCallId": "call-e", "content": "edited"},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m11", "parentId": "m10",
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
				"type": "toolCall", "id": "call-r", "name": "read",
				"arguments": map[string]any{"path": "/root/workspace/proj/readme.md"},
			}}},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m12", "parentId": "m11",
			"message": map[string]any{"role": "toolResult", "toolName": "read", "toolCallId": "call-r", "content": "read"},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m13", "parentId": "m12",
			"message": map[string]any{"role": "bashExecution", "command": "go test ./...",
				"output": "FAIL STDOUT_NOISE_SHOULD_NOT_APPEAR", "exitCode": 1},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m14", "parentId": "m13",
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
				"type": "toolCall", "id": "call-b", "name": "bash",
				"arguments": map[string]any{"command": "make check"},
			}}},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m15", "parentId": "m14",
			"message": map[string]any{"role": "toolResult", "toolName": "bash", "toolCallId": "call-b",
				"isError": true, "content": "Error: exit status 1\nexited with code 2\nSTDOUT_NOISE_SHOULD_NOT_APPEAR"},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m16", "parentId": "m15",
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
				"type": "toolCall", "id": "call-cm", "name": "codemode",
				"arguments": map[string]any{"code": "await tools.bash({command: 'pytest -q'})"},
			}}},
		}),
		v030Line(t, map[string]any{
			"type": "message", "id": "m17", "parentId": "m16",
			"message": map[string]any{"role": "toolResult", "toolName": "codemode", "toolCallId": "call-cm", "content": "done",
				"nestedCalls": map[string]any{"calls": []any{map[string]any{
					"name": "bash", "arguments": map[string]any{"command": "pytest -q"},
					"status": "error", "error": "boom STDOUT_NOISE_SHOULD_NOT_APPEAR",
				}}}},
		}),
		v030Line(t, v030SessionMessage("m20", "m17", "assistant", []any{map[string]any{
			"type": "toolCall", "id": "call-success", "name": "bash",
			"arguments": map[string]any{"command": "cat aftercompact.go"},
		}})),
		v030Line(t, map[string]any{
			"type": "message", "id": "m21", "parentId": "m20",
			"message": map[string]any{"role": "toolResult", "toolName": "bash", "toolCallId": "call-success",
				"isError": false, "details": map[string]any{"exitCode": 0},
				"content": "source excerpt\nCommand exited with code 5\nend of source\n \n"},
		}),
		v030Line(t, v030SessionMessage("m22", "m21", "user",
			"<system-reminder>reminder</system-reminder>\n<local-command-stdout>WRAPPED_TOOL_NOISE</local-command-stdout>")),
		v030Line(t, v030SessionMessage("m23", "m22", "assistant", []any{map[string]any{
			"type": "toolCall", "id": "call-footer", "name": "bash",
			"arguments": map[string]any{"command": "exit 6"},
		}})),
		v030Line(t, map[string]any{
			"type": "message", "id": "m24", "parentId": "m23",
			"message": map[string]any{"role": "toolResult", "toolName": "bash", "toolCallId": "call-footer",
				"isError": false, "details": map[string]any{"exitCode": 0},
				"content": "failure output\nCommand exited with code 6\n \n"},
		}),
		v030Line(t, map[string]any{
			"type": "compaction", "id": "c1", "parentId": "m24", "firstKeptEntryId": "m18",
			"summary": "[Files And Changes]\n- Modified: main.go",
			"details": map[string]any{"compactor": "pi-vcc", "version": 2},
		}),
		v030Line(t, v030SessionMessage("m18", "c1", "user", "post compaction follow-up please continue")),
		v030Line(t, v030SessionMessage("m19", "m18", "assistant", "done")),
	)
	dir := t.TempDir()
	sessionFile := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(sessionFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write session file: %v", err)
	}
	entries := make([]json.RawMessage, 0, len(lines))
	for _, line := range lines {
		entries = append(entries, json.RawMessage(line))
	}
	return sessionFile, entries
}

func TestAfterCompact_PacksFourSectionsWithinBudgetAndRepairsParams(t *testing.T) {
	// Parameter repair: every accepted spelling normalizes to ActionAfterCompact.
	for _, raw := range []map[string]any{
		{"afterCompact": true},
		{"after_compact": "true"},
		{"after_compact": float64(1)},
		{"mode": "after_compact"},
		{"mode": "after-compact"},
	} {
		params := NormalizeToolParams(raw)
		if params["after_compact"] != true {
			t.Fatalf("NormalizeToolParams(%#v) = %#v, want after_compact:true", raw, params)
		}
		if dropped, present := params[DroppedKey]; present {
			t.Fatalf("NormalizeToolParams(%#v) dropped %#v", raw, dropped)
		}
		if request := ParseToolRequest(params); request.Action.Kind != ActionAfterCompact {
			t.Fatalf("ParseToolRequest(%#v) kind = %v", raw, request.Action.Kind)
		}
	}
	falsy := NormalizeToolParams(map[string]any{"after_compact": false})
	if _, present := falsy["after_compact"]; present {
		t.Fatalf("after_compact:false survived: %#v", falsy)
	}
	if request := ParseToolRequest(falsy); request.Action.Kind != ActionRecent {
		t.Fatalf("after_compact:false fell through to %v, want recent", request.Action.Kind)
	}
	bad := NormalizeToolParams(map[string]any{"after_compact": "maybe"})
	if dropped, _ := bad[DroppedKey].([]any); len(dropped) != 1 {
		t.Fatalf("after_compact:\"maybe\" dropped = %#v, want one note", bad[DroppedKey])
	}
	for _, args := range []string{"after_compact", "after-compact"} {
		if got := ParseCommandRequest(args); got.Action.Kind != ActionAfterCompact {
			t.Fatalf("/pi-vcc-recall %s kind = %v", args, got.Action.Kind)
		}
	}
	ignored := ParseToolRequest(NormalizeToolParams(map[string]any{"after_compact": true, "query": "auth"}))
	if !containsStr(ignored.Ignored, "query") {
		t.Fatalf("after_compact did not report the unused query: %#v", ignored.Ignored)
	}

	// The recovery pack itself, through the host tool path.
	sessionFile, entries := afterCompactSession(t)
	h := newHost(t)
	h.setSession(sessionFile, entries)
	result := h.toolCall(RecallToolName, map[string]any{"afterCompact": true})
	if result["error"] != nil {
		t.Fatalf("vcc_recall after_compact failed: %#v", result["error"])
	}
	out := responseText(result)
	if len(out) > AfterCompactMaxBytes || len(out) >= 11*1024 {
		t.Fatalf("the recovery pack is %d bytes, want <= %d", len(out), AfterCompactMaxBytes)
	}
	for _, check := range []struct {
		name string
		ok   bool
	}{
		{name: "deepPathKeepsFilename", ok: strings.Contains(out, ".../go/pi-vcc/aftercompact.go [read]")},
		{name: "userWrappersAreCleaned", ok: strings.Contains(out, "[Original Task (#0)]\n<USER_REQUEST>") &&
			strings.Contains(out, "- #3: user turn 3 details") && !strings.Contains(out, "REMINDER_NOISE") &&
			!strings.Contains(out, "IDE_NOISE") && !strings.Contains(out, "WRAPPED_TOOL_NOISE")},
		{name: "stdoutDoesNotClaimFailure", ok: !strings.Contains(out, "cat aftercompact.go") && !strings.Contains(out, "[exit 5]")},
		{name: "lastNonEmptyLineStillReportsFailure", ok: strings.Contains(out, "[exit 6]: exit 6")},
	} {
		t.Run(check.name, func(t *testing.T) {
			if !check.ok {
				t.Errorf("recovery pack regression:\n%s", out)
			}
		})
	}
	for _, want := range []string{
		"[Original Task (#0)]",
		"<USER_REQUEST>",
		"Build the v0.3.0 recovery pack",
		"[Recent User Messages]",
		"- #3: user turn 3 details",
		"- #7: user turn 7 details",
		"[Touched Files]",
		"newfile.go [created]",
		"main.go [modified]",
		"readme.md [read]",
		"#1 (write)",
		"#9 (edit)",
		"#11 (read)",
		"[Recent Failed / Non-Zero Commands]",
		"#13 [exit 1]: go test ./...",
		"#14 (result #15) [exit 2]: make check",
		"#17 [nested bash error]: pytest -q",
		`--- Next: query:"keywords"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("the pack is missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"extension note", "- #8:", "STDOUT_NOISE_SHOULD_NOT_APPEAR"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("the pack leaked %q:\n%s", unwanted, out)
		}
	}

	// The command path (/pi-vcc-recall after_compact) sends the same pack.
	h.command("pi-vcc-recall", "after_compact")
	sends := h.callsOf("sendMessage")
	if len(sends) != 1 {
		t.Fatalf("sendMessage calls = %d, want 1", len(sends))
	}
	message, _ := sends[0].Args["message"].(map[string]any)
	content, _ := message["content"].(string)
	if !strings.Contains(content, "[Original Task (#0)]") {
		t.Fatalf("the command did not run after_compact:\n%s", content)
	}

	// An oversized session still stays inside the 10 KB hard ceiling.
	lines := []string{v030Line(t, v030SessionMessage("b0", "", "user",
		"<USER_REQUEST>\n"+strings.Repeat("task line with lots of words ", 800)+"\n</USER_REQUEST>"))}
	parent := "b0"
	for i := 0; i < 30; i++ {
		n := jsNumberString(float64(i))
		callID := "big-call-" + n
		lines = append(lines, v030Line(t, map[string]any{
			"type": "message", "id": "bf" + n, "parentId": parent,
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
				"type": "toolCall", "id": callID, "name": "write",
				"arguments": map[string]any{"path": "/root/workspace/proj/file" + n + ".go", "content": "package p"},
			}}},
		}))
		parent = "bf" + n
		lines = append(lines, v030Line(t, map[string]any{
			"type": "message", "id": "br" + n, "parentId": parent,
			"message": map[string]any{"role": "toolResult", "toolName": "write", "toolCallId": callID, "content": "ok"},
		}))
		parent = "br" + n
	}
	for i := 0; i < 20; i++ {
		n := jsNumberString(float64(i))
		lines = append(lines, v030Line(t, map[string]any{
			"type": "message", "id": "bx" + n, "parentId": parent,
			"message": map[string]any{"role": "bashExecution",
				"command": "go test -run TestSomethingVeryLongName ./pkg/" + n + " " + strings.Repeat("--flag=value ", 20),
				"output":  "STDOUT_NOISE_SHOULD_NOT_APPEAR", "exitCode": 3},
		}))
		parent = "bx" + n
	}
	bigFile, bigEntries := writeSessionFile(t, lines...)
	bigView := OpenRecallView(bigFile, ScopeAll, fakeManager{branch: bigEntries})
	bigOut := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionAfterCompact}}, bigView, recallHints)
	if len(bigOut) > AfterCompactMaxBytes {
		t.Fatalf("the oversized pack is %d bytes, over the %d hard cap", len(bigOut), AfterCompactMaxBytes)
	}
	for _, want := range []string{"[Original Task (#0)]", "clipped at", "earlier files", "#"} {
		if !strings.Contains(bigOut, want) {
			t.Fatalf("the oversized pack is missing %q:\n%s", want, bigOut)
		}
	}
	if strings.Contains(bigOut, "STDOUT_NOISE") {
		t.Fatalf("the oversized pack leaked stdout:\n%s", bigOut)
	}
}

// ── 5. post-compaction recall reminder ──────────────────────────────────────

// pushHostState pushes a state_update with the session id, optional model
// context window and session file, the way a real PiG host does.
func pushHostState(h *pivccHost, sessionID, model string, contextWindow int, sessionFile string) {
	state := map[string]any{
		"session": map[string]any{
			"sessionId":       sessionID,
			"sessionFile":     sessionFile,
			"entriesAppended": []json.RawMessage{},
			"entryCount":      0,
			"leafId":          "",
		},
	}
	if model != "" {
		state["model"] = map[string]any{"id": model, "provider": "test-provider", "contextWindow": contextWindow}
	}
	h.send(map[string]any{"type": "notify", "notify": map[string]any{
		"method": "state_update",
		"args":   map[string]any{"state": state},
	}})
}

func postCompactPayload() []any {
	return []any{
		map[string]any{"role": "compactionSummary", "summary": "the summary"},
		map[string]any{"role": "user", "content": "continue"},
		map[string]any{"role": "assistant", "content": []any{map[string]any{
			"type": "toolCall", "id": "call-1", "name": "bash", "arguments": map[string]any{"command": "ls"},
		}}},
		map[string]any{"role": "toolResult", "toolName": "bash", "toolCallId": "call-1", "content": "file1"},
	}
}

func contextReminderCount(response map[string]any) (int, []any) {
	result, _ := response["result"].(map[string]any)
	messages, _ := result["messages"].([]any)
	count := 0
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		encoded, _ := json.Marshal(message)
		if strings.Contains(string(encoded), "vcc_recall` has not been called yet") {
			count++
		}
	}
	return count, messages
}

func TestPostCompactReminder_InjectsOnceInEventContextAndClearsOnRecall(t *testing.T) {
	sessionFile, entries := recallSession(t)
	h := newHost(t)
	h.setSession(sessionFile, entries)
	pushHostState(h, "session-1", "", 0, sessionFile)

	h.event(sdk.EventSessionCompact, map[string]any{
		"fromExtension": true,
		"reason":        "manual",
		"compactionEntry": map[string]any{
			"details": map[string]any{"compactor": CompactionDetailsCompactor},
		},
	})
	state := extStateOf(h.ext)
	isPending := func() bool {
		pending, err := state.isRecallPendingFor(sessionFile, "session-1")
		if err != nil {
			t.Fatal(err)
		}
		return pending
	}
	arm := func() {
		if err := state.armRecallPendingFor(sessionFile, "session-1"); err != nil {
			t.Fatal(err)
		}
	}
	if !isPending() {
		t.Fatal("a pi-vcc compaction did not arm the recall reminder")
	}
	before, err := os.ReadFile(sessionFile)
	if err != nil {
		t.Fatalf("read session file: %v", err)
	}

	payload := postCompactPayload()
	response := h.event(sdk.EventContext, map[string]any{"messages": payload})
	if response["error"] != nil {
		t.Fatalf("context event failed: %#v", response["error"])
	}
	count, messages := contextReminderCount(response)
	if count != 1 {
		t.Fatalf("the reminder was injected %d times, want 1", count)
	}
	if len(messages) != len(payload) {
		t.Fatalf("the reminder changed the message count: %d -> %d", len(payload), len(messages))
	}
	last, _ := messages[len(messages)-1].(map[string]any)
	if last["role"] != "toolResult" {
		t.Fatalf("the last message role changed: %#v", last["role"])
	}
	if content, _ := last["content"].(string); content != "file1\n\n"+PostCompactRecallReminder {
		t.Fatalf("the reminder was not appended to the toolResult content: %q", content)
	}
	// The host's own message object is never mutated.
	original, _ := payload[len(payload)-1].(map[string]any)
	if original["content"] != "file1" {
		t.Fatalf("the input message was mutated in place: %#v", original["content"])
	}
	after, err := os.ReadFile(sessionFile)
	if err != nil {
		t.Fatalf("re-read session file: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("the temporary reminder reached the persisted session file")
	}

	// One vcc_recall call clears the watermark for good.
	if result := h.toolCall(RecallToolName, map[string]any{"query": "token refresh"}); result["error"] != nil {
		t.Fatalf("vcc_recall failed: %#v", result["error"])
	}
	if isPending() {
		t.Fatal("vcc_recall did not clear the recall watermark")
	}
	response = h.event(sdk.EventContext, map[string]any{"messages": payload})
	if count, _ := contextReminderCount(response); count != 0 {
		t.Fatalf("the reminder survived a vcc_recall call (%d copies)", count)
	}

	// Self-check: no compactionSummary in the context clears the watermark.
	arm()
	h.event(sdk.EventContext, map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "fresh session"},
	}})
	if isPending() {
		t.Fatal("a context without compactionSummary did not clear the watermark")
	}

	// Fuse: at most three injections before the watermark clears itself.
	arm()
	for i := 1; i <= MaxPostCompactReminderInjections; i++ {
		response = h.event(sdk.EventContext, map[string]any{"messages": postCompactPayload()})
		if count, _ := contextReminderCount(response); count != 1 {
			t.Fatalf("injection %d did not carry the reminder (%d copies)", i, count)
		}
	}
	response = h.event(sdk.EventContext, map[string]any{"messages": postCompactPayload()})
	if count, _ := contextReminderCount(response); count != 0 {
		t.Fatalf("the reminder was injected past the cap (%d copies)", count)
	}
	if isPending() {
		t.Fatal("the watermark did not clear itself at the injection cap")
	}

	// Session switch: B never consumes or clears A's watermark.
	arm()
	pushHostState(h, "session-2", "", 0, filepath.Join(t.TempDir(), "b.jsonl"))
	response = h.event(sdk.EventContext, map[string]any{"messages": postCompactPayload()})
	if count, _ := contextReminderCount(response); count != 0 {
		t.Fatalf("a switched session still got the reminder (%d copies)", count)
	}
	if !isPending() {
		t.Fatal("a session switch cleared A's watermark")
	}
}

// ── 6. v0.3.1 task budget ───────────────────────────────────────────────────

// v031ConstraintFixture is a first user message shaped like a real dispatch
// task book: boilerplate preamble, one injected PROJECT CONSTRAINTS block, and
// the actual task body with its completion criteria.
const v031Boilerplate = "多份约束冲突时，以更深层（更靠近工作目录）为准"

const v031ConstraintFixture = "多份约束冲突时，以更深层（更靠近工作目录）为准\n\n" +
	"==== PROJECT CONSTRAINTS (source: /path/to/AGENTS.md, distilled, sha256前8位: aa3712b1) ====\n" +
	"- 禁改 /root/.pig/agent/\n- 唯一门禁：make check\n" +
	"==== END PROJECT CONSTRAINTS ====\n\n" +
	"任务说明：在 worktree 分支上实现 go/pi-vcc v0.3.1 预算调整。\n" +
	"完成标准：测试全绿并交付报告。"

func TestV031_CollapsesProjectConstraintsInOriginalTaskAndAfterCompact(t *testing.T) {
	// ExtractOriginalTask folds the block into a one-line reference.
	blocks := FilterNoise(Normalize([]map[string]any{{"role": "user", "content": v031ConstraintFixture}}, nil))
	items := ExtractOriginalTask(blocks)
	if len(items) == 0 {
		t.Fatal("ExtractOriginalTask dropped the constrained task book")
	}
	joined := strings.Join(items, "\n")
	if !strings.Contains(joined, "[project constraints: /path/to/AGENTS.md]") {
		t.Fatalf("the constraints block was not folded:\n%s", joined)
	}
	if strings.Contains(joined, v031Boilerplate) || strings.Contains(joined, "sha256前8位") {
		t.Fatalf("the boilerplate or block body survived:\n%s", joined)
	}
	if !strings.Contains(joined, "完成标准：测试全绿并交付报告。") {
		t.Fatalf("the completion criteria were lost:\n%s", joined)
	}

	// The after_compact recovery pack folds the same block through the same path.
	lines := []string{
		v030Line(t, v030SessionMessage("c0", "", "user", v031ConstraintFixture)),
		v030Line(t, map[string]any{
			"type": "compaction", "id": "c1", "parentId": "c0", "firstKeptEntryId": "c0",
			"summary": "[Files And Changes]\n- Modified: aftercompact.go",
			"details": map[string]any{"compactor": "pi-vcc", "version": 2},
		}),
		v030Line(t, v030SessionMessage("c2", "c1", "user", "post compact follow up please")),
	}
	sessionFile, entries := writeSessionFile(t, lines...)
	view := OpenRecallView(sessionFile, ScopeAll, fakeManager{branch: entries})
	out := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionAfterCompact}}, view, recallHints)
	if !strings.Contains(out, "[project constraints: /path/to/AGENTS.md]") {
		t.Fatalf("after_compact did not fold the constraints block:\n%s", out)
	}
	if strings.Contains(out, v031Boilerplate) || strings.Contains(out, "sha256前8位") {
		t.Fatalf("after_compact kept the boilerplate or block body:\n%s", out)
	}
	if !strings.Contains(out, "完成标准：测试全绿并交付报告。") {
		t.Fatalf("after_compact lost the completion criteria:\n%s", out)
	}
}

func TestV032_OriginalTaskFits4800CharsWithoutTruncation(t *testing.T) {
	// ~3.8k chars including completion criteria: must survive whole.
	body := "Implement the v0.3.2 layer-1 summary feature as specified. " +
		strings.Repeat("alpha ", 600) +
		"完成标准：测试全绿并交付报告。"
	if jsLen(body) > OriginalTaskMaxChars {
		t.Fatalf("fixture body is %d units, over %d", jsLen(body), OriginalTaskMaxChars)
	}
	blocks := FilterNoise(Normalize([]map[string]any{{"role": "user", "content": body}}, nil))
	items := ExtractOriginalTask(blocks)
	joined := strings.Join(items, "\n")
	if strings.Contains(joined, "truncated at") {
		t.Fatalf("a sub-4800 task was truncated:\n%s", joined)
	}
	if !strings.Contains(joined, "完成标准：测试全绿并交付报告。") || !strings.Contains(joined, "Implement the v0.3.2 layer-1 summary feature") {
		t.Fatalf("the task body was not preserved whole:\n%s", joined)
	}
	// Over 4800 still truncates and points at expand.
	over := "Please do the following long task: " + strings.Repeat("alpha ", 1000)
	overBlocks := FilterNoise(Normalize([]map[string]any{{"role": "user", "content": over}}, nil))
	overItems := ExtractOriginalTask(overBlocks)
	if len(overItems) == 0 || !strings.Contains(overItems[len(overItems)-1], "truncated at 4800 chars") {
		t.Fatalf("an over-4800 task did not produce the truncation hint: %#v", overItems)
	}
}

func v032FailedCommandMessages() []map[string]any {
	return []map[string]any{
		{"role": "user", "content": "please fix the build and run the tests"},
		{"role": "bashExecution", "command": "go test ./...", "output": "FAIL STDOUT_NOISE_SHOULD_NOT_APPEAR", "exitCode": float64(1)},
		{"role": "bashExecution", "command": "rm -rf /tmp/x", "cancelled": true},
		{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": "call-b", "name": "bash", "arguments": map[string]any{"command": "make check"}}}},
		{"role": "toolResult", "toolName": "bash", "toolCallId": "call-b", "isError": true, "content": "Error: exit status 1\nexited with code 2\nSTDOUT_NOISE_SHOULD_NOT_APPEAR"},
		{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": "call-success", "name": "bash", "arguments": map[string]any{"command": "cat aftercompact.go"}}}},
		{"role": "toolResult", "toolName": "bash", "toolCallId": "call-success", "isError": false, "details": map[string]any{"exitCode": float64(0)}, "content": "source excerpt\nCommand exited with code 5\nend of source\n "},
		{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": "call-cm", "name": "codemode", "arguments": map[string]any{"code": "await tools.bash({command: 'pytest -q'})"}}}},
		{"role": "toolResult", "toolName": "codemode", "toolCallId": "call-cm", "content": "done", "nestedCalls": map[string]any{"calls": []any{map[string]any{"name": "bash", "arguments": map[string]any{"command": "pytest -q"}, "status": "error", "error": "boom STDOUT_NOISE_SHOULD_NOT_APPEAR"}}}},
		{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": "call-footer", "name": "bash", "arguments": map[string]any{"command": "exit 6"}}}},
		{"role": "toolResult", "toolName": "bash", "toolCallId": "call-footer", "isError": false, "details": map[string]any{"exitCode": float64(0)}, "content": "failure output\nCommand exited with code 6\n "},
		{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": "call-nonzero", "name": "bash", "arguments": map[string]any{"command": "go build ./..."}}}},
		{"role": "toolResult", "toolName": "bash", "toolCallId": "call-nonzero", "isError": false, "details": map[string]any{"exitCode": float64(3)}, "content": "build failed"},
	}
}

func TestV032_SummaryIncludesFailedCommandsAndMergesCap8(t *testing.T) {
	messages := v032FailedCommandMessages()
	blocks := FilterNoise(Normalize(messages, nil))
	got := ExtractFailedCommands(blocks)
	want := []string{
		"(#1) [exit 1]: go test ./...",
		"(#2) [cancelled]: rm -rf /tmp/x",
		"(#3, result #4) [exit 2]: make check",
		"(#8) [nested bash error]: pytest -q",
		"(#9, result #10) [exit 6]: exit 6",
		"(#11, result #12) [exit 3]: go build ./...",
	}
	if len(got) != len(want) {
		t.Fatalf("ExtractFailedCommands = %#v, want %d entries", got, len(want))
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("ExtractFailedCommands[%d] = %q, want %q", i, got[i], w)
		}
	}
	for _, line := range got {
		if strings.Contains(line, "STDOUT_NOISE") {
			t.Fatalf("stdout leaked into a failed-command line: %q", line)
		}
	}
	// The successful call with a mid-body fake exit code must not appear.
	if strings.Contains(strings.Join(got, "\n"), "cat aftercompact.go") {
		t.Fatalf("a successful result with a mid-body exit-code line was flagged: %#v", got)
	}

	// End-to-end: the summary renders [Failed Commands] before [User Messages].
	summary := Compile(CompileInput{Messages: messages})
	section := sectionOf(summary, "Failed Commands")
	if section == "" {
		t.Fatalf("the summary has no [Failed Commands] section:\n%s", summary)
	}
	if strings.Contains(summary, "STDOUT_NOISE") {
		t.Fatalf("the summary leaked stdout:\n%s", summary)
	}
	if idxFC, idxUM := strings.Index(summary, "[Failed Commands]"), strings.Index(summary, "[User Messages]"); idxFC < 0 || (idxUM >= 0 && idxFC > idxUM) {
		t.Fatalf("the [Failed Commands] section is misplaced in the summary:\n%s", summary)
	}
	if strings.Contains(section, "cat aftercompact.go") {
		t.Fatalf("the summary flagged a successful call:\n%s", section)
	}

	// No-failure sessions render no section at all.
	benign := []map[string]any{
		{"role": "user", "content": "please fix the build"},
		{"role": "assistant", "content": "on it"},
	}
	if got := ExtractFailedCommands(FilterNoise(Normalize(benign, nil))); got != nil {
		t.Fatalf("a clean session produced failed commands: %#v", got)
	}
	if sectionOf(Compile(CompileInput{Messages: benign}), "Failed Commands") != "" {
		t.Fatalf("a clean session rendered a [Failed Commands] section")
	}

	// Merge: dedup by command (indices differ) keeping newest, cap at 8.
	prev := "[Failed Commands]\n- (#1) [exit 1]: go test ./...\n- (#2) [cancelled]: rm -rf /tmp/x\n- (#3, result #4) [exit 2]: make check\n- (#8) [nested bash error]: pytest -q\n- (#9, result #10) [exit 6]: exit 6\n- (#11, result #12) [exit 3]: go build ./..."
	fresh := "[Failed Commands]\n- (#0, result #1) [exit 2]: make check\n- (#2) [exit 9]: newcmd-a\n- (#3) [exit 9]: newcmd-b\n- (#4) [exit 9]: newcmd-c\n- (#5) [exit 9]: newcmd-d"
	merged := mergeHeaderSection("Failed Commands", prev, fresh)
	if count := len(jsSplitLines(merged)) - 1; count != FailedCommandsCap {
		t.Fatalf("merged [Failed Commands] has %d entries, want %d (deduped then capped):\n%s", count, FailedCommandsCap, merged)
	}
	if strings.Count(merged, "make check") != 1 || !strings.Contains(merged, "newcmd-d") {
		t.Fatalf("the merge did not dedup to the newest copy:\n%s", merged)
	}
	if strings.Contains(merged, "go test ./...") || strings.Contains(merged, "rm -rf /tmp/x") {
		t.Fatalf("the cap kept the oldest entries:\n%s", merged)
	}
	// Cap: 10 distinct failures merge to the newest 8.
	var prevLines, freshLines []string
	for i := 0; i < 6; i++ {
		prevLines = append(prevLines, "- (#"+jsNumberString(float64(i))+") [exit 1]: capcmd-"+jsNumberString(float64(i)))
	}
	for i := 6; i < 10; i++ {
		freshLines = append(freshLines, "- (#"+jsNumberString(float64(i))+") [exit 1]: capcmd-"+jsNumberString(float64(i)))
	}
	capped := mergeHeaderSection("Failed Commands", "[Failed Commands]\n"+strings.Join(prevLines, "\n"), "[Failed Commands]\n"+strings.Join(freshLines, "\n"))
	if count := len(jsSplitLines(capped)) - 1; count != FailedCommandsCap {
		t.Fatalf("merged [Failed Commands] has %d entries, want %d:\n%s", count, FailedCommandsCap, capped)
	}
	if strings.Contains(capped, "capcmd-0") || strings.Contains(capped, "capcmd-1") {
		t.Fatalf("the cap kept the oldest entries:\n%s", capped)
	}
	if !strings.Contains(capped, "capcmd-9") {
		t.Fatalf("the cap dropped the newest entry:\n%s", capped)
	}
}

func TestV032_FailedCommandsUnpairedSecondResultDoesNotConsumeFirst(t *testing.T) {
	// No ToolCallID on either side: the first call/result pair is a failure,
	// the second is a success. Only the first failure may be recorded.
	blocks := []NormalizedBlock{
		{Kind: KindToolCall, Name: "bash", Args: map[string]any{"command": "uniq-first-fail"}, SourceIndex: 0, HasSource: true},
		{Kind: KindToolResult, Name: "bash", IsError: true, HasExit: true, ExitCode: 1, Text: "boom", SourceIndex: 1, HasSource: true},
		{Kind: KindToolCall, Name: "bash", Args: map[string]any{"command": "uniq-second-ok"}, SourceIndex: 2, HasSource: true},
		{Kind: KindToolResult, Name: "bash", HasExit: true, ExitCode: 0, Text: "ok", SourceIndex: 3, HasSource: true},
	}
	if got := ExtractFailedCommands(blocks); len(got) != 1 || got[0] != "(#0, result #1) [exit 1]: uniq-first-fail" {
		// The no-source-free variant of this assertion is checked by the
		// duplicate-result test below; here the sourced form must be exact.
		t.Fatalf("ExtractFailedCommands = %#v, want only the first failure", got)
	}
}

func TestV032_FailedCommandsDuplicateResultDoesNotReconsume(t *testing.T) {
	// A second result for an already-consumed unpaired call must not pair
	// again: the residual pending call is removed on first pairing.
	blocks := []NormalizedBlock{
		{Kind: KindToolCall, Name: "bash", Args: map[string]any{"command": "uniq-dup-cmd"}, SourceIndex: 0, HasSource: true},
		{Kind: KindToolResult, Name: "bash", IsError: true, HasExit: true, ExitCode: 1, Text: "boom", SourceIndex: 1, HasSource: true},
		{Kind: KindToolResult, Name: "bash", IsError: true, HasExit: true, ExitCode: 2, Text: "boom again", SourceIndex: 2, HasSource: true},
	}
	if got := ExtractFailedCommands(blocks); len(got) != 1 {
		t.Fatalf("ExtractFailedCommands = %#v, want exactly one entry (first pairing only)", got)
	}
}

func TestV032_FailedCommandsNoSourcePairedLineDedupes(t *testing.T) {
	// HasSource == false on both sides: the paired failure line must carry
	// no source reference and no leading space, and must dedup against the
	// sourced rendering of the same command.
	blocks := []NormalizedBlock{
		{Kind: KindToolCall, Name: "bash", Args: map[string]any{"command": "uniq-nosource-cmd"}, SourceIndex: 10, HasSource: true},
		{Kind: KindToolResult, Name: "bash", IsError: true, HasExit: true, ExitCode: 1, Text: "boom", SourceIndex: 11, HasSource: true},
		{Kind: KindToolCall, Name: "bash", Args: map[string]any{"command": "uniq-nosource-cmd"}, SourceIndex: 12, HasSource: false},
		{Kind: KindToolResult, Name: "bash", IsError: true, HasExit: true, ExitCode: 1, Text: "boom", SourceIndex: 13, HasSource: false},
	}
	got := ExtractFailedCommands(blocks)
	if len(got) != 1 {
		t.Fatalf("ExtractFailedCommands = %#v, want exactly one deduped entry", got)
	}
	if got[0] != "[exit 1]: uniq-nosource-cmd" {
		t.Fatalf("ExtractFailedCommands[0] = %q, want no leading space and no source reference", got[0])
	}
}

func TestV031_AfterCompactKeeps48KBTaskWholeWithin10KCap(t *testing.T) {
	if AfterCompactMaxBytes != 10*1024 || AfterCompactTaskMaxBytes != 5700 {
		t.Fatalf("budget constants regressed: max=%d task=%d", AfterCompactMaxBytes, AfterCompactTaskMaxBytes)
	}
	body := strings.TrimSuffix(strings.Repeat("line of the task book with enough words to matter ", 100), " ") // ~4.8 KB
	if len(body) < 4700 || len(body) > 5000 {
		t.Fatalf("fixture task is %d bytes, want ~4.8 KB", len(body))
	}
	lines := []string{
		v030Line(t, v030SessionMessage("t0", "", "user", body)),
		v030Line(t, map[string]any{
			"type": "compaction", "id": "t1", "parentId": "t0", "firstKeptEntryId": "t0",
			"summary": "[Files And Changes]\n- Modified: aftercompact.go",
			"details": map[string]any{"compactor": "pi-vcc", "version": 2},
		}),
	}
	sessionFile, entries := writeSessionFile(t, lines...)
	view := OpenRecallView(sessionFile, ScopeAll, fakeManager{branch: entries})
	out := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionAfterCompact}}, view, recallHints)
	if strings.Contains(out, "[clipped at") {
		t.Fatalf("a 4.8 KB task book was clipped:\n%s", out)
	}
	if !strings.Contains(out, body) {
		t.Fatalf("the full 4.8 KB task body is not in the pack:\n%s", out)
	}
	if len(out) > AfterCompactMaxBytes {
		t.Fatalf("the pack is %d bytes, over the %d hard cap", len(out), AfterCompactMaxBytes)
	}
}

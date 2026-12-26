package moshihooks

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionStartEnvelope(t *testing.T) {
	h := newHarness(t, map[string]string{"TMUX_PANE": "%7"})
	payload := payloadFor("SessionStart")

	envelope := h.deliverOne(payload)

	if envelope.Type != "session.update" {
		t.Fatalf("Type = %q, want session.update", envelope.Type)
	}
	if envelope.Source != "pi" || envelope.SessionID != "session-1" || envelope.EventName != "SessionStart" {
		t.Fatalf("identity fields = %+v", envelope)
	}
	if envelope.Cwd != "/work/moshi" || envelope.ProjectName != "moshi" {
		t.Fatalf("cwd/projectName = %q/%q", envelope.Cwd, envelope.ProjectName)
	}
	if envelope.ModelName != "group/smartass" {
		t.Fatalf("ModelName = %q", envelope.ModelName)
	}
	if envelope.RequestedAt != "2026-10-25T12:34:56.789Z" {
		t.Fatalf("RequestedAt = %q, want the frozen ISO timestamp", envelope.RequestedAt)
	}
	if envelope.MuxEnv == nil || len(envelope.MuxEnv) != 0 {
		t.Fatalf("MuxEnv = %v, want an empty object (never omitted or null)", envelope.MuxEnv)
	}
	if envelope.TmuxPane != "%7" {
		t.Fatalf("TmuxPane = %q, want %%7", envelope.TmuxPane)
	}
	// A category-less update is a silent state carrier.
	if envelope.Category != nil || envelope.Title != nil || envelope.Message != nil {
		t.Fatalf("SessionStart must publish no category/title/message: %+v", envelope)
	}
	if envelope.ContextRemaining != nil {
		t.Fatalf("ContextRemaining = %v, want absent", *envelope.ContextRemaining)
	}
}

func TestContextRemainingRounding(t *testing.T) {
	cases := []struct {
		name  string
		value float64
		want  *int
	}{
		{"rounded", 42.6, intPtr(43)},
		{"rounds up", 99.6, intPtr(100)},
		// baseEnvelope only rounds; the [1, 100] clamp belongs to
		// contextRemaining(ctx), which already produced this value.
		{"kept as sent", 150, intPtr(150)},
		{"zero is absent", 0, nil},
		{"negative is absent", -20, nil},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t, nil)
			payload := payloadFor("SessionStart")
			payload.ContextRemaining = &test.value

			envelope := h.deliverOne(payload)

			switch {
			case test.want == nil && envelope.ContextRemaining != nil:
				t.Fatalf("ContextRemaining = %d, want absent", *envelope.ContextRemaining)
			case test.want != nil && envelope.ContextRemaining == nil:
				t.Fatalf("ContextRemaining absent, want %d", *test.want)
			case test.want != nil && *envelope.ContextRemaining != *test.want:
				t.Fatalf("ContextRemaining = %d, want %d", *envelope.ContextRemaining, *test.want)
			}
		})
	}
}

func TestUserPromptSubmitAnnouncesThenUpdates(t *testing.T) {
	h := newHarness(t, nil)
	payload := payloadFor("UserPromptSubmit")
	payload.Extra = map[string]any{"prompt": "  **fix**  the bug  "}

	first := h.deliverOne(payload)
	if first.EventName != "SessionStart" {
		t.Fatalf("first prompt EventName = %q, want SessionStart", first.EventName)
	}
	if first.Category == nil || *first.Category != "session_started" {
		t.Fatalf("Category = %v, want session_started", first.Category)
	}
	if first.Title == nil || *first.Title != "Pi session started" {
		t.Fatalf("Title = %v, want \"Pi session started\"", first.Title)
	}
	if first.Message == nil || *first.Message != "You: fix the bug" {
		t.Fatalf("Message = %v, want \"You: fix the bug\"", first.Message)
	}

	second := h.deliverOne(payload)
	if second.EventName != "UserPromptSubmit" {
		t.Fatalf("second prompt EventName = %q, want UserPromptSubmit", second.EventName)
	}
	if second.Title == nil || *second.Title != "Pi session started" {
		t.Fatalf("second Title = %v, want the previous event title", second.Title)
	}
}

func TestAgentStartPublishesNothing(t *testing.T) {
	h := newHarness(t, nil)
	h.deliverNothing(payloadFor("AgentStart"))
}

func TestAgentEndCompletionCooldownAndNewTurn(t *testing.T) {
	h := newHarness(t, nil)
	prompt := payloadFor("UserPromptSubmit")
	prompt.Extra = map[string]any{"prompt": "do the thing"}
	h.deliverOne(prompt)

	completion := payloadFor("AgentEnd")
	completion.Extra = map[string]any{"last_assistant_message": "**All done**"}

	envelope := h.deliverOne(completion)
	if envelope.Category == nil || *envelope.Category != "task_complete" {
		t.Fatalf("Category = %v, want task_complete", envelope.Category)
	}
	if envelope.Title == nil || *envelope.Title != "All done" {
		t.Fatalf("Title = %v, want \"All done\"", envelope.Title)
	}
	if envelope.Message == nil || *envelope.Message != "You: do the thing" {
		t.Fatalf("Message = %v, want the last user prompt", envelope.Message)
	}

	// The same stop inside the cooldown is a duplicate.
	h.deliverNothing(completion)

	// A different turn's text is not a duplicate.
	other := payloadFor("AgentEnd")
	other.Extra = map[string]any{"last_assistant_message": "Something else"}
	h.deliverOne(other)

	// Past the cooldown the same signature publishes again.
	h.advance(6 * time.Second)
	again := h.deliverOne(other)
	if again.Title == nil || *again.Title != "Something else" {
		t.Fatalf("Title after cooldown = %v", again.Title)
	}
}

func TestAgentEndWithoutAssistantTextUsesDefaultTitle(t *testing.T) {
	h := newHarness(t, nil)
	envelope := h.deliverOne(payloadFor("AgentEnd"))
	if envelope.Title == nil || *envelope.Title != "Pi complete" {
		t.Fatalf("Title = %v, want \"Pi complete\"", envelope.Title)
	}
}

func TestTurnEndIsACompletion(t *testing.T) {
	h := newHarness(t, nil)
	envelope := h.deliverOne(payloadFor("TurnEnd"))
	if envelope.EventName != "TurnEnd" || envelope.Category == nil || *envelope.Category != "task_complete" {
		t.Fatalf("TurnEnd envelope = %+v", envelope)
	}
}

func TestSessionEndEnvelope(t *testing.T) {
	h := newHarness(t, nil)
	envelope := h.deliverOne(payloadFor("SessionEnd"))
	if envelope.Type != "session.closed" {
		t.Fatalf("Type = %q, want session.closed", envelope.Type)
	}
	if envelope.Category == nil || *envelope.Category != "session_ended" {
		t.Fatalf("Category = %v, want session_ended", envelope.Category)
	}
	if envelope.Title == nil || *envelope.Title != "Pi session ended" {
		t.Fatalf("Title = %v, want \"Pi session ended\"", envelope.Title)
	}
}

func TestChildSessionStaysOutOfTheInbox(t *testing.T) {
	h := newHarness(t, nil)
	path := writeTranscript(t, `{"type":"session","parentSession":"parent-1"}`)
	withPath := func(eventName string) *HookPayload {
		payload := payloadFor(eventName)
		payload.TranscriptPath = path
		return payload
	}

	h.deliverNothing(withPath("UserPromptSubmit"))
	h.deliverNothing(withPath("SessionEnd"))
	h.deliverNothing(withPath("AgentEnd"))

	// A lineage child still announces its start (the pane takeover is intended).
	if envelope := h.deliverOne(withPath("SessionStart")); envelope.EventName != "SessionStart" {
		t.Fatalf("child SessionStart EventName = %q", envelope.EventName)
	}
}

func TestTranscriptLineageIsCachedPerPath(t *testing.T) {
	h := newHarness(t, nil)
	path := writeTranscript(t, `{"type":"session","parentSessionId":"parent-1"}`)
	payload := payloadFor("UserPromptSubmit")
	payload.TranscriptPath = path

	h.deliverNothing(payload)
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove transcript: %v", err)
	}
	// The verdict is cached for the path, so a later unreadable read keeps it.
	h.deliverNothing(payload)
}

func TestUnreadableTranscriptIsNotAChild(t *testing.T) {
	h := newHarness(t, nil)
	payload := payloadFor("UserPromptSubmit")
	payload.TranscriptPath = "/nonexistent/session.jsonl"
	payload.Extra = map[string]any{"prompt": "hello"}

	if envelope := h.deliverOne(payload); envelope.EventName != "SessionStart" {
		t.Fatalf("EventName = %q, want SessionStart (unknown lineage is not a child)", envelope.EventName)
	}
}

func TestPermissionRequestCarriesAnActionID(t *testing.T) {
	h := newHarness(t, nil)
	payload := payloadFor("PermissionRequest")
	payload.Extra = map[string]any{"tool_name": "bash", "reason": "**rm** -rf build"}

	envelope := h.deliverOne(payload)
	if envelope.ActionID == nil || len(*envelope.ActionID) != 32 {
		t.Fatalf("ActionID = %v, want a generated 32-hex id", envelope.ActionID)
	}
	if envelope.Phase == nil || *envelope.Phase != "waitingForApproval" {
		t.Fatalf("Phase = %v", envelope.Phase)
	}
	if envelope.Category == nil || *envelope.Category != "approval_required" {
		t.Fatalf("Category = %v", envelope.Category)
	}
	if envelope.ToolName == nil || *envelope.ToolName != "bash" {
		t.Fatalf("ToolName = %v", envelope.ToolName)
	}
	if envelope.Subtitle == nil || *envelope.Subtitle != "Answer in terminal" {
		t.Fatalf("Subtitle = %v", envelope.Subtitle)
	}
	if envelope.Message == nil || *envelope.Message != "rm -rf build" {
		t.Fatalf("Message = %v, want the clipped reason", envelope.Message)
	}

	withID := payloadFor("PermissionRequest")
	withID.Extra = map[string]any{"tool_name": "bash", "tool_use_id": "call-7", "description": "needs a shell"}
	second := h.deliverOne(withID)
	if second.ActionID == nil || *second.ActionID != "call-7" {
		t.Fatalf("ActionID = %v, want call-7", second.ActionID)
	}
	if second.Message == nil || *second.Message != "needs a shell" {
		t.Fatalf("Message = %v, want the description fallback", second.Message)
	}
}

func TestPlanReviewCarriesThePlanCard(t *testing.T) {
	h := newHarness(t, nil)
	payload := payloadFor("PlanReview")
	payload.Extra = map[string]any{
		"plan":           "# Ship it\n\nstep one",
		"tool_use_id":    "call-9",
		"plan_file_path": "local://plan.md",
	}

	envelope := h.deliverOne(payload)
	if envelope.ToolName == nil || *envelope.ToolName != "exit_plan_mode" {
		t.Fatalf("ToolName = %v, want exit_plan_mode", envelope.ToolName)
	}
	if envelope.Title == nil || *envelope.Title != "Review Pi's plan" {
		t.Fatalf("Title = %v", envelope.Title)
	}
	if envelope.Message == nil || *envelope.Message != "Ship it" {
		t.Fatalf("Message = %v, want the plan's first prose line", envelope.Message)
	}
	if envelope.InteractivePrompt == nil {
		t.Fatal("InteractivePrompt is nil")
	}
	prompt := envelope.InteractivePrompt
	if prompt.Kind != "plan" || prompt.Plan != "# Ship it\n\nstep one" ||
		prompt.ToolUseID != "call-9" || prompt.PlanFilePath != "local://plan.md" {
		t.Fatalf("InteractivePrompt = %+v", prompt)
	}

	empty := payloadFor("PlanReview")
	empty.Extra = map[string]any{"plan": ""}
	h.deliverNothing(empty)
}

func TestQuestionAskedCarriesTheAskCard(t *testing.T) {
	h := newHarness(t, nil)
	payload := payloadFor("QuestionAsked")
	payload.Extra = map[string]any{
		"tool_use_id": "call-3",
		"tool_input": map[string]any{
			"questions": []any{
				map[string]any{
					"header":   "Pick one",
					"question": "**Which** branch?",
					"multi":    true,
					"options": []any{
						map[string]any{"label": "main", "description": "stable", "preview": "p"},
						map[string]any{"label": "dev"},
						map[string]any{"description": "no label"},
					},
					"recommended": float64(0),
				},
			},
		},
	}

	envelope := h.deliverOne(payload)
	if envelope.ToolName == nil || *envelope.ToolName != "ask" {
		t.Fatalf("ToolName = %v, want ask", envelope.ToolName)
	}
	if envelope.Message == nil || *envelope.Message != "Which branch?" {
		t.Fatalf("Message = %v", envelope.Message)
	}
	prompt := envelope.InteractivePrompt
	if prompt == nil || prompt.Kind != "question" || prompt.ToolUseID != "call-3" || len(prompt.Questions) != 1 {
		t.Fatalf("InteractivePrompt = %+v", prompt)
	}
	question := prompt.Questions[0]
	if question.Header != "Pick one" || !question.MultiSelect || len(question.Options) != 2 {
		t.Fatalf("Question = %+v", question)
	}
	if !question.HasPreview || question.RecommendedIndex == nil || *question.RecommendedIndex != 0 {
		t.Fatalf("Question extras = %+v", question)
	}
	if question.Options[0].Description != "stable" || question.Options[1].Description != "" {
		t.Fatalf("Options = %+v", question.Options)
	}

	noQuestions := payloadFor("QuestionAsked")
	noQuestions.Extra = map[string]any{"tool_input": map[string]any{}}
	h.deliverNothing(noQuestions)
}

func TestPlanResolvedAndQuestionResolvedPublishNoCategory(t *testing.T) {
	h := newHarness(t, nil)

	resolved := h.deliverOne(payloadFor("PlanResolved"))
	if resolved.Category != nil || resolved.InteractivePrompt != nil {
		t.Fatalf("PlanResolved envelope = %+v", resolved)
	}

	withID := payloadFor("QuestionResolved")
	withID.Extra = map[string]any{"tool_use_id": "call-5"}
	question := h.deliverOne(withID)
	if question.InteractivePrompt == nil || question.InteractivePrompt.Kind != "question" ||
		question.InteractivePrompt.ToolUseID != "call-5" {
		t.Fatalf("QuestionResolved prompt = %+v", question.InteractivePrompt)
	}
	if question.Category != nil {
		t.Fatalf("QuestionResolved Category = %v, want absent", *question.Category)
	}

	withoutID := h.deliverOne(payloadFor("QuestionResolved"))
	if withoutID.InteractivePrompt != nil {
		t.Fatalf("QuestionResolved without tool_use_id carries %+v", withoutID.InteractivePrompt)
	}
}

func TestPermissionResolvedResumesTheTurn(t *testing.T) {
	h := newHarness(t, nil)
	prompt := payloadFor("UserPromptSubmit")
	prompt.Extra = map[string]any{"prompt": "deploy it"}
	h.deliverOne(prompt)

	request := payloadFor("PermissionRequest")
	request.Extra = map[string]any{"tool_name": "bash", "tool_use_id": "call-1"}
	h.deliverOne(request)

	resolved := payloadFor("PermissionResolved")
	resolved.Extra = map[string]any{"tool_use_id": "call-1"}
	envelope := h.deliverOne(resolved)

	if envelope.ActionID == nil || *envelope.ActionID != "call-1" {
		t.Fatalf("ActionID = %v, want call-1", envelope.ActionID)
	}
	if envelope.Category == nil || *envelope.Category != "session_started" {
		t.Fatalf("Category = %v, want session_started", envelope.Category)
	}
	if envelope.Title == nil || *envelope.Title != "Pi resumed" {
		t.Fatalf("Title = %v", envelope.Title)
	}
	if envelope.ToolName == nil || *envelope.ToolName != "bash" {
		t.Fatalf("ToolName = %v, want the remembered tool", envelope.ToolName)
	}
	if envelope.Message == nil || *envelope.Message != "You: deploy it" {
		t.Fatalf("Message = %v", envelope.Message)
	}
}

func TestUnknownEventPassesThroughBaseEnvelope(t *testing.T) {
	h := newHarness(t, nil)
	envelope := h.deliverOne(payloadFor("SomethingElse"))
	if envelope.EventName != "SomethingElse" || envelope.Category != nil {
		t.Fatalf("default envelope = %+v", envelope)
	}
}

func TestMissingSessionIDGetsAFreshOne(t *testing.T) {
	h := newHarness(t, nil)
	first := h.deliverOne(&HookPayload{HookEventName: "SessionStart", Cwd: "/work/moshi"})
	second := h.deliverOne(&HookPayload{HookEventName: "SessionStart", Cwd: "/work/moshi"})

	if len(first.SessionID) != 32 || len(second.SessionID) != 32 {
		t.Fatalf("session ids = %q/%q, want two 32-hex ids", first.SessionID, second.SessionID)
	}
	if first.SessionID == second.SessionID {
		t.Fatalf("two id-less sessions share %q", first.SessionID)
	}
}

func TestAskQuestions(t *testing.T) {
	input := map[string]any{
		"questions": []any{
			map[string]any{
				"question":    "Pick",
				"multiSelect": true,
				"options":     []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}},
				"recommended": float64(1),
			},
			map[string]any{"question": "Second", "multiple": true, "recommended": float64(9)},
			map[string]any{"question": ""},
			"not an object",
		},
	}

	questions := askQuestions(input)
	if len(questions) != 2 {
		t.Fatalf("len(questions) = %d, want 2", len(questions))
	}
	if !questions[0].MultiSelect || questions[0].RecommendedIndex == nil || *questions[0].RecommendedIndex != 1 {
		t.Fatalf("first question = %+v", questions[0])
	}
	if !questions[1].MultiSelect {
		t.Fatalf("second question must honour `multiple`: %+v", questions[1])
	}
	if questions[1].RecommendedIndex != nil {
		t.Fatalf("out-of-range recommendation must be dropped: %+v", questions[1])
	}
	if questions[1].Options == nil {
		t.Fatal("Options must be an empty array, never null")
	}
	if got := askQuestions(nil); len(got) != 0 {
		t.Fatalf("askQuestions(nil) = %v, want empty", got)
	}
}

// fakePlanContext is the session surface planFileOnDisk reads.
type fakePlanContext struct {
	cwd        string
	transcript string
	artifacts  string
}

func (f fakePlanContext) Cwd() string            { return f.cwd }
func (f fakePlanContext) TranscriptPath() string { return f.transcript }
func (f fakePlanContext) ArtifactsDir() string   { return f.artifacts }

func TestPlanFileOnDisk(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		context fakePlanContext
		want    string
	}{
		{"empty", "", fakePlanContext{cwd: "/work"}, ""},
		{"absolute", "/tmp/plan.md", fakePlanContext{cwd: "/work"}, "/tmp/plan.md"},
		{"relative to cwd", "plan.md", fakePlanContext{cwd: "/work/moshi"}, "/work/moshi/plan.md"},
		{"local with artifacts dir", "local://plan.md", fakePlanContext{artifacts: "/sessions/abc-artifacts"}, "/sessions/abc-artifacts/local/plan.md"},
		{"local falls back to transcript", "local://plan.md", fakePlanContext{transcript: "/sessions/abc.jsonl"}, "/sessions/abc/local/plan.md"},
		{"local without anything", "local://plan.md", fakePlanContext{}, ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := planFileOnDisk(test.path, test.context); got != test.want {
				t.Fatalf("planFileOnDisk(%q) = %q, want %q", test.path, got, test.want)
			}
		})
	}
}

func TestTranscriptHeaderIsChild(t *testing.T) {
	path := writeTranscript(t, `{"type":"session","parentSession":"parent-1"}`)
	child, known := transcriptHeaderIsChild(path)
	if !known || !child {
		t.Fatalf("child header = %v/%v, want true/true", child, known)
	}

	root := writeTranscript(t, `{"type":"session","id":"root"}`)
	child, known = transcriptHeaderIsChild(root)
	if !known || child {
		t.Fatalf("root header = %v/%v, want false/true", child, known)
	}

	if _, known := transcriptHeaderIsChild("/nonexistent/session.jsonl"); known {
		t.Fatal("unreadable transcript must be unknown, not a verdict")
	}
}

func TestRecordTaskCompletionSuppressesOnlyTheSameSignature(t *testing.T) {
	state := &SessionState{PromptSequence: 1}
	if !recordTaskCompletion(state, "done", 100) {
		t.Fatal("first completion must record")
	}
	if recordTaskCompletion(state, "done", 101) {
		t.Fatal("same signature inside the cooldown must be suppressed")
	}
	if !recordTaskCompletion(state, "other", 101) {
		t.Fatal("a different signature must record")
	}
	if !recordTaskCompletion(state, "other", 106) {
		t.Fatal("the same signature past the cooldown must record")
	}
	if state.CompletedPromptSequence != 1 {
		t.Fatalf("CompletedPromptSequence = %d, want 1", state.CompletedPromptSequence)
	}

	// An empty signature defaults to "pi-complete", so two empty-signature stops
	// inside the cooldown are duplicates.
	defaults := &SessionState{PromptSequence: 1}
	if !recordTaskCompletion(defaults, "", 300) {
		t.Fatal("first empty-signature completion must record")
	}
	if defaults.LastStopSignature != "pi-complete" {
		t.Fatalf("LastStopSignature = %q, want pi-complete", defaults.LastStopSignature)
	}
	if recordTaskCompletion(defaults, "", 301) {
		t.Fatal("empty signature inside the cooldown must be suppressed")
	}
}

// writeSessionFile writes one transcript into <agentDir>/sessions/<cwd-dir>/
// and returns its path; header is the first jsonl line.
func writeSessionFile(t *testing.T, agentDir, cwd, name, header string) string {
	t.Helper()
	dir := filepath.Join(agentDir, "sessions", encodeSessionCwd(cwd))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir sessions: %v", err)
	}
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, []byte(header+"\n{\"type\":\"message\"}\n"), 0o644); err != nil {
		t.Fatalf("write session file: %v", err)
	}
	return file
}

func TestEncodeSessionCwd(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/work/moshi", "--work-moshi--"},
		{"/a/b:c", "--a-b-c--"},
		{"C:\\Users\\me", "--C--Users-me--"},
		{"relative/dir", "--relative-dir--"},
	}
	for _, test := range cases {
		if got := encodeSessionCwd(test.in); got != test.want {
			t.Fatalf("encodeSessionCwd(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

func TestPigSessionsRootPriorityChain(t *testing.T) {
	// Level by level: each higher-priority source shadows everything below.
	t.Run("host info wins", func(t *testing.T) {
		h := newHarness(t, map[string]string{
			"PIG_EXT_HOST_INFO":    fmt.Sprintf(`{"agentDir":%q}`, "/host/agent"),
			"PIG_CODING_AGENT_DIR": "/env/agent",
			"PIG_HOME":             "/home/pig",
		})
		_ = h
		if got := pigSessionsRoot(); got != "/host/agent/sessions" {
			t.Fatalf("pigSessionsRoot = %q, want /host/agent/sessions", got)
		}
	})
	t.Run("coding agent dir next", func(t *testing.T) {
		newHarness(t, map[string]string{
			"PIG_EXT_HOST_INFO":    "",
			"PIG_CODING_AGENT_DIR": "/env/agent",
			"PIG_HOME":             "/home/pig",
		})
		if got := pigSessionsRoot(); got != "/env/agent/sessions" {
			t.Fatalf("pigSessionsRoot = %q", got)
		}
	})
	t.Run("pi agent dir is the pig fallback", func(t *testing.T) {
		newHarness(t, map[string]string{
			"PIG_EXT_HOST_INFO":   "",
			"PI_CODING_AGENT_DIR": "/pi/agent",
			"PIG_HOME":            "/home/pig",
		})
		if got := pigSessionsRoot(); got != "/pi/agent/sessions" {
			t.Fatalf("pigSessionsRoot = %q", got)
		}
	})
	t.Run("pig home appends agent", func(t *testing.T) {
		newHarness(t, map[string]string{"PIG_EXT_HOST_INFO": "", "PIG_HOME": "/home/pig"})
		if got := pigSessionsRoot(); got != "/home/pig/agent/sessions" {
			t.Fatalf("pigSessionsRoot = %q", got)
		}
	})
	t.Run("default home is the pig tree", func(t *testing.T) {
		newHarness(t, map[string]string{"PIG_EXT_HOST_INFO": "", "HOME": "/home/user"})
		if got := pigSessionsRoot(); got != "/home/user/.pig/agent/sessions" {
			t.Fatalf("pigSessionsRoot = %q", got)
		}
	})
	t.Run("host info without agentDir falls through", func(t *testing.T) {
		newHarness(t, map[string]string{
			"PIG_EXT_HOST_INFO":    `{"other":true}`,
			"PIG_CODING_AGENT_DIR": "",
			"PI_CODING_AGENT_DIR":  "",
			"PIG_HOME":             "/home/pig",
		})
		if got := pigSessionsRoot(); got != "/home/pig/agent/sessions" {
			t.Fatalf("pigSessionsRoot = %q", got)
		}
	})
}

func TestResolveTranscriptPathStages(t *testing.T) {
	h := newHarness(t, nil)
	_ = h
	agentDir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", fmt.Sprintf(`{"agentDir":%q}`, agentDir))

	// Stage 1: an explicit session file wins over everything.
	if got, _ := resolveTranscriptPath("/mgr/t.jsonl", map[string]any{"transcript_path": "/ev/t.jsonl"}, "sid", "/work"); got != "/mgr/t.jsonl" {
		t.Fatalf("stage1 = %q, want /mgr/t.jsonl", got)
	}

	// Stage 2: event transcript fields, in priority order.
	for _, key := range []string{"transcript_path", "transcriptPath", "sessionFile", "session_file", "sessionPath"} {
		event := map[string]any{key: "/ev/" + key + ".jsonl"}
		if got, _ := resolveTranscriptPath("", event, "sid", "/work"); got != "/ev/"+key+".jsonl" {
			t.Fatalf("stage2 %s = %q", key, got)
		}
	}

	// Stage 3: the session-id scan finds the transcript in a different cwd dir.
	other := writeSessionFile(t, agentDir, "/other/cwd", "2026-10-25T00-00-00-000Z_sid-9.jsonl", `{"type":"session"}`)
	if got, _ := resolveTranscriptPath("", nil, "sid-9", "/work/moshi"); got != other {
		t.Fatalf("stage3 = %q, want %q", got, other)
	}
	// A sessionID equal to agentSource never scans.
	if got, _ := resolveTranscriptPath("", nil, agentSource, "/nonexistent"); got != "" {
		t.Fatalf("agentSource id must not scan, got %q", got)
	}

	// Stage 4: the newest *.jsonl in this cwd's session directory.
	cwd := "/work/moshi"
	older := writeSessionFile(t, agentDir, cwd, "2026-10-25T00-00-00-000Z_aaa.jsonl", `{"type":"session"}`)
	newer := writeSessionFile(t, agentDir, cwd, "2026-10-25T01-00-00-000Z_bbb.jsonl", `{"type":"session"}`)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(older, past, past); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if got, guessed := resolveTranscriptPath("", nil, "no-such-id", cwd); got != newer || !guessed {
		t.Fatalf("stage4 = %q (guessed %v), want %q guessed", got, guessed, newer)
	}
	// An unknown cwd yields nothing.
	if got, _ := resolveTranscriptPath("", nil, "no-such-id", "/no/dir"); got != "" {
		t.Fatalf("stage4 unknown cwd = %q, want empty", got)
	}
}

func TestStage4ChildSessionIsDetected(t *testing.T) {
	h := newHarness(t, nil)
	_ = h
	agentDir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", fmt.Sprintf(`{"agentDir":%q}`, agentDir))
	cwd := "/work/moshi"
	path := writeSessionFile(t, agentDir, cwd, "2026-10-25T01-00-00-000Z_child1.jsonl", `{"type":"session","parentSession":"parent-1"}`)

	// The stage-4 path is also what lineage detection reads: a transcript the
	// host never handed us still identifies the session as a child. The
	// session id names the file (findSessionFileByID matches the _child1
	// suffix), so resolveTranscriptPath returns it as a trusted stage-4 hit —
	// guessed stays false and the payload needs no explicit flag, exactly like
	// a payload Send() assembles from this resolution.
	resolved, guessed := resolveTranscriptPath("", nil, "child1", cwd)
	if resolved != path || guessed {
		t.Fatalf("stage4 resolved %q (guessed %v), want %q not guessed", resolved, guessed, path)
	}
	payload := payloadFor("UserPromptSubmit")
	payload.SessionID = "child1"
	payload.TranscriptPath = resolved
	h.deliverNothing(payload)
}

func TestGuessedTranscriptPathStaysOutOfSessionState(t *testing.T) {
	h := newHarness(t, nil)
	agentDir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", fmt.Sprintf(`{"agentDir":%q}`, agentDir))
	cwd := "/work/moshi"

	// session_start fired before this session's transcript hit disk: stage 5
	// resolves to the newest *.jsonl under the cwd — here a sibling session's
	// file whose header carries parentSession. The payload flags it as a
	// guess, so SessionStart must not store it in state.TranscriptPath:
	// sessionIsChild falls back to that field and would read the foreign
	// header on the next event, suppressing this session as a false child.
	own := writeSessionFile(t, agentDir, cwd, "2026-10-25T00-00-00-000Z_aaa.jsonl", `{"type":"session","id":"session-1"}`)
	child := writeSessionFile(t, agentDir, cwd, "2026-10-25T01-00-00-000Z_child1.jsonl", `{"type":"session","parentSession":"parent-1"}`)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(own, past, past); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	guess, guessed := resolveTranscriptPath("", nil, "session-1", cwd)
	if guess != child || !guessed {
		t.Fatalf("stage5 guess = %q (guessed %v), want %q guessed", guess, guessed, child)
	}

	payload := payloadFor("SessionStart")
	payload.TranscriptPath = guess
	payload.TranscriptPathGuessed = guessed
	h.deliverOne(payload)
	if got := sessions["session-1"].TranscriptPath; got != "" {
		t.Fatalf("state.TranscriptPath = %q, want empty (guesses never enter state)", got)
	}

	// The next event resolves the same guess, but neither the payload nor
	// the stored state may hand it to lineage detection: this session is
	// not the child the foreign header describes.
	prompt := payloadFor("UserPromptSubmit")
	prompt.TranscriptPath = guess
	prompt.TranscriptPathGuessed = true
	prompt.Extra = map[string]any{"prompt": "hello"}
	if envelope := h.deliverOne(prompt); envelope.EventName != "SessionStart" {
		t.Fatalf("EventName = %q, want SessionStart (foreign transcript must not mark this session a child)", envelope.EventName)
	}
}

func TestSessionTranscriptIsCached(t *testing.T) {
	h := newHarness(t, nil)
	agentDir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", fmt.Sprintf(`{"agentDir":%q}`, agentDir))

	// First event resolves the transcript (here: straight from the payload) and
	// caches it under the session id.
	payload := payloadFor("SessionStart")
	payload.TranscriptPath = "/cached/t.jsonl"
	h.deliverOne(payload)
	if got := sessionTranscripts["session-1"]; got != "/cached/t.jsonl" {
		t.Fatalf("sessionTranscripts = %q, want /cached/t.jsonl", got)
	}

	// A second event carrying no transcript path of its own reuses the cached
	// value — even when the disk fallback chain would resolve to a *different*
	// file. Without the level-0 cache lookup the fallback wins and this fails.
	// (resolveTranscriptPath is what Send() calls while assembling the next
	// payload, so it is the seam where the cache must take effect.)
	other := writeSessionFile(t, agentDir, "/work/moshi", "2026-10-25T00-00-00-000Z_other.jsonl", `{"type":"session"}`)
	got, _ := resolveTranscriptPath("", nil, "session-1", "/work/moshi")
	if got != "/cached/t.jsonl" {
		t.Fatalf("cached path not reused: got %q (disk fallback %q), want /cached/t.jsonl", got, other)
	}

	// A payload carrying a stage-5 guess (flagged by resolveTranscriptPath)
	// must never enter the cache: caching it would resurrect the shadow that
	// blocks the stage-4 id scan.
	guessPayload := payloadFor("SessionStart")
	guessPayload.SessionID = "session-2"
	guessPayload.TranscriptPath = other
	guessPayload.TranscriptPathGuessed = true
	h.deliverOne(guessPayload)
	if got := sessionTranscripts["session-2"]; got != "" {
		t.Fatalf("guessed path entered the cache: sessionTranscripts = %q, want empty", got)
	}
}

func TestAuthoritativeTranscriptPathOverridesCachedGuess(t *testing.T) {
	h := newHarness(t, nil)
	agentDir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", fmt.Sprintf(`{"agentDir":%q}`, agentDir))
	cwd := "/work/moshi"

	// session_start fired before this session's transcript hit disk: the
	// stage-5 cwd fallback resolved to an older session's file. The payload
	// carries it flagged as a guess, so handleEvent must NOT cache it — a
	// cached guess would shadow the stage-4 id scan below.
	stale := writeSessionFile(t, agentDir, cwd, "2026-10-25T00-00-00-000Z_other.jsonl", `{"type":"session"}`)
	guess, guessed := resolveTranscriptPath("", nil, "session-1", cwd)
	if guess != stale || !guessed {
		t.Fatalf("stage5 guess = %q (guessed %v), want %q guessed", guess, guessed, stale)
	}
	payload := payloadFor("SessionStart")
	payload.TranscriptPath = guess
	payload.TranscriptPathGuessed = guessed
	h.deliverOne(payload)
	if got := sessionTranscripts["session-1"]; got != "" {
		t.Fatalf("cached guess = %q, want empty (guesses are never cached)", got)
	}

	// The session's own transcript now lands on disk. A later event with no
	// transcript path at all must reach the stage-4 id scan — if the guess
	// above had entered sessionTranscripts, stage 3 would return the stale
	// file forever. This is the defect the guessed flag fixes.
	authoritative := writeSessionFile(t, agentDir, cwd, "2026-10-25T01-00-00-000Z_session-1.jsonl", `{"type":"session"}`)
	if got, _ := resolveTranscriptPath("", nil, "session-1", cwd); got != authoritative {
		t.Fatalf("stage-4 id scan blocked: got %q, want %q", got, authoritative)
	}

	// An event-carried path still wins over a stale cache entry and upgrades
	// it — seed one through a non-guessed payload first.
	stalePayload := payloadFor("SessionStart")
	stalePayload.SessionID = "session-3"
	stalePayload.TranscriptPath = stale
	h.deliverOne(stalePayload)
	if got := sessionTranscripts["session-3"]; got != stale {
		t.Fatalf("seeded cache = %q, want %q", got, stale)
	}
	event := map[string]any{"transcript_path": authoritative}
	if got, _ := resolveTranscriptPath("", event, "session-3", cwd); got != authoritative {
		t.Fatalf("event-carried path lost to cached guess: got %q, want %q", got, authoritative)
	}
	if got := sessionTranscripts["session-3"]; got != authoritative {
		t.Fatalf("cache not upgraded: got %q, want %q", got, authoritative)
	}
}

// TestStaleCacheReadNeverOverwritesNewerValue is the regression for the
// stale-read write-back race: handleEvent and stage 4 re-read the cache inside
// the lock before writing, so a value resolved before an interleaved
// authoritative stage-1/2 write cannot clobber it.
func TestStaleCacheReadNeverOverwritesNewerValue(t *testing.T) {
	h := newHarness(t, nil)
	agentDir := t.TempDir()
	t.Setenv("PIG_EXT_HOST_INFO", fmt.Sprintf(`{"agentDir":%q}`, agentDir))

	// Interleave 1 (handleEvent): goroutine A resolved the stale X through a
	// stage-3 cache hit; before its handleEvent ran, goroutine B landed the
	// authoritative Y via stage 1/2. The payload carries X flagged as trusted
	// (not guessed), and the unconditional write used to put X back over Y.
	staleX := writeSessionFile(t, agentDir, "/stale/cwd", "2026-10-25T00-00-00-000Z_stale.jsonl", `{"type":"session"}`)
	authY := "/authoritative/session-1.jsonl"
	sessionTranscripts["session-1"] = authY

	payload := payloadFor("SessionStart")
	payload.TranscriptPath = staleX
	payload.TranscriptPathGuessed = false
	h.deliverOne(payload)
	if got := sessionTranscripts["session-1"]; got != authY {
		t.Fatalf("stale payload overwrote newer cache: sessionTranscripts = %q, want %q", got, authY)
	}

	// Interleave 2 (stage 4): goroutine A read an empty stage-3 cache and
	// found the on-disk W; meanwhile goroutine B landed Y. The unconditional
	// stage-4 write used to put W over Y.
	resolvedW := writeSessionFile(t, agentDir, "/work/moshi", "2026-10-25T01-00-00-000Z_session-4.jsonl", `{"type":"session"}`)
	sessionTranscripts["session-4"] = authY
	got, _ := resolveTranscriptPath("", nil, "session-4", "/work/moshi")
	if got != authY {
		t.Fatalf("stage-4 scan overwrote newer cache: resolved %q (scan found %q), want cached %q", got, resolvedW, authY)
	}
	if got := sessionTranscripts["session-4"]; got != authY {
		t.Fatalf("sessionTranscripts = %q, want %q", got, authY)
	}
}

func TestPromptSequenceForSubmit(t *testing.T) {
	cases := []struct {
		state SessionState
		want  int
	}{
		{SessionState{}, 1},
		{SessionState{PromptSequence: 3}, 3},
		{SessionState{PromptSequence: 3, CompletedPromptSequence: 3}, 4},
		{SessionState{PromptSequence: 3, CompletedPromptSequence: 4}, 4},
	}
	for _, test := range cases {
		if got := promptSequenceForSubmit(&test.state); got != test.want {
			t.Fatalf("promptSequenceForSubmit(%+v) = %d, want %d", test.state, got, test.want)
		}
	}
}

// TestSessionIsHeadless covers the ported headless gate (TS L680): a headless
// run (mode != tui, or hasUI false) must not announce itself to moshi.
func TestSessionIsHeadless(t *testing.T) {
	cases := []struct {
		name  string
		event map[string]any
		want  bool
	}{
		{"nil event", nil, false},
		{"empty event", map[string]any{}, false},
		{"tui mode", map[string]any{"mode": "tui"}, false},
		{"json mode is headless", map[string]any{"mode": "json"}, true},
		{"hasUI true", map[string]any{"hasUI": true}, false},
		{"hasUI false is headless", map[string]any{"hasUI": false}, true},
		{"has_ui false is headless", map[string]any{"has_ui": false}, true},
		{"mode wins over hasUI", map[string]any{"mode": "tui", "hasUI": false}, false},
		{"empty mode ignores hasUI", map[string]any{"mode": "", "hasUI": true}, true},
		{"empty mode is headless", map[string]any{"mode": ""}, true},
	}
	for _, test := range cases {
		if got := sessionIsHeadless(test.event); got != test.want {
			t.Errorf("%s: sessionIsHeadless = %v, want %v", test.name, got, test.want)
		}
	}
}

func TestSessionEndCleansSessionAndTranscriptMaps(t *testing.T) {
	h := newHarness(t, nil)
	start := payloadFor("SessionStart")
	start.SessionID = "sess-cleanup"
	start.TranscriptPath = "/tmp/fake-transcript.jsonl"
	_ = h.deliverOne(start)

	stateMu.Lock()
	_, hasSessionBefore := sessions["sess-cleanup"]
	_, hasTranscriptBefore := sessionTranscripts["sess-cleanup"]
	stateMu.Unlock()
	if !hasSessionBefore || !hasTranscriptBefore {
		t.Fatalf("expected session and transcript cache populated before SessionEnd")
	}

	end := payloadFor("SessionEnd")
	end.SessionID = "sess-cleanup"
	_ = h.deliverOne(end)

	stateMu.Lock()
	_, hasSessionAfter := sessions["sess-cleanup"]
	_, hasTranscriptAfter := sessionTranscripts["sess-cleanup"]
	stateMu.Unlock()
	if hasSessionAfter || hasTranscriptAfter {
		t.Fatalf("SessionEnd leaked map entries: sessions=%v transcripts=%v", hasSessionAfter, hasTranscriptAfter)
	}
}

func TestLastAssistantMessageIsolatedPerSession(t *testing.T) {
	remembered := &lastAssistantMessage{}
	remembered.set("sess-a", "reply from A")
	remembered.set("sess-b", "reply from B")

	if got := remembered.take("sess-a"); got != "reply from A" {
		t.Fatalf("take(sess-a) = %q, want %q", got, "reply from A")
	}
	if got := remembered.take("sess-b"); got != "reply from B" {
		t.Fatalf("take(sess-b) = %q, want %q", got, "reply from B")
	}
	if got := remembered.take("sess-a"); got != "" {
		t.Fatalf("second take(sess-a) = %q, want empty", got)
	}
	// Headless events must be filtered before mutating remembered.
	if !sessionIsHeadless(map[string]any{"mode": "json"}) {
		t.Fatal("mode=json must be treated as headless")
	}
	if !sessionIsHeadless(map[string]any{"hasUI": false}) {
		t.Fatal("hasUI=false must be treated as headless")
	}
}

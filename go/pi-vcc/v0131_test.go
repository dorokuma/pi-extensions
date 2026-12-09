package pivcc

import (
	"strings"
	"testing"
)

func TestExtensionMessages_PlacementSearchExpandAndSkip(t *testing.T) {
	sessionFile, entries := writeSessionFile(t,
		`{"type":"custom_message","id":"ext0","parentId":"","customType":"handoff","content":"opening handoff note"}`,
		`{"type":"message","id":"m1","parentId":"ext0","message":{"role":"user","content":"start the migration"}}`,
		`{"type":"custom_message","id":"ext1","parentId":"m1","customType":"bg-job","content":"background build finished cleanly"}`,
		`{"type":"custom_message","id":"ext-skip","parentId":"m1","customType":"skill-hint","content":"secret skipped skill hint"}`,
		`{"type":"custom_message","id":"ext-recall","parentId":"m1","customType":"vcc-recall","content":"previous recall output"}`,
		`{"type":"message","id":"m2","parentId":"ext-recall","message":{"role":"assistant","content":[{"type":"text","text":"migration complete"}]}}`,
		`{"type":"message","id":"m3","parentId":"m2","message":{"role":"user","content":"next turn check"}}`,
		`{"type":"message","id":"m4","parentId":"m3","message":{"role":"assistant","content":[{"type":"text","text":"checking"}]}}`,
	)

	// BuildGlobalIndexByID maps ext0 -> 0 (first counted entry after it) and ext1 -> 0 (preceding counted entry).
	parsedEntries := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		parsedEntries = append(parsedEntries, map[string]any(e))
	}
	byID := BuildGlobalIndexByID(parsedEntries)
	if byID["m1"] != 0 || byID["m2"] != 1 || byID["m3"] != 2 || byID["m4"] != 3 {
		t.Fatalf("counted indices shifted: %#v", byID)
	}
	if byID["ext0"] != 0 || byID["ext1"] != 0 {
		t.Fatalf("extension message refs = %#v, want ext0=0 ext1=0", byID)
	}

	view := OpenRecallViewWithSkip(sessionFile, ScopeAll, fakeManager{branch: entries}, []string{"skill-hint"})

	// Search finds ext0 and ext1 under #0 [ext:<type>], skips skill-hint and vcc-recall.
	handoffOut := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionSearch, Page: 1, Query: "handoff"}}, view, toolPagingHints)
	if !strings.Contains(handoffOut, "#0 [ext:handoff]") {
		t.Fatalf("handoff search output = %q", handoffOut)
	}
	bgOut := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionSearch, Page: 1, Query: "background build"}}, view, toolPagingHints)
	if !strings.Contains(bgOut, "#0 [ext:bg-job]") {
		t.Fatalf("bg-job search output = %q", bgOut)
	}
	skipOut := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionSearch, Page: 1, Query: "skipped skill hint"}}, view, toolPagingHints)
	if !strings.HasPrefix(skipOut, "No matches") {
		t.Fatalf("skipCustomTypes leaked into recall: %q", skipOut)
	}
	recallOut := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionSearch, Page: 1, Query: "previous recall output"}}, view, toolPagingHints)
	if !strings.HasPrefix(recallOut, "No matches") {
		t.Fatalf("vcc-recall output should not be indexed: %q", recallOut)
	}

	// Expand #0 shows ext0 before #0 [user] and ext1 after #0 [user] in reading order.
	expanded := RunRecall(RecallRequest{Action: RecallAction{Kind: ActionExpand, Indices: []int{0}}}, view, toolPagingHints)
	idxBefore := strings.Index(expanded, "#0 [ext:handoff]")
	idxMain := strings.Index(expanded, "#0 [user]")
	idxAfter := strings.Index(expanded, "#0 [ext:bg-job]")
	if idxBefore < 0 || idxMain < 0 || idxAfter < 0 || !(idxBefore < idxMain && idxMain < idxAfter) {
		t.Fatalf("expand order wrong (before=%d main=%d after=%d):\n%s", idxBefore, idxMain, idxAfter, expanded)
	}
}

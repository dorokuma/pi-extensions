package pivcc

import (
	"strings"
	"testing"
)

func TestExtState_IsKeyedPerExtension(t *testing.T) {
	first, second := Extension(), Extension()
	defer func() {
		extensionStatesMu.Lock()
		delete(extensionStates, first)
		delete(extensionStates, second)
		extensionStatesMu.Unlock()
	}()
	if extStateOf(first) == extStateOf(second) {
		t.Fatal("two extensions share one state")
	}
	if extStateOf(first) != stateFor(first) {
		t.Fatal("extStateOf(first) != stateFor(first)")
	}
}

func TestExtState_LastStatsIsCopied(t *testing.T) {
	state := &extensionState{}
	if _, ok := state.lastStatsRead(); ok {
		t.Fatal("a fresh state reports stats")
	}
	state.setLastStats(CompactionStats{Summarized: 2, KeptUserTurns: 1, TotalUserTurns: 3})
	read, ok := state.lastStatsRead()
	if !ok || read.Summarized != 2 {
		t.Fatalf("stats = %#v (ok=%v)", read, ok)
	}
	read.Summarized = 99
	read.KeptUserTurns = 99
	again, _ := state.lastStatsRead()
	if again.Summarized != 2 || again.KeptUserTurns != 1 {
		t.Fatalf("the state was mutated through the returned copy: %#v", again)
	}
}

func TestExtState_PendingFollowUpLifecycle(t *testing.T) {
	state := &extensionState{}
	if prompt, ok := state.takePendingFollowUp(); ok || prompt != "" {
		t.Fatalf("take on a fresh state = (%q, %v)", prompt, ok)
	}
	state.setPendingFollowUp("now run the tests")
	if prompt, ok := state.takePendingFollowUp(); !ok || prompt != "now run the tests" {
		t.Fatalf("take = (%q, %v)", prompt, ok)
	}
	if _, ok := state.takePendingFollowUp(); ok {
		t.Fatal("a second take still reported a prompt")
	}
	state.setPendingFollowUp("again")
	state.setPendingFollowUp("")
	if _, ok := state.takePendingFollowUp(); ok {
		t.Fatal("an empty prompt was stored")
	}
}

func TestExtState_FormatCompactionStats(t *testing.T) {
	stats := CompactionStats{Summarized: 2, KeptUserTurns: 1, TotalUserTurns: 3, KeptTokensEst: 32, SmartKeepAdjusted: true}
	text := FormatCompactionStats(stats)
	for _, want := range []string{"pi-vcc: kept", "1/3", "~32 tok", "summarized 2", "smart-keep"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q is missing %q", text, want)
		}
	}
	budget := FormatCompactionStats(CompactionStats{
		Summarized: 3, KeptTokensEst: 1500, BudgetCut: string(BudgetCutNoAnchor),
	})
	if !strings.Contains(budget, "no user anchor") {
		t.Fatalf("a budget cut toast lost its reason: %q", budget)
	}
	if !strings.Contains(budget, "1.5k") {
		t.Fatalf("the token formatter did not abbreviate: %q", budget)
	}
}

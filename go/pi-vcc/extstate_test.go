package pivcc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecallPendingSidecar_SessionSwitchRegression(t *testing.T) {
	state := &extensionState{}
	if err := state.armRecallPendingFor("", "A"); err != nil {
		t.Fatal(err)
	}
	if ok, err := state.consumeRecallReminderSlotFor("", "B"); err != nil || ok {
		t.Fatalf("B consumed A's reminder: ok=%v err=%v", ok, err)
	}
	if ok, err := state.consumeRecallReminderSlotFor("", "A"); err != nil || !ok {
		t.Fatalf("A lost its reminder after A -> B -> A: ok=%v err=%v", ok, err)
	}
}

func TestRecallPendingSidecar_RejectsSymlinks(t *testing.T) {
	for _, kind := range []string{"directory", "file"} {
		t.Run(kind, func(t *testing.T) {
			agent := t.TempDir()
			t.Setenv("PI_CODING_AGENT_DIR", agent)
			file := filepath.Join(t.TempDir(), "a.jsonl")
			target := t.TempDir()
			path := recallSidecarPath(file)
			if kind == "directory" {
				if err := os.Symlink(target, filepath.Join(agent, "state")); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				target = filepath.Join(target, "untouched")
				if err := os.WriteFile(target, []byte("SENTINEL"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			state := &extensionState{}
			if err := state.armRecallPendingFor(file, "A"); err == nil {
				t.Fatal("write accepted symlink")
			}
			if _, err := state.isRecallPendingFor(file, "A"); err == nil {
				t.Fatal("read accepted symlink")
			}
			if err := state.clearRecallPendingFor(file, "A"); err == nil {
				t.Fatal("remove accepted symlink")
			}
			if kind == "file" {
				data, err := os.ReadFile(target)
				if err != nil || string(data) != "SENTINEL" {
					t.Fatalf("target mutated: %q %v", data, err)
				}
			} else {
				entries, err := os.ReadDir(target)
				if err != nil || len(entries) != 0 {
					t.Fatalf("wrote outside private directory: %v %v", entries, err)
				}
			}
		})
	}
}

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

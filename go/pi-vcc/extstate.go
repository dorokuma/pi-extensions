package pivcc

import (
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// The mutable state the compaction hook keeps between events, ported from
// before-compact.ts's module-level variables:
//
//	let lastStats: CompactionStats | null = null;
//	let lastCompactWasPiVcc = false;
//	let pendingFollowUpPrompt: string | null = null;
type extensionState struct {
	mu                  sync.Mutex
	lastStats           *CompactionStats
	lastCompactWasPiVcc bool
	pendingFollowUp     string
	hasPendingFollowUp  bool
}

var (
	extensionStatesMu sync.Mutex
	extensionStates   = map[*sdk.Extension]*extensionState{}
)

func stateFor(ext *sdk.Extension) *extensionState {
	extensionStatesMu.Lock()
	defer extensionStatesMu.Unlock()
	state, ok := extensionStates[ext]
	if !ok {
		state = &extensionState{}
		extensionStates[ext] = state
	}
	return state
}

func extStateOf(ext *sdk.Extension) *extensionState {
	return stateFor(ext)
}

func (s *extensionState) setLastStats(stats CompactionStats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := stats
	s.lastStats = &copied
}

func (s *extensionState) lastStatsRead() (CompactionStats, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastStats == nil {
		return CompactionStats{}, false
	}
	return *s.lastStats, true
}

func (s *extensionState) setLastCompactWasPiVcc(value bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastCompactWasPiVcc = value
}

func (s *extensionState) getLastCompactWasPiVcc() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCompactWasPiVcc
}

func (s *extensionState) setPendingFollowUp(prompt string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if prompt == "" {
		s.pendingFollowUp = ""
		s.hasPendingFollowUp = false
		return
	}
	s.pendingFollowUp = prompt
	s.hasPendingFollowUp = true
}

func (s *extensionState) takePendingFollowUp() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prompt, ok := s.pendingFollowUp, s.hasPendingFollowUp
	s.pendingFollowUp = ""
	s.hasPendingFollowUp = false
	return prompt, ok
}

// notifyLater is before-compact.ts scheduleCompactionStatsNotify(): the toast
// lands 500ms later so the UI settles first.
func notifyLater(ctx sdk.Context, message, level string) {
	time.AfterFunc(500*time.Millisecond, func() {
		defer func() { _ = recover() }()
		ctx.Notify(message, level)
	})
}

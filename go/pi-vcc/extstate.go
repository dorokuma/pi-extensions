package pivcc

import (
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// The mutable state the compaction hook keeps between events, ported from
// before-compact.ts's module-level variables:
//
//	let lastStats: CompactionStats | null = null;
//	let lastCompactWasPiVcc = false;
//	let pendingFollowUpPrompt: string | null = null;
//
// MaxPostCompactReminderInjections caps how many LLM requests a post-compaction
// recall reminder is appended to before the watermark gives up (a restricted
// session may never be able to call vcc_recall).
const MaxPostCompactReminderInjections = 3

type extensionState struct {
	mu                  sync.Mutex
	lastStats           *CompactionStats
	lastCompactWasPiVcc bool
	pendingFollowUp     string
	hasPendingFollowUp  bool

	// Post-compaction recall watermark (v0.3.0): armed when a pi-vcc
	// compaction lands, cleared by the first vcc_recall call.
	recallPending            bool
	recallPendingSessionID   string
	recallReminderInjections int
}

// armRecallPending arms the post-compaction recall reminder for a session.
func (s *extensionState) armRecallPending(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recallPending = true
	s.recallPendingSessionID = sessionID
	s.recallReminderInjections = 0
}

// clearRecallPending disarms the post-compaction recall reminder.
func (s *extensionState) clearRecallPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recallPending = false
	s.recallPendingSessionID = ""
	s.recallReminderInjections = 0
}

// isRecallPending reports whether a compaction awaits a vcc_recall call.
func (s *extensionState) isRecallPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recallPending
}

// consumeRecallReminderSlot takes one reminder injection slot. A session switch
// (both ids known and different) or reaching the injection cap clears the
// watermark and returns false.
func (s *extensionState) consumeRecallReminderSlot(currentSessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.recallPending {
		return false
	}
	if s.recallPendingSessionID != "" && currentSessionID != "" && s.recallPendingSessionID != currentSessionID {
		s.recallPending = false
		s.recallPendingSessionID = ""
		s.recallReminderInjections = 0
		return false
	}
	if s.recallReminderInjections >= MaxPostCompactReminderInjections {
		s.recallPending = false
		s.recallPendingSessionID = ""
		s.recallReminderInjections = 0
		return false
	}
	s.recallReminderInjections++
	return true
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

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

	recallByKey map[string]*sessionRecallState
	softByKey   map[string]*sessionSoftCompactState
}

type sessionRecallState struct {
	injections                int
	summaryHash, reminderText string
}

func (s *extensionState) armRecallPendingFor(file, id string) error {
	key, file, err := recallKey(file, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if file != "" {
		if err := writeRecallSidecar(file, 0); err != nil {
			return err
		}
	}
	if s.recallByKey == nil {
		s.recallByKey = map[string]*sessionRecallState{}
	}
	s.recallByKey[key] = &sessionRecallState{}
	return nil
}

func (s *extensionState) clearRecallPendingFor(file, id string) error {
	key, file, err := recallKey(file, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if file != "" {
		if err := removeRecallSidecar(file); err != nil {
			return err
		}
	}
	delete(s.recallByKey, key)
	return nil
}

// Called only with mu held. A miss for B never touches A.
func (s *extensionState) recallFor(key, file string) (*sessionRecallState, error) {
	if r := s.recallByKey[key]; r != nil {
		return r, nil
	}
	if file == "" {
		return nil, nil
	}
	r, err := readRecallSidecar(file)
	if err != nil || r == nil {
		return r, err
	}
	if s.recallByKey == nil {
		s.recallByKey = map[string]*sessionRecallState{}
	}
	s.recallByKey[key] = r
	return r, nil
}

func (s *extensionState) isRecallPendingFor(file, id string) (bool, error) {
	key, file, err := recallKey(file, id)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.recallFor(key, file)
	return r != nil, err
}

func (s *extensionState) consumeRecallReminderSlotFor(file, id string) (bool, error) {
	key, file, err := recallKey(file, id)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.recallFor(key, file)
	if err != nil || r == nil {
		return false, err
	}
	if r.injections >= MaxPostCompactReminderInjections {
		if file != "" {
			if err := removeRecallSidecar(file); err != nil {
				return false, err
			}
		}
		delete(s.recallByKey, key)
		return false, nil
	}
	if file != "" {
		if err := writeRecallSidecar(file, r.injections+1); err != nil {
			return false, err
		}
	}
	r.injections++
	return true, nil
}

// Access requires mu. Soft-compaction guards are isolated by the same key as
// recall, but remain memory-only and never enter the sidecar.
func (s *extensionState) softFor(key string) *sessionSoftCompactState {
	if s.softByKey == nil {
		s.softByKey = map[string]*sessionSoftCompactState{}
	}
	if s.softByKey[key] == nil {
		s.softByKey[key] = &sessionSoftCompactState{}
	}
	return s.softByKey[key]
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

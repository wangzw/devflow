package notify

import (
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/session"
)

const wakeConfirmWindow = 5 * time.Minute

type wakePending struct {
	Number   int64
	Deadline time.Time
}

type wakeSessionState struct {
	latestNumber  int64
	latestSentAt  time.Time
	lastSuccessAt time.Time
	recent        map[int64]time.Time
	pending       *wakePending
	ineffective   bool
}

type wakeState struct {
	m      *module
	clock  clock.Clock
	logger *slog.Logger

	mu       sync.Mutex
	sessions map[session.SessionID]*wakeSessionState

	addressOnce sync.Once
	address     *wakeAddressState
}

func newWakeState(m *module) *wakeState {
	clk := m.clock
	if clk == nil {
		clk = clock.Real()
	}
	logger := m.logger
	if logger == nil {
		logger = slog.Default()
	}
	return &wakeState{
		m:        m,
		clock:    clk,
		logger:   logger,
		sessions: make(map[session.SessionID]*wakeSessionState),
	}
}

func (m *module) wakeState() *wakeState {
	if m == nil {
		return newWakeState(&module{})
	}
	m.wakeStateOnce.Do(func() {
		m.wakeStateVal = newWakeState(m)
	})
	return m.wakeStateVal
}

func (m *module) wakeAddresses() *wakeAddressState {
	if m == nil {
		return nil
	}
	return m.wakeState().addressState()
}

func (w *wakeState) addressState() *wakeAddressState {
	w.addressOnce.Do(func() {
		w.address = newWakeAddressState(w.m)
	})
	return w.address
}

func (w *wakeState) stateLocked(sid session.SessionID) *wakeSessionState {
	state, ok := w.sessions[sid]
	if !ok {
		state = &wakeSessionState{}
		w.sessions[sid] = state
	}
	return state
}

func (w *wakeState) logIneffective(sid session.SessionID, reason string) {
	w.logger.Warn("notify: peers wake ineffective", "session", int64(sid), "reason", reason)
}

func (w *wakeState) expireLocked(state *wakeSessionState, now time.Time) bool {
	if state.ineffective || state.latestSentAt.IsZero() {
		return false
	}
	if now.Sub(state.latestSentAt) > wakeConfirmWindow {
		state.ineffective = true
		return true
	}
	return false
}

func (w *wakeState) pruneRecentLocked(state *wakeSessionState, now time.Time) {
	for number, sentAt := range state.recent {
		if now.Sub(sentAt) > wakeConfirmWindow {
			delete(state.recent, number)
		}
	}
}

func (w *wakeState) recordSuccess(sid session.SessionID, number int64) {
	now := w.clock.Now()
	var expired bool
	w.mu.Lock()
	state := w.stateLocked(sid)
	expired = w.expireLocked(state, now)
	w.pruneRecentLocked(state, now)
	if state.recent == nil {
		state.recent = make(map[int64]time.Time)
	}
	state.recent[number] = now
	state.latestNumber = number
	state.latestSentAt = now
	state.lastSuccessAt = now
	w.mu.Unlock()
	if expired {
		w.logIneffective(sid, "timeout")
	}
}

func (w *wakeState) markIneffective(sid session.SessionID, reason string) bool {
	w.mu.Lock()
	state := w.stateLocked(sid)
	if state.ineffective {
		w.mu.Unlock()
		return false
	}
	state.ineffective = true
	w.mu.Unlock()
	w.logIneffective(sid, reason)
	return true
}

func (w *wakeState) matchWoken(sid session.SessionID, woken int64) bool {
	now := w.clock.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	state, ok := w.sessions[sid]
	if !ok {
		return false
	}
	sentAt, ok := state.recent[woken]
	if !ok {
		return false
	}
	return now.Sub(sentAt) <= wakeConfirmWindow
}

func (w *wakeState) confirmWake(sid session.SessionID, woken int64) bool {
	now := w.clock.Now()
	var logged bool
	w.mu.Lock()
	state, ok := w.sessions[sid]
	if !ok {
		w.mu.Unlock()
		return false
	}
	logged = w.expireLocked(state, now)
	w.pruneRecentLocked(state, now)
	sentAt, matched := state.recent[woken]
	if matched && now.Sub(sentAt) > wakeConfirmWindow {
		delete(state.recent, woken)
		matched = false
	}
	if matched {
		state.recent = nil
		state.latestSentAt = time.Time{}
		state.ineffective = false
	}
	w.mu.Unlock()
	if logged {
		w.logIneffective(sid, "timeout")
	}
	return matched
}

func (w *wakeState) lastSuccess(sid session.SessionID) (int64, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state, ok := w.sessions[sid]; ok {
		return state.latestNumber, state.lastSuccessAt
	}
	return 0, time.Time{}
}

func (w *wakeState) lastSuccessNumber(sid session.SessionID) int64 {
	number, _ := w.lastSuccess(sid)
	return number
}

func (w *wakeState) expireSession(sid session.SessionID) bool {
	now := w.clock.Now()
	var logged bool
	w.mu.Lock()
	state, ok := w.sessions[sid]
	if !ok {
		w.mu.Unlock()
		return false
	}
	logged = w.expireLocked(state, now)
	w.pruneRecentLocked(state, now)
	ineffective := state.ineffective
	w.mu.Unlock()
	if logged {
		w.logIneffective(sid, "timeout")
	}
	return ineffective
}

func (w *wakeState) setPendingWake(sid session.SessionID, number int64, deadline time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state := w.stateLocked(sid)
	state.pending = &wakePending{Number: number, Deadline: deadline}
}

func (w *wakeState) pendingWake(sid session.SessionID) (wakePending, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state, ok := w.sessions[sid]
	if !ok || state.pending == nil {
		return wakePending{}, false
	}
	return *state.pending, true
}

func (w *wakeState) clearPendingWake(sid session.SessionID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state, ok := w.sessions[sid]; ok {
		state.pending = nil
	}
}

func (w *wakeState) hasDuePending(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, state := range w.sessions {
		if state.pending != nil && !state.pending.Deadline.After(now) {
			return true
		}
	}
	return false
}

func (w *wakeState) takeDuePending(now time.Time) []session.SessionID {
	w.mu.Lock()
	defer w.mu.Unlock()
	var ids []session.SessionID
	for sid, state := range w.sessions {
		if state.pending != nil && !state.pending.Deadline.After(now) {
			state.pending = nil
			ids = append(ids, sid)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (w *wakeState) status(sid session.SessionID, savedAddress string) Wake {
	var ineffective bool
	if w.m.peers != nil {
		ineffective = w.expireSession(sid)
	}
	if w.m.effectiveSubscription(sid) {
		return WakeSubscription
	}
	if w.m.peers == nil {
		return WakeNone
	}
	if savedAddress == "" || !w.addressState().addressValid(sid, savedAddress) {
		return WakeNone
	}
	registered := w.m.peers.Registered()
	if !registered || ineffective {
		return WakeIneffective
	}
	return WakePeers
}

func (m *module) wakeStatus(sid session.SessionID, savedAddress string) Wake {
	if m == nil {
		return WakeNone
	}
	return m.wakeState().status(sid, savedAddress)
}

func (m *module) wakeActive(sid session.SessionID, savedAddress string) bool {
	switch m.wakeStatus(sid, savedAddress) {
	case WakeSubscription, WakePeers:
		return true
	default:
		return false
	}
}

func (m *module) confirmWakeNumber(sid session.SessionID, woken int64) bool {
	if m == nil || m.peers == nil {
		return false
	}
	return m.wakeState().confirmWake(sid, woken)
}

func (m *module) matchWakeNumber(sid session.SessionID, woken int64) bool {
	if m == nil || m.peers == nil {
		return false
	}
	return m.wakeState().matchWoken(sid, woken)
}

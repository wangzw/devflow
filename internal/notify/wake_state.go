package notify

import (
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/session"
)

const (
	// wakeConfirmWindow is how long a successful wake number stays confirmable
	// and how long the latest successful wake waits for a matching woken.
	wakeConfirmWindow = 5 * time.Minute
)

// wakePending is the coalesced send state of one session.
type wakePending struct {
	Number   int64
	Deadline time.Time
}

// wakeSessionState holds the wake confirmation state of one session.
type wakeSessionState struct {
	latestNumber  int64
	latestSentAt  time.Time
	lastSuccessAt time.Time
	recent        map[int64]time.Time
	pending       *wakePending
	ineffective   bool
}

// wakeState holds the in-memory wake confirmation state for all sessions.
// All state lives only in memory and is reset when a module is recreated.
type wakeState struct {
	m      *module
	clock  clock.Clock
	logger *slog.Logger

	mu       sync.Mutex
	sessions map[session.SessionID]*wakeSessionState

	addressOnce sync.Once
	address     *wakeAddressState
}

var (
	moduleWakeStates sync.Map // *module -> *wakeState
)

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

// wakeState returns the per-module wake state, creating it on first use.
func (m *module) wakeState() *wakeState {
	if m == nil {
		return newWakeState(&module{})
	}
	if state, ok := moduleWakeStates.Load(m); ok {
		return state.(*wakeState)
	}
	created := newWakeState(m)
	actual, _ := moduleWakeStates.LoadOrStore(m, created)
	return actual.(*wakeState)
}

// wakeAddresses returns the per-module address state shared by listing,
// sending and wake status calculations.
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

// expireLocked marks the session ineffective when more than five minutes have
// passed since its latest successful wake without a matching confirmation.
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

// recordSuccess records a successful wake send for sid and restarts the
// confirmation window. It does not clear an existing ineffective marker.
func (w *wakeState) recordSuccess(sid session.SessionID, number int64) {
	now := w.clock.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	state := w.stateLocked(sid)
	w.pruneRecentLocked(state, now)
	if state.recent == nil {
		state.recent = make(map[int64]time.Time)
	}
	state.recent[number] = now
	state.latestNumber = number
	state.latestSentAt = now
	state.lastSuccessAt = now
}

// markIneffective immediately marks the session wake channel ineffective, for
// example after a send error that does not invalidate the address. The
// transition is logged once until a matching woken restores the session.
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

// matchWoken reports whether woken matches a successful wake sent to sid
// within the confirmation window. It does not change state.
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

// confirmWake applies a woken confirmation after the query transaction has
// committed. A matching number sent within the confirmation window clears the
// ineffective marker and all tracked confirmation timing. Missing, mismatched
// or expired confirmations are ignored.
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

// lastSuccess returns the latest successful wake number and send time for sid.
// The number is retained after confirmation to prevent duplicate wakes, and
// the send time is the anchor of the fifteen-second coalescing window, so a
// confirmation that clears confirmation timing does not reset it.
func (w *wakeState) lastSuccess(sid session.SessionID) (int64, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state, ok := w.sessions[sid]; ok {
		return state.latestNumber, state.lastSuccessAt
	}
	return 0, time.Time{}
}

// lastSuccessNumber returns the latest successful wake number sent to sid.
// The number is retained after confirmation to prevent duplicate wakes.
func (w *wakeState) lastSuccessNumber(sid session.SessionID) int64 {
	number, _ := w.lastSuccess(sid)
	return number
}

// expireSession evaluates the confirmation window at the current time, drops
// expired wake numbers and returns whether the session is ineffective.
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

// setPendingWake records the coalesced pending send state for sid.
func (w *wakeState) setPendingWake(sid session.SessionID, number int64, deadline time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state := w.stateLocked(sid)
	state.pending = &wakePending{Number: number, Deadline: deadline}
}

// pendingWake returns the coalesced pending send state for sid.
func (w *wakeState) pendingWake(sid session.SessionID) (wakePending, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state, ok := w.sessions[sid]
	if !ok || state.pending == nil {
		return wakePending{}, false
	}
	return *state.pending, true
}

// clearPendingWake drops the coalesced pending send state for sid.
func (w *wakeState) clearPendingWake(sid session.SessionID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state, ok := w.sessions[sid]; ok {
		state.pending = nil
	}
}

// hasDuePending reports whether any session's coalesced send deadline has
// been reached at now.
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

// takeDuePending removes and returns the sessions whose coalesced send
// deadlines have been reached at now, in session order.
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

// status computes the wake state of sid from its saved address, the address
// state, the peers registration state and the wake confirmation state. The
// five-minute timeout is evaluated at call time.
func (w *wakeState) status(sid session.SessionID, savedAddress string) Wake {
	if w.m.peers == nil {
		return WakeNone
	}
	if savedAddress == "" || !w.addressState().addressValid(sid, savedAddress) {
		return WakeNone
	}
	ineffective := w.expireSession(sid)
	registered := w.m.peers.Registered()
	if !registered || ineffective {
		return WakeIneffective
	}
	return WakePeers
}

// wakeStatus computes the unified wake state used by ReadStates and
// notify.events. Peers disabled always reports WakeNone.
func (m *module) wakeStatus(sid session.SessionID, savedAddress string) Wake {
	if m == nil || m.peers == nil {
		return WakeNone
	}
	return m.wakeState().status(sid, savedAddress)
}

// wakeActive reports the notify.events wake flag, which is true exactly when
// the unified wake state is WakePeers.
func (m *module) wakeActive(sid session.SessionID, savedAddress string) bool {
	return m.wakeStatus(sid, savedAddress) == WakePeers
}

// confirmWakeNumber applies a committed woken confirmation for sid.
func (m *module) confirmWakeNumber(sid session.SessionID, woken int64) bool {
	if m == nil || m.peers == nil {
		return false
	}
	return m.wakeState().confirmWake(sid, woken)
}

// matchWakeNumber reports whether woken would confirm a wake for sid without
// changing state, for use inside the query transaction.
func (m *module) matchWakeNumber(sid session.SessionID, woken int64) bool {
	if m == nil || m.peers == nil {
		return false
	}
	return m.wakeState().matchWoken(sid, woken)
}

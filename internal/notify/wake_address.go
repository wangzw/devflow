package notify

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
)

const (
	// wakeRereportMessage is the exact peers message sent to an address in
	// the dedicated topic that is not bound to any session.
	wakeRereportMessage = "Report your peers address again."
	// wakeListMinInterval limits restricted dedicated-topic listings.
	wakeListMinInterval = time.Minute
)

// wakeQueryCheck is the result of checking a querying session's saved
// address against the in-memory address state inside the query transaction.
// List reports whether the caller should list the dedicated topic once
// after the transaction commits.
type wakeQueryCheck struct {
	SavedAddress string
	Invalid      bool
	List         bool
}

// wakeAddressState holds the in-memory peer address state and coordinates
// dedicated-topic listings. Address states are keyed by address; each
// session also remembers the most recent address judged invalid for it.
// Address and topic state lives only in memory and is cleared on restart.
type wakeAddressState struct {
	db      *gorm.DB
	session session.Service
	peers   peers.Service
	clock   clock.Clock
	logger  *slog.Logger

	mu             sync.Mutex
	seen           map[string]bool
	invalid        map[string]bool
	sessionInvalid map[session.SessionID]string
	reported       map[string]bool

	listMu     sync.Mutex
	listed     bool
	lastListed time.Time
}

func newWakeAddressState(m *module) *wakeAddressState {
	clk := m.clock
	if clk == nil {
		clk = clock.Real()
	}
	logger := m.logger
	if logger == nil {
		logger = slog.Default()
	}
	return &wakeAddressState{
		db:             m.db,
		session:        m.session,
		peers:          m.peers,
		clock:          clk,
		logger:         logger,
		seen:           make(map[string]bool),
		invalid:        make(map[string]bool),
		sessionInvalid: make(map[session.SessionID]string),
		reported:       make(map[string]bool),
	}
}

// addressValid reports whether address is non-empty and not currently
// invalid. A session's old invalid state does not apply to a different
// saved address, so validity is decided per address.
func (a *wakeAddressState) addressValid(_ session.SessionID, address string) bool {
	if address == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.invalid[address]
}

// addressInvalid reports whether address is currently invalid. An empty
// address has no wake channel and is not reported as invalid.
func (a *wakeAddressState) addressInvalid(_ session.SessionID, address string) bool {
	if address == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.invalid[address]
}

// markAddressInvalid records address as invalid for sid and by address.
// The log entry carries the session ID and never the address.
func (a *wakeAddressState) markAddressInvalid(sid session.SessionID, address string) {
	if address == "" {
		return
	}
	a.mu.Lock()
	a.invalid[address] = true
	a.sessionInvalid[sid] = address
	a.mu.Unlock()
	a.logger.Warn("notify: peers address invalid", "session", int64(sid))
}

// reportPeersAddress reports whether the querying session with saved
// address should be asked to report its address again. It is true only
// when the address is invalid and the service is registered.
func (a *wakeAddressState) reportPeersAddress(_ session.SessionID, saved string) bool {
	if saved == "" {
		return false
	}
	a.mu.Lock()
	invalid := a.invalid[saved]
	a.mu.Unlock()
	if !invalid {
		return false
	}
	return a.registered()
}

func (a *wakeAddressState) registered() bool {
	return a.peers != nil && a.peers.Registered()
}

// listAfterRegistration lists the dedicated topic once after a successful
// registration. This listing is exempt from the minute limit but still
// advances the last listing time. Errors are logged and returned.
func (a *wakeAddressState) listAfterRegistration(ctx context.Context) error {
	_, err := a.list(ctx, true)
	return err
}

// listBeforeSend lists the dedicated topic before an imminent wake send
// when it has not been listed in the past minute. It returns true when this
// call attempted a listing, including a failed attempt.
func (a *wakeAddressState) listBeforeSend(ctx context.Context) bool {
	attempted, _ := a.list(ctx, false)
	return attempted
}

// listAfterSendError lists the dedicated topic after a wake send error at
// most once per minute. It shares the minute limit and timestamp with all
// other restricted listings.
func (a *wakeAddressState) listAfterSendError(ctx context.Context) bool {
	attempted, _ := a.list(ctx, false)
	return attempted
}

// checkQuery reads the caller's saved address inside tx and compares it
// with the session's latest invalid address. It clears an invalid record
// that no longer matches the saved address, and reports whether a post-commit
// listing is needed: same invalid address, service registered, and no
// listing in the past minute.
func (a *wakeAddressState) checkQuery(tx *gorm.DB, sid session.SessionID) (wakeQueryCheck, error) {
	saved, err := a.session.PeersAddress(tx, sid)
	if err != nil {
		return wakeQueryCheck{}, err
	}
	now := a.clock.Now()

	a.mu.Lock()
	last := a.sessionInvalid[sid]
	if saved == "" || !a.invalid[saved] {
		if last != "" {
			delete(a.sessionInvalid, sid)
			if last != saved {
				delete(a.invalid, last)
				delete(a.seen, last)
			}
		}
		a.mu.Unlock()
		return wakeQueryCheck{SavedAddress: saved}, nil
	}
	if last != "" && last != saved {
		delete(a.invalid, last)
		delete(a.seen, last)
	}
	a.sessionInvalid[sid] = saved
	a.mu.Unlock()

	check := wakeQueryCheck{SavedAddress: saved, Invalid: true}
	if a.registered() {
		a.listMu.Lock()
		allowed := !a.listed || now.Sub(a.lastListed) >= wakeListMinInterval
		a.listMu.Unlock()
		check.List = allowed
	}
	return check, nil
}

// recoverAfterQuery performs the single post-commit listing requested by
// checkQuery using the query request's context. It waits only for that
// listing and never for wake sending.
func (a *wakeAddressState) recoverAfterQuery(ctx context.Context, check wakeQueryCheck) error {
	if !check.List {
		return nil
	}
	_, err := a.list(ctx, false)
	return err
}

func (a *wakeAddressState) list(ctx context.Context, postRegistration bool) (bool, error) {
	if a.peers == nil {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := a.clock.Now()
	a.listMu.Lock()
	if !postRegistration && a.listed && now.Sub(a.lastListed) < wakeListMinInterval {
		a.listMu.Unlock()
		return false, nil
	}
	a.lastListed = now
	a.listed = true
	a.listMu.Unlock()

	snapshot, err := a.savedAddresses(ctx)
	if err != nil {
		a.logger.Error("notify: peers topic snapshot failed", "error", err)
		return true, err
	}
	members, err := a.peers.Members(ctx)
	if err != nil {
		a.logger.Error("notify: peers topic listing failed", "error", err)
		return true, err
	}

	a.mu.Lock()
	a.applyListingLocked(snapshot, members, postRegistration)
	a.mu.Unlock()

	bound, err := a.savedAddresses(ctx)
	if err != nil {
		a.logger.Error("notify: peers topic bound addresses failed", "error", err)
		return true, err
	}
	a.reportUnbound(ctx, members, bound)
	return true, nil
}

func (a *wakeAddressState) savedAddresses(ctx context.Context) (map[session.SessionID]string, error) {
	var out map[session.SessionID]string
	err := dbtx.Read(ctx, a.db, func(tx *gorm.DB) error {
		var err error
		out, err = a.session.PeersAddresses(tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = make(map[session.SessionID]string)
	}
	return out, nil
}

// applyListingLocked applies one Members result to the in-memory state.
// Every listed address is seen and cleared. Saved addresses from the
// pre-list snapshot that are absent become invalid when they were seen
// before, already invalid, or this is the post-registration listing;
// never-seen addresses on a normal listing stay unchanged.
func (a *wakeAddressState) applyListingLocked(snapshot map[session.SessionID]string, members []string, postRegistration bool) {
	present := make(map[string]bool, len(members))
	for _, address := range members {
		if address == "" {
			continue
		}
		present[address] = true
		a.seen[address] = true
		delete(a.invalid, address)
	}
	for sid, address := range snapshot {
		if address == "" {
			continue
		}
		if present[address] {
			if a.sessionInvalid[sid] == address {
				delete(a.sessionInvalid, sid)
			}
			continue
		}
		if postRegistration || a.seen[address] || a.invalid[address] {
			a.invalid[address] = true
			a.sessionInvalid[sid] = address
		}
	}
}

// reportUnbound sends the exact re-report message once per run to each
// unique topic address not bound to any saved session. The address is
// recorded as attempted before sending, so a failed send is not retried.
func (a *wakeAddressState) reportUnbound(ctx context.Context, members []string, bound map[session.SessionID]string) {
	boundAddresses := make(map[string]bool, len(bound))
	for _, address := range bound {
		if address != "" {
			boundAddresses[address] = true
		}
	}
	unique := make([]string, 0, len(members))
	seen := make(map[string]bool, len(members))
	for _, address := range members {
		if address == "" || seen[address] {
			continue
		}
		seen[address] = true
		if boundAddresses[address] {
			continue
		}
		unique = append(unique, address)
	}
	sort.Strings(unique)
	for _, address := range unique {
		if !a.claimReport(address) {
			continue
		}
		if err := a.peers.Send(ctx, address, wakeRereportMessage); err != nil {
			a.logger.Error("notify: peers re-report send failed", "error", err)
		}
	}
}

func (a *wakeAddressState) claimReport(address string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reported[address] {
		return false
	}
	a.reported[address] = true
	return true
}

// listedRecently reports whether a restricted listing happened within the
// past minute. It is primarily useful for tests and diagnostics.
func (a *wakeAddressState) listedRecently(now time.Time) bool {
	a.listMu.Lock()
	defer a.listMu.Unlock()
	return a.listed && now.Sub(a.lastListed) < wakeListMinInterval
}

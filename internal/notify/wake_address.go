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
	wakeRereportMessage = "Report your peers address again."
	wakeListMinInterval = time.Minute
)

type wakeQueryCheck struct {
	SavedAddress string
	Invalid      bool
	List         bool
}

type wakeListing struct {
	attempted bool
	unbound   []string
}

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
	enqueueUnbound func([]string)

	listMu         sync.Mutex
	listed         bool
	lastListed     time.Time
	activeListings int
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

func (a *wakeAddressState) addressValid(_ session.SessionID, address string) bool {
	if address == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.invalid[address]
}

func (a *wakeAddressState) addressInvalid(_ session.SessionID, address string) bool {
	if address == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.invalid[address]
}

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

func (a *wakeAddressState) setUnboundSink(fn func([]string)) {
	a.mu.Lock()
	a.enqueueUnbound = fn
	a.mu.Unlock()
}

func (a *wakeAddressState) queueUnbound(addresses []string) {
	if len(addresses) == 0 {
		return
	}
	a.mu.Lock()
	sink := a.enqueueUnbound
	a.mu.Unlock()
	if sink != nil {
		sink(addresses)
	}
}

func (a *wakeAddressState) hasActiveListing() bool {
	a.listMu.Lock()
	defer a.listMu.Unlock()
	return a.activeListings > 0
}

func (a *wakeAddressState) listAfterRegistration(ctx context.Context) error {
	listing, err := a.list(ctx, true, nil)
	if listing.attempted {
		a.reportUnbound(ctx, listing.unbound)
	}
	return err
}

func (a *wakeAddressState) listBeforeSend(ctx context.Context) bool {
	listing, _ := a.list(ctx, false, nil)
	if listing.attempted {
		a.reportUnbound(ctx, listing.unbound)
	}
	return listing.attempted
}

func (a *wakeAddressState) listAfterSendError(ctx context.Context) bool {
	listing, _ := a.list(ctx, false, nil)
	if listing.attempted {
		a.reportUnbound(ctx, listing.unbound)
	}
	return listing.attempted
}

func (a *wakeAddressState) checkQuery(tx *gorm.DB, sid session.SessionID) (wakeQueryCheck, error) {
	saved, err := a.session.PeersAddress(tx, sid)
	if err != nil {
		return wakeQueryCheck{}, err
	}
	now := a.clock.Now()

	a.mu.Lock()
	last := a.sessionInvalid[sid]
	if last != "" && last != saved {
		delete(a.sessionInvalid, sid)
	}
	if saved == "" || !a.invalid[saved] {
		a.mu.Unlock()
		return wakeQueryCheck{SavedAddress: saved}, nil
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

func (a *wakeAddressState) recoverAfterQuery(ctx context.Context, check wakeQueryCheck) error {
	if !check.List {
		return nil
	}
	_, err := a.list(ctx, false, a.queueUnbound)
	return err
}

func (a *wakeAddressState) list(ctx context.Context, postRegistration bool, handoff func([]string)) (wakeListing, error) {
	if a.peers == nil {
		return wakeListing{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := a.clock.Now()
	a.listMu.Lock()
	if !postRegistration && a.listed && now.Sub(a.lastListed) < wakeListMinInterval {
		a.listMu.Unlock()
		return wakeListing{}, nil
	}
	a.lastListed = now
	a.listed = true
	a.activeListings++
	a.listMu.Unlock()
	defer func() {
		a.listMu.Lock()
		a.activeListings--
		a.listMu.Unlock()
	}()

	snapshot, err := a.savedAddresses(ctx)
	if err != nil {
		a.logger.Error("notify: peers topic snapshot failed")
		return wakeListing{attempted: true}, err
	}
	members, err := a.peers.Members(ctx)
	if err != nil {
		a.logger.Error("notify: peers topic listing failed")
		return wakeListing{attempted: true}, err
	}

	a.mu.Lock()
	a.applyListingLocked(snapshot, members, postRegistration)
	a.mu.Unlock()

	bound, err := a.savedAddresses(ctx)
	if err != nil {
		a.logger.Error("notify: peers topic bound addresses failed")
		return wakeListing{attempted: true}, err
	}
	unbound := unboundAddresses(members, bound)
	if handoff != nil && len(unbound) > 0 {
		handoff(unbound)
	}
	return wakeListing{attempted: true, unbound: unbound}, nil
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

func unboundAddresses(members []string, bound map[session.SessionID]string) []string {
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
	return unique
}

func (a *wakeAddressState) reportUnbound(ctx context.Context, addresses []string) {
	if a.peers == nil {
		return
	}
	for _, address := range addresses {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		if !a.claimReport(address) {
			continue
		}
		if err := a.peers.Send(ctx, address, wakeRereportMessage); err != nil {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			a.logger.Error("notify: peers re-report send failed", "kind", wakeSendErrorKind(err))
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

func (a *wakeAddressState) listedRecently(now time.Time) bool {
	a.listMu.Lock()
	defer a.listMu.Unlock()
	return a.listed && now.Sub(a.lastListed) < wakeListMinInterval
}

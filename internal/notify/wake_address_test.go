package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type wakeAddressEnv struct {
	clk  *testclock.Clock
	db   *gorm.DB
	peer *fakePeers
	sess *fakeSession
	addr *wakeAddressState
	logs *bytes.Buffer
}

func newWakeAddressEnv(t *testing.T) *wakeAddressEnv {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{Clock: clk, Retention: time.Hour})
	db := assembly.DB
	peer := newFakePeers(clk)
	peer.SetRegistered(true)
	sess := &fakeSession{}
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := &module{
		clock:            clk,
		retention:        time.Hour,
		db:               db,
		session:          sess,
		changelogLog:     assembly.Log,
		changelogStarter: assembly.Starter,
		peers:            peer,
		logger:           logger,
	}
	return &wakeAddressEnv{
		clk:  clk,
		db:   db,
		peer: peer,
		sess: sess,
		addr: newWakeAddressState(m),
		logs: logs,
	}
}

func (e *wakeAddressEnv) newRunState() *wakeAddressState {
	m := &module{
		clock:     e.clk,
		retention: time.Hour,
		db:        e.db,
		session:   e.sess,
		peers:     e.peer,
		logger:    slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	return newWakeAddressState(m)
}

func (e *wakeAddressEnv) checkQuery(t *testing.T, sid session.SessionID) wakeQueryCheck {
	t.Helper()
	var check wakeQueryCheck
	err := dbtx.Read(t.Context(), e.db, func(tx *gorm.DB) error {
		var err error
		check, err = e.addr.checkQuery(tx, sid)
		return err
	})
	if err != nil {
		t.Fatalf("checkQuery: %v", err)
	}
	if e.sess.lastPeersAddressHandle() == nil {
		t.Fatal("checkQuery did not read the saved address in the caller's transaction")
	}
	return check
}

func requireLogsHide(t *testing.T, logs *bytes.Buffer, forbidden ...string) {
	t.Helper()
	text := logs.String()
	for _, value := range forbidden {
		if value == "" {
			continue
		}
		if strings.Contains(text, value) {
			t.Errorf("logs contain %q: %s", value, text)
		}
	}
}

// TestWakeAddressSeenInvalidTransitions checks address state transitions:
// listed addresses become seen and clear invalid state, seen addresses absent
// from a listing become invalid, never-seen addresses stay unchanged, and
// post-registration listings invalidate every absent saved address.
func TestWakeAddressSeenInvalidTransitions(t *testing.T) {
	env := newWakeAddressEnv(t)
	ctx := t.Context()

	if env.addr.addressValid(1, "") {
		t.Fatal("empty address must not be valid")
	}
	env.sess.setAddress(1, "a1")
	if !env.addr.addressValid(1, "a1") {
		t.Fatal("unseen saved address must be valid before any listing")
	}

	env.peer.SetMembers("a1")
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("list present: %v", err)
	}
	if !env.addr.addressValid(1, "a1") || env.addr.addressInvalid(1, "a1") {
		t.Fatal("listed address must be valid")
	}
	if !env.addr.seen["a1"] {
		t.Fatal("listed address was not recorded as seen")
	}

	env.peer.SetMembers()
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("list absent: %v", err)
	}
	if env.addr.addressValid(1, "a1") || !env.addr.addressInvalid(1, "a1") {
		t.Fatal("seen address absent from list must become invalid")
	}
	if !env.addr.reportPeersAddress(1, "a1") {
		t.Fatal("invalid address with registered service must request re-report")
	}

	// Repeated absent listings are idempotent.
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("list absent again: %v", err)
	}
	if env.addr.addressValid(1, "a1") || !env.addr.addressInvalid(1, "a1") {
		t.Fatal("repeated absent listing changed state")
	}

	env.peer.SetMembers("a1")
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("list present again: %v", err)
	}
	if !env.addr.addressValid(1, "a1") || env.addr.addressInvalid(1, "a1") {
		t.Fatal("listed address must clear invalid state")
	}
	if env.addr.reportPeersAddress(1, "a1") {
		t.Fatal("recovered address must not request re-report")
	}
	if _, ok := env.addr.sessionInvalid[1]; ok {
		t.Fatal("recovered address left a session invalid record")
	}
	// Repeated present listings are idempotent.
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("list present again: %v", err)
	}
	if !env.addr.addressValid(1, "a1") {
		t.Fatal("repeated present listing changed state")
	}

	// A never-seen saved address absent from a normal listing stays valid.
	env.sess.setAddress(2, "a2")
	env.clk.Advance(time.Minute)
	env.peer.SetMembers()
	if !env.addr.listBeforeSend(ctx) {
		t.Fatal("restricted listing was skipped after a minute")
	}
	if !env.addr.addressValid(2, "a2") || env.addr.addressInvalid(2, "a2") {
		t.Fatal("never-seen address absent from normal listing must stay unchanged")
	}
	if env.addr.seen["a2"] {
		t.Fatal("never-seen address was recorded as seen")
	}

	// Once seen, the same address absent from a normal listing becomes invalid.
	env.peer.SetMembers("a2")
	env.clk.Advance(time.Minute)
	if !env.addr.listBeforeSend(ctx) {
		t.Fatal("restricted listing was skipped after a minute")
	}
	if !env.addr.seen["a2"] || !env.addr.addressValid(2, "a2") {
		t.Fatal("listed address should be seen and valid")
	}
	env.peer.SetMembers()
	env.clk.Advance(time.Minute)
	if !env.addr.listBeforeSend(ctx) {
		t.Fatal("restricted listing was skipped after a minute")
	}
	if env.addr.addressValid(2, "a2") {
		t.Fatal("seen address absent from normal listing must become invalid")
	}

	// Direct invalidation from a send error marks the address and session.
	env.sess.setAddress(3, "a3")
	env.addr.markAddressInvalid(3, "a3")
	if env.addr.addressValid(3, "a3") || !env.addr.addressInvalid(3, "a3") {
		t.Fatal("markAddressInvalid did not invalidate the address")
	}
	if env.addr.sessionInvalid[3] != "a3" {
		t.Fatalf("session invalid address = %q, want a3", env.addr.sessionInvalid[3])
	}
	if env.addr.reportPeersAddress(3, "a3") != true {
		t.Fatal("invalid address with registered service must request re-report")
	}
	// Empty addresses are ignored by invalidation and never report.
	env.addr.markAddressInvalid(4, "")
	if env.addr.addressInvalid(4, "") || env.addr.reportPeersAddress(4, "") {
		t.Fatal("empty address must not become invalid or report")
	}

	// Reporting a new address makes the old invalid record no longer apply.
	env.sess.setAddress(3, "a4")
	if !env.addr.addressValid(3, "a4") || env.addr.addressInvalid(3, "a4") {
		t.Fatal("new saved address must not inherit the old address invalid state")
	}
	if env.addr.seen["a4"] {
		t.Fatal("new saved address must not be seen before it is listed")
	}
	env.peer.SetMembers()
	env.clk.Advance(time.Minute)
	if !env.addr.listBeforeSend(ctx) {
		t.Fatal("restricted listing was skipped after a minute")
	}
	if !env.addr.addressValid(3, "a4") {
		t.Fatal("never-seen replacement address absent from normal listing must stay valid")
	}

	requireLogsHide(t, env.logs, "a1", "a2", "a3", "a4")

	// A restart clears all in-memory address state.
	env.addr = env.newRunState()
	if env.addr.addressInvalid(1, "a1") || !env.addr.addressValid(1, "a1") {
		t.Fatal("restart must clear invalid address state")
	}
	if env.addr.seen["a1"] || env.addr.seen["a2"] || env.addr.seen["a3"] || env.addr.seen["a4"] {
		t.Fatal("restart must clear seen address state")
	}
	if len(env.addr.sessionInvalid) != 0 {
		t.Fatal("restart must clear per-session invalid addresses")
	}
	if env.addr.reportPeersAddress(1, "a1") {
		t.Fatal("restart must clear invalid address reporting")
	}
}

// TestWakeAddressConcurrentState checks address state transitions and
// listings are safe under concurrent access.
func TestWakeAddressConcurrentState(t *testing.T) {
	env := newWakeAddressEnv(t)
	env.sess.setAddress(1, "a1")
	env.peer.SetMembers("a1")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			sid := session.SessionID(n%3 + 1)
			addr := "a1"
			for j := 0; j < 20; j++ {
				env.addr.markAddressInvalid(sid, addr)
				_ = env.addr.addressValid(sid, addr)
				_ = env.addr.addressInvalid(sid, addr)
				_ = env.addr.reportPeersAddress(sid, addr)
				_ = env.addr.listBeforeSend(t.Context())
				_ = env.addr.listedRecently(env.clk.Now())
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				var check wakeQueryCheck
				err := dbtx.Read(t.Context(), env.db, func(tx *gorm.DB) error {
					var err error
					check, err = env.addr.checkQuery(tx, 1)
					return err
				})
				if err == nil {
					_ = env.addr.recoverAfterQuery(t.Context(), check)
				}
			}
		}()
	}
	wg.Wait()
}

// TestWakeListingPostRegistrationBypassAndRateLimit checks the frozen
// listing policy: post-registration listings bypass the minute limit and
// update the last listing time; restricted listings share one minute limit
// and timestamp, and failed attempts still count for the minute.
func TestWakeListingPostRegistrationBypassAndRateLimit(t *testing.T) {
	env := newWakeAddressEnv(t)
	type ctxKey struct{}
	ctx := context.WithValue(t.Context(), ctxKey{}, "request")

	if !env.addr.listBeforeSend(ctx) {
		t.Fatal("first restricted listing should run")
	}
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls = %d, want 1", got)
	}
	if got := env.peer.Listed(); len(got) != 1 || !got[0].Equal(env.clk.Now()) {
		t.Fatalf("listed times = %v, want [%v]", got, env.clk.Now())
	}
	ctxs := env.peer.MembersContexts()
	if len(ctxs) != 1 || ctxs[0] != ctx {
		t.Fatalf("Members context = %v, want the caller context", ctxs)
	}
	if env.addr.listBeforeSend(ctx) {
		t.Fatal("second restricted listing in the same minute must be skipped")
	}
	if env.addr.listAfterSendError(ctx) {
		t.Fatal("post-send-error listing in the same minute must be skipped")
	}
	if got := env.peer.MembersCalls(); got != 1 {
		t.Fatalf("Members calls = %d, want 1", got)
	}

	env.clk.Advance(30 * time.Second)
	if env.addr.listAfterSendError(ctx) {
		t.Fatal("post-send-error listing before a minute must be skipped")
	}
	env.clk.Advance(30 * time.Second)
	if !env.addr.listAfterSendError(ctx) {
		t.Fatal("post-send-error listing after a minute should run")
	}
	if got := env.peer.MembersCalls(); got != 2 {
		t.Fatalf("Members calls = %d, want 2", got)
	}

	// Registration listing bypasses the minute limit but updates the timestamp.
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("post-registration listing: %v", err)
	}
	if got := env.peer.MembersCalls(); got != 3 {
		t.Fatalf("post-registration Members calls = %d, want 3", got)
	}
	if !env.addr.listedRecently(env.clk.Now()) {
		t.Fatal("post-registration listing did not update the last listing time")
	}
	if env.addr.listBeforeSend(ctx) {
		t.Fatal("restricted listing immediately after post-registration listing must be skipped")
	}
	env.clk.Advance(59 * time.Second)
	if env.addr.listBeforeSend(ctx) {
		t.Fatal("restricted listing 59s after post-registration listing must be skipped")
	}
	env.clk.Advance(time.Second)
	if !env.addr.listBeforeSend(ctx) {
		t.Fatal("restricted listing one minute after post-registration listing should run")
	}

	// A failed listing counts for the minute, logs, and leaves state unchanged.
	env.sess.setAddress(1, "a1")
	env.peer.SetMembersErr(errors.New("listing failed"))
	env.clk.Advance(time.Minute)
	callsBefore := env.peer.MembersCalls()
	if !env.addr.listBeforeSend(ctx) {
		t.Fatal("failed listing attempt should count as an attempt")
	}
	if got := env.peer.MembersCalls(); got != callsBefore+1 {
		t.Fatalf("Members calls = %d, want %d", got, callsBefore+1)
	}
	if !env.addr.addressValid(1, "a1") || env.addr.addressInvalid(1, "a1") {
		t.Fatal("failed listing changed address state")
	}
	if env.addr.seen["a1"] {
		t.Fatal("failed listing recorded a seen address")
	}
	if env.addr.listBeforeSend(ctx) {
		t.Fatal("failed listing did not occupy the minute limit")
	}
	if got := env.peer.MembersCalls(); got != callsBefore+1 {
		t.Fatalf("Members calls after skipped retry = %d, want %d", got, callsBefore+1)
	}
	// A failed post-registration listing is still an attempt and does not fail
	// the listing state update, but it does record the attempt time.
	env.clk.Advance(time.Minute)
	if err := env.addr.listAfterRegistration(ctx); err == nil {
		t.Fatal("post-registration listing error = nil, want error")
	}
	if env.addr.listBeforeSend(ctx) {
		t.Fatal("failed post-registration listing did not occupy the minute limit")
	}
	if !strings.Contains(env.logs.String(), "notify: peers topic listing failed") {
		t.Fatalf("logs missing listing failure: %s", env.logs.String())
	}
	requireLogsHide(t, env.logs, "a1")
}

// TestWakeListingSnapshotAndBoundaries checks the pre-list snapshot is taken
// in a read transaction before Members, that the post-list bound-address read
// happens after Members, and that addresses saved after the snapshot are not
// invalidated by the post-registration exception.
func TestWakeListingSnapshotAndBoundaries(t *testing.T) {
	env := newWakeAddressEnv(t)
	env.sess.setAddress(1, "s1")
	env.sess.setAddress(2, "s2")
	var calls atomic.Int32
	env.sess.setPeersAddressesHook(func(*gorm.DB) {
		if calls.Add(1) == 1 {
			env.sess.setAddress(3, "late")
		}
	})
	env.peer.SetMembers("s1")

	if err := env.addr.listAfterRegistration(t.Context()); err != nil {
		t.Fatalf("listAfterRegistration: %v", err)
	}
	if !env.addr.addressValid(1, "s1") || env.addr.addressInvalid(1, "s1") {
		t.Fatal("listed snapshot address must be valid")
	}
	if env.addr.addressValid(2, "s2") || !env.addr.addressInvalid(2, "s2") {
		t.Fatal("absent snapshot address must be invalid after registration listing")
	}
	if !env.addr.addressValid(3, "late") || env.addr.addressInvalid(3, "late") {
		t.Fatal("address saved after snapshot must not be invalidated by registration exception")
	}
	if got := env.sess.peersAddressesCallCount(); got != 2 {
		t.Fatalf("PeersAddresses calls = %d, want 2", got)
	}
	if env.sess.lastPeersAddressesHandle() == nil {
		t.Fatal("PeersAddresses was not called inside a read transaction handle")
	}
	if got := len(env.peer.SendAttempts()); got != 0 {
		t.Fatalf("unbound re-report attempts = %d, want 0", got)
	}
	requireLogsHide(t, env.logs, "s1", "s2", "late")

	// Members and Send run outside any database transaction: with a single
	// connection, a nested query inside an open transaction would block until
	// its context deadline.
	env2 := newWakeAddressEnv(t)
	env2.sess.setAddress(1, "bound")
	sqlDB, err := env2.db.DB()
	if err != nil {
		t.Fatalf("db.DB: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	queryDB := func(what string) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		var one int
		if err := env2.db.WithContext(ctx).Raw("SELECT 1").Scan(&one).Error; err != nil {
			t.Errorf("%s ran inside a database transaction: %v", what, err)
		}
	}
	env2.peer.setMembersHook(func() { queryDB("Members") })
	env2.peer.setSendHook(func() { queryDB("Send") })
	env2.peer.SetMembers("bound", "free")
	if err := env2.addr.listAfterRegistration(t.Context()); err != nil {
		t.Fatalf("listAfterRegistration: %v", err)
	}
	if got := len(env2.peer.SendAttempts()); got != 1 {
		t.Fatalf("re-report attempts = %d, want 1", got)
	}
	if got := env2.sess.peersAddressesCallCount(); got != 2 {
		t.Fatalf("PeersAddresses calls = %d, want 2", got)
	}
}

// TestWakeUnboundRereport checks unbound topic addresses receive the exact
// re-report message once per run, after the post-list PeersAddresses read,
// bound addresses do not, and failed sends are not retried.
func TestWakeUnboundRereport(t *testing.T) {
	env := newWakeAddressEnv(t)
	env.sess.setAddress(1, "bound@b")
	env.peer.SetMembers("bound@b", "free@b", "free@b", "other@b")

	var orderMu sync.Mutex
	var order []string
	record := func(value string) {
		orderMu.Lock()
		order = append(order, value)
		orderMu.Unlock()
	}
	env.sess.setPeersAddressesHook(func(*gorm.DB) { record("addresses") })
	env.peer.setMembersHook(func() { record("members") })
	env.peer.setSendHook(func() { record("send") })

	ctx := t.Context()
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("listAfterRegistration: %v", err)
	}
	sent := env.peer.Sent()
	if len(sent) != 2 {
		t.Fatalf("sent messages = %v, want 2", sent)
	}
	wantAddresses := []string{"free@b", "other@b"}
	for i, want := range wantAddresses {
		if sent[i].Address != want {
			t.Errorf("sent[%d].Address = %q, want %q", i, sent[i].Address, want)
		}
		if sent[i].Text != wakeRereportMessage {
			t.Errorf("sent[%d].Text = %q, want %q", i, sent[i].Text, wakeRereportMessage)
		}
		if !sent[i].SentAt.Equal(env.clk.Now()) {
			t.Errorf("sent[%d].SentAt = %v, want %v", i, sent[i].SentAt, env.clk.Now())
		}
	}
	orderMu.Lock()
	gotOrder := append([]string(nil), order...)
	orderMu.Unlock()
	wantOrder := []string{"addresses", "members", "addresses", "send", "send"}
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("call order = %v, want %v", gotOrder, wantOrder)
	}
	for _, attempt := range env.peer.SendAttempts() {
		if attempt.Address == "bound@b" {
			t.Fatal("bound address received a re-report message")
		}
	}

	// Another listing in the same run sends nothing again.
	env.clk.Advance(time.Minute)
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("second listing: %v", err)
	}
	if got := len(env.peer.SendAttempts()); got != 2 {
		t.Fatalf("send attempts after repeat listing = %d, want 2", got)
	}

	// A failed send is recorded as attempted before Send and not retried.
	env.peer.FailSend("fresh@b", peers.ErrNotVisible)
	env.peer.SetMembers("free@b", "fresh@b", "new@b")
	env.clk.Advance(time.Minute)
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("third listing: %v", err)
	}
	attempts := env.peer.SendAttempts()
	freeAttempts := 0
	freshAttempts := 0
	newAttempts := 0
	for _, attempt := range attempts {
		switch attempt.Address {
		case "free@b":
			freeAttempts++
			if attempt.Text != wakeRereportMessage {
				t.Errorf("free@b attempt text = %q, want %q", attempt.Text, wakeRereportMessage)
			}
		case "fresh@b":
			freshAttempts++
			if attempt.Text != wakeRereportMessage {
				t.Errorf("fresh@b attempt text = %q, want %q", attempt.Text, wakeRereportMessage)
			}
		case "new@b":
			newAttempts++
			if attempt.Text != wakeRereportMessage {
				t.Errorf("new@b attempt text = %q, want %q", attempt.Text, wakeRereportMessage)
			}
		}
	}
	if freeAttempts != 1 || freshAttempts != 1 || newAttempts != 1 {
		t.Fatalf("attempt counts free=%d fresh=%d new=%d, want 1 each", freeAttempts, freshAttempts, newAttempts)
	}
	// Repeating the listing does not retry the failed address.
	env.clk.Advance(time.Minute)
	if err := env.addr.listAfterRegistration(ctx); err != nil {
		t.Fatalf("fourth listing: %v", err)
	}
	if got := len(env.peer.SendAttempts()); got != len(attempts) {
		t.Fatalf("send attempts after failed re-report = %d, want %d", got, len(attempts))
	}
	requireLogsHide(t, env.logs, "free@b", "other@b", "fresh@b", "new@b", "bound@b", wakeRereportMessage)
	if !strings.Contains(env.logs.String(), "notify: peers re-report send failed") {
		t.Fatalf("logs missing re-report failure: %s", env.logs.String())
	}

	// A failed listing does not run the unbound check; the next successful
	// listing does.
	env2 := newWakeAddressEnv(t)
	env2.sess.setAddress(1, "bound@b")
	env2.peer.SetMembers("free@b")
	env2.peer.SetMembersErr(errors.New("listing failed"))
	if err := env2.addr.listAfterRegistration(t.Context()); err == nil {
		t.Fatal("listing error = nil, want error")
	}
	if got := len(env2.peer.SendAttempts()); got != 0 {
		t.Fatalf("attempts after failed listing = %d, want 0", got)
	}
	env2.peer.SetMembersErr(nil)
	env2.clk.Advance(time.Minute)
	if err := env2.addr.listAfterRegistration(t.Context()); err != nil {
		t.Fatalf("listing after error recovery: %v", err)
	}
	if got := len(env2.peer.SendAttempts()); got != 1 {
		t.Fatalf("attempts after successful listing = %d, want 1", got)
	}
	requireLogsHide(t, env2.logs, "free@b", "bound@b", wakeRereportMessage)

	// A restart clears the per-run report record.
	env2.addr = env2.newRunState()
	env2.clk.Advance(time.Minute)
	if err := env2.addr.listAfterRegistration(t.Context()); err != nil {
		t.Fatalf("listing after restart: %v", err)
	}
	if got := len(env2.peer.SendAttempts()); got != 2 {
		t.Fatalf("attempts after restart = %d, want 2", got)
	}
}

// TestWakeQueryRecovery checks the query recovery helper: changed addresses
// clear old invalid state without listing, matching invalid addresses list
// once after commit with the request context when registered and not yet
// listed this minute, and report_peers_address is only true when invalid and
// registered.
func TestWakeQueryRecovery(t *testing.T) {
	t.Run("changed address clears session invalid without listing", func(t *testing.T) {
		env := newWakeAddressEnv(t)
		env.sess.setAddress(1, "old")
		env.peer.SetMembers()
		if err := env.addr.listAfterRegistration(t.Context()); err != nil {
			t.Fatalf("listAfterRegistration: %v", err)
		}
		if env.addr.addressValid(1, "old") || !env.addr.reportPeersAddress(1, "old") {
			t.Fatal("setup did not invalidate old address")
		}

		env.sess.setAddress(1, "new")
		check := env.checkQuery(t, 1)
		if check.SavedAddress != "new" || check.Invalid || check.List {
			t.Fatalf("check = %+v, want saved new, not invalid, no list", check)
		}
		if !env.addr.invalid["old"] {
			t.Fatal("changed address cleared address-level invalid state")
		}
		if _, ok := env.addr.sessionInvalid[1]; ok {
			t.Fatal("changed address left old session invalid record")
		}
		if env.addr.reportPeersAddress(1, "new") || env.addr.addressInvalid(1, "new") {
			t.Fatal("new address must not report or be invalid")
		}
		if !env.addr.addressValid(1, "new") {
			t.Fatal("new address must be valid")
		}
		if env.addr.seen["new"] {
			t.Fatal("new address must be unseen before any listing")
		}
		calls := env.peer.MembersCalls()
		if err := env.addr.recoverAfterQuery(t.Context(), check); err != nil {
			t.Fatalf("recoverAfterQuery: %v", err)
		}
		if got := env.peer.MembersCalls(); got != calls {
			t.Fatalf("Members calls = %d, want %d", got, calls)
		}
	})

	t.Run("shared invalid address stays invalid for other session", func(t *testing.T) {
		env := newWakeAddressEnv(t)
		env.sess.setAddress(1, "shared")
		env.sess.setAddress(2, "shared")
		env.peer.SetMembers("shared")
		if err := env.addr.listAfterRegistration(t.Context()); err != nil {
			t.Fatalf("list present: %v", err)
		}
		env.peer.SetMembers()
		if err := env.addr.listAfterRegistration(t.Context()); err != nil {
			t.Fatalf("list absent: %v", err)
		}
		if env.addr.addressValid(2, "shared") || !env.addr.addressInvalid(2, "shared") {
			t.Fatal("setup did not invalidate shared address")
		}

		env.sess.setAddress(1, "changed")
		check := env.checkQuery(t, 1)
		if check.SavedAddress != "changed" || check.Invalid || check.List {
			t.Fatalf("session 1 check = %+v, want changed, not invalid, no list", check)
		}
		if _, ok := env.addr.sessionInvalid[1]; ok {
			t.Fatal("changed session left session invalid record")
		}
		if env.addr.sessionInvalid[2] != "shared" {
			t.Fatalf("session 2 invalid address = %q, want shared", env.addr.sessionInvalid[2])
		}
		if !env.addr.invalid["shared"] || !env.addr.seen["shared"] {
			t.Fatal("changing one session cleared shared address state")
		}
		if env.addr.addressValid(2, "shared") || !env.addr.reportPeersAddress(2, "shared") {
			t.Fatal("session 2 sharing invalid address became valid")
		}
		if !env.addr.addressValid(1, "changed") || env.addr.reportPeersAddress(1, "changed") {
			t.Fatal("new address inherited invalid state")
		}
		env.clk.Advance(time.Minute)
		if !env.addr.listBeforeSend(t.Context()) {
			t.Fatal("restricted listing was skipped after a minute")
		}
		if !env.addr.invalid["shared"] || !env.addr.seen["shared"] {
			t.Fatal("later listing dropped shared address state")
		}
	})

	t.Run("same address lists with request context and recovers", func(t *testing.T) {
		env := newWakeAddressEnv(t)
		env.sess.setAddress(1, "a1")
		env.addr.markAddressInvalid(1, "a1")
		check := env.checkQuery(t, 1)
		if check.SavedAddress != "a1" || !check.Invalid || !check.List {
			t.Fatalf("check = %+v, want invalid same address needing list", check)
		}

		type ctxKey struct{}
		reqCtx := context.WithValue(t.Context(), ctxKey{}, "query-request")
		env.peer.SetMembers("a1")
		if err := env.addr.recoverAfterQuery(reqCtx, check); err != nil {
			t.Fatalf("recoverAfterQuery: %v", err)
		}
		ctxs := env.peer.MembersContexts()
		if len(ctxs) != 1 || ctxs[0] != reqCtx {
			t.Fatalf("Members contexts = %v, want the query request context", ctxs)
		}
		if env.addr.addressInvalid(1, "a1") || !env.addr.addressValid(1, "a1") {
			t.Fatal("listing containing the address did not recover it")
		}
		if env.addr.reportPeersAddress(1, "a1") {
			t.Fatal("recovered address must not report after query listing")
		}
		if got := len(env.peer.SendAttempts()); got != 0 {
			t.Fatalf("unbound attempts = %d, want 0", got)
		}
	})

	t.Run("already listed this minute does not list again", func(t *testing.T) {
		env := newWakeAddressEnv(t)
		env.sess.setAddress(1, "a1")
		env.addr.markAddressInvalid(1, "a1")
		// A signal to an invalid-address session still counts as an imminent
		// send and triggers the restricted listing.
		if !env.addr.listBeforeSend(t.Context()) {
			t.Fatal("listBeforeSend for invalid-address signal should list once")
		}
		check := env.checkQuery(t, 1)
		if !check.Invalid || check.List {
			t.Fatalf("check = %+v, want invalid without list", check)
		}
		calls := env.peer.MembersCalls()
		if err := env.addr.recoverAfterQuery(t.Context(), check); err != nil {
			t.Fatalf("recoverAfterQuery: %v", err)
		}
		if got := env.peer.MembersCalls(); got != calls {
			t.Fatalf("Members calls = %d, want %d", got, calls)
		}
		if !env.addr.reportPeersAddress(1, "a1") {
			t.Fatal("still invalid registered address must report")
		}
	})

	t.Run("unregistered does not require report or list", func(t *testing.T) {
		env := newWakeAddressEnv(t)
		env.peer.SetRegistered(false)
		env.sess.setAddress(1, "a1")
		env.addr.markAddressInvalid(1, "a1")
		check := env.checkQuery(t, 1)
		if !check.Invalid || check.List {
			t.Fatalf("check = %+v, want invalid without list while unregistered", check)
		}
		if env.addr.reportPeersAddress(1, "a1") {
			t.Fatal("unregistered service must not request re-report")
		}
		calls := env.peer.MembersCalls()
		if err := env.addr.recoverAfterQuery(t.Context(), check); err != nil {
			t.Fatalf("recoverAfterQuery: %v", err)
		}
		if got := env.peer.MembersCalls(); got != calls {
			t.Fatalf("Members calls = %d, want %d", got, calls)
		}
	})

	t.Run("listing error or absent address keeps invalid state", func(t *testing.T) {
		errEnv := newWakeAddressEnv(t)
		errEnv.sess.setAddress(1, "a1")
		errEnv.addr.markAddressInvalid(1, "a1")
		check := errEnv.checkQuery(t, 1)
		if !check.Invalid || !check.List {
			t.Fatalf("check = %+v, want invalid needing list", check)
		}
		errEnv.peer.SetMembersErr(errors.New("listing failed"))
		if err := errEnv.addr.recoverAfterQuery(t.Context(), check); err == nil {
			t.Fatal("recoverAfterQuery error = nil, want listing error")
		}
		if !errEnv.addr.addressInvalid(1, "a1") || !errEnv.addr.reportPeersAddress(1, "a1") {
			t.Fatal("listing error must keep invalid state and reporting")
		}
		requireLogsHide(t, errEnv.logs, "a1")

		absentEnv := newWakeAddressEnv(t)
		absentEnv.sess.setAddress(1, "a1")
		absentEnv.addr.markAddressInvalid(1, "a1")
		check = absentEnv.checkQuery(t, 1)
		if !check.Invalid || !check.List {
			t.Fatalf("check = %+v, want invalid needing list", check)
		}
		if err := absentEnv.addr.recoverAfterQuery(t.Context(), check); err != nil {
			t.Fatalf("recoverAfterQuery: %v", err)
		}
		if absentEnv.addr.addressValid(1, "a1") || !absentEnv.addr.reportPeersAddress(1, "a1") {
			t.Fatal("listing absent of the address must keep invalid state and reporting")
		}
	})

	t.Run("query and send listing share the minute limit", func(t *testing.T) {
		env := newWakeAddressEnv(t)
		env.sess.setAddress(1, "a1")
		env.addr.markAddressInvalid(1, "a1")
		check := env.checkQuery(t, 1)
		if !check.Invalid || !check.List {
			t.Fatalf("check = %+v, want invalid needing list", check)
		}
		// The sender lists first; the query recovery triggered before commit
		// must not list again in the same minute.
		if !env.addr.listBeforeSend(t.Context()) {
			t.Fatal("sender listing should run")
		}
		if err := env.addr.recoverAfterQuery(t.Context(), check); err != nil {
			t.Fatalf("recoverAfterQuery: %v", err)
		}
		if got := env.peer.MembersCalls(); got != 1 {
			t.Fatalf("Members calls = %d, want 1", got)
		}
		// After the minute, the pending query check may list once.
		env.clk.Advance(time.Minute)
		if err := env.addr.recoverAfterQuery(t.Context(), check); err != nil {
			t.Fatalf("recoverAfterQuery after minute: %v", err)
		}
		if got := env.peer.MembersCalls(); got != 2 {
			t.Fatalf("Members calls after minute = %d, want 2", got)
		}
	})

	t.Run("listing and re-report errors hide address and message text", func(t *testing.T) {
		const secret = "secret@broker#1"
		const body = "private notification message"
		env := newWakeAddressEnv(t)
		env.sess.setAddress(1, "bound@broker")
		env.peer.SetMembersErr(fmt.Errorf("members for %s: %s", secret, body))
		if err := env.addr.listAfterRegistration(t.Context()); err == nil {
			t.Fatal("members error = nil, want error")
		}
		if !strings.Contains(env.logs.String(), "notify: peers topic listing failed") {
			t.Fatalf("logs missing listing failure: %s", env.logs.String())
		}
		requireLogsHide(t, env.logs, secret, body)

		sendEnv := newWakeAddressEnv(t)
		sendEnv.sess.setAddress(1, "bound@broker")
		sendEnv.peer.SetMembers(secret)
		sendEnv.peer.FailSend(secret, fmt.Errorf("send %s text %s failed", secret, body))
		if err := sendEnv.addr.listAfterRegistration(t.Context()); err != nil {
			t.Fatalf("listAfterRegistration: %v", err)
		}
		if !strings.Contains(sendEnv.logs.String(), "notify: peers re-report send failed") {
			t.Fatalf("logs missing re-report failure: %s", sendEnv.logs.String())
		}
		requireLogsHide(t, sendEnv.logs, secret, body, wakeRereportMessage)

		snapshotEnv := newWakeAddressEnv(t)
		snapshotEnv.sess.setPeersAddressesErr(fmt.Errorf("addresses included %s %s", secret, body))
		if err := snapshotEnv.addr.listAfterRegistration(t.Context()); err == nil {
			t.Fatal("snapshot error = nil, want error")
		}
		if !strings.Contains(snapshotEnv.logs.String(), "notify: peers topic snapshot failed") {
			t.Fatalf("logs missing snapshot failure: %s", snapshotEnv.logs.String())
		}
		requireLogsHide(t, snapshotEnv.logs, secret, body)

		boundEnv := newWakeAddressEnv(t)
		boundEnv.sess.setAddress(1, "bound@broker")
		boundEnv.peer.SetMembers("bound@broker")
		calls := 0
		boundEnv.sess.setPeersAddressesHook(func(*gorm.DB) {
			calls++
			if calls == 1 {
				boundEnv.sess.setPeersAddressesErr(fmt.Errorf("bound addresses %s %s", secret, body))
			}
		})
		if err := boundEnv.addr.listAfterRegistration(t.Context()); err == nil {
			t.Fatal("bound addresses error = nil, want error")
		}
		if !strings.Contains(boundEnv.logs.String(), "notify: peers topic bound addresses failed") {
			t.Fatalf("logs missing bound addresses failure: %s", boundEnv.logs.String())
		}
		requireLogsHide(t, boundEnv.logs, secret, body)
	})

	t.Run("empty address and unknown session", func(t *testing.T) {
		env := newWakeAddressEnv(t)
		env.sess.setAddress(8, "")
		check := env.checkQuery(t, 8)
		if check.SavedAddress != "" || check.Invalid || check.List {
			t.Fatalf("empty address check = %+v, want cleared", check)
		}
		if env.addr.reportPeersAddress(8, "") || env.addr.addressValid(8, "") {
			t.Fatal("empty address must not report or be valid")
		}

		var err error
		readErr := dbtx.Read(t.Context(), env.db, func(tx *gorm.DB) error {
			_, err = env.addr.checkQuery(tx, 99)
			return nil
		})
		if readErr != nil {
			t.Fatalf("read tx: %v", readErr)
		}
		if err == nil {
			t.Fatal("checkQuery for unknown session error = nil, want error")
		}
	})
}

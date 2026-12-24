package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	"github.com/vislake/speed/pkg/changelog/eventsource"
	mcpevents "github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
)

type fakeTakeover struct {
	mu        sync.Mutex
	channels  []chan struct{}
	releases  atomic.Int32
	displaced atomic.Int32
}

func (ft *fakeTakeover) displacedFn(context.Context) (<-chan struct{}, func()) {
	ft.displaced.Add(1)
	ch := make(chan struct{})
	ft.mu.Lock()
	ft.channels = append(ft.channels, ch)
	ft.mu.Unlock()
	return ch, func() { ft.releases.Add(1) }
}

func (ft *fakeTakeover) channel(t *testing.T, i int) chan struct{} {
	t.Helper()
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if i < 0 || i >= len(ft.channels) {
		t.Fatalf("takeover channel %d out of range %d", i, len(ft.channels))
	}
	return ft.channels[i]
}

func (ft *fakeTakeover) closeChannel(t *testing.T, i int) {
	t.Helper()
	close(ft.channel(t, i))
}

func callOpen(ctx context.Context, m *module) (eventsource.Subscription, error) {
	return m.openEventSubscription(
		ctx,
		mcpevents.Caller{Account: "ignored-account", Tenant: "ignored-tenant"},
		json.RawMessage(`{"ignored":true}`),
	)
}

func subscriptionTableLen(m *module, id session.SessionID) int {
	st := m.lookupSubscriptionState(id)
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.subs)
}

func trackedSessionStates(m *module) int {
	m.sessionStatesMu.Lock()
	defer m.sessionStatesMu.Unlock()
	return len(m.sessionStates)
}

func assertOrdinaryOpenError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("Open error = nil, want error")
	}
	if errors.Is(err, mcpevents.ErrInvalidArguments) {
		t.Errorf("Open error = %v, must not wrap ErrInvalidArguments", err)
	}
	if errors.Is(err, mcpevents.ErrEnded) {
		t.Errorf("Open error = %v, must not wrap ErrEnded", err)
	}
}

func newSubscriptionMatchFixture(t *testing.T) (*pageFixture, int64, changelog.Entry) {
	t.Helper()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	createdAt := time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)
	number := f.insert(t, pageInsert{
		Number:     1,
		Event:      recipients.EventUnitLanded,
		Text:       "landed body",
		Data:       storedData{Project: "stored/app"},
		CreatedAt:  createdAt,
		Recipients: []session.SessionID{7},
	})
	return f, number, matchStreamEntry(t, number, 7)
}

// TestOpenSubscriptionTracksAndCloses checks the exact Open sequence, the
// returned closures, the subscription table and open count, and idempotent
// Close without database or session access.
func TestOpenSubscriptionTracksAndCloses(t *testing.T) {
	t.Parallel()
	f, number, entry := newSubscriptionMatchFixture(t)
	const (
		sid session.SessionID = 7
		key                   = "session-key-7"
	)
	f.session.setCaller(session.Caller{
		Session: session.Session{ID: sid, Name: "engineer-1"},
		Key:     key,
	})

	takeover := &fakeTakeover{}
	var (
		mu    sync.Mutex
		order []string
	)
	record := func(step string) {
		mu.Lock()
		order = append(order, step)
		mu.Unlock()
	}
	f.session.setDisplacedFn(func(ctx context.Context) (<-chan struct{}, func()) {
		record("displaced")
		return takeover.displacedFn(ctx)
	})

	var hookWriteErr error
	f.session.setRequireHook(func(_ context.Context, tx *gorm.DB) {
		record("require")
		hookWriteErr = tx.Exec(
			`INSERT INTO notifications (event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?)`,
			"anomaly", f.clock.Now(), "must not be written", `{}`, f.clock.Now(),
		).Error
	})

	sub, err := callOpen(t.Context(), f.svc)
	if err != nil {
		t.Fatalf("openEventSubscription: %v", err)
	}

	if got := takeover.displaced.Load(); got != 1 {
		t.Errorf("Displaced calls = %d, want 1", got)
	}
	if got := f.session.requireCallCount(); got != 1 {
		t.Errorf("Require calls = %d, want 1", got)
	}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "displaced" || gotOrder[1] != "require" {
		t.Errorf("Open call order = %v, want [displaced require]", gotOrder)
	}
	if hookWriteErr == nil {
		t.Fatal("writing inside Require's transaction succeeded, want refusal in a read-only transaction")
	}
	msg := strings.ToLower(hookWriteErr.Error())
	if !strings.Contains(msg, "readonly") && !strings.Contains(msg, "read-only") {
		t.Errorf("write error = %v, want a read-only refusal", hookWriteErr)
	}
	handle := f.session.lastRequireHandle()
	if handle == nil {
		t.Fatal("Require did not receive a transaction handle")
	}
	if marker, ok := handle.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); ok && marker.IsWriteTransaction() {
		t.Error("Require received a write transaction, want read-only")
	}

	if sub.Match == nil {
		t.Error("Subscription.Match = nil, want non-nil")
	}
	if sub.Close == nil {
		t.Error("Subscription.Close = nil, want non-nil")
	}
	if sub.Recheck == nil {
		t.Error("Subscription.Recheck = nil, want non-nil")
	}
	if sub.Written == nil {
		t.Error("Subscription.Written = nil, want non-nil")
	}
	if got := subscriptionTableLen(f.svc, sid); got != 1 {
		t.Errorf("subscription table length = %d, want 1", got)
	}
	if got := f.svc.countOpenSubscriptions(sid); got != 1 {
		t.Errorf("open subscription count = %d, want 1", got)
	}

	st := f.svc.lookupSubscriptionState(sid)
	if st == nil {
		t.Fatal("session subscription state = nil, want state")
	}
	st.mu.Lock()
	var tracked *openSubscription
	for item := range st.subs {
		tracked = item
	}
	st.mu.Unlock()
	if tracked == nil {
		t.Fatal("subscription table has no entry")
	}
	if tracked.id != sid || tracked.key != key {
		t.Errorf("tracked subscription id/key = %d/%q, want %d/%q", tracked.id, tracked.key, sid, key)
	}
	if tracked.displaced != takeover.channel(t, 0) {
		t.Error("tracked subscription displaced channel differs from Displaced's channel")
	}
	if tracked.release == nil {
		t.Error("tracked subscription release = nil, want non-nil")
	}
	if tracked.closed.Load() {
		t.Error("tracked subscription closed = true before Close")
	}

	item, ok, err := sub.Match(t.Context(), entry)
	if err != nil {
		t.Fatalf("Match before Close: %v", err)
	}
	if !ok {
		t.Fatal("Match before Close ok = false, want true")
	}
	if want := fmt.Sprintf("%d-%d", number, time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC).UnixNano()); item.ID != want {
		t.Errorf("Match item.ID = %q, want %q", item.ID, want)
	}

	m := f.svc
	m.db = nil
	m.session = nil
	sub.Close()
	if got := subscriptionTableLen(m, sid); got != 0 {
		t.Errorf("subscription table length after Close = %d, want 0", got)
	}
	if got := m.countOpenSubscriptions(sid); got != 0 {
		t.Errorf("open subscription count after Close = %d, want 0", got)
	}
	if got := takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after Close = %d, want 1", got)
	}

	sub.Close()
	if got := takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after repeated Close = %d, want 1", got)
	}
	if got := subscriptionTableLen(m, sid); got != 0 {
		t.Errorf("subscription table length after repeated Close = %d, want 0", got)
	}
	if got := m.countOpenSubscriptions(sid); got != 0 {
		t.Errorf("open subscription count after repeated Close = %d, want 0", got)
	}

	item, ok, err = sub.Match(t.Context(), entry)
	if err != nil {
		t.Fatalf("Match after Close: %v", err)
	}
	if ok || item.ID != "" || item.Payload != nil {
		t.Errorf("Match after Close = (%+v, %v, %v), want skipped", item, ok, err)
	}
}

// TestOpenSubscriptionReleasesOnFailure checks that every Open failure path
// releases the takeover channel once, leaves no table entry, and returns an
// ordinary error without events error markers.
func TestOpenSubscriptionReleasesOnFailure(t *testing.T) {
	t.Parallel()
	const (
		sid session.SessionID = 7
		key                   = "session-key-7"
	)

	t.Run("displaced channel closed before open", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setCaller(session.Caller{Session: session.Session{ID: sid}, Key: key})
		var releases atomic.Int32
		f.session.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
			ch := make(chan struct{})
			close(ch)
			return ch, func() { releases.Add(1) }
		})

		sub, err := callOpen(t.Context(), f.svc)
		assertOrdinaryOpenError(t, err)
		if sub.Match != nil || sub.Close != nil || sub.Recheck != nil || sub.Written != nil {
			t.Errorf("subscription on failed open = %+v, want zero", sub)
		}
		if got := f.session.requireCallCount(); got != 0 {
			t.Errorf("Require calls = %d, want 0", got)
		}
		if got := releases.Load(); got != 1 {
			t.Errorf("release calls = %d, want 1", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 0 {
			t.Errorf("subscription table length = %d, want 0", got)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count = %d, want 0", got)
		}
	})

	t.Run("require failure", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		takeover := &fakeTakeover{}
		f.session.setDisplacedFn(takeover.displacedFn)
		requireErr := apperr.New(apperr.TakenOver, "session taken over")
		f.session.setRequireErr(requireErr)

		sub, err := callOpen(t.Context(), f.svc)
		assertOrdinaryOpenError(t, err)
		if !errors.Is(err, requireErr) {
			t.Errorf("Open error = %v, want chain containing Require error", err)
		}
		if code, ok := apperr.CodeOf(err); !ok || code != apperr.TakenOver {
			t.Errorf("Open error code = %q (%v), want %q", code, ok, apperr.TakenOver)
		}
		if sub.Match != nil || sub.Close != nil {
			t.Errorf("subscription on failed open = %+v, want zero", sub)
		}
		if got := f.session.requireCallCount(); got != 1 {
			t.Errorf("Require calls = %d, want 1", got)
		}
		if got := takeover.releases.Load(); got != 1 {
			t.Errorf("release calls = %d, want 1", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 0 {
			t.Errorf("subscription table length = %d, want 0", got)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count = %d, want 0", got)
		}
	})

	t.Run("read transaction failure", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setCaller(session.Caller{Session: session.Session{ID: sid}, Key: key})
		takeover := &fakeTakeover{}
		f.session.setDisplacedFn(takeover.displacedFn)

		original := f.svc.db
		var (
			sub     eventsource.Subscription
			openErr error
		)
		err := dbtx.Read(t.Context(), original, func(tx *gorm.DB) error {
			f.svc.db = tx
			sub, openErr = callOpen(t.Context(), f.svc)
			return nil
		})
		f.svc.db = original
		if err != nil {
			t.Fatalf("outer dbtx.Read: %v", err)
		}
		assertOrdinaryOpenError(t, openErr)
		if sub.Match != nil || sub.Close != nil {
			t.Errorf("subscription on failed open = %+v, want zero", sub)
		}
		if got := f.session.requireCallCount(); got != 0 {
			t.Errorf("Require calls = %d, want 0", got)
		}
		if got := takeover.releases.Load(); got != 1 {
			t.Errorf("release calls = %d, want 1", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 0 {
			t.Errorf("subscription table length = %d, want 0", got)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count = %d, want 0", got)
		}
	})
}

// TestOpenSubscriptionRaceWithTakeover checks a takeover channel closing
// before Require succeeds, while Require runs, and after Open returns.
func TestOpenSubscriptionRaceWithTakeover(t *testing.T) {
	t.Parallel()
	const (
		sid session.SessionID = 7
		key                   = "session-key-7"
	)

	t.Run("channel closes and require fails", func(t *testing.T) {
		t.Parallel()
		f, _, _ := newSubscriptionMatchFixture(t)
		var releases atomic.Int32
		ch := make(chan struct{})
		f.session.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
			return ch, func() { releases.Add(1) }
		})
		f.session.setRequireFn(func(context.Context, *gorm.DB) (session.Caller, error) {
			close(ch)
			return session.Caller{}, apperr.New(apperr.TakenOver, "session taken over")
		})

		sub, err := callOpen(t.Context(), f.svc)
		assertOrdinaryOpenError(t, err)
		if sub.Match != nil || sub.Close != nil {
			t.Errorf("subscription on failed open = %+v, want zero", sub)
		}
		if got := f.session.requireCallCount(); got != 1 {
			t.Errorf("Require calls = %d, want 1", got)
		}
		if got := releases.Load(); got != 1 {
			t.Errorf("release calls = %d, want 1", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 0 {
			t.Errorf("subscription table length = %d, want 0", got)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count = %d, want 0", got)
		}
	})

	t.Run("channel closes during require and require succeeds", func(t *testing.T) {
		t.Parallel()
		f, _, entry := newSubscriptionMatchFixture(t)
		var releases atomic.Int32
		ch := make(chan struct{})
		f.session.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
			return ch, func() { releases.Add(1) }
		})
		entered := make(chan struct{})
		proceed := make(chan struct{})
		f.session.setRequireFn(func(context.Context, *gorm.DB) (session.Caller, error) {
			close(entered)
			<-proceed
			return session.Caller{Session: session.Session{ID: sid, Name: "engineer-1"}, Key: key}, nil
		})

		ctx := t.Context()
		type openResult struct {
			sub eventsource.Subscription
			err error
		}
		done := make(chan openResult, 1)
		go func() {
			sub, err := callOpen(ctx, f.svc)
			done <- openResult{sub: sub, err: err}
		}()
		<-entered
		close(ch)
		close(proceed)
		res := <-done
		if res.err != nil {
			t.Fatalf("openEventSubscription: %v", res.err)
		}
		if res.sub.Match == nil || res.sub.Close == nil {
			t.Errorf("subscription closures = (%v, %v), want non-nil", res.sub.Match != nil, res.sub.Close != nil)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count for displaced registration = %d, want 0", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 1 {
			t.Errorf("subscription table length for displaced registration = %d, want 1", got)
		}

		item, ok, err := res.sub.Match(ctx, entry)
		if err != nil {
			t.Fatalf("Match for displaced subscription: %v", err)
		}
		if ok || item.ID != "" || item.Payload != nil {
			t.Errorf("Match for displaced subscription = (%+v, %v, %v), want skipped", item, ok, err)
		}

		res.sub.Close()
		if got := releases.Load(); got != 1 {
			t.Errorf("release calls after Close = %d, want 1", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 0 {
			t.Errorf("subscription table length after Close = %d, want 0", got)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count after Close = %d, want 0", got)
		}
		res.sub.Close()
		if got := releases.Load(); got != 1 {
			t.Errorf("release calls after repeated Close = %d, want 1", got)
		}
	})

	t.Run("channel closes after open returns", func(t *testing.T) {
		t.Parallel()
		f, _, entry := newSubscriptionMatchFixture(t)
		f.session.setCaller(session.Caller{Session: session.Session{ID: sid, Name: "engineer-1"}, Key: key})
		var releases atomic.Int32
		ch := make(chan struct{})
		f.session.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
			return ch, func() { releases.Add(1) }
		})

		sub, err := callOpen(t.Context(), f.svc)
		if err != nil {
			t.Fatalf("openEventSubscription: %v", err)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 1 {
			t.Fatalf("open subscription count = %d, want 1", got)
		}

		close(ch)
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count after takeover = %d, want 0", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 1 {
			t.Errorf("subscription table length after takeover = %d, want 1 before Close", got)
		}
		item, ok, err := sub.Match(t.Context(), entry)
		if err != nil {
			t.Fatalf("Match after takeover: %v", err)
		}
		if ok || item.ID != "" || item.Payload != nil {
			t.Errorf("Match after takeover = (%+v, %v, %v), want skipped", item, ok, err)
		}

		sub.Close()
		if got := releases.Load(); got != 1 {
			t.Errorf("release calls after Close = %d, want 1", got)
		}
		if got := subscriptionTableLen(f.svc, sid); got != 0 {
			t.Errorf("subscription table length after Close = %d, want 0", got)
		}
		if got := f.svc.countOpenSubscriptions(sid); got != 0 {
			t.Errorf("open subscription count after Close = %d, want 0", got)
		}
	})
}

// TestOpenSubscriptionCountsActiveOnly checks that displaced subscriptions stay
// in the table without counting, counts are independent per active
// subscription and session, and repeated open/close does not grow the table or
// release count.
func TestOpenSubscriptionCountsActiveOnly(t *testing.T) {
	t.Parallel()
	f, _, entry := newSubscriptionMatchFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1", 8: "architect"})
	takeover := &fakeTakeover{}
	f.session.setDisplacedFn(takeover.displacedFn)

	openAs := func(id session.SessionID, key string) eventsource.Subscription {
		t.Helper()
		f.session.setCaller(session.Caller{Session: session.Session{ID: id}, Key: key})
		sub, err := callOpen(t.Context(), f.svc)
		if err != nil {
			t.Fatalf("openEventSubscription for session %d: %v", id, err)
		}
		return sub
	}

	sub1 := openAs(7, "key-7")
	if got := f.svc.countOpenSubscriptions(7); got != 1 {
		t.Fatalf("open count after first open = %d, want 1", got)
	}
	if got := subscriptionTableLen(f.svc, 7); got != 1 {
		t.Fatalf("table length after first open = %d, want 1", got)
	}

	takeover.closeChannel(t, 0)
	if got := f.svc.countOpenSubscriptions(7); got != 0 {
		t.Errorf("open count after takeover = %d, want 0", got)
	}
	if got := subscriptionTableLen(f.svc, 7); got != 1 {
		t.Errorf("table length after takeover = %d, want 1 before Close", got)
	}
	if item, ok, err := sub1.Match(t.Context(), entry); err != nil || ok || item.ID != "" {
		t.Errorf("Match for displaced subscription = (%+v, %v, %v), want skipped", item, ok, err)
	}

	sub2 := openAs(7, "key-7")
	if got := f.svc.countOpenSubscriptions(7); got != 1 {
		t.Errorf("open count with new active subscription = %d, want 1", got)
	}
	if got := subscriptionTableLen(f.svc, 7); got != 2 {
		t.Errorf("table length with displaced entry = %d, want 2", got)
	}
	if got := f.svc.countOpenSubscriptions(8); got != 0 {
		t.Errorf("open count for other session = %d, want 0", got)
	}
	subOther := openAs(8, "key-8")
	if got := f.svc.countOpenSubscriptions(8); got != 1 {
		t.Errorf("open count for second session = %d, want 1", got)
	}
	if got := f.svc.countOpenSubscriptions(7); got != 1 {
		t.Errorf("open count for first session changed to %d, want 1", got)
	}

	sub1.Close()
	if got := f.svc.countOpenSubscriptions(7); got != 1 {
		t.Errorf("open count after closing displaced subscription = %d, want 1", got)
	}
	if got := subscriptionTableLen(f.svc, 7); got != 1 {
		t.Errorf("table length after closing displaced subscription = %d, want 1", got)
	}
	if got := takeover.releases.Load(); got != 1 {
		t.Errorf("release calls after first Close = %d, want 1", got)
	}

	takeover.closeChannel(t, 1)
	if got := f.svc.countOpenSubscriptions(7); got != 0 {
		t.Errorf("open count after second takeover = %d, want 0", got)
	}
	sub2.Close()
	if got := subscriptionTableLen(f.svc, 7); got != 0 {
		t.Errorf("table length after closing second subscription = %d, want 0", got)
	}
	if got := takeover.releases.Load(); got != 2 {
		t.Errorf("release calls after second Close = %d, want 2", got)
	}
	subOther.Close()
	if got := f.svc.countOpenSubscriptions(8); got != 0 {
		t.Errorf("open count after closing second session = %d, want 0", got)
	}
	if got := subscriptionTableLen(f.svc, 8); got != 0 {
		t.Errorf("table length after closing second session = %d, want 0", got)
	}
	if got := takeover.releases.Load(); got != 3 {
		t.Errorf("release calls after all closes = %d, want 3", got)
	}
	if got := f.svc.countOpenSubscriptions(99); got != 0 {
		t.Errorf("open count for unknown session = %d, want 0", got)
	}
	if got := subscriptionTableLen(f.svc, 99); got != 0 {
		t.Errorf("table length for unknown session = %d, want 0", got)
	}

	const rounds = 50
	for i := range rounds {
		sub := openAs(7, "key-7")
		if got := f.svc.countOpenSubscriptions(7); got != 1 {
			t.Fatalf("round %d open count = %d, want 1", i, got)
		}
		if got := subscriptionTableLen(f.svc, 7); got != 1 {
			t.Fatalf("round %d table length = %d, want 1", i, got)
		}
		sub.Close()
		if got := f.svc.countOpenSubscriptions(7); got != 0 {
			t.Fatalf("round %d open count after Close = %d, want 0", i, got)
		}
		if got := subscriptionTableLen(f.svc, 7); got != 0 {
			t.Fatalf("round %d table length after Close = %d, want 0", i, got)
		}
	}
	if got := takeover.releases.Load(); got != 3+rounds {
		t.Errorf("release calls after repeated open/close = %d, want %d", got, 3+rounds)
	}
	if got := takeover.displaced.Load(); got != 3+rounds {
		t.Errorf("Displaced calls after repeated open/close = %d, want %d", got, 3+rounds)
	}
	if got := trackedSessionStates(f.svc); got != 2 {
		t.Errorf("tracked session states = %d, want 2", got)
	}
}

type subscriptionChannelHolder struct {
	mu sync.Mutex
	ch chan struct{}
}

func (h *subscriptionChannelHolder) set(ch chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ch = ch
}

func (h *subscriptionChannelHolder) take() chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := h.ch
	h.ch = nil
	return ch
}

type subscriptionTestContextKey string

const (
	subscriptionTestSessionKey subscriptionTestContextKey = "session"
	subscriptionTestHolderKey  subscriptionTestContextKey = "holder"
)

// TestOpenSubscriptionConcurrent runs concurrent Open, Close, count and Match
// calls across sessions while takeover channels close, checking for races,
// deadlocks, leaked table entries and release counts.
func TestOpenSubscriptionConcurrent(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{
		1: "engineer-1",
		2: "architect",
		3: "engineer-2",
		4: "architect-2",
	})
	createdAt := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	number := f.insert(t, pageInsert{
		Number:     1,
		Event:      recipients.EventUnitLanded,
		Text:       "landed body",
		Data:       storedData{Project: "stored/app"},
		CreatedAt:  createdAt,
		Recipients: []session.SessionID{1, 2, 3, 4},
	})
	entry := matchStreamEntry(t, number, 1, 2, 3, 4)
	wantID := fmt.Sprintf("%d-%d", number, createdAt.UnixNano())

	var releases atomic.Int32
	f.session.setRequireFn(func(ctx context.Context, _ *gorm.DB) (session.Caller, error) {
		id, _ := ctx.Value(subscriptionTestSessionKey).(session.SessionID)
		return session.Caller{
			Session: session.Session{ID: id},
			Key:     fmt.Sprintf("key-%d", id),
		}, nil
	})
	f.session.setDisplacedFn(func(ctx context.Context) (<-chan struct{}, func()) {
		ch := make(chan struct{})
		if holder, ok := ctx.Value(subscriptionTestHolderKey).(*subscriptionChannelHolder); ok && holder != nil {
			holder.set(ch)
		}
		return ch, func() { releases.Add(1) }
	})

	const (
		workers = 6
		rounds  = 10
	)
	baseCtx := t.Context()
	var (
		wg     sync.WaitGroup
		opened atomic.Int32
		closed atomic.Int32
	)
	errCh := make(chan error, workers)
	stopCounters := make(chan struct{})
	var counterWG sync.WaitGroup
	for range 2 {
		counterWG.Add(1)
		go func() {
			defer counterWG.Done()
			for {
				select {
				case <-stopCounters:
					return
				default:
					for id := session.SessionID(1); id <= 4; id++ {
						_ = f.svc.countOpenSubscriptions(id)
						_ = subscriptionTableLen(f.svc, id)
					}
				}
			}
		}()
	}

	for worker := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			holder := &subscriptionChannelHolder{}
			for round := range rounds {
				id := session.SessionID(1 + (worker+round)%4)
				ctx := context.WithValue(baseCtx, subscriptionTestSessionKey, id)
				ctx = context.WithValue(ctx, subscriptionTestHolderKey, holder)
				sub, err := callOpen(ctx, f.svc)
				if err != nil {
					errCh <- fmt.Errorf("worker %d round %d open: %w", worker, round, err)
					return
				}
				opened.Add(1)
				if round%3 == 1 {
					if ch := holder.take(); ch != nil {
						close(ch)
					}
				}
				item, ok, err := sub.Match(baseCtx, entry)
				if err != nil {
					errCh <- fmt.Errorf("worker %d round %d match: %w", worker, round, err)
					return
				}
				if ok && item.ID != wantID {
					errCh <- fmt.Errorf("worker %d round %d item ID = %q, want %q", worker, round, item.ID, wantID)
					return
				}
				if !ok && item.ID != "" {
					errCh <- fmt.Errorf("worker %d round %d skipped item has ID %q", worker, round, item.ID)
					return
				}
				sub.Close()
				sub.Close()
				closed.Add(1)
			}
		}(worker)
	}
	wg.Wait()
	close(stopCounters)
	counterWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	want := int32(workers * rounds)
	if got := opened.Load(); got != want {
		t.Errorf("successful opens = %d, want %d", got, want)
	}
	if got := closed.Load(); got != want {
		t.Errorf("closed subscriptions = %d, want %d", got, want)
	}
	if got := releases.Load(); got != want {
		t.Errorf("release calls = %d, want %d", got, want)
	}
	for id := session.SessionID(1); id <= 4; id++ {
		if got := f.svc.countOpenSubscriptions(id); got != 0 {
			t.Errorf("open count for session %d after run = %d, want 0", id, got)
		}
		if got := subscriptionTableLen(f.svc, id); got != 0 {
			t.Errorf("table length for session %d after run = %d, want 0", id, got)
		}
	}
	if got := trackedSessionStates(f.svc); got != 4 {
		t.Errorf("tracked session states after run = %d, want 4", got)
	}
}

package notify

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/changelog/eventsource"
	"github.com/vislake/speed/pkg/core"
	mcpevents "github.com/vislake/speed/pkg/mcp/events"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type subscriptionTakeover struct {
	mu        sync.Mutex
	channels  []chan struct{}
	releases  atomic.Int32
	displaced atomic.Int32
}

func (s *subscriptionTakeover) displacedFn(context.Context) (<-chan struct{}, func()) {
	s.displaced.Add(1)
	ch := make(chan struct{})
	s.mu.Lock()
	s.channels = append(s.channels, ch)
	s.mu.Unlock()
	return ch, func() { s.releases.Add(1) }
}

func (s *subscriptionTakeover) channel(t *testing.T, i int) chan struct{} {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.channels) {
		t.Fatalf("takeover channel %d out of range %d", i, len(s.channels))
	}
	return s.channels[i]
}

func (s *subscriptionTakeover) closeChannel(t *testing.T, i int) {
	t.Helper()
	close(s.channel(t, i))
}

type subscriptionMetricCall struct {
	name    string
	labels  map[string]string
	seconds float64
}

type subscriptionRecorder struct {
	mu    sync.Mutex
	calls []subscriptionMetricCall
}

func (r *subscriptionRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := make(map[string]string, len(labels))
	for key, value := range labels {
		copied[key] = value
	}
	r.calls = append(r.calls, subscriptionMetricCall{name: name, labels: copied, seconds: seconds})
}

func (r *subscriptionRecorder) snapshot() []subscriptionMetricCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]subscriptionMetricCall, len(r.calls))
	for i, call := range r.calls {
		labels := make(map[string]string, len(call.labels))
		for key, value := range call.labels {
			labels[key] = value
		}
		out[i] = subscriptionMetricCall{name: call.name, labels: labels, seconds: call.seconds}
	}
	return out
}

type subscriptionHarness struct {
	db       *gorm.DB
	clock    *testclock.Clock
	session  *fakeSession
	external *fakeExternal
	takeover *subscriptionTakeover
	mod      *module
	logs     *bytes.Buffer
	recorder *subscriptionRecorder
	fault    *dbtest.WriteFault
}

func newSubscriptionHarness(t *testing.T, fault *dbtest.WriteFault) *subscriptionHarness {
	t.Helper()
	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	modules := []core.Module{Module(Options{Clock: clk, Retention: time.Hour})}
	if fault != nil {
		modules = append(modules, core.Module{
			Name:      "subscription-write-fault",
			Resources: []any{fault.Plugin()},
		})
	}
	db := dbtest.Open(t, modules...)
	sess := &fakeSession{}
	ext := &fakeExternal{}
	takeover := &subscriptionTakeover{}
	sess.setDisplacedFn(takeover.displacedFn)
	logs := &bytes.Buffer{}
	recorder := &subscriptionRecorder{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := &module{
		clock:     clk,
		retention: time.Hour,
		db:        db,
		external:  ext,
		session:   sess,
		logger:    logger,
		recorder:  recorder,
	}
	return &subscriptionHarness{
		db:       db,
		clock:    clk,
		session:  sess,
		external: ext,
		takeover: takeover,
		mod:      m,
		logs:     logs,
		recorder: recorder,
		fault:    fault,
	}
}

func (h *subscriptionHarness) open(t *testing.T, sid session.SessionID, key string) (eventsource.Subscription, *openSubscription) {
	t.Helper()
	return h.openOnContext(t, t.Context(), sid, key)
}

func (h *subscriptionHarness) openOnContext(t *testing.T, ctx context.Context, sid session.SessionID, key string) (eventsource.Subscription, *openSubscription) {
	t.Helper()
	h.session.setCaller(session.Caller{
		Session: session.Session{ID: sid},
		Key:     key,
	})
	before := h.takeover.displaced.Load()
	sub, err := callOpen(ctx, h.mod)
	if err != nil {
		t.Fatalf("open subscription for session %d: %v", sid, err)
	}
	if got := h.takeover.displaced.Load(); got != before+1 {
		t.Fatalf("Displaced calls after open = %d, want %d", got, before+1)
	}
	ch := h.takeover.channel(t, int(before))
	return sub, h.tracked(t, sid, ch)
}

func (h *subscriptionHarness) tracked(t *testing.T, sid session.SessionID, ch <-chan struct{}) *openSubscription {
	t.Helper()
	st := h.mod.lookupSubscriptionState(sid)
	if st == nil {
		t.Fatalf("no subscription state for session %d", sid)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for sub := range st.subs {
		if sub.displaced == ch {
			return sub
		}
	}
	t.Fatalf("no subscription for session %d with takeover channel %p", sid, ch)
	return nil
}

func (h *subscriptionHarness) state(t *testing.T, sid session.SessionID) *sessionSubscriptionState {
	t.Helper()
	st := h.mod.lookupSubscriptionState(sid)
	if st == nil {
		t.Fatalf("no subscription state for session %d", sid)
	}
	return st
}

func (h *subscriptionHarness) seedNotification(
	t *testing.T, projectID external.ProjectID, createdAt time.Time, ids ...session.SessionID,
) int64 {
	t.Helper()
	var number int64
	if err := h.db.Raw(
		`INSERT INTO notifications (project_id, item_id, event, at, text, data, created_at)
		VALUES (?, 0, ?, ?, ?, ?, ?) RETURNING number`,
		int64(projectID), recipients.EventUnitLanded, h.clock.Now().UTC(), "body", `{}`, createdAt.UTC(),
	).Scan(&number).Error; err != nil {
		t.Fatalf("insert notification: %v", err)
	}
	for _, id := range ids {
		if err := h.db.Exec(
			`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
			int64(id), number,
		).Error; err != nil {
			t.Fatalf("insert recipient %d for notification %d: %v", id, number, err)
		}
	}
	return number
}

func waitForDisplacedClosed(t *testing.T, st *sessionSubscriptionState, sub *openSubscription) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st.mu.Lock()
		done := sub.displacedClosed
		st.mu.Unlock()
		if done {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("subscription takeover cleanup did not run before timeout")
		}
		time.Sleep(time.Millisecond)
	}
}

func subscriptionEvent(number int64, createdAt time.Time) mcpevents.Event {
	return mcpevents.Event{
		ID:     eventID(number, createdAt),
		Cursor: strconv.FormatInt(number, 10),
		Time:   createdAt.UTC(),
	}
}

package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	speedhttp "github.com/vislake/speed/pkg/http"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

// openEventsSubscription opens one notify.event subscription on an events
// fixture using the given takeover channel and returns its tracked entry and
// the channel state.
func openEventsSubscription(t *testing.T, f *eventsToolFixture, sid session.SessionID,
	ch chan struct{},
) (*openSubscription, *sessionSubscriptionState, func()) {
	t.Helper()
	f.session.setDisplacedFn(func(context.Context) (<-chan struct{}, func()) {
		return ch, func() {}
	})
	sub, err := callOpen(t.Context(), f.mod)
	if err != nil {
		t.Fatalf("open subscription for session %d: %v", sid, err)
	}
	st := f.mod.lookupSubscriptionState(sid)
	if st == nil {
		sub.Close()
		t.Fatalf("no subscription state for session %d", sid)
	}
	st.mu.Lock()
	var tracked *openSubscription
	for candidate := range st.subs {
		if candidate.displaced == ch {
			tracked = candidate
			break
		}
	}
	st.mu.Unlock()
	if tracked == nil {
		sub.Close()
		t.Fatalf("no subscription for session %d with takeover channel %p", sid, ch)
	}
	return tracked, st, sub.Close
}

func eventsKeyState(t *testing.T, m *module, sid session.SessionID, key string,
	ch <-chan struct{},
) (exists, invalid bool, lastConfirm time.Time) {
	t.Helper()
	st := m.lookupSubscriptionState(sid)
	if st == nil {
		return false, false, time.Time{}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.wake == nil {
		return false, false, time.Time{}
	}
	ks := st.wake.byIdentity[subscriptionWakeIdentity{key: key, displaced: ch}]
	if ks == nil {
		return false, false, time.Time{}
	}
	return true, ks.invalid, ks.lastConfirm
}

func eventsReadRow(t *testing.T, f *eventsToolFixture, sid session.SessionID) notifyReadRow {
	t.Helper()
	row, ok, err := readNotifyRead(f.db, sid)
	if err != nil {
		t.Fatalf("read notify_reads for session %d: %v", sid, err)
	}
	if !ok {
		t.Fatalf("no notify_reads row for session %d", sid)
	}
	return row
}

// TestSubscriptionWakeQueryPushedValidation checks pushed validation at the
// handler and over HTTP and MCP: omitted is valid, non-positive values return
// invalid-argument naming pushed and leave no state, Require errors take
// precedence, and validation runs after, woken, pushed in that order.
func TestSubscriptionWakeQueryPushedValidation(t *testing.T) {
	t.Parallel()

	t.Run("direct handler", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		for _, pushed := range []int64{0, -1} {
			out, err := f.mod.events(t.Context(), notifyEventsInput{Pushed: wokenPtr(pushed)})
			if err == nil {
				t.Fatalf("notify.events with pushed=%d returned no error", pushed)
			}
			var problem *apperr.Error
			if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
				t.Fatalf("error with pushed=%d = %v, want invalid-argument", pushed, err)
			}
			if !strings.Contains(problem.Detail, "pushed") {
				t.Errorf("detail with pushed=%d = %q, want it to name pushed", pushed, problem.Detail)
			}
			if out.Notifications != nil || out.Last != nil || out.More != nil || out.Wake || out.ReportPeersAddress {
				t.Errorf("response with pushed=%d = %+v, want zero output", pushed, out)
			}
		}
		if f.session.namesCallCount() != 0 {
			t.Errorf("Names called %d times on invalid pushed, want 0", f.session.namesCallCount())
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after invalid pushed = %d, want 0", count)
		}
		if out, err := f.mod.events(t.Context(), notifyEventsInput{}); err != nil {
			t.Fatalf("notify.events with omitted pushed failed: %v", err)
		} else if len(out.Notifications) != 1 {
			t.Errorf("omitted pushed notifications = %d, want 1", len(out.Notifications))
		}
	})

	t.Run("Require precedence and validation order", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		want := apperr.New(apperr.NoSessionKey, "failed to identify caller")
		f.session.setRequireErr(want)
		for _, in := range []notifyEventsInput{
			{Pushed: wokenPtr(-1)},
			{Pushed: wokenPtr(0)},
			{After: afterPtr(-1), Woken: wokenPtr(-1), Pushed: wokenPtr(-1)},
		} {
			out, err := f.mod.events(t.Context(), in)
			if !errors.Is(err, want) {
				t.Fatalf("error for %+v = %v, want Require error", in, err)
			}
			if out.Notifications != nil || out.Wake {
				t.Errorf("output for %+v = %+v, want zero", in, out)
			}
		}
		f.session.setRequireErr(nil)
		for _, tc := range []struct {
			in   notifyEventsInput
			want string
		}{
			{in: notifyEventsInput{After: afterPtr(-1), Woken: wokenPtr(-1), Pushed: wokenPtr(-1)}, want: "after"},
			{in: notifyEventsInput{Woken: wokenPtr(-1), Pushed: wokenPtr(-1)}, want: "woken"},
			{in: notifyEventsInput{Pushed: wokenPtr(-1)}, want: "pushed"},
		} {
			_, err := f.mod.events(t.Context(), tc.in)
			var problem *apperr.Error
			if !errors.As(err, &problem) || problem.Code != apperr.InvalidArgument {
				t.Fatalf("error for %+v = %v, want invalid-argument", tc.in, err)
			}
			if !strings.Contains(problem.Detail, tc.want) {
				t.Errorf("detail for %+v = %q, want it to name %s", tc.in, problem.Detail, tc.want)
			}
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows after validation errors = %d, want 0", count)
		}
	})

	t.Run("HTTP and MCP", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(7, "engineer-1")
		withEventsToolHTTPAssembly(t, f.clock, f.assembly, f.session, func(_ context.Context, dispatcher speedhttp.Dispatcher) {
			for _, path := range []string{
				"/api/v1/notify/events?pushed=0",
				"/api/v1/notify/events?pushed=-1",
				"/api/v1/notify/events?pushed=bad",
			} {
				status, body := eventsToolDispatch(t, dispatcher, http.MethodGet, path, nil, nil)
				if status != http.StatusBadRequest {
					t.Fatalf("GET %s answered %d, want 400; body %s", path, status, body)
				}
				if !strings.HasSuffix(path, "=bad") {
					var problem struct {
						Type   string `json:"type"`
						Detail string `json:"detail"`
					}
					if err := json.Unmarshal(body, &problem); err != nil {
						t.Fatalf("decode problem %s: %v", body, err)
					}
					if problem.Type != "urn:devflow:invalid-argument" || !strings.Contains(problem.Detail, "pushed") {
						t.Errorf("GET %s problem = %+v, want invalid-argument naming pushed", path, problem)
					}
				}
			}
			for _, tc := range []struct {
				arguments map[string]any
				wantError bool
			}{
				{arguments: map[string]any{"pushed": 0}, wantError: true},
				{arguments: map[string]any{"pushed": -1}, wantError: true},
				{arguments: map[string]any{"pushed": "bad"}, wantError: true},
			} {
				isError, body := eventsToolMCPCall(t, dispatcher, 1, tc.arguments)
				if isError != tc.wantError {
					t.Errorf("MCP arguments %v isError = %v, want %v; body %s",
						tc.arguments, isError, tc.wantError, body)
				}
				if tc.wantError && body != "" && !strings.Contains(body, "invalid-argument") {
					t.Errorf("MCP arguments %v body = %s, want invalid-argument", tc.arguments, body)
				}
			}
			if count := eventsReadCount(t, f.db); count != 0 {
				t.Errorf("notify_reads rows after invalid HTTP/MCP pushed = %d, want 0", count)
			}
			for _, path := range []string{
				"/api/v1/notify/events?pushed=7",
				"/api/v1/notify/events?after=0&woken=1&pushed=7",
			} {
				status, body := eventsToolDispatch(t, dispatcher, http.MethodGet, path, nil, nil)
				if status != http.StatusOK {
					t.Fatalf("GET %s answered %d, want 200; body %s", path, status, body)
				}
			}
			for _, arguments := range []map[string]any{
				{"pushed": 7},
				{"after": 0, "woken": 1, "pushed": 7},
			} {
				if isError, body := eventsToolMCPCall(t, dispatcher, 1, arguments); isError {
					t.Errorf("MCP arguments %v reported error: %s", arguments, body)
				}
			}
		})
		if count := eventsReadCount(t, f.db); count != 1 {
			t.Errorf("notify_reads rows after valid HTTP/MCP pushed = %d, want 1", count)
		}
	})
}

// TestSubscriptionWakeQueryPushedPreservesResponse checks that a matching
// pushed confirmation leaves the returned notifications, last, more, reset
// and the stored acked, offered and queried_at positions identical to the same
// query without pushed.
func TestSubscriptionWakeQueryPushedPreservesResponse(t *testing.T) {
	t.Parallel()

	type result struct {
		out           notifyEventsOutput
		row           notifyReadRow
		lastConfirm   time.Time
		notifications []int64
	}
	run := func(t *testing.T, in notifyEventsInput) result {
		t.Helper()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Text: "one", Recipients: []session.SessionID{1}})
		f.seed(t, eventsToolSeed{Text: "two", Recipients: []session.SessionID{1}})
		f.seed(t, eventsToolSeed{Text: "three", Recipients: []session.SessionID{1}})
		start := f.clock.Now().UTC()
		seedNotifyRead(t, f.db, 1, 1, 2, &start)
		ch := make(chan struct{})
		tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()
		base := f.clock.Now().UTC()
		f.mod.recordWritten(st, tracked, 2, base, base.Add(-time.Minute))
		out := f.query(t, in)
		_, _, lastConfirm := eventsKeyState(t, f.mod, 1, "engineer-1", ch)
		return result{
			out:           out,
			row:           eventsReadRow(t, f, 1),
			lastConfirm:   lastConfirm,
			notifications: eventsToolNumbers(out),
		}
	}

	for _, tc := range []struct {
		name string
		in   notifyEventsInput
	}{
		{name: "adopted after", in: notifyEventsInput{After: afterPtr(1)}},
		{name: "reset after", in: notifyEventsInput{After: afterPtr(5)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			baseline := run(t, tc.in)
			withPushedInput := tc.in
			withPushedInput.Pushed = wokenPtr(2)
			withPushed := run(t, withPushedInput)

			if got, want := string(eventsToolMarshal(t, withPushed.out)),
				string(eventsToolMarshal(t, baseline.out)); got != want {
				t.Errorf("pushed response body = %s, want baseline %s", got, want)
			}
			if !slices.Equal(withPushed.notifications, baseline.notifications) {
				t.Errorf("pushed notifications = %v, want baseline %v",
					withPushed.notifications, baseline.notifications)
			}
			if withPushed.row.Acked != baseline.row.Acked ||
				withPushed.row.Offered != baseline.row.Offered ||
				(withPushed.row.QueriedAt == nil) != (baseline.row.QueriedAt == nil) {
				t.Errorf("pushed read row = %+v, want positions equal to baseline %+v",
					withPushed.row, baseline.row)
			}
			if withPushed.row.QueriedAt != nil && baseline.row.QueriedAt != nil &&
				!withPushed.row.QueriedAt.Equal(*baseline.row.QueriedAt) {
				t.Errorf("pushed queried_at = %v, want baseline %v",
					*withPushed.row.QueriedAt, *baseline.row.QueriedAt)
			}
			if !baseline.lastConfirm.IsZero() {
				t.Errorf("baseline lastConfirm = %v, want zero", baseline.lastConfirm)
			}
			if withPushed.lastConfirm.IsZero() {
				t.Error("matching pushed did not update lastConfirm")
			}
		})
	}
}

// TestSubscriptionWakePushed checks notify.events pushed confirmation against
// the counted subscription written union, invalidation recovery, boundary and
// isolation from woken and peers state.
func TestSubscriptionWakePushed(t *testing.T) {
	t.Parallel()

	t.Run("within five minutes confirms subscription without peers", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		ch := make(chan struct{})
		tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()
		base := f.clock.Now().UTC()
		f.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))

		f.clock.Advance(4 * time.Minute)
		out := f.query(t, notifyEventsInput{Pushed: wokenPtr(61)})
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report with pushed 61 = %v/%v, want true/false",
				out.Wake, out.ReportPeersAddress)
		}
		_, invalid, lastConfirm := eventsKeyState(t, f.mod, 1, "engineer-1", ch)
		if invalid {
			t.Fatal("subscription invalidated by matching pushed")
		}
		if want := base.Add(4 * time.Minute); !lastConfirm.Equal(want) {
			t.Fatalf("lastConfirm = %v, want query time %v", lastConfirm, want)
		}

		f.clock.Advance(time.Minute + time.Second)
		out = f.query(t, notifyEventsInput{})
		if !out.Wake {
			t.Fatal("wake after confirmed entry expires = false, want true")
		}
		if !f.mod.effectiveSubscription(1) {
			t.Fatal("subscription not effective after confirmed entry expires")
		}
		if _, invalid, _ := eventsKeyState(t, f.mod, 1, "engineer-1", ch); invalid {
			t.Fatal("subscription invalidated after confirmed entry expires")
		}
	})

	t.Run("mismatch ignored and match clears invalidation", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		ch := make(chan struct{})
		tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()
		base := f.clock.Now().UTC()
		f.mod.recordWritten(st, tracked, 50,
			base.Add(-subscriptionWrittenRetention), base.Add(-subscriptionWrittenRetention))
		f.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))
		if f.mod.effectiveSubscription(1) {
			t.Fatal("effective subscription after overdue write = true, want false")
		}

		out, err := f.mod.events(t.Context(), notifyEventsInput{Pushed: wokenPtr(99)})
		if err != nil {
			t.Fatalf("mismatched pushed returned error: %v", err)
		}
		if out.Wake {
			t.Fatal("mismatched pushed restored wake")
		}
		_, invalid, lastConfirm := eventsKeyState(t, f.mod, 1, "engineer-1", ch)
		if !invalid || !lastConfirm.IsZero() {
			t.Fatalf("after mismatch invalid=%v lastConfirm=%v, want invalid and zero",
				invalid, lastConfirm)
		}

		f.clock.Advance(time.Minute)
		out = f.query(t, notifyEventsInput{Pushed: wokenPtr(61)})
		if !out.Wake {
			t.Fatal("matching pushed did not restore wake")
		}
		_, invalid, lastConfirm = eventsKeyState(t, f.mod, 1, "engineer-1", ch)
		if invalid {
			t.Fatal("matching pushed left subscription invalid")
		}
		if want := base.Add(time.Minute); !lastConfirm.Equal(want) {
			t.Fatalf("lastConfirm after match = %v, want %v", lastConfirm, want)
		}
	})

	t.Run("confirming 62 before 61 expires prevents invalidation", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		ch := make(chan struct{})
		tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()
		base := f.clock.Now().UTC()
		f.mod.recordWritten(st, tracked, 61, base, base.Add(-2*time.Minute))
		f.mod.recordWritten(st, tracked, 62, base.Add(time.Minute), base.Add(-time.Minute))

		f.clock.Advance(4 * time.Minute)
		out := f.query(t, notifyEventsInput{Pushed: wokenPtr(62)})
		if !out.Wake {
			t.Fatal("wake after pushed 62 = false, want true")
		}

		f.clock.Advance(time.Minute + time.Second)
		out = f.query(t, notifyEventsInput{})
		if !out.Wake || !f.mod.effectiveSubscription(1) {
			t.Fatal("subscription invalidated after confirming 62 before 61 reached five minutes")
		}
		f.clock.Advance(time.Minute + time.Second)
		if !f.mod.effectiveSubscription(1) {
			t.Fatal("subscription invalidated when 62 reached five minutes")
		}
	})

	t.Run("pushed does not confirm peers and woken does not confirm subscription", func(t *testing.T) {
		t.Parallel()

		t.Run("pushed leaves peers ineffective", func(t *testing.T) {
			t.Parallel()
			f := newEventsToolFixture(t)
			f.setCallerWithAddress(1, "engineer-1", "addr-1")
			f.usePeers(true)
			base := f.clock.Now().UTC()
			ch := make(chan struct{})
			tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
			defer closeSub()
			f.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))
			ws := f.mod.wakeState()
			ws.recordSuccess(1, 61)
			ws.markIneffective(1, "send")

			out := f.query(t, notifyEventsInput{Pushed: wokenPtr(61)})
			if !out.Wake {
				t.Fatal("subscription wake = false after pushed 61, want true")
			}
			if !wakeIneffectiveState(ws, 1) {
				t.Fatal("pushed cleared peers ineffective state")
			}
			_, invalid, lastConfirm := eventsKeyState(t, f.mod, 1, "engineer-1", ch)
			if invalid || lastConfirm.IsZero() {
				t.Fatalf("subscription after pushed = invalid %v lastConfirm %v, want confirm",
					invalid, lastConfirm)
			}
		})

		t.Run("woken leaves subscription invalid", func(t *testing.T) {
			t.Parallel()
			f := newEventsToolFixture(t)
			f.setCallerWithAddress(1, "engineer-1", "addr-1")
			f.usePeers(true)
			base := f.clock.Now().UTC()
			ch := make(chan struct{})
			tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
			defer closeSub()
			f.mod.recordWritten(st, tracked, 50,
				base.Add(-subscriptionWrittenRetention), base.Add(-subscriptionWrittenRetention))
			f.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))
			ws := f.mod.wakeState()
			ws.recordSuccess(1, 61)
			ws.markIneffective(1, "send")

			out := f.query(t, notifyEventsInput{Woken: wokenPtr(61)})
			if wakeIneffectiveState(ws, 1) {
				t.Fatal("matching woken did not restore peers wake state")
			}
			_, invalid, lastConfirm := eventsKeyState(t, f.mod, 1, "engineer-1", ch)
			if !invalid || !lastConfirm.IsZero() {
				t.Fatalf("subscription after woken = invalid %v lastConfirm %v, want invalid and zero",
					invalid, lastConfirm)
			}
			if got := f.mod.wakeStatus(1, "addr-1"); got != WakePeers {
				t.Fatalf("wakeStatus after woken = %q, want %q from restored peers", got, WakePeers)
			}
			if !out.Wake {
				t.Fatal("wake after restored peers = false, want true")
			}
		})
	})

	t.Run("pushed and woken together confirm independently", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		base := f.clock.Now().UTC()
		ch := make(chan struct{})
		tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()
		f.mod.recordWritten(st, tracked, 50,
			base.Add(-subscriptionWrittenRetention), base.Add(-subscriptionWrittenRetention))
		f.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))
		ws := f.mod.wakeState()
		ws.recordSuccess(1, 61)
		ws.markIneffective(1, "send")

		out := f.query(t, notifyEventsInput{Woken: wokenPtr(61), Pushed: wokenPtr(61)})
		if !out.Wake {
			t.Fatal("wake after combined pushed and woken = false, want true")
		}
		if wakeIneffectiveState(ws, 1) {
			t.Fatal("combined query did not restore peers wake state")
		}
		_, invalid, lastConfirm := eventsKeyState(t, f.mod, 1, "engineer-1", ch)
		if invalid || lastConfirm.IsZero() {
			t.Fatalf("subscription after combined query = invalid %v lastConfirm %v, want confirmed",
				invalid, lastConfirm)
		}
	})

	t.Run("query failure after step eight keeps confirmation", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{Recipients: []session.SessionID{1}})
		base := f.clock.Now().UTC()
		ch := make(chan struct{})
		tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()
		f.mod.recordWritten(st, tracked, 50,
			base.Add(-subscriptionWrittenRetention), base.Add(-subscriptionWrittenRetention))
		f.mod.recordWritten(st, tracked, 61, base, base.Add(-time.Minute))

		f.clock.Advance(time.Minute)
		sentinel := errors.New("Names failed")
		f.session.setNamesErr(sentinel)
		if _, err := f.mod.events(t.Context(), notifyEventsInput{Pushed: wokenPtr(61)}); !errors.Is(err, sentinel) {
			t.Fatalf("error = %v, want Names error", err)
		}
		_, invalid, lastConfirm := eventsKeyState(t, f.mod, 1, "engineer-1", ch)
		if invalid {
			t.Fatal("confirmation reverted after query transaction failure")
		}
		if want := base.Add(time.Minute); !lastConfirm.Equal(want) {
			t.Fatalf("lastConfirm after failed query = %v, want %v", lastConfirm, want)
		}
		if _, ok := f.mod.sessionWritten(1, f.clock.Now().UTC())[61]; !ok {
			t.Fatal("written record lost after query transaction failure")
		}
	})

	t.Run("pushed query records poll_after_wake and delivered_at", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			pushed int64
		}{
			{name: "matched", pushed: 1},
			{name: "mismatched", pushed: 99},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newEventsToolFixture(t)
				f.setCaller(1, "engineer-1")
				recorder := &deliveryRecorder{}
				f.mod.recorder = recorder
				f.mod.external.(*fakeExternal).putProject(external.Project{ID: 42, Name: "acme/app"})
				number := seedDeliveryNotice(t, f, eventsToolSeed{
					Project:    "acme/app",
					Recipients: []session.SessionID{1},
				}, 42)
				base := f.clock.Now().UTC()
				ch := make(chan struct{})
				tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
				defer closeSub()
				f.mod.recordWritten(st, tracked, number, base, base.Add(-time.Minute))

				out := f.query(t, notifyEventsInput{After: afterPtr(0), Pushed: wokenPtr(tc.pushed)})
				if got := eventsToolNumbers(out); !slices.Equal(got, []int64{number}) {
					t.Fatalf("numbers = %v, want [%d]", got, number)
				}
				if !out.Wake {
					t.Fatal("wake with effective subscription = false, want true")
				}
				deliveredAt := recipientDeliveredAt(t, f.db, 1, number)
				if deliveredAt == nil || !deliveredAt.Equal(base) {
					t.Fatalf("delivered_at = %v, want query time %v", deliveredAt, base)
				}
				calls := recorder.snapshot()
				if len(calls) != 1 || calls[0].labels["channel"] != deliveryChannelPollAfterWake {
					t.Fatalf("recorded calls = %+v, want one with channel %q",
						calls, deliveryChannelPollAfterWake)
				}
			})
		}
	})
}

// TestSubscriptionWakeReadStates checks ReadStates wake projection with
// effective and invalidated subscriptions, peers disabled or enabled, and
// wakeActive truth values.
func TestSubscriptionWakeReadStates(t *testing.T) {
	t.Parallel()

	t.Run("effective subscription without peers", func(t *testing.T) {
		t.Parallel()
		h := newSubscriptionWakeHarness(t, false)
		h.session.setSessions(session.Session{ID: 7}, session.Session{ID: 8})
		ch := make(chan struct{})
		sub, _ := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()

		states, err := h.mod.ReadStates(h.db)
		if err != nil {
			t.Fatalf("ReadStates: %v", err)
		}
		bySession := readStatesBySession(t, states)
		if bySession[7].Wake != WakeSubscription {
			t.Errorf("session 7 Wake = %q, want %q", bySession[7].Wake, WakeSubscription)
		}
		if bySession[8].Wake != WakeNone {
			t.Errorf("session 8 Wake = %q, want %q", bySession[8].Wake, WakeNone)
		}
		if !h.mod.wakeActive(7, "") {
			t.Error("wakeActive with effective subscription and no peers = false, want true")
		}
	})

	t.Run("subscription takes priority over peers states", func(t *testing.T) {
		t.Parallel()
		h := newSubscriptionWakeHarness(t, false)
		h.session.setSessions(session.Session{ID: 7, PeersAddress: "addr-1"})
		peer := newFakePeers(h.clock)
		peer.SetRegistered(true)
		h.mod.peers = peer
		ch := make(chan struct{})
		sub, _ := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()

		for _, tc := range []struct {
			name   string
			change func()
		}{
			{name: "registered", change: func() { peer.SetRegistered(true) }},
			{name: "unregistered", change: func() { peer.SetRegistered(false) }},
			{name: "invalid address", change: func() { h.mod.wakeAddresses().markAddressInvalid(7, "addr-1") }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				peer.SetRegistered(true)
				tc.change()
				states, err := h.mod.ReadStates(h.db)
				if err != nil {
					t.Fatalf("ReadStates: %v", err)
				}
				bySession := readStatesBySession(t, states)
				if bySession[7].Wake != WakeSubscription {
					t.Errorf("Wake = %q, want %q", bySession[7].Wake, WakeSubscription)
				}
				if !h.mod.wakeActive(7, "addr-1") {
					t.Error("wakeActive = false, want true for subscription")
				}
			})
		}
	})

	t.Run("peers expiry runs while subscription returned", func(t *testing.T) {
		t.Parallel()
		h := newSubscriptionWakeHarness(t, false)
		h.session.setSessions(session.Session{ID: 7, PeersAddress: "addr-1"})
		peer := newFakePeers(h.clock)
		peer.SetRegistered(true)
		h.mod.peers = peer
		ch := make(chan struct{})
		sub, _ := h.openOnChannel(t, 7, "key-7", ch)
		defer sub.Close()
		ws := h.mod.wakeState()
		ws.recordSuccess(7, 61)
		h.clock.Advance(5*time.Minute + time.Nanosecond)

		if got := h.mod.wakeStatus(7, "addr-1"); got != WakeSubscription {
			t.Fatalf("wakeStatus = %q, want %q", got, WakeSubscription)
		}
		if !wakeIneffectiveState(ws, 7) {
			t.Fatal("peers state was not expired while returning subscription")
		}
		if !strings.Contains(h.logs.String(), "peers wake ineffective") {
			t.Error("peers expiry was not logged")
		}
	})

	t.Run("invalidated subscription falls back to peers", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			address    string
			registered bool
			setPeers   bool
			want       Wake
		}{
			{name: "no peers", want: WakeNone},
			{name: "registered valid", address: "addr-1", registered: true, setPeers: true, want: WakePeers},
			{name: "unregistered valid", address: "addr-1", registered: false, setPeers: true, want: WakeIneffective},
			{name: "no address", registered: true, setPeers: true, want: WakeNone},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				h := newSubscriptionWakeHarness(t, false)
				h.session.setSessions(session.Session{ID: 7, PeersAddress: tc.address})
				if tc.setPeers {
					peer := newFakePeers(h.clock)
					peer.SetRegistered(tc.registered)
					h.mod.peers = peer
				}
				ch := make(chan struct{})
				sub, tracked := h.openOnChannel(t, 7, "key-7", ch)
				defer sub.Close()
				base := h.clock.Now().UTC()
				h.mod.recordWritten(h.state(t, 7), tracked, 61,
					base.Add(-subscriptionWrittenRetention), base.Add(-subscriptionWrittenRetention))

				states, err := h.mod.ReadStates(h.db)
				if err != nil {
					t.Fatalf("ReadStates: %v", err)
				}
				bySession := readStatesBySession(t, states)
				if bySession[7].Wake != tc.want {
					t.Errorf("Wake = %q, want %q", bySession[7].Wake, tc.want)
				}
				if got := h.mod.wakeActive(7, tc.address); got != (tc.want == WakePeers) {
					t.Errorf("wakeActive = %v, want %v", got, tc.want == WakePeers)
				}
			})
		}
	})

	t.Run("closed subscription returns to peers baseline", func(t *testing.T) {
		t.Parallel()
		h := newSubscriptionWakeHarness(t, false)
		h.session.setSessions(session.Session{ID: 7, PeersAddress: "addr-1"})
		h.mod.peers = newFakePeers(h.clock)
		h.mod.peers.(*fakePeers).SetRegistered(true)
		ch := make(chan struct{})
		sub, _ := h.openOnChannel(t, 7, "key-7", ch)
		states, err := h.mod.ReadStates(h.db)
		if err != nil {
			t.Fatalf("ReadStates before close: %v", err)
		}
		if got := readStatesBySession(t, states)[7].Wake; got != WakeSubscription {
			t.Fatalf("Wake before close = %q, want %q", got, WakeSubscription)
		}
		sub.Close()
		states, err = h.mod.ReadStates(h.db)
		if err != nil {
			t.Fatalf("ReadStates after close: %v", err)
		}
		if got := readStatesBySession(t, states)[7].Wake; got != WakePeers {
			t.Errorf("Wake after close = %q, want %q", got, WakePeers)
		}
	})
}

// TestSubscriptionWakeQueryWake checks notify.events wake and
// report_peers_address with effective and invalidated subscriptions, with and
// without peers, and during query-time peers expiry.
func TestSubscriptionWakeQueryWake(t *testing.T) {
	t.Parallel()

	t.Run("effective subscription without peers wakes true", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		ch := make(chan struct{})
		_, _, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()

		out := f.query(t, notifyEventsInput{})
		if !out.Wake || out.ReportPeersAddress {
			t.Fatalf("wake/report = %v/%v, want true/false", out.Wake, out.ReportPeersAddress)
		}
		if got := string(eventsToolMarshal(t, out)); got != `{"notifications":[],"wake":true}` {
			t.Errorf("empty response = %s, want exact subscription wake true", got)
		}
		if got := f.session.peersAddressCallCount(); got != 0 {
			t.Errorf("PeersAddress calls with peers disabled = %d, want 0", got)
		}
	})

	t.Run("peers states do not override subscription", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			address     string
			registered  bool
			ineffective bool
			invalidAddr bool
			wantReport  bool
		}{
			{name: "registered valid", address: "addr-1", registered: true},
			{name: "unregistered", address: "addr-1", registered: false},
			{name: "ineffective", address: "addr-1", registered: true, ineffective: true},
			{name: "invalid address", address: "addr-1", registered: true, invalidAddr: true, wantReport: true},
			{name: "no address", registered: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newEventsToolFixture(t)
				f.setCallerWithAddress(1, "engineer-1", tc.address)
				f.usePeers(tc.registered)
				if tc.invalidAddr {
					f.invalidateAddress(1, tc.address)
				}
				if tc.ineffective {
					state := f.mod.wakeState()
					state.recordSuccess(1, 61)
					state.markIneffective(1, "send")
				}
				ch := make(chan struct{})
				_, _, closeSub := openEventsSubscription(t, f, 1, ch)
				defer closeSub()

				out := f.query(t, notifyEventsInput{})
				if !out.Wake || out.ReportPeersAddress != tc.wantReport {
					t.Fatalf("wake/report = %v/%v, want true/%v",
						out.Wake, out.ReportPeersAddress, tc.wantReport)
				}
			})
		}
	})

	t.Run("peers expiry evaluated when subscription returned", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		ch := make(chan struct{})
		_, _, closeSub := openEventsSubscription(t, f, 1, ch)
		defer closeSub()
		ws := f.mod.wakeState()
		ws.recordSuccess(1, 61)
		f.clock.Advance(5*time.Minute + time.Nanosecond)

		out := f.query(t, notifyEventsInput{})
		if !out.Wake {
			t.Fatal("wake = false, want true from subscription")
		}
		if !wakeIneffectiveState(ws, 1) {
			t.Fatal("peers state was not expired while subscription wins")
		}
	})

	t.Run("invalidated subscription falls back to peers", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			address    string
			registered bool
			setPeers   bool
			wantWake   bool
		}{
			{name: "no peers", wantWake: false},
			{name: "registered valid", address: "addr-1", registered: true, setPeers: true, wantWake: true},
			{name: "unregistered valid", address: "addr-1", registered: false, setPeers: true, wantWake: false},
			{name: "no address", registered: true, setPeers: true, wantWake: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newEventsToolFixture(t)
				f.setCallerWithAddress(1, "engineer-1", tc.address)
				if tc.setPeers {
					f.usePeers(tc.registered)
				}
				ch := make(chan struct{})
				tracked, st, closeSub := openEventsSubscription(t, f, 1, ch)
				defer closeSub()
				base := f.clock.Now().UTC()
				f.mod.recordWritten(st, tracked, 61,
					base.Add(-subscriptionWrittenRetention), base.Add(-subscriptionWrittenRetention))
				if f.mod.effectiveSubscription(1) {
					t.Fatal("subscription effective after overdue write, want invalid")
				}

				out := f.query(t, notifyEventsInput{})
				if out.Wake != tc.wantWake {
					t.Errorf("wake = %v, want %v", out.Wake, tc.wantWake)
				}
				if out.ReportPeersAddress {
					t.Error("report_peers_address = true, want false")
				}
			})
		}
	})
}

func TestSubscriptionWakeQueryPushedBodyBytes(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	out := f.query(t, notifyEventsInput{After: afterPtr(0), Pushed: wokenPtr(1)})
	if body := eventsToolMarshal(t, out); !bytes.Equal(body, []byte(`{"notifications":[],"wake":false}`)) {
		t.Errorf("response body = %s, want notifications and wake only", body)
	}
}

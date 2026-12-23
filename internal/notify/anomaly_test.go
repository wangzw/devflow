package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type fakeAnomalyStates struct {
	mu      sync.Mutex
	closed  []int64
	err     error
	calls   int
	lastTx  *gorm.DB
	lastIDs []int64
}

func (f *fakeAnomalyStates) Closed(tx *gorm.DB, ids []int64) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastTx = tx
	f.lastIDs = append([]int64(nil), ids...)
	if f.err != nil {
		return nil, f.err
	}
	return append([]int64(nil), f.closed...), nil
}

func (f *fakeAnomalyStates) snapshot() (calls int, lastTx *gorm.DB, lastIDs []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.lastTx, append([]int64(nil), f.lastIDs...)
}

func (f *fakeAnomalyStates) setClosed(ids ...int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append([]int64(nil), ids...)
}

func (f *fakeAnomalyStates) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// TestAnomalyStatesUnsetAndSet checks SetAnomalyStates storage, closedAnomalies dispatch, nil reset, and unset behavior.
func TestAnomalyStatesUnsetAndSet(t *testing.T) {
	t.Parallel()
	m := &module{}

	if got := m.anomalyStates(); got != nil {
		t.Fatalf("anomalyStates before set = %#v, want nil", got)
	}
	closed, ok, err := m.closedAnomalies(nil, []int64{1, 2})
	if err != nil || ok || closed != nil {
		t.Fatalf("closedAnomalies unset = (%v, %v, %v), want (nil, false, nil)", closed, ok, err)
	}

	fake := &fakeAnomalyStates{closed: []int64{2}}
	m.SetAnomalyStates(fake)
	if got := m.anomalyStates(); got != fake {
		t.Fatalf("anomalyStates after set = %#v, want the installed implementation", got)
	}
	tx := &gorm.DB{}
	closed, ok, err = m.closedAnomalies(tx, []int64{1, 2, 3})
	if err != nil {
		t.Fatalf("closedAnomalies: %v", err)
	}
	if !ok || !slices.Equal(closed, []int64{2}) {
		t.Fatalf("closedAnomalies = (%v, %v), want ([2], true)", closed, ok)
	}
	calls, lastTx, lastIDs := fake.snapshot()
	if calls != 1 || lastTx != tx || !slices.Equal(lastIDs, []int64{1, 2, 3}) {
		t.Errorf("Closed call = (calls=%d, tx=%p, ids=%v), want (1, %p, [1 2 3])", calls, lastTx, lastIDs, tx)
	}

	closed, ok, err = m.closedAnomalies(tx, nil)
	if err != nil || ok || closed != nil {
		t.Errorf("closedAnomalies empty ids = (%v, %v, %v), want (nil, false, nil)", closed, ok, err)
	}
	if calls, _, _ := fake.snapshot(); calls != 1 {
		t.Errorf("Closed calls after empty ids = %d, want 1", calls)
	}

	wantErr := errors.New("closed lookup failed")
	fake.mu.Lock()
	fake.err = wantErr
	fake.mu.Unlock()
	closed, ok, err = m.closedAnomalies(tx, []int64{1})
	if !ok || !errors.Is(err, wantErr) || closed != nil {
		t.Errorf("closedAnomalies error = (%v, %v, %v), want (nil, true, %v)", closed, ok, err, wantErr)
	}

	m.SetAnomalyStates(nil)
	if got := m.anomalyStates(); got != nil {
		t.Fatalf("anomalyStates after nil set = %#v, want nil", got)
	}
	if _, ok, err := m.closedAnomalies(tx, []int64{1}); err != nil || ok {
		t.Errorf("closedAnomalies after nil set = (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	if calls, _, _ := fake.snapshot(); calls != 2 {
		t.Errorf("Closed calls after nil set = %d, want 2", calls)
	}

	var nilModule *module
	nilModule.SetAnomalyStates(fake)
	if got := nilModule.anomalyStates(); got != nil {
		t.Errorf("nil module anomalyStates = %#v, want nil", got)
	}
}

// TestClosedAnomaliesUnsetAndEmpty checks that closed_anomalies is omitted
// when no implementation is installed or when Closed returns no ids.
func TestClosedAnomaliesUnsetAndEmpty(t *testing.T) {
	t.Parallel()

	t.Run("unset", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		f.insert(t, pageInsert{
			Event:      recipients.EventAnomaly,
			Text:       "anomaly",
			Data:       storedData{Anomalies: []int64{4, 9}},
			Recipients: []session.SessionID{7},
		})
		got, err := f.read(t, 7, 0)
		if err != nil {
			t.Fatalf("readPage: %v", err)
		}
		if got.Notifications[0].ClosedAnomalies != nil {
			t.Errorf("ClosedAnomalies = %v, want nil", got.Notifications[0].ClosedAnomalies)
		}
		raw, err := json.Marshal(got.Notifications[0])
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if bytes.Contains(raw, []byte("closed_anomalies")) {
			t.Errorf("JSON = %s, must omit closed_anomalies without an implementation", raw)
		}
	})

	t.Run("empty result", func(t *testing.T) {
		t.Parallel()
		f := newPageFixture(t)
		f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
		fake := &fakeAnomalyStates{}
		f.svc.SetAnomalyStates(fake)
		f.insert(t, pageInsert{
			Event:      recipients.EventAnomaly,
			Text:       "anomaly",
			Data:       storedData{Anomalies: []int64{4, 9}},
			Recipients: []session.SessionID{7},
		})
		got, tx, err := f.readTx(t, 7, 0)
		if err != nil {
			t.Fatalf("readPage: %v", err)
		}
		if got.Notifications[0].ClosedAnomalies != nil {
			t.Errorf("ClosedAnomalies = %v, want nil", got.Notifications[0].ClosedAnomalies)
		}
		raw, err := json.Marshal(got.Notifications[0])
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if bytes.Contains(raw, []byte("closed_anomalies")) {
			t.Errorf("JSON = %s, must omit empty closed_anomalies", raw)
		}
		calls, lastTx, lastIDs := fake.snapshot()
		if calls != 1 || lastTx != tx || !slices.Equal(lastIDs, []int64{4, 9}) {
			t.Errorf("Closed call = (calls=%d, tx=%p, ids=%v), want (1, %p, [4 9])", calls, lastTx, lastIDs, tx)
		}
	})
}

// TestClosedAnomaliesMappingAndDedupe checks that one deduplicated Closed call
// covers the page, maps results in each notification's anomalies order, skips
// non-anomaly and empty notifications, and leaves stored rows unchanged.
func TestClosedAnomaliesMappingAndDedupe(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	fake := &fakeAnomalyStates{closed: []int64{4, 9}}
	f.svc.SetAnomalyStates(fake)
	f.insertAll(t, []pageInsert{
		{Event: recipients.EventAnomaly, Text: "one", Data: storedData{Anomalies: []int64{7, 4, 9}}, Recipients: []session.SessionID{7}},
		{Event: recipients.EventAnomaly, Text: "two", Data: storedData{Anomalies: []int64{9, 2, 4}}, Recipients: []session.SessionID{7}},
		{Event: recipients.EventDependencyMet, Text: "not anomaly", Data: storedData{Anomalies: []int64{1}}, Recipients: []session.SessionID{7}},
		{Event: recipients.EventAnomaly, Text: "no anomalies", Data: storedData{}, Recipients: []session.SessionID{7}},
		{Event: recipients.EventAnomaly, Text: "duplicate", Data: storedData{Anomalies: []int64{7, 4, 9}}, Recipients: []session.SessionID{7}},
	})
	before := dbtest.Dump(t, f.db)

	got, tx, err := f.readTx(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	wantClosed := [][]int64{{4, 9}, {9, 4}, nil, nil, {4, 9}}
	if len(got.Notifications) != len(wantClosed) {
		t.Fatalf("got %d notifications, want %d", len(got.Notifications), len(wantClosed))
	}
	for i, want := range wantClosed {
		if !slices.Equal(got.Notifications[i].ClosedAnomalies, want) {
			t.Errorf("notification %d ClosedAnomalies = %v, want %v", i+1, got.Notifications[i].ClosedAnomalies, want)
		}
	}
	if want := []int64{9, 2, 4}; !slices.Equal(got.Notifications[1].Anomalies, want) {
		t.Errorf("notification 2 Anomalies = %v, want unchanged %v", got.Notifications[1].Anomalies, want)
	}
	twoJSON, err := json.Marshal(got.Notifications[1])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !bytes.Contains(twoJSON, []byte(`"closed_anomalies":[9,4]`)) {
		t.Errorf("notification 2 JSON = %s, want closed_anomalies in anomalies order", twoJSON)
	}
	nonAnomalyJSON, err := json.Marshal(got.Notifications[2])
	if err != nil {
		t.Fatalf("json.Marshal non-anomaly: %v", err)
	}
	if bytes.Contains(nonAnomalyJSON, []byte("closed_anomalies")) {
		t.Errorf("non-anomaly JSON = %s, must omit closed_anomalies", nonAnomalyJSON)
	}
	calls, lastTx, lastIDs := fake.snapshot()
	sortedIDs := slices.Clone(lastIDs)
	slices.Sort(sortedIDs)
	if calls != 1 || lastTx != tx || !slices.Equal(sortedIDs, []int64{2, 4, 7, 9}) {
		t.Errorf("Closed call = (calls=%d, tx=%p, ids=%v sorted=%v), want (1, %p, deduplicated set [2 4 7 9])", calls, lastTx, lastIDs, sortedIDs, tx)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("readPage changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if got.Notifications[0].Text != "one" || got.Notifications[1].Text != "two" {
		t.Errorf("texts = (%q, %q), want unchanged bodies", got.Notifications[0].Text, got.Notifications[1].Text)
	}
}

// TestClosedAnomaliesAllClosed checks that every closed id is projected in the
// notification's anomalies order.
func TestClosedAnomaliesAllClosed(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	fake := &fakeAnomalyStates{closed: []int64{4, 7}}
	f.svc.SetAnomalyStates(fake)
	f.insert(t, pageInsert{
		Event:      recipients.EventAnomaly,
		Text:       "all closed",
		Data:       storedData{Anomalies: []int64{7, 4}},
		Recipients: []session.SessionID{7},
	})
	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if want := []int64{7, 4}; !slices.Equal(got.Notifications[0].ClosedAnomalies, want) {
		t.Errorf("ClosedAnomalies = %v, want %v", got.Notifications[0].ClosedAnomalies, want)
	}
	raw, err := json.Marshal(got.Notifications[0])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"closed_anomalies":[7,4]`)) {
		t.Errorf("JSON = %s, want closed_anomalies [7,4]", raw)
	}
}

// TestClosedAnomaliesChangesBetweenReads checks that the projection is
// recomputed at each read while stored rows stay unchanged.
func TestClosedAnomaliesChangesBetweenReads(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	fake := &fakeAnomalyStates{}
	f.svc.SetAnomalyStates(fake)
	f.insert(t, pageInsert{
		Event:      recipients.EventAnomaly,
		Text:       "changing",
		Data:       storedData{Anomalies: []int64{4, 9}},
		Recipients: []session.SessionID{7},
	})
	before := dbtest.Dump(t, f.db)

	first, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("first readPage: %v", err)
	}
	if first.Notifications[0].ClosedAnomalies != nil {
		t.Errorf("first ClosedAnomalies = %v, want nil", first.Notifications[0].ClosedAnomalies)
	}
	fake.setClosed(4)
	second, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("second readPage: %v", err)
	}
	if want := []int64{4}; !slices.Equal(second.Notifications[0].ClosedAnomalies, want) {
		t.Errorf("second ClosedAnomalies = %v, want %v", second.Notifications[0].ClosedAnomalies, want)
	}
	fake.setClosed(4, 9)
	third, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("third readPage: %v", err)
	}
	if want := []int64{4, 9}; !slices.Equal(third.Notifications[0].ClosedAnomalies, want) {
		t.Errorf("third ClosedAnomalies = %v, want %v", third.Notifications[0].ClosedAnomalies, want)
	}
	calls, _, lastIDs := fake.snapshot()
	if calls != 3 || !slices.Equal(lastIDs, []int64{4, 9}) {
		t.Errorf("Closed calls = %d with last ids %v, want 3 with [4 9]", calls, lastIDs)
	}
	if after := dbtest.Dump(t, f.db); after != before {
		t.Errorf("reads changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestClosedAnomaliesNonAnomalyDoesNotCall checks that a page without anomaly
// notifications never calls Closed, even when stored data carries anomalies.
func TestClosedAnomaliesNonAnomalyDoesNotCall(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	fake := &fakeAnomalyStates{closed: []int64{7}}
	f.svc.SetAnomalyStates(fake)
	f.insert(t, pageInsert{
		Event:      recipients.EventDependencyMet,
		Text:       "not anomaly",
		Data:       storedData{Anomalies: []int64{7}},
		Recipients: []session.SessionID{7},
	})
	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if calls, _, _ := fake.snapshot(); calls != 0 {
		t.Errorf("Closed calls = %d, want 0", calls)
	}
	if got.Notifications[0].ClosedAnomalies != nil {
		t.Errorf("ClosedAnomalies = %v, want nil", got.Notifications[0].ClosedAnomalies)
	}
	raw, err := json.Marshal(got.Notifications[0])
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if bytes.Contains(raw, []byte("closed_anomalies")) {
		t.Errorf("JSON = %s, must omit closed_anomalies", raw)
	}
}

// TestClosedAnomaliesErrorRollsBack checks that a Closed error propagates and
// rolls back the query transaction without writing queried_at or rows.
func TestClosedAnomaliesErrorRollsBack(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	t.Run("existing read row unchanged", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{
			Event:      recipients.EventAnomaly,
			Text:       "body",
			Anomalies:  []int64{4, 9},
			Recipients: []session.SessionID{1},
		})
		insertNotifyRead(t, f.db, 1, start)
		f.clock.Advance(time.Hour)
		sentinel := errors.New("closed lookup failed")
		fake := &fakeAnomalyStates{err: sentinel}
		f.mod.SetAnomalyStates(fake)
		before := dbtest.Dump(t, f.db)

		_, err := f.mod.events(t.Context(), notifyEventsInput{})
		if !errors.Is(err, sentinel) {
			t.Fatalf("error = %v, want %v", err, sentinel)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("failed query changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		at, ok := eventsQueriedAt(t, f.db, 1)
		if !ok || !at.Equal(start) {
			t.Errorf("queried_at = %v (present %t), want unchanged %v", at, ok, start)
		}
		calls, lastTx, lastIDs := fake.snapshot()
		if calls != 1 || lastTx != f.session.lastRequireHandle() || !slices.Equal(lastIDs, []int64{4, 9}) {
			t.Errorf("Closed call = (calls=%d, tx=%p, ids=%v), want (1, %p, [4 9])",
				calls, lastTx, lastIDs, f.session.lastRequireHandle())
		}
	})

	t.Run("first query writes no row", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		f.seed(t, eventsToolSeed{
			Event:      recipients.EventAnomaly,
			Text:       "body",
			Anomalies:  []int64{4},
			Recipients: []session.SessionID{1},
		})
		sentinel := errors.New("closed lookup failed")
		f.mod.SetAnomalyStates(&fakeAnomalyStates{err: sentinel})
		before := dbtest.Dump(t, f.db)

		_, err := f.mod.events(t.Context(), notifyEventsInput{})
		if !errors.Is(err, sentinel) {
			t.Fatalf("error = %v, want %v", err, sentinel)
		}
		if after := dbtest.Dump(t, f.db); after != before {
			t.Errorf("failed query changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		if count := eventsReadCount(t, f.db); count != 0 {
			t.Errorf("notify_reads rows = %d, want 0", count)
		}
	})
}

// TestAnomalyStatesConcurrentSetAndRead checks SetAnomalyStates and closedAnomalies are safe under concurrent use.
func TestAnomalyStatesConcurrentSetAndRead(t *testing.T) {
	t.Parallel()
	m := &module{}
	first := &fakeAnomalyStates{closed: []int64{1}}
	second := &fakeAnomalyStates{closed: []int64{2}}
	impls := []AnomalyStates{first, second, nil}

	var wg sync.WaitGroup
	for writer := range 4 {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			for i := range 100 {
				m.SetAnomalyStates(impls[(offset+i)%len(impls)])
			}
		}(writer)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				_ = m.anomalyStates()
				_, _, _ = m.closedAnomalies(nil, []int64{1, 2})
			}
		}()
	}
	wg.Wait()

	final := &fakeAnomalyStates{closed: []int64{1, 2}}
	m.SetAnomalyStates(final)
	closed, ok, err := m.closedAnomalies(nil, []int64{1, 2})
	if err != nil || !ok || !slices.Equal(closed, []int64{1, 2}) {
		t.Errorf("closedAnomalies after concurrent use = (%v, %v, %v), want ([1 2], true, nil)", closed, ok, err)
	}
}

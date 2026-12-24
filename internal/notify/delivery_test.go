package notify

import (
	"bytes"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type deliveryRecorderCall struct {
	name    string
	labels  map[string]string
	seconds float64
}

type deliveryRecorder struct {
	mu    sync.Mutex
	calls []deliveryRecorderCall
}

func (r *deliveryRecorder) RecordHistogram(name string, labels metrics.Labels, seconds float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := make(map[string]string, len(labels))
	for key, value := range labels {
		copied[key] = value
	}
	r.calls = append(r.calls, deliveryRecorderCall{name: name, labels: copied, seconds: seconds})
}

func (r *deliveryRecorder) snapshot() []deliveryRecorderCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]deliveryRecorderCall, len(r.calls))
	for i, call := range r.calls {
		labels := make(map[string]string, len(call.labels))
		for key, value := range call.labels {
			labels[key] = value
		}
		out[i] = deliveryRecorderCall{name: call.name, labels: labels, seconds: call.seconds}
	}
	return out
}

func seedDeliveryNotice(
	t *testing.T,
	f *eventsToolFixture,
	seed eventsToolSeed,
	projectID external.ProjectID,
) int64 {
	t.Helper()
	number := f.seed(t, seed)
	if projectID != 0 {
		if err := f.db.Exec(
			`UPDATE notifications SET project_id = ? WHERE number = ?`,
			int64(projectID), number,
		).Error; err != nil {
			t.Fatalf("set project_id %d on notification %d: %v", projectID, number, err)
		}
	}
	return number
}

func recipientDeliveredAt(
	t *testing.T, db *gorm.DB, sid session.SessionID, number int64,
) *time.Time {
	t.Helper()
	var rows []struct {
		DeliveredAt *time.Time `gorm:"column:delivered_at"`
	}
	if err := db.Raw(
		`SELECT delivered_at FROM notification_recipients WHERE session_id = ? AND number = ?`,
		int64(sid), number,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("read delivered_at for session %d notification %d: %v", sid, number, err)
	}
	if len(rows) != 1 {
		t.Fatalf("recipient rows for session %d notification %d = %d, want 1", sid, number, len(rows))
	}
	return rows[0].DeliveredAt
}

func setRecipientDeliveredAt(
	t *testing.T, db *gorm.DB, sid session.SessionID, number int64, at time.Time,
) {
	t.Helper()
	result := db.Exec(
		`UPDATE notification_recipients SET delivered_at = ? WHERE session_id = ? AND number = ?`,
		at.UTC(), int64(sid), number,
	)
	if result.Error != nil {
		t.Fatalf("set delivered_at for session %d notification %d: %v", sid, number, result.Error)
	}
	if result.RowsAffected != 1 {
		t.Fatalf("set delivered_at affected %d rows, want 1", result.RowsAffected)
	}
}

func TestEventsDeliveryFirstQueryWritesDeliveredAtAndPollSample(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	recorder := &deliveryRecorder{}
	f.mod.recorder = recorder
	ext := f.mod.external.(*fakeExternal)
	ext.putProject(external.Project{ID: 42, Name: "acme/current"})

	start := f.clock.Now()
	createdAt := start.Add(-3 * time.Minute)
	number := seedDeliveryNotice(t, f, eventsToolSeed{
		CreatedAt:  createdAt,
		Project:    "old/name",
		Text:       "first delivery",
		Recipients: []session.SessionID{1},
	}, 42)

	f.clock.Advance(2 * time.Minute)
	queryAt := f.clock.Now()
	out := f.query(t, notifyEventsInput{After: afterPtr(0)})
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{number}) {
		t.Fatalf("numbers = %v, want [%d]", got, number)
	}
	deliveredAt := recipientDeliveredAt(t, f.db, 1, number)
	if deliveredAt == nil || !deliveredAt.Equal(queryAt) {
		t.Fatalf("delivered_at = %v, want query time %v", deliveredAt, queryAt)
	}
	if deliveredAt.Equal(createdAt) {
		t.Errorf("delivered_at = created_at %v, want the query time", createdAt)
	}

	calls := recorder.snapshot()
	if len(calls) != 1 {
		t.Fatalf("recorded calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.name != deliveryMetricName {
		t.Errorf("metric name = %q, want %q", call.name, deliveryMetricName)
	}
	if call.labels["project"] != "acme/current" {
		t.Errorf("project label = %q, want acme/current", call.labels["project"])
	}
	if call.labels["channel"] != deliveryChannelPoll {
		t.Errorf("channel label = %q, want %q", call.labels["channel"], deliveryChannelPoll)
	}
	if len(call.labels) != 2 {
		t.Errorf("labels = %v, want exactly project and channel", call.labels)
	}
	if want := queryAt.Sub(createdAt).Seconds(); call.seconds != want {
		t.Errorf("seconds = %v, want %v", call.seconds, want)
	}

	body := eventsToolMarshal(t, out)
	if bytes.Contains(body, []byte("delivered_at")) {
		t.Errorf("response %s exposes delivered_at, want no new fields", body)
	}
}

func TestEventsDeliveryWokenQueryUsesPollAfterWakeChannel(t *testing.T) {
	t.Parallel()

	t.Run("matched woken", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		recorder := &deliveryRecorder{}
		f.mod.recorder = recorder
		f.mod.external.(*fakeExternal).putProject(external.Project{ID: 42, Name: "acme/app"})
		number := seedDeliveryNotice(t, f, eventsToolSeed{
			Project:    "acme/app",
			Recipients: []session.SessionID{1},
		}, 42)
		f.mod.wakeState().recordSuccess(1, number)

		out := f.query(t, notifyEventsInput{After: afterPtr(0), Woken: wokenPtr(number)})
		if !out.Wake {
			t.Fatalf("matched woken did not confirm wake")
		}
		calls := recorder.snapshot()
		if len(calls) != 1 || calls[0].labels["channel"] != deliveryChannelPollAfterWake {
			t.Fatalf("recorded calls = %+v, want one with channel %q", calls, deliveryChannelPollAfterWake)
		}
	})

	t.Run("mismatched woken", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCallerWithAddress(1, "engineer-1", "addr-1")
		f.usePeers(true)
		recorder := &deliveryRecorder{}
		f.mod.recorder = recorder
		f.mod.external.(*fakeExternal).putProject(external.Project{ID: 42, Name: "acme/app"})
		seedDeliveryNotice(t, f, eventsToolSeed{
			Project:    "acme/app",
			Recipients: []session.SessionID{1},
		}, 42)
		state := f.mod.wakeState()
		state.recordSuccess(1, 61)
		state.markIneffective(1, "send")

		out := f.query(t, notifyEventsInput{After: afterPtr(0), Woken: wokenPtr(99)})
		if out.Wake {
			t.Fatalf("mismatched woken restored wake")
		}
		calls := recorder.snapshot()
		if len(calls) != 1 || calls[0].labels["channel"] != deliveryChannelPollAfterWake {
			t.Fatalf("recorded calls = %+v, want one with channel %q", calls, deliveryChannelPollAfterWake)
		}
	})

	t.Run("no woken", func(t *testing.T) {
		t.Parallel()
		f := newEventsToolFixture(t)
		f.setCaller(1, "engineer-1")
		recorder := &deliveryRecorder{}
		f.mod.recorder = recorder
		f.mod.external.(*fakeExternal).putProject(external.Project{ID: 42, Name: "acme/app"})
		seedDeliveryNotice(t, f, eventsToolSeed{
			Project:    "acme/app",
			Recipients: []session.SessionID{1},
		}, 42)

		f.query(t, notifyEventsInput{After: afterPtr(0)})
		calls := recorder.snapshot()
		if len(calls) != 1 || calls[0].labels["channel"] != deliveryChannelPoll {
			t.Fatalf("recorded calls = %+v, want one with channel %q", calls, deliveryChannelPoll)
		}
	})
}

func TestEventsDeliveryDoesNotSampleRepeatedOrAlreadyDeliveredRows(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.putName(2, "architect")
	recorder := &deliveryRecorder{}
	f.mod.recorder = recorder
	ext := f.mod.external.(*fakeExternal)
	ext.putProject(external.Project{ID: 42, Name: "acme/app"})

	first := seedDeliveryNotice(t, f, eventsToolSeed{
		Text:       "first",
		Recipients: []session.SessionID{1, 2},
	}, 42)
	second := seedDeliveryNotice(t, f, eventsToolSeed{
		Text:       "already delivered",
		Recipients: []session.SessionID{1},
	}, 42)
	third := seedDeliveryNotice(t, f, eventsToolSeed{
		Text:       "third",
		Recipients: []session.SessionID{1},
	}, 42)
	start := f.clock.Now()
	previous := start.Add(-time.Hour)
	setRecipientDeliveredAt(t, f.db, 1, second, previous)

	f.clock.Advance(time.Minute)
	firstQueryAt := f.clock.Now()
	out := f.query(t, notifyEventsInput{After: afterPtr(0)})
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{first, second, third}) {
		t.Fatalf("numbers = %v, want [%d %d %d]", got, first, second, third)
	}
	if got := recipientDeliveredAt(t, f.db, 1, first); got == nil || !got.Equal(firstQueryAt) {
		t.Errorf("first delivered_at = %v, want %v", got, firstQueryAt)
	}
	if got := recipientDeliveredAt(t, f.db, 1, second); got == nil || !got.Equal(previous) {
		t.Errorf("already delivered row delivered_at = %v, want unchanged %v", got, previous)
	}
	if got := recipientDeliveredAt(t, f.db, 1, third); got == nil || !got.Equal(firstQueryAt) {
		t.Errorf("third delivered_at = %v, want %v", got, firstQueryAt)
	}
	if got := recipientDeliveredAt(t, f.db, 2, first); got != nil {
		t.Errorf("other session delivered_at = %v, want NULL", got)
	}
	if calls := recorder.snapshot(); len(calls) != 2 {
		t.Fatalf("recorded calls = %d, want 2 for undelivered rows only", len(calls))
	}
	if got := ext.getCount(); got != 1 {
		t.Errorf("external.Get calls = %d, want 1 for the deduplicated project", got)
	}

	f.clock.Advance(5 * time.Minute)
	repeatedAt := f.clock.Now()
	if got := eventsToolNumbers(f.query(t, notifyEventsInput{After: afterPtr(0)})); !slices.Equal(got, []int64{first, second, third}) {
		t.Fatalf("repeated query numbers = %v, want all three", got)
	}
	if got := recipientDeliveredAt(t, f.db, 1, first); got == nil || !got.Equal(firstQueryAt) {
		t.Errorf("first delivered_at after repeat = %v, want unchanged %v", got, firstQueryAt)
	}
	if got := recipientDeliveredAt(t, f.db, 1, third); got == nil || !got.Equal(firstQueryAt) {
		t.Errorf("third delivered_at after repeat = %v, want unchanged %v", got, firstQueryAt)
	}
	if got := recipientDeliveredAt(t, f.db, 1, second); got == nil || !got.Equal(previous) {
		t.Errorf("second delivered_at after repeat = %v, want unchanged %v", got, previous)
	}
	if repeatedAt.Equal(firstQueryAt) {
		t.Fatal("test clock did not advance between queries")
	}
	if calls := recorder.snapshot(); len(calls) != 2 {
		t.Errorf("recorded calls after repeat = %d, want still 2", len(calls))
	}
}

func TestEventsDeliverySampleOnlyAfterCommitRollsBackOnProjectionError(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	recorder := &deliveryRecorder{}
	f.mod.recorder = recorder
	f.mod.external.(*fakeExternal).putProject(external.Project{ID: 42, Name: "acme/app"})
	number := seedDeliveryNotice(t, f, eventsToolSeed{
		Event:      recipients.EventAnomaly,
		Text:       "anomaly",
		Anomalies:  []int64{4, 9},
		Recipients: []session.SessionID{1},
	}, 42)
	sentinel := errors.New("anomaly projection failed")
	f.mod.SetAnomalyStates(&fakeAnomalyStates{err: sentinel})

	if _, err := f.mod.events(t.Context(), notifyEventsInput{After: afterPtr(0)}); !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want %v", err, sentinel)
	}
	if got := recipientDeliveredAt(t, f.db, 1, number); got != nil {
		t.Errorf("delivered_at = %v, want NULL after rollback", got)
	}
	if calls := recorder.snapshot(); len(calls) != 0 {
		t.Errorf("recorded calls = %d, want 0 after rollback", len(calls))
	}
	if count := eventsReadCount(t, f.db); count != 0 {
		t.Errorf("notify_reads rows = %d, want 0 after rollback", count)
	}
}

func TestEventsDeliverySkipsZeroProjectAndResolvesCurrentProjectName(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	recorder := &deliveryRecorder{}
	f.mod.recorder = recorder
	ext := f.mod.external.(*fakeExternal)
	ext.putProject(external.Project{ID: 7, Name: "acme/current"})

	zero := seedDeliveryNotice(t, f, eventsToolSeed{
		Text:       "no project",
		Project:    "ignored/stored",
		Recipients: []session.SessionID{1},
	}, 0)
	first := seedDeliveryNotice(t, f, eventsToolSeed{
		Text:       "project one",
		Project:    "acme/stale",
		Recipients: []session.SessionID{1},
	}, 7)
	second := seedDeliveryNotice(t, f, eventsToolSeed{
		Text:       "project two",
		Project:    "acme/stale",
		Recipients: []session.SessionID{1},
	}, 7)

	f.clock.Advance(30 * time.Second)
	queryAt := f.clock.Now()
	out := f.query(t, notifyEventsInput{After: afterPtr(0)})
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{zero, first, second}) {
		t.Fatalf("numbers = %v, want [%d %d %d]", got, zero, first, second)
	}
	for _, number := range []int64{zero, first, second} {
		if got := recipientDeliveredAt(t, f.db, 1, number); got == nil || !got.Equal(queryAt) {
			t.Errorf("notification %d delivered_at = %v, want %v", number, got, queryAt)
		}
	}
	if got := ext.getCount(); got != 1 {
		t.Errorf("external.Get calls = %d, want 1 for the deduplicated project", got)
	}
	handle := ext.lastGetHandle()
	if handle == nil || handle != f.session.lastRequireHandle() {
		t.Errorf("external.Get handle = %p, want query transaction %p", handle, f.session.lastRequireHandle())
	} else if writeTx, ok := handle.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); !ok || !writeTx.IsWriteTransaction() {
		t.Errorf("external.Get handle connection %T is not a write transaction", handle.Statement.ConnPool)
	}

	calls := recorder.snapshot()
	if len(calls) != 2 {
		t.Fatalf("recorded calls = %d, want 2 project notifications", len(calls))
	}
	for _, call := range calls {
		if call.labels["project"] != "acme/current" {
			t.Errorf("project label = %q, want current name acme/current", call.labels["project"])
		}
		if call.labels["channel"] != deliveryChannelPoll {
			t.Errorf("channel label = %q, want %q", call.labels["channel"], deliveryChannelPoll)
		}
	}
}

func TestEventsDeliveryChannelConstants(t *testing.T) {
	t.Parallel()
	if deliveryChannelSubscription != "subscription" ||
		deliveryChannelPollAfterWake != "poll_after_wake" ||
		deliveryChannelPoll != "poll" {
		t.Fatalf("delivery channel constants = %q, %q, %q, want subscription, poll_after_wake, poll",
			deliveryChannelSubscription, deliveryChannelPollAfterWake, deliveryChannelPoll)
	}
}

func TestEventsDeliveryWithoutRecorderStillWritesDeliveredAt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		setup func() metrics.Recorder
	}{
		{name: "nil recorder", setup: func() metrics.Recorder { return nil }},
		{
			name: "noop recorder",
			setup: func() metrics.Recorder {
				noop, _ := metrics.NewNoop()
				return noop
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newEventsToolFixture(t)
			f.setCaller(1, "engineer-1")
			f.mod.recorder = tc.setup()
			f.mod.external.(*fakeExternal).putProject(external.Project{ID: 42, Name: "acme/app"})
			number := seedDeliveryNotice(t, f, eventsToolSeed{
				Project:    "acme/app",
				Recipients: []session.SessionID{1},
			}, 42)

			f.clock.Advance(time.Minute)
			queryAt := f.clock.Now()
			out := f.query(t, notifyEventsInput{After: afterPtr(0)})
			if got := eventsToolNumbers(out); !slices.Equal(got, []int64{number}) {
				t.Fatalf("numbers = %v, want [%d]", got, number)
			}
			if got := recipientDeliveredAt(t, f.db, 1, number); got == nil || !got.Equal(queryAt) {
				t.Errorf("delivered_at = %v, want %v", got, queryAt)
			}
		})
	}
}

func TestEventsDeliverySkipsRowsBackfilledByMigration(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "notify.db")
	old, closeOld := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0004_notify_reads.sql"))
	createdAt := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	if err := old.Exec(
		`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		1, 0, 0, recipients.EventUnitLanded, createdAt, "upgraded notification", `{}`, createdAt,
	).Error; err != nil {
		t.Fatalf("seed pre-upgrade notification: %v", err)
	}
	if err := old.Exec(
		`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
		1, 1,
	).Error; err != nil {
		t.Fatalf("seed pre-upgrade recipient: %v", err)
	}
	closeOld()

	db, _ := openNotifyMigrationsAt(t, path, Module(Options{}))
	if got := recipientDeliveredAt(t, db, 1, 1); got == nil || !got.Equal(createdAt) {
		t.Fatalf("migration backfill delivered_at = %v, want created_at %v", got, createdAt)
	}

	clk := testclock.New(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	sess := &fakeSession{}
	sess.setCaller(session.Caller{
		Session: session.Session{ID: 1, Name: "engineer-1"},
		Key:     "engineer-1",
	})
	sess.putName(1, "engineer-1")
	recorder := &deliveryRecorder{}
	logs := &bytes.Buffer{}
	m := &module{
		clock:     clk,
		retention: time.Hour,
		db:        db,
		external:  &fakeExternal{},
		session:   sess,
		recorder:  recorder,
		logger:    slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}

	out, err := m.events(t.Context(), notifyEventsInput{After: afterPtr(0)})
	if err != nil {
		t.Fatalf("notify.events: %v", err)
	}
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{1}) {
		t.Fatalf("numbers = %v, want [1]", got)
	}
	if got := recipientDeliveredAt(t, db, 1, 1); got == nil || !got.Equal(createdAt) {
		t.Errorf("delivered_at after query = %v, want backfilled value %v unchanged", got, createdAt)
	}
	if calls := recorder.snapshot(); len(calls) != 0 {
		t.Errorf("recorded calls = %d, want 0 for backfilled rows", len(calls))
	}
}

func TestEventsDeliveryClampsNegativeLatencyToZero(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	recorder := &deliveryRecorder{}
	f.mod.recorder = recorder
	f.mod.external.(*fakeExternal).putProject(external.Project{ID: 42, Name: "acme/app"})
	start := f.clock.Now()
	number := seedDeliveryNotice(t, f, eventsToolSeed{
		CreatedAt:  start,
		Project:    "acme/app",
		Recipients: []session.SessionID{1},
	}, 42)

	f.clock.Reset(start.Add(-time.Hour))
	queryAt := f.clock.Now()
	f.query(t, notifyEventsInput{After: afterPtr(0)})
	if got := recipientDeliveredAt(t, f.db, 1, number); got == nil || !got.Equal(queryAt) {
		t.Errorf("delivered_at = %v, want earlier query time %v", got, queryAt)
	}
	calls := recorder.snapshot()
	if len(calls) != 1 {
		t.Fatalf("recorded calls = %d, want 1", len(calls))
	}
	if calls[0].seconds != 0 {
		t.Errorf("seconds = %v, want 0 for negative latency", calls[0].seconds)
	}
}

func TestEventsDeliveryProjectLookupFailure(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	recorder := &deliveryRecorder{}
	f.mod.recorder = recorder
	ext := f.mod.external.(*fakeExternal)
	ext.setGetErr(errors.New("project lookup unavailable"))
	number := seedDeliveryNotice(t, f, eventsToolSeed{
		Text:       "project notification",
		Project:    "acme/stale",
		Recipients: []session.SessionID{1},
	}, 42)

	f.clock.Advance(time.Minute)
	queryAt := f.clock.Now()
	out := f.query(t, notifyEventsInput{After: afterPtr(0)})
	if got := eventsToolNumbers(out); !slices.Equal(got, []int64{number}) {
		t.Fatalf("numbers = %v, want [%d]", got, number)
	}
	if got := recipientDeliveredAt(t, f.db, 1, number); got == nil || !got.Equal(queryAt) {
		t.Errorf("delivered_at = %v, want query time %v", got, queryAt)
	}
	if calls := recorder.snapshot(); len(calls) != 0 {
		t.Errorf("recorded calls = %d, want 0 when the project lookup fails", len(calls))
	}
	logs := f.logs.String()
	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "project_id=42") {
		t.Errorf("logs = %q, want a WARN naming project_id 42", logs)
	}
}

package notify

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type readStateFixture struct {
	db      *gorm.DB
	session *fakeSession
	mod     *module
}

func newReadStateFixture(t *testing.T) *readStateFixture {
	t.Helper()
	handle := dbtest.Open(t, Module(Options{})).WithContext(t.Context())
	deleteNotifyReadMarker(t, handle)
	sess := &fakeSession{}
	return &readStateFixture{
		db:      handle,
		session: sess,
		mod:     &module{db: handle, session: sess},
	}
}

func readStatesBySession(t *testing.T, states []ReadState) map[session.SessionID]ReadState {
	t.Helper()
	out := make(map[session.SessionID]ReadState, len(states))
	for _, state := range states {
		if _, ok := out[state.Session]; ok {
			t.Errorf("ReadStates returned duplicate session %d", state.Session)
		}
		out[state.Session] = state
	}
	return out
}

func insertNotifyRead(t *testing.T, tx *gorm.DB, id session.SessionID, at time.Time) {
	t.Helper()
	if err := tx.Exec(`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)`, id, at).Error; err != nil {
		t.Fatalf("insert notify_reads for session %d: %v", id, err)
	}
}

func insertNotifyReadNull(t *testing.T, tx *gorm.DB, id session.SessionID) {
	t.Helper()
	if err := tx.Exec(`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, NULL)`, id).Error; err != nil {
		t.Fatalf("insert null notify_reads for session %d: %v", id, err)
	}
}

func seedNotifyRead(t *testing.T, tx *gorm.DB, id session.SessionID, acked, offered int64, queriedAt *time.Time) {
	t.Helper()
	if err := tx.Exec(
		`INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET
			acked = excluded.acked,
			offered = excluded.offered,
			queried_at = excluded.queried_at`,
		int64(id), acked, offered, queriedAt,
	).Error; err != nil {
		t.Fatalf("seed notify_reads for session %d: %v", id, err)
	}
}

func deleteNotifyReadMarker(t *testing.T, tx *gorm.DB) {
	t.Helper()
	if err := tx.Exec(`DELETE FROM notify_reads WHERE session_id = 0`).Error; err != nil {
		t.Fatalf("delete notify_reads marker: %v", err)
	}
}

func seedReadStateNotice(t *testing.T, tx *gorm.DB, number int64, createdAt time.Time, ids ...session.SessionID) {
	t.Helper()
	at := createdAt.Add(-time.Hour)
	if err := tx.Exec(
		`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at) VALUES (?, 0, 0, ?, ?, ?, '{}', ?)`,
		number, recipients.EventUnitLanded, at, fmt.Sprintf("notification %d", number), createdAt,
	).Error; err != nil {
		t.Fatalf("seed notification %d: %v", number, err)
	}
	for _, id := range ids {
		if err := tx.Exec(
			`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
			int64(id), number,
		).Error; err != nil {
			t.Fatalf("seed recipient session %d for notification %d: %v", id, number, err)
		}
	}
}

func requireReadTime(t *testing.T, label string, got, want *time.Time) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s = %v, want nil", label, *got)
		}
		return
	}
	if got == nil || !got.Equal(*want) {
		t.Errorf("%s = %v, want %v", label, got, *want)
	}
}

func requireReadState(t *testing.T, state ReadState, acked, offered int64, unread int, oldestUnread, oldestUnoffered *time.Time) {
	t.Helper()
	if state.Acked != acked || state.Offered != offered {
		t.Errorf("session %d Acked/Offered = %d/%d, want %d/%d",
			state.Session, state.Acked, state.Offered, acked, offered)
	}
	if state.Unread != unread {
		t.Errorf("session %d Unread = %d, want %d", state.Session, state.Unread, unread)
	}
	requireReadTime(t, fmt.Sprintf("session %d OldestUnreadAt", state.Session), state.OldestUnreadAt, oldestUnread)
	requireReadTime(t, fmt.Sprintf("session %d OldestUnofferedAt", state.Session), state.OldestUnofferedAt, oldestUnoffered)
}

func countReadStateTable(t *testing.T, tx *gorm.DB, table string) int64 {
	t.Helper()
	var count int64
	if err := tx.Raw(`SELECT COUNT(*) FROM ` + table).Scan(&count).Error; err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

// TestReadStatesEmptySessions checks that no sessions yields an empty result through the caller transaction.
func TestReadStatesEmptySessions(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("ReadStates = %#v, want non-nil empty slice", got)
	}
	if f.session.allCallCount() != 1 {
		t.Errorf("session.All calls = %d, want 1", f.session.allCallCount())
	}
	if f.session.lastAllHandle() != f.db {
		t.Error("session.All did not receive the caller transaction")
	}
}

// TestReadStatesMultiSessionsAndRows checks one row per session mapped by session ID with and without notify_reads rows.
func TestReadStatesMultiSessionsAndRows(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(
		session.Session{ID: 3, Name: "gamma", PeersAddress: "addr-3"},
		session.Session{ID: 1, Name: "alpha", PeersAddress: "addr-1"},
		session.Session{ID: 2, Name: "beta"},
	)
	first := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	third := time.Date(2026, 12, 17, 10, 5, 0, 0, time.UTC)
	insertNotifyRead(t, f.db, 1, first)
	insertNotifyRead(t, f.db, 3, third)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("ReadStates returned %d rows, want 3", len(got))
	}
	if f.session.lastAllHandle() != f.db {
		t.Error("session.All did not receive the caller transaction")
	}
	bySession := readStatesBySession(t, got)
	for _, tc := range []struct {
		id   session.SessionID
		want *time.Time
	}{
		{id: 1, want: &first},
		{id: 2, want: nil},
		{id: 3, want: &third},
	} {
		state, ok := bySession[tc.id]
		if !ok {
			t.Errorf("ReadStates has no row for session %d", tc.id)
			continue
		}
		if tc.want == nil {
			if state.LastQueriedAt != nil {
				t.Errorf("session %d LastQueriedAt = %v, want nil", tc.id, *state.LastQueriedAt)
			}
		} else if state.LastQueriedAt == nil || !state.LastQueriedAt.Equal(*tc.want) {
			t.Errorf("session %d LastQueriedAt = %v, want %v", tc.id, state.LastQueriedAt, *tc.want)
		}
		if state.Wake != WakeNone {
			t.Errorf("session %d Wake = %q, want %q", tc.id, state.Wake, WakeNone)
		}
	}

	var count int64
	if err := f.db.Raw(`SELECT COUNT(*) FROM notify_reads`).Scan(&count).Error; err != nil {
		t.Fatalf("count notify_reads: %v", err)
	}
	if count != 2 {
		t.Errorf("notify_reads rows after ReadStates = %d, want 2", count)
	}
}

// TestReadStatesExistingNullRow checks an existing notify_reads row with a
// NULL queried_at reports nil LastQueriedAt, like a session with no row.
func TestReadStatesExistingNullRow(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(session.Session{ID: 1}, session.Session{ID: 2})
	insertNotifyReadNull(t, f.db, 1)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	bySession := readStatesBySession(t, got)
	if len(bySession) != 2 {
		t.Fatalf("ReadStates returned %d rows, want 2", len(bySession))
	}
	for _, id := range []session.SessionID{1, 2} {
		state, ok := bySession[id]
		if !ok {
			t.Errorf("ReadStates has no row for session %d", id)
			continue
		}
		if state.LastQueriedAt != nil {
			t.Errorf("session %d LastQueriedAt = %v, want nil for NULL queried_at", id, *state.LastQueriedAt)
		}
		if state.Wake != WakeNone {
			t.Errorf("session %d Wake = %q, want %q", id, state.Wake, WakeNone)
		}
	}

	var count int64
	if err := f.db.Raw(`SELECT COUNT(*) FROM notify_reads`).Scan(&count).Error; err != nil {
		t.Fatalf("count notify_reads: %v", err)
	}
	if count != 1 {
		t.Errorf("notify_reads rows after ReadStates = %d, want 1", count)
	}
}

// TestReadStatesReflectsCommittedRows checks ReadStates sees rows written by committed query transactions without caching.
func TestReadStatesReflectsCommittedRows(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(session.Session{ID: 1}, session.Session{ID: 2})
	first := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	later := first.Add(2 * time.Minute)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates before writes: %v", err)
	}
	for _, state := range got {
		if state.LastQueriedAt != nil {
			t.Fatalf("session %d LastQueriedAt = %v before any write, want nil", state.Session, *state.LastQueriedAt)
		}
	}

	if err = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Exec(`INSERT INTO notify_reads (session_id, queried_at) VALUES (1, ?)`, first).Error
	}); err != nil {
		t.Fatalf("write notify_reads: %v", err)
	}
	got, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after insert: %v", err)
	}
	bySession := readStatesBySession(t, got)
	if state := bySession[1]; state.LastQueriedAt == nil || !state.LastQueriedAt.Equal(first) {
		t.Errorf("session 1 LastQueriedAt = %v, want %v", state.LastQueriedAt, first)
	}
	if state := bySession[2]; state.LastQueriedAt != nil {
		t.Errorf("session 2 LastQueriedAt = %v, want nil", *state.LastQueriedAt)
	}

	if err = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Exec(`UPDATE notify_reads SET queried_at = ? WHERE session_id = 1`, later).Error
	}); err != nil {
		t.Fatalf("update notify_reads: %v", err)
	}
	got, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after update: %v", err)
	}
	bySession = readStatesBySession(t, got)
	if state := bySession[1]; state.LastQueriedAt == nil || !state.LastQueriedAt.Equal(later) {
		t.Errorf("session 1 LastQueriedAt after update = %v, want %v", state.LastQueriedAt, later)
	}
}

// TestReadStatesWakeSubscription checks ReadStates reports WakeSubscription
// for a session with an effective subscription and returns to WakeNone after
// the subscription closes.
func TestReadStatesWakeSubscription(t *testing.T) {
	t.Parallel()
	h := newSubscriptionWakeHarness(t, false)
	h.session.setSessions(session.Session{ID: 7})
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
	if got := readStatesBySession(t, states)[7].Wake; got != WakeNone {
		t.Errorf("Wake after close = %q, want %q", got, WakeNone)
	}
}

// TestReadStatesReflectsEventsQuery checks that ReadStates sees the queried_at
// written by a real notify.events query.
func TestReadStatesReflectsEventsQuery(t *testing.T) {
	t.Parallel()
	f := newEventsToolFixture(t)
	f.setCaller(1, "engineer-1")
	f.session.setSessions(
		session.Session{ID: 1, Name: "engineer-1"},
		session.Session{ID: 2, Name: "architect"},
	)
	first := f.clock.Now()
	f.events(t, 0)

	states, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after first query: %v", err)
	}
	bySession := readStatesBySession(t, states)
	if len(bySession) != 2 {
		t.Fatalf("ReadStates returned %d rows, want 2", len(bySession))
	}
	if state := bySession[1]; state.LastQueriedAt == nil || !state.LastQueriedAt.Equal(first) {
		t.Errorf("session 1 LastQueriedAt = %v, want queried_at %v from notify.events", state.LastQueriedAt, first)
	}
	if state := bySession[2]; state.LastQueriedAt != nil {
		t.Errorf("session 2 LastQueriedAt = %v, want nil", *state.LastQueriedAt)
	}

	f.clock.Advance(5 * time.Minute)
	second := f.clock.Now()
	f.events(t, 0)
	states, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after second query: %v", err)
	}
	bySession = readStatesBySession(t, states)
	if state := bySession[1]; state.LastQueriedAt == nil || !state.LastQueriedAt.Equal(second) {
		t.Errorf("session 1 LastQueriedAt after second query = %v, want %v", state.LastQueriedAt, second)
	}
}

// TestReadStatesCallerTxWithoutCacheOrCommit checks ReadStates reads the passed transaction, sees changes between calls, and does not commit.
func TestReadStatesCallerTxWithoutCacheOrCommit(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(session.Session{ID: 7})
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	tx := f.db.Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	rolledBack := false
	defer func() {
		if !rolledBack {
			_ = tx.Rollback().Error
		}
	}()

	before, err := f.mod.ReadStates(tx)
	if err != nil {
		t.Fatalf("ReadStates before insert: %v", err)
	}
	if f.session.lastAllHandle() != tx {
		t.Error("session.All did not receive the caller transaction")
	}
	if len(before) != 1 || before[0].LastQueriedAt != nil {
		t.Fatalf("ReadStates before insert = %+v, want one nil LastQueriedAt", before)
	}

	insertNotifyRead(t, tx, 7, at)
	after, err := f.mod.ReadStates(tx)
	if err != nil {
		t.Fatalf("ReadStates after insert: %v", err)
	}
	if len(after) != 1 || after[0].LastQueriedAt == nil || !after[0].LastQueriedAt.Equal(at) {
		t.Fatalf("ReadStates after insert = %+v, want LastQueriedAt %v", after, at)
	}

	if err = tx.Rollback().Error; err != nil {
		t.Fatalf("rollback transaction: %v", err)
	}
	rolledBack = true

	var count int64
	if err = f.db.Raw(`SELECT COUNT(*) FROM notify_reads`).Scan(&count).Error; err != nil {
		t.Fatalf("count notify_reads: %v", err)
	}
	if count != 0 {
		t.Errorf("notify_reads rows after rollback = %d, want 0; ReadStates committed the transaction", count)
	}
	outside, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates outside transaction: %v", err)
	}
	if len(outside) != 1 || outside[0].LastQueriedAt != nil {
		t.Errorf("ReadStates outside transaction = %+v, want cached value not retained", outside)
	}
}

// TestReadStatesPropagatesErrors checks session.All and notify_reads query errors are returned unchanged.
func TestReadStatesPropagatesErrors(t *testing.T) {
	t.Parallel()

	t.Run("all error", func(t *testing.T) {
		f := newReadStateFixture(t)
		want := apperr.New(apperr.Internal, "session.All failed")
		f.session.setSessions(session.Session{ID: 1})
		f.session.setAllErr(want)

		_, err := f.mod.ReadStates(f.db)
		if !errors.Is(err, want) {
			t.Errorf("ReadStates error = %v, want the session.All error %v", err, want)
		}
	})

	t.Run("DB error", func(t *testing.T) {
		f := newReadStateFixture(t)
		f.session.setSessions(session.Session{ID: 1})
		if err := f.db.Exec(`DROP TABLE notify_reads`).Error; err != nil {
			t.Fatalf("drop notify_reads: %v", err)
		}

		_, err := f.mod.ReadStates(f.db)
		if err == nil {
			t.Fatal("ReadStates succeeded without notify_reads table")
		}
		if !strings.Contains(err.Error(), "notify_reads") {
			t.Errorf("ReadStates error = %v, want the raw notify_reads query error", err)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("ReadStates converted DB error to apperr code %q, want raw error", code)
		}
		if f.session.allCallCount() != 1 || f.session.lastAllHandle() != f.db {
			t.Error("session.All was not called in the caller transaction")
		}
	})

	t.Run("stats DB error", func(t *testing.T) {
		f := newReadStateFixture(t)
		f.session.setSessions(session.Session{ID: 1})
		if err := f.db.Exec(`DROP TABLE notification_recipients`).Error; err != nil {
			t.Fatalf("drop notification_recipients: %v", err)
		}

		_, err := f.mod.ReadStates(f.db)
		if err == nil {
			t.Fatal("ReadStates succeeded without notification_recipients table")
		}
		if !strings.Contains(err.Error(), "notification_recipients") {
			t.Errorf("ReadStates error = %v, want the raw stats query error", err)
		}
		if code, ok := apperr.CodeOf(err); ok {
			t.Errorf("ReadStates converted stats error to apperr code %q, want raw error", code)
		}
		if f.session.allCallCount() != 1 || f.session.lastAllHandle() != f.db {
			t.Error("session.All was not called in the caller transaction")
		}
	})
}

// TestReadStatesNoReadRows checks sessions without notify_reads rows report
// zero positions and count notifications above zero.
func TestReadStatesNoReadRows(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(
		session.Session{ID: 1, Name: "one"},
		session.Session{ID: 2, Name: "two"},
		session.Session{ID: 3, Name: "three"},
	)
	first := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	second := first.Add(10 * time.Minute)
	third := first.Add(20 * time.Minute)
	seedReadStateNotice(t, f.db, 1, second, 1)
	seedReadStateNotice(t, f.db, 2, first, 1)
	seedReadStateNotice(t, f.db, 3, third, 2)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("ReadStates returned %d states, want 3", len(got))
	}
	bySession := readStatesBySession(t, got)
	requireReadState(t, bySession[1], 0, 0, 2, &first, &first)
	requireReadState(t, bySession[2], 0, 0, 1, &third, &third)
	requireReadState(t, bySession[3], 0, 0, 0, nil, nil)
	if bySession[1].LastQueriedAt != nil {
		t.Errorf("session 1 LastQueriedAt = %v, want nil without a notify_reads row", *bySession[1].LastQueriedAt)
	}
}

// TestReadStatesStrictBoundaries checks that notifications with number equal
// to acked or offered are excluded and that offered >= acked keeps the
// unoffered boundary at or after the unread boundary.
func TestReadStatesStrictBoundaries(t *testing.T) {
	t.Parallel()
	created := []time.Time{
		time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 17, 9, 10, 0, 0, time.UTC),
		time.Date(2026, 12, 17, 9, 20, 0, 0, time.UTC),
		time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC),
		time.Date(2026, 12, 17, 9, 40, 0, 0, time.UTC),
	}
	for _, tc := range []struct {
		name                string
		acked               int64
		offered             int64
		wantUnread          int
		wantOldestUnread    *time.Time
		wantOldestUnoffered *time.Time
	}{
		{name: "zero positions", acked: 0, offered: 0, wantUnread: 5, wantOldestUnread: &created[0], wantOldestUnoffered: &created[0]},
		{name: "equal one", acked: 1, offered: 1, wantUnread: 4, wantOldestUnread: &created[1], wantOldestUnoffered: &created[1]},
		{name: "equal two", acked: 2, offered: 2, wantUnread: 3, wantOldestUnread: &created[2], wantOldestUnoffered: &created[2]},
		{name: "offered ahead", acked: 2, offered: 4, wantUnread: 3, wantOldestUnread: &created[2], wantOldestUnoffered: &created[4]},
		{name: "equal four", acked: 4, offered: 4, wantUnread: 1, wantOldestUnread: &created[4], wantOldestUnoffered: &created[4]},
		{name: "all acked only", acked: 2, offered: 5, wantUnread: 3, wantOldestUnread: &created[2], wantOldestUnoffered: nil},
		{name: "all read", acked: 5, offered: 5, wantUnread: 0, wantOldestUnread: nil, wantOldestUnoffered: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newReadStateFixture(t)
			f.session.setSessions(session.Session{ID: 1})
			for i, at := range created {
				seedReadStateNotice(t, f.db, int64(i+1), at, 1)
			}
			queried := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
			seedNotifyRead(t, f.db, 1, tc.acked, tc.offered, &queried)

			got, err := f.mod.ReadStates(f.db)
			if err != nil {
				t.Fatalf("ReadStates: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("ReadStates returned %d states, want 1", len(got))
			}
			bySession := readStatesBySession(t, got)
			state := bySession[1]
			requireReadState(t, state, tc.acked, tc.offered, tc.wantUnread, tc.wantOldestUnread, tc.wantOldestUnoffered)
			if state.LastQueriedAt == nil || !state.LastQueriedAt.Equal(queried) {
				t.Errorf("session 1 LastQueriedAt = %v, want %v", state.LastQueriedAt, queried)
			}
			if tc.offered >= tc.acked && state.OldestUnreadAt != nil && state.OldestUnofferedAt != nil &&
				state.OldestUnofferedAt.Before(*state.OldestUnreadAt) {
				t.Errorf("OldestUnofferedAt %v precedes OldestUnreadAt %v with offered >= acked",
					*state.OldestUnofferedAt, *state.OldestUnreadAt)
			}
		})
	}
}

// TestReadStatesMultiRecipientIsolation checks per-session counts and that
// notifications to other sessions do not affect a session.
func TestReadStatesMultiRecipientIsolation(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(
		session.Session{ID: 1, Name: "one"},
		session.Session{ID: 2, Name: "two"},
	)
	first := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	second := first.Add(5 * time.Minute)
	third := first.Add(10 * time.Minute)
	fourth := first.Add(15 * time.Minute)
	seedReadStateNotice(t, f.db, 1, first, 1, 2)
	seedReadStateNotice(t, f.db, 2, second, 1, 2)
	seedReadStateNotice(t, f.db, 3, third, 2)
	seedReadStateNotice(t, f.db, 4, fourth, 3)
	seedNotifyRead(t, f.db, 1, 1, 1, nil)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ReadStates returned %d states, want 2", len(got))
	}
	bySession := readStatesBySession(t, got)
	if _, ok := bySession[3]; ok {
		t.Error("ReadStates returned a state for session 3 outside session.All")
	}
	requireReadState(t, bySession[1], 1, 1, 1, &second, &second)
	requireReadState(t, bySession[2], 0, 0, 3, &first, &first)
}

// TestReadStatesDeletionAndRetention checks retention deletes reduce counts
// and move the oldest times while keeping the notify_reads row.
func TestReadStatesDeletionAndRetention(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	f := newReadStateFixture(t)
	f.mod.clock = clk
	f.mod.retention = time.Hour
	f.session.setSessions(session.Session{ID: 1})
	first := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	second := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	third := time.Date(2026, 12, 17, 11, 30, 0, 0, time.UTC)
	seedReadStateNotice(t, f.db, 1, first, 1)
	seedReadStateNotice(t, f.db, 2, second, 1)
	seedReadStateNotice(t, f.db, 3, third, 1)
	queried := first.Add(-time.Hour)
	seedNotifyRead(t, f.db, 1, 1, 2, &queried)

	if err := f.mod.deleteExpired(t.Context()); err != nil {
		t.Fatalf("deleteExpired: %v", err)
	}
	if recipients := countReadStateTable(t, f.db, "notification_recipients"); recipients != 1 {
		t.Fatalf("notification_recipients after retention = %d, want 1", recipients)
	}
	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after retention: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ReadStates returned %d states, want 1", len(got))
	}
	requireReadState(t, got[0], 1, 2, 1, &third, &third)
	if got[0].LastQueriedAt == nil || !got[0].LastQueriedAt.Equal(queried) {
		t.Errorf("LastQueriedAt after retention = %v, want %v", got[0].LastQueriedAt, queried)
	}

	clk.Advance(2 * time.Hour)
	if deleteErr := f.mod.deleteExpired(t.Context()); deleteErr != nil {
		t.Fatalf("deleteExpired all: %v", deleteErr)
	}
	got, err = f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates after deleting all: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ReadStates returned %d states, want 1", len(got))
	}
	requireReadState(t, got[0], 1, 2, 0, nil, nil)
	if got[0].LastQueriedAt == nil || !got[0].LastQueriedAt.Equal(queried) {
		t.Errorf("LastQueriedAt after deleting all = %v, want %v", got[0].LastQueriedAt, queried)
	}
	rows, err := readNotifyReadRows(f.db)
	if err != nil {
		t.Fatalf("readNotifyReadRows: %v", err)
	}
	if row, ok := rows[1]; !ok || row.Acked != 1 || row.Offered != 2 || row.QueriedAt == nil || !row.QueriedAt.Equal(queried) {
		t.Errorf("notify_reads row for session 1 = %+v (present %t), want retained acked 1 offered 2 queried_at %v", row, ok, queried)
	}
}

// TestReadStatesExcludesMarkerRow checks the session_id=0 marker row never
// appears in ReadStates and is left unchanged.
func TestReadStatesExcludesMarkerRow(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(
		session.Session{ID: 1, Name: "engineer-1"},
		session.Session{ID: 2, Name: "architect"},
	)
	markerAt := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	seedNotifyRead(t, f.db, 0, 1, 99, &markerAt)
	created := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedReadStateNotice(t, f.db, 1, created, 1)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ReadStates returned %d states, want 2", len(got))
	}
	bySession := readStatesBySession(t, got)
	if _, ok := bySession[0]; ok {
		t.Error("ReadStates exposed the session_id=0 marker row")
	}
	requireReadState(t, bySession[1], 0, 0, 1, &created, &created)
	requireReadState(t, bySession[2], 0, 0, 0, nil, nil)
	var markers int64
	if countErr := f.db.Raw(`SELECT COUNT(*) FROM notify_reads WHERE session_id = 0 AND acked = 1 AND offered = 99`).Scan(&markers).Error; countErr != nil {
		t.Fatalf("count marker: %v", countErr)
	}
	if markers != 1 {
		t.Errorf("marker rows after ReadStates = %d, want unchanged 1", markers)
	}
}

// TestReadStatesReadOnlyWithoutChangelog checks ReadStates writes no notify
// tables and does not touch the changelog.
func TestReadStatesReadOnlyWithoutChangelog(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.mod.changelogLog = &unexpectedContinuationLog{t: t}
	f.mod.changelogStarter = &unexpectedContinuationStarter{t: t}
	f.session.setSessions(session.Session{ID: 1}, session.Session{ID: 2})
	created := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedReadStateNotice(t, f.db, 1, created, 1, 2)
	seedReadStateNotice(t, f.db, 2, created.Add(time.Minute), 1)
	seedNotifyRead(t, f.db, 1, 1, 1, &created)

	tables := []string{"notifications", "notification_recipients", "notify_reads", "notify_positions"}
	before := make(map[string]int64, len(tables))
	for _, table := range tables {
		before[table] = countReadStateTable(t, f.db, table)
	}
	readsBefore, err := readNotifyReadRows(f.db)
	if err != nil {
		t.Fatalf("readNotifyReadRows before: %v", err)
	}

	for range 2 {
		if _, readErr := f.mod.ReadStates(f.db); readErr != nil {
			t.Fatalf("ReadStates: %v", readErr)
		}
	}

	for _, table := range tables {
		if got := countReadStateTable(t, f.db, table); got != before[table] {
			t.Errorf("%s rows after ReadStates = %d, want unchanged %d", table, got, before[table])
		}
	}
	readsAfter, err := readNotifyReadRows(f.db)
	if err != nil {
		t.Fatalf("readNotifyReadRows after: %v", err)
	}
	if len(readsAfter) != len(readsBefore) {
		t.Fatalf("notify_reads rows after ReadStates = %d, want %d", len(readsAfter), len(readsBefore))
	}
	for id, beforeRow := range readsBefore {
		afterRow, ok := readsAfter[id]
		if !ok || afterRow.Acked != beforeRow.Acked || afterRow.Offered != beforeRow.Offered ||
			!sameOptionalTime(afterRow.QueriedAt, beforeRow.QueriedAt) {
			t.Errorf("notify_reads row %d changed from %+v to %+v (present %t)", id, beforeRow, afterRow, ok)
		}
	}
}

func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// TestReadStatesNormalizesOldestTimesToUTC checks oldest times are returned in UTC.
func TestReadStatesNormalizesOldestTimesToUTC(t *testing.T) {
	t.Parallel()
	f := newReadStateFixture(t)
	f.session.setSessions(session.Session{ID: 1})
	created := time.Date(2026, 12, 17, 18, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	seedReadStateNotice(t, f.db, 1, created, 1)

	got, err := f.mod.ReadStates(f.db)
	if err != nil {
		t.Fatalf("ReadStates: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ReadStates returned %d states, want 1", len(got))
	}
	for _, tc := range []struct {
		label string
		got   *time.Time
	}{
		{label: "OldestUnreadAt", got: got[0].OldestUnreadAt},
		{label: "OldestUnofferedAt", got: got[0].OldestUnofferedAt},
	} {
		if tc.got == nil {
			t.Fatalf("%s = nil, want %v in UTC", tc.label, created.UTC())
		}
		if tc.got.Location() != time.UTC {
			t.Errorf("%s location = %v, want UTC", tc.label, tc.got.Location())
		}
		if !tc.got.Equal(created) {
			t.Errorf("%s = %v, want %v", tc.label, *tc.got, created)
		}
	}
}

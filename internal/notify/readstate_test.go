package notify

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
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
}

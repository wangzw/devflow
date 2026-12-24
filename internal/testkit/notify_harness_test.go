package testkit

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/session"
)

type harnessSessionRow struct {
	ID   int64  `gorm:"column:id"`
	Name string `gorm:"column:name"`
}

func harnessSessionIDs(t *testing.T, h *Harness) map[string]session.SessionID {
	t.Helper()
	var rows []harnessSessionRow
	if err := h.DB().Raw(`SELECT id, name FROM sessions ORDER BY id`).Scan(&rows).Error; err != nil {
		t.Fatalf("reading sessions: %v", err)
	}
	out := make(map[string]session.SessionID, len(rows))
	for _, row := range rows {
		out[row.Name] = session.SessionID(row.ID)
	}
	return out
}

func notifyStatesBySession(t *testing.T, states []notify.ReadState) map[session.SessionID]notify.ReadState {
	t.Helper()
	out := make(map[session.SessionID]notify.ReadState, len(states))
	for _, state := range states {
		if _, exists := out[state.Session]; exists {
			t.Fatalf("ReadStates returned duplicate state for session %d", state.Session)
		}
		out[state.Session] = state
	}
	return out
}

type notifyReadSnapshotRow struct {
	SessionID int64      `gorm:"column:session_id"`
	QueriedAt *time.Time `gorm:"column:queried_at"`
}

func notifyReadsSnapshot(t *testing.T, h *Harness) []notifyReadSnapshotRow {
	t.Helper()
	var rows []notifyReadSnapshotRow
	if err := h.DB().Raw(`SELECT session_id, queried_at FROM notify_reads ORDER BY session_id`).Scan(&rows).Error; err != nil {
		t.Fatalf("reading notify_reads: %v", err)
	}
	return rows
}

func notifyTableCounts(t *testing.T, h *Harness) map[string]int64 {
	t.Helper()
	tables := []string{
		"notifications", "notification_recipients", "notify_positions",
		"notify_shelved", "notify_issue_marks", "notify_reads",
	}
	counts := make(map[string]int64, len(tables))
	for _, table := range tables {
		var count int64
		if err := h.DB().Raw(`SELECT COUNT(*) FROM ` + table).Scan(&count).Error; err != nil {
			t.Fatalf("counting %s: %v", table, err)
		}
		counts[table] = count
	}
	return counts
}

func TestHarnessReadStates(t *testing.T) {
	t.Run("reads states and stays read-only", func(t *testing.T) {
		h := NewHarness(t)
		h.Start()
		h.Register("acme/widget")
		h.Settle()
		first := h.Session("acme/widget", "architect")
		h.Session("", "solo")
		ids := harnessSessionIDs(t, h)
		if len(ids) != 2 {
			h.Stop()
			t.Fatalf("registered sessions = %d, want 2", len(ids))
		}
		var startupMarkers int64
		if err := h.DB().Raw(`SELECT COUNT(*) FROM notify_reads WHERE session_id = 0`).Scan(&startupMarkers).Error; err != nil {
			h.Stop()
			t.Fatalf("counting startup notify_reads marker: %v", err)
		}
		if startupMarkers != 0 {
			h.Stop()
			t.Fatalf("notify_reads marker rows after startup = %d, want 0", startupMarkers)
		}
		if err := h.DB().Exec(`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, NULL)`, int64(ids["solo"])).Error; err != nil {
			h.Stop()
			t.Fatalf("inserting NULL notify_reads row: %v", err)
		}
		if err := h.DB().Exec(
			`INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (0, 0, 99, ?)`,
			h.Clock().Now().UTC(),
		).Error; err != nil {
			h.Stop()
			t.Fatalf("inserting marker notify_reads row: %v", err)
		}

		states := h.ReadStates()
		if len(states) != 2 {
			h.Stop()
			t.Fatalf("ReadStates returned %d states, want 2", len(states))
		}
		bySession := notifyStatesBySession(t, states)
		if _, ok := bySession[0]; ok {
			h.Stop()
			t.Fatal("ReadStates exposed the session_id=0 marker row")
		}
		for _, id := range ids {
			state, ok := bySession[id]
			if !ok {
				h.Stop()
				t.Fatalf("ReadStates missing session %d", id)
			}
			if state.LastQueriedAt != nil {
				h.Stop()
				t.Fatalf("unqueried session %d LastQueriedAt = %v, want nil", id, state.LastQueriedAt)
			}
			if state.Wake != notify.WakeNone {
				h.Stop()
				t.Fatalf("baseline peers-off session %d Wake = %q, want %q", id, state.Wake, notify.WakeNone)
			}
		}
		if err := h.DB().Exec(`DELETE FROM notify_reads WHERE session_id = 0`).Error; err != nil {
			h.Stop()
			t.Fatalf("deleting marker notify_reads row: %v", err)
		}

		first.Notifications(0)
		states = h.ReadStates()
		bySession = notifyStatesBySession(t, states)
		architect := bySession[ids["architect"]]
		if architect.LastQueriedAt == nil {
			h.Stop()
			t.Fatal("architect LastQueriedAt = nil after Notifications query")
		}
		solo := bySession[ids["solo"]]
		if solo.LastQueriedAt != nil {
			h.Stop()
			t.Fatalf("unqueried solo LastQueriedAt = %v, want nil", solo.LastQueriedAt)
		}
		for id, state := range bySession {
			switch state.Wake {
			case notify.WakePeers, notify.WakeIneffective, notify.WakeNone:
			default:
				h.Stop()
				t.Fatalf("session %d Wake = %q, want a known Wake value", id, state.Wake)
			}
			if state.Wake != notify.WakeNone {
				h.Stop()
				t.Fatalf("baseline peers-off session %d Wake = %q, want none", id, state.Wake)
			}
		}

		beforeReads := notifyReadsSnapshot(t, h)
		foundNullRow := false
		for _, row := range beforeReads {
			if row.SessionID == int64(ids["solo"]) {
				if row.QueriedAt != nil {
					h.Stop()
					t.Fatalf("solo notify_reads queried_at = %v, want NULL", row.QueriedAt)
				}
				foundNullRow = true
			}
		}
		if !foundNullRow {
			h.Stop()
			t.Fatal("notify_reads snapshot has no NULL queried_at row for solo")
		}
		beforeCounts := notifyTableCounts(t, h)
		for range 3 {
			if got := h.ReadStates(); len(got) != 2 {
				h.Stop()
				t.Fatalf("repeated ReadStates returned %d states, want 2", len(got))
			}
		}
		if afterReads := notifyReadsSnapshot(t, h); !reflect.DeepEqual(afterReads, beforeReads) {
			h.Stop()
			t.Fatalf("ReadStates changed notify_reads: before %+v after %+v", beforeReads, afterReads)
		}
		if afterCounts := notifyTableCounts(t, h); !reflect.DeepEqual(afterCounts, beforeCounts) {
			h.Stop()
			t.Fatalf("ReadStates changed notify table counts: before %v after %v", beforeCounts, afterCounts)
		}

		firstQueriedAt := *architect.LastQueriedAt

		h.Restart()
		states = h.ReadStates()
		bySession = notifyStatesBySession(t, states)
		if len(bySession) != 2 {
			h.Stop()
			t.Fatalf("ReadStates after Restart returned %d states, want 2", len(bySession))
		}
		afterRestart := bySession[ids["architect"]].LastQueriedAt
		if afterRestart == nil || !afterRestart.Equal(firstQueriedAt) {
			h.Stop()
			t.Fatalf("architect LastQueriedAt after Restart = %v, want %v", afterRestart, firstQueriedAt)
		}
		if got := bySession[ids["solo"]].LastQueriedAt; got != nil {
			h.Stop()
			t.Fatalf("solo LastQueriedAt after Restart = %v, want nil", got)
		}

		h.Clock().Advance(10 * time.Second)
		h.Settle()
		first.Notifications(0)
		secondQueriedAt := h.Clock().Now()
		if !secondQueriedAt.After(firstQueriedAt) {
			h.Stop()
			t.Fatalf("manual clock after advance = %v, want after %v", secondQueriedAt, firstQueriedAt)
		}
		states = h.ReadStates()
		bySession = notifyStatesBySession(t, states)
		updated := bySession[ids["architect"]].LastQueriedAt
		if updated == nil {
			h.Stop()
			t.Fatal("architect LastQueriedAt = nil after post-Restart query")
		}
		if updated.Before(firstQueriedAt) || !updated.Equal(secondQueriedAt) {
			h.Stop()
			t.Fatalf("architect LastQueriedAt after post-Restart query = %v, want monotonic %v (previous %v)",
				updated, secondQueriedAt, firstQueriedAt)
		}
		h.Stop()
	})

	t.Run("fails before Start", func(t *testing.T) {
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() { h = newHarness(rec) })
		runInHarnessGoroutine(func() { h.ReadStates() })
		if !rec.didFail() {
			t.Fatal("ReadStates before Start did not fail")
		}
		if message := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(message, "ReadStates") && !strings.Contains(message, "Resolve") {
			t.Fatalf("ReadStates before Start failure = %q", message)
		}
		rec.runCleanups()
	})

	t.Run("fails after Stop", func(t *testing.T) {
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() { h = newHarness(rec) })
		runInHarnessGoroutine(func() { h.Start() })
		runInHarnessGoroutine(func() { h.Stop() })
		runInHarnessGoroutine(func() { h.ReadStates() })
		if !rec.didFail() {
			t.Fatal("ReadStates after Stop did not fail")
		}
		if message := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(message, "ReadStates") && !strings.Contains(message, "Resolve") {
			t.Fatalf("ReadStates after Stop failure = %q", message)
		}
		rec.runCleanups()
	})

	t.Run("fails without notify module", func(t *testing.T) {
		rec := newHarnessTB(t)
		var h *Harness
		runInHarnessGoroutine(func() { h = newHarness(rec, UpTo("ledger")) })
		runInHarnessGoroutine(func() { h.Start() })
		runInHarnessGoroutine(func() { h.ReadStates() })
		runInHarnessGoroutine(func() { h.Stop() })
		if !rec.didFail() {
			t.Fatal("ReadStates without notify module did not fail")
		}
		if message := strings.Join(rec.failureMessages(), "\n"); !strings.Contains(message, "notify.Service") && !strings.Contains(message, "notify") {
			t.Fatalf("ReadStates without notify failure = %q", message)
		}
		rec.runCleanups()
	})
}

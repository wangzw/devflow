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

	t.Run("computes unread and oldest times", func(t *testing.T) {
		h := NewHarness(t)
		h.Start()
		h.Register("acme/widget")
		h.Settle()
		h.Session("acme/widget", "architect")
		h.Session("", "solo")
		ids := harnessSessionIDs(t, h)
		if len(ids) != 2 {
			t.Fatalf("registered sessions = %d, want 2", len(ids))
		}
		base := h.Clock().Now().UTC()
		firstAt := base.Add(time.Minute)
		secondAt := base.Add(2 * time.Minute)
		thirdAt := base.Add(3 * time.Minute)
		queriedAt := base.Add(4 * time.Minute)
		notices := []struct {
			number     int64
			createdAt  time.Time
			recipients []session.SessionID
		}{
			{1, firstAt, []session.SessionID{ids["architect"], ids["solo"]}},
			{2, secondAt, []session.SessionID{ids["architect"]}},
			{3, thirdAt, []session.SessionID{ids["architect"]}},
		}
		for _, notice := range notices {
			if err := h.DB().Exec(
				`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at) VALUES (?, 0, 0, 'unit-landed', ?, 'notice', '{}', ?)`,
				notice.number, notice.createdAt, notice.createdAt,
			).Error; err != nil {
				t.Fatalf("inserting notification %d: %v", notice.number, err)
			}
			for _, id := range notice.recipients {
				if err := h.DB().Exec(
					`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
					int64(id), notice.number,
				).Error; err != nil {
					t.Fatalf("inserting recipient %d for notification %d: %v", id, notice.number, err)
				}
			}
		}
		if err := h.DB().Exec(
			`INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, 1, 2, ?)`,
			int64(ids["architect"]), queriedAt,
		).Error; err != nil {
			t.Fatalf("inserting notify_reads for architect: %v", err)
		}

		beforeReads := notifyReadsSnapshot(t, h)
		beforeCounts := notifyTableCounts(t, h)
		states := h.ReadStates()
		if len(states) != 2 {
			t.Fatalf("ReadStates returned %d states, want 2", len(states))
		}
		bySession := notifyStatesBySession(t, states)
		architect := bySession[ids["architect"]]
		if architect.Acked != 1 || architect.Offered != 2 || architect.Unread != 2 {
			t.Fatalf("architect read state = acked %d offered %d unread %d, want 1/2/2",
				architect.Acked, architect.Offered, architect.Unread)
		}
		if architect.OldestUnreadAt == nil || !architect.OldestUnreadAt.Equal(secondAt) {
			t.Fatalf("architect OldestUnreadAt = %v, want %v", architect.OldestUnreadAt, secondAt)
		}
		if architect.OldestUnofferedAt == nil || !architect.OldestUnofferedAt.Equal(thirdAt) {
			t.Fatalf("architect OldestUnofferedAt = %v, want %v", architect.OldestUnofferedAt, thirdAt)
		}
		if architect.LastQueriedAt == nil || !architect.LastQueriedAt.Equal(queriedAt) {
			t.Fatalf("architect LastQueriedAt = %v, want %v", architect.LastQueriedAt, queriedAt)
		}
		solo := bySession[ids["solo"]]
		if solo.Acked != 0 || solo.Offered != 0 || solo.Unread != 1 {
			t.Fatalf("solo read state = acked %d offered %d unread %d, want 0/0/1",
				solo.Acked, solo.Offered, solo.Unread)
		}
		if solo.OldestUnreadAt == nil || !solo.OldestUnreadAt.Equal(firstAt) {
			t.Fatalf("solo OldestUnreadAt = %v, want %v", solo.OldestUnreadAt, firstAt)
		}
		if solo.OldestUnofferedAt == nil || !solo.OldestUnofferedAt.Equal(firstAt) {
			t.Fatalf("solo OldestUnofferedAt = %v, want %v", solo.OldestUnofferedAt, firstAt)
		}
		if solo.LastQueriedAt != nil {
			t.Fatalf("solo LastQueriedAt = %v, want nil", solo.LastQueriedAt)
		}
		if afterReads := notifyReadsSnapshot(t, h); !reflect.DeepEqual(afterReads, beforeReads) {
			t.Fatalf("ReadStates changed notify_reads: before %+v after %+v", beforeReads, afterReads)
		}
		if afterCounts := notifyTableCounts(t, h); !reflect.DeepEqual(afterCounts, beforeCounts) {
			t.Fatalf("ReadStates changed notify table counts: before %v after %v", beforeCounts, afterCounts)
		}

		if err := h.DB().Exec(`DELETE FROM notifications WHERE number = 1`).Error; err != nil {
			t.Fatalf("deleting notification 1: %v", err)
		}
		beforeDeleteReads := notifyReadsSnapshot(t, h)
		beforeDeleteCounts := notifyTableCounts(t, h)
		states = h.ReadStates()
		bySession = notifyStatesBySession(t, states)
		architect = bySession[ids["architect"]]
		if architect.Acked != 1 || architect.Offered != 2 || architect.Unread != 2 {
			t.Fatalf("architect read state after delete = acked %d offered %d unread %d, want 1/2/2",
				architect.Acked, architect.Offered, architect.Unread)
		}
		if architect.OldestUnreadAt == nil || !architect.OldestUnreadAt.Equal(secondAt) {
			t.Fatalf("architect OldestUnreadAt after delete = %v, want %v", architect.OldestUnreadAt, secondAt)
		}
		if architect.OldestUnofferedAt == nil || !architect.OldestUnofferedAt.Equal(thirdAt) {
			t.Fatalf("architect OldestUnofferedAt after delete = %v, want %v", architect.OldestUnofferedAt, thirdAt)
		}
		solo = bySession[ids["solo"]]
		if solo.Acked != 0 || solo.Offered != 0 || solo.Unread != 0 {
			t.Fatalf("solo read state after delete = acked %d offered %d unread %d, want 0/0/0",
				solo.Acked, solo.Offered, solo.Unread)
		}
		if solo.OldestUnreadAt != nil || solo.OldestUnofferedAt != nil {
			t.Fatalf("solo oldest times after delete = %v/%v, want nil/nil", solo.OldestUnreadAt, solo.OldestUnofferedAt)
		}
		if solo.LastQueriedAt != nil {
			t.Fatalf("solo LastQueriedAt after delete = %v, want nil", solo.LastQueriedAt)
		}
		if beforeDeleteCounts["notifications"] != beforeCounts["notifications"]-1 {
			t.Fatalf("notifications count after delete = %d, want %d",
				beforeDeleteCounts["notifications"], beforeCounts["notifications"]-1)
		}
		if beforeDeleteCounts["notification_recipients"] != beforeCounts["notification_recipients"]-2 {
			t.Fatalf("notification_recipients count after delete = %d, want %d",
				beforeDeleteCounts["notification_recipients"], beforeCounts["notification_recipients"]-2)
		}
		if beforeDeleteCounts["notify_reads"] != beforeCounts["notify_reads"] {
			t.Fatalf("notify_reads count after delete = %d, want %d",
				beforeDeleteCounts["notify_reads"], beforeCounts["notify_reads"])
		}
		if afterDeleteReads := notifyReadsSnapshot(t, h); !reflect.DeepEqual(afterDeleteReads, beforeDeleteReads) {
			t.Fatalf("ReadStates after delete changed notify_reads: before %+v after %+v", beforeDeleteReads, afterDeleteReads)
		}
		if afterDeleteCounts := notifyTableCounts(t, h); !reflect.DeepEqual(afterDeleteCounts, beforeDeleteCounts) {
			t.Fatalf("ReadStates after delete changed notify table counts: before %v after %v",
				beforeDeleteCounts, afterDeleteCounts)
		}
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

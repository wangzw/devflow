package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/session"
)

func insertCleanupEvent(t testing.TB, handle *gorm.DB, runID RunID, sid session.SessionID, seq int64, at time.Time) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		int64(runID), int64(sid), "user_prompt", seq, normalizeTime(at), normalizeTime(at), `{"prompt_length":1}`,
	).Error; err != nil {
		t.Fatalf("insert cleanup event: %v", err)
	}
}

func insertCleanupPoint(t testing.TB, handle *gorm.DB, runID RunID, sid session.SessionID, metric, hash string, at time.Time) {
	t.Helper()
	if err := handle.Exec(
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(runID), int64(sid), metric, normalizeTime(at), normalizeTime(at), 1.0, `{}`, hash,
	).Error; err != nil {
		t.Fatalf("insert cleanup point: %v", err)
	}
}

func seedCleanupState(t testing.TB, handle *gorm.DB, last time.Time, retention time.Duration) {
	t.Helper()
	if err := writeCleanupState(handle, stateRow{
		LastCleanupAt: normalizeTime(last),
		LastRetention: int64(retention / time.Second),
	}); err != nil {
		t.Fatalf("seed cleanup state: %v", err)
	}
}

func readCleanupState(t testing.TB, handle *gorm.DB) CleanupState {
	t.Helper()
	var state CleanupState
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var loadErr error
		state, loadErr = LoadCleanupState(tx)
		return loadErr
	})
	if err != nil {
		t.Fatalf("load cleanup state: %v", err)
	}
	return state
}

func lastReceivedOf(t testing.TB, handle *gorm.DB, sessions []session.SessionID) map[session.SessionID]time.Time {
	t.Helper()
	var got map[session.SessionID]time.Time
	err := dbtx.Read(context.Background(), handle, func(tx *gorm.DB) error {
		var queryErr error
		got, queryErr = newService().LastReceived(tx, sessions)
		return queryErr
	})
	if err != nil {
		t.Fatalf("LastReceived: %v", err)
	}
	return got
}

func driveCleanup(t testing.TB, handle *gorm.DB, round *CleanupRound, start time.Time) ([]CleanupStepResult, time.Time) {
	t.Helper()
	start = normalizeTime(start)
	results := make([]CleanupStepResult, 0, 8)
	for step := 0; step < 1000; step++ {
		now := normalizeTime(start.Add(time.Duration(step) * time.Second))
		res, err := round.Step(context.Background(), handle, now)
		if err != nil {
			t.Fatalf("cleanup step %d: %v", step, err)
		}
		results = append(results, res)
		if res.Done {
			return results, now
		}
		if !res.NextRoundAt.IsZero() {
			t.Fatalf("cleanup stopped unfinished at step %d: %+v", step, res)
		}
		if res.DeletedEvents+res.DeletedPoints+res.DeletedMinutes+res.DeletedAgents+res.DeletedRuns == 0 {
			t.Fatalf("cleanup step %d deleted nothing: %+v", step, res)
		}
	}
	t.Fatal("cleanup did not finish in 1000 steps")
	return nil, time.Time{}
}

func requireRunIDs(t testing.TB, handle *gorm.DB, want ...RunID) {
	t.Helper()
	runs := readRuns(t, handle)
	got := make(map[RunID]struct{}, len(runs))
	for _, row := range runs {
		got[row.ID] = struct{}{}
	}
	if len(got) != len(want) {
		t.Fatalf("remaining runs = %v, want %v", got, want)
	}
	for _, id := range want {
		if _, ok := got[id]; !ok {
			t.Fatalf("remaining runs = %v, want %v", got, want)
		}
	}
}

// TestCleanupDefaultRetentionBoundary checks that default 90-day retention deletes raw rows strictly before the cutoff, keeps newer and boundary rows, deletes drained runs and saves state.
func TestCleanupDefaultRetentionBoundary(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if DefaultRetention != 90*24*time.Hour {
		t.Fatalf("DefaultRetention = %s, want 90 days", DefaultRetention)
	}
	cutoff := normalizeTime(now.Add(-DefaultRetention))

	state := readCleanupState(t, handle)
	if state.Found {
		t.Fatalf("initial cleanup state = %+v, want absent", state)
	}
	if !CleanupNeededAtStartup(state, DefaultRetention, now) {
		t.Fatal("CleanupNeededAtStartup without state = false, want true")
	}
	if next := NextCleanupAt(state, DefaultRetention, now); !next.Equal(normalizeTime(now)) {
		t.Fatalf("NextCleanupAt without state = %v, want %v", next, now)
	}

	oldRun := insertRunRow(t, handle, 1, now.AddDate(0, 0, -91))
	oldAt := normalizeTime(now.AddDate(0, 0, -91))
	insertCleanupEvent(t, handle, oldRun, 1, 1, oldAt)
	insertCleanupPoint(t, handle, oldRun, 1, "claude_code.commit.count", "h-old", oldAt)

	newRun := insertRunRow(t, handle, 2, now.AddDate(0, 0, -89))
	newAt := normalizeTime(now.AddDate(0, 0, -89))
	insertCleanupEvent(t, handle, newRun, 2, 1, newAt)
	insertCleanupPoint(t, handle, newRun, 2, "claude_code.commit.count", "h-new", newAt)

	boundaryRun := insertRunRow(t, handle, 3, now.AddDate(0, 0, -89))
	insertCleanupEvent(t, handle, boundaryRun, 3, 1, cutoff)
	insertCleanupPoint(t, handle, boundaryRun, 3, "claude_code.commit.count", "h-boundary", cutoff)

	round, err := StartCleanupRound(now, DefaultRetention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	if !round.Cutoff().Equal(cutoff) {
		t.Fatalf("round cutoff = %v, want %v", round.Cutoff(), cutoff)
	}
	if !round.Deadline().Equal(normalizeTime(now.Add(CleanupRoundLimit))) {
		t.Fatalf("round deadline = %v, want %v", round.Deadline(), now.Add(CleanupRoundLimit))
	}

	results, completedAt := driveCleanup(t, handle, round, now)
	if !round.Done() {
		t.Fatal("round Done = false after driveCleanup")
	}
	requireRunIDs(t, handle, newRun, boundaryRun)
	events := readEvents(t, handle)
	if len(events) != 2 {
		t.Fatalf("remaining events = %+v, want 2", events)
	}
	for _, row := range events {
		if row.RunID != newRun && row.RunID != boundaryRun {
			t.Fatalf("expired event survived: %+v", row)
		}
	}
	points := readPoints(t, handle)
	if len(points) != 2 {
		t.Fatalf("remaining points = %+v, want 2", points)
	}
	for _, row := range points {
		if row.RunID != newRun && row.RunID != boundaryRun {
			t.Fatalf("expired point survived: %+v", row)
		}
	}

	var deletedEvents, deletedPoints, deletedRuns int64
	for _, res := range results {
		deletedEvents += res.DeletedEvents
		deletedPoints += res.DeletedPoints
		deletedRuns += res.DeletedRuns
	}
	if deletedEvents != 1 || deletedPoints != 1 || deletedRuns != 1 {
		t.Fatalf("deleted events/points/runs = %d/%d/%d, want 1/1/1", deletedEvents, deletedPoints, deletedRuns)
	}

	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(completedAt) || state.Retention != DefaultRetention {
		t.Fatalf("cleanup state = %+v, want last %v and retention %s", state, completedAt, DefaultRetention)
	}

	res, err := round.Step(context.Background(), handle, completedAt.Add(time.Minute))
	if err != nil {
		t.Fatalf("Step after done: %v", err)
	}
	if !res.Done || res.DeletedEvents != 0 || res.DeletedPoints != 0 || res.DeletedRuns != 0 || !res.NextRoundAt.IsZero() {
		t.Fatalf("Step after done = %+v, want Done only", res)
	}
}

// TestCleanupCustomRetentionShorterTriggersStartup checks that a shorter configured retention triggers immediate cleanup and deletes rows by the custom cutoff.
func TestCleanupCustomRetentionShorterTriggersStartup(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	retention := 30 * 24 * time.Hour
	seedCleanupState(t, handle, now.Add(-time.Hour), DefaultRetention)

	state := readCleanupState(t, handle)
	if !state.Found || state.Retention != DefaultRetention {
		t.Fatalf("seeded state = %+v, want retention %s", state, DefaultRetention)
	}
	if !CleanupNeededAtStartup(state, retention, now) {
		t.Fatal("CleanupNeededAtStartup with shorter retention = false, want true")
	}
	if next := NextCleanupAt(state, retention, now); !next.Equal(normalizeTime(now)) {
		t.Fatalf("NextCleanupAt with shorter retention = %v, want %v", next, now)
	}

	oldRun := insertRunRow(t, handle, 1, now.AddDate(0, 0, -31))
	oldAt := normalizeTime(now.AddDate(0, 0, -31))
	insertCleanupEvent(t, handle, oldRun, 1, 1, oldAt)
	insertCleanupPoint(t, handle, oldRun, 1, "claude_code.commit.count", "h-old", oldAt)

	newRun := insertRunRow(t, handle, 2, now.AddDate(0, 0, -29))
	newAt := normalizeTime(now.AddDate(0, 0, -29))
	insertCleanupEvent(t, handle, newRun, 2, 1, newAt)
	insertCleanupPoint(t, handle, newRun, 2, "claude_code.commit.count", "h-new", newAt)

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	if want := normalizeTime(now.Add(-retention)); !round.Cutoff().Equal(want) {
		t.Fatalf("round cutoff = %v, want %v", round.Cutoff(), want)
	}
	_, completedAt := driveCleanup(t, handle, round, now)
	requireRunIDs(t, handle, newRun)
	if events := readEvents(t, handle); len(events) != 1 || events[0].RunID != newRun {
		t.Fatalf("remaining events = %+v, want only new run", events)
	}
	if points := readPoints(t, handle); len(points) != 1 || points[0].RunID != newRun {
		t.Fatalf("remaining points = %+v, want only new run", points)
	}

	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(completedAt) || state.Retention != retention {
		t.Fatalf("cleanup state = %+v, want last %v and retention %s", state, completedAt, retention)
	}
	if CleanupNeededAtStartup(state, retention, completedAt) {
		t.Fatal("CleanupNeededAtStartup after completed cleanup = true, want false")
	}
	if next := NextCleanupAt(state, retention, completedAt); !next.After(completedAt) {
		t.Fatalf("NextCleanupAt after completed cleanup = %v, want after %v", next, completedAt)
	}
}

// TestCleanupPreservesSummariesAndLastReceived checks that deleting raw telemetry leaves daily, token, tool, session and drop summaries and LastReceived unchanged.
func TestCleanupPreservesSummariesAndLastReceived(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	oldAt := time.Date(2026, 9, 9, 9, 0, 0, 0, time.Local)
	oldReceived := oldAt.Add(5 * time.Second)
	newAt := time.Date(2026, 12, 8, 9, 0, 0, 0, time.Local)
	newReceived := newAt.Add(5 * time.Second)

	batch := Batch{
		Events: []BatchEvent{
			makeBatchEvent(t, "old-key", 7, oldReceived, "user_prompt", 1, oldAt, map[string]AttributeValue{
				"prompt_length": IntValue(12),
				"delivery.mode": StringValue("typed"),
			}),
			makeBatchEvent(t, "old-key", 7, oldReceived, "tool_result", 2, oldAt.Add(time.Minute), map[string]AttributeValue{
				"tool_name":   StringValue("Read"),
				"success":     BoolValue(true),
				"duration_ms": DoubleValue(10.5),
			}),
			makeBatchEvent(t, "old-key", 7, oldReceived, "api_request", 3, oldAt.Add(2*time.Minute), map[string]AttributeValue{
				"model":         StringValue("claude-x"),
				"duration_ms":   DoubleValue(1000),
				"input_tokens":  IntValue(100),
				"output_tokens": IntValue(20),
			}),
			makeBatchEvent(t, "old-key", 7, oldReceived, "compaction", 4, oldAt.Add(3*time.Minute), map[string]AttributeValue{
				"trigger":     StringValue("auto"),
				"success":     BoolValue(true),
				"pre_tokens":  IntValue(1000),
				"post_tokens": IntValue(200),
			}),
			makeBatchEvent(t, "new-key", 8, newReceived, "user_prompt", 1, newAt, map[string]AttributeValue{
				"prompt_length": IntValue(4),
			}),
		},
		Points: []BatchPoint{
			makeBatchPoint(t, "old-key", 7, oldReceived, "claude_code.token.usage", oldAt, oldAt.Add(4*time.Minute), 100, map[string]AttributeValue{
				"model": StringValue("claude-x"),
				"type":  StringValue("input"),
			}),
			makeBatchPoint(t, "old-key", 7, oldReceived, "claude_code.commit.count", oldAt, oldAt.Add(5*time.Minute), 2, nil),
			makeBatchPoint(t, "old-key", 7, oldReceived, "claude_code.active_time.total", oldAt, oldAt.Add(6*time.Minute), 30, map[string]AttributeValue{
				"type": StringValue("user"),
			}),
			makeBatchPoint(t, "new-key", 8, newReceived, "claude_code.token.usage", newAt, newAt.Add(time.Minute), 50, map[string]AttributeValue{
				"model": StringValue("claude-x"),
				"type":  StringValue("output"),
			}),
		},
		Drops: []DropCount{
			{At: oldAt, Reason: "queue-full", Records: 3},
			{At: newAt, Reason: "not-kept", Records: 2},
		},
	}
	mustStoreBatch(t, handle, batch, nil)

	dailyBefore := readDaily(t, handle)
	tokensBefore := readTokens(t, handle)
	toolsBefore := readTools(t, handle)
	sessionsBefore := readSessions(t, handle)
	dropsBefore := readDrops(t, handle)
	if len(dailyBefore) != 2 || len(tokensBefore) != 2 || len(toolsBefore) != 1 || len(sessionsBefore) != 2 || len(dropsBefore) != 2 {
		t.Fatalf("seeded summaries = daily %d tokens %d tools %d sessions %d drops %d, want 2/2/1/2/2",
			len(dailyBefore), len(tokensBefore), len(toolsBefore), len(sessionsBefore), len(dropsBefore))
	}
	receivedBefore := lastReceivedOf(t, handle, []session.SessionID{7, 8, 99})
	if len(receivedBefore) != 2 || !receivedBefore[7].Equal(oldReceived) || !receivedBefore[8].Equal(newReceived) {
		t.Fatalf("LastReceived before cleanup = %v, want 7=%v and 8=%v", receivedBefore, oldReceived, newReceived)
	}

	round, err := StartCleanupRound(now, DefaultRetention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	_, _ = driveCleanup(t, handle, round, now)

	if events := readEvents(t, handle); len(events) != 1 || events[0].Name != "user_prompt" || events[0].SessionID != 8 {
		t.Fatalf("remaining events = %+v, want only new user_prompt", events)
	}
	if points := readPoints(t, handle); len(points) != 1 || points[0].SessionID != 8 {
		t.Fatalf("remaining points = %+v, want only new session 8 point", points)
	}
	if runs := readRuns(t, handle); len(runs) != 1 || runs[0].SessionID != 8 {
		t.Fatalf("remaining runs = %+v, want only session 8", runs)
	}
	if dailyAfter := readDaily(t, handle); !reflect.DeepEqual(dailyAfter, dailyBefore) {
		t.Fatalf("daily summaries changed by cleanup:\nbefore %+v\nafter  %+v", dailyBefore, dailyAfter)
	}
	if tokensAfter := readTokens(t, handle); !reflect.DeepEqual(tokensAfter, tokensBefore) {
		t.Fatalf("token summaries changed by cleanup:\nbefore %+v\nafter  %+v", tokensBefore, tokensAfter)
	}
	if toolsAfter := readTools(t, handle); !reflect.DeepEqual(toolsAfter, toolsBefore) {
		t.Fatalf("tool summaries changed by cleanup:\nbefore %+v\nafter  %+v", toolsBefore, toolsAfter)
	}
	if sessionsAfter := readSessions(t, handle); !reflect.DeepEqual(sessionsAfter, sessionsBefore) {
		t.Fatalf("telemetry sessions changed by cleanup:\nbefore %+v\nafter  %+v", sessionsBefore, sessionsAfter)
	}
	if dropsAfter := readDrops(t, handle); !reflect.DeepEqual(dropsAfter, dropsBefore) {
		t.Fatalf("drops changed by cleanup:\nbefore %+v\nafter  %+v", dropsBefore, dropsAfter)
	}
	receivedAfter := lastReceivedOf(t, handle, []session.SessionID{7, 8, 99})
	if !reflect.DeepEqual(receivedAfter, receivedBefore) {
		t.Fatalf("LastReceived after cleanup = %v, want %v", receivedAfter, receivedBefore)
	}
}

// TestCleanupBatchesAtMost1000 checks that every cleanup step deletes at most 1000 rows and state is saved only after the round finishes.
func TestCleanupBatchesAtMost1000(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	retention := 30 * 24 * time.Hour
	cutoff := normalizeTime(now.Add(-retention))
	oldBase := cutoff.Add(-2 * time.Hour)
	oldReceived := cutoff.Add(-time.Hour)

	const totalEvents = 1205
	const totalPoints = 1105
	events := make([]BatchEvent, totalEvents)
	for i := range events {
		events[i] = makeBatchEvent(t, "bulk", 3, oldReceived, "user_prompt", int64(i+1), oldBase.Add(time.Duration(i)*time.Second), map[string]AttributeValue{
			"prompt_length": IntValue(1),
		})
	}
	points := make([]BatchPoint, totalPoints)
	for i := range points {
		points[i] = makeBatchPoint(t, "bulk", 3, oldReceived, "claude_code.commit.count", oldBase, oldBase.Add(time.Duration(i)*time.Second), 1, nil)
	}
	mustStoreBatch(t, handle, Batch{Events: events, Points: points}, nil)

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	remainingEvents := int64(totalEvents)
	remainingPoints := int64(totalPoints)
	remainingRuns := rowCount(t, handle, "telemetry_runs")
	if remainingRuns != 1 {
		t.Fatalf("seeded runs = %d, want 1", remainingRuns)
	}
	var deletedEvents, deletedPoints, deletedRuns int64
	sawFullBatch := false
	stepNow := normalizeTime(now)
	for step := 0; ; step++ {
		if step > 20 {
			t.Fatal("cleanup did not finish in 20 steps")
		}
		res, err := round.Step(context.Background(), handle, stepNow)
		if err != nil {
			t.Fatalf("cleanup step %d: %v", step, err)
		}
		batchTotal := res.DeletedEvents + res.DeletedPoints + res.DeletedMinutes + res.DeletedAgents + res.DeletedRuns
		if batchTotal > CleanupBatchSize {
			t.Fatalf("step %d deleted %d rows, want at most %d", step, batchTotal, CleanupBatchSize)
		}
		if batchTotal == CleanupBatchSize {
			sawFullBatch = true
		}
		deletedEvents += res.DeletedEvents
		deletedPoints += res.DeletedPoints
		deletedRuns += res.DeletedRuns
		remainingEvents -= res.DeletedEvents
		remainingPoints -= res.DeletedPoints
		remainingRuns -= res.DeletedRuns
		if res.Done {
			break
		}
		if !res.NextRoundAt.IsZero() {
			t.Fatalf("step %d stopped the round unfinished: %+v", step, res)
		}
		if batchTotal == 0 {
			t.Fatalf("step %d deleted nothing and was not done", step)
		}
		if got := rowCount(t, handle, "telemetry_events"); got != remainingEvents {
			t.Fatalf("step %d events remaining = %d, want %d", step, got, remainingEvents)
		}
		if got := rowCount(t, handle, "telemetry_points"); got != remainingPoints {
			t.Fatalf("step %d points remaining = %d, want %d", step, got, remainingPoints)
		}
		if got := rowCount(t, handle, "telemetry_runs"); got != remainingRuns {
			t.Fatalf("step %d runs remaining = %d, want %d", step, got, remainingRuns)
		}
		if state := readCleanupState(t, handle); state.Found {
			t.Fatalf("step %d saved cleanup state before the round finished: %+v", step, state)
		}
		stepNow = normalizeTime(stepNow.Add(time.Second))
	}
	if !sawFullBatch {
		t.Fatal("cleanup never deleted a full batch of 1000 rows")
	}
	if deletedEvents != totalEvents || deletedPoints != totalPoints || deletedRuns != 1 {
		t.Fatalf("deleted events/points/runs = %d/%d/%d, want %d/%d/1", deletedEvents, deletedPoints, deletedRuns, totalEvents, totalPoints)
	}
	if remainingEvents != 0 || remainingPoints != 0 || remainingRuns != 0 {
		t.Fatalf("remaining events/points/runs = %d/%d/%d, want 0/0/0", remainingEvents, remainingPoints, remainingRuns)
	}
	if state := readCleanupState(t, handle); !state.Found {
		t.Fatal("cleanup state absent after the round finished")
	}
}

// TestCleanupDeletesExpiredReplayMinutes checks that cleanup deletes
// telemetry_minutes rows whose whole minute ends by the cutoff, at most 1000 per
// step, and keeps the minute that holds the cutoff and later minutes.
func TestCleanupDeletesExpiredReplayMinutes(t *testing.T) {
	t.Parallel()
	retention := 30 * 24 * time.Hour
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{
		{name: "cutoff inside a minute", offset: 30 * time.Second},
		{name: "cutoff on a minute boundary", offset: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handle := openTelemetryTestDB(t)
			cutoffMinuteStart := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
			cutoffMinute := cutoffMinuteStart.Unix() / 60
			now := cutoffMinuteStart.Add(tc.offset).Add(retention)

			const expired = 1205
			kept := []minuteRow{
				{SessionID: 1, Minute: cutoffMinute, Records: 1},
				{SessionID: 1, Minute: cutoffMinute + 1, Records: 1},
				{SessionID: 2, Minute: cutoffMinute, Records: 1},
			}
			if err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
				for i := int64(1); i <= expired; i++ {
					if err := tx.Exec(
						`INSERT INTO telemetry_minutes (session_id, minute, records) VALUES (?, ?, 1)`, 1+i%2, cutoffMinute-i,
					).Error; err != nil {
						return err
					}
				}
				for _, row := range kept {
					if err := tx.Exec(
						`INSERT INTO telemetry_minutes (session_id, minute, records) VALUES (?, ?, 1)`, int64(row.SessionID), row.Minute,
					).Error; err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed minutes: %v", err)
			}

			round, err := StartCleanupRound(now, retention)
			if err != nil {
				t.Fatalf("StartCleanupRound: %v", err)
			}
			var deleted int64
			sawFullBatch := false
			for step := 0; ; step++ {
				if step > 10 {
					t.Fatal("cleanup did not finish in 10 steps")
				}
				res, err := round.Step(context.Background(), handle, now.Add(time.Duration(step)*time.Second))
				if err != nil {
					t.Fatalf("cleanup step %d: %v", step, err)
				}
				if res.DeletedMinutes > CleanupBatchSize {
					t.Fatalf("step %d deleted %d minutes, want at most %d", step, res.DeletedMinutes, CleanupBatchSize)
				}
				if res.DeletedMinutes == CleanupBatchSize {
					sawFullBatch = true
				}
				deleted += res.DeletedMinutes
				if res.Done {
					break
				}
			}
			if !sawFullBatch || deleted != expired {
				t.Fatalf("deleted minutes = %d (full batch seen %v), want %d with a full batch", deleted, sawFullBatch, expired)
			}
			requireMinuteRows(t, "remaining", readMinutes(t, handle), kept)
		})
	}
}

// TestCleanupRunDeletionConditions checks that runs are deleted only when last_received is expired and no raw telemetry remains.
func TestCleanupRunDeletionConditions(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	retention := 30 * 24 * time.Hour
	cutoff := normalizeTime(now.Add(-retention))
	old := cutoff.Add(-time.Hour)
	recent := cutoff.Add(time.Hour)

	insertRunRow(t, handle, 1, old)
	oldExpiredRaw := insertRunRow(t, handle, 2, old)
	insertCleanupEvent(t, handle, oldExpiredRaw, 2, 1, old)
	insertCleanupPoint(t, handle, oldExpiredRaw, 2, "claude_code.commit.count", "h2", old)
	oldFreshEvent := insertRunRow(t, handle, 3, old)
	insertCleanupEvent(t, handle, oldFreshEvent, 3, 1, recent)
	oldFreshPoint := insertRunRow(t, handle, 4, old)
	insertCleanupPoint(t, handle, oldFreshPoint, 4, "claude_code.commit.count", "h4", recent)
	recentEmpty := insertRunRow(t, handle, 5, recent)
	recentExpiredRaw := insertRunRow(t, handle, 6, recent)
	insertCleanupEvent(t, handle, recentExpiredRaw, 6, 1, old)
	boundaryRun := insertRunRow(t, handle, 7, cutoff)
	oldBoundaryEvent := insertRunRow(t, handle, 8, old)
	insertCleanupEvent(t, handle, oldBoundaryEvent, 8, 1, cutoff)

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	_, _ = driveCleanup(t, handle, round, now)

	requireRunIDs(t, handle, oldFreshEvent, oldFreshPoint, recentEmpty, recentExpiredRaw, boundaryRun, oldBoundaryEvent)
	events := readEvents(t, handle)
	if len(events) != 2 {
		t.Fatalf("remaining events = %+v, want 2", events)
	}
	for _, row := range events {
		if row.RunID != oldFreshEvent && row.RunID != oldBoundaryEvent {
			t.Fatalf("unexpected remaining event: %+v", row)
		}
	}
	points := readPoints(t, handle)
	if len(points) != 1 || points[0].RunID != oldFreshPoint {
		t.Fatalf("remaining points = %+v, want only run %d", points, oldFreshPoint)
	}
}

// TestCleanupSchedule checks startup cleanup criteria, the daily 04:00 schedule and cleanup constants.
func TestCleanupSchedule(t *testing.T) {
	t.Parallel()
	local := func(month time.Month, day, hour, min int) time.Time {
		return time.Date(2026, month, day, hour, min, 0, 0, time.Local)
	}
	if MinRetention != 24*time.Hour || CleanupBatchSize != 1000 || CleanupBatchInterval != 100*time.Millisecond ||
		CleanupRoundLimit != 10*time.Minute || CleanupRetryDelay != 10*time.Minute {
		t.Fatal("cleanup constants differ from expected values")
	}
	now := local(12, 18, 10, 0)

	neededCases := []struct {
		name      string
		state     CleanupState
		retention time.Duration
		now       time.Time
		want      bool
	}{
		{name: "no state", state: CleanupState{}, retention: DefaultRetention, now: now, want: true},
		{name: "older than 24h", state: CleanupState{Found: true, LastCleanupAt: now.Add(-25 * time.Hour), Retention: DefaultRetention}, retention: DefaultRetention, now: now, want: true},
		{name: "exactly 24h", state: CleanupState{Found: true, LastCleanupAt: now.Add(-24 * time.Hour), Retention: DefaultRetention}, retention: DefaultRetention, now: now, want: false},
		{name: "23h", state: CleanupState{Found: true, LastCleanupAt: now.Add(-23 * time.Hour), Retention: DefaultRetention}, retention: DefaultRetention, now: now, want: false},
		{name: "shorter retention", state: CleanupState{Found: true, LastCleanupAt: now.Add(-time.Hour), Retention: DefaultRetention}, retention: 30 * 24 * time.Hour, now: now, want: true},
		{name: "equal retention", state: CleanupState{Found: true, LastCleanupAt: now.Add(-time.Hour), Retention: 30 * 24 * time.Hour}, retention: 30 * 24 * time.Hour, now: now, want: false},
		{name: "longer retention", state: CleanupState{Found: true, LastCleanupAt: now.Add(-time.Hour), Retention: 30 * 24 * time.Hour}, retention: DefaultRetention, now: now, want: false},
	}
	for _, tc := range neededCases {
		if got := CleanupNeededAtStartup(tc.state, tc.retention, tc.now); got != tc.want {
			t.Fatalf("%s: CleanupNeededAtStartup = %v, want %v", tc.name, got, tc.want)
		}
	}

	nextCases := []struct {
		name      string
		state     CleanupState
		retention time.Duration
		now       time.Time
		want      time.Time
	}{
		{name: "no state", state: CleanupState{}, retention: DefaultRetention, now: now, want: now},
		{name: "older than 24h", state: CleanupState{Found: true, LastCleanupAt: local(12, 17, 9, 0), Retention: DefaultRetention}, retention: DefaultRetention, now: now, want: now},
		{name: "shorter retention", state: CleanupState{Found: true, LastCleanupAt: now.Add(-time.Hour), Retention: DefaultRetention}, retention: 30 * 24 * time.Hour, now: now, want: now},
		{name: "next local 4am", state: CleanupState{Found: true, LastCleanupAt: local(12, 17, 4, 0), Retention: DefaultRetention}, retention: DefaultRetention, now: local(12, 18, 3, 0), want: local(12, 18, 4, 0)},
		{name: "tomorrow after morning cleanup", state: CleanupState{Found: true, LastCleanupAt: local(12, 18, 4, 5), Retention: DefaultRetention}, retention: DefaultRetention, now: now, want: local(12, 19, 4, 0)},
		{name: "daily 4am passed", state: CleanupState{Found: true, LastCleanupAt: local(12, 18, 0, 0), Retention: DefaultRetention}, retention: DefaultRetention, now: local(12, 18, 5, 0), want: local(12, 18, 5, 0)},
		{name: "longer retention waits", state: CleanupState{Found: true, LastCleanupAt: local(12, 18, 9, 0), Retention: 30 * 24 * time.Hour}, retention: DefaultRetention, now: now, want: local(12, 19, 4, 0)},
	}
	for _, tc := range nextCases {
		if got := NextCleanupAt(tc.state, tc.retention, tc.now); !got.Equal(tc.want) {
			t.Fatalf("%s: NextCleanupAt = %v, want %v", tc.name, got, tc.want)
		}
	}
}

const (
	cleanupNextLocalTimeChildEnv    = "TELEMETRY_CLEANUP_NEXT_LOCAL_TIME_CHILD"
	cleanupNextLocalTimeChildPlus8  = "utc+8"
	cleanupNextLocalTimeChildMinus5 = "utc-5"
)

// TestCleanupNextLocalTimeAcrossTimezones checks that the next daily cleanup uses the machine timezone's 04:00 instead of UTC 04:00.
func TestCleanupNextLocalTimeAcrossTimezones(t *testing.T) {
	if child := os.Getenv(cleanupNextLocalTimeChildEnv); child != "" {
		switch child {
		case cleanupNextLocalTimeChildPlus8:
			assertCleanupNextLocalTimeUTCPlus8(t)
		case cleanupNextLocalTimeChildMinus5:
			assertCleanupNextLocalTimeUTCMinus5(t)
		default:
			t.Fatalf("unknown %s value %q", cleanupNextLocalTimeChildEnv, child)
		}
		return
	}
	runTimezoneChild(t, cleanupNextLocalTimeChildEnv, cleanupNextLocalTimeChildPlus8, testTimezoneUTCPlus8)
	runTimezoneChild(t, cleanupNextLocalTimeChildEnv, cleanupNextLocalTimeChildMinus5, testTimezoneUTCMinus5)
}

func assertCleanupNextLocalTimeUTCPlus8(t *testing.T) {
	t.Helper()
	plus8 := time.FixedZone("UTC+8", 8*60*60)
	retention := DefaultRetention

	lastPlus8 := time.Date(2026, 12, 18, 4, 5, 0, 0, plus8)
	statePlus8 := CleanupState{Found: true, LastCleanupAt: normalizeTime(lastPlus8), Retention: retention}
	nowPlus8 := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	wantPlus8 := time.Date(2026, 12, 19, 4, 0, 0, 0, plus8)
	if got := NextCleanupAt(statePlus8, retention, nowPlus8); !got.Equal(wantPlus8) || got.Location() != time.UTC {
		t.Fatalf("NextCleanupAt in UTC+8 = %v, want %v", got, wantPlus8)
	}

	lastPrevDay := time.Date(2026, 12, 17, 4, 5, 0, 0, plus8)
	statePrevDay := CleanupState{Found: true, LastCleanupAt: normalizeTime(lastPrevDay), Retention: retention}
	duePlus8 := time.Date(2026, 12, 18, 4, 0, 0, 0, plus8)
	if got := NextCleanupAt(statePrevDay, retention, duePlus8); !got.Equal(duePlus8) {
		t.Fatalf("NextCleanupAt at local 04:00 in UTC+8 = %v, want now %v", got, duePlus8)
	}
}

func assertCleanupNextLocalTimeUTCMinus5(t *testing.T) {
	t.Helper()
	minus5 := time.FixedZone("UTC-5", -5*60*60)
	retention := DefaultRetention

	lastMinus5 := time.Date(2026, 12, 17, 4, 5, 0, 0, minus5)
	stateMinus5 := CleanupState{Found: true, LastCleanupAt: normalizeTime(lastMinus5), Retention: retention}
	nowMinus5 := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	wantMinus5 := time.Date(2026, 12, 18, 4, 0, 0, 0, minus5)
	if got := NextCleanupAt(stateMinus5, retention, nowMinus5); !got.Equal(wantMinus5) || got.Location() != time.UTC {
		t.Fatalf("NextCleanupAt in UTC-5 = %v, want %v", got, wantMinus5)
	}
}

// TestCleanupRoundTimeLimitAndContinuation checks that a round stops at its 10-minute deadline and a new round 10 minutes later finishes the remaining rows.
func TestCleanupRoundTimeLimitAndContinuation(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	start := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 30 * 24 * time.Hour
	oldBase := start.AddDate(0, 0, -40)

	const total = 2500
	events := make([]BatchEvent, total)
	for i := range events {
		events[i] = makeBatchEvent(t, "many", 1, oldBase, "user_prompt", int64(i+1), oldBase.Add(time.Duration(i)*time.Second), map[string]AttributeValue{
			"prompt_length": IntValue(1),
		})
	}
	mustStoreBatch(t, handle, Batch{Events: events}, nil)

	round, err := StartCleanupRound(start, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	res, err := round.Step(context.Background(), handle, start)
	if err != nil || res.DeletedEvents != 1000 || res.Done {
		t.Fatalf("first step = (%+v, %v), want 1000 deleted events", res, err)
	}
	res, err = round.Step(context.Background(), handle, start.Add(5*time.Minute))
	if err != nil || res.DeletedEvents != 1000 || res.Done {
		t.Fatalf("second step = (%+v, %v), want 1000 deleted events", res, err)
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 500 {
		t.Fatalf("events before deadline = %d, want 500", got)
	}
	if state := readCleanupState(t, handle); state.Found {
		t.Fatalf("state saved before round finished: %+v", state)
	}

	res, err = round.Step(context.Background(), handle, start.Add(CleanupRoundLimit))
	if err != nil {
		t.Fatalf("step at deadline: %v", err)
	}
	wantNext := normalizeTime(start.Add(CleanupRoundLimit).Add(CleanupRetryDelay))
	if res.Done || res.DeletedEvents != 0 || res.DeletedPoints != 0 || res.DeletedRuns != 0 || !res.NextRoundAt.Equal(wantNext) {
		t.Fatalf("step at deadline = %+v, want stopped with next %v", res, wantNext)
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 500 {
		t.Fatalf("events after deadline step = %d, want 500", got)
	}
	res, err = round.Step(context.Background(), handle, start.Add(11*time.Minute))
	if err != nil || !res.NextRoundAt.Equal(wantNext) || res.DeletedEvents != 0 {
		t.Fatalf("step after stop = (%+v, %v), want same NextRoundAt %v", res, err, wantNext)
	}

	nextStart := normalizeTime(start.Add(CleanupRoundLimit).Add(CleanupRetryDelay))
	nextRound, err := StartCleanupRound(nextStart, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound continuation: %v", err)
	}
	if want := normalizeTime(nextStart.Add(-retention)); !nextRound.Cutoff().Equal(want) {
		t.Fatalf("continuation cutoff = %v, want %v", nextRound.Cutoff(), want)
	}
	res, err = nextRound.Step(context.Background(), handle, nextStart)
	if err != nil || res.DeletedEvents != 500 || res.Done {
		t.Fatalf("continuation first step = (%+v, %v), want 500 deleted events", res, err)
	}
	res, err = nextRound.Step(context.Background(), handle, nextStart.Add(time.Second))
	if err != nil || res.DeletedMinutes != 42 || res.Done {
		t.Fatalf("continuation minute step = (%+v, %v), want 42 deleted minutes", res, err)
	}
	res, err = nextRound.Step(context.Background(), handle, nextStart.Add(2*time.Second))
	if err != nil || res.DeletedRuns != 1 || res.Done {
		t.Fatalf("continuation run step = (%+v, %v), want 1 deleted run", res, err)
	}
	completedAt := normalizeTime(nextStart.Add(3 * time.Second))
	res, err = nextRound.Step(context.Background(), handle, completedAt)
	if err != nil || !res.Done {
		t.Fatalf("continuation final step = (%+v, %v), want Done", res, err)
	}
	state := readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(completedAt) || state.Retention != retention {
		t.Fatalf("continued cleanup state = %+v, want last %v and retention %s", state, completedAt, retention)
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 0 {
		t.Fatalf("events after continuation = %d, want 0", got)
	}
	if got := rowCount(t, handle, "telemetry_runs"); got != 0 {
		t.Fatalf("runs after continuation = %d, want 0", got)
	}
}

// TestCleanupFailureLeavesStateAndRows checks that a failed first batch leaves rows and saved state unchanged and a retry completes.
func TestCleanupFailureLeavesStateAndRows(t *testing.T) {
	t.Parallel()
	handle, fault := openTelemetryTestDBWithFault(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local))
	retention := 30 * 24 * time.Hour
	existingLast := normalizeTime(now.Add(-48 * time.Hour))
	seedCleanupState(t, handle, existingLast, DefaultRetention)
	runID := insertRunRow(t, handle, 1, now.AddDate(0, 0, -40))
	at := normalizeTime(now.AddDate(0, 0, -40))
	insertCleanupEvent(t, handle, runID, 1, 1, at)
	insertCleanupEvent(t, handle, runID, 1, 2, at.Add(time.Second))
	insertCleanupPoint(t, handle, runID, 1, "claude_code.commit.count", "h1", at)

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	fault.Arm(1)
	res, err := round.Step(context.Background(), handle, now)
	if err == nil {
		t.Fatal("cleanup Step succeeded with an injected write failure")
	}
	if !fault.Fired() {
		t.Fatal("injected write failure did not fire")
	}
	if res.Done || res.DeletedEvents != 0 || res.DeletedPoints != 0 || res.DeletedRuns != 0 || !res.NextRoundAt.IsZero() {
		t.Fatalf("failed step result = %+v, want zero", res)
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 2 {
		t.Fatalf("events after failed batch = %d, want 2", got)
	}
	if got := rowCount(t, handle, "telemetry_points"); got != 1 {
		t.Fatalf("points after failed batch = %d, want 1", got)
	}
	if got := rowCount(t, handle, "telemetry_runs"); got != 1 {
		t.Fatalf("runs after failed batch = %d, want 1", got)
	}
	state := readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(existingLast) || state.Retention != DefaultRetention {
		t.Fatalf("state after failed batch = %+v, want last %v retention %s", state, existingLast, DefaultRetention)
	}

	fault.Arm(0)
	_, completedAt := driveCleanup(t, handle, round, now.Add(time.Second))
	if got := rowCount(t, handle, "telemetry_events"); got != 0 {
		t.Fatalf("events after retry = %d, want 0", got)
	}
	if got := rowCount(t, handle, "telemetry_points"); got != 0 {
		t.Fatalf("points after retry = %d, want 0", got)
	}
	if got := rowCount(t, handle, "telemetry_runs"); got != 0 {
		t.Fatalf("runs after retry = %d, want 0", got)
	}
	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(completedAt) || state.Retention != retention {
		t.Fatalf("state after retry = %+v, want last %v retention %s", state, completedAt, retention)
	}
}

// TestCleanupFailureMidRoundKeepsCommittedBatches checks that a failed later batch keeps earlier committed batches and leaves state unchanged until completion.
func TestCleanupFailureMidRoundKeepsCommittedBatches(t *testing.T) {
	t.Parallel()
	handle, fault := openTelemetryTestDBWithFault(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local))
	retention := 30 * 24 * time.Hour
	existingLast := normalizeTime(now.Add(-48 * time.Hour))
	seedCleanupState(t, handle, existingLast, DefaultRetention)

	oldBase := normalizeTime(now.AddDate(0, 0, -40))
	const total = 1500
	events := make([]BatchEvent, total)
	for i := range events {
		events[i] = makeBatchEvent(t, "many", 5, oldBase, "user_prompt", int64(i+1), oldBase.Add(time.Duration(i)*time.Second), map[string]AttributeValue{
			"prompt_length": IntValue(1),
		})
	}
	point := makeBatchPoint(t, "many", 5, oldBase, "claude_code.commit.count", oldBase, oldBase.Add(30*time.Minute), 1, nil)
	mustStoreBatch(t, handle, Batch{Events: events, Points: []BatchPoint{point}}, nil)

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	res, err := round.Step(context.Background(), handle, now)
	if err != nil || res.DeletedEvents != 1000 {
		t.Fatalf("first step = (%+v, %v), want 1000 deleted events", res, err)
	}
	fault.Arm(1)
	res, err = round.Step(context.Background(), handle, now.Add(time.Second))
	if err == nil || !fault.Fired() {
		t.Fatalf("second step = (%+v, %v), want injected failure", res, err)
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 500 {
		t.Fatalf("events after failed second batch = %d, want 500", got)
	}
	if got := rowCount(t, handle, "telemetry_points"); got != 1 {
		t.Fatalf("points after failed second batch = %d, want 1", got)
	}
	if got := rowCount(t, handle, "telemetry_runs"); got != 1 {
		t.Fatalf("runs after failed second batch = %d, want 1", got)
	}
	state := readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(existingLast) || state.Retention != DefaultRetention {
		t.Fatalf("state after failed second batch = %+v, want unchanged", state)
	}

	fault.Arm(0)
	var completedAt time.Time
	for step := 2; step <= 6; step++ {
		now = normalizeTime(now.Add(time.Second))
		res, err = round.Step(context.Background(), handle, now)
		if err != nil {
			t.Fatalf("retry step %d: %v", step, err)
		}
		if res.Done {
			completedAt = now
		} else if current := readCleanupState(t, handle); !current.Found || !current.LastCleanupAt.Equal(existingLast) {
			t.Fatalf("state changed before round finished: %+v", current)
		}
	}
	if completedAt.IsZero() {
		t.Fatal("cleanup did not finish on retry")
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 0 {
		t.Fatalf("events after retry = %d, want 0", got)
	}
	if got := rowCount(t, handle, "telemetry_points"); got != 0 {
		t.Fatalf("points after retry = %d, want 0", got)
	}
	if got := rowCount(t, handle, "telemetry_runs"); got != 0 {
		t.Fatalf("runs after retry = %d, want 0", got)
	}
	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(completedAt) || state.Retention != retention {
		t.Fatalf("state after retry = %+v, want last %v retention %s", state, completedAt, retention)
	}
}

// TestCleanupRunAndStateWriteFailureKeepCommittedDeletes checks that run-deletion and state-write failures leave state unchanged while committed deletes stay.
func TestCleanupRunAndStateWriteFailureKeepCommittedDeletes(t *testing.T) {
	t.Parallel()
	handle, fault := openTelemetryTestDBWithFault(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local))
	retention := 30 * 24 * time.Hour
	existingLast := normalizeTime(now.Add(-48 * time.Hour))
	seedCleanupState(t, handle, existingLast, DefaultRetention)

	runID := insertRunRow(t, handle, 1, now.AddDate(0, 0, -40))
	insertCleanupEvent(t, handle, runID, 1, 1, normalizeTime(now.AddDate(0, 0, -40)))

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	res, stepErr := round.Step(context.Background(), handle, now)
	if stepErr != nil || res.DeletedEvents != 1 {
		t.Fatalf("event step = (%+v, %v), want 1 deleted event", res, stepErr)
	}
	state := readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(existingLast) || state.Retention != DefaultRetention {
		t.Fatalf("state before run failure = %+v, want unchanged", state)
	}

	fault.Arm(1)
	res, stepErr = round.Step(context.Background(), handle, now.Add(time.Second))
	if stepErr == nil || !fault.Fired() {
		t.Fatalf("run deletion = (%+v, %v), want injected failure", res, stepErr)
	}
	if got := rowCount(t, handle, "telemetry_events"); got != 0 {
		t.Fatalf("events after run deletion failure = %d, want 0", got)
	}
	if got := rowCount(t, handle, "telemetry_runs"); got != 1 {
		t.Fatalf("runs after run deletion failure = %d, want 1", got)
	}
	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(existingLast) || state.Retention != DefaultRetention {
		t.Fatalf("state after run deletion failure = %+v, want unchanged", state)
	}

	fault.Arm(0)
	res, stepErr = round.Step(context.Background(), handle, now.Add(2*time.Second))
	if stepErr != nil || res.DeletedRuns != 1 {
		t.Fatalf("run deletion retry = (%+v, %v), want 1 deleted run", res, stepErr)
	}
	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(existingLast) || state.Retention != DefaultRetention {
		t.Fatalf("state before state write = %+v, want unchanged", state)
	}

	fault.Arm(1)
	res, stepErr = round.Step(context.Background(), handle, now.Add(3*time.Second))
	if stepErr == nil || !fault.Fired() {
		t.Fatalf("state write = (%+v, %v), want injected failure", res, stepErr)
	}
	if got := rowCount(t, handle, "telemetry_runs"); got != 0 {
		t.Fatalf("runs after state write failure = %d, want 0", got)
	}
	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(existingLast) || state.Retention != DefaultRetention {
		t.Fatalf("state after state write failure = %+v, want unchanged", state)
	}

	fault.Arm(0)
	completedAt := normalizeTime(now.Add(4 * time.Second))
	res, stepErr = round.Step(context.Background(), handle, completedAt)
	if stepErr != nil || !res.Done {
		t.Fatalf("state write retry = (%+v, %v), want Done", res, stepErr)
	}
	state = readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(completedAt) || state.Retention != retention {
		t.Fatalf("state after retry = %+v, want last %v retention %s", state, completedAt, retention)
	}
}

// TestCleanupStateWritePreservesWatermarkAndLedgerSeq checks that saving completion state keeps cleaned_until and ledger_seq.
func TestCleanupStateWritePreservesWatermarkAndLedgerSeq(t *testing.T) {
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 24 * time.Hour
	cleanedUntil := now.Add(-2 * time.Hour)
	if err := handle.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until, ledger_seq) VALUES (?, ?, ?, ?)`,
		now.Add(-48*time.Hour), int64(DefaultRetention/time.Second), cleanedUntil, 42,
	).Error; err != nil {
		t.Fatalf("seed state: %v", err)
	}
	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	res, err := round.Step(context.Background(), handle, now)
	if err != nil || !res.Done {
		t.Fatalf("cleanup step = (%+v, %v), want Done", res, err)
	}
	row, found := readStateRow(t, handle)
	if !found || !row.LastCleanupAt.Equal(now) || row.LastRetention != int64(retention/time.Second) ||
		row.CleanedUntil == nil || !row.CleanedUntil.Equal(cleanedUntil) ||
		row.LedgerSeq == nil || *row.LedgerSeq != 42 {
		t.Fatalf("state after cleanup = %+v (found %v), want watermark %v, ledger_seq 42 and new cleanup time", row, found, cleanedUntil)
	}
}

// TestCleanupEmptyAndRepeatedStep checks that an empty round saves state and repeated steps do nothing.
func TestCleanupEmptyAndRepeatedStep(t *testing.T) {
	t.Parallel()
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local))
	round, err := StartCleanupRound(now, DefaultRetention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	res, err := round.Step(context.Background(), handle, now)
	if err != nil {
		t.Fatalf("empty cleanup step: %v", err)
	}
	if !res.Done || res.DeletedEvents != 0 || res.DeletedPoints != 0 || res.DeletedRuns != 0 || !res.NextRoundAt.IsZero() {
		t.Fatalf("empty cleanup step = %+v, want Done only", res)
	}
	state := readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(now) || state.Retention != DefaultRetention {
		t.Fatalf("empty cleanup state = %+v, want last %v retention %s", state, now, DefaultRetention)
	}
	res, err = round.Step(context.Background(), handle, now.Add(time.Minute))
	if err != nil || !res.Done || res.DeletedEvents != 0 || res.DeletedPoints != 0 || res.DeletedRuns != 0 {
		t.Fatalf("repeated step = (%+v, %v), want Done only", res, err)
	}
	again := readCleanupState(t, handle)
	if again != state {
		t.Fatalf("repeated step changed state from %+v to %+v", state, again)
	}
}

// TestStartCleanupRoundRejectsShortRetention checks that retention below one second is rejected.
func TestStartCleanupRoundRejectsShortRetention(t *testing.T) {
	t.Parallel()
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local))
	for _, retention := range []time.Duration{0, -time.Hour, 999 * time.Millisecond} {
		round, err := StartCleanupRound(now, retention)
		if !errors.Is(err, errInvalidRetention) {
			t.Fatalf("StartCleanupRound(%s) error = %v, want errInvalidRetention", retention, err)
		}
		if round != nil {
			t.Fatalf("StartCleanupRound(%s) round = %+v, want nil", retention, round)
		}
	}
	round, err := StartCleanupRound(now, time.Second)
	if err != nil || round == nil {
		t.Fatalf("StartCleanupRound(1s) = (%+v, %v), want round", round, err)
	}
	if want := now.Add(-time.Second); !round.Cutoff().Equal(want) {
		t.Fatalf("1s retention cutoff = %v, want %v", round.Cutoff(), want)
	}
}

// TestCleanupDeletesExpiredRunAgentsAndPreservesState checks that expired runs delete their agent rows and cleanup state keeps ledger columns.
func TestCleanupDeletesExpiredRunAgentsAndPreservesState(t *testing.T) {
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local))
	retention := 30 * 24 * time.Hour
	oldAt := normalizeTime(now.AddDate(0, 0, -40))
	recentAt := normalizeTime(now.Add(-time.Hour))
	cleanedUntil := normalizeTime(now.Add(-72 * time.Hour))
	if err := handle.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until, ledger_seq) VALUES (?, ?, ?, ?)`,
		normalizeTime(now.Add(-48*time.Hour)), int64(DefaultRetention/time.Second), cleanedUntil, 42,
	).Error; err != nil {
		t.Fatalf("seed state: %v", err)
	}
	oldRun := insertRunRow(t, handle, 1, oldAt)
	recentRun := insertRunRow(t, handle, 2, recentAt)
	for _, row := range []struct {
		run   RunID
		agent string
	}{
		{oldRun, "a_old"},
		{oldRun, "a_old_child"},
		{recentRun, "a_recent"},
	} {
		if err := handle.Exec(
			`INSERT INTO telemetry_agents (run_id, agent_id) VALUES (?, ?)`,
			int64(row.run), row.agent,
		).Error; err != nil {
			t.Fatalf("insert agent %s: %v", row.agent, err)
		}
	}

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	_, _ = driveCleanup(t, handle, round, now)

	requireRunIDs(t, handle, recentRun)
	agents := readAgentRows(t, handle)
	if len(agents) != 1 || agents[0].RunID != recentRun || agents[0].AgentID != "a_recent" {
		t.Fatalf("remaining agents = %+v, want only a_recent for run %d", agents, recentRun)
	}
	row, found := readStateRow(t, handle)
	if !found || row.LastRetention != int64(retention/time.Second) {
		t.Fatalf("state after cleanup = %+v (found %v), want retention %s", row, found, retention)
	}
	if row.LastCleanupAt.IsZero() || row.LedgerSeq == nil || *row.LedgerSeq != 42 ||
		row.CleanedUntil == nil || !row.CleanedUntil.Equal(cleanedUntil) {
		t.Fatalf("state after cleanup = %+v, want ledger_seq 42 and cleaned_until %v", row, cleanedUntil)
	}
}

// TestCleanupExpiredRunAgentsBatchAtMost1000 checks that deleting expired runs with agent rows removes at most 1000 rows per transaction, including runs with more than 999 agents.
func TestCleanupExpiredRunAgentsBatchAtMost1000(t *testing.T) {
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local))
	retention := 30 * 24 * time.Hour
	oldAt := normalizeTime(now.AddDate(0, 0, -40))
	recentAt := normalizeTime(now.Add(-time.Hour))

	seedAgents := func(run RunID, count int) {
		t.Helper()
		rows := make([]agentRow, count)
		for i := range rows {
			rows[i] = agentRow{RunID: run, AgentID: fmt.Sprintf("a_%04d", i)}
		}
		if err := handle.CreateInBatches(rows, 500).Error; err != nil {
			t.Fatalf("insert %d agents for run %d: %v", count, run, err)
		}
	}

	const (
		smallRuns    = 5
		smallAgents  = 300
		bigAgents    = 1205
		recentAgents = 2
	)
	for i := 0; i < smallRuns; i++ {
		seedAgents(insertRunRow(t, handle, int64(i+1), oldAt), smallAgents)
	}
	seedAgents(insertRunRow(t, handle, 6, oldAt), bigAgents)
	recentRun := insertRunRow(t, handle, 7, recentAt)
	seedAgents(recentRun, recentAgents)

	countRows := func() int64 {
		return rowCount(t, handle, "telemetry_events") + rowCount(t, handle, "telemetry_points") +
			rowCount(t, handle, "telemetry_runs") + rowCount(t, handle, "telemetry_agents")
	}

	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	var totalDeleted int64
	sawPartialAgentStep := false
	sawFullBatch := false
	stepNow := normalizeTime(now)
	for step := 0; ; step++ {
		if step > 20 {
			t.Fatal("cleanup did not finish in 20 steps")
		}
		before := countRows()
		res, err := round.Step(context.Background(), handle, stepNow)
		if err != nil {
			t.Fatalf("cleanup step %d: %v", step, err)
		}
		deleted := before - countRows()
		if deleted > CleanupBatchSize {
			t.Fatalf("step %d deleted %d rows, want at most %d", step, deleted, CleanupBatchSize)
		}
		if reported := res.DeletedEvents + res.DeletedPoints + res.DeletedAgents + res.DeletedRuns; reported != deleted {
			t.Fatalf("step %d reported %d deleted rows, want %d", step, reported, deleted)
		}
		if deleted == CleanupBatchSize {
			sawFullBatch = true
		}
		if res.DeletedAgents > 0 && res.DeletedRuns == 0 {
			sawPartialAgentStep = true
		}
		totalDeleted += deleted
		if res.Done {
			break
		}
		if !res.NextRoundAt.IsZero() {
			t.Fatalf("step %d stopped the round unfinished: %+v", step, res)
		}
		if deleted == 0 {
			t.Fatalf("step %d deleted nothing and was not done", step)
		}
		stepNow = normalizeTime(stepNow.Add(time.Second))
	}
	wantDeleted := int64(smallRuns*(smallAgents+1) + bigAgents + 1)
	if totalDeleted != wantDeleted {
		t.Fatalf("deleted rows = %d, want %d", totalDeleted, wantDeleted)
	}
	if !sawFullBatch {
		t.Fatal("cleanup never deleted a full batch of 1000 rows")
	}
	if !sawPartialAgentStep {
		t.Fatal("cleanup never split a run's agent rows across transactions")
	}
	requireRunIDs(t, handle, recentRun)
	agents := readAgentRows(t, handle)
	if len(agents) != recentAgents {
		t.Fatalf("remaining agents = %d, want %d", len(agents), recentAgents)
	}
	for _, row := range agents {
		if row.RunID != recentRun {
			t.Fatalf("remaining agent = %+v, want run %d", row, recentRun)
		}
	}
}

// TestLoadCleanupStateZeroTimeAndLedgerSequencePreservation checks zero cleanup time is absent and each state writer keeps other columns.
func TestLoadCleanupStateZeroTimeAndLedgerSequencePreservation(t *testing.T) {
	handle := openTelemetryTestDB(t)
	now := normalizeTime(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	retention := 30 * 24 * time.Hour
	cleanedUntil := normalizeTime(now.Add(-2 * time.Hour))

	if err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		return saveLedgerSeq(tx, 42)
	}); err != nil {
		t.Fatalf("saveLedgerSeq: %v", err)
	}
	if state := readCleanupState(t, handle); state.Found {
		t.Fatalf("cleanup state after ledger-only write = %+v, want not found", state)
	}
	row, found := readStateRow(t, handle)
	if !found || !row.LastCleanupAt.IsZero() || row.LastRetention != 0 || row.LedgerSeq == nil || *row.LedgerSeq != 42 {
		t.Fatalf("ledger-only state row = %+v (found %v), want zero cleanup time, retention 0, seq 42", row, found)
	}

	if err := handle.Exec(`UPDATE telemetry_state SET cleaned_until = ?`, cleanedUntil).Error; err != nil {
		t.Fatalf("seed cleaned_until: %v", err)
	}
	round, err := StartCleanupRound(now, retention)
	if err != nil {
		t.Fatalf("StartCleanupRound: %v", err)
	}
	res, err := round.Step(context.Background(), handle, now)
	if err != nil || !res.Done {
		t.Fatalf("cleanup step = (%+v, %v), want Done", res, err)
	}
	state := readCleanupState(t, handle)
	if !state.Found || !state.LastCleanupAt.Equal(now) || state.Retention != retention {
		t.Fatalf("cleanup state = %+v, want found with last %v retention %s", state, now, retention)
	}
	row, found = readStateRow(t, handle)
	if !found || row.LedgerSeq == nil || *row.LedgerSeq != 42 ||
		row.CleanedUntil == nil || !row.CleanedUntil.Equal(cleanedUntil) {
		t.Fatalf("state after cleanup = %+v (found %v), want ledger_seq 42 and cleaned_until %v", row, found, cleanedUntil)
	}

	if err := dbtx.Write(context.Background(), handle, func(tx *gorm.DB) error {
		return saveLedgerSeq(tx, 77)
	}); err != nil {
		t.Fatalf("saveLedgerSeq update: %v", err)
	}
	row, found = readStateRow(t, handle)
	if !found || row.LedgerSeq == nil || *row.LedgerSeq != 77 ||
		!row.LastCleanupAt.Equal(now) || row.LastRetention != int64(retention/time.Second) ||
		row.CleanedUntil == nil || !row.CleanedUntil.Equal(cleanedUntil) {
		t.Fatalf("state after ledger_seq update = %+v (found %v), want cleanup fields and cleaned_until preserved", row, found)
	}
}

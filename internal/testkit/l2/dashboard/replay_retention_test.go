package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
)

const (
	retentionProjectName                 = "example/app"
	retentionSessionName                 = "engineer-retention"
	retentionMigrationFile               = "0002_agent_attribution.sql"
	retentionRecomputeIndexMigrationFile = "0006_recompute_affected_indexes.sql"
)

type retentionTokens struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
	Sum           int64 `json:"sum"`
}

type retentionBucket struct {
	Start         time.Time       `json:"start"`
	ActiveSeconds float64         `json:"active_seconds"`
	Requests      int             `json:"requests"`
	Errors        int             `json:"errors"`
	ToolCalls     int             `json:"tool_calls"`
	ToolFailures  int             `json:"tool_failures"`
	Compactions   int             `json:"compactions"`
	Subagents     int             `json:"subagents"`
	Tokens        retentionTokens `json:"tokens"`
}

type retentionDay struct {
	Day           string          `json:"day"`
	ActiveSeconds float64         `json:"active_seconds"`
	Requests      int             `json:"requests"`
	Errors        int             `json:"errors"`
	ToolCalls     int             `json:"tool_calls"`
	ToolFailures  int             `json:"tool_failures"`
	Compactions   int             `json:"compactions"`
	Subagents     int             `json:"subagents"`
	Tokens        retentionTokens `json:"tokens"`
}

type retentionSession struct {
	Session string            `json:"session"`
	Buckets []retentionBucket `json:"buckets"`
	Days    []retentionDay    `json:"days"`
}

type retentionGap struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type retentionDrop struct {
	Day    string `json:"day"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type retentionReplay struct {
	Now           time.Time          `json:"now"`
	From          time.Time          `json:"from"`
	To            time.Time          `json:"to"`
	BucketSeconds int                `json:"bucket_seconds"`
	RawSince      time.Time          `json:"raw_since"`
	Sessions      []retentionSession `json:"sessions"`
	SessionsNext  *string            `json:"sessions_next"`
	Gaps          []retentionGap     `json:"gaps"`
	Drops         []retentionDrop    `json:"drops"`
}

type retentionDayTotals struct {
	ActiveUser    float64
	ActiveCLI     float64
	Requests      int
	Errors        int
	ToolCalls     int
	ToolFailures  int
	Compactions   int
	Subagents     int
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
}

type retentionStoredState struct {
	LastCleanupAt time.Time  `gorm:"column:last_cleanup_at"`
	LastRetention int64      `gorm:"column:last_retention"`
	CleanedUntil  *time.Time `gorm:"column:cleaned_until"`
}

type retentionStoredGap struct {
	From time.Time `gorm:"column:from"`
	To   time.Time `gorm:"column:to"`
}

func retentionConfig(retention time.Duration, configure func(*host.Config)) func(*host.Config) {
	return func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
		c.Telemetry.Retention = retention
		if configure != nil {
			configure(c)
		}
	}
}

func retentionHarness(t *testing.T, retention time.Duration, configure func(*host.Config)) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, testkit.WithConfig(retentionConfig(retention, configure)))
	h.Start()
	h.Settle()
	return h
}

func retentionRegister(t *testing.T, h *testkit.Harness) (int64, int64) {
	t.Helper()
	h.Register(retentionProjectName)
	h.Session(retentionProjectName, retentionSessionName)
	h.Settle()
	var projectID, sessionID int64
	if err := h.DB().Raw(`SELECT id FROM projects WHERE name = ?`, retentionProjectName).Scan(&projectID).Error; err != nil {
		t.Fatalf("reading project id: %v", err)
	}
	if err := h.DB().Raw(`SELECT id FROM sessions WHERE name = ?`, retentionSessionName).Scan(&sessionID).Error; err != nil {
		t.Fatalf("reading session id: %v", err)
	}
	if projectID == 0 || sessionID == 0 {
		t.Fatalf("project id %d or session id %d is zero", projectID, sessionID)
	}
	return projectID, sessionID
}

func retentionLocalDayStart(at time.Time) time.Time {
	y, m, d := at.In(time.Local).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.Local)
}

func retentionDayString(at time.Time) string {
	return at.In(time.Local).Format("2006-01-02")
}

func retentionDayStart(t *testing.T, day string) time.Time {
	t.Helper()
	start, err := time.ParseInLocation("2006-01-02", day, time.Local)
	if err != nil {
		t.Fatalf("parsing day %q: %v", day, err)
	}
	return start
}

func retentionGet(t *testing.T, h *testkit.Harness, from, to time.Time) retentionReplay {
	t.Helper()
	values := url.Values{}
	values.Set("project", retentionProjectName)
	values.Set("from", from.Format(time.RFC3339Nano))
	values.Set("to", to.Format(time.RFC3339Nano))
	target := h.URL() + "/api/v1/replay?" + values.Encode()
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("reading %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing %s: %v", target, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s answered %d: %s", target, resp.StatusCode, raw)
	}
	var out retentionReplay
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding replay response %s: %v", raw, err)
	}
	return out
}

func retentionRequireSession(t *testing.T, resp retentionReplay, name string) retentionSession {
	t.Helper()
	names := make([]string, 0, len(resp.Sessions))
	for _, session := range resp.Sessions {
		names = append(names, session.Session)
		if session.Session == name {
			return session
		}
	}
	t.Fatalf("sessions = %v, want %q", names, name)
	return retentionSession{}
}

func retentionExpectedDay(day string, totals retentionDayTotals) retentionDay {
	return retentionDay{
		Day:           day,
		ActiveSeconds: totals.ActiveUser + totals.ActiveCLI,
		Requests:      totals.Requests,
		Errors:        totals.Errors,
		ToolCalls:     totals.ToolCalls,
		ToolFailures:  totals.ToolFailures,
		Compactions:   totals.Compactions,
		Subagents:     totals.Subagents,
		Tokens: retentionTokens{
			Input:         totals.Input,
			Output:        totals.Output,
			CacheRead:     totals.CacheRead,
			CacheCreation: totals.CacheCreation,
			Sum:           totals.Input + totals.Output + totals.CacheRead + totals.CacheCreation,
		},
	}
}

func retentionRequireBuckets(t *testing.T, label string, got, want []retentionBucket) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: buckets = %+v, want %+v", label, got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if !g.Start.Equal(w.Start) || g.ActiveSeconds != w.ActiveSeconds ||
			g.Requests != w.Requests || g.Errors != w.Errors ||
			g.ToolCalls != w.ToolCalls || g.ToolFailures != w.ToolFailures ||
			g.Compactions != w.Compactions || g.Subagents != w.Subagents ||
			g.Tokens != w.Tokens {
			t.Fatalf("%s: bucket %d = %+v, want %+v", label, i, g, w)
		}
	}
}

func retentionRequireDays(t *testing.T, label string, got, want []retentionDay) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: days = %+v, want %+v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: day %d = %+v, want %+v", label, i, got[i], want[i])
		}
	}
}

func retentionRequireGaps(t *testing.T, got []retentionGap, want []retentionGap) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("gaps = %+v, want %+v", got, want)
	}
	for i := range want {
		if !got[i].From.Equal(want[i].From) || !got[i].To.Equal(want[i].To) {
			t.Fatalf("gap %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func retentionRequireDrops(t *testing.T, got, want []retentionDrop) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("drops = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("drop %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func retentionReadState(t *testing.T, db *gorm.DB) retentionStoredState {
	t.Helper()
	var rows []retentionStoredState
	if err := db.Raw(`SELECT last_cleanup_at, last_retention, cleaned_until FROM telemetry_state LIMIT 1`).Scan(&rows).Error; err != nil {
		t.Fatalf("reading telemetry_state: %v", err)
	}
	if len(rows) == 0 {
		return retentionStoredState{}
	}
	return rows[0]
}

func retentionReadGaps(t *testing.T, db *gorm.DB) []retentionStoredGap {
	t.Helper()
	var rows []retentionStoredGap
	if err := db.Raw(`SELECT "from", "to" FROM reconcile_gaps ORDER BY id`).Scan(&rows).Error; err != nil {
		t.Fatalf("reading reconcile_gaps: %v", err)
	}
	return rows
}

func retentionWaitFor(t *testing.T, h *testkit.Harness, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		h.Settle()
		if cond() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		h.Clock().Advance(100 * time.Millisecond)
		time.Sleep(10 * time.Millisecond)
	}
}

func retentionSetCurrentState(t *testing.T, db *gorm.DB, lastCleanupAt time.Time, retention time.Duration, cleanedUntil time.Time) {
	t.Helper()
	res := db.Exec(
		`UPDATE telemetry_state SET last_cleanup_at = ?, last_retention = ?, cleaned_until = ?`,
		lastCleanupAt.UTC(), int64(retention/time.Second), cleanedUntil.UTC(),
	)
	if res.Error != nil {
		t.Fatalf("updating telemetry_state: %v", res.Error)
	}
	if res.RowsAffected == 0 {
		if err := db.Exec(
			`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until) VALUES (?, ?, ?)`,
			lastCleanupAt.UTC(), int64(retention/time.Second), cleanedUntil.UTC(),
		).Error; err != nil {
			t.Fatalf("inserting telemetry_state: %v", err)
		}
	}
}

func retentionLegacyState(t *testing.T, db *gorm.DB, lastCleanupAt time.Time, retention time.Duration) {
	t.Helper()
	if err := db.Exec(`DELETE FROM telemetry_state`).Error; err != nil {
		t.Fatalf("clearing telemetry_state: %v", err)
	}
	if retention <= 0 {
		return
	}
	if err := db.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention) VALUES (?, ?)`,
		lastCleanupAt.UTC(), int64(retention/time.Second),
	).Error; err != nil {
		t.Fatalf("inserting legacy telemetry_state: %v", err)
	}
}

func retentionSeedDecision(t *testing.T, db *gorm.DB, projectID, sessionID int64, at time.Time) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO decisions (project_id, at, "by", source, question, options, choice, reason, undo)
		 VALUES (?, ?, ?, 'session', 'retention question', '', 'yes', 'retention reason', 'retention undo')`,
		projectID, at.UTC(), sessionID,
	).Error; err != nil {
		t.Fatalf("inserting decision for session %d: %v", sessionID, err)
	}
}

func retentionInsertRun(t *testing.T, db *gorm.DB, sessionID int64, firstReceived, lastReceived time.Time) int64 {
	t.Helper()
	var id int64
	if err := db.Raw(
		`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at)
		 VALUES (?, ?, ?) RETURNING id`,
		sessionID, firstReceived.UTC(), lastReceived.UTC(),
	).Scan(&id).Error; err != nil {
		t.Fatalf("inserting telemetry run: %v", err)
	}
	if id == 0 {
		t.Fatalf("inserting telemetry run returned id 0")
	}
	return id
}

// retentionRebuildMinutes rebuilds the minute summaries replay reads for whole
// minutes from raw rows inserted without StoreBatch.
func retentionRebuildMinutes(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := dbtx.Write(t.Context(), db, telemetry.RebuildReplayMinutes); err != nil {
		t.Fatalf("rebuilding replay minutes: %v", err)
	}
}

func retentionInsertEvent(t *testing.T, db *gorm.DB, runID, sessionID, sequence int64, name string, at time.Time, attrs string) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO telemetry_events (run_id, session_id, name, sequence, at, received_at, attrs)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		runID, sessionID, name, sequence, at.UTC(), at.UTC(), attrs,
	).Error; err != nil {
		t.Fatalf("inserting telemetry event %s at %s: %v", name, at, err)
	}
	retentionRebuildMinutes(t, db)
}

func retentionInsertPoint(t *testing.T, db *gorm.DB, runID, sessionID int64, metric string, startAt, at time.Time, value float64, attrs, hash string) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO telemetry_points (run_id, session_id, metric, start_at, at, value, attrs, attrs_hash)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		runID, sessionID, metric, startAt.UTC(), at.UTC(), value, attrs, hash,
	).Error; err != nil {
		t.Fatalf("inserting telemetry point %s at %s: %v", metric, at, err)
	}
	retentionRebuildMinutes(t, db)
}

func retentionInsertActivePoint(t *testing.T, db *gorm.DB, runID, sessionID int64, at time.Time, value float64) {
	t.Helper()
	retentionInsertPoint(
		t, db, runID, sessionID,
		"claude_code.active_time.total",
		at.Add(-time.Minute), at, value,
		`{"type":"user"}`,
		fmt.Sprintf("retention-active-%d", at.UnixNano()),
	)
}

func retentionInsertDaily(t *testing.T, db *gorm.DB, sessionID int64, day string, totals retentionDayTotals) {
	t.Helper()
	start := retentionDayStart(t, day)
	if err := db.Exec(
		`INSERT INTO telemetry_daily (
			session_id, day, first_at, last_at, active_user_seconds, active_cli_seconds,
			api_requests, api_errors, api_refusals, tool_calls, tool_failures, compactions, subagents
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		sessionID, day, start.UTC(), start.Add(24*time.Hour-time.Nanosecond).UTC(),
		totals.ActiveUser, totals.ActiveCLI, totals.Requests, totals.Errors,
		totals.ToolCalls, totals.ToolFailures, totals.Compactions, totals.Subagents,
	).Error; err != nil {
		t.Fatalf("inserting telemetry_daily %s: %v", day, err)
	}
	for _, token := range []struct {
		kind  string
		value int64
	}{
		{"input", totals.Input},
		{"output", totals.Output},
		{"cache_read", totals.CacheRead},
		{"cache_creation", totals.CacheCreation},
	} {
		if token.value == 0 {
			continue
		}
		if err := db.Exec(
			`INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens)
			 VALUES (?, ?, ?, ?, ?)`,
			sessionID, day, "claude-sonnet-4", token.kind, token.value,
		).Error; err != nil {
			t.Fatalf("inserting telemetry_daily_tokens %s %s: %v", day, token.kind, err)
		}
	}
}

func retentionInsertDrop(t *testing.T, db *gorm.DB, day, reason string, count int) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO telemetry_drops (day, reason, records) VALUES (?, ?, ?)`,
		day, reason, count,
	).Error; err != nil {
		t.Fatalf("inserting telemetry_drops %s %s: %v", day, reason, err)
	}
}

func retentionDropTelemetry0002(t *testing.T, db *gorm.DB) {
	t.Helper()
	retentionRequireMigrationRecords(t, db, retentionMigrationFile, 1)
	retentionRequireMigrationRecords(t, db, retentionRecomputeIndexMigrationFile, 1)
	for _, statement := range []string{
		`DROP INDEX IF EXISTS idx_telemetry_events_name_agent_id_id`,
		`DROP INDEX IF EXISTS idx_telemetry_events_name_workflow_run_id_id`,
		`DROP INDEX IF EXISTS idx_telemetry_events_run_agent_name_id`,
		`DROP INDEX IF EXISTS idx_telemetry_events_name_attributed_link_id_id`,
		`DROP INDEX IF EXISTS idx_telemetry_events_agent_id`,
		`DROP INDEX IF EXISTS idx_telemetry_events_workflow_run_id`,
		`ALTER TABLE telemetry_events DROP COLUMN agent_id`,
		`ALTER TABLE telemetry_events DROP COLUMN workflow_run_id`,
		`ALTER TABLE telemetry_events DROP COLUMN attributed`,
		`ALTER TABLE telemetry_events DROP COLUMN link_id`,
		`DROP TABLE IF EXISTS telemetry_agents`,
		`DROP TABLE IF EXISTS telemetry_link_tokens`,
		`DROP TABLE IF EXISTS telemetry_daily_split`,
		`ALTER TABLE telemetry_state DROP COLUMN cleaned_until`,
		`ALTER TABLE telemetry_state DROP COLUMN ledger_seq`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("removing telemetry 0002 with %q: %v", statement, err)
		}
	}
	for _, file := range []string{retentionMigrationFile, retentionRecomputeIndexMigrationFile} {
		if err := db.Exec(
			`DELETE FROM db_migrations WHERE module = ? AND file = ?`,
			"telemetry", file,
		).Error; err != nil {
			t.Fatalf("removing telemetry %s migration record: %v", file, err)
		}
		var applied int64
		if err := db.Raw(
			`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
			"telemetry", file,
		).Scan(&applied).Error; err != nil {
			t.Fatalf("reading telemetry migration record after removal: %v", err)
		}
		if applied != 0 {
			t.Fatalf("telemetry migration %s records after removal = %d, want 0", file, applied)
		}
	}
}

func retentionRequireMigrationRecords(t *testing.T, db *gorm.DB, file string, want int64) {
	t.Helper()
	var applied int64
	if err := db.Raw(
		`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
		"telemetry", file,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("reading telemetry migration %s record: %v", file, err)
	}
	if applied != want {
		t.Fatalf("telemetry migration %s records = %d, want %d", file, applied, want)
	}
}

func retentionLegacyStart(t *testing.T) (*testkit.Harness, int64, int64, time.Time) {
	t.Helper()
	h := retentionHarness(t, 90*24*time.Hour, nil)
	projectID, sessionID := retentionRegister(t, h)
	now := h.Clock().Now()
	h.Stop()
	return h, projectID, sessionID, now
}

func retentionRestartLegacy(t *testing.T, h *testkit.Harness) time.Time {
	t.Helper()
	h.Restart(testkit.WithConfig(retentionConfig(180*24*time.Hour, nil)))
	retentionWaitFor(t, h, "telemetry cleanup watermark initialization", func() bool {
		state := retentionReadState(t, h.DB())
		return state.CleanedUntil != nil
	})
	var applied int64
	if err := h.DB().Raw(
		`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
		"telemetry", retentionMigrationFile,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("reading telemetry migration record after upgrade: %v", err)
	}
	if applied != 1 {
		t.Fatalf("telemetry migration %s records after upgrade = %d, want 1", retentionMigrationFile, applied)
	}
	if err := h.DB().Raw(
		`SELECT COUNT(*) FROM db_migrations WHERE module = ? AND file = ?`,
		"telemetry", retentionRecomputeIndexMigrationFile,
	).Scan(&applied).Error; err != nil {
		t.Fatalf("reading telemetry recompute index migration record after upgrade: %v", err)
	}
	if applied != 1 {
		t.Fatalf("telemetry migration %s records after upgrade = %d, want 1", retentionRecomputeIndexMigrationFile, applied)
	}
	var indexes int64
	if err := h.DB().Raw(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN (?, ?, ?, ?)`,
		"idx_telemetry_events_name_agent_id_id",
		"idx_telemetry_events_name_workflow_run_id_id",
		"idx_telemetry_events_run_agent_name_id",
		"idx_telemetry_events_name_attributed_link_id_id",
	).Scan(&indexes).Error; err != nil {
		t.Fatalf("reading telemetry recompute indexes after upgrade: %v", err)
	}
	if indexes != 4 {
		t.Fatalf("telemetry recompute indexes after upgrade = %d, want 4", indexes)
	}
	state := retentionReadState(t, h.DB())
	if state.CleanedUntil == nil {
		t.Fatalf("telemetry cleaned_until is NULL after upgrade")
	}
	return *state.CleanedUntil
}

// TestReplayRetentionBoundaryAndGaps covers the raw telemetry retention
// boundary, the daily and bucket split, and a cross-range service outage
// recorded in gaps (design-testing.md fixed case 227).
func TestReplayRetentionBoundaryAndGaps(t *testing.T) {
	const retentionPeriod = 24 * time.Hour
	configure := func(c *host.Config) {
		c.Reconcile.Interval = time.Minute
	}
	h := retentionHarness(t, retentionPeriod, configure)
	projectID, sessionID := retentionRegister(t, h)

	stopAt := h.Clock().Now()
	restartPlanned := stopAt.Add(96 * time.Hour)
	db := h.DB()
	runID := retentionInsertRun(t, db, sessionID, stopAt, restartPlanned)
	oldAt := stopAt.Add(40 * time.Hour)
	retentionInsertEvent(t, db, runID, sessionID, 1, "user_prompt", oldAt, `{"prompt_length":1}`)
	retentionInsertActivePoint(t, db, runID, sessionID, oldAt.Add(time.Minute), 50)

	h.Stop()
	h.Clock().Advance(96 * time.Hour)
	h.Restart(testkit.WithConfig(retentionConfig(retentionPeriod, configure)))
	retentionWaitFor(t, h, "startup retention cleanup", func() bool {
		state := retentionReadState(t, h.DB())
		return state.CleanedUntil != nil && !state.LastCleanupAt.Before(restartPlanned)
	})
	h.Settle()

	finalNow := h.Clock().Now()
	rawSince := finalNow.Add(-retentionPeriod)
	db = h.DB()
	var expiredEvents int64
	if err := db.Raw(`SELECT COUNT(*) FROM telemetry_events WHERE at < ?`, rawSince.UTC()).Scan(&expiredEvents).Error; err != nil {
		t.Fatalf("counting expired events: %v", err)
	}
	if expiredEvents != 0 {
		t.Fatalf("events before raw_since = %d, want 0", expiredEvents)
	}

	storedGaps := retentionReadGaps(t, db)
	if len(storedGaps) != 1 {
		t.Fatalf("stored gaps = %+v, want 1", storedGaps)
	}
	gap := storedGaps[0]

	rawDayStart := retentionLocalDayStart(rawSince)
	queryFrom := rawDayStart.AddDate(0, 0, -2)
	queryTo := rawSince.Add(15 * time.Hour)

	startA := rawSince.Add(10 * time.Minute)
	startB := rawSince.Add(2*time.Hour + 5*time.Minute)
	startC := rawSince.Add(13 * time.Hour)
	retentionInsertActivePoint(t, db, runID, sessionID, rawSince.Add(-30*time.Minute), 99)
	retentionInsertActivePoint(t, db, runID, sessionID, startA.Add(30*time.Second), 12.5)
	retentionInsertEvent(t, db, runID, sessionID, 2, "api_request", startB.Add(10*time.Second), `{"input_tokens":10,"output_tokens":20,"cache_read_tokens":30,"cache_creation_tokens":40}`)
	retentionInsertEvent(t, db, runID, sessionID, 3, "tool_result", startB.Add(20*time.Second), `{"tool_name":"Bash","success":false}`)
	retentionInsertActivePoint(t, db, runID, sessionID, startC.Add(20*time.Second), 3)

	dayBefore := retentionDayString(queryFrom.Add(-24 * time.Hour))
	dayFrom := retentionDayString(queryFrom)
	dayNext := retentionDayString(queryFrom.Add(24 * time.Hour))
	dayRaw := retentionDayString(rawSince)
	dayAfter := retentionDayString(rawSince.Add(24 * time.Hour))
	beforeTotals := retentionDayTotals{ActiveUser: 1, Requests: 1}
	fromTotals := retentionDayTotals{
		ActiveUser: 10, ActiveCLI: 5, Requests: 2, Errors: 1, ToolCalls: 3, ToolFailures: 1,
		Compactions: 1, Subagents: 1, Input: 100, Output: 50, CacheRead: 20, CacheCreation: 10,
	}
	nextTotals := retentionDayTotals{
		ActiveUser: 20, ActiveCLI: 2.5, Requests: 4, ToolCalls: 2, Subagents: 2,
		Input: 1, Output: 2, CacheRead: 3, CacheCreation: 4,
	}
	rawTotals := retentionDayTotals{ActiveUser: 30, Requests: 6}
	afterTotals := retentionDayTotals{ActiveUser: 40, Requests: 8}
	retentionInsertDaily(t, db, sessionID, dayBefore, beforeTotals)
	retentionInsertDaily(t, db, sessionID, dayFrom, fromTotals)
	retentionInsertDaily(t, db, sessionID, dayNext, nextTotals)
	retentionInsertDaily(t, db, sessionID, dayRaw, rawTotals)
	retentionInsertDaily(t, db, sessionID, dayAfter, afterTotals)
	retentionSeedDecision(t, db, projectID, sessionID, rawSince.Add(5*time.Minute))

	resp := retentionGet(t, h, queryFrom, queryTo)
	if resp.BucketSeconds != 300 {
		t.Fatalf("bucket_seconds = %d, want 300", resp.BucketSeconds)
	}
	if !resp.RawSince.Equal(rawSince) {
		t.Fatalf("raw_since = %s, want %s", resp.RawSince, rawSince)
	}
	session := retentionRequireSession(t, resp, retentionSessionName)
	retentionRequireBuckets(t, "retention boundary", session.Buckets, []retentionBucket{
		{Start: startA.Truncate(time.Minute), ActiveSeconds: 12.5},
		{
			Start: startB.Truncate(time.Minute), Requests: 1, ToolCalls: 1, ToolFailures: 1,
			Tokens: retentionTokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40, Sum: 100},
		},
		{Start: startC.Truncate(time.Minute), ActiveSeconds: 3},
	})
	retentionRequireDays(t, "retention boundary", session.Days, []retentionDay{
		retentionExpectedDay(dayFrom, fromTotals),
		retentionExpectedDay(dayNext, nextTotals),
	})
	retentionRequireGaps(t, resp.Gaps, []retentionGap{{From: gap.From, To: gap.To}})
	if !gap.From.Before(queryFrom) || !gap.To.After(queryTo) {
		t.Fatalf("stored gap %+v does not cross query range [%s, %s)", gap, queryFrom, queryTo)
	}
}

// TestReplayRetentionBoundarySplits covers the three time ranges whose
// raw_since split is described in design-testing.md fixed case 228, along with
// ranges wholly before and after the watermark.
func TestReplayRetentionBoundarySplits(t *testing.T) {
	retentionPeriod := 180 * 24 * time.Hour
	h := retentionHarness(t, retentionPeriod, nil)
	projectID, sessionID := retentionRegister(t, h)
	now := h.Clock().Now()
	rawSince := time.Date(2025, 9, 19, 15, 0, 0, 0, time.Local)
	retentionSetCurrentState(t, h.DB(), now, retentionPeriod, rawSince)

	sep := func(day, hour, minute, second int) time.Time {
		return time.Date(2025, 9, day, hour, minute, second, 0, time.Local)
	}
	db := h.DB()
	runID := retentionInsertRun(t, db, sessionID, now.Add(-time.Hour), now)
	retentionSeedDecision(t, db, projectID, sessionID, sep(17, 12, 0, 0))
	retentionSeedDecision(t, db, projectID, sessionID, sep(19, 17, 0, 0))
	retentionSeedDecision(t, db, projectID, sessionID, sep(20, 2, 0, 0))

	sep17Totals := retentionDayTotals{ActiveUser: 5, Requests: 1, Input: 7}
	sep18Totals := retentionDayTotals{ActiveUser: 6, Requests: 2, Output: 8}
	sep19Totals := retentionDayTotals{ActiveUser: 7, Requests: 3}
	sep20Totals := retentionDayTotals{ActiveUser: 8, Requests: 4}
	retentionInsertDaily(t, db, sessionID, "2025-09-17", sep17Totals)
	retentionInsertDaily(t, db, sessionID, "2025-09-18", sep18Totals)
	retentionInsertDaily(t, db, sessionID, "2025-09-19", sep19Totals)
	retentionInsertDaily(t, db, sessionID, "2025-09-20", sep20Totals)

	retentionInsertActivePoint(t, db, runID, sessionID, sep(18, 12, 0, 0), 9)
	retentionInsertActivePoint(t, db, runID, sessionID, sep(19, 10, 0, 0), 100)
	retentionInsertActivePoint(t, db, runID, sessionID, sep(19, 15, 0, 30), 1.5)
	retentionInsertEvent(t, db, runID, sessionID, 1, "api_request", sep(19, 16, 30, 10), `{"input_tokens":10,"output_tokens":20,"cache_read_tokens":5,"cache_creation_tokens":2}`)
	retentionInsertActivePoint(t, db, runID, sessionID, sep(19, 16, 30, 15), 2.5)
	retentionInsertEvent(t, db, runID, sessionID, 2, "tool_result", sep(19, 17, 1, 5), `{"tool_name":"Read","success":false}`)
	retentionInsertActivePoint(t, db, runID, sessionID, sep(19, 17, 1, 5), 1)
	retentionInsertEvent(t, db, runID, sessionID, 3, "api_request", sep(20, 1, 0, 10), `{"input_tokens":1}`)
	retentionInsertActivePoint(t, db, runID, sessionID, sep(20, 1, 0, 15), 4)

	bucket1530 := retentionBucket{Start: sep(19, 16, 30, 0), ActiveSeconds: 2.5, Requests: 1, Tokens: retentionTokens{Input: 10, Output: 20, CacheRead: 5, CacheCreation: 2, Sum: 37}}
	bucket1701 := retentionBucket{Start: sep(19, 17, 1, 0), ActiveSeconds: 1, ToolCalls: 1, ToolFailures: 1}
	bucket1700 := retentionBucket{Start: sep(19, 17, 0, 0), ActiveSeconds: 1, ToolCalls: 1, ToolFailures: 1}

	range1 := retentionGet(t, h, sep(19, 16, 0, 0), sep(19, 18, 0, 0))
	if !range1.RawSince.Equal(rawSince) || range1.BucketSeconds != 60 {
		t.Fatalf("range1 raw_since=%s bucket_seconds=%d", range1.RawSince, range1.BucketSeconds)
	}
	session1 := retentionRequireSession(t, range1, retentionSessionName)
	retentionRequireBuckets(t, "range1", session1.Buckets, []retentionBucket{bucket1530, bucket1701})
	retentionRequireDays(t, "range1", session1.Days, []retentionDay{})

	range2 := retentionGet(t, h, sep(19, 9, 0, 0), sep(19, 18, 0, 0))
	if !range2.RawSince.Equal(rawSince) || range2.BucketSeconds != 60 {
		t.Fatalf("range2 raw_since=%s bucket_seconds=%d", range2.RawSince, range2.BucketSeconds)
	}
	session2 := retentionRequireSession(t, range2, retentionSessionName)
	retentionRequireBuckets(t, "range2", session2.Buckets, []retentionBucket{
		{Start: sep(19, 15, 0, 0), ActiveSeconds: 1.5},
		bucket1530,
		bucket1701,
	})
	retentionRequireDays(t, "range2", session2.Days, []retentionDay{})

	range3 := retentionGet(t, h, sep(18, 0, 0, 0), sep(19, 18, 0, 0))
	if !range3.RawSince.Equal(rawSince) || range3.BucketSeconds != 300 {
		t.Fatalf("range3 raw_since=%s bucket_seconds=%d", range3.RawSince, range3.BucketSeconds)
	}
	session3 := retentionRequireSession(t, range3, retentionSessionName)
	retentionRequireBuckets(t, "range3", session3.Buckets, []retentionBucket{
		{Start: sep(19, 15, 0, 0), ActiveSeconds: 1.5},
		bucket1530,
		bucket1700,
	})
	retentionRequireDays(t, "range3", session3.Days, []retentionDay{retentionExpectedDay("2025-09-18", sep18Totals)})

	before := retentionGet(t, h, sep(17, 0, 0, 0), sep(18, 0, 0, 0))
	if !before.RawSince.Equal(rawSince) {
		t.Fatalf("all-before raw_since = %s, want %s", before.RawSince, rawSince)
	}
	sessionBefore := retentionRequireSession(t, before, retentionSessionName)
	retentionRequireBuckets(t, "all-before", sessionBefore.Buckets, []retentionBucket{})
	retentionRequireDays(t, "all-before", sessionBefore.Days, []retentionDay{retentionExpectedDay("2025-09-17", sep17Totals)})

	after := retentionGet(t, h, sep(20, 0, 0, 0), sep(20, 12, 0, 0))
	if !after.RawSince.Equal(rawSince) || after.BucketSeconds != 60 {
		t.Fatalf("all-after raw_since=%s bucket_seconds=%d", after.RawSince, after.BucketSeconds)
	}
	sessionAfter := retentionRequireSession(t, after, retentionSessionName)
	retentionRequireBuckets(t, "all-after", sessionAfter.Buckets, []retentionBucket{{
		Start: sep(20, 1, 0, 0), ActiveSeconds: 4, Requests: 1,
		Tokens: retentionTokens{Input: 1, Sum: 1},
	}})
	retentionRequireDays(t, "all-after", sessionAfter.Days, []retentionDay{})
}

// TestReplayRetentionBucketOrigin checks that buckets start at the whole minute
// holding raw_since rather than at from, and that records before raw_since in
// that minute are not counted.
func TestReplayRetentionBucketOrigin(t *testing.T) {
	retentionPeriod := 180 * 24 * time.Hour
	h := retentionHarness(t, retentionPeriod, nil)
	projectID, sessionID := retentionRegister(t, h)
	now := h.Clock().Now()
	from := time.Date(2025, 9, 19, 9, 0, 0, 0, time.Local)
	to := time.Date(2025, 9, 19, 18, 0, 0, 0, time.Local)
	rawSince := time.Date(2025, 9, 19, 15, 0, 30, 0, time.Local)
	retentionSetCurrentState(t, h.DB(), now, retentionPeriod, rawSince)
	db := h.DB()
	runID := retentionInsertRun(t, db, sessionID, now.Add(-time.Hour), now)
	retentionSeedDecision(t, db, projectID, sessionID, time.Date(2025, 9, 19, 12, 0, 0, 0, time.Local))
	retentionInsertDaily(t, db, sessionID, "2025-09-19", retentionDayTotals{ActiveUser: 9, Requests: 9})
	retentionInsertActivePoint(t, db, runID, sessionID, rawSince.Add(-20*time.Second), 100)
	retentionInsertActivePoint(t, db, runID, sessionID, rawSince, 1.5)
	retentionInsertEvent(t, db, runID, sessionID, 1, "api_request", rawSince.Add(30*time.Second), `{"input_tokens":4,"output_tokens":5,"cache_read_tokens":6,"cache_creation_tokens":7}`)
	retentionInsertActivePoint(t, db, runID, sessionID, rawSince.Add(65*time.Second), 2.5)
	retentionInsertEvent(t, db, runID, sessionID, 2, "tool_result", rawSince.Add(70*time.Second), `{"tool_name":"Bash","success":false}`)

	resp := retentionGet(t, h, from, to)
	if !resp.RawSince.Equal(rawSince) {
		t.Fatalf("raw_since = %s, want %s", resp.RawSince, rawSince)
	}
	if resp.BucketSeconds != 60 {
		t.Fatalf("bucket_seconds = %d, want 60", resp.BucketSeconds)
	}
	session := retentionRequireSession(t, resp, retentionSessionName)
	origin := time.Date(2025, 9, 19, 15, 0, 0, 0, time.Local)
	retentionRequireBuckets(t, "bucket origin", session.Buckets, []retentionBucket{
		{Start: origin, ActiveSeconds: 1.5},
		{
			Start: origin.Add(time.Minute), ActiveSeconds: 2.5, Requests: 1, ToolCalls: 1, ToolFailures: 1,
			Tokens: retentionTokens{Input: 4, Output: 5, CacheRead: 6, CacheCreation: 7, Sum: 22},
		},
	})
	retentionRequireDays(t, "bucket origin", session.Days, []retentionDay{})
}

// TestReplayRetentionLongerRetentionKeepsWatermark covers design-testing.md
// fixed case 229: extending retention from 90 to 180 days keeps the stored
// cleanup watermark, so a day 100 days ago still has only its daily summary.
func TestReplayRetentionLongerRetentionKeepsWatermark(t *testing.T) {
	shortRetention := 90 * 24 * time.Hour
	longRetention := 180 * 24 * time.Hour
	h := retentionHarness(t, shortRetention, nil)
	projectID, sessionID := retentionRegister(t, h)
	now := h.Clock().Now()
	plannedCleanup := now.Add(25 * time.Hour)
	targetDayStart := retentionLocalDayStart(plannedCleanup).AddDate(0, 0, -100)
	targetDay := retentionDayString(targetDayStart)
	targetTotals := retentionDayTotals{
		ActiveUser: 42, Requests: 7, ToolCalls: 3, Input: 11, Output: 12, CacheRead: 13, CacheCreation: 14,
	}
	db := h.DB()
	retentionInsertDaily(t, db, sessionID, targetDay, targetTotals)
	retentionSeedDecision(t, db, projectID, sessionID, targetDayStart.Add(12*time.Hour))

	h.Stop()
	h.Clock().Advance(25 * time.Hour)
	h.Restart(testkit.WithConfig(retentionConfig(shortRetention, nil)))
	retentionWaitFor(t, h, "90-day cleanup", func() bool {
		state := retentionReadState(t, h.DB())
		return state.CleanedUntil != nil &&
			!state.LastCleanupAt.Before(plannedCleanup) &&
			state.LastRetention == int64(shortRetention/time.Second)
	})
	h.Settle()
	state := retentionReadState(t, h.DB())
	if state.CleanedUntil == nil {
		t.Fatalf("cleaned_until is NULL after 90-day cleanup")
	}
	watermark := *state.CleanedUntil
	rangeFrom := targetDayStart
	rangeTo := targetDayStart.Add(24 * time.Hour)
	before := retentionGet(t, h, rangeFrom, rangeTo)
	if !before.RawSince.Equal(watermark) {
		t.Fatalf("raw_since before retention change = %s, want watermark %s", before.RawSince, watermark)
	}

	h.Restart(testkit.WithConfig(retentionConfig(longRetention, nil)))
	h.Settle()
	afterState := retentionReadState(t, h.DB())
	if afterState.CleanedUntil == nil || !afterState.CleanedUntil.Equal(watermark) {
		t.Fatalf("cleaned_until after 180-day restart = %v, want unchanged %s", afterState.CleanedUntil, watermark)
	}
	after := retentionGet(t, h, rangeFrom, rangeTo)
	if !after.RawSince.Equal(watermark) || !after.RawSince.Equal(before.RawSince) {
		t.Fatalf("raw_since after 180-day restart = %s, before = %s, want watermark %s",
			after.RawSince, before.RawSince, watermark)
	}
	session := retentionRequireSession(t, after, retentionSessionName)
	retentionRequireBuckets(t, "long retention", session.Buckets, []retentionBucket{})
	retentionRequireDays(t, "long retention", session.Days, []retentionDay{
		retentionExpectedDay(targetDay, targetTotals),
	})
}

// TestReplayRetentionLegacyUpgradeLayouts covers the four pre-0002 database
// layouts and their upgrade watermark and daily summary behavior from
// design-testing.md fixed case 230.
func TestReplayRetentionLegacyUpgradeLayouts(t *testing.T) {
	t.Run("completed cleanup layout", func(t *testing.T) {
		h, projectID, sessionID, now := retentionLegacyStart(t)
		db := h.DB()
		retentionDropTelemetry0002(t, db)

		oldNow := now.Add(-time.Hour)
		lastCleanup := oldNow.Add(20 * time.Minute)
		oldRetention := 90 * 24 * time.Hour
		stateCandidate := lastCleanup.Add(-oldRetention)
		eventOldest := stateCandidate.Add(-10 * time.Minute)
		pointOldest := stateCandidate.Add(-20 * time.Minute)
		if !stateCandidate.After(eventOldest) || !eventOldest.After(pointOldest) {
			t.Fatalf("layout candidate order = event %s point %s state %s", eventOldest, pointOldest, stateCandidate)
		}
		retentionLegacyState(t, db, lastCleanup, oldRetention)
		runID := retentionInsertRun(t, db, sessionID, now.Add(-time.Hour), now)
		retentionInsertEvent(t, db, runID, sessionID, 1, "api_request", eventOldest, `{"input_tokens":1}`)
		retentionInsertEvent(t, db, runID, sessionID, 2, "api_request", eventOldest.Add(time.Hour), `{"input_tokens":2}`)
		retentionInsertActivePoint(t, db, runID, sessionID, pointOldest, 5)
		targetDayStart := retentionLocalDayStart(now).AddDate(0, 0, -100)
		targetDay := retentionDayString(targetDayStart)
		targetTotals := retentionDayTotals{ActiveUser: 12, Requests: 2, Output: 9}
		retentionInsertDaily(t, db, sessionID, targetDay, targetTotals)
		retentionSeedDecision(t, db, projectID, sessionID, targetDayStart.Add(12*time.Hour))

		rawSince := retentionRestartLegacy(t, h)
		if !rawSince.Equal(stateCandidate) {
			t.Fatalf("raw_since = %s, want latest candidate %s", rawSince, stateCandidate)
		}
		resp := retentionGet(t, h, targetDayStart, targetDayStart.Add(24*time.Hour))
		if !resp.RawSince.Equal(stateCandidate) {
			t.Fatalf("response raw_since = %s, want %s", resp.RawSince, stateCandidate)
		}
		session := retentionRequireSession(t, resp, retentionSessionName)
		retentionRequireBuckets(t, "completed cleanup", session.Buckets, []retentionBucket{})
		retentionRequireDays(t, "completed cleanup", session.Days, []retentionDay{
			retentionExpectedDay(targetDay, targetTotals),
		})
	})

	t.Run("interrupted cleanup layout", func(t *testing.T) {
		h, projectID, sessionID, now := retentionLegacyStart(t)
		db := h.DB()
		retentionDropTelemetry0002(t, db)

		oldNow := now.Add(-time.Hour)
		oldRetention := 100 * 24 * time.Hour
		roundCutoff := oldNow.Add(-oldRetention)
		eventOldest := roundCutoff.Add(4 * time.Hour)
		pointOldest := roundCutoff.Add(-6 * time.Hour)
		if eventOldest.Before(roundCutoff) || !eventOldest.After(pointOldest) {
			t.Fatalf("interrupted layout event %s cutoff %s point %s", eventOldest, roundCutoff, pointOldest)
		}
		retentionLegacyState(t, db, oldNow, oldRetention)
		runID := retentionInsertRun(t, db, sessionID, now.Add(-time.Hour), now)
		retentionInsertEvent(t, db, runID, sessionID, 1, "api_request", eventOldest, `{"input_tokens":1}`)
		retentionInsertEvent(t, db, runID, sessionID, 2, "api_request", eventOldest.Add(2*time.Hour+5*time.Minute), `{"input_tokens":10,"output_tokens":20,"cache_read_tokens":30,"cache_creation_tokens":40}`)
		retentionInsertActivePoint(t, db, runID, sessionID, pointOldest, 9)
		retentionInsertActivePoint(t, db, runID, sessionID, roundCutoff.Add(3*time.Hour), 8)
		retentionInsertActivePoint(t, db, runID, sessionID, eventOldest.Add(2*time.Hour), 7.5)
		targetDayStart := retentionLocalDayStart(eventOldest)
		targetDay := retentionDayString(targetDayStart)
		retentionInsertDaily(t, db, sessionID, targetDay, retentionDayTotals{ActiveUser: 99, Requests: 9})
		retentionSeedDecision(t, db, projectID, sessionID, targetDayStart.Add(13*time.Hour))

		rawSince := retentionRestartLegacy(t, h)
		if !rawSince.Equal(eventOldest) || !rawSince.After(pointOldest) || rawSince.Before(roundCutoff) {
			t.Fatalf("raw_since = %s, want event oldest %s after point oldest %s and not before cutoff %s",
				rawSince, eventOldest, pointOldest, roundCutoff)
		}
		resp := retentionGet(t, h, targetDayStart, targetDayStart.Add(36*time.Hour))
		if !resp.RawSince.Equal(eventOldest) {
			t.Fatalf("response raw_since = %s, want %s", resp.RawSince, eventOldest)
		}
		if resp.BucketSeconds != 300 {
			t.Fatalf("bucket_seconds = %d, want 300", resp.BucketSeconds)
		}
		session := retentionRequireSession(t, resp, retentionSessionName)
		retentionRequireBuckets(t, "interrupted cleanup", session.Buckets, []retentionBucket{
			{
				Start: eventOldest, Requests: 1,
				Tokens: retentionTokens{Input: 1, Sum: 1},
			},
			{Start: eventOldest.Add(2 * time.Hour), ActiveSeconds: 7.5},
			{
				Start: eventOldest.Add(2*time.Hour + 5*time.Minute), Requests: 1,
				Tokens: retentionTokens{Input: 10, Output: 20, CacheRead: 30, CacheCreation: 40, Sum: 100},
			},
		})
		retentionRequireDays(t, "interrupted cleanup", session.Days, []retentionDay{})
	})

	t.Run("deleted raw layout", func(t *testing.T) {
		h, projectID, sessionID, now := retentionLegacyStart(t)
		db := h.DB()
		retentionDropTelemetry0002(t, db)

		oldNow := now.Add(-time.Hour)
		oldRetention := 90 * 24 * time.Hour
		expectedRawSince := oldNow.Add(-oldRetention)
		retentionLegacyState(t, db, oldNow, oldRetention)
		targetDayStart := retentionLocalDayStart(now).AddDate(0, 0, -100)
		targetDay := retentionDayString(targetDayStart)
		targetTotals := retentionDayTotals{ActiveUser: 17, Requests: 3, Input: 4, Output: 5}
		retentionInsertDaily(t, db, sessionID, targetDay, targetTotals)
		retentionSeedDecision(t, db, projectID, sessionID, targetDayStart.Add(12*time.Hour))

		rawSince := retentionRestartLegacy(t, h)
		if !rawSince.Equal(expectedRawSince) {
			t.Fatalf("raw_since = %s, want last_cleanup_at minus last_retention %s", rawSince, expectedRawSince)
		}
		resp := retentionGet(t, h, targetDayStart, targetDayStart.Add(24*time.Hour))
		if !resp.RawSince.Equal(expectedRawSince) {
			t.Fatalf("response raw_since = %s, want %s", resp.RawSince, expectedRawSince)
		}
		session := retentionRequireSession(t, resp, retentionSessionName)
		retentionRequireBuckets(t, "deleted raw", session.Buckets, []retentionBucket{})
		retentionRequireDays(t, "deleted raw", session.Days, []retentionDay{
			retentionExpectedDay(targetDay, targetTotals),
		})
	})

	t.Run("empty events layout", func(t *testing.T) {
		h, projectID, sessionID, now := retentionLegacyStart(t)
		db := h.DB()
		retentionDropTelemetry0002(t, db)

		retentionLegacyState(t, db, time.Time{}, 0)
		targetDayStart := retentionLocalDayStart(now).AddDate(0, 0, -100)
		targetDay := retentionDayString(targetDayStart)
		pointNewest := targetDayStart.Add(10 * time.Hour)
		runID := retentionInsertRun(t, db, sessionID, now.Add(-time.Hour), now)
		retentionInsertActivePoint(t, db, runID, sessionID, targetDayStart.AddDate(0, 0, -2).Add(12*time.Hour), 3)
		retentionInsertActivePoint(t, db, runID, sessionID, targetDayStart.AddDate(0, 0, -1).Add(12*time.Hour), 4)
		retentionInsertActivePoint(t, db, runID, sessionID, targetDayStart.Add(9*time.Hour), 5)
		retentionInsertActivePoint(t, db, runID, sessionID, pointNewest, 4.25)
		dayBeforeStart := targetDayStart.AddDate(0, 0, -2)
		dayPrevStart := targetDayStart.AddDate(0, 0, -1)
		dayBefore := retentionDayString(dayBeforeStart)
		dayPrev := retentionDayString(dayPrevStart)
		beforeTotals := retentionDayTotals{ActiveUser: 3, Requests: 1}
		prevTotals := retentionDayTotals{ActiveUser: 4, Requests: 2}
		retentionInsertDaily(t, db, sessionID, dayBefore, beforeTotals)
		retentionInsertDaily(t, db, sessionID, dayPrev, prevTotals)
		retentionInsertDaily(t, db, sessionID, targetDay, retentionDayTotals{ActiveUser: 5, Requests: 3})
		retentionSeedDecision(t, db, projectID, sessionID, dayPrevStart.Add(12*time.Hour))

		rawSince := retentionRestartLegacy(t, h)
		if !rawSince.Equal(pointNewest) {
			t.Fatalf("raw_since = %s, want newest point %s", rawSince, pointNewest)
		}
		rangeFrom := dayBeforeStart
		rangeTo := targetDayStart.Add(24 * time.Hour)
		resp := retentionGet(t, h, rangeFrom, rangeTo)
		if !resp.RawSince.Equal(pointNewest) {
			t.Fatalf("response raw_since = %s, want %s", resp.RawSince, pointNewest)
		}
		if resp.BucketSeconds != 300 {
			t.Fatalf("bucket_seconds = %d, want 300", resp.BucketSeconds)
		}
		session := retentionRequireSession(t, resp, retentionSessionName)
		retentionRequireBuckets(t, "empty events", session.Buckets, []retentionBucket{
			{Start: pointNewest, ActiveSeconds: 4.25},
		})
		retentionRequireDays(t, "empty events", session.Days, []retentionDay{
			retentionExpectedDay(dayBefore, beforeTotals),
			retentionExpectedDay(dayPrev, prevTotals),
		})
	})
}

// TestReplayRetentionMidnightWatermark checks that a watermark exactly at
// local midnight keeps that local day out of days and draws the day in
// buckets.
func TestReplayRetentionMidnightWatermark(t *testing.T) {
	retentionPeriod := 180 * 24 * time.Hour
	h := retentionHarness(t, retentionPeriod, nil)
	projectID, sessionID := retentionRegister(t, h)
	now := h.Clock().Now()
	rawSince := time.Date(2025, 9, 19, 0, 0, 0, 0, time.Local)
	retentionSetCurrentState(t, h.DB(), now, retentionPeriod, rawSince)
	db := h.DB()
	runID := retentionInsertRun(t, db, sessionID, now.Add(-time.Hour), now)
	retentionSeedDecision(t, db, projectID, sessionID, time.Date(2025, 9, 19, 6, 0, 0, 0, time.Local))
	sep18Totals := retentionDayTotals{ActiveUser: 5, Requests: 1}
	sep19Totals := retentionDayTotals{ActiveUser: 6, Requests: 2}
	retentionInsertDaily(t, db, sessionID, "2025-09-18", sep18Totals)
	retentionInsertDaily(t, db, sessionID, "2025-09-19", sep19Totals)
	retentionInsertActivePoint(t, db, runID, sessionID, time.Date(2025, 9, 18, 12, 0, 0, 0, time.Local), 9)
	retentionInsertActivePoint(t, db, runID, sessionID, time.Date(2025, 9, 19, 1, 0, 0, 0, time.Local), 2.5)
	retentionInsertEvent(t, db, runID, sessionID, 1, "api_request", time.Date(2025, 9, 19, 2, 0, 0, 0, time.Local), `{"input_tokens":3,"output_tokens":4}`)

	dayStart := time.Date(2025, 9, 19, 0, 0, 0, 0, time.Local)
	dayOnly := retentionGet(t, h, dayStart, dayStart.Add(12*time.Hour))
	if !dayOnly.RawSince.Equal(rawSince) || dayOnly.BucketSeconds != 60 {
		t.Fatalf("midnight day raw_since=%s bucket_seconds=%d", dayOnly.RawSince, dayOnly.BucketSeconds)
	}
	sessionDay := retentionRequireSession(t, dayOnly, retentionSessionName)
	retentionRequireBuckets(t, "midnight day", sessionDay.Buckets, []retentionBucket{
		{Start: time.Date(2025, 9, 19, 1, 0, 0, 0, time.Local), ActiveSeconds: 2.5},
		{Start: time.Date(2025, 9, 19, 2, 0, 0, 0, time.Local), Requests: 1, Tokens: retentionTokens{Input: 3, Output: 4, Sum: 7}},
	})
	retentionRequireDays(t, "midnight day", sessionDay.Days, []retentionDay{})

	withPrev := retentionGet(t, h, time.Date(2025, 9, 18, 0, 0, 0, 0, time.Local), dayStart.Add(12*time.Hour))
	if !withPrev.RawSince.Equal(rawSince) || withPrev.BucketSeconds != 300 {
		t.Fatalf("midnight previous day raw_since=%s bucket_seconds=%d", withPrev.RawSince, withPrev.BucketSeconds)
	}
	sessionPrev := retentionRequireSession(t, withPrev, retentionSessionName)
	retentionRequireBuckets(t, "midnight previous day", sessionPrev.Buckets, []retentionBucket{
		{Start: time.Date(2025, 9, 19, 1, 0, 0, 0, time.Local), ActiveSeconds: 2.5},
		{Start: time.Date(2025, 9, 19, 2, 0, 0, 0, time.Local), Requests: 1, Tokens: retentionTokens{Input: 3, Output: 4, Sum: 7}},
	})
	retentionRequireDays(t, "midnight previous day", sessionPrev.Days, []retentionDay{
		retentionExpectedDay("2025-09-18", sep18Totals),
	})
}

// TestReplayRetentionDropsAndLocalDays checks that drops follow local-day
// boundaries and include days before raw_since while excluding days outside
// the requested range.
func TestReplayRetentionDropsAndLocalDays(t *testing.T) {
	const retentionPeriod = 24 * time.Hour
	h := retentionHarness(t, retentionPeriod, nil)
	retentionRegister(t, h)
	now := h.Clock().Now()
	dayNow := retentionLocalDayStart(now)
	watermark := dayNow.Add(6 * time.Hour)
	retentionSetCurrentState(t, h.DB(), now, retentionPeriod, watermark)

	db := h.DB()
	dayPrev2 := retentionDayString(dayNow.AddDate(0, 0, -2))
	dayPrev := retentionDayString(dayNow.AddDate(0, 0, -1))
	dayCurrent := retentionDayString(dayNow)
	dayNext := retentionDayString(dayNow.AddDate(0, 0, 1))
	dayNext2 := retentionDayString(dayNow.AddDate(0, 0, 2))
	retentionInsertDrop(t, db, dayPrev2, "queue-full", 3)
	retentionInsertDrop(t, db, dayPrev, "queue-full", 4)
	retentionInsertDrop(t, db, dayPrev, "unregistered", 1)
	retentionInsertDrop(t, db, dayCurrent, "queue-full", 5)
	retentionInsertDrop(t, db, dayNext, "rate-limited", 6)
	retentionInsertDrop(t, db, dayNext2, "write-failed", 7)

	queryAFrom := dayNow.AddDate(0, 0, -1).Add(2 * time.Hour)
	queryATo := dayNow
	queryA := retentionGet(t, h, queryAFrom, queryATo)
	if !queryA.RawSince.Equal(watermark) {
		t.Fatalf("query A raw_since = %s, want watermark %s", queryA.RawSince, watermark)
	}
	retentionRequireDrops(t, queryA.Drops, []retentionDrop{
		{Day: dayPrev, Reason: "queue-full", Count: 4},
		{Day: dayPrev, Reason: "unregistered", Count: 1},
	})

	queryBFrom := dayNow.Add(2 * time.Hour)
	queryBTo := dayNow.AddDate(0, 0, 1)
	queryB := retentionGet(t, h, queryBFrom, queryBTo)
	if !queryB.RawSince.Equal(watermark) {
		t.Fatalf("query B raw_since = %s, want watermark %s", queryB.RawSince, watermark)
	}
	retentionRequireDrops(t, queryB.Drops, []retentionDrop{
		{Day: dayCurrent, Reason: "queue-full", Count: 5},
	})
}

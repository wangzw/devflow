package perf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/telemetry"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	replayStatsFullSessions        = 30
	replayStatsFullTelemetryDays   = 30
	replayStatsFullTelemetryPerDay = 30_000
	replayStatsFullBugUnits        = 200

	replayStatsSmallSessions        = 3
	replayStatsSmallTelemetryDays   = 3
	replayStatsSmallTelemetryPerDay = 30
	replayStatsSmallBugUnits        = 6

	replayStatsBugEventCount    = 6
	replayStatsTraceLineCount   = 3
	replayStatsActivePointValue = 60.0

	replayStatsReplayWindow = 31 * 24 * time.Hour

	replayStatsModel = "claude-sonnet-4"

	seedRequestInput         int64 = 300
	seedRequestOutput        int64 = 50
	seedRequestCacheRead     int64 = 200
	seedRequestCacheCreation int64 = 100
)

var (
	fullReplayStatsSeedConfig = replayStatsSeedConfig{
		Sessions:        replayStatsFullSessions,
		TelemetryDays:   replayStatsFullTelemetryDays,
		TelemetryPerDay: replayStatsFullTelemetryPerDay,
		BugUnits:        replayStatsFullBugUnits,
	}
	smallReplayStatsSeedConfig = replayStatsSeedConfig{
		Sessions:        replayStatsSmallSessions,
		TelemetryDays:   replayStatsSmallTelemetryDays,
		TelemetryPerDay: replayStatsSmallTelemetryPerDay,
		BugUnits:        replayStatsSmallBugUnits,
	}
)

type replayStatsSeedConfig struct {
	Sessions        int
	TelemetryDays   int
	TelemetryPerDay int
	BugUnits        int
}

func (c replayStatsSeedConfig) validate() error {
	switch {
	case c.Sessions < 1:
		return fmt.Errorf("sessions must be at least 1, got %d", c.Sessions)
	case c.TelemetryDays < 1:
		return fmt.Errorf("telemetry days must be at least 1, got %d", c.TelemetryDays)
	case c.TelemetryPerDay < min(seedActivePerDay, c.Sessions):
		return fmt.Errorf("telemetry per day must be at least the active session count %d, got %d", min(seedActivePerDay, c.Sessions), c.TelemetryPerDay)
	case c.BugUnits < 2:
		return fmt.Errorf("bug units must be at least 2, got %d", c.BugUnits)
	case c.BugUnits < c.Sessions:
		return fmt.Errorf("bug units must be at least the session count %d, got %d", c.Sessions, c.BugUnits)
	default:
		return nil
	}
}

// replayStatsSeedDay is one seeded local calendar day; End is the manual
// clock time for the current day and the next local midnight for earlier days.
type replayStatsSeedDay struct {
	Day          string
	Start        time.Time
	End          time.Time
	ActivePoints int
}

type replayStatsSeedBug struct {
	ID             int64
	Issue          int
	Title          string
	CreatedAt      time.Time
	IssueCreatedAt time.Time
	LandedAt       time.Time
	FixCommit      string
	BaseCommit     string
	OriginUnitID   int64
	OriginCommit   string
	StaleLines     int
	TraceAt        time.Time
	LinkID         int64
	LinkRef        string
	LandingEventID int64
}

type replayStatsSeedVisibility struct {
	ID        int64
	SessionID int64
	Session   string
	Title     string
	CreatedAt time.Time
}

type replayStatsSeedOrigin struct {
	ID        int64
	Commit    string
	CreatedAt time.Time
	LandedAt  time.Time
	ByID      int64
}

type replayStatsSeedResult struct {
	Config              replayStatsSeedConfig
	Project             string
	ProjectID           int64
	Now                 time.Time
	WindowStart         time.Time
	WindowEnd           time.Time
	Sessions            []string
	SessionIDs          []int64
	SessionRegisteredAt []time.Time
	// DailySessions holds the sessions that have a daily summary before the
	// raw-since watermark, which the replay sessions view returns as days.
	DailySessions   map[string]bool
	Days            []replayStatsSeedDay
	Origin          replayStatsSeedOrigin
	VisibilityItems []replayStatsSeedVisibility
	BugUnits        []replayStatsSeedBug
	TelemetryRows   int
	PointRows       int
}

func (r *replayStatsSeedResult) DateRange() (from, to string) {
	if len(r.Days) == 0 {
		return "", ""
	}
	return r.Days[0].Day, r.Days[len(r.Days)-1].Day
}

// seedReplayStats computes deterministic telemetry and traced Bug fix fixture
// rows from the manual clock and writes them in the shapes telemetry.StoreBatch
// and ledger writes produce. It requires a settled Harness with all modules.
func seedReplayStats(t *testing.T, book *Book, cfg replayStatsSeedConfig) *replayStatsSeedResult {
	t.Helper()
	if err := cfg.validate(); err != nil {
		t.Fatalf("perf: invalid replay stats seed config %+v: %v", cfg, err)
	}
	if book == nil || book.H == nil {
		t.Fatal("perf: replay stats seed needs a running Book")
	}
	if len(book.Projects) == 0 {
		t.Fatal("perf: replay stats seed needs at least one project")
	}
	h := book.H
	project := book.Projects[0]
	h.Settle()

	now := h.Clock().Now().UTC()
	days := replayStatsSeedDays(now, cfg.TelemetryDays)
	if len(days) == 0 {
		t.Fatal("perf: replay stats seed has no telemetry days")
	}
	originCreated, originLanded, visibilityCreated, sessionRegistered := replayStatsSeedTimes(now, days)
	sessions := seedEnsureSessions(t, h, project, cfg.Sessions, sessionRegistered)
	projectID, startIssue, startItemID := seedProjectAndItemStart(t, h.DB(), project)

	originPlan := replayStatsSeedOrigin{
		ID:        startItemID,
		Commit:    seedCommit(0x300000),
		CreatedAt: originCreated,
		LandedAt:  originLanded,
		ByID:      sessions[0].ID,
	}
	visibilityPlans := seedBuildVisibilityPlans(t, startItemID+1, sessions, visibilityCreated)
	bugStartID := startItemID + 1 + int64(len(visibilityPlans))
	bugDays := replayStatsBugDays(days, now, cfg.TelemetryDays)
	if len(bugDays) == 0 {
		t.Fatal("perf: replay stats seed has no bug landing days")
	}
	plans := seedBuildBugPlans(t, startIssue, bugStartID, cfg.BugUnits, sessions, bugDays, now,
		replayStatsSeedOrigin{ID: originPlan.ID, Commit: originPlan.Commit})
	for _, plan := range plans {
		h.GitHub().SetIssue(project, fakegithub.Issue{
			Number:    plan.Issue,
			Title:     plan.Title,
			State:     "open",
			Type:      "Bug",
			CreatedAt: plan.IssueCreatedAt,
			UpdatedAt: now,
		})
	}
	ext := testkit.Resolve[external.Service](h)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	err := ext.Refresh(ctx, external.ProjectID(projectID))
	cancel()
	if err != nil {
		t.Fatalf("perf: refreshing project %q for seeded bug issues: %v", project, err)
	}
	h.Settle()

	seedInsertReplayBaseUnits(t, h.DB(), projectID, originPlan, visibilityPlans)
	seedInsertBugLedger(t, h.DB(), projectID, plans)
	seedInsertTelemetry(t, h.DB(), now, days, sessions, plans, cfg)
	if err := dbtx.Write(context.Background(), h.DB(), telemetry.RebuildReplayMinutes); err != nil {
		t.Fatalf("perf: rebuilding replay minutes after seeding telemetry: %v", err)
	}

	sessionNames := make([]string, len(sessions))
	sessionIDs := make([]int64, len(sessions))
	sessionRegisteredAt := make([]time.Time, len(sessions))
	dailySessions := make(map[string]bool, len(sessions))
	for i, s := range sessions {
		dailySessions[s.Name] = seedSessionActive(cfg, i, 0)
		sessionNames[i] = s.Name
		sessionIDs[i] = s.ID
		sessionRegisteredAt[i] = s.RegisteredAt
	}
	visibilities := make([]replayStatsSeedVisibility, len(visibilityPlans))
	for i, v := range visibilityPlans {
		visibilities[i] = replayStatsSeedVisibility{
			ID:        v.ID,
			SessionID: v.SessionID,
			Session:   v.SessionName,
			Title:     v.Title,
			CreatedAt: v.CreatedAt,
		}
	}
	bugs := make([]replayStatsSeedBug, len(plans))
	for i, p := range plans {
		bugs[i] = replayStatsSeedBug{
			ID:             p.ID,
			Issue:          p.Issue,
			Title:          p.Title,
			CreatedAt:      p.CreatedAt,
			IssueCreatedAt: p.IssueCreatedAt,
			LandedAt:       p.LandedAt,
			FixCommit:      p.FixCommit,
			BaseCommit:     p.BaseCommit,
			OriginUnitID:   p.OriginUnitID,
			OriginCommit:   p.OriginCommit,
			StaleLines:     replayStatsTraceLineCount,
			TraceAt:        p.TraceAt,
			LinkID:         p.LinkID,
			LinkRef:        p.LinkRef,
			LandingEventID: p.LandingEventID,
		}
	}
	return &replayStatsSeedResult{
		Config:              cfg,
		Project:             project,
		ProjectID:           projectID,
		Now:                 now,
		WindowStart:         days[0].Start,
		WindowEnd:           now,
		Sessions:            sessionNames,
		SessionIDs:          sessionIDs,
		SessionRegisteredAt: sessionRegisteredAt,
		DailySessions:       dailySessions,
		Days:                days,
		Origin:              originPlan,
		VisibilityItems:     visibilities,
		BugUnits:            bugs,
		TelemetryRows:       cfg.TelemetryDays * cfg.TelemetryPerDay,
		PointRows:           seedPointRowCount(days, sessions, cfg),
	}
}

func replayStatsSeedTimes(now time.Time, days []replayStatsSeedDay) (originCreated, originLanded, visibilityCreated, sessionRegistered time.Time) {
	earliest := now.Add(-replayStatsReplayWindow)
	if len(days) > 0 && days[0].Start.Before(earliest) {
		earliest = days[0].Start
	}
	visibilityCreated = earliest.Add(-time.Hour).UTC()
	originLanded = earliest.Add(-2 * time.Hour).UTC()
	originCreated = earliest.Add(-3 * time.Hour).UTC()
	sessionRegistered = originCreated.Add(-time.Hour).UTC()
	return originCreated, originLanded, visibilityCreated, sessionRegistered
}

type seedSession struct {
	ID           int64
	Name         string
	RegisteredAt time.Time `gorm:"column:registered_at"`
}

func seedEnsureSessions(t *testing.T, h *testkit.Harness, project string, want int, newRegisteredAt time.Time) []seedSession {
	t.Helper()
	rows := seedLoadSessions(t, h.DB())
	if len(rows) > want {
		t.Fatalf("perf: ledger already has %d sessions, want exactly %d", len(rows), want)
	}
	names := make(map[string]bool, len(rows)+want)
	for _, row := range rows {
		names[row.Name] = true
	}
	addedNames := make(map[string]bool)
	added := 0
	for next := 1; len(rows)+added < want; next++ {
		name := fmt.Sprintf("replay-session-%02d", next)
		if names[name] {
			continue
		}
		names[name] = true
		addedNames[name] = true
		h.Session(project, name)
		added++
	}
	if added > 0 {
		h.Settle()
		for _, row := range seedLoadSessions(t, h.DB()) {
			if !addedNames[row.Name] {
				continue
			}
			if err := h.DB().Exec(`UPDATE sessions SET registered_at = ? WHERE id = ?`, newRegisteredAt, row.ID).Error; err != nil {
				t.Fatalf("perf: backdating session %q registration: %v", row.Name, err)
			}
		}
	}
	rows = seedLoadSessions(t, h.DB())
	if len(rows) != want {
		t.Fatalf("perf: registered sessions = %d, want exactly %d", len(rows), want)
	}
	return rows
}

func seedLoadSessions(t *testing.T, db *gorm.DB) []seedSession {
	t.Helper()
	var rows []seedSession
	if err := db.Raw(`SELECT id, name, registered_at FROM sessions ORDER BY id ASC`).Scan(&rows).Error; err != nil {
		t.Fatalf("perf: listing sessions: %v", err)
	}
	return rows
}

func seedProjectAndItemStart(t *testing.T, db *gorm.DB, project string) (projectID int64, startIssue int, startItemID int64) {
	t.Helper()
	if err := db.Raw(`SELECT id FROM projects WHERE name = ?`, project).Scan(&projectID).Error; err != nil {
		t.Fatalf("perf: finding project %q: %v", project, err)
	}
	if projectID == 0 {
		t.Fatalf("perf: project %q has no ID", project)
	}
	var maxIssue int
	if err := db.Raw(`SELECT COALESCE(MAX(issue), 0) FROM items WHERE project_id = ?`, projectID).Scan(&maxIssue).Error; err != nil {
		t.Fatalf("perf: reading max issue of %q: %v", project, err)
	}
	startIssue = maxIssue + 1
	var originsFrom, maxItem, itemSeq int64
	if err := db.Raw(`SELECT COALESCE(seq, 0) FROM ledger_positions WHERE name = ?`, "origins-from").Scan(&originsFrom).Error; err != nil {
		t.Fatalf("perf: reading origins-from position: %v", err)
	}
	if err := db.Raw(`SELECT COALESCE(MAX(id), 0) FROM items`).Scan(&maxItem).Error; err != nil {
		t.Fatalf("perf: reading max item ID: %v", err)
	}
	if err := db.Raw(`SELECT COALESCE(seq, 0) FROM sqlite_sequence WHERE name = 'items'`).Scan(&itemSeq).Error; err != nil {
		t.Fatalf("perf: reading item sequence: %v", err)
	}
	highest := maxItem
	if itemSeq > highest {
		highest = itemSeq
	}
	if originsFrom > highest {
		highest = originsFrom
	}
	return projectID, startIssue, highest + 1
}

func replayStatsSeedDays(now time.Time, count int) []replayStatsSeedDay {
	local := now.In(time.Local)
	year, month, day := local.Date()
	out := make([]replayStatsSeedDay, 0, count)
	for offset := 0; len(out) < count; offset++ {
		startLocal := time.Date(year, month, day-offset, 0, 0, 0, 0, time.Local)
		endLocal := time.Date(year, month, day-offset+1, 0, 0, 0, 0, time.Local)
		end := endLocal
		if end.After(now) {
			end = now
		}
		if !end.After(startLocal) {
			continue
		}
		active := 0
		for h := 0; h < 24; h++ {
			at := startLocal.Add(time.Duration(h)*time.Hour + 30*time.Minute)
			if !at.Before(end) {
				break
			}
			active++
		}
		out = append(out, replayStatsSeedDay{
			Day:          startLocal.Format("2006-01-02"),
			Start:        startLocal.UTC(),
			End:          end.UTC(),
			ActivePoints: active,
		})
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func replayStatsBugDays(days []replayStatsSeedDay, now time.Time, span int) []replayStatsSeedDay {
	local := now.In(time.Local)
	year, month, day := local.Date()
	windowStart := time.Date(year, month, day-(span-1), 0, 0, 0, 0, time.Local).Format("2006-01-02")
	out := make([]replayStatsSeedDay, 0, len(days))
	for _, day := range days {
		if day.Day >= windowStart {
			out = append(out, day)
		}
	}
	return out
}

type replayStatsSeedVisibilityPlan struct {
	ID          int64
	SessionIdx  int
	SessionID   int64
	SessionName string
	Title       string
	CreatedAt   time.Time
}

func seedBuildVisibilityPlans(t *testing.T, startID int64, sessions []seedSession, createdAt time.Time) []replayStatsSeedVisibilityPlan {
	t.Helper()
	plans := make([]replayStatsSeedVisibilityPlan, len(sessions))
	for i, session := range sessions {
		plans[i] = replayStatsSeedVisibilityPlan{
			ID:          startID + int64(i),
			SessionIdx:  i,
			SessionID:   session.ID,
			SessionName: session.Name,
			Title:       fmt.Sprintf("replay visibility %02d", i+1),
			CreatedAt:   createdAt,
		}
	}
	return plans
}

func seedInsertReplayBaseUnits(t *testing.T, db *gorm.DB, projectID int64, origin replayStatsSeedOrigin, visibilities []replayStatsSeedVisibilityPlan) {
	t.Helper()
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(
			`INSERT INTO items (id, project_id, kind, title, issue, branch, owner, assignee)
			 VALUES (?, ?, 'unit', ?, NULL, ?, ?, ?)`,
			origin.ID, projectID, "replay origin baseline", "feature/replay-origin", origin.ByID, origin.ByID,
		).Error; err != nil {
			return fmt.Errorf("inserting replay origin baseline: %w", err)
		}
		events := make([]seedBugEventRow, 0, 2+len(visibilities))
		events = append(events,
			seedBugEventRow{
				ItemID: origin.ID, Position: 1, At: origin.CreatedAt, By: origin.ByID,
				Event: "created", Reason: "seeded replay origin baseline",
			},
			seedBugEventRow{
				ItemID: origin.ID, Position: 2, At: origin.LandedAt, By: origin.ByID,
				Event: "landed", Commit: origin.Commit, Branch: "feature/replay-origin",
			},
		)
		lastID := origin.ID
		for _, visibility := range visibilities {
			if err := tx.Exec(
				`INSERT INTO items (id, project_id, kind, title, issue, branch, owner, assignee)
				 VALUES (?, ?, 'unit', ?, NULL, '', ?, ?)`,
				visibility.ID, projectID, visibility.Title, visibility.SessionID, visibility.SessionID,
			).Error; err != nil {
				return fmt.Errorf("inserting replay visibility item %d: %w", visibility.ID, err)
			}
			events = append(events, seedBugEventRow{
				ItemID: visibility.ID, Position: 1, At: visibility.CreatedAt, By: visibility.SessionID,
				Event: "created", Reason: "seeded replay session visibility",
			})
			if visibility.ID > lastID {
				lastID = visibility.ID
			}
		}
		if err := seedInsertBugEvents(tx, events); err != nil {
			return err
		}
		if err := tx.Exec(
			`UPDATE sqlite_sequence SET seq = CASE WHEN seq < ? THEN ? ELSE seq END WHERE name = 'items'`,
			lastID, lastID,
		).Error; err != nil {
			return fmt.Errorf("updating item sequence for replay base units: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("perf: seeding replay base units: %v", err)
	}
}

type replayStatsSeedBugPlan struct {
	ID             int64
	Issue          int
	Title          string
	OwnerIdx       int
	AssigneeIdx    int
	OwnerID        int64
	AssigneeID     int64
	Branch         string
	LandedAt       time.Time
	CreatedAt      time.Time
	IssueCreatedAt time.Time
	TraceAt        time.Time
	FixCommit      string
	BaseCommit     string
	OriginUnitID   int64
	OriginCommit   string
	LinkRef        string
	LinkID         int64
	LandingEventID int64
}

func seedBuildBugPlans(
	t *testing.T,
	startIssue int,
	startItemID int64,
	count int,
	sessions []seedSession,
	days []replayStatsSeedDay,
	now time.Time,
	baseOrigin replayStatsSeedOrigin,
) []replayStatsSeedBugPlan {
	t.Helper()
	landings := seedBugLandingTimes(days, count)
	plans := make([]replayStatsSeedBugPlan, count)
	for i := 0; i < count; i++ {
		ownerIdx := i % len(sessions)
		assigneeIdx := (i + 1) % len(sessions)
		landed := landings[i]
		created := landed.Add(-4 * time.Hour)
		issueCreated := landed.Add(-24 * time.Hour).UTC().Truncate(time.Second)
		traceAt := landed.Add(time.Minute)
		if !traceAt.Before(now) {
			traceAt = landed
		}
		originID, originCommit := baseOrigin.ID, baseOrigin.Commit
		for j := i - 1; j >= 0; j-- {
			if !plans[j].LandedAt.After(created) {
				originID = plans[j].ID
				originCommit = plans[j].FixCommit
				break
			}
		}
		plans[i] = replayStatsSeedBugPlan{
			ID:             startItemID + int64(i),
			Issue:          startIssue + i,
			Title:          fmt.Sprintf("replay bug fix %03d", i+1),
			OwnerIdx:       ownerIdx,
			AssigneeIdx:    assigneeIdx,
			OwnerID:        sessions[ownerIdx].ID,
			AssigneeID:     sessions[assigneeIdx].ID,
			Branch:         fmt.Sprintf("feature/replay-fix-%03d", i+1),
			LandedAt:       landed,
			CreatedAt:      created,
			IssueCreatedAt: issueCreated,
			TraceAt:        traceAt,
			FixCommit:      seedCommit(0x100000 + i),
			BaseCommit:     seedCommit(0x200000 + i),
			OriginUnitID:   originID,
			OriginCommit:   originCommit,
			LinkRef:        fmt.Sprintf("areplay-%03d", i+1),
		}
	}
	return plans
}

func seedBugLandingTimes(days []replayStatsSeedDay, count int) []time.Time {
	const landingLead = 4 * time.Hour
	landings := make([]time.Time, count)
	for dayIdx := range days {
		indices := make([]int, 0)
		for i := 0; i < count; i++ {
			if i*len(days)/count == dayIdx {
				indices = append(indices, i)
			}
		}
		if len(indices) == 0 {
			continue
		}
		day := days[dayIdx]
		start := day.Start
		span := day.End.Sub(day.Start)
		if span > landingLead {
			start = start.Add(landingLead)
			span -= landingLead
		}
		for slot, bugIdx := range indices {
			at := start.Add(span * time.Duration(slot+1) / time.Duration(len(indices)+1))
			landings[bugIdx] = at.UTC().Truncate(time.Second)
		}
	}
	return landings
}

func seedCommit(n int) string {
	return fmt.Sprintf("%040x", uint64(0xabc000+n))
}

type seedBugEventRow struct {
	ItemID   int64
	Position int
	At       time.Time
	By       int64
	Event    string
	Commit   string
	Base     string
	Branch   string
	Assignee any
	Note     string
	Reason   string
}

func seedInsertBugLedger(t *testing.T, db *gorm.DB, projectID int64, plans []replayStatsSeedBugPlan) {
	t.Helper()
	bugIDs := make([]int64, len(plans))
	for i := range plans {
		bugIDs[i] = plans[i].ID
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		for i := range plans {
			p := &plans[i]
			if p.ID <= 0 {
				return fmt.Errorf("bug unit %d has no positive ID", i)
			}
			if err := tx.Exec(
				`INSERT INTO items (id, project_id, kind, title, issue, branch, owner, assignee)
				 VALUES (?, ?, 'unit', ?, ?, ?, ?, ?)`,
				p.ID, projectID, p.Title, p.Issue, p.Branch, p.OwnerID, p.AssigneeID,
			).Error; err != nil {
				return fmt.Errorf("inserting bug unit %d: %w", p.ID, err)
			}
		}
		if len(plans) > 0 {
			lastID := plans[len(plans)-1].ID
			if err := tx.Exec(
				`UPDATE sqlite_sequence SET seq = CASE WHEN seq < ? THEN ? ELSE seq END WHERE name = 'items'`,
				lastID, lastID,
			).Error; err != nil {
				return fmt.Errorf("updating item sequence: %w", err)
			}
		}

		eventRows := make([]seedBugEventRow, 0, len(plans)*replayStatsBugEventCount)
		for i := range plans {
			p := &plans[i]
			eventRows = append(eventRows,
				seedBugEventRow{
					ItemID: p.ID, Position: 1, At: p.CreatedAt, By: p.OwnerID,
					Event: "created", Reason: "seeded replay bug fix",
				},
				seedBugEventRow{
					ItemID: p.ID, Position: 2, At: p.CreatedAt.Add(30 * time.Minute), By: p.OwnerID,
					Event: "dispatched", Assignee: p.AssigneeID,
				},
				seedBugEventRow{
					ItemID: p.ID, Position: 3, At: p.CreatedAt.Add(time.Hour), By: p.AssigneeID,
					Event: "started", Branch: p.Branch, Reason: "fix the reported defect",
				},
				seedBugEventRow{
					ItemID: p.ID, Position: 4, At: p.CreatedAt.Add(2 * time.Hour), By: p.AssigneeID,
					Event: "submitted", Commit: p.FixCommit, Note: "submitted for review",
				},
				seedBugEventRow{
					ItemID: p.ID, Position: 5, At: p.CreatedAt.Add(3 * time.Hour), By: p.OwnerID,
					Event: "approved",
				},
				seedBugEventRow{
					ItemID: p.ID, Position: 6, At: p.LandedAt, By: p.AssigneeID,
					Event: "landed", Commit: p.FixCommit, Base: p.BaseCommit,
				},
			)
		}
		if err := seedInsertBugEvents(tx, eventRows); err != nil {
			return err
		}

		var idRows []struct {
			ID     int64
			ItemID int64
			Event  string
		}
		if err := tx.Raw(
			`SELECT id, item_id, event FROM events
			 WHERE item_id IN ? AND event IN ('submitted', 'landed') AND deleted_at IS NULL
			 ORDER BY id ASC`,
			bugIDs,
		).Scan(&idRows).Error; err != nil {
			return fmt.Errorf("loading seeded bug event IDs: %w", err)
		}
		submittedIDs := make(map[int64]int64, len(plans))
		landedIDs := make(map[int64]int64, len(plans))
		for _, row := range idRows {
			switch row.Event {
			case "submitted":
				submittedIDs[row.ItemID] = row.ID
			case "landed":
				landedIDs[row.ItemID] = row.ID
			}
		}

		bugByID := make(map[int64]*replayStatsSeedBugPlan, len(plans))
		for i := range plans {
			bugByID[plans[i].ID] = &plans[i]
		}
		for i := range plans {
			p := &plans[i]
			submittedID := submittedIDs[p.ID]
			landedID := landedIDs[p.ID]
			if submittedID == 0 || landedID == 0 {
				return fmt.Errorf("bug unit %d missing submitted (%d) or landed (%d) event", p.ID, submittedID, landedID)
			}
			p.LandingEventID = landedID
			if p.OriginUnitID <= 0 || p.OriginUnitID >= p.ID {
				return fmt.Errorf("bug unit %d origin %d is not earlier than it", p.ID, p.OriginUnitID)
			}
			if origin, ok := bugByID[p.OriginUnitID]; ok {
				if origin.LandedAt.After(p.CreatedAt) {
					return fmt.Errorf("bug unit %d origin unit %d landed at %s after bug creation at %s",
						p.ID, origin.ID, origin.LandedAt, p.CreatedAt)
				}
				if origin.ID != p.OriginUnitID || origin.FixCommit != p.OriginCommit {
					return fmt.Errorf("bug unit %d origin metadata mismatch", p.ID)
				}
			} else {
				var exists int64
				if err := tx.Raw(`SELECT COUNT(*) FROM items WHERE id = ?`, p.OriginUnitID).Scan(&exists).Error; err != nil {
					return fmt.Errorf("checking origin unit %d for %d: %w", p.OriginUnitID, p.ID, err)
				}
				if exists != 1 {
					return fmt.Errorf("bug unit %d origin %d does not exist", p.ID, p.OriginUnitID)
				}
				if p.OriginCommit == "" {
					return fmt.Errorf("bug unit %d has base origin %d without a commit", p.ID, p.OriginUnitID)
				}
			}
			if err := tx.Exec(
				`INSERT INTO defect_origins (item_id, unknown, at, "by") VALUES (?, '', ?, ?)`,
				p.ID, p.CreatedAt.UTC(), p.OwnerID,
			).Error; err != nil {
				return fmt.Errorf("inserting defect origin for %d: %w", p.ID, err)
			}
			if err := tx.Exec(
				`INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`,
				p.ID, p.OriginUnitID,
			).Error; err != nil {
				return fmt.Errorf("inserting defect origin unit for %d: %w", p.ID, err)
			}
			if err := tx.Exec(
				`INSERT INTO origin_traces (event_id, item_id, state, detail, traced_at)
				 VALUES (?, ?, 'ready', '', ?)`,
				landedID, p.ID, p.TraceAt.UTC(),
			).Error; err != nil {
				return fmt.Errorf("inserting origin trace for %d: %w", p.ID, err)
			}
			if err := tx.Exec(
				`INSERT INTO origin_trace_fixes (event_id, fix_commit, state, detail, timeouts, traced_at)
				 VALUES (?, ?, 'ready', '', 0, ?)`,
				landedID, p.FixCommit, p.TraceAt.UTC(),
			).Error; err != nil {
				return fmt.Errorf("inserting origin trace fix for %d: %w", p.ID, err)
			}
			if err := tx.Exec(
				`INSERT INTO origin_trace_lines (event_id, fix_commit, "commit", origin_item_id, lines)
				 VALUES (?, ?, ?, ?, ?)`,
				landedID, p.FixCommit, p.OriginCommit, p.OriginUnitID, replayStatsTraceLineCount,
			).Error; err != nil {
				return fmt.Errorf("inserting origin trace line for %d: %w", p.ID, err)
			}
			for _, eventID := range []int64{submittedID, landedID} {
				if err := tx.Exec(
					`INSERT INTO event_sizes (
						event_id, state, base, base_derived, commits,
						code_files, code_added, code_deleted,
						test_files, test_added, test_deleted,
						docs_files, docs_added, docs_deleted,
						generated_files, generated_added, generated_deleted,
						rules, foreign_item
					) VALUES (?, 'ready', ?, 0, 1, 1, ?, ?, 1, 2, 0, 0, 0, 0, 0, 0, 0, 0, NULL)`,
					eventID, p.BaseCommit, 8+i%5, i%3,
				).Error; err != nil {
					return fmt.Errorf("inserting event size for %d event %d: %w", p.ID, eventID, err)
				}
			}
			var linkID int64
			if err := tx.Raw(
				`INSERT INTO agent_links (project_id, item_id, kind, ref, at, "by")
				 VALUES (?, ?, 'agent', ?, ?, ?) RETURNING id`,
				projectID, p.ID, p.LinkRef, p.CreatedAt.UTC(), p.OwnerID,
			).Scan(&linkID).Error; err != nil {
				return fmt.Errorf("inserting agent link for %d: %w", p.ID, err)
			}
			if linkID == 0 {
				return fmt.Errorf("inserting agent link for %d returned zero ID", p.ID)
			}
			p.LinkID = linkID
		}
		return nil
	})
	if err != nil {
		t.Fatalf("perf: seeding bug fix ledger: %v", err)
	}
}

func seedInsertBugEvents(tx *gorm.DB, rows []seedBugEventRow) error {
	const batchSize = 200
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		var builder strings.Builder
		builder.WriteString(`INSERT INTO events (
			item_id, position, at, "by", event, "commit", base, branch, assignee, note, reason, backfilled
		) VALUES `)
		args := make([]any, 0, len(chunk)*12)
		for i, row := range chunk {
			if i > 0 {
				builder.WriteByte(',')
			}
			builder.WriteString(`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`)
			args = append(args,
				row.ItemID, row.Position, row.At.UTC(), row.By, row.Event,
				row.Commit, row.Base, row.Branch, row.Assignee, row.Note, row.Reason,
			)
		}
		if err := tx.Exec(builder.String(), args...).Error; err != nil {
			return fmt.Errorf("inserting bug events: %w", err)
		}
	}
	return nil
}

const (
	seedAPIErrorAttrs   = `{"duration_ms":400,"model":"claude-sonnet-4","status_code":529}`
	seedCompactionAttrs = `{"duration_ms":100,"pre_tokens":1000,"post_tokens":200,"success":true,"trigger":"auto"}`
	seedSubagentAttrs   = `{"agent_type":"Explore","duration_ms":500}`
	seedActiveUserAttrs = `{"type":"user"}`
	seedActiveCLIAttrs  = `{"type":"cli"}`
)

func seedMix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// seedUUID returns a UUID-shaped string that differs for every session,
// sequence and salt, so no two seeded events share an identifier.
func seedUUID(sessionID, sequence int64, salt uint64) string {
	a := seedMix(seedMix(uint64(sessionID)) ^ uint64(sequence)<<20 ^ salt)
	b := seedMix(a ^ salt)
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		a>>32, (a>>16)&0xffff, a&0xffff, b>>48, b&0xffffffffffff)
}

// seedRequestAttrs returns the attributes of a seeded api_request event: about
// twenty keys and 500 bytes, with identifiers that are unique per event. An
// empty agentID omits the agent_id key.
func seedRequestAttrs(agentID string, sessionID, sequence int64) string {
	agent := ""
	if agentID != "" {
		agent = `"agent_id":` + strconv.Quote(agentID) + `,`
	}
	return fmt.Sprintf(
		`{%s"cache_creation_tokens":100,"cache_read_tokens":200,"duration_ms":150,"input_tokens":300,"model":"claude-sonnet-4","output_tokens":50,`+
			`"request_id":"req_%s","client_request_id":"%s","prompt.id":"%s",`+
			`"organization.id":"2f0c9a1e6d3b4c7e","user.id":"b7e1c4d2a9f03856",`+
			`"terminal.type":"tmux","service.name":"claude-code","service.version":"2.1.42","os.type":"linux",`+
			`"stop_reason":"tool_use","query_source":"repl_main_thread","ttft_ms":812,"cost_usd":0.014}`,
		agent, strings.ReplaceAll(seedUUID(sessionID, sequence, 1), "-", ""),
		seedUUID(sessionID, sequence, 2), seedUUID(sessionID, sequence, 3),
	)
}

// seedToolResultAttrs returns the attributes of a seeded tool_result event:
// about fifteen keys and 400 bytes, with a unique tool_use_id.
func seedToolResultAttrs(success bool, sessionID, sequence int64) string {
	toolName, duration := "Read", 20
	params := fmt.Sprintf(`{"file_path":"/src/m%03d/f%d.go"}`, sequence%200, sequence)
	if !success {
		toolName, duration = "Bash", 30
		params = fmt.Sprintf(`{"command":"go test ./m%03d -run T%d"}`, sequence%200, sequence)
	}
	return fmt.Sprintf(
		`{"duration_ms":%d,"success":%t,"tool_name":"%s","tool_use_id":"toolu_%s","tool_parameters":%s,`+
			`"tool_result_size_bytes":%d,"decision_source":"config","decision_type":"accept","prompt.id":"%s",`+
			`"organization.id":"2f0c9a1e6d3b4c7e","user.id":"b7e1c4d2a9f03856",`+
			`"terminal.type":"tmux","service.name":"claude-code","service.version":"2.1.42","os.type":"linux"}`,
		duration, success, toolName, strings.ReplaceAll(seedUUID(sessionID, sequence, 4), "-", ""),
		strconv.Quote(params), 1200+sequence%4000, seedUUID(sessionID, sequence, 5),
	)
}

func seedTokenUsageAttrs(tokenType string) string {
	return fmt.Sprintf(`{"model":%s,"type":%s}`, strconv.Quote(replayStatsModel), strconv.Quote(tokenType))
}

func seedAttrsHash(attrs string) string {
	sum := sha256.Sum256([]byte(attrs))
	return hex.EncodeToString(sum[:])
}

type seedRequestTokens struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
}

var seedRequestTokenValues = seedRequestTokens{
	Input:         seedRequestInput,
	Output:        seedRequestOutput,
	CacheRead:     seedRequestCacheRead,
	CacheCreation: seedRequestCacheCreation,
}

type seedTokenTotals struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
	Requests      int64
}

func (t *seedTokenTotals) add(token seedRequestTokens, requests int64) {
	t.Input += token.Input
	t.Output += token.Output
	t.CacheRead += token.CacheRead
	t.CacheCreation += token.CacheCreation
	t.Requests += requests
}

type seedToolTotals struct {
	Calls      int64
	Failures   int64
	DurationMS float64
}

type seedDayAccumulator struct {
	FirstAt              time.Time
	LastAt               time.Time
	Requests             int64
	Errors               int64
	ToolCalls            int64
	ToolFailures         int64
	Compactions          int64
	CompactionPreTokens  int64
	CompactionPostTokens int64
	Subagents            int64
	SubagentDurationMS   float64
	ActiveUserSeconds    float64
	ActiveCLISeconds     float64
	Tokens               seedTokenTotals
	Split                map[string]*seedTokenTotals
	LinkTokens           map[int64]*seedTokenTotals
	Tools                map[string]*seedToolTotals
}

func newSeedDayAccumulator() *seedDayAccumulator {
	return &seedDayAccumulator{
		Split:      make(map[string]*seedTokenTotals),
		LinkTokens: make(map[int64]*seedTokenTotals),
		Tools:      make(map[string]*seedToolTotals),
	}
}

func (a *seedDayAccumulator) note(at time.Time) {
	at = at.UTC()
	if a.FirstAt.IsZero() || at.Before(a.FirstAt) {
		a.FirstAt = at
	}
	if a.LastAt.IsZero() || at.After(a.LastAt) {
		a.LastAt = at
	}
}

func (a *seedDayAccumulator) splitTotals(attributed string) *seedTokenTotals {
	totals := a.Split[attributed]
	if totals == nil {
		totals = &seedTokenTotals{}
		a.Split[attributed] = totals
	}
	return totals
}

func (a *seedDayAccumulator) linkTotals(linkID int64) *seedTokenTotals {
	totals := a.LinkTokens[linkID]
	if totals == nil {
		totals = &seedTokenTotals{}
		a.LinkTokens[linkID] = totals
	}
	return totals
}

func (a *seedDayAccumulator) toolTotals(name string) *seedToolTotals {
	totals := a.Tools[name]
	if totals == nil {
		totals = &seedToolTotals{}
		a.Tools[name] = totals
	}
	return totals
}

type seedTelemetryEvent struct {
	RunID         int64
	SessionID     int64
	Name          string
	Sequence      int64
	At            time.Time
	ReceivedAt    time.Time
	Attrs         string
	AgentID       string
	WorkflowRunID string
	Attributed    string
	LinkID        int64
}

type seedTelemetryPoint struct {
	RunID     int64
	SessionID int64
	Metric    string
	StartAt   time.Time
	At        time.Time
	Value     float64
	Attrs     string
	AttrsHash string
}

func seedInsertTelemetry(
	t *testing.T,
	db *gorm.DB,
	now time.Time,
	days []replayStatsSeedDay,
	sessions []seedSession,
	plans []replayStatsSeedBugPlan,
	cfg replayStatsSeedConfig,
) {
	t.Helper()
	sessionLinks := make([][]int64, len(sessions))
	linkRefs := make(map[int64]string, len(plans))
	for _, plan := range plans {
		sessionLinks[plan.OwnerIdx] = append(sessionLinks[plan.OwnerIdx], plan.LinkID)
		linkRefs[plan.LinkID] = plan.LinkRef
	}

	err := db.Transaction(func(tx *gorm.DB) error {
		runIDs := make([]int64, len(sessions))
		for i, s := range sessions {
			if err := tx.Raw(
				`INSERT INTO telemetry_runs (session_id, first_received_at, last_received_at)
				 VALUES (?, ?, ?) RETURNING id`,
				s.ID, now, now,
			).Scan(&runIDs[i]).Error; err != nil {
				return fmt.Errorf("inserting telemetry run for session %d: %w", s.ID, err)
			}
			if runIDs[i] == 0 {
				return fmt.Errorf("inserting telemetry run for session %d returned zero ID", s.ID)
			}
		}

		sequences := make([]int64, len(sessions))
		requestOrdinals := make([]int, len(sessions))
		toolOrdinals := make([]int, len(sessions))
		runFirst := make([]time.Time, len(sessions))
		runLast := make([]time.Time, len(sessions))
		seenAgents := make([]map[string]bool, len(sessions))
		for i := range seenAgents {
			seenAgents[i] = make(map[string]bool)
		}
		noteTime := func(s int, at time.Time) {
			at = at.UTC()
			if runFirst[s].IsZero() || at.Before(runFirst[s]) {
				runFirst[s] = at
			}
			if runLast[s].IsZero() || at.After(runLast[s]) {
				runLast[s] = at
			}
		}

		for dayIdx, day := range days {
			dayEvents := make([]seedTelemetryEvent, 0, cfg.TelemetryPerDay)
			dayPoints := make([]seedTelemetryPoint, 0, seedActivePerDay*(day.ActivePoints+4))
			accs := make([]*seedDayAccumulator, len(sessions))
			for s := range sessions {
				if seedSessionActive(cfg, s, dayIdx) {
					accs[s] = newSeedDayAccumulator()
				}
			}

			for s, session := range sessions {
				acc := accs[s]
				if acc == nil {
					continue
				}
				k := seedEventCount(cfg, s, dayIdx)
				span := day.End.Sub(day.Start)
				linkID := int64(0)
				if len(sessionLinks[s]) > 0 {
					linkID = sessionLinks[s][dayIdx%len(sessionLinks[s])]
				}
				linkRef := linkRefs[linkID]
				unlinkedRef := fmt.Sprintf("aunlinked-%02d", s+1)
				for j := 0; j < k; j++ {
					at := day.Start.Add(span * time.Duration(j+1) / time.Duration(k+1)).UTC()
					acc.note(at)
					noteTime(s, at)
					event := seedTelemetryEvent{
						RunID:      runIDs[s],
						SessionID:  session.ID,
						Sequence:   sequences[s] + 1,
						At:         at,
						ReceivedAt: at,
					}
					sequences[s]++
					switch j % 5 {
					case 0:
						acc.Requests++
						acc.Tokens.add(seedRequestTokenValues, 1)
						order := requestOrdinals[s] % 3
						if linkID != 0 && order == 0 {
							event.Name = "api_request"
							event.Attrs = seedRequestAttrs(linkRef, session.ID, event.Sequence)
							event.AgentID = linkRef
							event.Attributed = "link"
							event.LinkID = linkID
							acc.splitTotals("link").add(seedRequestTokenValues, 1)
							acc.linkTotals(linkID).add(seedRequestTokenValues, 1)
							seenAgents[s][linkRef] = true
						} else if order == 1 || linkID == 0 {
							event.Name = "api_request"
							event.Attrs = seedRequestAttrs("", session.ID, event.Sequence)
							event.Attributed = "overhead"
							acc.splitTotals("overhead").add(seedRequestTokenValues, 1)
						} else {
							event.Name = "api_request"
							event.Attrs = seedRequestAttrs(unlinkedRef, session.ID, event.Sequence)
							event.AgentID = unlinkedRef
							event.Attributed = "unattributed"
							acc.splitTotals("unattributed").add(seedRequestTokenValues, 1)
							seenAgents[s][unlinkedRef] = true
						}
						requestOrdinals[s]++
					case 1:
						success := toolOrdinals[s]%2 == 0
						toolOrdinals[s]++
						event.Name = "tool_result"
						if success {
							event.Attrs = seedToolResultAttrs(true, session.ID, event.Sequence)
							acc.ToolCalls++
							tool := acc.toolTotals("Read")
							tool.Calls++
							tool.DurationMS += 20
						} else {
							event.Attrs = seedToolResultAttrs(false, session.ID, event.Sequence)
							acc.ToolCalls++
							acc.ToolFailures++
							tool := acc.toolTotals("Bash")
							tool.Calls++
							tool.Failures++
							tool.DurationMS += 30
						}
					case 2:
						event.Name = "api_error"
						event.Attrs = seedAPIErrorAttrs
						acc.Errors++
					case 3:
						event.Name = "compaction"
						event.Attrs = seedCompactionAttrs
						acc.Compactions++
						acc.CompactionPreTokens += 1000
						acc.CompactionPostTokens += 200
					case 4:
						event.Name = "subagent_completed"
						event.Attrs = seedSubagentAttrs
						acc.Subagents++
						acc.SubagentDurationMS += 500
					}
					dayEvents = append(dayEvents, event)
				}

				if acc.Tokens.Requests > 0 {
					tokenAt := day.End.Add(-time.Nanosecond).UTC()
					for _, tokenType := range []struct {
						name  string
						value int64
					}{
						{"input", acc.Tokens.Input},
						{"output", acc.Tokens.Output},
						{"cache_read", acc.Tokens.CacheRead},
						{"cache_creation", acc.Tokens.CacheCreation},
					} {
						if tokenType.value == 0 {
							continue
						}
						attrs := seedTokenUsageAttrs(tokenType.name)
						acc.note(tokenAt)
						noteTime(s, tokenAt)
						dayPoints = append(dayPoints, seedTelemetryPoint{
							RunID:     runIDs[s],
							SessionID: session.ID,
							Metric:    "claude_code.token.usage",
							StartAt:   day.Start,
							At:        tokenAt,
							Value:     float64(tokenType.value),
							Attrs:     attrs,
							AttrsHash: seedAttrsHash(attrs),
						})
					}
				}

				for h := 0; h < day.ActivePoints; h++ {
					at := day.Start.Add(time.Duration(h)*time.Hour + 30*time.Minute).UTC()
					attrs := seedActiveUserAttrs
					if h%2 == 0 {
						acc.ActiveUserSeconds += replayStatsActivePointValue
					} else {
						attrs = seedActiveCLIAttrs
						acc.ActiveCLISeconds += replayStatsActivePointValue
					}
					acc.note(at)
					noteTime(s, at)
					dayPoints = append(dayPoints, seedTelemetryPoint{
						RunID:     runIDs[s],
						SessionID: session.ID,
						Metric:    "claude_code.active_time.total",
						StartAt:   at.Add(-time.Minute),
						At:        at,
						Value:     replayStatsActivePointValue,
						Attrs:     attrs,
						AttrsHash: seedAttrsHash(attrs),
					})
				}
			}

			if err := seedInsertTelemetryEvents(tx, dayEvents); err != nil {
				return err
			}
			if err := seedInsertTelemetryPoints(tx, dayPoints); err != nil {
				return err
			}
			if err := seedInsertDailyRows(tx, day, sessions, accs); err != nil {
				return err
			}
		}

		if err := seedAdvanceReplayRawSince(tx, days); err != nil {
			return err
		}

		for s, session := range sessions {
			first, last := runFirst[s], runLast[s]
			if first.IsZero() {
				first = now
			}
			if last.IsZero() {
				last = now
			}
			if err := tx.Exec(
				`UPDATE telemetry_runs SET first_received_at = ?, last_received_at = ? WHERE id = ?`,
				first.UTC(), last.UTC(), runIDs[s],
			).Error; err != nil {
				return fmt.Errorf("updating telemetry run for session %d: %w", session.ID, err)
			}
			if err := tx.Exec(
				`INSERT INTO telemetry_sessions (session_id, last_received_at) VALUES (?, ?)
				 ON CONFLICT (session_id) DO UPDATE SET last_received_at = excluded.last_received_at`,
				session.ID, last.UTC(),
			).Error; err != nil {
				return fmt.Errorf("updating telemetry session %d: %w", session.ID, err)
			}
			agentIDs := make([]string, 0, len(seenAgents[s]))
			for agentID := range seenAgents[s] {
				agentIDs = append(agentIDs, agentID)
			}
			sort.Strings(agentIDs)
			for _, agentID := range agentIDs {
				if err := tx.Exec(
					`INSERT INTO telemetry_agents (run_id, agent_id, parent_agent_id, workflow_run_id)
					 VALUES (?, ?, '', '')`,
					runIDs[s], agentID,
				).Error; err != nil {
					return fmt.Errorf("inserting telemetry agent %q for session %d: %w", agentID, session.ID, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("perf: seeding replay stats telemetry: %v", err)
	}
}

func seedAdvanceReplayRawSince(tx *gorm.DB, days []replayStatsSeedDay) error {
	if len(days) < 2 {
		return nil
	}
	rawSince := days[1].Start.UTC()
	if err := tx.Exec(
		`INSERT INTO telemetry_state (last_cleanup_at, last_retention, cleaned_until)
		 VALUES (?, 0, ?)
		 ON CONFLICT DO UPDATE SET cleaned_until = CASE
		   WHEN telemetry_state.cleaned_until IS NULL OR telemetry_state.cleaned_until < excluded.cleaned_until
		   THEN excluded.cleaned_until ELSE telemetry_state.cleaned_until END`,
		time.Time{}, rawSince,
	).Error; err != nil {
		return fmt.Errorf("advancing replay raw-since watermark to %s: %w", rawSince, err)
	}
	return nil
}

func seedInsertTelemetryEvents(tx *gorm.DB, rows []seedTelemetryEvent) error {
	const batchSize = 500
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		var builder strings.Builder
		builder.WriteString(`INSERT INTO telemetry_events (
			run_id, session_id, name, sequence, at, received_at, attrs, agent_id, workflow_run_id, attributed, link_id
		) VALUES `)
		args := make([]any, 0, len(chunk)*11)
		for i, row := range chunk {
			if i > 0 {
				builder.WriteByte(',')
			}
			builder.WriteString(`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
			args = append(args,
				row.RunID, row.SessionID, row.Name, row.Sequence,
				row.At.UTC(), row.ReceivedAt.UTC(), row.Attrs,
				row.AgentID, row.WorkflowRunID, row.Attributed, row.LinkID,
			)
		}
		if err := tx.Exec(builder.String(), args...).Error; err != nil {
			return fmt.Errorf("inserting telemetry events: %w", err)
		}
	}
	return nil
}

func seedInsertTelemetryPoints(tx *gorm.DB, rows []seedTelemetryPoint) error {
	const batchSize = 500
	for start := 0; start < len(rows); start += batchSize {
		end := start + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[start:end]
		var builder strings.Builder
		builder.WriteString(`INSERT INTO telemetry_points (
			run_id, session_id, metric, start_at, at, value, attrs, attrs_hash
		) VALUES `)
		args := make([]any, 0, len(chunk)*8)
		for i, row := range chunk {
			if i > 0 {
				builder.WriteByte(',')
			}
			builder.WriteString(`(?, ?, ?, ?, ?, ?, ?, ?)`)
			args = append(args,
				row.RunID, row.SessionID, row.Metric, row.StartAt.UTC(),
				row.At.UTC(), row.Value, row.Attrs, row.AttrsHash,
			)
		}
		if err := tx.Exec(builder.String(), args...).Error; err != nil {
			return fmt.Errorf("inserting telemetry points: %w", err)
		}
	}
	return nil
}

func seedInsertDailyRows(tx *gorm.DB, day replayStatsSeedDay, sessions []seedSession, accs []*seedDayAccumulator) error {
	for s, session := range sessions {
		acc := accs[s]
		if acc == nil {
			continue
		}
		first, last := acc.FirstAt, acc.LastAt
		if first.IsZero() {
			first = day.Start
		}
		if last.IsZero() {
			last = day.End
		}
		if err := tx.Exec(
			`INSERT INTO telemetry_daily (
				session_id, day, first_at, last_at,
				starts, active_user_seconds, active_cli_seconds,
				api_requests, api_errors, api_refusals, api_retries_exhausted,
				tool_calls, tool_failures, permission_accepts, permission_rejects,
				lines_added, lines_removed, commits, pull_requests,
				compactions, compaction_pre_tokens, compaction_post_tokens,
				subagents, subagent_duration_ms, prompts, prompt_length
			) VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, 0, 0, ?, ?, 0, 0, 0, 0, 0, 0, ?, ?, ?, ?, ?, 0, 0)`,
			session.ID, day.Day, first.UTC(), last.UTC(),
			acc.ActiveUserSeconds, acc.ActiveCLISeconds,
			acc.Requests, acc.Errors, acc.ToolCalls, acc.ToolFailures,
			acc.Compactions, acc.CompactionPreTokens, acc.CompactionPostTokens,
			acc.Subagents, acc.SubagentDurationMS,
		).Error; err != nil {
			return fmt.Errorf("inserting telemetry daily %s session %d: %w", day.Day, session.ID, err)
		}
		for _, tokenType := range []struct {
			name  string
			value int64
		}{
			{"input", acc.Tokens.Input},
			{"output", acc.Tokens.Output},
			{"cache_read", acc.Tokens.CacheRead},
			{"cache_creation", acc.Tokens.CacheCreation},
		} {
			if tokenType.value == 0 {
				continue
			}
			if err := tx.Exec(
				`INSERT INTO telemetry_daily_tokens (session_id, day, model, "type", tokens)
				 VALUES (?, ?, ?, ?, ?)`,
				session.ID, day.Day, replayStatsModel, tokenType.name, tokenType.value,
			).Error; err != nil {
				return fmt.Errorf("inserting telemetry daily tokens %s session %d: %w", day.Day, session.ID, err)
			}
		}
		toolNames := make([]string, 0, len(acc.Tools))
		for name := range acc.Tools {
			toolNames = append(toolNames, name)
		}
		sort.Strings(toolNames)
		for _, name := range toolNames {
			tool := acc.Tools[name]
			if err := tx.Exec(
				`INSERT INTO telemetry_daily_tools (session_id, day, tool_name, calls, failures, duration_ms)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				session.ID, day.Day, name, tool.Calls, tool.Failures, tool.DurationMS,
			).Error; err != nil {
				return fmt.Errorf("inserting telemetry daily tools %s session %d: %w", day.Day, session.ID, err)
			}
		}
		attributedNames := make([]string, 0, len(acc.Split))
		for attributed := range acc.Split {
			attributedNames = append(attributedNames, attributed)
		}
		sort.Strings(attributedNames)
		for _, attributed := range attributedNames {
			totals := acc.Split[attributed]
			if totals.Requests == 0 {
				continue
			}
			if err := seedInsertTokenRows(tx, "telemetry_daily_split", attributed, session.ID, day.Day, *totals, 0); err != nil {
				return err
			}
		}
		linkIDs := make([]int64, 0, len(acc.LinkTokens))
		for linkID := range acc.LinkTokens {
			linkIDs = append(linkIDs, linkID)
		}
		sort.Slice(linkIDs, func(i, j int) bool { return linkIDs[i] < linkIDs[j] })
		for _, linkID := range linkIDs {
			totals := acc.LinkTokens[linkID]
			if totals.Requests == 0 {
				continue
			}
			if err := seedInsertTokenRows(tx, "telemetry_link_tokens", "", session.ID, day.Day, *totals, linkID); err != nil {
				return err
			}
		}
	}
	return nil
}

func seedInsertTokenRows(tx *gorm.DB, table, attributed string, sessionID int64, day string, totals seedTokenTotals, linkID int64) error {
	type tokenRow struct {
		name     string
		value    int64
		requests int64
	}
	rows := make([]tokenRow, 0, 4)
	if totals.Requests > 0 || totals.Input != 0 {
		rows = append(rows, tokenRow{"input", totals.Input, totals.Requests})
	}
	for _, tokenType := range []struct {
		name  string
		value int64
	}{
		{"output", totals.Output},
		{"cache_read", totals.CacheRead},
		{"cache_creation", totals.CacheCreation},
	} {
		if tokenType.value != 0 {
			rows = append(rows, tokenRow{tokenType.name, tokenType.value, 0})
		}
	}
	for _, row := range rows {
		switch table {
		case "telemetry_daily_split":
			if err := tx.Exec(
				`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				sessionID, day, attributed, row.name, row.value, row.requests,
			).Error; err != nil {
				return fmt.Errorf("inserting telemetry daily split %s session %d: %w", day, sessionID, err)
			}
		case "telemetry_link_tokens":
			if err := tx.Exec(
				`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				linkID, sessionID, day, row.name, row.value, row.requests,
			).Error; err != nil {
				return fmt.Errorf("inserting telemetry link tokens %s session %d: %w", day, sessionID, err)
			}
		default:
			return fmt.Errorf("unknown token table %q", table)
		}
	}
	return nil
}

func replayStatsSeedGet(t *testing.T, rawURL string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("building GET %s: %v", rawURL, err)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil {
		t.Fatalf("reading GET %s: %v", rawURL, readErr)
	}
	if closeErr != nil {
		t.Errorf("closing GET %s: %v", rawURL, closeErr)
	}
	return response.StatusCode, response.Header.Clone(), body
}

func assertReplayStatsSessionsVisible(t *testing.T, book *Book, res *replayStatsSeedResult, from, to time.Time, label string) {
	t.Helper()
	expected := append([]string(nil), res.Sessions...)
	sort.Strings(expected)
	seen := make(map[string]bool, len(expected))
	lastName := ""
	pages := 0
	sessionsAfter := ""
	for {
		pages++
		if pages > 1000 {
			t.Fatalf("perf: replay %s session paging exceeded 1000 pages", label)
		}
		params := url.Values{}
		params.Set("project", res.Project)
		params.Set("from", from.UTC().Format(time.RFC3339Nano))
		params.Set("to", to.UTC().Format(time.RFC3339Nano))
		if sessionsAfter != "" {
			params.Set("sessions_after", sessionsAfter)
		}
		rawURL := book.H.URL() + "/api/v1/replay?" + params.Encode()
		status, _, body := replayStatsSeedGet(t, rawURL)
		if status != http.StatusOK {
			t.Fatalf("perf: GET %s status = %d, want 200: %s", rawURL, status, body)
		}
		var page struct {
			Sessions []struct {
				Session string            `json:"session"`
				Buckets []json.RawMessage `json:"buckets"`
				Days    []json.RawMessage `json:"days"`
			} `json:"sessions"`
			SessionsNext *string `json:"sessions_next"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("perf: decoding replay %s session page %d: %v", label, pages, err)
		}
		if len(page.Sessions) == 0 {
			t.Fatalf("perf: replay %s session page %d is empty", label, pages)
		}
		for _, view := range page.Sessions {
			if seen[view.Session] {
				t.Errorf("perf: replay %s repeats session %q", label, view.Session)
			}
			if lastName != "" && view.Session <= lastName {
				t.Errorf("perf: replay %s sessions are not strictly ordered: %q after %q", label, view.Session, lastName)
			}
			if len(view.Buckets) == 0 || (res.DailySessions[view.Session] && len(view.Days) == 0) {
				t.Errorf("perf: replay %s session %q has %d buckets and %d days, want buckets and, when it has a daily summary, days non-empty",
					label, view.Session, len(view.Buckets), len(view.Days))
			}
			if !res.DailySessions[view.Session] && len(view.Days) != 0 {
				t.Errorf("perf: replay %s session %q has %d days, want none", label, view.Session, len(view.Days))
			}
			seen[view.Session] = true
			lastName = view.Session
		}
		if page.SessionsNext == nil {
			break
		}
		if *page.SessionsNext <= lastName {
			t.Fatalf("perf: replay %s sessions_next = %q, want after %q", label, *page.SessionsNext, lastName)
		}
		sessionsAfter = *page.SessionsNext
	}
	got := make([]string, 0, len(seen))
	for name := range seen {
		got = append(got, name)
	}
	sort.Strings(got)
	if !slices.Equal(got, expected) {
		t.Errorf("perf: replay %s sessions = %v, want all %d seeded sessions %v", label, got, len(expected), expected)
	}
}

func replayStatsValidAgentRef(kind, ref string) bool {
	var prefix string
	switch kind {
	case "workflow":
		prefix = "wf_"
	case "agent":
		prefix = "a"
	default:
		return false
	}
	if len(ref) > 64 || !strings.HasPrefix(ref, prefix) {
		return false
	}
	rest := ref[len(prefix):]
	if rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func seedPointRowCount(days []replayStatsSeedDay, sessions []seedSession, cfg replayStatsSeedConfig) int {
	total := 0
	for dayIdx, day := range days {
		for s := range sessions {
			if seedEventCount(cfg, s, dayIdx) > 0 {
				total += day.ActivePoints + 4
			}
		}
	}
	return total
}

// seedActivePerDay is the number of sessions that emit telemetry on a seeded
// day: sessions are grouped in threes and the groups take turns day by day.
const seedActivePerDay = 3

func seedSessionActive(cfg replayStatsSeedConfig, session, dayIdx int) bool {
	groups := (cfg.Sessions + seedActivePerDay - 1) / seedActivePerDay
	return session/seedActivePerDay == dayIdx%groups
}

func seedActiveCount(cfg replayStatsSeedConfig, dayIdx int) int {
	n := 0
	for s := 0; s < cfg.Sessions; s++ {
		if seedSessionActive(cfg, s, dayIdx) {
			n++
		}
	}
	return n
}

// seedEventCount is the number of raw telemetry events session emits on day
// dayIdx: zero for an idle session, otherwise an even share of the day's total.
func seedEventCount(cfg replayStatsSeedConfig, session, dayIdx int) int {
	if !seedSessionActive(cfg, session, dayIdx) {
		return 0
	}
	active := seedActiveCount(cfg, dayIdx)
	count := cfg.TelemetryPerDay / active
	if session%seedActivePerDay < cfg.TelemetryPerDay%active {
		count++
	}
	return count
}

func seedActiveSessionDays(cfg replayStatsSeedConfig) int {
	n := 0
	for d := 0; d < cfg.TelemetryDays; d++ {
		n += seedActiveCount(cfg, d)
	}
	return n
}

package perf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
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
	replayStatsSmallTelemetryPerDay = 6
	replayStatsSmallBugUnits        = 6

	replayStatsBugEventCount    = 6
	replayStatsTraceLineCount   = 3
	replayStatsActivePointValue = 60.0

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
	case c.TelemetryPerDay < c.Sessions:
		return fmt.Errorf("telemetry per day must be at least the session count %d, got %d", c.Sessions, c.TelemetryPerDay)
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

type replayStatsSeedResult struct {
	Config        replayStatsSeedConfig
	Project       string
	ProjectID     int64
	Now           time.Time
	WindowStart   time.Time
	WindowEnd     time.Time
	Sessions      []string
	SessionIDs    []int64
	Days          []replayStatsSeedDay
	BugUnits      []replayStatsSeedBug
	TelemetryRows int
	PointRows     int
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

	sessions := seedEnsureSessions(t, h, project, cfg.Sessions)
	now := h.Clock().Now().UTC()
	days := replayStatsSeedDays(now, cfg.TelemetryDays)
	if len(days) == 0 {
		t.Fatal("perf: replay stats seed has no telemetry days")
	}
	projectID, startIssue, startItemID := seedProjectAndItemStart(t, h.DB(), project)

	bugDays := replayStatsBugDays(days, now, cfg.TelemetryDays)
	if len(bugDays) == 0 {
		t.Fatal("perf: replay stats seed has no bug landing days")
	}
	plans := seedBuildBugPlans(t, startIssue, startItemID, cfg.BugUnits, sessions, bugDays, now)
	for _, plan := range plans {
		h.GitHub().SetIssue(project, fakegithub.Issue{
			Number:    plan.Issue,
			Title:     plan.Title,
			State:     "open",
			Type:      "Bug",
			CreatedAt: plan.IssueCreatedAt,
			UpdatedAt: plan.IssueCreatedAt,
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

	seedInsertBugLedger(t, h.DB(), projectID, plans)
	seedInsertTelemetry(t, h.DB(), now, days, sessions, plans, cfg)

	sessionNames := make([]string, len(sessions))
	sessionIDs := make([]int64, len(sessions))
	for i, s := range sessions {
		sessionNames[i] = s.Name
		sessionIDs[i] = s.ID
	}
	bugs := make([]replayStatsSeedBug, len(plans))
	for i, p := range plans {
		bugs[i] = replayStatsSeedBug{
			ID:             p.ID,
			Issue:          p.Issue,
			Title:          p.Title,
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
		Config:        cfg,
		Project:       project,
		ProjectID:     projectID,
		Now:           now,
		WindowStart:   days[0].Start,
		WindowEnd:     now,
		Sessions:      sessionNames,
		SessionIDs:    sessionIDs,
		Days:          days,
		BugUnits:      bugs,
		TelemetryRows: cfg.TelemetryDays * cfg.TelemetryPerDay,
		PointRows:     seedPointRowCount(days, sessions, cfg),
	}
}

type seedSession struct {
	ID   int64
	Name string
}

func seedEnsureSessions(t *testing.T, h *testkit.Harness, project string, want int) []seedSession {
	t.Helper()
	rows := seedLoadSessions(t, h.DB())
	if len(rows) > want {
		t.Fatalf("perf: ledger already has %d sessions, want exactly %d", len(rows), want)
	}
	names := make(map[string]bool, len(rows)+want)
	for _, row := range rows {
		names[row.Name] = true
	}
	added := 0
	for next := 1; len(rows)+added < want; next++ {
		name := fmt.Sprintf("replay-session-%02d", next)
		if names[name] {
			continue
		}
		names[name] = true
		h.Session(project, name)
		added++
	}
	if added > 0 {
		h.Settle()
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
	if err := db.Raw(`SELECT id, name FROM sessions ORDER BY id ASC`).Scan(&rows).Error; err != nil {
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
		originIdx := (i + 1) % count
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
			OriginUnitID:   startItemID + int64(originIdx),
			OriginCommit:   seedCommit(0x100000 + originIdx),
			LinkRef:        fmt.Sprintf("replay-agent-%03d", i+1),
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
			origin, ok := bugByID[p.OriginUnitID]
			if !ok {
				return fmt.Errorf("bug unit %d origin %d is not a seeded bug unit", p.ID, p.OriginUnitID)
			}
			if origin.ID == p.ID {
				return fmt.Errorf("bug unit %d names itself as origin", p.ID)
			}
			if origin.ID != p.OriginUnitID || origin.FixCommit != p.OriginCommit {
				return fmt.Errorf("bug unit %d origin metadata mismatch", p.ID)
			}
			if err := tx.Exec(
				`INSERT INTO defect_origins (item_id, unknown, at, "by") VALUES (?, '', ?, ?)`,
				p.ID, p.CreatedAt.UTC(), p.OwnerID,
			).Error; err != nil {
				return fmt.Errorf("inserting defect origin for %d: %w", p.ID, err)
			}
			if err := tx.Exec(
				`INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`,
				p.ID, origin.ID,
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
				landedID, p.FixCommit, origin.FixCommit, origin.ID, replayStatsTraceLineCount,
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
	seedRequestOverheadAttrs = `{"cache_creation_tokens":100,"cache_read_tokens":200,"duration_ms":150,"input_tokens":300,"model":"claude-sonnet-4","output_tokens":50}`
	seedToolSuccessAttrs     = `{"duration_ms":20,"success":true,"tool_name":"Read"}`
	seedToolFailureAttrs     = `{"duration_ms":30,"success":false,"tool_name":"Bash"}`
	seedAPIErrorAttrs        = `{"duration_ms":400,"model":"claude-sonnet-4","status_code":529}`
	seedCompactionAttrs      = `{"duration_ms":100,"pre_tokens":1000,"post_tokens":200,"success":true,"trigger":"auto"}`
	seedSubagentAttrs        = `{"agent_type":"Explore","duration_ms":500}`
	seedActiveUserAttrs      = `{"type":"user"}`
	seedActiveCLIAttrs       = `{"type":"cli"}`
)

func seedRequestLinkAttrs(agentID string) string {
	return fmt.Sprintf(
		`{"agent_id":%s,"cache_creation_tokens":100,"cache_read_tokens":200,"duration_ms":150,"input_tokens":300,"model":"claude-sonnet-4","output_tokens":50}`,
		strconv.Quote(agentID),
	)
}

func seedRequestUnattributedAttrs(agentID string) string {
	return fmt.Sprintf(
		`{"agent_id":%s,"cache_creation_tokens":100,"cache_read_tokens":200,"duration_ms":150,"input_tokens":300,"model":"claude-sonnet-4","output_tokens":50}`,
		strconv.Quote(agentID),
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

		baseEvents := cfg.TelemetryPerDay / len(sessions)
		remEvents := cfg.TelemetryPerDay % len(sessions)
		countFor := func(s int) int {
			if s < remEvents {
				return baseEvents + 1
			}
			return baseEvents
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
			dayPoints := make([]seedTelemetryPoint, 0, len(sessions)*(day.ActivePoints+4))
			accs := make([]*seedDayAccumulator, len(sessions))
			for s := range sessions {
				accs[s] = newSeedDayAccumulator()
			}

			for s, session := range sessions {
				acc := accs[s]
				k := countFor(s)
				span := day.End.Sub(day.Start)
				linkID := int64(0)
				if len(sessionLinks[s]) > 0 {
					linkID = sessionLinks[s][dayIdx%len(sessionLinks[s])]
				}
				linkRef := linkRefs[linkID]
				unlinkedRef := fmt.Sprintf("replay-unlinked-%02d", s+1)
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
							event.Attrs = seedRequestLinkAttrs(linkRef)
							event.AgentID = linkRef
							event.Attributed = "link"
							event.LinkID = linkID
							acc.splitTotals("link").add(seedRequestTokenValues, 1)
							acc.linkTotals(linkID).add(seedRequestTokenValues, 1)
							seenAgents[s][linkRef] = true
						} else if order == 1 || linkID == 0 {
							event.Name = "api_request"
							event.Attrs = seedRequestOverheadAttrs
							event.Attributed = "overhead"
							acc.splitTotals("overhead").add(seedRequestTokenValues, 1)
						} else {
							event.Name = "api_request"
							event.Attrs = seedRequestUnattributedAttrs(unlinkedRef)
							event.AgentID = unlinkedRef
							event.Attributed = "unattributed"
							acc.splitTotals("unattributed").add(seedRequestTokenValues, 1)
							seenAgents[s][unlinkedRef] = true
						}
						requestOrdinals[s]++
					case 1:
						success := toolOrdinals[s]%3 != 2
						toolOrdinals[s]++
						event.Name = "tool_result"
						if success {
							event.Attrs = seedToolSuccessAttrs
							acc.ToolCalls++
							tool := acc.toolTotals("Read")
							tool.Calls++
							tool.DurationMS += 20
						} else {
							event.Attrs = seedToolFailureAttrs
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
	for _, tokenType := range []struct {
		name  string
		value int64
	}{
		{"input", totals.Input},
		{"output", totals.Output},
		{"cache_read", totals.CacheRead},
		{"cache_creation", totals.CacheCreation},
	} {
		if tokenType.value == 0 && totals.Requests == 0 {
			continue
		}
		switch table {
		case "telemetry_daily_split":
			if err := tx.Exec(
				`INSERT INTO telemetry_daily_split (session_id, day, attributed, "type", tokens, requests)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				sessionID, day, attributed, tokenType.name, tokenType.value, totals.Requests,
			).Error; err != nil {
				return fmt.Errorf("inserting telemetry daily split %s session %d: %w", day, sessionID, err)
			}
		case "telemetry_link_tokens":
			if err := tx.Exec(
				`INSERT INTO telemetry_link_tokens (link_id, session_id, day, "type", tokens, requests)
				 VALUES (?, ?, ?, ?, ?, ?)`,
				linkID, sessionID, day, tokenType.name, tokenType.value, totals.Requests,
			).Error; err != nil {
				return fmt.Errorf("inserting telemetry link tokens %s session %d: %w", day, sessionID, err)
			}
		default:
			return fmt.Errorf("unknown token table %q", table)
		}
	}
	return nil
}

func seedPointRowCount(days []replayStatsSeedDay, sessions []seedSession, cfg replayStatsSeedConfig) int {
	perSessionDay := 0
	for _, day := range days {
		perSessionDay += day.ActivePoints
	}
	baseEvents := cfg.TelemetryPerDay / len(sessions)
	remEvents := cfg.TelemetryPerDay % len(sessions)
	tokenPoints := 0
	for s := range sessions {
		count := baseEvents
		if s < remEvents {
			count++
		}
		if count > 0 {
			tokenPoints += 4 * len(days)
		}
	}
	return perSessionDay*len(sessions) + tokenPoints
}

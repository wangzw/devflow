package train

import (
	"context"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func retentionMetadataAppend(t *testing.T, env *cleanupTestEnv, repo string, actor session.SessionID, drafts ...EventDraft) []Event {
	t.Helper()
	events, _, err := env.svc.store.appendEventsWithSession(env.db, repo, "main", drafts, actor)
	if err != nil {
		t.Fatalf("append %d events: %v", len(drafts), err)
	}
	if len(events) != len(drafts) {
		t.Fatalf("appended %d events, want %d", len(events), len(drafts))
	}
	return events
}

func retentionMetadataTarget(t *testing.T, db *gorm.DB, st *store, repo, target string) targetRow {
	t.Helper()
	row, found, err := st.targetByKey(db, repo, target)
	if err != nil || !found {
		t.Fatalf("loading target %s/%s: found=%v err=%v", repo, target, found, err)
	}
	return row
}

func retentionMetadataSegment(t *testing.T, db *gorm.DB, st *store, repo string, id int64) segmentRow {
	t.Helper()
	row, found, err := st.segmentByID(db, repo, id)
	if err != nil || !found {
		t.Fatalf("loading segment %d: found=%v err=%v", id, found, err)
	}
	return row
}

func retentionMetadataEventRows(t *testing.T, db *gorm.DB, repo, target string) []eventRow {
	t.Helper()
	var rows []eventRow
	if err := db.Table("train_events").
		Where("repo = ? AND target = ?", repo, target).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		t.Fatalf("loading event rows for %s/%s: %v", repo, target, err)
	}
	return rows
}

func retentionMetadataAssertEvent(t *testing.T, row eventRow, eventType, branch, head string, segmentSession, actor int64) {
	t.Helper()
	if row.Type != eventType {
		t.Errorf("event %d type = %q, want %q", row.ID, row.Type, eventType)
	}
	if row.SegmentBranch != branch || row.SegmentHead != head {
		t.Errorf("event %d segment columns = (%q, %q), want (%q, %q)",
			row.ID, row.SegmentBranch, row.SegmentHead, branch, head)
	}
	if segmentSession == 0 {
		if row.SegmentSessionID != nil {
			t.Errorf("event %d segment_session_id = %d, want NULL", row.ID, *row.SegmentSessionID)
		}
	} else if row.SegmentSessionID == nil || *row.SegmentSessionID != segmentSession {
		t.Errorf("event %d segment_session_id = %v, want %d", row.ID, row.SegmentSessionID, segmentSession)
	}
	if actor == 0 {
		if row.ActorSessionID != nil {
			t.Errorf("event %d actor_session_id = %d, want NULL", row.ID, *row.ActorSessionID)
		}
	} else if row.ActorSessionID == nil || *row.ActorSessionID != actor {
		t.Errorf("event %d actor_session_id = %v, want %d", row.ID, row.ActorSessionID, actor)
	}
}

// TestRetentionMetadataEventCleanupKeepsInternalColumns checks event retention
// cleanup removes only expired event rows, advances cleaned_event_id, and
// leaves the four internal columns intact on every surviving row.
func TestRetentionMetadataEventCleanupKeepsInternalColumns(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 45 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	now := env.clk.Now()
	oldAt := now.Add(-50 * 24 * time.Hour)
	recentAt := now.Add(-time.Hour)

	passedSession := int64(77)
	passed := cleanupTestSegmentRow(repo, "main", "train/main/retained-passed", "passed", now.Add(-2*time.Hour), nil)
	passed.Head = "head-retained-passed"
	passed.SessionID = &passedSession
	if err := env.svc.store.insertSegment(env.db, &passed); err != nil {
		t.Fatalf("inserting passed segment: %v", err)
	}

	voidedSession := int64(78)
	recentEnded := now.Add(-time.Hour)
	voided := cleanupTestSegmentRow(repo, "main", "train/main/retained-voided", "voided", now.Add(-2*time.Hour), &recentEnded)
	voided.Head = "head-retained-voided"
	voided.SessionID = &voidedSession
	voided.VoidReason = "cancelled"
	voided.VoidReasonDetail = "retention detail"
	voided.VoidedAt = &recentEnded
	if err := env.svc.store.insertSegment(env.db, &voided); err != nil {
		t.Fatalf("inserting voided segment: %v", err)
	}

	oldEvents := retentionMetadataAppend(t, env, repo, session.SessionID(41),
		EventDraft{
			Type: eventTypeSegmentBlocked,
			At:   oldAt,
			Payload: SegmentBlockedPayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     passed.ID,
				BlockedBy:     "branch_protected",
				Detail:        "old rejection",
			},
		},
		EventDraft{
			Type: eventTypeSegmentVoided,
			At:   oldAt.Add(time.Second),
			Payload: SegmentVoidedPayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     voided.ID,
				Branch:        voided.Branch,
				Head:          voided.Head,
				Reason:        "cancelled",
				ReasonDetail:  "retention detail",
				By:            "tester",
				NextBase:      "next",
			},
		},
		EventDraft{
			Type: eventTypeTargetCapacityAvailable,
			At:   oldAt.Add(2 * time.Second),
			Payload: TargetCapacityAvailablePayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				Open:          1,
				Capacity:      2,
			},
		},
	)
	recentEvents := retentionMetadataAppend(t, env, repo, session.SessionID(51),
		EventDraft{
			Type: eventTypeSegmentBlocked,
			At:   recentAt,
			Payload: SegmentBlockedPayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     passed.ID,
				BlockedBy:     "branch_protected",
				Detail:        "recent rejection",
			},
		},
		EventDraft{
			Type: eventTypeSegmentVoided,
			At:   recentAt.Add(time.Second),
			Payload: SegmentVoidedPayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     voided.ID,
				Branch:        voided.Branch,
				Head:          voided.Head,
				Reason:        "cancelled",
				ReasonDetail:  "retention detail",
				By:            "tester",
				NextBase:      "next",
			},
		},
		EventDraft{
			Type: eventTypeTargetCapacityAvailable,
			At:   recentAt.Add(2 * time.Second),
			Payload: TargetCapacityAvailablePayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				Open:          0,
				Capacity:      2,
			},
		},
	)

	before := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if before.CleanedEventID != 0 || before.LastCursor != recentEvents[2].ID {
		t.Fatalf("target before cleanup = cleaned %d cursor %d, want 0/%d",
			before.CleanedEventID, before.LastCursor, recentEvents[2].ID)
	}

	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if stats.segments != 0 || stats.actions != 0 || stats.events != int64(len(oldEvents)) {
		t.Errorf("cleanup stats = %+v, want segments=0 actions=0 events=%d", stats, len(oldEvents))
	}
	cleanupTestRequireCount(t, env.db, "train_segments", "id IN ?", 2, []int64{passed.ID, voided.ID})
	for _, oldEvent := range oldEvents {
		cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 0, oldEvent.ID)
	}
	cleanupTestRequireCount(t, env.db, "train_events", "id IN ?", 3, []int64{recentEvents[0].ID, recentEvents[1].ID, recentEvents[2].ID})

	rows := retentionMetadataEventRows(t, env.db, repo, "main")
	if len(rows) != 3 {
		t.Fatalf("surviving event rows = %d, want 3", len(rows))
	}
	retentionMetadataAssertEvent(t, rows[0], eventTypeSegmentBlocked, passed.Branch, passed.Head, passedSession, 51)
	retentionMetadataAssertEvent(t, rows[1], eventTypeSegmentVoided, voided.Branch, voided.Head, voidedSession, 51)
	retentionMetadataAssertEvent(t, rows[2], eventTypeTargetCapacityAvailable, "", "", 0, 51)

	after := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if after.CleanedEventID != oldEvents[2].ID {
		t.Errorf("cleaned_event_id = %d, want %d", after.CleanedEventID, oldEvents[2].ID)
	}
	if after.LastCursor != before.LastCursor {
		t.Errorf("last_cursor changed across event cleanup: before=%d after=%d", before.LastCursor, after.LastCursor)
	}
	oldest, latest, err := env.svc.store.eventBounds(env.db, repo, "main")
	if err != nil {
		t.Fatalf("eventBounds: %v", err)
	}
	if oldest != oldEvents[2].ID || latest != before.LastCursor {
		t.Errorf("event bounds = %d/%d, want %d/%d", oldest, latest, oldEvents[2].ID, before.LastCursor)
	}
}

// TestRetentionMetadataSegmentCleanupKeepsEventColumns checks segment history
// cleanup removes old segment rows while event rows keep the segment branch,
// head and session columns, including segment_blocked and segment_voided rows.
func TestRetentionMetadataSegmentCleanupKeepsEventColumns(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 90 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	now := env.clk.Now()
	oldEnded := now.Add(-40 * 24 * time.Hour)

	landedSession := int64(88)
	landed := cleanupTestSegmentRow(repo, "main", "train/main/old-landed", "landed", oldEnded.Add(-time.Hour), &oldEnded)
	landed.Head = "head-old-landed"
	landed.SessionID = &landedSession
	landed, _ = cleanupTestSeedSegment(t, env.db, env.svc.store, landed, 0, nil, false)

	voidedSession := int64(89)
	voided := cleanupTestSegmentRow(repo, "main", "train/main/old-voided", "voided", oldEnded.Add(-time.Hour), &oldEnded)
	voided.Head = "head-old-voided"
	voided.SessionID = &voidedSession
	voided.VoidReason = "cancelled"
	voided.VoidReasonDetail = "old detail"
	voided.VoidedAt = &oldEnded
	voided, _ = cleanupTestSeedSegment(t, env.db, env.svc.store, voided, 0, nil, false)

	events := retentionMetadataAppend(t, env, repo, session.SessionID(61),
		EventDraft{
			Type: eventTypeSegmentBlocked,
			At:   oldEnded.Add(time.Minute),
			Payload: SegmentBlockedPayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     landed.ID,
				BlockedBy:     "branch_protected",
				Detail:        "rejected before landing",
			},
		},
		EventDraft{
			Type: eventTypeSegmentVoided,
			At:   oldEnded.Add(2 * time.Minute),
			Payload: SegmentVoidedPayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				SegmentID:     voided.ID,
				Branch:        voided.Branch,
				Head:          voided.Head,
				Reason:        "cancelled",
				ReasonDetail:  "old detail",
				By:            "tester",
				NextBase:      "next",
			},
		},
		EventDraft{
			Type: eventTypeTargetCapacityAvailable,
			At:   oldEnded.Add(3 * time.Minute),
			Payload: TargetCapacityAvailablePayload{
				Target:        "main",
				SchemaVersion: storeEventSchemaVersion,
				Open:          1,
				Capacity:      2,
			},
		},
	)
	before := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")

	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if stats.segments != 2 || stats.actions != 0 || stats.events != 0 {
		t.Errorf("cleanup stats = %+v, want segments=2 actions=0 events=0", stats)
	}
	cleanupTestRequireCount(t, env.db, "train_segments", "id IN ?", 0, []int64{landed.ID, voided.ID})
	cleanupTestRequireCount(t, env.db, "train_events", "id IN ?", 3, []int64{events[0].ID, events[1].ID, events[2].ID})

	rows := retentionMetadataEventRows(t, env.db, repo, "main")
	if len(rows) != 3 {
		t.Fatalf("event rows after segment cleanup = %d, want 3", len(rows))
	}
	retentionMetadataAssertEvent(t, rows[0], eventTypeSegmentBlocked, landed.Branch, landed.Head, landedSession, 61)
	retentionMetadataAssertEvent(t, rows[1], eventTypeSegmentVoided, voided.Branch, voided.Head, voidedSession, 61)
	retentionMetadataAssertEvent(t, rows[2], eventTypeTargetCapacityAvailable, "", "", 0, 61)

	after := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if after.CleanedEventID != before.CleanedEventID || after.LastCursor != before.LastCursor {
		t.Errorf("target cursors changed across segment cleanup: before=%d/%d after=%d/%d",
			before.CleanedEventID, before.LastCursor, after.CleanedEventID, after.LastCursor)
	}
}

// TestRetentionMetadataVoidColumnsSurviveEventCleanup checks void columns stay
// on a voided segment after its segment_voided event is expired and deleted and
// disappear only when segment history cleanup deletes the segment row.
func TestRetentionMetadataVoidColumnsSurviveEventCleanup(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 60 * 24 * time.Hour
		cfg.EventRetention = 30 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	now := env.clk.Now()
	ended := now.Add(-40 * 24 * time.Hour)

	voidedSession := int64(90)
	voided := cleanupTestSegmentRow(repo, "main", "train/main/void-retention", "voided", ended.Add(-2*time.Hour), &ended)
	voided.Head = "head-void-retention"
	voided.SessionID = &voidedSession
	voided.VoidReason = "cancelled"
	voided.VoidReasonDetail = "called by user"
	voided.VoidedAt = &ended
	voided, _ = cleanupTestSeedSegment(t, env.db, env.svc.store, voided, 0, nil, false)
	voidEvent := retentionMetadataAppend(t, env, repo, session.SessionID(71), EventDraft{
		Type: eventTypeSegmentVoided,
		At:   ended,
		Payload: SegmentVoidedPayload{
			Target:        "main",
			SchemaVersion: storeEventSchemaVersion,
			SegmentID:     voided.ID,
			Branch:        voided.Branch,
			Head:          voided.Head,
			Reason:        "cancelled",
			ReasonDetail:  "called by user",
			By:            "tester",
			NextBase:      "next",
		},
	})[0]
	recent := retentionMetadataAppend(t, env, repo, 0, cleanupTestEventDraft(now.Add(-time.Hour), "recent"))[0]

	before := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if before.CleanedEventID != 0 || before.LastCursor != recent.ID {
		t.Fatalf("target before cleanup = cleaned %d cursor %d, want 0/%d",
			before.CleanedEventID, before.LastCursor, recent.ID)
	}

	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("first runRound: %v", err)
	}
	if stats.segments != 0 || stats.events != 1 {
		t.Errorf("first cleanup stats = %+v, want segments=0 events=1", stats)
	}
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 0, voidEvent.ID)
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, recent.ID)

	kept := retentionMetadataSegment(t, env.db, env.svc.store, repo, voided.ID)
	if kept.State != "voided" || kept.VoidReason != "cancelled" || kept.VoidReasonDetail != "called by user" ||
		kept.VoidedAt == nil || !kept.VoidedAt.Equal(ended) {
		t.Errorf("segment void columns after event cleanup = state %q reason %q detail %q at %v, want unchanged",
			kept.State, kept.VoidReason, kept.VoidReasonDetail, kept.VoidedAt)
	}
	afterEvents := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if afterEvents.CleanedEventID != voidEvent.ID {
		t.Errorf("cleaned_event_id after event cleanup = %d, want %d", afterEvents.CleanedEventID, voidEvent.ID)
	}
	if afterEvents.LastCursor != before.LastCursor {
		t.Errorf("last_cursor after event cleanup = %d, want %d", afterEvents.LastCursor, before.LastCursor)
	}

	env.clk.Advance(21 * 24 * time.Hour)
	stats, err = loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("second runRound: %v", err)
	}
	if stats.segments != 1 || stats.events != 0 {
		t.Errorf("second cleanup stats = %+v, want segments=1 events=0", stats)
	}
	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 0, voided.ID)
	cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, recent.ID)
	afterSegments := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if afterSegments.CleanedEventID != afterEvents.CleanedEventID || afterSegments.LastCursor != afterEvents.LastCursor {
		t.Errorf("cursors changed across segment cleanup: before=%d/%d after=%d/%d",
			afterEvents.CleanedEventID, afterEvents.LastCursor, afterSegments.CleanedEventID, afterSegments.LastCursor)
	}
}

// TestRetentionMetadataCursorSemantics checks last_cursor stays fixed and
// cleaned_event_id advances to the deleted events while both event and segment
// cleanup run, and that a second round leaves both unchanged.
func TestRetentionMetadataCursorSemantics(t *testing.T) {
	env := newCleanupTestEnv(t, func(cfg *Config) {
		cfg.HistoryRetention = 30 * 24 * time.Hour
		cfg.EventRetention = 45 * 24 * time.Hour
		cfg.CleanupInterval = time.Hour
	})
	repo := env.svc.repoKey()
	storeTestSeedTarget(t, env.db, env.svc.store, repo, "main")
	now := env.clk.Now()
	oldAt := now.Add(-50 * 24 * time.Hour)
	recentAt := now.Add(-time.Hour)

	oldEnded := now.Add(-40 * 24 * time.Hour)
	oldSegment := cleanupTestSegmentRow(repo, "main", "train/main/cursor-old", "landed", oldEnded.Add(-time.Hour), &oldEnded)
	oldSegment, _ = cleanupTestSeedSegment(t, env.db, env.svc.store, oldSegment, 0, nil, false)

	expired := retentionMetadataAppend(t, env, repo, 0,
		cleanupTestEventDraft(oldAt, "expired-1"),
		cleanupTestEventDraft(oldAt.Add(time.Minute), "expired-2"),
	)
	surviving := retentionMetadataAppend(t, env, repo, 0,
		cleanupTestEventDraft(recentAt, "recent-1"),
		cleanupTestEventDraft(recentAt.Add(time.Minute), "recent-2"),
	)
	before := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if before.CleanedEventID != 0 || before.LastCursor != surviving[1].ID {
		t.Fatalf("target before cleanup = cleaned %d cursor %d, want 0/%d",
			before.CleanedEventID, before.LastCursor, surviving[1].ID)
	}

	loop := newCleanupLoop(env.svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("first runRound: %v", err)
	}
	if stats.segments != 1 || stats.events != 2 {
		t.Errorf("cleanup stats = %+v, want segments=1 events=2", stats)
	}
	cleanupTestRequireCount(t, env.db, "train_segments", "id = ?", 0, oldSegment.ID)
	for _, event := range expired {
		cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 0, event.ID)
	}
	for _, event := range surviving {
		cleanupTestRequireCount(t, env.db, "train_events", "id = ?", 1, event.ID)
	}
	after := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if after.CleanedEventID != expired[1].ID {
		t.Errorf("cleaned_event_id = %d, want %d", after.CleanedEventID, expired[1].ID)
	}
	if after.LastCursor != before.LastCursor {
		t.Errorf("last_cursor = %d, want unchanged %d", after.LastCursor, before.LastCursor)
	}
	oldest, latest, err := env.svc.store.eventBounds(env.db, repo, "main")
	if err != nil {
		t.Fatalf("eventBounds: %v", err)
	}
	if oldest != after.CleanedEventID || latest != after.LastCursor {
		t.Errorf("event bounds = %d/%d, want cleaned %d cursor %d",
			oldest, latest, after.CleanedEventID, after.LastCursor)
	}
	read, err := env.svc.store.eventsAfter(env.db, repo, "main", after.CleanedEventID, 0, 0)
	if err != nil {
		t.Fatalf("eventsAfter: %v", err)
	}
	if len(read) != 2 || read[0].ID != surviving[0].ID || read[1].ID != surviving[1].ID {
		t.Errorf("eventsAfter(cleaned) = %+v, want surviving events %d,%d",
			read, surviving[0].ID, surviving[1].ID)
	}

	stats, err = loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("second runRound: %v", err)
	}
	if stats.segments != 0 || stats.actions != 0 || stats.events != 0 {
		t.Errorf("second cleanup stats = %+v, want no deletions", stats)
	}
	again := retentionMetadataTarget(t, env.db, env.svc.store, repo, "main")
	if again.CleanedEventID != after.CleanedEventID || again.LastCursor != after.LastCursor {
		t.Errorf("cursors changed on repeat cleanup: before=%d/%d after=%d/%d",
			after.CleanedEventID, after.LastCursor, again.CleanedEventID, again.LastCursor)
	}
}

// TestRetentionMetadataUpgradedVoidedSegmentMissingEvent checks a voided
// segment upgraded from 0001 without a surviving segment_voided event keeps
// empty void reason and detail through cleanup until history cleanup removes it.
func TestRetentionMetadataUpgradedVoidedSegmentMissingEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	schema, err := fs.ReadFile(trainMigrations().FS, "sqlite/0001_train_schema.sql")
	if err != nil {
		t.Fatalf("reading 0001_train_schema.sql: %v", err)
	}
	raw, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), slowStatementGormConfig())
	if err != nil {
		t.Fatalf("opening 0001-only database: %v", err)
	}
	mustExec := func(statement string, args ...any) {
		t.Helper()
		if execErr := raw.Exec(statement, args...).Error; execErr != nil {
			t.Fatalf("seeding %q: %v", statement, execErr)
		}
	}
	mustExec(string(schema))
	mustExec(`CREATE TABLE db_migrations (
		module TEXT NOT NULL,
		file TEXT NOT NULL,
		applied_at TIMESTAMP NOT NULL,
		PRIMARY KEY (module, file)
	)`)
	mustExec(`INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)`,
		trainMigrationModuleName, "0001_train_schema.sql", "2026-01-01T00:00:00Z")

	base := cleanupTestBaseTime
	accepted := base.Add(-10 * 24 * time.Hour)
	ended := base.Add(-9 * 24 * time.Hour)
	oldEventAt := base.Add(-40 * 24 * time.Hour)
	mustExec(`INSERT INTO train_targets (repo, target, updated, last_cursor) VALUES (?, ?, ?, ?)`,
		"project:1", "main", base, 1)
	mustExec(`INSERT INTO train_segments
		(id, repo, target, branch, kind, base, head, requested_by, state, accepted_at, ended)
		VALUES (?, ?, ?, ?, 'segment', 'base', 'head', 'tester', 'voided', ?, ?)`,
		1, "project:1", "main", "train/main/legacy-void", accepted, ended)
	mustExec(`INSERT INTO train_events (repo, target, at, type, payload) VALUES (?, ?, ?, ?, ?)`,
		"project:1", "main", oldEventAt, "target_paused", `{"schema_version":1}`)
	sqlDB, err := raw.DB()
	if err != nil {
		t.Fatalf("raw database handle: %v", err)
	}
	if closeErr := sqlDB.Close(); closeErr != nil {
		t.Fatalf("closing 0001-only database: %v", closeErr)
	}

	db, _ := openTrainMigrationsAt(t, path)
	clk := newCleanupTestClock(base)
	cfg := cleanupTestConfig()
	cfg.HistoryRetention = 30 * 24 * time.Hour
	cfg.EventRetention = 30 * 24 * time.Hour
	cfg.CleanupInterval = time.Hour
	svc := cleanupTestService(t, db, clk, nil, cfg, cleanupTestProject(external.ProjectID(1), "acme/app"))
	repo := svc.repoKey()

	upgraded := retentionMetadataSegment(t, db, svc.store, repo, 1)
	if upgraded.State != "voided" || upgraded.VoidReason != "" || upgraded.VoidReasonDetail != "" {
		t.Fatalf("upgraded segment = state %q reason %q detail %q, want voided with empty reason/detail",
			upgraded.State, upgraded.VoidReason, upgraded.VoidReasonDetail)
	}
	if upgraded.VoidedAt == nil || !upgraded.VoidedAt.Equal(ended) {
		t.Fatalf("upgraded segment voided_at = %v, want ended %v", upgraded.VoidedAt, ended)
	}

	loop := newCleanupLoop(svc)
	stats, err := loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("first runRound: %v", err)
	}
	if stats.segments != 0 || stats.events != 1 {
		t.Errorf("first cleanup stats = %+v, want segments=0 events=1", stats)
	}
	kept := retentionMetadataSegment(t, db, svc.store, repo, 1)
	if kept.VoidReason != "" || kept.VoidReasonDetail != "" {
		t.Errorf("segment void reason/detail after event cleanup = %q/%q, want empty",
			kept.VoidReason, kept.VoidReasonDetail)
	}
	if kept.VoidedAt == nil || !kept.VoidedAt.Equal(ended) {
		t.Errorf("segment voided_at after event cleanup = %v, want %v", kept.VoidedAt, ended)
	}
	afterEvents := retentionMetadataTarget(t, db, svc.store, repo, "main")
	if afterEvents.CleanedEventID != 1 || afterEvents.LastCursor != 1 {
		t.Errorf("cursors after event cleanup = cleaned %d cursor %d, want 1/1",
			afterEvents.CleanedEventID, afterEvents.LastCursor)
	}

	clk.Advance(30 * 24 * time.Hour)
	stats, err = loop.runRound(context.Background())
	if err != nil {
		t.Fatalf("second runRound: %v", err)
	}
	if stats.segments != 1 || stats.events != 0 {
		t.Errorf("second cleanup stats = %+v, want segments=1 events=0", stats)
	}
	cleanupTestRequireCount(t, db, "train_segments", "id = ?", 0, 1)
	afterSegments := retentionMetadataTarget(t, db, svc.store, repo, "main")
	if afterSegments.CleanedEventID != 1 || afterSegments.LastCursor != 1 {
		t.Errorf("cursors after segment cleanup = cleaned %d cursor %d, want 1/1",
			afterSegments.CleanedEventID, afterSegments.LastCursor)
	}
}

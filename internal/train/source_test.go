package train

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func sourceTestManager(t *testing.T, db *gorm.DB) (*Manager, *managerTestExternal, *managerTestFactoryHook) {
	t.Helper()
	hook := &managerTestFactoryHook{}
	hook.install(t)
	ext := &managerTestExternal{}
	m, err := NewManager(ManagerOptions{
		DB:       db,
		External: ext,
		Sessions: &managerTestSessions{},
		Clock:    newManagerTestClock(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		ConfigFor: func(project external.Project) (Config, error) {
			return managerTestConfig(project), nil
		},
		ProjectSyncInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return m, ext, hook
}

func requirePlainSourceError(t *testing.T, err error, context string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected an error", context)
	}
	if _, ok := apperr.CodeOf(err); ok {
		t.Errorf("%s: error %v carries an apperr code, want a plain Go error", context, err)
	}
}

func sourceTestSnapshot(t *testing.T, db *gorm.DB) ([]targetRow, []eventRow) {
	t.Helper()
	var targets []targetRow
	if err := db.Table("train_targets").Order("repo ASC, target ASC").Find(&targets).Error; err != nil {
		t.Fatalf("snapshot train_targets: %v", err)
	}
	var events []eventRow
	if err := db.Table("train_events").Order("id ASC").Find(&events).Error; err != nil {
		t.Fatalf("snapshot train_events: %v", err)
	}
	return targets, events
}

func TestSourceEvents(t *testing.T) {
	db := newStoreTestDB(t)
	st := newStore(db)
	m, ext, hook := sourceTestManager(t, db)

	storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
	storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
	storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

	at := storeTestBaseTime
	segASession := int64(77)
	segA := storeTestSegmentRow(storeTestRepoA, "main", "train/main/101")
	segA.Head = "head-101"
	segA.SessionID = &segASession
	if err := st.insertSegment(db, &segA); err != nil {
		t.Fatalf("insert segment A: %v", err)
	}
	segB := storeTestSegmentRow(storeTestRepoB, "main", "train/main/201")
	segB.Head = "head-201"
	if err := st.insertSegment(db, &segB); err != nil {
		t.Fatalf("insert segment B: %v", err)
	}

	expires := at.Add(5 * time.Minute)
	window := submitWindowRow{
		Repo:        storeTestRepoA,
		Target:      "main",
		SessionID:   64,
		Tag:         "batch",
		RequestedBy: "engineer-1",
		Segments:    2,
		State:       string(submitWindowHeld),
		ClaimedAt:   at,
		GrantedAt:   &at,
		ExpiresAt:   &expires,
	}
	if err := db.Create(&window).Error; err != nil {
		t.Fatalf("inserting submit window: %v", err)
	}

	aEvents, cursorA, err := st.appendEventsWithSession(db, storeTestRepoA, "main", []EventDraft{
		{Type: eventTypeTargetPaused, At: at, Payload: map[string]any{"reason": "maintenance", "requested_by": "ops"}},
		{Type: eventTypeSegmentAccepted, At: at.Add(time.Second), Payload: SegmentAcceptedPayload{
			SegmentID: segA.ID, Kind: "segment", Branch: "train/main/101", Base: "base-a", Head: "head-101", RequestedBy: "tester",
		}},
	}, session.SessionID(42))
	if err != nil {
		t.Fatalf("append project A main events: %v", err)
	}
	if len(aEvents) != 2 || cursorA != 2 {
		t.Fatalf("project A main append = %d events cursor=%d, want 2/2", len(aEvents), cursorA)
	}
	bEvents, cursorB, err := st.appendEvents(db, storeTestRepoB, "main", []EventDraft{
		{Type: eventTypeSegmentLanded, At: at.Add(2 * time.Second), Payload: SegmentLandedPayload{
			SegmentID: segB.ID, Base: "base-b", Head: "head-b", LandedAt: at.Add(2 * time.Second),
		}},
	})
	if err != nil {
		t.Fatalf("append project B main event: %v", err)
	}
	if len(bEvents) != 1 || cursorB != 3 {
		t.Fatalf("project B main append = %d events cursor=%d, want 1/3", len(bEvents), cursorB)
	}
	integEvents, _, err := st.appendEventsWithSession(db, storeTestRepoA, "integ", []EventDraft{
		{Type: eventTypeTargetResumed, At: at.Add(3 * time.Second), Payload: map[string]any{"reason": "ready", "requested_by": "ops"}},
	}, session.SessionID(99))
	if err != nil {
		t.Fatalf("append project A integ event: %v", err)
	}
	if len(integEvents) != 1 {
		t.Fatalf("project A integ append = %d events, want 1", len(integEvents))
	}
	windowEvents, windowCursor, err := st.appendEventsWithSession(db, storeTestRepoA, "main", []EventDraft{
		{Type: eventTypeSubmitWindowGranted, At: at.Add(4 * time.Second), Payload: SubmitWindowGrantedPayload{
			Target: "main", SchemaVersion: 1, WindowID: window.ID, Tag: "batch", RequestedBy: "engineer-1",
			NextBase: "base-window", ExpiresAt: expires, Queued: true,
		}},
	}, session.SessionID(44))
	if err != nil {
		t.Fatalf("append project A main window event: %v", err)
	}
	if len(windowEvents) != 1 || windowCursor != 5 {
		t.Fatalf("project A main window append = %d events cursor=%d, want 1/5", len(windowEvents), windowCursor)
	}

	verbatimPayload := `{ "segment_id" : 101, "z": 1,   "note": "keep   spaces", "a": 2 }`
	actorSession := int64(55)
	verbatimRow := eventRow{
		Repo:           storeTestRepoA,
		Target:         "main",
		At:             at.Add(5 * time.Second),
		Type:           eventTypeSegmentBlocked,
		Payload:        verbatimPayload,
		SegmentBranch:  "verbatim-branch",
		SegmentHead:    "verbatim-head",
		ActorSessionID: &actorSession,
	}
	if createErr := db.Table("train_events").Create(&verbatimRow).Error; createErr != nil {
		t.Fatalf("insert verbatim event: %v", createErr)
	}

	wantIDs := []int64{1, 2, 3, 4, windowEvents[0].ID, verbatimRow.ID}
	if got := []int64{aEvents[0].ID, aEvents[1].ID, bEvents[0].ID, integEvents[0].ID, windowEvents[0].ID, verbatimRow.ID}; !reflect.DeepEqual(got, wantIDs) || wantIDs[5] != 6 {
		t.Fatalf("seeded event IDs = %v, want [1 2 3 4 5 6]", got)
	}

	var storedRows []eventRow
	if loadErr := db.Table("train_events").Order("id ASC").Find(&storedRows).Error; loadErr != nil {
		t.Fatalf("loading stored event rows: %v", loadErr)
	}
	storedPayload := make(map[int64]string, len(storedRows))
	for _, row := range storedRows {
		storedPayload[row.ID] = row.Payload
	}

	targetsBefore, eventsBefore := sourceTestSnapshot(t, db)
	got, err := m.SourceEvents(db, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents(0, 10): %v", err)
	}
	if got == nil {
		t.Fatal("SourceEvents returned a nil slice, want a non-nil slice")
	}
	if len(got) != 6 {
		t.Fatalf("SourceEvents returned %d events, want 6", len(got))
	}
	want := []SourceEvent{
		{
			ID: 1, Project: external.ProjectID(1), Target: "main", Type: eventTypeTargetPaused, At: at,
			SegmentID: 0, SegmentBranch: "", SegmentHead: "", SegmentSessionID: 0, ActorSessionID: session.SessionID(42), WindowSessionID: 0,
		},
		{
			ID: 2, Project: external.ProjectID(1), Target: "main", Type: eventTypeSegmentAccepted, At: at.Add(time.Second),
			SegmentID: segA.ID, SegmentBranch: "train/main/101", SegmentHead: "head-101", SegmentSessionID: session.SessionID(77), ActorSessionID: session.SessionID(42), WindowSessionID: 0,
		},
		{
			ID: 3, Project: external.ProjectID(2), Target: "main", Type: eventTypeSegmentLanded, At: at.Add(2 * time.Second),
			SegmentID: segB.ID, SegmentBranch: "train/main/201", SegmentHead: "head-201", SegmentSessionID: 0, ActorSessionID: 0, WindowSessionID: 0,
		},
		{
			ID: 4, Project: external.ProjectID(1), Target: "integ", Type: eventTypeTargetResumed, At: at.Add(3 * time.Second),
			SegmentID: 0, SegmentBranch: "", SegmentHead: "", SegmentSessionID: 0, ActorSessionID: session.SessionID(99), WindowSessionID: 0,
		},
		{
			ID: windowEvents[0].ID, Project: external.ProjectID(1), Target: "main", Type: eventTypeSubmitWindowGranted, At: at.Add(4 * time.Second),
			SegmentID: 0, SegmentBranch: "", SegmentHead: "", SegmentSessionID: 0, ActorSessionID: session.SessionID(44), WindowSessionID: session.SessionID(64),
		},
		{
			ID: verbatimRow.ID, Project: external.ProjectID(1), Target: "main", Type: eventTypeSegmentBlocked, At: at.Add(5 * time.Second),
			SegmentID: 101, SegmentBranch: "verbatim-branch", SegmentHead: "verbatim-head", SegmentSessionID: 0, ActorSessionID: session.SessionID(55), WindowSessionID: 0,
		},
	}
	for i, event := range got {
		expect := want[i]
		if event.ID != expect.ID || event.Project != expect.Project || event.Target != expect.Target ||
			event.Type != expect.Type || !event.At.Equal(expect.At) || event.SegmentID != expect.SegmentID ||
			event.SegmentBranch != expect.SegmentBranch || event.SegmentHead != expect.SegmentHead ||
			event.SegmentSessionID != expect.SegmentSessionID || event.ActorSessionID != expect.ActorSessionID ||
			event.WindowSessionID != expect.WindowSessionID {
			t.Errorf("SourceEvents[%d] = %+v, want %+v", i, event, expect)
		}
		if event.At.Location() != time.UTC {
			t.Errorf("SourceEvents[%d].At location = %v, want UTC", i, event.At.Location())
		}
		if string(event.Payload) != storedPayload[event.ID] {
			t.Errorf("SourceEvents[%d].Payload = %q, want stored %q", i, event.Payload, storedPayload[event.ID])
		}
	}
	if string(got[5].Payload) != verbatimPayload {
		t.Errorf("verbatim payload = %q, want %q", got[5].Payload, verbatimPayload)
	}

	afterTwo, err := m.SourceEvents(db, 2, 10)
	if err != nil {
		t.Fatalf("SourceEvents(2, 10): %v", err)
	}
	if ids := sourceEventIDs(afterTwo); !reflect.DeepEqual(ids, []int64{3, 4, 5, 6}) {
		t.Errorf("SourceEvents(2, 10) ids = %v, want [3 4 5 6]", ids)
	}
	empty, err := m.SourceEvents(db, int64(verbatimRow.ID), 10)
	if err != nil {
		t.Fatalf("SourceEvents(after last, 10): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("SourceEvents(after last) = %#v, want non-nil empty slice", empty)
	}
	limitOne, err := m.SourceEvents(db, 0, 1)
	if err != nil {
		t.Fatalf("SourceEvents(0, 1): %v", err)
	}
	if ids := sourceEventIDs(limitOne); !reflect.DeepEqual(ids, []int64{1}) {
		t.Errorf("SourceEvents(0, 1) ids = %v, want [1]", ids)
	}
	limitSmall, err := m.SourceEvents(db, 1, 2)
	if err != nil {
		t.Fatalf("SourceEvents(1, 2): %v", err)
	}
	if ids := sourceEventIDs(limitSmall); !reflect.DeepEqual(ids, []int64{2, 3}) {
		t.Errorf("SourceEvents(1, 2) ids = %v, want [2 3]", ids)
	}
	limitLarge, err := m.SourceEvents(db, 0, 100)
	if err != nil {
		t.Fatalf("SourceEvents(0, 100): %v", err)
	}
	if ids := sourceEventIDs(limitLarge); !reflect.DeepEqual(ids, wantIDs) {
		t.Errorf("SourceEvents(0, 100) ids = %v, want %v", ids, wantIDs)
	}
	nilTx, err := m.SourceEvents(nil, 0, 10)
	if err != nil {
		t.Fatalf("SourceEvents(nil tx, 0, 10): %v", err)
	}
	if ids := sourceEventIDs(nilTx); !reflect.DeepEqual(ids, wantIDs) {
		t.Errorf("SourceEvents(nil tx, 0, 10) ids = %v, want %v", ids, wantIDs)
	}

	for _, limit := range []int{0, -1} {
		_, err := m.SourceEvents(db, 0, limit)
		requirePlainSourceError(t, err, "SourceEvents with non-positive limit")
	}

	targetsAfter, eventsAfter := sourceTestSnapshot(t, db)
	if !reflect.DeepEqual(targetsBefore, targetsAfter) || !reflect.DeepEqual(eventsBefore, eventsAfter) {
		t.Error("SourceEvents modified train_targets or train_events")
	}

	t.Run("invalid repo", func(t *testing.T) {
		for _, repo := range []string{"", "bad", "project:", "project:0", "project:-1", "project:abc", "project:+1", "project:01"} {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatalf("begin tx for repo %q: %v", repo, tx.Error)
			}
			row := eventRow{
				Repo: repo, Target: "main", At: at.Add(5 * time.Second),
				Type: eventTypeTargetPaused, Payload: `{"schema_version":1}`,
			}
			if err := tx.Table("train_events").Create(&row).Error; err != nil {
				_ = tx.Rollback().Error
				t.Fatalf("insert invalid repo event %q: %v", repo, err)
			}
			_, err := m.SourceEvents(tx, int64(verbatimRow.ID), 10)
			requirePlainSourceError(t, err, "SourceEvents with invalid repo "+repo)
			if err := tx.Rollback().Error; err != nil {
				t.Fatalf("rollback invalid repo %q: %v", repo, err)
			}
		}
	})

	t.Run("invalid payload", func(t *testing.T) {
		for _, payload := range []string{"", "   ", "{", "null", "[]", `{"segment_id":"abc"}`} {
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatalf("begin tx for payload %q: %v", payload, tx.Error)
			}
			row := eventRow{
				Repo: storeTestRepoA, Target: "main", At: at.Add(5 * time.Second),
				Type: eventTypeTargetPaused, Payload: payload,
			}
			if err := tx.Table("train_events").Create(&row).Error; err != nil {
				_ = tx.Rollback().Error
				t.Fatalf("insert invalid payload event %q: %v", payload, err)
			}
			_, err := m.SourceEvents(tx, int64(verbatimRow.ID), 10)
			requirePlainSourceError(t, err, "SourceEvents with invalid payload "+payload)
			if err := tx.Rollback().Error; err != nil {
				t.Fatalf("rollback invalid payload %q: %v", payload, err)
			}
		}
	})

	t.Run("caller transaction", func(t *testing.T) {
		tx := db.Begin()
		if tx.Error != nil {
			t.Fatalf("begin caller tx: %v", tx.Error)
		}
		row := eventRow{
			Repo: storeTestRepoA, Target: "main", At: at.Add(5 * time.Second),
			Type: eventTypeTargetPaused, Payload: `{"reason":"tx"}`,
		}
		if err := tx.Table("train_events").Create(&row).Error; err != nil {
			_ = tx.Rollback().Error
			t.Fatalf("insert event in caller tx: %v", err)
		}
		got, err := m.SourceEvents(tx, int64(verbatimRow.ID), 10)
		if err != nil {
			_ = tx.Rollback().Error
			t.Fatalf("SourceEvents in caller tx: %v", err)
		}
		if len(got) != 1 || got[0].ID != row.ID || got[0].Type != eventTypeTargetPaused || string(got[0].Payload) != `{"reason":"tx"}` {
			_ = tx.Rollback().Error
			t.Fatalf("SourceEvents in caller tx = %+v, want uncommitted event %d", got, row.ID)
		}
		if rollbackErr := tx.Rollback().Error; rollbackErr != nil {
			t.Fatalf("rollback caller tx: %v", rollbackErr)
		}
		visible, err := m.SourceEvents(db, int64(verbatimRow.ID), 10)
		if err != nil {
			t.Fatalf("SourceEvents after rollback: %v", err)
		}
		if len(visible) != 0 {
			t.Errorf("SourceEvents after rollback = %+v, want empty", visible)
		}
	})

	t.Run("internal columns survive segment cleanup", func(t *testing.T) {
		if err := db.Table("train_segments").Where("id = ?", segA.ID).Delete(&segmentRow{}).Error; err != nil {
			t.Fatalf("delete segment A: %v", err)
		}
		got, err := m.SourceEvents(db, 0, 10)
		if err != nil {
			t.Fatalf("SourceEvents after segment delete: %v", err)
		}
		if len(got) != 6 {
			t.Fatalf("SourceEvents after segment delete returned %d events, want 6", len(got))
		}
		segmentEvent := got[1]
		if segmentEvent.ID != 2 || segmentEvent.SegmentID != segA.ID || segmentEvent.SegmentBranch != "train/main/101" ||
			segmentEvent.SegmentHead != "head-101" || segmentEvent.SegmentSessionID != session.SessionID(77) ||
			segmentEvent.ActorSessionID != session.SessionID(42) {
			t.Errorf("segment event after segment delete = %+v", segmentEvent)
		}
		if string(segmentEvent.Payload) != storedPayload[segmentEvent.ID] {
			t.Errorf("segment event payload after segment delete = %q, want %q", segmentEvent.Payload, storedPayload[segmentEvent.ID])
		}
	})

	if m.state != managerStateNew {
		t.Errorf("manager state = %v, want unstarted", m.state)
	}
	if len(m.runtimes) != 0 || len(m.ops) != 0 {
		t.Errorf("manager runtimes/ops = %d/%d, want 0/0", len(m.runtimes), len(m.ops))
	}
	if listCalls, tokenCalls := ext.counts(); listCalls != 0 || tokenCalls != 0 {
		t.Errorf("external calls = %d list/%d token, want 0/0", listCalls, tokenCalls)
	}
	if configs := hook.snapshot(); len(configs) != 0 {
		t.Errorf("GitHub factory calls = %d, want 0", len(configs))
	}
}

func sourceEventIDs(events []SourceEvent) []int64 {
	ids := make([]int64, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	return ids
}

func TestSourceBounds(t *testing.T) {
	t.Run("empty database", func(t *testing.T) {
		db := newStoreTestDB(t)
		m, _, _ := sourceTestManager(t, db)
		targetsBefore, eventsBefore := sourceTestSnapshot(t, db)
		oldest, latest, err := m.SourceBounds(db)
		if err != nil {
			t.Fatalf("SourceBounds(empty): %v", err)
		}
		if oldest != 1 || latest != 0 {
			t.Errorf("SourceBounds(empty) = %d/%d, want 1/0", oldest, latest)
		}
		nilOldest, nilLatest, err := m.SourceBounds(nil)
		if err != nil {
			t.Fatalf("SourceBounds(nil): %v", err)
		}
		if nilOldest != 1 || nilLatest != 0 {
			t.Errorf("SourceBounds(nil) = %d/%d, want 1/0", nilOldest, nilLatest)
		}
		targetsAfter, eventsAfter := sourceTestSnapshot(t, db)
		if !reflect.DeepEqual(targetsBefore, targetsAfter) || !reflect.DeepEqual(eventsBefore, eventsAfter) {
			t.Error("SourceBounds modified train_targets or train_events")
		}
	})

	t.Run("targets without events", func(t *testing.T) {
		db := newStoreTestDB(t)
		st := newStore(db)
		m, _, _ := sourceTestManager(t, db)
		storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
		storeTestSeedTarget(t, db, st, storeTestRepoB, "main")
		targetsBefore, eventsBefore := sourceTestSnapshot(t, db)
		oldest, latest, err := m.SourceBounds(db)
		if err != nil {
			t.Fatalf("SourceBounds(targets without events): %v", err)
		}
		if oldest != 1 || latest != 0 {
			t.Errorf("SourceBounds(targets without events) = %d/%d, want 1/0", oldest, latest)
		}
		targetsAfter, eventsAfter := sourceTestSnapshot(t, db)
		if !reflect.DeepEqual(targetsBefore, targetsAfter) || !reflect.DeepEqual(eventsBefore, eventsAfter) {
			t.Error("SourceBounds modified train_targets or train_events")
		}
	})

	t.Run("multiple projects and cleanup", func(t *testing.T) {
		db := newStoreTestDB(t)
		st := newStore(db)
		m, _, _ := sourceTestManager(t, db)
		storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
		storeTestSeedTarget(t, db, st, storeTestRepoA, "integ")
		storeTestSeedTarget(t, db, st, storeTestRepoB, "main")

		storeTestAppend(t, db, st, storeTestRepoA, "main",
			EventDraft{Type: eventTypeTargetPaused, At: storeTestBaseTime, Payload: map[string]any{"reason": "a1"}},
			EventDraft{Type: eventTypeTargetResumed, At: storeTestBaseTime.Add(time.Second), Payload: map[string]any{"reason": "a2"}},
		)
		storeTestAppend(t, db, st, storeTestRepoB, "main",
			EventDraft{Type: eventTypeTargetPaused, At: storeTestBaseTime.Add(2 * time.Second), Payload: map[string]any{"reason": "b1"}},
		)
		storeTestAppend(t, db, st, storeTestRepoA, "main",
			EventDraft{Type: eventTypeTargetPaused, At: storeTestBaseTime.Add(3 * time.Second), Payload: map[string]any{"reason": "a3"}},
		)

		checkBounds := func(name string, wantOldest, wantLatest int64) {
			t.Helper()
			targetsBefore, eventsBefore := sourceTestSnapshot(t, db)
			oldest, latest, err := m.SourceBounds(db)
			if err != nil {
				t.Fatalf("SourceBounds(%s): %v", name, err)
			}
			if oldest != wantOldest || latest != wantLatest {
				t.Errorf("SourceBounds(%s) = %d/%d, want %d/%d", name, oldest, latest, wantOldest, wantLatest)
			}
			targetsAfter, eventsAfter := sourceTestSnapshot(t, db)
			if !reflect.DeepEqual(targetsBefore, targetsAfter) || !reflect.DeepEqual(eventsBefore, eventsAfter) {
				t.Errorf("SourceBounds(%s) modified train_targets or train_events", name)
			}
		}

		checkBounds("all targets", 1, 4)

		if err := st.deleteEventsThrough(db, storeTestRepoA, "main", 2); err != nil {
			t.Fatalf("delete early project A main events: %v", err)
		}
		checkBounds("partial cleanup", 3, 4)

		if err := st.deleteEventsThrough(db, storeTestRepoA, "main", 4); err != nil {
			t.Fatalf("delete remaining project A main events: %v", err)
		}
		// Only project B's event 3 remains, while project A's last_cursor stays 4.
		checkBounds("remaining lower event id", 3, 4)

		if err := st.deleteEventsForTarget(db, storeTestRepoB, "main"); err != nil {
			t.Fatalf("delete project B main events: %v", err)
		}
		checkBounds("all events cleaned", 5, 4)
	})

	t.Run("same transaction as source events", func(t *testing.T) {
		db := newStoreTestDB(t)
		st := newStore(db)
		m, _, _ := sourceTestManager(t, db)
		storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
		storeTestAppend(t, db, st, storeTestRepoA, "main",
			EventDraft{Type: eventTypeTargetPaused, At: storeTestBaseTime, Payload: map[string]any{"reason": "one"}},
			EventDraft{Type: eventTypeTargetResumed, At: storeTestBaseTime.Add(time.Second), Payload: map[string]any{"reason": "two"}},
		)

		tx := db.Begin()
		if tx.Error != nil {
			t.Fatalf("begin caller tx: %v", tx.Error)
		}
		row := eventRow{
			Repo: storeTestRepoA, Target: "main", At: storeTestBaseTime.Add(2 * time.Second),
			Type: eventTypeTargetPaused, Payload: `{"reason":"three"}`,
		}
		if err := tx.Table("train_events").Create(&row).Error; err != nil {
			_ = tx.Rollback().Error
			t.Fatalf("insert event in caller tx: %v", err)
		}
		if err := tx.Table("train_targets").
			Where("repo = ? AND target = ?", storeTestRepoA, "main").
			UpdateColumn("last_cursor", row.ID).Error; err != nil {
			_ = tx.Rollback().Error
			t.Fatalf("update last_cursor in caller tx: %v", err)
		}
		oldest, latest, err := m.SourceBounds(tx)
		if err != nil {
			_ = tx.Rollback().Error
			t.Fatalf("SourceBounds(tx): %v", err)
		}
		if oldest != 1 || latest != row.ID {
			_ = tx.Rollback().Error
			t.Fatalf("SourceBounds(tx) = %d/%d, want 1/%d", oldest, latest, row.ID)
		}
		events, err := m.SourceEvents(tx, oldest-1, 10)
		if err != nil {
			_ = tx.Rollback().Error
			t.Fatalf("SourceEvents(tx): %v", err)
		}
		if ids := sourceEventIDs(events); !reflect.DeepEqual(ids, []int64{1, 2, row.ID}) {
			_ = tx.Rollback().Error
			t.Fatalf("SourceEvents(tx) ids = %v, want [1 2 %d]", ids, row.ID)
		}
		if rollbackErr := tx.Rollback().Error; rollbackErr != nil {
			t.Fatalf("rollback caller tx: %v", rollbackErr)
		}

		oldest, latest, err = m.SourceBounds(db)
		if err != nil {
			t.Fatalf("SourceBounds after rollback: %v", err)
		}
		if oldest != 1 || latest != 2 {
			t.Errorf("SourceBounds after rollback = %d/%d, want 1/2", oldest, latest)
		}
		events, err = m.SourceEvents(db, 0, 10)
		if err != nil {
			t.Fatalf("SourceEvents after rollback: %v", err)
		}
		if ids := sourceEventIDs(events); !reflect.DeepEqual(ids, []int64{1, 2}) {
			t.Errorf("SourceEvents after rollback ids = %v, want [1 2]", ids)
		}
	})

	t.Run("calls do not modify tables", func(t *testing.T) {
		db := newStoreTestDB(t)
		st := newStore(db)
		m, _, _ := sourceTestManager(t, db)
		storeTestSeedTarget(t, db, st, storeTestRepoA, "main")
		storeTestAppend(t, db, st, storeTestRepoA, "main",
			EventDraft{Type: eventTypeTargetPaused, At: storeTestBaseTime, Payload: map[string]any{"reason": "one"}},
		)
		var beforeEvents, beforeTargets int64
		if err := db.Raw("SELECT COUNT(*) FROM train_events").Row().Scan(&beforeEvents); err != nil {
			t.Fatalf("count events: %v", err)
		}
		if err := db.Raw("SELECT COUNT(*) FROM train_targets").Row().Scan(&beforeTargets); err != nil {
			t.Fatalf("count targets: %v", err)
		}
		for i := 0; i < 3; i++ {
			if _, _, err := m.SourceBounds(db); err != nil {
				t.Fatalf("SourceBounds: %v", err)
			}
			if _, err := m.SourceEvents(db, 0, 10); err != nil {
				t.Fatalf("SourceEvents: %v", err)
			}
		}
		var afterEvents, afterTargets int64
		if err := db.Raw("SELECT COUNT(*) FROM train_events").Row().Scan(&afterEvents); err != nil {
			t.Fatalf("count events after: %v", err)
		}
		if err := db.Raw("SELECT COUNT(*) FROM train_targets").Row().Scan(&afterTargets); err != nil {
			t.Fatalf("count targets after: %v", err)
		}
		if beforeEvents != afterEvents || beforeTargets != afterTargets {
			t.Errorf("table counts changed: events %d->%d targets %d->%d", beforeEvents, afterEvents, beforeTargets, afterTargets)
		}
	})
}

// TestSourceEventsInterfaceFreeze freezes the I-08 ManagerService method set and the source and read shape structs.
func TestSourceEventsInterfaceFreeze(t *testing.T) {
	t.Run("ManagerService method set", func(t *testing.T) {
		typ := reflect.TypeOf((*ManagerService)(nil)).Elem()
		if typ.Kind() != reflect.Interface {
			t.Fatalf("ManagerService kind = %v, want interface", typ.Kind())
		}
		want := map[string]reflect.Type{
			"Start":        reflect.TypeOf((func(context.Context) error)(nil)),
			"Stop":         reflect.TypeOf((func(context.Context) error)(nil)),
			"Resolve":      reflect.TypeOf((func(context.Context, string) (*Service, error))(nil)),
			"SourceEvents": reflect.TypeOf((func(*gorm.DB, int64, int) ([]SourceEvent, error))(nil)),
			"SourceBounds": reflect.TypeOf((func(*gorm.DB) (int64, int64, error))(nil)),
			"Subscribe":    reflect.TypeOf((func() <-chan struct{})(nil)),
		}
		if typ.NumMethod() != len(want) {
			t.Errorf("ManagerService method count = %d, want %d", typ.NumMethod(), len(want))
		}
		for name, wantType := range want {
			method, ok := typ.MethodByName(name)
			if !ok {
				t.Errorf("ManagerService lacks method %s", name)
				continue
			}
			if method.Type != wantType {
				t.Errorf("ManagerService.%s type = %v, want %v", name, method.Type, wantType)
			}
		}
		var _ ManagerService = (*Manager)(nil)
	})

	t.Run("SourceEvent fields", func(t *testing.T) {
		assertFrozenStructFields(t, "SourceEvent", reflect.TypeOf(SourceEvent{}), []frozenStructField{
			{"ID", reflect.TypeOf(int64(0)), ""},
			{"Project", reflect.TypeOf(external.ProjectID(0)), ""},
			{"Target", reflect.TypeOf(""), ""},
			{"Type", reflect.TypeOf(""), ""},
			{"At", reflect.TypeOf(time.Time{}), ""},
			{"Payload", reflect.TypeOf(json.RawMessage(nil)), ""},
			{"SegmentID", reflect.TypeOf(int64(0)), ""},
			{"SegmentBranch", reflect.TypeOf(""), ""},
			{"SegmentHead", reflect.TypeOf(""), ""},
			{"SegmentSessionID", reflect.TypeOf(session.SessionID(0)), ""},
			{"ActorSessionID", reflect.TypeOf(session.SessionID(0)), ""},
			{"WindowSessionID", reflect.TypeOf(session.SessionID(0)), ""},
		})
	})

	t.Run("EventsQuery fields", func(t *testing.T) {
		assertFrozenStructFields(t, "EventsQuery", reflect.TypeOf(EventsQuery{}), []frozenStructField{
			{"Target", reflect.TypeOf(""), ""},
			{"Since", reflect.TypeOf((*int64)(nil)), ""},
			{"Wait", reflect.TypeOf(time.Duration(0)), ""},
			{"Limit", reflect.TypeOf(int(0)), ""},
			{"Until", reflect.TypeOf((*int64)(nil)), ""},
		})
	})

	t.Run("EventsPage fields", func(t *testing.T) {
		assertFrozenStructFields(t, "EventsPage", reflect.TypeOf(EventsPage{}), []frozenStructField{
			{"Events", reflect.TypeOf([]Event(nil)), ""},
			{"NextCursor", reflect.TypeOf(int64(0)), ""},
			{"HasMore", reflect.TypeOf(false), ""},
		})
	})
}

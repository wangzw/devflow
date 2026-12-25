package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

func wtSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal("subscriber channel has no signal")
	}
}

func wtNoSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
		t.Fatal("subscriber channel unexpectedly signaled")
	default:
	}
}

// TestChangesRoundTrip checks Changes returns stored changes with sequence, scope, and data.
func TestChangesRoundTrip(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	architect := e.session("architect-a")
	engineer := e.session("engineer-1")
	item := e.item(KindUnit, 0, "unit")
	at := e.f.clock.Now()

	created := e.event("architect-a", newEvent{Item: item, Event: EventCreated})
	dispatched := e.event("", newEvent{Item: item, Event: EventDispatched, Assignee: engineer})
	if err := e.f.svc.write(t.Context(), at, func(w *writer) error {
		return w.note(Change{Project: e.project, Kind: "pending-raised", Ref: 42})
	}); err != nil {
		t.Fatalf("writing pending-raised change: %v", err)
	}
	if err := e.f.svc.write(t.Context(), at, func(w *writer) error {
		return w.note(Change{Project: e.project, Item: item, Kind: ChangeChildrenEnded})
	}); err != nil {
		t.Fatalf("writing children-ended change: %v", err)
	}

	changes := e.changes(0, 0)
	if len(changes) != 4 {
		t.Fatalf("change count = %d, want 4", len(changes))
	}
	for i, c := range changes {
		if c.Seq != int64(i+1) {
			t.Fatalf("change %d seq = %d, want %d", i, c.Seq, i+1)
		}
		if !c.At.Equal(at) {
			t.Fatalf("change %d at = %v, want %v", i, c.At, at)
		}
	}

	first := changes[0]
	if first.Kind != ChangeEvent || first.Project != e.project || first.Item != item ||
		first.Ref != int64(created) || first.By != architect {
		t.Fatalf("first change = %+v, want event for item %d ref %d by %d", first, item, created, architect)
	}
	var firstData EventData
	if err := json.Unmarshal(first.Data, &firstData); err != nil {
		t.Fatalf("decoding first change data: %v", err)
	}
	if firstData.Event != EventCreated || firstData.Backfilled {
		t.Fatalf("first change data = %+v, want created and not backfilled", firstData)
	}

	second := changes[1]
	if second.Kind != ChangeEvent || second.Item != item || second.Ref != int64(dispatched) || second.By != 0 {
		t.Fatalf("second change = %+v, want event for item %d ref %d by service", second, item, dispatched)
	}
	var secondData EventData
	if err := json.Unmarshal(second.Data, &secondData); err != nil {
		t.Fatalf("decoding second change data: %v", err)
	}
	if secondData.Event != EventDispatched || secondData.Backfilled {
		t.Fatalf("second change data = %+v, want dispatched and not backfilled", secondData)
	}

	third := changes[2]
	if third.Kind != "pending-raised" || third.Project != e.project || third.Item != 0 || third.Ref != 42 || third.By != 0 || len(third.Data) != 0 {
		t.Fatalf("third change = %+v, want pending-raised for ref 42 with no item and data", third)
	}

	fourth := changes[3]
	if fourth.Kind != ChangeChildrenEnded || fourth.Project != e.project || fourth.Item != item || fourth.Ref != 0 || fourth.By != 0 || len(fourth.Data) != 0 {
		t.Fatalf("fourth change = %+v, want children-ended for item %d with no ref and data", fourth, item)
	}

	limited := e.changes(0, 2)
	if len(limited) != 2 || limited[0].Seq != 1 || limited[1].Seq != 2 {
		t.Fatalf("changes after 0 with limit 2 = %+v, want seq 1 and 2", limited)
	}
	rest := e.changes(2, 0)
	if len(rest) != 2 || rest[0].Seq != 3 || rest[1].Seq != 4 {
		t.Fatalf("changes after 2 with limit 0 = %+v, want seq 3 and 4", rest)
	}
	negativeLimit := e.changes(2, -1)
	if len(negativeLimit) != 2 || negativeLimit[0].Seq != 3 || negativeLimit[1].Seq != 4 {
		t.Fatalf("changes after 2 with negative limit = %+v, want seq 3 and 4", negativeLimit)
	}
	largeLimit := e.changes(0, 100)
	if len(largeLimit) != 4 {
		t.Fatalf("changes with large limit = %d, want 4", len(largeLimit))
	}
	if none := e.changes(100, 0); len(none) != 0 {
		t.Fatalf("changes after the end = %+v, want none", none)
	}
	if seq := e.lastSeq(); seq != 4 {
		t.Fatalf("last sequence = %d, want 4", seq)
	}
}

// TestChangesLastSeqEmpty checks an empty ledger has last sequence zero and no changes.
func TestChangesLastSeqEmpty(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	if seq := e.lastSeq(); seq != 0 {
		t.Fatalf("last sequence on empty ledger = %d, want 0", seq)
	}
	if changes := e.changes(0, 0); len(changes) != 0 {
		t.Fatalf("changes on empty ledger = %+v, want none", changes)
	}
}

// TestChangesSubscribe checks subscribers receive one signal per commit without blocking writes.
func TestChangesSubscribe(t *testing.T) {
	t.Parallel()
	e := wtNewEnv(t)
	item := e.item(KindUnit, 0, "unit")
	ch1 := e.f.svc.Subscribe()
	ch2 := e.f.svc.Subscribe()
	if ch1 == ch2 {
		t.Fatal("Subscribe returned the same channel twice")
	}
	if cap(ch1) != 1 || cap(ch2) != 1 {
		t.Fatalf("subscriber capacities = %d and %d, want 1", cap(ch1), cap(ch2))
	}
	wtNoSignal(t, ch1)
	wtNoSignal(t, ch2)

	writeEvent := func(event Event, note string) {
		t.Helper()
		err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
			_, err := w.addEvent(newEvent{Item: item, Event: event, Note: note})
			return err
		})
		if err != nil {
			t.Fatalf("write event %s: %v", event, err)
		}
	}

	writeEvent(EventCreated, "")
	wtSignal(t, ch1)
	wtSignal(t, ch2)

	done := make(chan error, 1)
	go func() {
		done <- e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
			_, err := w.addEvent(newEvent{Item: item, Event: EventReplanned, Note: "full channels"})
			return err
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write with full subscriber channels: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write blocked while subscribers were not reading")
	}
	wtSignal(t, ch1)
	wtSignal(t, ch2)

	writeEvent(EventApproved, "")
	wtSignal(t, ch1)
	wtSignal(t, ch2)

	ch3 := e.f.svc.Subscribe()
	if ch3 == ch1 || ch3 == ch2 {
		t.Fatal("Subscribe reused an existing channel")
	}
	wtNoSignal(t, ch3)
	writeEvent(EventCompleted, "")
	wtSignal(t, ch1)
	wtSignal(t, ch2)
	wtSignal(t, ch3)

	if err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		return w.touch(item)
	}); err != nil {
		t.Fatalf("write without changes: %v", err)
	}
	wtNoSignal(t, ch1)
	wtNoSignal(t, ch2)
	wtNoSignal(t, ch3)

	boom := errors.New("boom")
	err := e.f.svc.write(t.Context(), e.f.clock.Now(), func(w *writer) error {
		if _, err := w.addEvent(newEvent{Item: item, Event: EventReturned, Note: "undo"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("failing write error = %v, want %v", err, boom)
	}
	wtNoSignal(t, ch1)
	wtNoSignal(t, ch2)
	wtNoSignal(t, ch3)
}

type changeTableColumn struct {
	Name       string         `gorm:"column:name"`
	Type       string         `gorm:"column:type"`
	NotNull    int            `gorm:"column:notnull"`
	DefaultVal sql.NullString `gorm:"column:dflt_value"`
	PK         int            `gorm:"column:pk"`
}

type changeForeignKey struct {
	Table    string `gorm:"column:table"`
	From     string `gorm:"column:from"`
	To       string `gorm:"column:to"`
	OnDelete string `gorm:"column:on_delete"`
}

func changeTestMust(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func changeTestColumns(t *testing.T, db *gorm.DB) []changeTableColumn {
	t.Helper()
	var columns []changeTableColumn
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA table_info("event_changes")`).Scan(&columns).Error
	}); err != nil {
		t.Fatalf("reading event_changes columns: %v", err)
	}
	return columns
}

// TestChangeMigration checks 0010_event_changes on an empty database and when
// upgrading a 0009 database: table, columns, defaults, key, foreign key index
// and cascade behavior.
func TestChangeMigration(t *testing.T) {
	t.Parallel()
	wantMigrations := []string{
		"0001_create.sql", "0002_events_commit_at.sql", "0003_reported_content.sql",
		"0004_event_sizes.sql", "0005_waits.sql", "0006_metrics_project_at.sql",
		"0007_agent_links.sql", "0008_introduced_by.sql", "0009_origin_traces.sql",
		"0010_event_changes.sql", "0011_pending_session.sql",
	}

	t.Run("empty database", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		db, _ := openMigrationsAt(t, path, Module(Options{}))
		if got := metricsAppliedMigrations(t, db); !reflect.DeepEqual(got, wantMigrations) {
			t.Fatalf("applied migrations = %v, want %v", got, wantMigrations)
		}

		wantColumns := []changeTableColumn{
			{Name: "event_id", Type: "INTEGER", NotNull: 0, PK: 1},
			{Name: "state", Type: "TEXT", NotNull: 1},
			{Name: "base", Type: "TEXT", NotNull: 1, DefaultVal: sql.NullString{String: "''", Valid: true}},
			{Name: "tip", Type: "TEXT", NotNull: 1, DefaultVal: sql.NullString{String: "''", Valid: true}},
			{Name: "version", Type: "INTEGER", NotNull: 1, DefaultVal: sql.NullString{String: "0", Valid: true}},
			{Name: "rules", Type: "TEXT", NotNull: 1, DefaultVal: sql.NullString{String: "''", Valid: true}},
			{Name: "object_format", Type: "TEXT", NotNull: 1, DefaultVal: sql.NullString{String: "''", Valid: true}},
			{Name: "digest", Type: "TEXT", NotNull: 1, DefaultVal: sql.NullString{String: "''", Valid: true}},
			{Name: "files", Type: "INTEGER", NotNull: 1, DefaultVal: sql.NullString{String: "0", Valid: true}},
			{Name: "updated_at", Type: "TEXT", NotNull: 1},
		}
		gotColumns := changeTestColumns(t, db)
		if len(gotColumns) != len(wantColumns) {
			t.Fatalf("event_changes columns = %+v, want %+v", gotColumns, wantColumns)
		}
		for i, want := range wantColumns {
			got := gotColumns[i]
			if got.Name != want.Name || got.Type != want.Type || got.NotNull != want.NotNull ||
				got.PK != want.PK || got.DefaultVal != want.DefaultVal {
				t.Errorf("event_changes column %d = %+v, want %+v", i, got, want)
			}
		}

		var foreignKeys []changeForeignKey
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			return tx.Raw(`PRAGMA foreign_key_list("event_changes")`).Scan(&foreignKeys).Error
		}); err != nil {
			t.Fatalf("reading event_changes foreign keys: %v", err)
		}
		if len(foreignKeys) != 1 || foreignKeys[0].From != "event_id" ||
			foreignKeys[0].Table != "events" || foreignKeys[0].To != "id" ||
			foreignKeys[0].OnDelete != "CASCADE" {
			t.Errorf("event_changes foreign keys = %+v, want event_id -> events.id ON DELETE CASCADE", foreignKeys)
		}

		var indexCols []struct {
			Seqno int    `gorm:"column:seqno"`
			Name  string `gorm:"column:name"`
		}
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			return tx.Raw(`PRAGMA index_info("idx_event_changes_state")`).Scan(&indexCols).Error
		}); err != nil {
			t.Fatalf("reading event_changes index: %v", err)
		}
		if len(indexCols) != 2 || indexCols[0].Name != "state" || indexCols[1].Name != "updated_at" {
			t.Errorf("idx_event_changes_state columns = %+v, want state and updated_at", indexCols)
		}

		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		changeTestMust(t, db.Exec(
			`INSERT INTO items (id, project_id, kind, title) VALUES (1, 7, 'unit', 'unit')`,
		).Error, "seeding item")
		changeTestMust(t, db.Exec(
			`INSERT INTO events (id, item_id, position, at, event) VALUES (1, 1, 1, ?, 'submitted')`, at,
		).Error, "seeding event")
		changeTestMust(t, db.Exec(
			`INSERT INTO event_changes (event_id, state, updated_at) VALUES (1, 'pending', ?)`,
			"2026-01-02T03:04:05Z",
		).Error, "inserting event change with defaults")
		var stored struct {
			Base         string `gorm:"column:base"`
			Tip          string `gorm:"column:tip"`
			Version      int    `gorm:"column:version"`
			Rules        string `gorm:"column:rules"`
			ObjectFormat string `gorm:"column:object_format"`
			Digest       string `gorm:"column:digest"`
			Files        int    `gorm:"column:files"`
			UpdatedAt    string `gorm:"column:updated_at"`
		}
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			return tx.Raw(`SELECT base, tip, version, rules, object_format, digest, files, updated_at
				FROM event_changes WHERE event_id = 1`).Scan(&stored).Error
		}); err != nil {
			t.Fatalf("reading default event change row: %v", err)
		}
		if stored.Base != "" || stored.Tip != "" || stored.Version != 0 || stored.Rules != "" ||
			stored.ObjectFormat != "" || stored.Digest != "" || stored.Files != 0 ||
			stored.UpdatedAt != "2026-01-02T03:04:05Z" {
			t.Errorf("default event change row = %+v, want empty ready fields, zero numbers and updated_at", stored)
		}

		if err := db.Exec(`INSERT INTO event_changes (event_id, state) VALUES (1, 'pending')`).Error; err == nil {
			t.Error("inserting event_changes without updated_at succeeded, want NOT NULL failure")
		}
		changeTestMust(t, db.Exec(`DELETE FROM event_changes WHERE event_id = 1`).Error, "clearing row for state check")
		if err := db.Exec(`INSERT INTO event_changes (event_id, updated_at) VALUES (1, '2026-01-02T03:04:05Z')`).Error; err == nil {
			t.Error("inserting event_changes without state succeeded, want NOT NULL failure")
		}
		changeTestMust(t, db.Exec(
			`INSERT INTO event_changes (event_id, state, updated_at) VALUES (1, 'pending', '2026-01-02T03:04:05Z')`,
		).Error, "reinserting event change row")

		changeTestMust(t, db.Exec(`DELETE FROM events WHERE id = 1`).Error, "deleting event")
		var count int64
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			return tx.Table("event_changes").Count(&count).Error
		}); err != nil {
			t.Fatalf("counting event_changes after event delete: %v", err)
		}
		if count != 0 {
			t.Errorf("event_changes rows after deleting event = %d, want 0", count)
		}
	})

	t.Run("upgrade from 0009", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "state.db")
		old, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0009_origin_traces.sql"))
		if got := metricsAppliedMigrations(t, old); !reflect.DeepEqual(got, wantMigrations[:9]) {
			t.Fatalf("pre-upgrade migrations = %v, want %v", got, wantMigrations[:9])
		}
		var before int64
		if err := old.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'event_changes'`).Scan(&before).Error; err != nil {
			t.Fatalf("checking pre-upgrade event_changes table: %v", err)
		}
		if before != 0 {
			t.Fatalf("event_changes table before upgrade = %d, want 0", before)
		}
		at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
		if err := old.Exec(`INSERT INTO items (id, project_id, kind, title) VALUES (7, 8, 'unit', 'legacy')`).Error; err != nil {
			t.Fatalf("seeding legacy item: %v", err)
		}
		if err := old.Exec(
			`INSERT INTO events (id, item_id, position, at, event, "commit") VALUES (11, 7, 1, ?, 'submitted', 'c1c1c1c1')`, at,
		).Error; err != nil {
			t.Fatalf("seeding legacy event: %v", err)
		}
		closeOld()

		db, closeDB := openMigrationsAt(t, path, Module(Options{}))
		defer closeDB()
		if got := metricsAppliedMigrations(t, db); !reflect.DeepEqual(got, wantMigrations) {
			t.Fatalf("upgraded migrations = %v, want %v", got, wantMigrations)
		}
		var eventCount, changeCount int64
		if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
			if countErr := tx.Table("events").Count(&eventCount).Error; countErr != nil {
				return countErr
			}
			return tx.Table("event_changes").Count(&changeCount).Error
		}); err != nil {
			t.Fatalf("reading upgraded tables: %v", err)
		}
		if eventCount != 1 || changeCount != 0 {
			t.Errorf("upgraded counts = %d events and %d event_changes, want 1 and 0 (no backfill)", eventCount, changeCount)
		}
	})
}

func changeTestRow(t *testing.T, db *gorm.DB, event EventID, row eventChangeRow) {
	t.Helper()
	row.EventID = event
	if row.UpdatedAt == "" {
		row.UpdatedAt = "2026-01-02T03:04:05Z"
	}
	changeTestMust(t, db.Where("event_id = ?", event).Delete(&eventChangeRow{}).Error, "clearing event change row")
	changeTestMust(t, db.Create(&row).Error, "creating event change row")
}

func changeTestItem(t *testing.T, f *fixture) ItemID {
	t.Helper()
	row := itemRow{ProjectID: 7, Kind: KindUnit, Title: "unit"}
	changeTestMust(t, f.db.Create(&row).Error, "creating item")
	return row.ID
}

func changeTestEvents(t *testing.T, f *fixture) struct {
	readySubmitted, readyApproved, readyBoarded EventID
	pending, unavailable, noCommits, emptyState EventID
	missing, created, returned, landed, deleted EventID
} {
	t.Helper()
	item := changeTestItem(t, f)
	var out struct {
		readySubmitted, readyApproved, readyBoarded EventID
		pending, unavailable, noCommits, emptyState EventID
		missing, created, returned, landed, deleted EventID
	}
	newEvent := func(kind Event) EventID {
		return f.event(t, "", newEvent{Item: item, Event: kind})
	}
	readyFields := func(base string) eventChangeRow {
		return eventChangeRow{
			State: ChangeReady, Base: base, Tip: base + "tip", Version: 1,
			Rules: "strict-tree-delta-v1", ObjectFormat: "sha1",
			Digest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Files: 3,
		}
	}
	out.readySubmitted = newEvent(EventSubmitted)
	changeTestRow(t, f.db, out.readySubmitted, readyFields("submitted"))
	out.readyApproved = newEvent(EventApproved)
	changeTestRow(t, f.db, out.readyApproved, readyFields("approved"))
	out.readyBoarded = newEvent(EventBoarded)
	changeTestRow(t, f.db, out.readyBoarded, readyFields("boarded"))

	noisy := func(state ChangeState) eventChangeRow {
		row := readyFields("noisy")
		row.State = state
		row.Files = 99
		return row
	}
	out.pending = newEvent(EventSubmitted)
	changeTestRow(t, f.db, out.pending, noisy(ChangePending))
	out.unavailable = newEvent(EventSubmitted)
	changeTestRow(t, f.db, out.unavailable, noisy(ChangeUnavailable))
	out.noCommits = newEvent(EventSubmitted)
	changeTestRow(t, f.db, out.noCommits, noisy(ChangeNoCommits))
	out.emptyState = newEvent(EventSubmitted)
	changeTestRow(t, f.db, out.emptyState, noisy(ChangeState("")))

	out.missing = newEvent(EventBoarded)
	changeTestMust(t, f.db.Where("event_id = ?", out.missing).Delete(&eventChangeRow{}).Error, "clearing missing event change row")
	out.created = newEvent(EventCreated)
	changeTestRow(t, f.db, out.created, readyFields("created"))
	out.returned = newEvent(EventReturned)
	changeTestRow(t, f.db, out.returned, readyFields("returned"))
	out.landed = newEvent(EventLanded)
	changeTestRow(t, f.db, out.landed, readyFields("landed"))
	out.deleted = newEvent(EventSubmitted)
	changeTestRow(t, f.db, out.deleted, readyFields("deleted"))
	deletedAt := f.clock.Now().UTC()
	changeTestMust(t, f.db.Model(&eventRow{}).Where("id = ?", int64(out.deleted)).
		Updates(map[string]any{"deleted_at": deletedAt}).Error, "marking event deleted")
	return out
}

// TestChangeOfStatesAndMissingRows checks ChangeOf returns all fields only for
// ready rows of submitted, approved and boarded events.
func TestChangeOfStatesAndMissingRows(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ids := changeTestEvents(t, f)
	wantDigest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	ready := func(base string) Change {
		return Change{
			State: ChangeReady, Base: base, Tip: base + "tip", Version: 1,
			Rules: "strict-tree-delta-v1", ObjectFormat: "sha1", Digest: wantDigest, Files: 3,
		}
	}
	cases := []struct {
		name  string
		event EventID
		want  Change
	}{
		{"ready submitted", ids.readySubmitted, ready("submitted")},
		{"ready approved", ids.readyApproved, ready("approved")},
		{"ready boarded", ids.readyBoarded, ready("boarded")},
		{"pending", ids.pending, Change{State: ChangePending}},
		{"unavailable", ids.unavailable, Change{State: ChangeUnavailable}},
		{"no-commits", ids.noCommits, Change{State: ChangeNoCommits}},
		{"empty state", ids.emptyState, Change{}},
		{"missing row", ids.missing, Change{}},
		{"created event", ids.created, Change{}},
		{"returned event", ids.returned, Change{}},
		{"landed event", ids.landed, Change{}},
		{"deleted event", ids.deleted, Change{}},
		{"unknown event", 999999, Change{}},
	}
	for _, tc := range cases {
		got := f.svc.ChangeOf(f.db, tc.event)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ChangeOf(%s) = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestChangeOfQueryFailureLogsError checks ChangeOf returns zero and logs on a
// row query or event kind query failure, while cancellation does not log.
func TestChangeOfQueryFailureLogsError(t *testing.T) {
	t.Parallel()
	t.Run("row query", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		item := changeTestItem(t, f)
		submitted := f.event(t, "", newEvent{Item: item, Event: EventSubmitted, Commit: "c1c1c1c1"})
		changeTestRow(t, f.db, submitted, eventChangeRow{State: ChangePending})

		var logBuf bytes.Buffer
		f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		if got := f.svc.ChangeOf(f.db, submitted); got.State != ChangePending {
			t.Fatalf("ChangeOf(pending) = %+v, want pending", got)
		}
		if logBuf.Len() != 0 {
			t.Errorf("successful ChangeOf wrote logs: %q", logBuf.String())
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		failedDB := f.db.WithContext(ctx)
		if _, queryErr := f.svc.changeOf(failedDB, submitted); queryErr == nil {
			t.Error("internal changeOf with canceled context returned nil error")
		}
		if logBuf.Len() != 0 {
			t.Errorf("internal changeOf wrote logs: %q", logBuf.String())
		}
		if got := f.svc.ChangeOf(failedDB, submitted); !reflect.DeepEqual(got, Change{}) {
			t.Errorf("ChangeOf with canceled context = %+v, want zero", got)
		}
		if logBuf.Len() != 0 {
			t.Errorf("canceled ChangeOf wrote logs: %q", logBuf.String())
		}

		const callbackName = "ledger-test-fail-change-row-read"
		if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table == "event_changes" {
				tx.AddError(errors.New("change row read injected failure"))
			}
		}); err != nil {
			t.Fatalf("registering change row read failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Query().Remove(callbackName); err != nil {
				t.Errorf("removing change row read failure: %v", err)
			}
		})
		if _, readErr := f.svc.changeOf(f.db, submitted); readErr == nil {
			t.Error("internal changeOf with failed row query returned nil error")
		}
		if logBuf.Len() != 0 {
			t.Errorf("internal changeOf wrote logs: %q", logBuf.String())
		}
		if got := f.svc.ChangeOf(f.db, submitted); !reflect.DeepEqual(got, Change{}) {
			t.Errorf("ChangeOf with failed query = %+v, want zero", got)
		}
		lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
		if len(lines) != 1 || lines[0] == "" {
			t.Fatalf("failed ChangeOf log lines = %q, want one ERROR record", logBuf.String())
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
			t.Fatalf("decoding ChangeOf log %q: %v", lines[0], err)
		}
		if record["level"] != "ERROR" || record["msg"] != "ledger: loading change identity failed" {
			t.Errorf("ChangeOf log = %v, want ERROR loading change identity failed", record)
		}
		if got, ok := record["event"].(float64); !ok || got != float64(submitted) {
			t.Errorf("ChangeOf log event = %v, want %d", record["event"], submitted)
		}
		if text, _ := record["error"].(string); !strings.Contains(text, "change row read injected failure") {
			t.Errorf("ChangeOf log error = %v, want change row read injected failure", record["error"])
		}
	})

	t.Run("event kind query", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		item := changeTestItem(t, f)
		submitted := f.event(t, "", newEvent{Item: item, Event: EventSubmitted, Commit: "c1c1c1c1"})
		changeTestRow(t, f.db, submitted, eventChangeRow{State: ChangePending})

		var logBuf bytes.Buffer
		f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		const callbackName = "ledger-test-fail-change-kind-read"
		if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table == "events" {
				tx.AddError(errors.New("events read injected failure"))
			}
		}); err != nil {
			t.Fatalf("registering events read failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Query().Remove(callbackName); err != nil {
				t.Errorf("removing events read failure: %v", err)
			}
		})

		if _, readErr := f.svc.changeOf(f.db, submitted); readErr == nil {
			t.Error("internal changeOf with failed events query returned nil error")
		}
		if logBuf.Len() != 0 {
			t.Errorf("internal changeOf wrote logs: %q", logBuf.String())
		}
		if got := f.svc.ChangeOf(f.db, submitted); !reflect.DeepEqual(got, Change{}) {
			t.Errorf("ChangeOf with failed events query = %+v, want zero", got)
		}
		lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
		if len(lines) != 1 || lines[0] == "" {
			t.Fatalf("failed ChangeOf kind log lines = %q, want one ERROR record", logBuf.String())
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
			t.Fatalf("decoding ChangeOf kind log %q: %v", lines[0], err)
		}
		if record["level"] != "ERROR" || record["msg"] != "ledger: loading change identity failed" {
			t.Errorf("ChangeOf kind log = %v, want ERROR loading change identity failed", record)
		}
		if text, _ := record["error"].(string); !strings.Contains(text, "events read injected failure") {
			t.Errorf("ChangeOf kind log error = %v, want events read injected failure", record["error"])
		}
	})
}

// TestChangeOfManyMatchesChangeOf checks batch reads return the same values as
// ChangeOf, deduplicate IDs, and omit missing, empty, deleted and other-kind events.
func TestChangeOfManyMatchesChangeOf(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ids := changeTestEvents(t, f)
	input := []EventID{
		ids.readySubmitted, ids.readyApproved, ids.readyBoarded,
		ids.pending, ids.unavailable, ids.noCommits, ids.emptyState,
		ids.missing, ids.created, ids.returned, ids.landed, ids.deleted,
		999999, ids.readySubmitted, ids.pending, ids.missing,
	}
	got, err := f.svc.ChangeOfMany(f.db, input)
	if err != nil {
		t.Fatalf("ChangeOfMany: %v", err)
	}
	want := make(map[EventID]Change)
	for _, id := range input {
		if _, ok := want[id]; ok {
			continue
		}
		if change := f.svc.ChangeOf(f.db, id); change.State != "" {
			want[id] = change
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangeOfMany = %+v, want %+v", got, want)
	}
	for _, id := range []EventID{ids.readySubmitted, ids.readyApproved, ids.readyBoarded} {
		if got[id].State != ChangeReady {
			t.Errorf("ChangeOfMany[%d].State = %q, want ready", id, got[id].State)
		}
	}
	for _, id := range []EventID{ids.pending, ids.unavailable, ids.noCommits} {
		if change, ok := got[id]; !ok || change.State == "" || change.Base != "" || change.Tip != "" ||
			change.Version != 0 || change.Rules != "" || change.ObjectFormat != "" ||
			change.Digest != "" || change.Files != 0 {
			t.Errorf("ChangeOfMany[%d] = (%+v, %v), want only state", id, change, ok)
		}
	}
	for _, id := range []EventID{ids.emptyState, ids.missing, ids.created, ids.returned, ids.landed, ids.deleted, 999999} {
		if change, ok := got[id]; ok {
			t.Errorf("ChangeOfMany[%d] = %+v, want no entry", id, change)
		}
	}
	for _, empty := range [][]EventID{nil, {}} {
		gotEmpty, emptyErr := f.svc.ChangeOfMany(f.db, empty)
		if emptyErr != nil || gotEmpty == nil || len(gotEmpty) != 0 {
			t.Errorf("ChangeOfMany(%v) = (%+v, %v), want empty non-nil map without error", empty, gotEmpty, emptyErr)
		}
	}
}

// TestChangeOfManyQueryFailureLogsError checks batch query failures are logged
// and return no partial result.
func TestChangeOfManyQueryFailureLogsError(t *testing.T) {
	t.Parallel()
	t.Run("row query", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		item := changeTestItem(t, f)
		submitted := f.event(t, "", newEvent{Item: item, Event: EventSubmitted, Commit: "c1c1c1c1"})
		changeTestRow(t, f.db, submitted, eventChangeRow{State: ChangePending})

		var logBuf bytes.Buffer
		f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		if got, err := f.svc.ChangeOfMany(f.db, []EventID{submitted}); err != nil ||
			len(got) != 1 || got[submitted].State != ChangePending {
			t.Fatalf("ChangeOfMany before failure = (%+v, %v), want pending identity", got, err)
		}
		if logBuf.Len() != 0 {
			t.Errorf("successful ChangeOfMany wrote logs: %q", logBuf.String())
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got, err := f.svc.ChangeOfMany(f.db.WithContext(ctx), []EventID{submitted}); !errors.Is(err, context.Canceled) || got != nil {
			t.Errorf("ChangeOfMany with canceled context = (%+v, %v), want nil and context canceled", got, err)
		}
		if logBuf.Len() != 0 {
			t.Errorf("canceled ChangeOfMany wrote logs: %q", logBuf.String())
		}

		const callbackName = "ledger-test-fail-change-many-row-read"
		if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table == "event_changes" {
				tx.AddError(errors.New("change rows read injected failure"))
			}
		}); err != nil {
			t.Fatalf("registering change rows read failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Query().Remove(callbackName); err != nil {
				t.Errorf("removing change rows read failure: %v", err)
			}
		})
		if got, err := f.svc.ChangeOfMany(f.db, []EventID{submitted}); err == nil || got != nil {
			t.Errorf("ChangeOfMany with failed row query = (%+v, %v), want nil and error", got, err)
		}
		lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
		if len(lines) != 1 || lines[0] == "" {
			t.Fatalf("failed ChangeOfMany log lines = %q, want one ERROR record", logBuf.String())
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
			t.Fatalf("decoding ChangeOfMany log %q: %v", lines[0], err)
		}
		if record["level"] != "ERROR" || record["msg"] != "ledger: loading change identities failed" {
			t.Errorf("ChangeOfMany log = %v, want ERROR loading change identities failed", record)
		}
		if got, ok := record["events"].(float64); !ok || got != 1 {
			t.Errorf("ChangeOfMany log events = %v, want 1", record["events"])
		}
		if text, _ := record["error"].(string); !strings.Contains(text, "change rows read injected failure") {
			t.Errorf("ChangeOfMany log error = %v, want change rows read injected failure", record["error"])
		}
	})

	t.Run("event kind query", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		item := changeTestItem(t, f)
		submitted := f.event(t, "", newEvent{Item: item, Event: EventSubmitted, Commit: "c1c1c1c1"})
		changeTestRow(t, f.db, submitted, eventChangeRow{State: ChangePending})

		var logBuf bytes.Buffer
		f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		const callbackName = "ledger-test-fail-change-many-kinds"
		if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table == "events" {
				tx.AddError(errors.New("events read injected failure"))
			}
		}); err != nil {
			t.Fatalf("registering events read failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Query().Remove(callbackName); err != nil {
				t.Errorf("removing events read failure: %v", err)
			}
		})

		if got, err := f.svc.ChangeOfMany(f.db, []EventID{submitted}); err == nil || got != nil {
			t.Errorf("ChangeOfMany with failed kinds query = (%+v, %v), want nil and error", got, err)
		}
		lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
		if len(lines) != 1 || lines[0] == "" {
			t.Fatalf("failed ChangeOfMany kind log lines = %q, want one ERROR record", logBuf.String())
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
			t.Fatalf("decoding ChangeOfMany kind log %q: %v", lines[0], err)
		}
		if record["level"] != "ERROR" || record["msg"] != "ledger: loading change identities failed" {
			t.Errorf("ChangeOfMany kind log = %v, want ERROR loading change identities failed", record)
		}
		if text, _ := record["error"].(string); !strings.Contains(text, "events read injected failure") {
			t.Errorf("ChangeOfMany kind log error = %v, want events read injected failure", record["error"])
		}
	})

	t.Run("later chunk", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ids := changeTestBulkEvents(t, f, changeQueryChunkSize+10)
		var logBuf bytes.Buffer
		f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		eventChangeQueries := 0
		const callbackName = "ledger-test-fail-change-many-chunk"
		if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table != "event_changes" {
				return
			}
			eventChangeQueries++
			if eventChangeQueries == 2 {
				tx.AddError(errors.New("second chunk injected failure"))
			}
		}); err != nil {
			t.Fatalf("registering chunk failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Query().Remove(callbackName); err != nil {
				t.Errorf("removing chunk failure: %v", err)
			}
		})

		got, err := f.svc.ChangeOfMany(f.db, ids)
		if err == nil || got != nil {
			t.Errorf("ChangeOfMany with failed later chunk = (%+v, %v), want nil and error without partial result", got, err)
		}
		if eventChangeQueries < 2 {
			t.Errorf("event_changes queries = %d, want at least 2", eventChangeQueries)
		}
		if !strings.Contains(logBuf.String(), "second chunk injected failure") {
			t.Errorf("failed later chunk log = %q, want injected failure", logBuf.String())
		}
	})
}

func changeTestBulkEvents(t *testing.T, f *fixture, count int) []EventID {
	t.Helper()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ids := make([]EventID, count)
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if seedErr := tx.Exec(
			`INSERT INTO items (id, project_id, kind, title) VALUES (9001, 7, 'unit', 'many events')`,
		).Error; seedErr != nil {
			return seedErr
		}
		for i := 0; i < count; i++ {
			id := EventID(1000 + i)
			ids[i] = id
			if eventErr := tx.Exec(
				`INSERT INTO events (id, item_id, position, at, event, "commit") VALUES (?, 9001, ?, ?, 'boarded', ?)`,
				int64(id), i+1, at, "c1c1c1c1",
			).Error; eventErr != nil {
				return eventErr
			}
			if rowErr := tx.Exec(
				`INSERT INTO event_changes (event_id, state, base, tip, version, rules, object_format, digest, files, updated_at)
				 VALUES (?, 'ready', 'b', 't', 1, 'rules', 'sha1', 'digest', 2, ?)`,
				int64(id), "2026-01-02T03:04:05Z",
			).Error; rowErr != nil {
				return rowErr
			}
		}
		return nil
	})
	changeTestMust(t, err, "seeding bulk change events")
	return ids
}

// TestChangeOfManyCrossesChunkBoundary checks ChangeOfMany reads events on both
// sides of the 250-ID chunk boundary and deduplicates them.
func TestChangeOfManyCrossesChunkBoundary(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	count := changeQueryChunkSize + 10
	ids := changeTestBulkEvents(t, f, count)
	input := make([]EventID, 0, len(ids)+3)
	input = append(input, ids...)
	input = append(input, ids[0], ids[changeQueryChunkSize-1], ids[changeQueryChunkSize], 999999)
	got, err := f.svc.ChangeOfMany(f.db, input)
	if err != nil {
		t.Fatalf("ChangeOfMany: %v", err)
	}
	if len(got) != count {
		t.Fatalf("ChangeOfMany entries = %d, want %d", len(got), count)
	}
	for _, id := range []EventID{ids[0], ids[changeQueryChunkSize-1], ids[changeQueryChunkSize], ids[count-1]} {
		change, ok := got[id]
		if !ok {
			t.Errorf("ChangeOfMany missing event %d", id)
			continue
		}
		want := Change{
			State: ChangeReady, Base: "b", Tip: "t", Version: 1,
			Rules: "rules", ObjectFormat: "sha1", Digest: "digest", Files: 2,
		}
		if !reflect.DeepEqual(change, want) {
			t.Errorf("ChangeOfMany[%d] = %+v, want %+v", id, change, want)
		}
	}
	if change, ok := got[999999]; ok {
		t.Errorf("ChangeOfMany[999999] = %+v, want no entry", change)
	}
}

// TestChangeOfContractLiterals checks the change state, stream kind and event
// identity field names keep their contract values.
func TestChangeOfContractLiterals(t *testing.T) {
	t.Parallel()
	if ChangeEventIdentified != "event-identified" {
		t.Errorf("ChangeEventIdentified = %q, want event-identified", ChangeEventIdentified)
	}
	want := map[ChangeState]string{
		ChangePending:     "pending",
		ChangeReady:       "ready",
		ChangeUnavailable: "unavailable",
		ChangeNoCommits:   "no-commits",
	}
	for state, literal := range want {
		if string(state) != literal {
			t.Errorf("change state = %q, want %q", state, literal)
		}
	}
}

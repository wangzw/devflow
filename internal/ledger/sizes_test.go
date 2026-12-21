package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

type sizeEnv struct {
	t       *testing.T
	f       *fixture
	project external.ProjectID
}

func newSizeEnv(t *testing.T) *sizeEnv {
	t.Helper()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		if p, ok := f.external.projectByID(id); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
	}
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		if p, ok := f.external.projectByName(name); ok {
			return p, nil
		}
		return external.Project{}, apperr.New(apperr.UnknownProject, "project %q is not registered", name)
	}
	f.sessions.add("architect-a", project)
	return &sizeEnv{t: t, f: f, project: project}
}

func sizeMust(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (e *sizeEnv) item(kind Kind, title string) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: e.project, Kind: kind, Title: title}
	sizeMust(e.t, e.f.db.Create(&row).Error, "creating item")
	e.f.event(e.t, "architect-a", newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

func (e *sizeEnv) event(as string, ev newEvent) EventID {
	e.t.Helper()
	return e.f.event(e.t, as, ev)
}

func (e *sizeEnv) record(as string, in ledgerRecordInput) ledgerRecordOutput {
	e.t.Helper()
	res := e.f.call(e.t, as, "record", in)
	if res.Status != http.StatusOK {
		e.t.Fatalf("record %s: status %d code %q body %s", in.Event, res.Status, res.Code, res.Body)
	}
	var out ledgerRecordOutput
	sizeMust(e.t, json.Unmarshal(res.Body, &out), "decoding record response")
	return out
}

func (e *sizeEnv) delete(as string, id EventID, reason string) ledgerDeleteOutput {
	e.t.Helper()
	res := e.f.call(e.t, as, "delete", map[string]any{"event": int64(id), "reason": reason})
	if res.Status != http.StatusOK {
		e.t.Fatalf("delete event %d: status %d code %q body %s", id, res.Status, res.Code, res.Body)
	}
	var out ledgerDeleteOutput
	sizeMust(e.t, json.Unmarshal(res.Body, &out), "decoding delete response")
	return out
}

func (e *sizeEnv) rows(event EventID) []sizeRow {
	e.t.Helper()
	var rows []sizeRow
	sizeMust(e.t, e.f.db.Where("event_id = ?", event).Order("event_id ASC").Find(&rows).Error, "loading size rows")
	return rows
}

func (e *sizeEnv) allRows() []sizeRow {
	e.t.Helper()
	var rows []sizeRow
	sizeMust(e.t, e.f.db.Order("event_id ASC").Find(&rows).Error, "loading all size rows")
	return rows
}

func (e *sizeEnv) requireRow(event EventID) sizeRow {
	e.t.Helper()
	rows := e.rows(event)
	if len(rows) != 1 {
		e.t.Fatalf("event %d has %d size rows, want 1", event, len(rows))
	}
	return rows[0]
}

func (e *sizeEnv) sizeOf(event EventID) Size {
	e.t.Helper()
	var got Size
	err := dbtx.Read(e.t.Context(), e.f.db, func(tx *gorm.DB) error {
		got = e.f.svc.SizeOf(tx, event)
		return nil
	})
	sizeMust(e.t, err, "reading change size")
	return got
}

func sizeAssertPending(t *testing.T, row sizeRow, event EventID) {
	t.Helper()
	if row.EventID != event || row.State != SizePending || row.Base != "" {
		t.Errorf("size row for event %d = %+v, want pending with empty base", event, row)
	}
	if row.BaseDerived != nil || row.Commits != nil ||
		row.CodeFiles != nil || row.CodeAdded != nil || row.CodeDeleted != nil ||
		row.TestFiles != nil || row.TestAdded != nil || row.TestDeleted != nil ||
		row.DocsFiles != nil || row.DocsAdded != nil || row.DocsDeleted != nil ||
		row.GeneratedFiles != nil || row.GeneratedAdded != nil || row.GeneratedDeleted != nil ||
		row.Rules != nil || row.ForeignItem != nil {
		t.Errorf("size row for event %d = %+v, want numeric, boolean and ID columns NULL", event, row)
	}
}

func sizeRequireBaseNotNull(t *testing.T, db *gorm.DB, event EventID) {
	t.Helper()
	var isNull int
	if err := db.Raw("SELECT base IS NULL FROM event_sizes WHERE event_id = ?", int64(event)).Scan(&isNull).Error; err != nil {
		t.Fatalf("checking base NULL for event %d: %v", event, err)
	}
	if isNull != 0 {
		t.Errorf("base column for event %d is NULL, want empty string", event)
	}
}

// TestSizeMigrationTablesAndColumns checks the ledger migrations create event_sizes with its columns, primary key and foreign keys.
func TestSizeMigrationTablesAndColumns(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{}))

	var tables []string
	if err := db.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'event_sizes'").Scan(&tables).Error; err != nil {
		t.Fatalf("listing event_sizes table: %v", err)
	}
	if !reflect.DeepEqual(tables, []string{"event_sizes"}) {
		t.Fatalf("event_sizes table = %v, want event_sizes", tables)
	}

	var columns []struct {
		Name string `gorm:"column:name"`
		PK   int    `gorm:"column:pk"`
	}
	if err := db.Raw(`PRAGMA table_info("event_sizes")`).Scan(&columns).Error; err != nil {
		t.Fatalf("reading event_sizes columns: %v", err)
	}
	wantColumns := []string{
		"event_id", "state", "base", "base_derived", "commits",
		"code_files", "code_added", "code_deleted",
		"test_files", "test_added", "test_deleted",
		"docs_files", "docs_added", "docs_deleted",
		"generated_files", "generated_added", "generated_deleted",
		"rules", "foreign_item",
	}
	gotColumns := make([]string, len(columns))
	for i, column := range columns {
		gotColumns[i] = column.Name
	}
	if !reflect.DeepEqual(gotColumns, wantColumns) {
		t.Fatalf("event_sizes columns = %v, want %v", gotColumns, wantColumns)
	}
	if columns[0].PK != 1 {
		t.Errorf("event_id primary key flag = %d, want 1", columns[0].PK)
	}

	var foreignKeys []struct {
		Table string `gorm:"column:table"`
		From  string `gorm:"column:from"`
		To    string `gorm:"column:to"`
	}
	if err := db.Raw(`PRAGMA foreign_key_list("event_sizes")`).Scan(&foreignKeys).Error; err != nil {
		t.Fatalf("reading event_sizes foreign keys: %v", err)
	}
	gotFK := make(map[string]string, len(foreignKeys))
	for _, fk := range foreignKeys {
		gotFK[fk.From] = fk.Table + "." + fk.To
	}
	wantFK := map[string]string{"event_id": "events.id", "foreign_item": "items.id"}
	if !reflect.DeepEqual(gotFK, wantFK) {
		t.Fatalf("event_sizes foreign keys = %v, want %v", gotFK, wantFK)
	}
}

// TestSizeRowCreatedForSubmittedAndLanded checks submitted and landed events, including backfilled ones, start with one pending row while other events have none, and duplicate registration adds none.
func TestSizeRowCreatedForSubmittedAndLanded(t *testing.T) {
	t.Parallel()

	t.Run("event kinds", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")
		other := e.item(KindUnit, "other")

		for _, event := range []Event{
			EventDispatched, EventReplanned, EventStarted, EventReturned, EventApproved,
			EventBoarded, EventUnboarded, EventCompleted, EventWithdrawn, EventReopened,
		} {
			id := e.event("architect-a", newEvent{Item: other, Event: event, Note: "x"})
			if rows := e.rows(id); len(rows) != 0 {
				t.Errorf("%s event %d has size rows %+v, want none", event, id, rows)
			}
		}

		submitted := EventID(e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "c1c1c1c1",
		}).Records[0].EventID)
		sizeAssertPending(t, e.requireRow(submitted), submitted)
		sizeRequireBaseNotNull(t, e.f.db, submitted)

		landed := EventID(e.record("architect-a", ledgerRecordInput{
			Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "d1d1d1d1",
		}).Records[0].EventID)
		sizeAssertPending(t, e.requireRow(landed), landed)
		sizeRequireBaseNotNull(t, e.f.db, landed)

		serviceLanded := e.event("", newEvent{Item: unit, Event: EventLanded, Commit: "e1e1e1e1"})
		sizeAssertPending(t, e.requireRow(serviceLanded), serviceLanded)

		backUnit := e.item(KindUnit, "backfilled unit")
		anchor := e.event("architect-a", newEvent{Item: backUnit, Event: EventApproved, Commit: "a1a1a1a1"})
		backSubmitted := e.event("architect-a", newEvent{
			Item: backUnit, Event: EventSubmitted, Commit: "b1b1b1b1", Before: anchor,
		})
		backLanded := e.event("architect-a", newEvent{
			Item: backUnit, Event: EventLanded, Commit: "c1c1c1c1", Before: anchor,
		})
		sizeAssertPending(t, e.requireRow(backSubmitted), backSubmitted)
		sizeAssertPending(t, e.requireRow(backLanded), backLanded)

		if rows := e.allRows(); len(rows) != 5 {
			t.Errorf("total size rows = %d, want 5", len(rows))
		}
	})

	t.Run("duplicate registration", func(t *testing.T) {
		t.Parallel()
		e := newSizeEnv(t)
		unit := e.item(KindUnit, "unit")

		submittedIn := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: "c1c1c1c1"}
		firstSubmitted := e.record("architect-a", submittedIn)
		secondSubmitted := e.record("architect-a", submittedIn)
		if firstSubmitted.Records[0].Duplicate || !secondSubmitted.Records[0].Duplicate ||
			firstSubmitted.Records[0].EventID != secondSubmitted.Records[0].EventID {
			t.Fatalf("submitted duplicate results = %+v and %+v, want new then duplicate of the same event",
				firstSubmitted.Records[0], secondSubmitted.Records[0])
		}
		submitted := EventID(firstSubmitted.Records[0].EventID)
		if rows := e.rows(submitted); len(rows) != 1 {
			t.Errorf("submitted size rows after duplicate = %d, want 1", len(rows))
		}

		landedIn := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: "d1d1d1d1"}
		firstLanded := e.record("architect-a", landedIn)
		secondLanded := e.record("architect-a", landedIn)
		if firstLanded.Records[0].Duplicate || !secondLanded.Records[0].Duplicate ||
			firstLanded.Records[0].EventID != secondLanded.Records[0].EventID {
			t.Fatalf("landed duplicate results = %+v and %+v, want new then duplicate of the same event",
				firstLanded.Records[0], secondLanded.Records[0])
		}
		landed := EventID(firstLanded.Records[0].EventID)
		if rows := e.rows(landed); len(rows) != 1 {
			t.Errorf("landed size rows after duplicate = %d, want 1", len(rows))
		}

		if rows := e.allRows(); len(rows) != 2 {
			t.Errorf("total size rows after duplicate registrations = %d, want 2", len(rows))
		}
	})
}

// TestSizeRowDeletedWithEvent checks deleting an event also deletes its size row and repeating the delete succeeds.
func TestSizeRowDeletedWithEvent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		event  Event
		commit string
	}{
		{"submitted", EventSubmitted, "c1c1c1c1"},
		{"landed", EventLanded, "d1d1d1d1"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSizeEnv(t)
			unit := e.item(KindUnit, "unit")
			out := e.record("architect-a", ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: tc.event, Commit: tc.commit,
			})
			eventID := EventID(out.Records[0].EventID)
			if rows := e.rows(eventID); len(rows) != 1 {
				t.Fatalf("size rows before delete = %d, want 1", len(rows))
			}

			first := e.delete("architect-a", eventID, "recorded by mistake")
			if first.Duplicate {
				t.Error("first delete reported duplicate, want false")
			}
			if rows := e.rows(eventID); len(rows) != 0 {
				t.Fatalf("size rows after delete = %+v, want none", rows)
			}
			var events []eventRow
			sizeMust(t, e.f.db.Where("id = ?", eventID).Limit(1).Find(&events).Error, "loading deleted event")
			if len(events) != 1 || events[0].DeletedAt == nil {
				t.Fatalf("event %d after delete = %+v, want deleted", eventID, events)
			}
			if got := e.sizeOf(eventID); !reflect.DeepEqual(got, Size{}) {
				t.Errorf("SizeOf(deleted event %d) = %+v, want zero", eventID, got)
			}

			second := e.delete("architect-a", eventID, "recorded by mistake")
			if !second.Duplicate {
				t.Error("second delete reported duplicate false, want true")
			}
			if rows := e.rows(eventID); len(rows) != 0 {
				t.Errorf("size rows after repeated delete = %+v, want none", rows)
			}
		})
	}
}

// TestSizeOfStatesAndMissingRows checks SizeOf returns ready values, only the state for other states, and zero when absent or not applicable.
func TestSizeOfStatesAndMissingRows(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	foreign := e.item(KindUnit, "foreign")
	newSubmitted := func(commit string) EventID {
		return e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: commit})
	}
	update := func(event EventID, values map[string]any) {
		t.Helper()
		if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", event).Updates(values).Error; err != nil {
			t.Fatalf("updating size row for event %d: %v", event, err)
		}
	}

	pending := newSubmitted("1111111")
	noCommits := newSubmitted("2222222")
	unavailable := newSubmitted("3333333")
	readyDerived := newSubmitted("4444444")
	readyExplicit := newSubmitted("5555555")

	noisy := map[string]any{
		"base": "ignored", "base_derived": true, "commits": 9,
		"code_files": 1, "code_added": 2, "code_deleted": 3,
		"test_files": 1, "test_added": 2, "test_deleted": 3,
		"docs_files": 1, "docs_added": 2, "docs_deleted": 3,
		"generated_files": 1, "generated_added": 2, "generated_deleted": 3,
		"rules": 2, "foreign_item": int64(foreign),
	}
	noCommitsValues := map[string]any{"state": string(SizeNoCommits)}
	unavailableValues := map[string]any{"state": string(SizeUnavailable)}
	for key, value := range noisy {
		noCommitsValues[key] = value
		unavailableValues[key] = value
	}
	update(noCommits, noCommitsValues)
	update(unavailable, unavailableValues)
	update(readyDerived, map[string]any{
		"state": string(SizeReady), "base": "b0b0b0b0", "base_derived": true, "commits": 3,
		"code_files": 2, "code_added": 10, "code_deleted": 4,
		"test_files": 3, "test_added": 20, "test_deleted": 5,
		"docs_files": 1, "docs_added": 6, "docs_deleted": 1,
		"generated_files": 4, "generated_added": 30, "generated_deleted": 7,
		"rules": 1, "foreign_item": int64(foreign),
	})
	update(readyExplicit, map[string]any{
		"state": string(SizeReady), "base": "a0a0a0a0", "base_derived": false, "commits": 1,
		"code_files": 1, "code_added": 2, "code_deleted": 0,
		"test_files": 0, "test_added": 0, "test_deleted": 0,
		"docs_files": 0, "docs_added": 0, "docs_deleted": 0,
		"generated_files": 0, "generated_added": 0, "generated_deleted": 0,
		"rules": 1, "foreign_item": nil,
	})

	cases := []struct {
		name  string
		event EventID
		want  Size
	}{
		{"pending", pending, Size{State: SizePending}},
		{"no-commits", noCommits, Size{State: SizeNoCommits}},
		{"unavailable", unavailable, Size{State: SizeUnavailable}},
		{"ready derived", readyDerived, Size{
			State: SizeReady, Base: "b0b0b0b0", BaseDerived: true, Commits: 3,
			Code:        external.Lines{Files: 2, Added: 10, Deleted: 4},
			Test:        external.Lines{Files: 3, Added: 20, Deleted: 5},
			Docs:        external.Lines{Files: 1, Added: 6, Deleted: 1},
			Generated:   external.Lines{Files: 4, Added: 30, Deleted: 7},
			ForeignItem: foreign,
		}},
		{"ready explicit", readyExplicit, Size{
			State: SizeReady, Base: "a0a0a0a0", BaseDerived: false, Commits: 1,
			Code: external.Lines{Files: 1, Added: 2},
		}},
	}
	for _, tc := range cases {
		got := e.sizeOf(tc.event)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("SizeOf(%s) = %+v, want %+v", tc.name, got, tc.want)
		}
	}

	approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: "6666666"})
	if got := e.sizeOf(approved); !reflect.DeepEqual(got, Size{}) {
		t.Errorf("SizeOf(event without row) = %+v, want zero", got)
	}
	if err := e.f.db.Create(&sizeRow{EventID: approved, State: SizeReady, Base: "b1b1b1b1"}).Error; err != nil {
		t.Fatalf("creating size row for approved event: %v", err)
	}
	if got := e.sizeOf(approved); !reflect.DeepEqual(got, Size{}) {
		t.Errorf("SizeOf(approved event with row) = %+v, want zero", got)
	}
}

// TestSizeOfQueryFailureLogsError checks SizeOf returns zero and logs a genuine
// query failure, while sizeOf returns the error and cancellation does not log.
func TestSizeOfQueryFailureLogsError(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1c1c1c1"})

	var logBuf bytes.Buffer
	e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if got := e.sizeOf(submitted); !reflect.DeepEqual(got, Size{State: SizePending}) {
		t.Fatalf("SizeOf(pending) = %+v, want pending", got)
	}
	if logBuf.Len() != 0 {
		t.Errorf("successful SizeOf wrote logs: %q", logBuf.String())
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	failed := e.f.db.WithContext(ctx)
	if _, err := e.f.svc.sizeOf(failed, submitted); err == nil {
		t.Error("internal sizeOf with canceled context returned nil error")
	}
	if logBuf.Len() != 0 {
		t.Errorf("internal sizeOf wrote logs: %q", logBuf.String())
	}
	if got := e.f.svc.SizeOf(failed, submitted); !reflect.DeepEqual(got, Size{}) {
		t.Errorf("SizeOf with canceled context = %+v, want zero", got)
	}
	if logBuf.Len() != 0 {
		t.Errorf("canceled SizeOf wrote logs: %q", logBuf.String())
	}

	const callbackName = "ledger-test-fail-size-read"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "event_sizes" {
			tx.AddError(errors.New("size read injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering size read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing size read failure: %v", err)
		}
	})

	if _, err := e.f.svc.sizeOf(e.f.db, submitted); err == nil {
		t.Error("internal sizeOf with failed query returned nil error")
	}
	if logBuf.Len() != 0 {
		t.Errorf("internal sizeOf wrote logs: %q", logBuf.String())
	}
	if got := e.f.svc.SizeOf(e.f.db, submitted); !reflect.DeepEqual(got, Size{}) {
		t.Errorf("SizeOf with failed query = %+v, want zero", got)
	}

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("failed SizeOf log lines = %q, want one ERROR record", logBuf.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("decoding SizeOf log %q: %v", lines[0], err)
	}
	if record["level"] != "ERROR" {
		t.Errorf("SizeOf log level = %v, want ERROR", record["level"])
	}
	if record["msg"] != "ledger: loading change size failed" {
		t.Errorf("SizeOf log msg = %v", record["msg"])
	}
	if got, ok := record["event"].(float64); !ok || got != float64(submitted) {
		t.Errorf("SizeOf log event = %v, want %d", record["event"], submitted)
	}
	if text, _ := record["error"].(string); !strings.Contains(text, "size read injected failure") {
		t.Errorf("SizeOf log error = %v, want size read injected failure", record["error"])
	}
}

// TestSizeOfEventsQueryFailureLogsError checks a failed events query after a successful size query returns an error from sizeOf and zero with one ERROR log from SizeOf.
func TestSizeOfEventsQueryFailureLogsError(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1c1c1c1"})

	var logBuf bytes.Buffer
	e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sizeQueried, eventsQueried := false, false
	const callbackName = "ledger-test-fail-events-read"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		switch tx.Statement.Table {
		case "event_sizes":
			sizeQueried = true
		case "events":
			eventsQueried = true
			tx.AddError(errors.New("events read injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering events read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing events read failure: %v", err)
		}
	})

	if _, err := e.f.svc.sizeOf(e.f.db, submitted); err == nil {
		t.Error("internal sizeOf with failed events query returned nil error")
	}
	if !sizeQueried || !eventsQueried {
		t.Fatalf("queries run: event_sizes=%t events=%t, want both", sizeQueried, eventsQueried)
	}
	if logBuf.Len() != 0 {
		t.Errorf("internal sizeOf wrote logs: %q", logBuf.String())
	}
	if got := e.f.svc.SizeOf(e.f.db, submitted); !reflect.DeepEqual(got, Size{}) {
		t.Errorf("SizeOf with failed events query = %+v, want zero", got)
	}
	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("failed SizeOf log lines = %q, want one ERROR record", logBuf.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("decoding SizeOf log %q: %v", lines[0], err)
	}
	if record["level"] != "ERROR" || record["msg"] != "ledger: loading change size failed" {
		t.Errorf("SizeOf log = %v, want ERROR loading change size failed", record)
	}
	if got, ok := record["event"].(float64); !ok || got != float64(submitted) {
		t.Errorf("SizeOf log event = %v, want %d", record["event"], submitted)
	}
	if text, _ := record["error"].(string); !strings.Contains(text, "events read injected failure") {
		t.Errorf("SizeOf log error = %v, want events read injected failure", record["error"])
	}
}

// TestSizeRowResetForBaseChange checks resetting a size row to pending clears all stored values and does nothing without a row.
func TestSizeRowResetForBaseChange(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	foreign := e.item(KindUnit, "foreign")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1c1c1c1"})
	if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", submitted).Updates(map[string]any{
		"state": string(SizeReady), "base": "b0b0b0b0", "base_derived": true, "commits": 3,
		"code_files": 2, "code_added": 10, "code_deleted": 4,
		"test_files": 3, "test_added": 20, "test_deleted": 5,
		"docs_files": 1, "docs_added": 6, "docs_deleted": 1,
		"generated_files": 4, "generated_added": 30, "generated_deleted": 7,
		"rules": 1, "foreign_item": int64(foreign),
	}).Error; err != nil {
		t.Fatalf("preparing ready size row: %v", err)
	}
	if row := e.requireRow(submitted); row.State != SizeReady {
		t.Fatalf("prepared size row state = %q, want ready", row.State)
	}

	reset := func(id EventID) error {
		return dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
			return e.f.svc.resetSizeForBaseChange(tx, id)
		})
	}
	sizeMust(t, reset(submitted), "resetting size for base change")
	sizeAssertPending(t, e.requireRow(submitted), submitted)
	sizeRequireBaseNotNull(t, e.f.db, submitted)
	if got := e.sizeOf(submitted); !reflect.DeepEqual(got, Size{State: SizePending}) {
		t.Errorf("SizeOf after reset = %+v, want pending", got)
	}

	approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved, Commit: "d1d1d1d1"})
	for _, id := range []EventID{approved, EventID(999999)} {
		if err := reset(id); err != nil {
			t.Errorf("reset without row for event %d: %v", id, err)
		}
		if rows := e.rows(id); len(rows) != 0 {
			t.Errorf("reset without row for event %d created rows %+v", id, rows)
		}
	}
	if err := reset(submitted); err != nil {
		t.Errorf("repeated reset on pending row: %v", err)
	}
	if rows := e.allRows(); len(rows) != 1 {
		t.Errorf("total size rows after repeated resets = %d, want 1", len(rows))
	}
	sizeAssertPending(t, e.requireRow(submitted), submitted)
}

// TestSizeRowRecordFailEachWrite checks every failed write during a registration rolls back the event and its size row.
func TestSizeRowRecordFailEachWrite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		event  Event
		commit string
	}{
		{"submitted", EventSubmitted, "c1c1c1c1"},
		{"landed", EventLanded, "d1d1d1d1"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSizeEnv(t)
			unit := e.item(KindUnit, "unit")
			in := ledgerRecordInput{Items: []string{fmt.Sprint(unit)}, Event: tc.event, Commit: tc.commit}
			do := func() error {
				res := e.f.call(t, "architect-a", "record", in)
				if res.Status != http.StatusOK {
					return fmt.Errorf("record %s: status %d code %q", tc.event, res.Status, res.Code)
				}
				return nil
			}
			dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

			var events []eventRow
			sizeMust(t, e.f.db.Where("item_id = ? AND event = ?", unit, tc.event).Find(&events).Error, "loading recorded events")
			if len(events) != 1 {
				t.Fatalf("%s events after FailEachWrite = %d, want 1", tc.event, len(events))
			}
			eventID := events[0].ID
			sizeAssertPending(t, e.requireRow(eventID), eventID)
			sizeRequireBaseNotNull(t, e.f.db, eventID)
			if rows := e.allRows(); len(rows) != 1 {
				t.Errorf("total size rows after FailEachWrite = %d, want 1", len(rows))
			}
		})
	}
}

// TestSizeRowDeleteFailEachWrite checks every failed write during a delete rolls back the event deletion and its size row removal.
func TestSizeRowDeleteFailEachWrite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		event  Event
		commit string
	}{
		{"submitted", EventSubmitted, "c1c1c1c1"},
		{"landed", EventLanded, "d1d1d1d1"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSizeEnv(t)
			unit := e.item(KindUnit, "unit")
			out := e.record("architect-a", ledgerRecordInput{
				Items: []string{fmt.Sprint(unit)}, Event: tc.event, Commit: tc.commit,
			})
			eventID := EventID(out.Records[0].EventID)
			if rows := e.rows(eventID); len(rows) != 1 {
				t.Fatalf("size rows before delete = %d, want 1", len(rows))
			}
			args := map[string]any{"event": int64(eventID), "reason": "recorded by mistake"}
			do := func() error {
				res := e.f.call(t, "architect-a", "delete", args)
				if res.Status != http.StatusOK {
					return fmt.Errorf("delete %s: status %d code %q", tc.event, res.Status, res.Code)
				}
				return nil
			}
			dbtest.FailEachWrite(t, e.f.db, e.f.fault, do)

			var events []eventRow
			sizeMust(t, e.f.db.Where("id = ?", eventID).Limit(1).Find(&events).Error, "loading deleted event")
			if len(events) != 1 || events[0].DeletedAt == nil {
				t.Fatalf("event %d after FailEachWrite = %+v, want deleted", eventID, events)
			}
			if rows := e.rows(eventID); len(rows) != 0 {
				t.Errorf("size rows after delete FailEachWrite = %+v, want none", rows)
			}
			if rows := e.allRows(); len(rows) != 0 {
				t.Errorf("total size rows after delete FailEachWrite = %d, want 0", len(rows))
			}
		})
	}
}

// TestSizeOfContractLiterals checks size state names and the event-sized change kind keep their contract values.
func TestSizeOfContractLiterals(t *testing.T) {
	t.Parallel()
	if ChangeEventSized != "event-sized" {
		t.Errorf("ChangeEventSized = %q, want event-sized", ChangeEventSized)
	}
	want := map[SizeState]string{
		SizeReady:       "ready",
		SizePending:     "pending",
		SizeNoCommits:   "no-commits",
		SizeUnavailable: "unavailable",
	}
	for state, literal := range want {
		if string(state) != literal {
			t.Errorf("size state = %q, want %q", state, literal)
		}
	}
}

package ledger

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gorm.io/gorm"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

type fixedDSN struct {
	dsn string
}

func (r fixedDSN) Decode(path string, into any) error {
	if path != sqlite.ConfigNamespace {
		return fmt.Errorf("fixed DSN: configuration path %q is not the SQLite database configuration", path)
	}
	value := reflect.ValueOf(into)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return fmt.Errorf("fixed DSN: configuration target for %q is not a non-nil pointer", path)
	}
	field := value.Elem().FieldByName("DSN")
	if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.String {
		return fmt.Errorf("fixed DSN: configuration target for %q has no settable DSN field", path)
	}
	field.SetString(r.dsn)
	return nil
}

func openMigrationsAt(t *testing.T, path string, mod core.Module) (*gorm.DB, func()) {
	t.Helper()
	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	reg.Register(mod)
	declarations := []core.Declaration{{Name: mod.Name, AllResources: true}}
	reg.Supply(fixedDSN{dsn: dbtx.DSN(path)}, config.ModuleName)

	opened := make(chan *gorm.DB, 1)
	finished := make(chan error, 1)
	release := make(chan struct{})
	go func() {
		finished <- reg.Drive(t.Context(), core.Drive{
			Depth:         core.StageMigrate,
			Participants:  []string{sqlite.ModuleName},
			DeclaringOnly: declarations,
			Action: func(_ context.Context, r *core.Registry) error {
				database, err := core.Resolve[speeddb.Database](r)
				if err != nil {
					return err
				}
				opened <- database.DB()
				<-release
				return nil
			},
		})
	}()

	select {
	case handle := <-opened:
		var once sync.Once
		closePool := func() {
			once.Do(func() {
				close(release)
				if err := <-finished; err != nil {
					t.Errorf("%v", err)
				}
			})
		}
		t.Cleanup(closePool)
		return handle, closePool
	case err := <-finished:
		t.Fatalf("%v", err)
		return nil, nil
	}
}

func ledgerCreateOnlyModule(t *testing.T) core.Module {
	t.Helper()
	body, err := fs.ReadFile(ledgerMigrations(), "sqlite/0001_create.sql")
	if err != nil {
		t.Fatalf("reading 0001_create.sql: %v", err)
	}
	return core.Module{
		Name: ModuleName,
		Resources: []any{speeddb.Migrations{FS: fstest.MapFS{
			"sqlite/0001_create.sql": &fstest.MapFile{Data: body},
		}}},
	}
}

// TestReportedContentMigrationUpgrade checks upgrading a database that has only 0001_create.sql.
func TestReportedContentMigrationUpgrade(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openMigrationsAt(t, path, ledgerCreateOnlyModule(t))

	at0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at1 := at0.Add(time.Hour)
	at2 := at0.Add(2 * time.Hour)
	stmts := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO items (id, project_id, kind, title, branch, issue) VALUES (1, 7, 'unit', 'legacy unit', 'feature/old', 12)`, nil},
		{`INSERT INTO events (id, item_id, position, at, "by", event, "commit", base, branch, note) VALUES (1, 1, 1, ?, 3, 'created', '1111111', '2222222', '', 'legacy note')`, []any{at0}},
		{`INSERT INTO events (id, item_id, position, at, "by", event, "commit", base, branch, note) VALUES (2, 1, 2, ?, 3, 'started', '', '', 'feature/old', '')`, []any{at1}},
		{`INSERT INTO decisions (id, project_id, item_id, at, "by", question, options, choice, reason, undo) VALUES (1, 7, 1, ?, 3, 'which?', '["a","b"]', 'a', 'because', 'none')`, []any{at2}},
	}
	for _, stmt := range stmts {
		if err := old.Exec(stmt.query, stmt.args...).Error; err != nil {
			t.Fatalf("seeding old database with %q: %v", stmt.query, err)
		}
	}

	closeOld()
	clk := testclock.New(at2)
	db, _ := openMigrationsAt(t, path, Module(Options{Clock: clk}))

	var applied []struct {
		File string `gorm:"column:file"`
	}
	if err := db.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&applied).Error; err != nil {
		t.Fatalf("reading applied migrations: %v", err)
	}
	var files []string
	for _, row := range applied {
		files = append(files, row.File)
	}
	wantFiles := []string{"0001_create.sql", "0002_events_commit_at.sql", "0003_reported_content.sql", "0004_event_sizes.sql", "0005_waits.sql", "0006_metrics_project_at.sql", "0007_agent_links.sql", "0008_introduced_by.sql", "0009_origin_traces.sql", "0010_event_changes.sql"}
	if !reflect.DeepEqual(files, wantFiles) {
		t.Fatalf("applied migrations = %v, want %v", files, wantFiles)
	}

	svc := newService(db, nil, nil, clk)
	var events []EventRecord
	var decisions []Decision
	var items []Item
	var derived Event
	err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		var readErr error
		if events, readErr = svc.Events(tx, 1); readErr != nil {
			return readErr
		}
		if decisions, readErr = svc.Decisions(tx, Filter{}); readErr != nil {
			return readErr
		}
		if items, readErr = svc.loadItems(tx, 1); readErr != nil {
			return readErr
		}
		book, readErr := svc.loadBook(tx, 1)
		if readErr != nil {
			return readErr
		}
		derived = derive(book, 1).Status
		return nil
	})
	if err != nil {
		t.Fatalf("reading upgraded database: %v", err)
	}

	if len(events) != 2 {
		t.Fatalf("upgraded events = %+v, want 2 events", events)
	}
	created, started := events[0], events[1]
	if created.Reason != "" || !created.OccurredAt.IsZero() || !created.CommitAt.IsZero() {
		t.Errorf("old event new columns = {reason:%q occurred_at:%v commit_at:%v}, want empty", created.Reason, created.OccurredAt, created.CommitAt)
	}
	if created.Commit != "1111111" || created.Base != "2222222" || created.Branch != "" || created.Note != "legacy note" {
		t.Errorf("old created event content changed: %+v", created)
	}
	if created.Causes == nil || len(created.Causes) != 0 {
		t.Errorf("old event Causes = %#v, want empty non-nil slice", created.Causes)
	}
	if created.Metrics == nil || len(created.Metrics) != 0 {
		t.Errorf("old event Metrics = %#v, want empty non-nil map", created.Metrics)
	}
	if started.Event != EventStarted || !started.At.Equal(at1) || started.Branch != "feature/old" {
		t.Errorf("old started event = %+v, want started at %v on feature/old", started, at1)
	}

	if len(decisions) != 1 {
		t.Fatalf("upgraded decisions = %+v, want 1 decision", decisions)
	}
	wantDecision := Decision{
		ID:       1,
		Project:  7,
		Item:     1,
		Question: "which?",
		Options:  []string{"a", "b"},
		Choice:   "a",
		Reason:   "because",
		Undo:     "none",
		By:       3,
		At:       at2,
		Source:   "session",
	}
	if !reflect.DeepEqual(decisions[0], wantDecision) {
		t.Errorf("upgraded decision = %+v, want %+v", decisions[0], wantDecision)
	}

	if len(items) != 1 {
		t.Fatalf("upgraded items = %+v, want 1 item", items)
	}
	item := items[0]
	if item.ID != 1 || item.Project != 7 || item.Kind != KindUnit || item.Title != "legacy unit" ||
		item.Issue != 12 || item.Branch != "feature/old" || item.Status != EventStarted ||
		!item.StatusAt.Equal(at1) || item.Ended {
		t.Errorf("upgraded item = %+v, want legacy unit started at %v", item, at1)
	}
	if derived != EventStarted {
		t.Errorf("derived status = %q, want %q", derived, EventStarted)
	}
}

// TestReportedContentConstraints checks new column defaults, unique causes, the correction target check, and indexes.
func TestReportedContentConstraints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"})
	createdID := f.event(t, "", newEvent{Item: item, Event: EventCreated})
	otherID := f.event(t, "", newEvent{Item: item, Event: EventReplanned})
	at := f.clock.Now()

	if err := f.db.Exec(
		`INSERT INTO events (item_id, position, at, event) VALUES (?, 9, ?, 'started')`, item, at,
	).Error; err != nil {
		t.Fatalf("inserting event with old columns: %v", err)
	}
	var rawEvent eventRow
	if err := f.db.Where("item_id = ? AND position = 9", item).First(&rawEvent).Error; err != nil {
		t.Fatalf("reading event with old columns: %v", err)
	}
	if rawEvent.Reason != "" || rawEvent.OccurredAt != nil || rawEvent.CommitAt != nil {
		t.Errorf("default event columns = {reason:%q occurred_at:%v commit_at:%v}, want empty", rawEvent.Reason, rawEvent.OccurredAt, rawEvent.CommitAt)
	}

	if err := f.db.Exec(
		`INSERT INTO decisions (project_id, at, question, options) VALUES (?, ?, 'q', '[]')`, project, at,
	).Error; err != nil {
		t.Fatalf("inserting decision without source: %v", err)
	}
	var rawDecision decisionRow
	if err := f.db.Where("project_id = ? AND question = 'q'", project).First(&rawDecision).Error; err != nil {
		t.Fatalf("reading decision without source: %v", err)
	}
	if rawDecision.Source != "session" {
		t.Errorf("default decision source = %q, want session", rawDecision.Source)
	}

	insertCause := func(event EventID, position int, kind string, ref int64) error {
		return f.db.Create(&eventCauseRow{EventID: event, Position: position, Kind: kind, Ref: ref}).Error
	}
	if err := insertCause(createdID, 1, "event", 5); err != nil {
		t.Fatalf("inserting first cause: %v", err)
	}
	if err := insertCause(createdID, 2, "event", 5); err == nil {
		t.Error("inserting duplicate (event_id, kind, ref) cause succeeded")
	}
	if err := insertCause(createdID, 2, "decision", 5); err != nil {
		t.Errorf("inserting cause with different kind: %v", err)
	}
	if err := insertCause(createdID, 3, "event", 6); err != nil {
		t.Errorf("inserting cause with different ref: %v", err)
	}
	if err := insertCause(otherID, 1, "event", 5); err != nil {
		t.Errorf("inserting same cause on another event: %v", err)
	}

	decision := decisionRow{ProjectID: project, At: at, Question: "dec", Options: "[]"}
	if err := f.db.Create(&decision).Error; err != nil {
		t.Fatalf("creating decision: %v", err)
	}
	before := `{"reason":"old"}`
	insertCorrection := func(event *EventID, decision *DecisionID, why string) error {
		return f.db.Create(&correctionRow{
			ProjectID:  project,
			EventID:    event,
			DecisionID: decision,
			At:         at,
			Why:        why,
			Before:     before,
		}).Error
	}
	if err := insertCorrection(nil, nil, "none"); err == nil {
		t.Error("inserting correction with neither event nor decision succeeded")
	}
	if err := insertCorrection(&createdID, &decision.ID, "both"); err == nil {
		t.Error("inserting correction with both event and decision succeeded")
	}
	if err := insertCorrection(&createdID, nil, "event"); err != nil {
		t.Errorf("inserting event correction: %v", err)
	}
	if err := insertCorrection(nil, &decision.ID, "decision"); err != nil {
		t.Errorf("inserting decision correction: %v", err)
	}
	var corrections []correctionRow
	if err := f.db.Order("id ASC").Find(&corrections).Error; err != nil {
		t.Fatalf("reading corrections: %v", err)
	}
	if len(corrections) != 2 || corrections[0].Before != before || corrections[1].Before != before {
		t.Fatalf("corrections = %+v, want two rows keeping before JSON", corrections)
	}
	if corrections[0].EventID == nil || *corrections[0].EventID != createdID || corrections[0].DecisionID != nil {
		t.Errorf("event correction targets = {event:%v decision:%v}", corrections[0].EventID, corrections[0].DecisionID)
	}
	if corrections[1].DecisionID == nil || *corrections[1].DecisionID != decision.ID || corrections[1].EventID != nil {
		t.Errorf("decision correction targets = {event:%v decision:%v}", corrections[1].EventID, corrections[1].DecisionID)
	}

	var indexes []struct {
		Name string `gorm:"column:name"`
	}
	if err := f.db.Raw("PRAGMA index_list('corrections')").Scan(&indexes).Error; err != nil {
		t.Fatalf("listing corrections indexes: %v", err)
	}
	indexSet := make(map[string]bool, len(indexes))
	for _, index := range indexes {
		indexSet[index.Name] = true
	}
	for _, name := range []string{"idx_corrections_project_at", "idx_corrections_at", "idx_corrections_event", "idx_corrections_decision"} {
		if !indexSet[name] {
			t.Errorf("corrections indexes = %v, want %s", indexSet, name)
		}
	}
	queries := []string{
		"SELECT * FROM corrections WHERE project_id = 101",
		"SELECT * FROM corrections WHERE at >= '2026-01-01'",
		"SELECT * FROM corrections WHERE event_id = 101",
		"SELECT * FROM corrections WHERE decision_id = 101",
		"SELECT * FROM event_causes WHERE event_id = 101 ORDER BY position",
	}
	for _, query := range queries {
		var plans []struct {
			Detail string `gorm:"column:detail"`
		}
		if err := f.db.Raw("EXPLAIN QUERY PLAN " + query).Scan(&plans).Error; err != nil {
			t.Fatalf("explaining %q: %v", query, err)
		}
		var details []string
		indexed := false
		for _, plan := range plans {
			details = append(details, plan.Detail)
			if strings.Contains(plan.Detail, "SEARCH") && strings.Contains(plan.Detail, "USING INDEX") {
				indexed = true
			}
		}
		if !indexed {
			t.Errorf("plan for %q = %v, want SEARCH using an index", query, details)
		}
	}
}

// TestReportedContentEventWriteRead checks new event columns, causes order, and metrics read back.
func TestReportedContentEventWriteRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	sid := f.sessions.add("eng", project)
	item := queryAddItem(t, f, itemRow{ProjectID: project, Kind: KindUnit, Title: "unit"})
	created := f.event(t, "", newEvent{Item: item, Event: EventCreated})
	at := f.clock.Now()

	decision := decisionRow{ProjectID: project, At: at, By: &sid, Question: "q", Options: "[]"}
	if err := f.db.Create(&decision).Error; err != nil {
		t.Fatalf("creating decision: %v", err)
	}
	pending := pendingRow{ProjectID: project, Kind: PendingDecision, Question: "q", RaisedAt: at}
	if err := f.db.Create(&pending).Error; err != nil {
		t.Fatalf("creating pending: %v", err)
	}

	occurred := time.Date(2026, 1, 2, 2, 30, 0, 0, time.FixedZone("UTC+8", 8*3600))
	commitAt := time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC)
	eventID := f.event(t, "eng", newEvent{
		Item:       item,
		Event:      EventSubmitted,
		Commit:     "abcdef0123",
		CommitAt:   commitAt,
		Base:       "0000000001",
		Reason:     "all checks pass",
		OccurredAt: occurred,
		Causes: []Cause{
			{Kind: "pending", ID: int64(pending.ID)},
			{Kind: "decision", ID: int64(decision.ID)},
			{Kind: "event", ID: int64(created)},
			{Kind: "decision", ID: int64(decision.ID)},
		},
	})
	plain := f.event(t, "", newEvent{Item: item, Event: EventReplanned})

	itemValue := item
	eventValue := eventID
	for _, row := range []metricRow{
		{ProjectID: project, ItemID: &itemValue, EventID: &eventValue, Name: "tokens", Value: 1234.5, At: at},
		{ProjectID: project, ItemID: &itemValue, EventID: &eventValue, Name: "handled-items", Value: 3, At: at},
	} {
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating event metric: %v", err)
		}
	}

	var records []EventRecord
	var since []EventRecord
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var readErr error
		if records, readErr = f.svc.Events(tx, item); readErr != nil {
			return readErr
		}
		since, readErr = f.svc.EventsSince(tx, project, []Event{EventSubmitted}, time.Time{})
		return readErr
	})
	if err != nil {
		t.Fatalf("reading events: %v", err)
	}
	byID := make(map[EventID]EventRecord, len(records))
	for _, record := range records {
		byID[record.ID] = record
	}
	got, ok := byID[eventID]
	if !ok {
		t.Fatalf("submitted event %d missing from Events", eventID)
	}
	if got.Reason != "all checks pass" {
		t.Errorf("Reason = %q, want all checks pass", got.Reason)
	}
	if !got.OccurredAt.Equal(occurred) {
		t.Errorf("OccurredAt = %v, want %v", got.OccurredAt, occurred)
	}
	if !got.CommitAt.Equal(commitAt) {
		t.Errorf("CommitAt = %v, want %v", got.CommitAt, commitAt)
	}
	wantCauses := []Cause{
		{Kind: "pending", ID: int64(pending.ID)},
		{Kind: "decision", ID: int64(decision.ID)},
		{Kind: "event", ID: int64(created)},
	}
	if !reflect.DeepEqual(got.Causes, wantCauses) {
		t.Errorf("Causes = %+v, want %+v", got.Causes, wantCauses)
	}
	wantMetrics := map[string]float64{"tokens": 1234.5, "handled-items": 3}
	if !reflect.DeepEqual(got.Metrics, wantMetrics) {
		t.Errorf("Metrics = %v, want %v", got.Metrics, wantMetrics)
	}

	plainRecord, ok := byID[plain]
	if !ok {
		t.Fatalf("replanned event %d missing from Events", plain)
	}
	if plainRecord.Reason != "" || !plainRecord.OccurredAt.IsZero() || !plainRecord.CommitAt.IsZero() {
		t.Errorf("plain event new fields = {reason:%q occurred_at:%v commit_at:%v}, want empty", plainRecord.Reason, plainRecord.OccurredAt, plainRecord.CommitAt)
	}
	if plainRecord.Causes == nil || len(plainRecord.Causes) != 0 {
		t.Errorf("plain event Causes = %#v, want empty non-nil slice", plainRecord.Causes)
	}
	wantPlainMetrics := map[string]float64{
		"plan-work-items":    0,
		"plan-longest-chain": 0,
		"plan-first-batch":   0,
	}
	if plainRecord.Metrics == nil || !reflect.DeepEqual(plainRecord.Metrics, wantPlainMetrics) {
		t.Errorf("plain event Metrics = %#v, want %v", plainRecord.Metrics, wantPlainMetrics)
	}

	var causeRows []eventCauseRow
	if err := f.db.Where("event_id = ?", eventID).Order("position ASC").Find(&causeRows).Error; err != nil {
		t.Fatalf("reading cause rows: %v", err)
	}
	if len(causeRows) != 3 {
		t.Fatalf("cause rows = %+v, want 3 deduplicated rows", causeRows)
	}
	for i, row := range causeRows {
		if row.Position != i+1 || row.Kind != wantCauses[i].Kind || row.Ref != wantCauses[i].ID {
			t.Errorf("cause row %d = %+v, want position %d kind %q ref %d", i, row, i+1, wantCauses[i].Kind, wantCauses[i].ID)
		}
	}

	if len(since) != 1 {
		t.Fatalf("EventsSince(submitted) returned %d events, want 1", len(since))
	}
	if !reflect.DeepEqual(since[0], got) {
		t.Errorf("EventsSince record = %+v, want %+v", since[0], got)
	}
}

// TestReportedContentDecisionSourceAndCorrectedAt checks Decision.Source and the latest correction time.
func TestReportedContentDecisionSourceAndCorrectedAt(t *testing.T) {
	t.Parallel()
	e := newDecEnv(t)
	sid := e.session("architect-a")
	unit := e.item(e.project, KindUnit, "unit", 0)
	firstID := e.ok("architect-a", decNamedArgs(unit, "q1"))
	at := e.f.clock.Now()
	eventID := EventID(firstID)
	if err := e.f.db.Exec(
		`INSERT INTO events (id, item_id, position, at, event) VALUES (?, ?, 1, ?, 'created')`,
		int64(firstID), int64(unit), at,
	).Error; err != nil {
		t.Fatalf("creating event with decision ID %d: %v", firstID, err)
	}

	userDecision := decisionRow{
		ProjectID: e.project,
		ItemID:    &unit,
		At:        at,
		By:        &sid,
		Source:    "user",
		Question:  "user question",
		Options:   "[]",
		Choice:    "yes",
	}
	if err := e.f.db.Create(&userDecision).Error; err != nil {
		t.Fatalf("creating user decision: %v", err)
	}
	thirdID, err := e.addDecision(Decision{Project: e.project, Question: "no corrections", By: sid})
	if err != nil {
		t.Fatalf("AddDecision without corrections: %v", err)
	}

	t1 := at.Add(time.Hour)
	t2 := at.Add(2 * time.Hour)
	t3 := at.Add(3 * time.Hour)
	t4 := at.Add(4 * time.Hour)
	insertCorrection := func(eventID *EventID, decisionID *DecisionID, at time.Time) {
		t.Helper()
		row := correctionRow{
			ProjectID:  e.project,
			EventID:    eventID,
			DecisionID: decisionID,
			At:         at,
			By:         &sid,
			Why:        "fix",
			Before:     `{"question":"old"}`,
		}
		if err := e.f.db.Create(&row).Error; err != nil {
			t.Fatalf("creating correction: %v", err)
		}
	}
	insertCorrection(nil, &firstID, t1)
	insertCorrection(nil, &firstID, t3)
	insertCorrection(nil, &userDecision.ID, t2)
	insertCorrection(&eventID, nil, t4)

	decisions := e.decisions(Filter{})
	byID := make(map[DecisionID]Decision, len(decisions))
	for _, decision := range decisions {
		byID[decision.ID] = decision
	}
	first := byID[firstID]
	if first.Source != "session" {
		t.Errorf("decided default source = %q, want session", first.Source)
	}
	if !first.CorrectedAt.Equal(t3) {
		t.Errorf("first decision CorrectedAt = %v, want latest %v", first.CorrectedAt, t3)
	}
	user := byID[userDecision.ID]
	if user.Source != "user" {
		t.Errorf("user decision source = %q, want user", user.Source)
	}
	if !user.CorrectedAt.Equal(t2) {
		t.Errorf("user decision CorrectedAt = %v, want %v", user.CorrectedAt, t2)
	}
	third := byID[thirdID]
	if third.Source != "session" {
		t.Errorf("third decision source = %q, want session", third.Source)
	}
	if !third.CorrectedAt.IsZero() {
		t.Errorf("uncorrected decision CorrectedAt = %v, want zero", third.CorrectedAt)
	}
}

// TestReportedContentDeleteKeepsRecords checks deletion keeps reason, causes and corrections.
func TestReportedContentDeleteKeepsRecords(t *testing.T) {
	t.Parallel()
	e := newUTEnv(t)
	sid := e.session("eng")
	unit := e.item(KindUnit, 0, "unit", 0)
	createdID := e.events(unit)[0].ID
	at := e.f.clock.Now()
	occurred := time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)
	commitAt := time.Date(2026, 1, 2, 1, 30, 0, 0, time.UTC)
	eventID := e.event(unit, newEvent{
		Item:       unit,
		Event:      EventSubmitted,
		Commit:     "abc1234",
		CommitAt:   commitAt,
		Reason:     "finished work",
		OccurredAt: occurred,
		Causes:     []Cause{{Kind: "event", ID: int64(createdID)}},
	})
	itemValue := unit
	eventValue := eventID
	if err := e.f.db.Create(&metricRow{
		ProjectID: e.project, ItemID: &itemValue, EventID: &eventValue,
		Name: "tokens", Value: 42, At: at,
	}).Error; err != nil {
		t.Fatalf("creating event metric: %v", err)
	}
	if err := e.f.db.Create(&segmentCommitRow{EventID: eventID, Commit: "abc1234"}).Error; err != nil {
		t.Fatalf("creating segment commit: %v", err)
	}
	if err := e.f.db.Create(&correctionRow{
		ProjectID: e.project, EventID: &eventValue, At: at, By: &sid, Why: "fix", Before: `{"reason":"finished work"}`,
	}).Error; err != nil {
		t.Fatalf("creating correction: %v", err)
	}

	dtDecode(t, dtDelete(t, e, "eng", eventID, "recorded by mistake"))

	row := dtEventRow(t, e, eventID)
	if row.DeletedAt == nil {
		t.Fatal("deleted event has nil deleted_at")
	}
	if row.Reason != "finished work" {
		t.Errorf("deleted event reason = %q, want finished work", row.Reason)
	}
	if row.OccurredAt == nil || !row.OccurredAt.Equal(occurred) {
		t.Errorf("deleted event occurred_at = %v, want %v", row.OccurredAt, occurred)
	}
	if row.CommitAt == nil || !row.CommitAt.Equal(commitAt) {
		t.Errorf("deleted event commit_at = %v, want %v", row.CommitAt, commitAt)
	}
	var causes []eventCauseRow
	if err := e.f.db.Where("event_id = ?", eventID).Order("position ASC").Find(&causes).Error; err != nil {
		t.Fatalf("reading causes of deleted event: %v", err)
	}
	if len(causes) != 1 || causes[0].Kind != "event" || causes[0].Ref != int64(createdID) {
		t.Errorf("causes after delete = %+v, want event %d", causes, createdID)
	}
	var corrections []correctionRow
	if err := e.f.db.Where("event_id = ?", eventID).Find(&corrections).Error; err != nil {
		t.Fatalf("reading corrections of deleted event: %v", err)
	}
	if len(corrections) != 1 || corrections[0].Before != `{"reason":"finished work"}` || corrections[0].Why != "fix" {
		t.Errorf("corrections after delete = %+v, want kept correction", corrections)
	}
	var metrics []metricRow
	if err := e.f.db.Where("event_id = ?", eventID).Find(&metrics).Error; err != nil {
		t.Fatalf("reading metrics of deleted event: %v", err)
	}
	if len(metrics) != 0 {
		t.Errorf("metrics after delete = %+v, want none", metrics)
	}
	var segments []segmentCommitRow
	if err := e.f.db.Where("event_id = ?", eventID).Find(&segments).Error; err != nil {
		t.Fatalf("reading segment commits of deleted event: %v", err)
	}
	if len(segments) != 0 {
		t.Errorf("segment commits after delete = %+v, want none", segments)
	}

	var events []EventRecord
	var item Item
	var derived Event
	var deletedRecord EventRecord
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var readErr error
		if events, readErr = e.f.svc.Events(tx, unit); readErr != nil {
			return readErr
		}
		if item, readErr = e.f.svc.Get(tx, unit); readErr != nil {
			return readErr
		}
		book, readErr := e.f.svc.loadBook(tx, unit)
		if readErr != nil {
			return readErr
		}
		derived = derive(book, unit).Status
		records, readErr := queryEventRecords(tx, []eventRow{row}, map[EventID]bool{})
		if readErr != nil {
			return readErr
		}
		deletedRecord = records[0]
		return nil
	})
	if err != nil {
		t.Fatalf("reading after delete: %v", err)
	}
	for _, record := range events {
		if record.ID == eventID {
			t.Errorf("deleted event %d returned by Events", eventID)
		}
	}
	if deletedRecord.CommitAt.IsZero() || !deletedRecord.CommitAt.Equal(commitAt) {
		t.Errorf("deleted EventRecord CommitAt = %v, want %v", deletedRecord.CommitAt, commitAt)
	}
	if item.Status != EventCreated {
		t.Errorf("item status after delete = %q, want %q", item.Status, EventCreated)
	}
	if derived != EventCreated {
		t.Errorf("derived status after delete = %q, want %q", derived, EventCreated)
	}
}

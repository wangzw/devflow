package ledger

import (
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

func waitsBoolPtr(value bool) *bool {
	return &value
}

func waitsSessionPtr(value session.SessionID) *session.SessionID {
	return &value
}

func waitsStringPtr(value string) *string {
	return &value
}

func waitsTimePtr(value time.Time) *time.Time {
	return &value
}

func waitsAddItem(t *testing.T, f *fixture, project external.ProjectID, kind Kind, parent ItemID, title string) ItemID {
	t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if parent != 0 {
		value := parent
		row.Parent = &value
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("creating item %q: %v", title, err)
	}
	return row.ID
}

func waitsOpenRow(project external.ProjectID, item ItemID, kind string, waitedSession session.SessionID, waitedItem ItemID, reason string, startedAt time.Time, startedBy session.SessionID) waitRow {
	return waitRowFromWait(Wait{
		Project:       project,
		Item:          item,
		Kind:          kind,
		WaitedSession: waitedSession,
		WaitedItem:    waitedItem,
		Reason:        reason,
		StartedAt:     startedAt,
		StartedBy:     startedBy,
	})
}

func waitsEndedRow(row waitRow, endedAt time.Time, endedBy session.SessionID, endedHow string, endOccurredAt time.Time) waitRow {
	row.EndedAt = waitsTimePtr(endedAt)
	if endedBy != 0 {
		row.EndedBy = waitsSessionPtr(endedBy)
	}
	row.EndedHow = waitsStringPtr(endedHow)
	if !endOccurredAt.IsZero() {
		row.EndOccurredAt = waitsTimePtr(endOccurredAt)
	}
	return row
}

func waitsInsertRow(t *testing.T, f *fixture, row waitRow) waitRow {
	t.Helper()
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("inserting wait row: %v", err)
	}
	return row
}

func waitsCreate(t *testing.T, f *fixture, w Wait) (Wait, bool) {
	t.Helper()
	var created Wait
	var duplicate bool
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		created, duplicate, err = createWait(tx, w)
		return err
	}); err != nil {
		t.Fatalf("creating wait: %v", err)
	}
	return created, duplicate
}

func waitsEnd(t *testing.T, f *fixture, id WaitID, endedAt time.Time, endedBy session.SessionID, endedHow string, endOccurredAt time.Time) {
	t.Helper()
	values := map[string]any{
		"ended_at":  endedAt,
		"ended_how": endedHow,
		"ended_by":  nil,
	}
	if endedBy != 0 {
		values["ended_by"] = endedBy
	}
	if !endOccurredAt.IsZero() {
		values["end_occurred_at"] = endOccurredAt
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Model(&waitRow{}).Where("id = ?", id).Updates(values).Error
	}); err != nil {
		t.Fatalf("ending wait %d: %v", id, err)
	}
}

func waitsQuery(t *testing.T, f *fixture, filter WaitFilter) []Wait {
	t.Helper()
	var waits []Wait
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		waits, err = f.svc.Waits(tx, filter)
		return err
	}); err != nil {
		t.Fatalf("reading waits: %v", err)
	}
	return waits
}

func waitsInProgress(t *testing.T, f *fixture) bool {
	t.Helper()
	var inProgress bool
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		inProgress, err = f.svc.InProgress(tx)
		return err
	}); err != nil {
		t.Fatalf("reading InProgress: %v", err)
	}
	return inProgress
}

func waitsLastRecorded(t *testing.T, f *fixture, id session.SessionID) time.Time {
	t.Helper()
	var recorded time.Time
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		recorded, err = f.svc.LastRecorded(tx, id)
		return err
	}); err != nil {
		t.Fatalf("reading LastRecorded(%d): %v", id, err)
	}
	return recorded
}

func waitsWaitIDs(waits []Wait) []WaitID {
	ids := make([]WaitID, len(waits))
	for i, w := range waits {
		ids[i] = w.ID
	}
	return ids
}

// TestWaitsMigrationTable checks the 0005 migration creates waits with its columns, primary key, foreign keys and indexes.
func TestWaitsMigrationTable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := (waitRow{}).TableName(); got != "waits" {
		t.Fatalf("waitRow table name = %q, want waits", got)
	}

	var applied []string
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT file FROM db_migrations WHERE module = ? AND file = ?`, ModuleName, "0005_waits.sql").
			Scan(&applied).Error
	}); err != nil {
		t.Fatalf("reading applied migrations: %v", err)
	}
	if !reflect.DeepEqual(applied, []string{"0005_waits.sql"}) {
		t.Fatalf("applied migration = %v, want 0005_waits.sql", applied)
	}

	var columns []struct {
		Name    string `gorm:"column:name"`
		NotNull int    `gorm:"column:notnull"`
		PK      int    `gorm:"column:pk"`
	}
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA table_info("waits")`).Scan(&columns).Error
	}); err != nil {
		t.Fatalf("reading waits columns: %v", err)
	}
	wantColumns := []string{
		"id", "project_id", "item_id", "kind", "waited_session_id", "waited_item_id",
		"reason", "started_at", "started_by", "start_occurred_at",
		"ended_at", "ended_by", "ended_how", "end_occurred_at",
	}
	gotColumns := make([]string, len(columns))
	notNull := make(map[string]int, len(columns))
	for i, column := range columns {
		gotColumns[i] = column.Name
		notNull[column.Name] = column.NotNull
	}
	if !reflect.DeepEqual(gotColumns, wantColumns) {
		t.Fatalf("waits columns = %v, want %v", gotColumns, wantColumns)
	}
	if columns[0].PK != 1 {
		t.Errorf("id primary key flag = %d, want 1", columns[0].PK)
	}
	for _, name := range []string{"project_id", "kind", "reason", "started_at", "started_by"} {
		if notNull[name] != 1 {
			t.Errorf("column %s NOT NULL flag = %d, want 1", name, notNull[name])
		}
	}
	for _, name := range []string{
		"item_id", "waited_session_id", "waited_item_id", "start_occurred_at",
		"ended_at", "ended_by", "ended_how", "end_occurred_at",
	} {
		if notNull[name] != 0 {
			t.Errorf("column %s NOT NULL flag = %d, want 0", name, notNull[name])
		}
	}

	var foreignKeys []struct {
		Table string `gorm:"column:table"`
		From  string `gorm:"column:from"`
		To    string `gorm:"column:to"`
	}
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA foreign_key_list("waits")`).Scan(&foreignKeys).Error
	}); err != nil {
		t.Fatalf("reading waits foreign keys: %v", err)
	}
	gotFK := make(map[string]string, len(foreignKeys))
	for _, fk := range foreignKeys {
		gotFK[fk.From] = fk.Table + "." + fk.To
	}
	wantFK := map[string]string{"item_id": "items.id", "waited_item_id": "items.id"}
	if !reflect.DeepEqual(gotFK, wantFK) {
		t.Fatalf("waits foreign keys = %v, want %v", gotFK, wantFK)
	}

	var indexes []string
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'waits' AND name LIKE 'idx_waits_%' ORDER BY name`).
			Scan(&indexes).Error
	}); err != nil {
		t.Fatalf("reading waits indexes: %v", err)
	}
	wantIndexes := []string{
		"idx_waits_ended_by_at", "idx_waits_item", "idx_waits_open",
		"idx_waits_project", "idx_waits_started_by_at", "idx_waits_waited_item",
	}
	if !reflect.DeepEqual(indexes, wantIndexes) {
		t.Fatalf("waits indexes = %v, want %v", indexes, wantIndexes)
	}
}

// TestWaitsRoundTripAndFields checks every wait kind stores and reads its fields, including empty optional columns.
func TestWaitsRoundTripAndFields(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	itemA := waitsAddItem(t, f, project, KindUnit, 0, "unit A")
	itemB := waitsAddItem(t, f, project, KindUnit, 0, "unit B")
	starter := f.sessions.add("engineer-1", project)
	answerer := f.sessions.add("architect-a", project)
	base := f.clock.Now()
	occurred := base.Add(-5 * time.Minute)

	if WaitAnswer != "answer" || WaitLoad != "load" || WaitConflict != "conflict" || WaitExternal != "external" {
		t.Fatalf("wait kinds = %q, %q, %q, %q", WaitAnswer, WaitLoad, WaitConflict, WaitExternal)
	}

	loadWait, duplicate := waitsCreate(t, f, Wait{
		Project:         project,
		Item:            itemA,
		Kind:            WaitLoad,
		Reason:          "tests use all cores",
		StartedAt:       base,
		StartedBy:       starter,
		StartOccurredAt: occurred,
	})
	if duplicate {
		t.Fatal("first load wait reported duplicate")
	}
	wantLoad := Wait{
		ID:              loadWait.ID,
		Project:         project,
		Item:            itemA,
		Kind:            WaitLoad,
		Reason:          "tests use all cores",
		StartedAt:       base,
		StartedBy:       starter,
		StartOccurredAt: occurred,
	}
	if loadWait.ID == 0 || !reflect.DeepEqual(loadWait, wantLoad) {
		t.Fatalf("created load wait = %+v, want %+v", loadWait, wantLoad)
	}
	if got := waitsQuery(t, f, WaitFilter{}); len(got) != 1 || !reflect.DeepEqual(got[0], wantLoad) {
		t.Fatalf("read load wait = %+v, want [%+v]", got, wantLoad)
	}

	answerWait, duplicate := waitsCreate(t, f, Wait{
		Project:       project,
		Kind:          WaitAnswer,
		WaitedSession: answerer,
		Reason:        "waiting for review answer",
		StartedAt:     base.Add(time.Minute),
		StartedBy:     starter,
	})
	if duplicate {
		t.Fatal("answer wait reported duplicate")
	}
	if answerWait.Item != 0 || answerWait.WaitedSession != answerer || answerWait.WaitedItem != 0 ||
		!answerWait.StartOccurredAt.IsZero() || answerWait.WaitedItem != 0 {
		t.Fatalf("answer wait = %+v, want no item and waited session architect-a", answerWait)
	}

	conflictWait, duplicate := waitsCreate(t, f, Wait{
		Project:    project,
		Item:       itemA,
		Kind:       WaitConflict,
		WaitedItem: itemB,
		Reason:     "same export format",
		StartedAt:  base.Add(2 * time.Minute),
		StartedBy:  starter,
	})
	if duplicate {
		t.Fatal("conflict wait reported duplicate")
	}
	if conflictWait.WaitedSession != 0 || conflictWait.WaitedItem != itemB {
		t.Fatalf("conflict wait = %+v, want waited item %d", conflictWait, itemB)
	}

	externalWait, duplicate := waitsCreate(t, f, Wait{
		Project:   project,
		Item:      itemA,
		Kind:      WaitExternal,
		Reason:    "waiting for CI infrastructure",
		StartedAt: base.Add(3 * time.Minute),
		StartedBy: starter,
	})
	if duplicate {
		t.Fatal("external wait reported duplicate")
	}
	if externalWait.WaitedSession != 0 || externalWait.WaitedItem != 0 {
		t.Fatalf("external wait = %+v, want no waited target", externalWait)
	}
	wantAll := []Wait{wantLoad, answerWait, conflictWait, externalWait}
	if got := waitsQuery(t, f, WaitFilter{}); !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("all waits = %+v, want %+v", got, wantAll)
	}

	type nullFlags struct {
		ItemIDNull          int `gorm:"column:item_id_null"`
		WaitedSessionIDNull int `gorm:"column:waited_session_id_null"`
		WaitedItemIDNull    int `gorm:"column:waited_item_id_null"`
		StartOccurredNull   int `gorm:"column:start_occurred_at_null"`
		EndedAtNull         int `gorm:"column:ended_at_null"`
		EndedByNull         int `gorm:"column:ended_by_null"`
		EndedHowNull        int `gorm:"column:ended_how_null"`
		EndOccurredNull     int `gorm:"column:end_occurred_at_null"`
	}
	readNulls := func(id WaitID) nullFlags {
		t.Helper()
		var flags nullFlags
		if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Raw(`SELECT item_id IS NULL AS item_id_null, waited_session_id IS NULL AS waited_session_id_null,
				waited_item_id IS NULL AS waited_item_id_null, start_occurred_at IS NULL AS start_occurred_at_null,
				ended_at IS NULL AS ended_at_null, ended_by IS NULL AS ended_by_null,
				ended_how IS NULL AS ended_how_null, end_occurred_at IS NULL AS end_occurred_at_null
				FROM waits WHERE id = ?`, id).Scan(&flags).Error
		}); err != nil {
			t.Fatalf("reading null flags for wait %d: %v", id, err)
		}
		return flags
	}
	if got, want := readNulls(answerWait.ID), (nullFlags{
		ItemIDNull: 1, WaitedSessionIDNull: 0, WaitedItemIDNull: 1, StartOccurredNull: 1,
		EndedAtNull: 1, EndedByNull: 1, EndedHowNull: 1, EndOccurredNull: 1,
	}); got != want {
		t.Errorf("answer wait null flags = %+v, want %+v", got, want)
	}
	if got, want := readNulls(loadWait.ID), (nullFlags{
		ItemIDNull: 0, WaitedSessionIDNull: 1, WaitedItemIDNull: 1, StartOccurredNull: 0,
		EndedAtNull: 1, EndedByNull: 1, EndedHowNull: 1, EndOccurredNull: 1,
	}); got != want {
		t.Errorf("load wait null flags = %+v, want %+v", got, want)
	}

	endedAt := base.Add(10 * time.Minute)
	waitsEnd(t, f, loadWait.ID, endedAt, starter, "self", base.Add(9*time.Minute))
	ended := waitsQuery(t, f, WaitFilter{Open: waitsBoolPtr(false)})
	if len(ended) != 1 {
		t.Fatalf("ended waits = %+v, want one", ended)
	}
	if ended[0].ID != loadWait.ID || !ended[0].EndedAt.Equal(endedAt) ||
		ended[0].EndedBy != starter || ended[0].EndedHow != "self" ||
		!ended[0].EndOccurredAt.Equal(base.Add(9*time.Minute)) {
		t.Errorf("ended wait = %+v, want ended by %d at %v with occurred time", ended[0], starter, endedAt)
	}
}

// TestWaitsFiltersOrderAndEmpty checks every filter, combinations, ID ordering, open state and non-nil empty results.
func TestWaitsFiltersOrderAndEmpty(t *testing.T) {
	t.Parallel()

	emptyFixture := newFixture(t)
	empty := waitsQuery(t, emptyFixture, WaitFilter{})
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty waits = %#v, want a non-nil empty slice", empty)
	}
	noMatch := waitsQuery(t, emptyFixture, WaitFilter{Kind: WaitLoad, Open: waitsBoolPtr(true)})
	if noMatch == nil || len(noMatch) != 0 {
		t.Fatalf("unmatched waits = %#v, want a non-nil empty slice", noMatch)
	}

	f := newFixture(t)
	p1 := f.external.addProject("example/app")
	p2 := f.external.addProject("example/other")
	itemA := waitsAddItem(t, f, p1, KindUnit, 0, "A")
	itemB := waitsAddItem(t, f, p1, KindUnit, 0, "B")
	itemD := waitsAddItem(t, f, p2, KindUnit, 0, "D")
	s1 := f.sessions.add("engineer-1", p1)
	s2 := f.sessions.add("architect-a", p1)
	base := f.clock.Now()

	rows := []waitRow{
		waitsEndedRow(waitsOpenRow(p1, itemA, WaitLoad, 0, 0, "load", base.Add(50*time.Minute), s1), base.Add(51*time.Minute), s1, "self", time.Time{}),
		waitsEndedRow(waitsOpenRow(p1, itemB, WaitAnswer, s2, 0, "answer", base.Add(40*time.Minute), s2), base.Add(41*time.Minute), 0, "service", time.Time{}),
		waitsOpenRow(p1, 0, WaitExternal, 0, 0, "external", base.Add(60*time.Minute), s2),
		waitsOpenRow(p2, itemD, WaitConflict, 0, itemA, "conflict", base.Add(30*time.Minute), s1),
		waitsOpenRow(p1, itemA, WaitAnswer, s2, 0, "answer", base.Add(20*time.Minute), s1),
		waitsOpenRow(p2, 0, WaitAnswer, s2, 0, "answer", base.Add(10*time.Minute), s1),
	}
	rows[0].ID = 10
	rows[1].ID = 20
	rows[2].ID = 5
	rows[3].ID = 25
	rows[4].ID = 30
	rows[5].ID = 40
	for _, row := range rows {
		waitsInsertRow(t, f, row)
	}

	ids := func(filter WaitFilter) []WaitID {
		t.Helper()
		return waitsWaitIDs(waitsQuery(t, f, filter))
	}
	cases := []struct {
		name   string
		filter WaitFilter
		want   []WaitID
	}{
		{"all", WaitFilter{}, []WaitID{5, 10, 20, 25, 30, 40}},
		{"project p1", WaitFilter{Project: p1}, []WaitID{5, 10, 20, 30}},
		{"project p2", WaitFilter{Project: p2}, []WaitID{25, 40}},
		{"item A", WaitFilter{Item: itemA}, []WaitID{10, 30}},
		{"item B", WaitFilter{Item: itemB}, []WaitID{20}},
		{"item D", WaitFilter{Item: itemD}, []WaitID{25}},
		{"kind answer", WaitFilter{Kind: WaitAnswer}, []WaitID{20, 30, 40}},
		{"kind load", WaitFilter{Kind: WaitLoad}, []WaitID{10}},
		{"kind conflict", WaitFilter{Kind: WaitConflict}, []WaitID{25}},
		{"by s1", WaitFilter{StartedBy: s1}, []WaitID{10, 25, 30, 40}},
		{"by s2", WaitFilter{StartedBy: s2}, []WaitID{5, 20}},
		{"open", WaitFilter{Open: waitsBoolPtr(true)}, []WaitID{5, 25, 30, 40}},
		{"ended", WaitFilter{Open: waitsBoolPtr(false)}, []WaitID{10, 20}},
		{"combined", WaitFilter{Project: p1, Item: itemA, Kind: WaitAnswer, StartedBy: s1, Open: waitsBoolPtr(true)}, []WaitID{30}},
		{"no match", WaitFilter{Project: p2, Kind: WaitLoad}, []WaitID{}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := ids(tc.filter)
			if len(got) != len(tc.want) || (len(got) > 0 && !reflect.DeepEqual(got, tc.want)) {
				t.Fatalf("wait IDs = %v, want %v", got, tc.want)
			}
		})
	}

	ended := waitsQuery(t, f, WaitFilter{Open: waitsBoolPtr(false)})
	if len(ended) != 2 {
		t.Fatalf("ended waits = %+v, want two", ended)
	}
	if ended[0].ID != 10 || ended[0].EndedBy != s1 || ended[0].EndedHow != "self" || ended[0].EndedAt.IsZero() {
		t.Errorf("self-ended wait = %+v", ended[0])
	}
	if ended[1].ID != 20 || ended[1].EndedBy != 0 || ended[1].EndedHow != "service" ||
		ended[1].EndedAt.IsZero() || !ended[1].EndOccurredAt.IsZero() {
		t.Errorf("service-ended wait = %+v", ended[1])
	}
	open := waitsQuery(t, f, WaitFilter{Open: waitsBoolPtr(true)})
	for _, w := range open {
		if !w.EndedAt.IsZero() || w.EndedBy != 0 || w.EndedHow != "" || !w.EndOccurredAt.IsZero() {
			t.Errorf("open wait %d has end fields: %+v", w.ID, w)
		}
	}
}

// TestWaitsCreateIdentityAndDuplicate checks duplicate detection uses starter, project, item, kind and wait target only.
func TestWaitsCreateIdentityAndDuplicate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p1 := f.external.addProject("example/app")
	p2 := f.external.addProject("example/other")
	itemA := waitsAddItem(t, f, p1, KindUnit, 0, "A")
	itemB := waitsAddItem(t, f, p1, KindUnit, 0, "B")
	itemC := waitsAddItem(t, f, p2, KindUnit, 0, "C")
	s1 := f.sessions.add("engineer-1", p1)
	s2 := f.sessions.add("architect-a", p1)
	s3 := f.sessions.add("engineer-2", p1)
	base := f.clock.Now()
	originalOccurred := base.Add(-2 * time.Minute)

	first, duplicate := waitsCreate(t, f, Wait{
		Project:         p1,
		Item:            itemA,
		Kind:            WaitAnswer,
		WaitedSession:   s2,
		Reason:          "first reason",
		StartedAt:       base,
		StartedBy:       s1,
		StartOccurredAt: originalOccurred,
	})
	if duplicate || first.ID == 0 {
		t.Fatalf("first create = %+v, duplicate=%t", first, duplicate)
	}
	retry, duplicate := waitsCreate(t, f, Wait{
		Project:         p1,
		Item:            itemA,
		Kind:            WaitAnswer,
		WaitedSession:   s2,
		Reason:          "different reason",
		StartedAt:       base.Add(time.Hour),
		StartedBy:       s1,
		StartOccurredAt: base.Add(30 * time.Minute),
	})
	if !duplicate {
		t.Fatalf("retry create = %+v, want duplicate", retry)
	}
	if !reflect.DeepEqual(retry, first) {
		t.Fatalf("retry result = %+v, want original %+v", retry, first)
	}

	otherStarter, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "other starter", StartedAt: base, StartedBy: s3,
	})
	if duplicate || otherStarter.ID == first.ID {
		t.Fatalf("different starter = %+v, duplicate=%t", otherStarter, duplicate)
	}
	otherItem, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemB, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "other item", StartedAt: base, StartedBy: s1,
	})
	if duplicate || otherItem.ID == first.ID {
		t.Fatalf("different item = %+v, duplicate=%t", otherItem, duplicate)
	}
	otherKind, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitLoad,
		Reason: "other kind", StartedAt: base, StartedBy: s1,
	})
	if duplicate || otherKind.ID == first.ID {
		t.Fatalf("different kind = %+v, duplicate=%t", otherKind, duplicate)
	}
	loadAgain, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitLoad,
		Reason: "load retry", StartedAt: base.Add(time.Minute), StartedBy: s1,
	})
	if !duplicate || loadAgain.ID != otherKind.ID {
		t.Fatalf("load retry = %+v, duplicate=%t; want original %d", loadAgain, duplicate, otherKind.ID)
	}

	otherWaitedSession, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitAnswer, WaitedSession: s3,
		Reason: "other waited session", StartedAt: base, StartedBy: s1,
	})
	if duplicate || otherWaitedSession.ID == first.ID {
		t.Fatalf("different waited session = %+v, duplicate=%t", otherWaitedSession, duplicate)
	}

	conflict, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitConflict, WaitedItem: itemB,
		Reason: "conflict", StartedAt: base, StartedBy: s1,
	})
	if duplicate {
		t.Fatalf("first conflict = %+v, duplicate=%t", conflict, duplicate)
	}
	conflictRetry, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitConflict, WaitedItem: itemB,
		Reason: "conflict retry", StartedAt: base.Add(time.Minute), StartedBy: s1,
	})
	if !duplicate || conflictRetry.ID != conflict.ID {
		t.Fatalf("conflict retry = %+v, duplicate=%t; want original %d", conflictRetry, duplicate, conflict.ID)
	}
	otherConflict, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitConflict, WaitedItem: itemC,
		Reason: "other conflict target", StartedAt: base, StartedBy: s1,
	})
	if duplicate || otherConflict.ID == conflict.ID {
		t.Fatalf("different conflict target = %+v, duplicate=%t", otherConflict, duplicate)
	}

	itemlessP1, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "project one answer", StartedAt: base, StartedBy: s1,
	})
	if duplicate {
		t.Fatalf("first item-less answer = %+v, duplicate=%t", itemlessP1, duplicate)
	}
	itemlessP1Retry, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "project one retry", StartedAt: base.Add(time.Minute), StartedBy: s1,
	})
	if !duplicate || itemlessP1Retry.ID != itemlessP1.ID {
		t.Fatalf("item-less retry = %+v, duplicate=%t; want original %d", itemlessP1Retry, duplicate, itemlessP1.ID)
	}
	itemlessP2, duplicate := waitsCreate(t, f, Wait{
		Project: p2, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "project two answer", StartedAt: base, StartedBy: s1,
	})
	if duplicate || itemlessP2.ID == itemlessP1.ID {
		t.Fatalf("item-less answer in other project = %+v, duplicate=%t", itemlessP2, duplicate)
	}

	waitsEnd(t, f, first.ID, base.Add(2*time.Hour), s1, "self", time.Time{})
	afterEnd, duplicate := waitsCreate(t, f, Wait{
		Project: p1, Item: itemA, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "new after end", StartedAt: base.Add(3 * time.Hour), StartedBy: s1,
	})
	if duplicate || afterEnd.ID == first.ID {
		t.Fatalf("create after end = %+v, duplicate=%t; want a new wait", afterEnd, duplicate)
	}

	var count int64
	if err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Model(&waitRow{}).Count(&count).Error
	}); err != nil {
		t.Fatalf("counting waits: %v", err)
	}
	wantCount := int64(10)
	if count != wantCount {
		t.Fatalf("wait row count = %d, want %d", count, wantCount)
	}
}

// TestWaitsInProgress checks InProgress across projects, work items, ended units and deleted events.
func TestWaitsInProgress(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		want  bool
	}{
		{
			name:  "empty ledger",
			setup: func(*testing.T, *fixture) {},
		},
		{
			name: "unit created",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				f.event(t, "", newEvent{Item: unit, Event: EventCreated})
			},
		},
		{
			name: "unit started",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				f.event(t, "", newEvent{Item: unit, Event: EventCreated})
				f.event(t, "", newEvent{Item: unit, Event: EventDispatched})
				f.event(t, "", newEvent{Item: unit, Event: EventStarted})
			},
			want: true,
		},
		{
			name: "unit returned",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventReturned} {
					f.event(t, "", newEvent{Item: unit, Event: event})
				}
			},
		},
		{
			name: "unit restarted",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventReturned, EventStarted} {
					f.event(t, "", newEvent{Item: unit, Event: event})
				}
			},
			want: true,
		},
		{
			name: "unit landed",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventLanded} {
					f.event(t, "", newEvent{Item: unit, Event: event})
				}
			},
		},
		{
			name: "unit reopened",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventLanded, EventReopened} {
					f.event(t, "", newEvent{Item: unit, Event: event})
				}
			},
		},
		{
			name: "unit withdrawn",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventWithdrawn} {
					f.event(t, "", newEvent{Item: unit, Event: event})
				}
			},
		},
		{
			name: "task",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				task := waitsAddItem(t, f, p, KindTask, 0, "task")
				f.event(t, "", newEvent{Item: task, Event: EventCreated})
			},
		},
		{
			name: "work item started",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				work := waitsAddItem(t, f, p, KindWorkItem, unit, "work")
				f.event(t, "", newEvent{Item: unit, Event: EventCreated})
				f.event(t, "", newEvent{Item: work, Event: EventCreated})
				f.event(t, "", newEvent{Item: work, Event: EventStarted})
			},
			want: true,
		},
		{
			name: "work item on ended unit",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				work := waitsAddItem(t, f, p, KindWorkItem, unit, "work")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventLanded} {
					f.event(t, "", newEvent{Item: unit, Event: event})
				}
				f.event(t, "", newEvent{Item: work, Event: EventCreated})
				f.event(t, "", newEvent{Item: work, Event: EventStarted})
			},
		},
		{
			name: "work item on withdrawn unit",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				work := waitsAddItem(t, f, p, KindWorkItem, unit, "work")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventWithdrawn} {
					f.event(t, "", newEvent{Item: unit, Event: event})
				}
				f.event(t, "", newEvent{Item: work, Event: EventCreated})
				f.event(t, "", newEvent{Item: work, Event: EventStarted})
			},
		},
		{
			name: "work item completed",
			setup: func(t *testing.T, f *fixture) {
				p := f.external.addProject("example/app")
				unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
				work := waitsAddItem(t, f, p, KindWorkItem, unit, "work")
				f.event(t, "", newEvent{Item: unit, Event: EventCreated})
				for _, event := range []Event{EventCreated, EventStarted, EventCompleted} {
					f.event(t, "", newEvent{Item: work, Event: event})
				}
			},
		},
		{
			name: "second project in progress",
			setup: func(t *testing.T, f *fixture) {
				p1 := f.external.addProject("example/app")
				p2 := f.external.addProject("example/other")
				ended := waitsAddItem(t, f, p1, KindUnit, 0, "ended")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted, EventLanded} {
					f.event(t, "", newEvent{Item: ended, Event: event})
				}
				active := waitsAddItem(t, f, p2, KindUnit, 0, "active")
				for _, event := range []Event{EventCreated, EventDispatched, EventStarted} {
					f.event(t, "", newEvent{Item: active, Event: event})
				}
			},
			want: true,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			tc.setup(t, f)
			if got := waitsInProgress(t, f); got != tc.want {
				t.Fatalf("InProgress = %t, want %t", got, tc.want)
			}
		})
	}

	t.Run("deleted landing leaves unit in progress", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		p := f.external.addProject("example/app")
		unit := waitsAddItem(t, f, p, KindUnit, 0, "unit")
		f.event(t, "", newEvent{Item: unit, Event: EventCreated})
		f.event(t, "", newEvent{Item: unit, Event: EventDispatched})
		f.event(t, "", newEvent{Item: unit, Event: EventStarted})
		landed := f.event(t, "", newEvent{Item: unit, Event: EventLanded})
		if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Model(&eventRow{}).Where("id = ?", landed).
				Updates(map[string]any{"deleted_at": f.clock.Now(), "delete_reason": "wrong event"}).Error
		}); err != nil {
			t.Fatalf("deleting landed event: %v", err)
		}
		if !waitsInProgress(t, f) {
			t.Fatal("InProgress = false after deleting the landing event, want true")
		}
	})
}

func waitsAddChange(t *testing.T, f *fixture, project external.ProjectID, by session.SessionID, at time.Time) {
	t.Helper()
	row := changeRow{
		ProjectID: project,
		Kind:      ChangeEvent,
		At:        at,
		By:        waitsSessionPtr(by),
		Data:      `{"event":"started","backfilled":false}`,
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("creating change: %v", err)
	}
}

func waitsAddDecision(t *testing.T, f *fixture, project external.ProjectID, by session.SessionID, at time.Time) {
	t.Helper()
	row := decisionRow{
		ProjectID: project,
		At:        at,
		By:        waitsSessionPtr(by),
		Question:  "question",
	}
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		t.Fatalf("creating decision: %v", err)
	}
}

// TestWaitsLastRecorded checks LastRecorded includes wait starts and session ends and ignores service ends.
func TestWaitsLastRecorded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	s1 := f.sessions.add("engineer-1", project)
	s2 := f.sessions.add("architect-a", project)
	s3 := f.sessions.add("architect-b", project)
	s4 := f.sessions.add("engineer-2", project)
	s5 := f.sessions.add("change-latest", project)
	s6 := f.sessions.add("wait-start-latest", project)
	s7 := f.sessions.add("wait-end-latest", project)
	s8 := f.sessions.add("service-ended", project)
	s9 := f.sessions.add("wait-before-decision", project)
	s10 := f.sessions.add("wait-before-change", project)
	base := f.clock.Now()

	if _, duplicate := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitLoad, Reason: "load",
		StartedAt: base.Add(10 * time.Minute), StartedBy: s1,
	}); duplicate {
		t.Fatal("creating wait w1 reported duplicate")
	}
	w2, duplicate := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "answer", StartedAt: base.Add(5 * time.Minute), StartedBy: s2,
		StartOccurredAt: base.Add(300 * time.Minute),
	})
	if duplicate {
		t.Fatal("creating wait w2 reported duplicate")
	}
	waitsEnd(t, f, w2.ID, base.Add(20*time.Minute), s3, "other", time.Time{})

	w3, duplicate := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitExternal, Reason: "service ended",
		StartedAt: base.Add(15 * time.Minute), StartedBy: s1,
	})
	if duplicate {
		t.Fatal("creating wait w3 reported duplicate")
	}
	waitsEnd(t, f, w3.ID, base.Add(100*time.Minute), 0, "service", time.Time{})

	w4, duplicate := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitExternal, Reason: "external",
		StartedAt: base.Add(30 * time.Minute), StartedBy: s4,
	})
	if duplicate {
		t.Fatal("creating wait w4 reported duplicate")
	}
	waitsEnd(t, f, w4.ID, base.Add(40*time.Minute), s4, "self", time.Time{})

	waitsAddDecision(t, f, project, s5, base.Add(35*time.Minute))
	waitsAddChange(t, f, project, s5, base.Add(50*time.Minute))

	waitsAddChange(t, f, project, s6, base.Add(5*time.Minute))
	if _, dup := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitLoad, Reason: "later start",
		StartedAt: base.Add(60 * time.Minute), StartedBy: s6,
	}); dup {
		t.Fatal("creating wait for s6 reported duplicate")
	}

	waitsAddChange(t, f, project, s7, base.Add(5*time.Minute))
	w7, duplicate := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitAnswer, WaitedSession: s2,
		Reason: "ended by s7", StartedAt: base.Add(1 * time.Minute), StartedBy: s1,
	})
	if duplicate {
		t.Fatal("creating wait w7 reported duplicate")
	}
	waitsEnd(t, f, w7.ID, base.Add(70*time.Minute), s7, "other", time.Time{})

	w8, duplicate := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitLoad, Reason: "service end only",
		StartedAt: base.Add(2 * time.Minute), StartedBy: s8,
	})
	if duplicate {
		t.Fatal("creating wait w8 reported duplicate")
	}
	waitsEnd(t, f, w8.ID, base.Add(200*time.Minute), 0, "service", time.Time{})

	if _, dup := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitLoad, Reason: "before later decision",
		StartedAt: base.Add(10 * time.Minute), StartedBy: s9,
	}); dup {
		t.Fatal("creating wait for s9 reported duplicate")
	}
	waitsAddDecision(t, f, project, s9, base.Add(80*time.Minute))

	w10, dup := waitsCreate(t, f, Wait{
		Project: project, Kind: WaitLoad, Reason: "before later change",
		StartedAt: base.Add(12 * time.Minute), StartedBy: s10,
	})
	if dup {
		t.Fatal("creating wait for s10 reported duplicate")
	}
	waitsEnd(t, f, w10.ID, base.Add(20*time.Minute), s10, "self", time.Time{})
	waitsAddChange(t, f, project, s10, base.Add(85*time.Minute))

	cases := []struct {
		name string
		id   session.SessionID
		want time.Time
	}{
		{"service end does not count under starter", s1, base.Add(15 * time.Minute)},
		{"started wait counts registered start not occurred time", s2, base.Add(5 * time.Minute)},
		{"other session ended wait counts end", s3, base.Add(20 * time.Minute)},
		{"self ended wait counts latest end", s4, base.Add(40 * time.Minute)},
		{"change later than decision and no wait", s5, base.Add(50 * time.Minute)},
		{"wait start later than change", s6, base.Add(60 * time.Minute)},
		{"ending another session wait counts end", s7, base.Add(70 * time.Minute)},
		{"service ended wait leaves only start", s8, base.Add(2 * time.Minute)},
		{"decision later than wait start", s9, base.Add(80 * time.Minute)},
		{"change later than wait start and end", s10, base.Add(85 * time.Minute)},
		{"unknown session", session.SessionID(999), time.Time{}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := waitsLastRecorded(t, f, tc.id)
			if !got.Equal(tc.want) {
				t.Fatalf("LastRecorded = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestWaitsQueryFailures checks query failures are returned as errors rather than empty or false results.
func TestWaitsQueryFailures(t *testing.T) {
	t.Parallel()

	t.Run("Waits", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		const name = "ledger-test-fail-waits-read"
		if err := f.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "waits" {
				tx.AddError(errors.New("injected waits read failure"))
			}
		}); err != nil {
			t.Fatalf("registering waits read failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Query().Remove(name); err != nil {
				t.Errorf("removing waits read failure: %v", err)
			}
		})
		var waits []Wait
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			var readErr error
			waits, readErr = f.svc.Waits(tx, WaitFilter{})
			return readErr
		})
		if err == nil || !strings.Contains(err.Error(), "injected waits read failure") {
			t.Fatalf("Waits error = %v, want injected waits read failure", err)
		}
		if waits != nil {
			t.Errorf("Waits on failure = %#v, want nil", waits)
		}
	})

	t.Run("InProgress items", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		const name = "ledger-test-fail-inprogress-items"
		if err := f.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "items" {
				tx.AddError(errors.New("injected items read failure"))
			}
		}); err != nil {
			t.Fatalf("registering items read failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Query().Remove(name); err != nil {
				t.Errorf("removing items read failure: %v", err)
			}
		})
		var got bool
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			var readErr error
			got, readErr = f.svc.InProgress(tx)
			return readErr
		})
		if err == nil || !strings.Contains(err.Error(), "injected items read failure") {
			t.Fatalf("InProgress error = %v, want injected items read failure", err)
		}
		if got {
			t.Error("InProgress on failure = true, want false with error")
		}
	})

	t.Run("InProgress events", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		project := f.external.addProject("example/app")
		unit := waitsAddItem(t, f, project, KindUnit, 0, "unit")
		f.event(t, "", newEvent{Item: unit, Event: EventCreated})
		f.event(t, "", newEvent{Item: unit, Event: EventStarted})
		const name = "ledger-test-fail-inprogress-events"
		inject := func(tx *gorm.DB) {
			if tx.Statement != nil && strings.Contains(tx.Statement.SQL.String(), "FROM events") {
				tx.AddError(errors.New("injected events read failure"))
			}
		}
		if err := f.db.Callback().Row().Before("gorm:row").Register(name, inject); err != nil {
			t.Fatalf("registering events read failure: %v", err)
		}
		t.Cleanup(func() {
			if err := f.db.Callback().Row().Remove(name); err != nil {
				t.Errorf("removing events read failure: %v", err)
			}
		})
		var got bool
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			var readErr error
			got, readErr = f.svc.InProgress(tx)
			return readErr
		})
		if err == nil || !strings.Contains(err.Error(), "injected events read failure") {
			t.Fatalf("InProgress error = %v, want injected events read failure", err)
		}
		if got {
			t.Error("InProgress on failure = true, want false with error")
		}
	})

	for _, tc := range []struct {
		name   string
		failOn int32
	}{
		{"wait starts query", 1},
		{"wait ends query", 2},
	} {
		tc := tc
		t.Run("LastRecorded "+tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			project := f.external.addProject("example/app")
			id := f.sessions.add("engineer-1", project)
			name := "ledger-test-fail-lastrecorded-" + strings.ReplaceAll(tc.name, " ", "-")
			var queries atomic.Int32
			if err := f.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
				if tx.Statement != nil && tx.Statement.Table == "waits" {
					if queries.Add(1) == tc.failOn {
						tx.AddError(errors.New("injected waits read failure"))
					}
				}
			}); err != nil {
				t.Fatalf("registering waits read failure: %v", err)
			}
			t.Cleanup(func() {
				if err := f.db.Callback().Query().Remove(name); err != nil {
					t.Errorf("removing waits read failure: %v", err)
				}
			})
			var recorded time.Time
			err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
				var readErr error
				recorded, readErr = f.svc.LastRecorded(tx, id)
				return readErr
			})
			if err == nil || !strings.Contains(err.Error(), "injected waits read failure") {
				t.Fatalf("LastRecorded error = %v, want injected waits read failure on %s", err, tc.name)
			}
			if !recorded.IsZero() {
				t.Errorf("LastRecorded on failure = %v, want zero time", recorded)
			}
			if got := queries.Load(); got != tc.failOn {
				t.Errorf("waits queries = %d, want failure on query %d", got, tc.failOn)
			}
		})
	}
}

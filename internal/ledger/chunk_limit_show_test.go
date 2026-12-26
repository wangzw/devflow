package ledger

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
)

// chunkInsertSeries inserts count rows with explicit values derived from the
// global 0-based row index i in batches, so bulk fixtures avoid per-row binds.
func chunkInsertSeries(tx *gorm.DB, table, columns, selectList string, count int, args ...any) error {
	const batch = 10000
	for start := 0; start < count; start += batch {
		end := min(start+batch, count)
		query := "WITH RECURSIVE seq(i) AS (SELECT ? UNION ALL SELECT i + 1 FROM seq WHERE i + 1 < ?) " +
			"INSERT INTO " + table + " (" + columns + ") SELECT " + selectList + " FROM seq"
		batchArgs := append([]any{start, end}, args...)
		if err := tx.Exec(query, batchArgs...).Error; err != nil {
			return err
		}
	}
	return nil
}

const (
	chunkTestChunkSize = 250
	// chunkVarLimit stands in for SQLite's bound-variable limit in chunk fixtures.
	chunkVarLimit = 999
	chunkCount    = 1001
)

// TestDefaultSQLIDChunkSizeFitsSQLiteVariableLimit checks that a production
// chunk plus the most non-ID variables a chunk statement may bind under
// chunkVarLimit stays below SQLite's bound-variable limit.
func TestDefaultSQLIDChunkSizeFitsSQLiteVariableLimit(t *testing.T) {
	t.Parallel()
	const sqliteMaxVariables = 32766
	nonID := chunkVarLimit - chunkTestChunkSize
	if total := defaultSQLIDChunkSize + nonID; total >= sqliteMaxVariables {
		t.Fatalf("defaultSQLIDChunkSize %d + %d non-ID variables = %d, want below %d",
			defaultSQLIDChunkSize, nonID, total, sqliteMaxVariables)
	}
}

// chunkLimitVars fails t whenever a statement on db binds more than
// chunkVarLimit variables.
func chunkLimitVars(t testing.TB, db *gorm.DB) {
	t.Helper()
	const name = "ledger-test:variable-limit"
	check := func(tx *gorm.DB) {
		if n := len(tx.Statement.Vars); n > chunkVarLimit {
			t.Errorf("statement binds %d variables, over the limit of %d: %s",
				n, chunkVarLimit, tx.Statement.SQL.String())
		}
	}
	callbacks := db.Callback()
	for _, err := range []error{
		callbacks.Query().After("gorm:query").Register(name, check),
		callbacks.Row().After("gorm:row").Register(name, check),
		callbacks.Raw().After("gorm:raw").Register(name, check),
		callbacks.Create().After("gorm:create").Register(name, check),
		callbacks.Update().After("gorm:update").Register(name, check),
		callbacks.Delete().After("gorm:delete").Register(name, check),
	} {
		if err != nil {
			t.Fatalf("registering the variable limit callback: %v", err)
		}
	}
}

// chunkPrepareDB limits each statement of the fixture to chunkVarLimit bound
// variables and reuses prepared statements for repeated chunk queries of the
// same shape without changing query semantics.
func chunkPrepareDB(t testing.TB, f *fixture) *fixture {
	t.Helper()
	chunkLimitVars(t, f.db)
	prepared := f.db.Session(&gorm.Session{PrepareStmt: true})
	f.db = prepared
	if f.svc != nil {
		f.svc.db = prepared
	}
	return f
}

func chunkFixture(t testing.TB) *fixture {
	t.Helper()
	return chunkPrepareDB(t, newFixture(t))
}

func chunkInsertRows(tx *gorm.DB, table, columns string, width, count int, values func(int) []any) error {
	batch := chunkVarLimit / width
	for start := 0; start < count; start += batch {
		n := min(batch, count-start)
		var b strings.Builder
		b.WriteString("INSERT INTO " + table + " (" + columns + ") VALUES ")
		args := make([]any, 0, n*width)
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteByte('(')
			for j := 0; j < width; j++ {
				if j > 0 {
					b.WriteString(", ")
				}
				b.WriteByte('?')
			}
			b.WriteByte(')')
			args = append(args, values(start+i)...)
		}
		if err := tx.Exec(b.String(), args...).Error; err != nil {
			return err
		}
	}
	return nil
}

// TestChunkShowEventsCausesAndCorrectionsOverVariableLimit checks showEvents
// resolves causes and loads corrections when an item has more events than the
// bound-variable limit.
func TestChunkShowEventsCausesAndCorrectionsOverVariableLimit(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	chunkPrepareDB(t, e.f)
	unit := queryAddItem(t, e.f, itemRow{ProjectID: e.app, Kind: KindUnit, Title: "bulk events"})
	const count = chunkCount
	boundary := int64(sqlIDChunkSize)
	at := e.f.clock.Now()
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		if err := chunkInsertSeries(tx, "events", "id, item_id, position, at, event",
			"? + i, ?, ? + i, ?, ?", count,
			int64(1), int64(unit), 1, at, string(EventCompleted)); err != nil {
			return err
		}
		causes := [][2]int64{{1, 2}, {boundary, boundary + 1}, {boundary + 1, boundary}, {count, 1}}
		if err := chunkInsertRows(tx, "event_causes", "event_id, position, kind, ref", 4, len(causes), func(i int) []any {
			return []any{causes[i][0], 1, causeKindEvent, causes[i][1]}
		}); err != nil {
			return err
		}
		eventOne, eventBoundary, eventAfter, eventLast := EventID(1), EventID(boundary), EventID(boundary+1), EventID(count)
		rows := []correctionRow{
			{ProjectID: e.app, EventID: &eventOne, At: at.Add(2 * time.Minute), Why: "late first", Before: `{"note":"old"}`},
			{ProjectID: e.app, EventID: &eventOne, At: at.Add(time.Minute), Why: "early second", Before: `{"note":"old"}`},
			{ProjectID: e.app, EventID: &eventBoundary, At: at, Why: "boundary", Before: `{"note":"old"}`},
			{ProjectID: e.app, EventID: &eventAfter, At: at, Why: "after", Before: `{"note":"old"}`},
			{ProjectID: e.app, EventID: &eventLast, At: at, Why: "last", Before: `{"note":"old"}`},
		}
		for i := range rows {
			if err := tx.Create(&rows[i]).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding showEvents data: %v", err)
	}

	shown, err := e.f.svc.showEvents(e.f.db, unit)
	if err != nil {
		t.Fatalf("showEvents over variable limit: %v", err)
	}
	if len(shown) != count {
		t.Fatalf("shown events = %d, want %d", len(shown), count)
	}
	for _, i := range []int{0, sqlIDChunkSize - 1, sqlIDChunkSize, count - 1} {
		if shown[i].ID != int64(i+1) {
			t.Fatalf("shown[%d].ID = %d, want %d", i, shown[i].ID, i+1)
		}
	}
	if cause := shown[0].Causes; len(cause) != 1 || cause[0].Kind != causeKindEvent ||
		cause[0].ID != 2 || !strings.Contains(cause[0].Text, "example/app") {
		t.Fatalf("event 1 causes = %+v, want event 2 with resolved text", shown[0].Causes)
	}
	if cause := shown[count-1].Causes; len(cause) != 1 || cause[0].ID != 1 {
		t.Fatalf("last event causes = %+v, want event 1", shown[count-1].Causes)
	}
	corrections := shown[0].Corrections
	if len(corrections) != 2 || corrections[0].Why != "late first" || corrections[1].Why != "early second" {
		t.Fatalf("event 1 corrections = %+v, want write order late first then early second", corrections)
	}
	for _, i := range []int{sqlIDChunkSize - 1, sqlIDChunkSize, count - 1} {
		if len(shown[i].Corrections) != 1 {
			t.Fatalf("shown[%d] corrections = %+v, want one", i, shown[i].Corrections)
		}
	}
}

// TestChunkRecordDuplicateUsesOriginalEventContentOverVariableLimit checks
// record duplicate detection reads originally registered content when an item
// has more events than the bound-variable limit.
func TestChunkRecordDuplicateUsesOriginalEventContentOverVariableLimit(t *testing.T) {
	t.Parallel()
	e := newRecEnv(t)
	chunkPrepareDB(t, e.f)
	unit := e.item(KindUnit, 0, "many notes", 0)
	const count = chunkCount
	const firstID = 1000
	lastID := EventID(firstID + count - 1)
	at := e.f.clock.Now()
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		if err := chunkInsertSeries(tx, "events", "id, item_id, position, at, event, note",
			"? + i, ?, ? + i, ?, ?, CASE WHEN i = ? THEN 'second' ELSE 'other' END", count,
			int64(firstID), int64(unit), 2, at, string(EventCompleted), count-1); err != nil {
			return err
		}
		return tx.Create(&correctionRow{
			ProjectID: e.project, EventID: &lastID, At: at.Add(time.Minute),
			Why: "fix note", Before: `{"note":"first"}`,
		}).Error
	}); err != nil {
		t.Fatalf("seeding record data: %v", err)
	}

	originalEvents := make([]bookEvent, 0, count+1)
	originalEvents = append(originalEvents, bookEvent{ID: 1, Event: EventCreated})
	for i := 0; i < count; i++ {
		originalEvents = append(originalEvents, bookEvent{ID: EventID(firstID + i), Event: EventCompleted})
	}
	original, err := loadOriginalEventContent(e.f.db, originalEvents)
	if err != nil {
		t.Fatalf("loadOriginalEventContent over variable limit: %v", err)
	}
	if got := original[len(original)-1].Note; got != "first" {
		t.Fatalf("original last event note = %q, want first", got)
	}

	res := e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventCompleted, Note: "first",
	})
	if res.Status < 200 || res.Status >= 300 {
		t.Fatalf("record over variable limit: status %d body %s", res.Status, res.Body)
	}
	out := recDecode(t, res)
	if len(out.Records) != 1 || !out.Records[0].Duplicate || EventID(out.Records[0].EventID) != lastID {
		t.Fatalf("record result = %+v, want duplicate of event %d", out.Records, lastID)
	}
	var countRows int64
	if err := e.f.db.Model(&eventRow{}).Where("item_id = ?", int64(unit)).Count(&countRows).Error; err != nil {
		t.Fatalf("counting events: %v", err)
	}
	if countRows != count+1 {
		t.Fatalf("event count = %d, want %d", countRows, count+1)
	}
}

// TestChunkUnitOfSegmentCommitsOverVariableLimit checks UnitOf resolves segment
// commits when the project has more segment events than the bound-variable limit.
func TestChunkUnitOfSegmentCommitsOverVariableLimit(t *testing.T) {
	t.Parallel()
	e := newSegEnv(t)
	chunkPrepareDB(t, e.f)
	unit := e.unit(e.project, "bulk segment")
	const count = chunkCount
	const firstID = 100000
	at := e.f.clock.Now()
	bulkCommit := fmt.Sprintf("%040x", 1)
	targetCommit := fmt.Sprintf("%040x", count)
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		if err := chunkInsertSeries(tx, "events", `id, item_id, position, at, event, "commit"`,
			"? + i, ?, ? + i, ?, ?, CASE WHEN i = ? THEN ? ELSE ? END", count,
			int64(firstID), int64(unit), 2, at, string(EventBoarded), count-1, targetCommit, bulkCommit); err != nil {
			return err
		}
		return chunkInsertSeries(tx, "segment_commits", `event_id, "commit"`,
			"? + i, CASE WHEN i = ? THEN ? ELSE ? END", count,
			int64(firstID), count-1, targetCommit, bulkCommit)
	}); err != nil {
		t.Fatalf("seeding segment data: %v", err)
	}

	if id, ok := e.unitOf(e.project, targetCommit); !ok || id != unit {
		t.Fatalf("UnitOf(%s) = %d, %v, want %d, true", targetCommit, id, ok, unit)
	}
}

// TestChunkDecisionCorrectionsOverVariableLimit checks decision corrections,
// original decision content and show decision corrections above the variable
// limit, preserving time-then-ID ordering and write ordering where required.
func TestChunkDecisionCorrectionsOverVariableLimit(t *testing.T) {
	t.Parallel()
	f := chunkFixture(t)
	project := f.external.addProject("example/app")
	const count = chunkCount
	boundary := int64(sqlIDChunkSize)
	at := f.clock.Now()
	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := chunkInsertSeries(tx, "decisions", "id, project_id, at, question, choice",
			"? + i, ?, ?, 'Q' || (? + i), 'A'", count,
			int64(1), int64(project), at, 1); err != nil {
			return err
		}
		rows := []correctionRow{
			{ProjectID: project, DecisionID: chunkDecisionPtr(1), At: at.Add(2 * time.Minute), Why: "late first", Before: `{"question":"old late"}`},
			{ProjectID: project, DecisionID: chunkDecisionPtr(1), At: at.Add(time.Minute), Why: "early second", Before: `{"question":"old early","choice":"old choice"}`},
			{ProjectID: project, DecisionID: chunkDecisionPtr(1), At: at.Add(time.Minute), Why: "early tie third", Before: `{"choice":"old tie"}`},
			{ProjectID: project, DecisionID: chunkDecisionPtr(boundary), At: at, Why: "boundary", Before: `{"question":"old boundary"}`},
			{ProjectID: project, DecisionID: chunkDecisionPtr(boundary + 1), At: at, Why: "after", Before: `{"question":"old after"}`},
			{ProjectID: project, DecisionID: chunkDecisionPtr(count), At: at, Why: "last", Before: `{"question":"old last"}`},
		}
		for i := range rows {
			if err := tx.Create(&rows[i]).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding decision data: %v", err)
	}
	ids := make([]DecisionID, count)
	for i := range ids {
		ids[i] = DecisionID(i + 1)
	}

	got, err := f.svc.DecisionCorrections(f.db, project, ids)
	if err != nil {
		t.Fatalf("DecisionCorrections over variable limit: %v", err)
	}
	if len(got) != count {
		t.Fatalf("DecisionCorrections entries = %d, want %d", len(got), count)
	}
	for _, id := range ids {
		if _, ok := got[id]; !ok {
			t.Fatalf("DecisionCorrections missing decision %d", id)
		}
	}
	first := got[1]
	if len(first) != 3 || first[0].Why != "early second" || first[1].Why != "early tie third" ||
		first[2].Why != "late first" {
		t.Fatalf("decision 1 corrections = %+v, want time then ID order", first)
	}
	for _, id := range []DecisionID{DecisionID(boundary), DecisionID(boundary + 1), count} {
		if len(got[id]) != 1 {
			t.Fatalf("decision %d corrections = %+v, want one", id, got[id])
		}
	}

	corrected, err := loadDecisionCorrectedAt(f.db, ids)
	if err != nil {
		t.Fatalf("loadDecisionCorrectedAt over variable limit: %v", err)
	}
	if len(corrected) != 4 {
		t.Fatalf("loadDecisionCorrectedAt entries = %d, want 4", len(corrected))
	}
	if latest := at.Add(2 * time.Minute); !corrected[1].Equal(latest) {
		t.Fatalf("loadDecisionCorrectedAt[1] = %v, want latest %v", corrected[1], latest)
	}
	for _, id := range []DecisionID{DecisionID(boundary), DecisionID(boundary + 1), count} {
		if got, ok := corrected[id]; !ok || !got.Equal(at) {
			t.Fatalf("loadDecisionCorrectedAt[%d] = %v, %v; want %v, true", id, got, ok, at)
		}
	}
	for _, id := range []DecisionID{2, DecisionID(boundary - 1), DecisionID(2 * boundary)} {
		if got, ok := corrected[id]; ok {
			t.Fatalf("loadDecisionCorrectedAt[%d] = %v, want absent", id, got)
		}
	}

	rows := make([]decisionRow, count)
	for i := range rows {
		rows[i] = decisionRow{ID: DecisionID(i + 1), ProjectID: project, At: at, Question: fmt.Sprintf("Q%d", i+1), Choice: "A"}
	}
	questions, choices, err := loadOriginalDecisionContent(f.db, rows)
	if err != nil {
		t.Fatalf("loadOriginalDecisionContent over variable limit: %v", err)
	}
	if questions[1] != "old late" || choices[1] != "old choice" {
		t.Fatalf("original decision 1 = question %q choice %q, want first correction values", questions[1], choices[1])
	}
	if questions[count] != "old last" {
		t.Fatalf("original decision last = %q, want old last", questions[count])
	}

	shown, err := f.svc.showDecisions(f.db, rows)
	if err != nil {
		t.Fatalf("showDecisions over variable limit: %v", err)
	}
	if len(shown) != count {
		t.Fatalf("shown decisions = %d, want %d", len(shown), count)
	}
	firstShown := shown[0].Corrections
	if len(firstShown) != 3 || firstShown[0].Why != "late first" ||
		firstShown[1].Why != "early second" || firstShown[2].Why != "early tie third" {
		t.Fatalf("shown decision 1 corrections = %+v, want write order", firstShown)
	}
	if len(shown[sqlIDChunkSize-1].Corrections) != 1 || len(shown[sqlIDChunkSize].Corrections) != 1 ||
		len(shown[count-1].Corrections) != 1 {
		t.Fatalf("shown boundary corrections lengths = %d, %d, %d",
			len(shown[sqlIDChunkSize-1].Corrections), len(shown[sqlIDChunkSize].Corrections), len(shown[count-1].Corrections))
	}
}

func chunkDecisionPtr(id int64) *DecisionID {
	value := DecisionID(id)
	return &value
}

// TestChunkResolveEventCausesTargetsOverVariableLimit checks cause target
// lookups chunk event, item, decision, pending and wait ID lists.
func TestChunkResolveEventCausesTargetsOverVariableLimit(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	chunkPrepareDB(t, e.f)
	const count = chunkCount
	at := e.f.clock.Now()
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		if err := chunkInsertSeries(tx, "items", "id, project_id, kind, title",
			"? + i, ?, ?, 'item-' || (? + i)", count,
			int64(1), int64(e.app), string(KindUnit), 1); err != nil {
			return err
		}
		if err := chunkInsertSeries(tx, "events", "id, item_id, position, at, event",
			"? + i, ? + i, 1, ?, ?", count,
			int64(1), 1, at, string(EventSubmitted)); err != nil {
			return err
		}
		if err := chunkInsertSeries(tx, "decisions", "id, project_id, at, question",
			"? + i, ?, ?, 'Q' || (? + i)", count,
			int64(1), int64(e.app), at, 1); err != nil {
			return err
		}
		if err := chunkInsertSeries(tx, "pending", "id, project_id, kind, question, raised_at",
			"? + i, ?, ?, 'P' || (? + i), ?", count,
			int64(1), int64(e.app), PendingDecision, 1, at); err != nil {
			return err
		}
		return chunkInsertSeries(tx, "waits", "id, project_id, kind, reason, started_at, started_by",
			"? + i, ?, ?, 'R' || (? + i), ?, 1", count,
			int64(1), int64(e.app), WaitAnswer, 1, at)
	}); err != nil {
		t.Fatalf("seeding cause target data: %v", err)
	}

	cases := []struct {
		name string
		kind string
		id   int64
		text string
	}{
		{name: "Event", kind: causeKindEvent, id: count, text: "example/app"},
		{name: "Decision", kind: causeKindDecision, id: 1, text: "Decision 1 (example/app): Q1"},
		{name: "Pending", kind: causeKindPending, id: 1, text: "Pending 1 (example/app): P1"},
		{name: "Wait", kind: causeKindWait, id: 1, text: "Wait 1:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			causes := make([]Cause, count)
			for i := range causes {
				causes[i] = Cause{Kind: tc.kind, ID: int64(i + 1)}
			}
			resolved, err := e.f.svc.resolveEventCauses(e.f.db, []EventID{1}, map[EventID][]Cause{1: causes})
			if err != nil {
				t.Fatalf("resolveEventCauses(%s) over variable limit: %v", tc.kind, err)
			}
			if len(resolved) != count {
				t.Fatalf("resolveEventCauses(%s) entries = %d, want %d", tc.kind, len(resolved), count)
			}
			for _, id := range []int64{1, int64(sqlIDChunkSize), int64(sqlIDChunkSize) + 1, count} {
				cause := Cause{Kind: tc.kind, ID: id}
				if _, ok := resolved[cause]; !ok {
					t.Fatalf("resolveEventCauses(%s) missing cause %d", tc.kind, id)
				}
			}
			if got := resolved[Cause{Kind: tc.kind, ID: tc.id}].Text; !strings.Contains(got, tc.text) {
				t.Fatalf("%s cause text = %q, want %q", tc.name, got, tc.text)
			}
		})
	}
}

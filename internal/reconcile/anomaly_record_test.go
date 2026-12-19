package reconcile

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/config"
	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestAnomalyRecordMigrationColumns checks that the anomaly table gains the
// three nullable columns in order and with the expected types.
func TestAnomalyRecordMigrationColumns(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}))
	var columns []struct {
		Name    string `gorm:"column:name"`
		Type    string `gorm:"column:type"`
		NotNull int    `gorm:"column:notnull"`
	}
	if err := db.Raw(`PRAGMA table_info("anomalies")`).Scan(&columns).Error; err != nil {
		t.Fatalf("read anomalies columns: %v", err)
	}
	want := []struct {
		name string
		typ  string
	}{
		{name: "raised_to", typ: "TEXT"},
		{name: "dismiss_reason", typ: "TEXT"},
		{name: "dismiss_decision", typ: "INTEGER"},
	}
	if len(columns) < len(want) {
		t.Fatalf("anomalies columns = %+v, want at least %d columns", columns, len(want))
	}
	got := columns[len(columns)-len(want):]
	for i, w := range want {
		if got[i].Name != w.name || got[i].Type != w.typ || got[i].NotNull != 0 {
			t.Errorf("column %d = %+v, want name %s type %s nullable", len(columns)-len(want)+i, got[i], w.name, w.typ)
		}
	}
}

type arTestDSN struct {
	dsn string
}

func (r arTestDSN) Decode(path string, into any) error {
	if path != sqlite.ConfigNamespace {
		return fmt.Errorf("arTestDSN: configuration path %q is not the SQLite database configuration", path)
	}
	value := reflect.ValueOf(into)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return fmt.Errorf("arTestDSN: configuration target for %q is not a non-nil pointer", path)
	}
	field := value.Elem().FieldByName("DSN")
	if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.String {
		return fmt.Errorf("arTestDSN: configuration target for %q has no settable DSN field", path)
	}
	field.SetString(r.dsn)
	return nil
}

func arTestMigrationsThrough(t *testing.T, last string) core.Module {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations/sqlite")
	if err != nil {
		t.Fatalf("read reconcile migrations: %v", err)
	}
	files := fstest.MapFS{}
	included := false
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() > last {
			continue
		}
		body, readErr := fs.ReadFile(migrationFiles, "migrations/sqlite/"+entry.Name())
		if readErr != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), readErr)
		}
		files["sqlite/"+entry.Name()] = &fstest.MapFile{Data: body}
		if entry.Name() == last {
			included = true
		}
	}
	if !included {
		t.Fatalf("migration %s not found", last)
	}
	return core.Module{
		Name:      ModuleName,
		Resources: []any{speeddb.Migrations{FS: files}},
	}
}

func arTestOpenAt(t *testing.T, path string, mod core.Module) (*gorm.DB, func()) {
	t.Helper()
	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	reg.Register(mod)
	declarations := []core.Declaration{{Name: mod.Name, AllResources: true}}
	reg.Supply(arTestDSN{dsn: dbtx.DSN(path)}, config.ModuleName)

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
		closeDB := func() {
			once.Do(func() {
				close(release)
				if err := <-finished; err != nil {
					t.Errorf("%v", err)
				}
			})
		}
		t.Cleanup(closeDB)
		return handle, closeDB
	case err := <-finished:
		t.Fatalf("%v", err)
		return nil, nil
	}
}

// TestAnomalyRecordMigrationOldRow checks that a row written under the first
// migration survives the upgrade with NULL new columns and that new rows read
// and write all added columns.
func TestAnomalyRecordMigrationOldRow(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := arTestOpenAt(t, path, arTestMigrationsThrough(t, "0001_reconcile.sql"))
	at := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	raised := at.Add(time.Minute)
	if err := old.Exec(`INSERT INTO anomalies (project_id, kind, "key", item_id, since, "text", tell, basis, raised_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		1, string(KindIssueClosedEarly), "item/10", 10, at, "old text", `[]`, `{"basis":"old","tips":[]}`, raised).Error; err != nil {
		t.Fatalf("insert old anomaly row: %v", err)
	}
	var oldRow struct {
		ID int64 `gorm:"column:id"`
	}
	if err := old.Raw(`SELECT id FROM anomalies`).Scan(&oldRow).Error; err != nil {
		t.Fatalf("read old anomaly ID: %v", err)
	}
	closeOld()

	db, _ := arTestOpenAt(t, path, Module(Options{}))
	var rows []anomalyRow
	if err := db.Where("id = ?", oldRow.ID).Find(&rows).Error; err != nil {
		t.Fatalf("read upgraded anomaly row: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("upgraded rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.ProjectID != 1 || got.Kind != KindIssueClosedEarly || got.Key != "item/10" ||
		got.itemID() != 10 || !got.Since.Equal(at) || got.Text != "old text" ||
		got.RaisedAt == nil || !got.RaisedAt.Equal(raised) {
		t.Errorf("old row = %+v, want fields kept across upgrade", got)
	}
	if got.RaisedTo != nil || got.DismissReason != nil || got.DismissDecision != nil {
		t.Errorf("old row new columns = %v/%v/%v, want nil", got.RaisedTo, got.DismissReason, got.DismissDecision)
	}

	raisedTo := "[3,7]"
	reason := "known"
	decision := ledger.DecisionID(42)
	basis := listTestBasis(t, "new basis")
	newRow := anomalyRow{
		ProjectID: 1, Kind: KindOriginConflict, Key: "item/11", ItemID: itemIDPointer(11),
		Since: at, Text: "new text", Tell: listTestTell(t, rules.RoleOwner), Basis: basis,
		RaisedAt: &raised, RaisedTo: &raisedTo, DismissedAt: &raised,
		DismissedBasis: &basis, DismissReason: &reason, DismissDecision: &decision,
	}
	if err := db.Create(&newRow).Error; err != nil {
		t.Fatalf("create new anomaly row: %v", err)
	}
	var loaded []anomalyRow
	if err := db.Where("id = ?", newRow.ID).Find(&loaded).Error; err != nil {
		t.Fatalf("read new anomaly row: %v", err)
	}
	if len(loaded) != 1 || loaded[0].RaisedTo == nil || *loaded[0].RaisedTo != raisedTo ||
		loaded[0].DismissReason == nil || *loaded[0].DismissReason != reason ||
		loaded[0].DismissDecision == nil || *loaded[0].DismissDecision != decision {
		t.Errorf("new row = %+v, want new columns round-tripped", loaded)
	}
}

// TestAnomalyRecordRaisedToCodec checks that raised_to encodes a deduplicated,
// sorted JSON array of non-zero session IDs and decodes back.
func TestAnomalyRecordRaisedToCodec(t *testing.T) {
	t.Parallel()

	encoded, err := encodeRaisedTo([]session.SessionID{7, 0, 3, 7, 9})
	if err != nil {
		t.Fatalf("encodeRaisedTo: %v", err)
	}
	if encoded != "[3,7,9]" {
		t.Errorf("encodeRaisedTo = %q, want %q", encoded, "[3,7,9]")
	}
	decoded, err := decodeRaisedTo(encoded)
	if err != nil {
		t.Fatalf("decodeRaisedTo: %v", err)
	}
	if !slices.Equal(decoded, []session.SessionID{3, 7, 9}) {
		t.Errorf("decodeRaisedTo = %v, want [3 7 9]", decoded)
	}
	empty, err := encodeRaisedTo(nil)
	if err != nil {
		t.Fatalf("encodeRaisedTo(nil): %v", err)
	}
	if empty != "[]" {
		t.Errorf("encodeRaisedTo(nil) = %q, want %q", empty, "[]")
	}
	decodedEmpty, err := decodeRaisedTo(empty)
	if err != nil {
		t.Fatalf("decodeRaisedTo(empty): %v", err)
	}
	if len(decodedEmpty) != 0 {
		t.Errorf("decodeRaisedTo(empty) = %v, want empty", decodedEmpty)
	}
	if _, err := decodeRaisedTo("not-json"); err == nil {
		t.Error("decodeRaisedTo(malformed) returned nil error")
	}
}

// TestAnomalyRecordRaisedToOnApply checks that apply writes raised_to for
// unnotified rows with recipients, leaves it NULL while the recipient list is
// empty, writes the later notification list, and keeps it after dismissal.
func TestAnomalyRecordRaisedToOnApply(t *testing.T) {
	t.Parallel()

	t.Run("non-empty recipients before notification", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := listTestDefaultLedger()
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		now := listBase.Add(time.Minute)
		cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "first", "b1", false, []rules.Role{rules.RoleOwner, rules.RoleAssignee}, nil)
		toNotify := listTestApply(t, db, svc, checked{
			Project: 1, Now: now,
			Result: judgement{Found: []candidate{cand}},
		})
		if len(toNotify) != 1 {
			t.Fatalf("toNotify = %v, want one anomaly", listTestAnomalyIDs(toNotify))
		}
		row := listTestRowByID(t, listTestAllRows(t, db), toNotify[0].ID)
		if row.RaisedTo == nil || *row.RaisedTo != "[3,7]" {
			t.Fatalf("raised_to = %v, want %q", row.RaisedTo, "[3,7]")
		}
		if row.NotifiedAt != nil {
			t.Errorf("notified_at = %v before notification, want nil", row.NotifiedAt)
		}
		if row.RaisedAt == nil || !row.RaisedAt.Equal(now) {
			t.Errorf("raised_at = %v, want %v", row.RaisedAt, now)
		}
		recips, err := decodeRaisedTo(*row.RaisedTo)
		if err != nil || !slices.Equal(recips, []session.SessionID{3, 7}) {
			t.Errorf("decodeRaisedTo = %v, %v; want [3 7]", recips, err)
		}
	})

	t.Run("duplicate recipients are canonical", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := newFakeLedger()
		led.putItem(ledger.Item{ID: 4, Owner: 7, Assignee: 7})
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		cand := listTestCand(KindIssueClosedEarly, "item/4", 4, "first", "b1", false, []rules.Role{rules.RoleOwner, rules.RoleAssignee}, nil)
		toNotify := listTestApply(t, db, svc, checked{
			Project: 1, Now: listBase.Add(time.Minute),
			Result: judgement{Found: []candidate{cand}},
		})
		if len(toNotify) != 1 {
			t.Fatalf("toNotify = %v, want one anomaly", listTestAnomalyIDs(toNotify))
		}
		row := listTestRowByID(t, listTestAllRows(t, db), toNotify[0].ID)
		if row.RaisedTo == nil || *row.RaisedTo != "[7]" {
			t.Errorf("raised_to = %v, want %q", row.RaisedTo, "[7]")
		}
	})

	t.Run("empty recipients written later", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := newFakeLedger()
		led.putItem(ledger.Item{ID: 5})
		svc := listTestService(db, newFakeExternal(), led, 10*time.Minute)
		t0 := listBase
		cand := listTestCand(KindIssueClosedEarly, "item/5", 5, "text", "basis", false, []rules.Role{rules.RoleOwner}, nil)
		got := listTestApply(t, db, svc, checked{Project: 1, Now: t0, Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 || len(got[0].Recipients) != 0 {
			t.Fatalf("toNotify = %+v, want one anomaly with empty recipients", got)
		}
		row := listTestRowByID(t, listTestAllRows(t, db), got[0].ID)
		if row.RaisedTo != nil {
			t.Errorf("raised_to = %q with empty recipients, want nil", *row.RaisedTo)
		}

		led.putItem(ledger.Item{ID: 5, Owner: 9})
		t1 := t0.Add(time.Minute)
		got = listTestApply(t, db, svc, checked{Project: 1, Now: t1, Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 || !slices.Equal(got[0].Recipients, []session.SessionID{9}) {
			t.Fatalf("toNotify after owner set = %+v, want recipients [9]", got)
		}
		row = listTestRowByID(t, listTestAllRows(t, db), got[0].ID)
		if row.RaisedTo == nil || *row.RaisedTo != "[9]" {
			t.Errorf("raised_to = %v after owner set, want %q", row.RaisedTo, "[9]")
		}
		if row.NotifiedAt != nil {
			t.Errorf("notified_at = %v before notification, want nil", row.NotifiedAt)
		}
		listTestMarkNotified(t, db, svc, []AnomalyID{row.ID}, t1)

		led.putItem(ledger.Item{ID: 5, Owner: 11})
		got = listTestApply(t, db, svc, checked{Project: 1, Now: t1.Add(time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(got) != 0 {
			t.Fatalf("toNotify after notification = %v, want none", listTestAnomalyIDs(got))
		}
		row = listTestRowByID(t, listTestAllRows(t, db), row.ID)
		if row.RaisedTo == nil || *row.RaisedTo != "[9]" {
			t.Errorf("raised_to = %v after notification, want %q", row.RaisedTo, "[9]")
		}
		if row.NotifiedAt == nil || !row.NotifiedAt.Equal(t1) {
			t.Errorf("notified_at = %v, want %v", row.NotifiedAt, t1)
		}
	})

	t.Run("kept after dismissal", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
		led := listTestDefaultLedger()
		svc := newService(db, newFakeExternal(), led, Options{Grace: 10 * time.Minute})
		now := listBase.Add(time.Minute)
		cand := listTestCand(KindIssueClosedEarly, "item/1", 1, "first", "b1", false, []rules.Role{rules.RoleOwner, rules.RoleAssignee}, nil)
		got := listTestApply(t, db, svc, checked{Project: 1, Now: now, Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 {
			t.Fatalf("toNotify = %v, want one", listTestAnomalyIDs(got))
		}
		dismissedAt := now.Add(time.Minute)
		if _, _, err := runDismissTest(t, db, svc, 4, []AnomalyID{got[0].ID}, "reason", dismissedAt); err != nil {
			t.Fatalf("dismiss: %v", err)
		}
		row := listTestRowByID(t, listTestAllRows(t, db), got[0].ID)
		if row.RaisedTo == nil || *row.RaisedTo != "[3,7]" {
			t.Errorf("raised_to after dismissal = %v, want %q", row.RaisedTo, "[3,7]")
		}
		if row.DismissedAt == nil || !row.DismissedAt.Equal(dismissedAt) {
			t.Errorf("dismissed_at = %v, want %v", row.DismissedAt, dismissedAt)
		}
	})

	t.Run("unnotified dismissal keeps null", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
		led := newFakeLedger()
		led.putItem(ledger.Item{ID: 5})
		svc := newService(db, newFakeExternal(), led, Options{Grace: 10 * time.Minute})
		t0 := listBase
		cand := listTestCand(KindOverdue, "item/5", 5, "text", "basis", false, []rules.Role{rules.RoleOwner}, nil)
		got := listTestApply(t, db, svc, checked{Project: 1, Now: t0, Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 {
			t.Fatalf("toNotify = %v, want one", listTestAnomalyIDs(got))
		}
		if _, _, err := runDismissTest(t, db, svc, 4, []AnomalyID{got[0].ID}, "reason", t0.Add(time.Minute)); err != nil {
			t.Fatalf("dismiss: %v", err)
		}
		row := listTestRowByID(t, listTestAllRows(t, db), got[0].ID)
		if row.RaisedTo != nil {
			t.Errorf("raised_to = %q for row dismissed before notification, want nil", *row.RaisedTo)
		}
		if row.DismissReason == nil || *row.DismissReason != "reason" {
			t.Errorf("dismiss_reason = %v, want reason", row.DismissReason)
		}
		if row.DismissDecision == nil || *row.DismissDecision == 0 {
			t.Errorf("dismiss_decision = %v, want non-zero", row.DismissDecision)
		}

		led.putItem(ledger.Item{ID: 5, Owner: 9})
		got = listTestApply(t, db, svc, checked{Project: 1, Now: t0.Add(2 * time.Minute), Result: judgement{Found: []candidate{cand}}})
		if len(got) != 0 {
			t.Fatalf("toNotify after dismissal = %v, want none", listTestAnomalyIDs(got))
		}
		row = listTestRowByID(t, listTestAllRows(t, db), row.ID)
		if row.RaisedTo != nil {
			t.Errorf("raised_to = %q after later recipients appeared, want nil", *row.RaisedTo)
		}
	})
}

// TestAnomalyRecordDismissDecisionColumns checks that each dismissal group
// stores its decision ID and reason on every live row in the group without
// rewriting already dismissed rows.
func TestAnomalyRecordDismissDecisionColumns(t *testing.T) {
	t.Parallel()

	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t))
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, Options{})
	now := dismissTestBaseTime.Add(time.Hour)
	by := session.SessionID(9)
	reason := "known issue, do not handle for now"

	r1 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:10:overdue", 10, "overdue A", "basis A"))
	r2 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindPreviousMismatch, "item:10:previous", 10, "order B", "basis B"))
	r3 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindIssueUnrecorded, "issue:#1", 0, "issue C", "basis C"))
	r4 := insertDismissTestRow(t, db, dismissTestRow(t, 2, KindTargetCommitUnrecorded, "target:c4", 0, "target D", "basis D"))

	oldAt := dismissTestBaseTime.Add(5 * time.Minute)
	oldBasis := listTestBasis(t, "old basis")
	oldReason := "old reason"
	oldDecision := ledger.DecisionID(99)
	alreadyRow := dismissTestRow(t, 1, KindOverdue, "item:10:already", 10, "already dismissed", "old")
	alreadyRow.DismissedAt = &oldAt
	alreadyRow.DismissedBasis = &oldBasis
	alreadyRow.DismissReason = &oldReason
	alreadyRow.DismissDecision = &oldDecision
	already := insertDismissTestRow(t, db, alreadyRow)

	original := map[AnomalyID]anomalyRow{
		r1.ID: r1, r2.ID: r2, r3.ID: r3, r4.ID: r4,
	}
	dismissed, _, err := runDismissTest(t, db, s, by, []AnomalyID{r1.ID, r2.ID, r3.ID, r4.ID, already.ID}, reason, now)
	if err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if !slices.Equal(dismissed, []AnomalyID{r1.ID, r2.ID, r3.ID, r4.ID, already.ID}) {
		t.Errorf("dismissed = %v, want all requested IDs", dismissed)
	}

	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 3 {
		t.Fatalf("got %d decisions, want 3", len(decisions))
	}
	decisionByGroup := make(map[dismissGroupKey]ledger.DecisionID, len(decisions))
	for _, d := range decisions {
		if d.Reason != reason {
			t.Errorf("decision %d reason = %q, want %q", d.ID, d.Reason, reason)
		}
		decisionByGroup[dismissGroupKey{project: d.Project, item: d.Item}] = d.ID
	}

	rows := loadDismissTestRows(t, db, r1.ID, r2.ID, r3.ID, r4.ID, already.ID)
	for id, orig := range original {
		got := rows[id]
		key := dismissGroupKey{project: orig.ProjectID, item: orig.itemID()}
		wantDecision, ok := decisionByGroup[key]
		if !ok || wantDecision == 0 {
			t.Errorf("no non-zero decision for group %+v", key)
			continue
		}
		if got.DismissReason == nil || *got.DismissReason != reason {
			t.Errorf("anomaly %d dismiss_reason = %v, want %q", id, got.DismissReason, reason)
		}
		if got.DismissDecision == nil || *got.DismissDecision != wantDecision {
			t.Errorf("anomaly %d dismiss_decision = %v, want %d", id, got.DismissDecision, wantDecision)
		}
		if got.DismissedBasis == nil || *got.DismissedBasis != orig.Basis {
			t.Errorf("anomaly %d dismissed_basis = %v, want %q", id, got.DismissedBasis, orig.Basis)
		}
	}
	if loaded := rows[r1.ID]; loaded.DismissDecision == nil || *loaded.DismissDecision != *rows[r2.ID].DismissDecision {
		t.Errorf("group rows r1/r2 dismiss_decision = %v/%v, want same", loaded.DismissDecision, rows[r2.ID].DismissDecision)
	}

	got := rows[already.ID]
	if got.DismissedAt == nil || !got.DismissedAt.Equal(oldAt) || got.DismissedBasis == nil || *got.DismissedBasis != oldBasis ||
		got.DismissReason == nil || *got.DismissReason != oldReason ||
		got.DismissDecision == nil || *got.DismissDecision != oldDecision {
		t.Errorf("already dismissed row changed: %+v", got)
	}
}

// TestAnomalyRecordDismissAtomic checks that dismissing several anomalies
// rolls back every write of the batch, including the new dismissal columns,
// when any write fails.
func TestAnomalyRecordDismissAtomic(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	faultModule := core.Module{
		Name:      "test-anomaly-record-write-fault",
		Resources: []any{fault.Plugin()},
	}
	db := dbtest.Open(t, Module(Options{}), standInDecisionTableModule(t), faultModule)
	led := newFakeLedger()
	s := newService(db, newFakeExternal(), led, Options{})
	by := session.SessionID(11)
	now := dismissTestBaseTime.Add(time.Hour)
	reason := "known issue"

	r1 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindOverdue, "item:1:overdue", 1, "overdue one", "basis one"))
	r2 := insertDismissTestRow(t, db, dismissTestRow(t, 1, KindPreviousMismatch, "item:1:previous", 1, "order two", "basis two"))
	r3 := insertDismissTestRow(t, db, dismissTestRow(t, 2, KindTargetCommitUnrecorded, "target:c3", 0, "new commit on target branch", "basis three"))
	ids := []AnomalyID{r2.ID, r1.ID, r3.ID}

	do := func() error {
		return dbtx.Write(t.Context(), db, func(tx *gorm.DB) error {
			_, _, err := s.dismiss(tx, by, ids, reason, now)
			return err
		})
	}
	dbtest.FailEachWrite(t, db, fault, do)

	decisions := dismissTestDecisions(t, db)
	if len(decisions) != 2 {
		t.Fatalf("got %d decisions after FailEachWrite, want 2", len(decisions))
	}
	rows := loadDismissTestRows(t, db, ids...)
	for _, orig := range []anomalyRow{r1, r2, r3} {
		row := rows[orig.ID]
		if row.DismissedAt == nil || !row.DismissedAt.Equal(now) ||
			row.DismissReason == nil || *row.DismissReason != reason ||
			row.DismissDecision == nil || *row.DismissDecision == 0 {
			t.Errorf("anomaly %d after FailEachWrite: dismissed_at=%v dismiss_reason=%v dismiss_decision=%v",
				orig.ID, row.DismissedAt, row.DismissReason, row.DismissDecision)
		}
	}
}

// TestAnomalyRecordOriginDismissedClears checks that dismissed origin anomalies
// clear when their condition disappears, stay while it remains, and keep the
// existing clearing exceptions for branch-missing and content-incorrect.
func TestAnomalyRecordOriginDismissedClears(t *testing.T) {
	t.Parallel()

	t.Run("compare list", func(t *testing.T) {
		t.Parallel()
		now := listBase.Add(time.Hour)
		grace := 10 * time.Minute
		base := listBase
		raised := base
		dismissed := base.Add(time.Minute)
		originBasis := "origin-at=2026-01-02T15:00:00Z;trace-event=501;traced-at=2026-01-02T16:00:00Z"
		goneCases := []struct {
			kind  Kind
			clear bool
		}{
			{KindBranchMissing, true},
			{KindContentIncorrect, true},
			{KindOriginConflict, true},
			{KindOriginUnrecorded, true},
			{KindOriginUnknown, true},
			{KindIssueLeftOpen, false},
			{KindOverdue, false},
		}
		for _, tc := range goneCases {
			row := listTestRow(t, tc.kind, "item/1", base)
			row.ID = 1
			row.RaisedAt = &raised
			row.DismissedAt = &dismissed
			row.DismissedBasis = listTestStringPtr(listTestBasis(t, originBasis))
			actions, err := compareList(listInput{
				Now: now, Grace: grace, Project: 1,
				Rows: []anomalyRow{row}, Result: judgement{},
			})
			if err != nil {
				t.Fatalf("compareList(%s): %v", tc.kind, err)
			}
			want := listKeep
			if tc.clear {
				want = listClear
			}
			if len(actions) != 1 || actions[0].Action != want {
				t.Errorf("%s when gone: actions = %s, want action %d", tc.kind, listTestSignatures(actions), want)
			}
		}

		persistCases := []struct {
			kind  Kind
			basis string
		}{
			{KindOriginConflict, originBasis},
			{KindOriginUnrecorded, ""},
			{KindOriginUnknown, "unknown:logs incomplete"},
		}
		for _, tc := range persistCases {
			row := listTestRow(t, tc.kind, "item/1", base)
			row.ID = 1
			row.RaisedAt = &raised
			row.DismissedAt = &dismissed
			row.DismissedBasis = listTestStringPtr(listTestBasis(t, tc.basis))
			cand := listTestCand(tc.kind, "item/1", 1, "text", tc.basis, tc.kind != KindOriginConflict, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
			actions, err := compareList(listInput{
				Now: now, Grace: grace, Project: 1,
				Rows: []anomalyRow{row}, Result: judgement{Found: []candidate{cand}},
			})
			if err != nil {
				t.Fatalf("compareList(%s present): %v", tc.kind, err)
			}
			if len(actions) != 1 || actions[0].Action != listKeep {
				t.Errorf("%s when present: actions = %s, want keep", tc.kind, listTestSignatures(actions))
			}
		}
	})

	t.Run("apply writes cleared_at", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		svc := listTestService(db, newFakeExternal(), newFakeLedger(), 10*time.Minute)
		base := listBase
		now := base.Add(time.Hour)
		raised := base.Add(time.Minute)
		dismissed := base.Add(2 * time.Minute)
		makeRow := func(kind Kind, key string, item ledger.ItemID) anomalyRow {
			row := listTestRow(t, kind, key, base)
			row.ItemID = itemIDPointer(item)
			row.RaisedAt = &raised
			row.DismissedAt = &dismissed
			row.DismissedBasis = listTestStringPtr(listTestBasis(t, ""))
			return listTestInsert(t, db, row)
		}
		originConflict := makeRow(KindOriginConflict, "item/1", 1)
		originUnrecorded := makeRow(KindOriginUnrecorded, "item/2", 2)
		originUnknown := makeRow(KindOriginUnknown, "item/3", 3)
		branchMissing := makeRow(KindBranchMissing, "item/4", 4)
		contentIncorrect := makeRow(KindContentIncorrect, "event/5", 1)
		issueLeftOpen := makeRow(KindIssueLeftOpen, "item/6", 6)

		listTestApply(t, db, svc, checked{Project: 1, Now: now, Result: judgement{}})
		rows := listTestAllRows(t, db)
		for _, tc := range []struct {
			id    AnomalyID
			clear bool
			kind  Kind
		}{
			{originConflict.ID, true, KindOriginConflict},
			{originUnrecorded.ID, true, KindOriginUnrecorded},
			{originUnknown.ID, true, KindOriginUnknown},
			{branchMissing.ID, true, KindBranchMissing},
			{contentIncorrect.ID, true, KindContentIncorrect},
			{issueLeftOpen.ID, false, KindIssueLeftOpen},
		} {
			row := listTestRowByID(t, rows, tc.id)
			if tc.clear {
				if row.ClearedAt == nil || !row.ClearedAt.Equal(now) {
					t.Errorf("%s row cleared_at = %v, want %v", tc.kind, row.ClearedAt, now)
				}
			} else if row.ClearedAt != nil {
				t.Errorf("%s row cleared_at = %v, want nil", tc.kind, row.ClearedAt)
			}
		}
		conflicts, err := svc.OriginConflicts(db, []ledger.ItemID{1})
		if err != nil {
			t.Fatalf("OriginConflicts: %v", err)
		}
		if len(conflicts) != 0 {
			t.Errorf("OriginConflicts after clear = %v, want empty", conflicts)
		}
	})
}

// TestAnomalyRecordGraceFrom checks that new rows start their grace at the
// candidate's GraceFrom when set and at the check time otherwise.
func TestAnomalyRecordGraceFrom(t *testing.T) {
	t.Parallel()

	grace := 20 * time.Minute

	t.Run("origin unknown starts at submission", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := listTestDefaultLedger()
		led.putItem(ledger.Item{ID: 71, Owner: 7, Assignee: 3})
		svc := listTestService(db, newFakeExternal(), led, grace)
		submitted := listBase
		cand := listTestCand(KindOriginUnknown, "item/71", 71, "unknown", "unknown:logs incomplete", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
		cand.GraceFrom = submitted

		first := submitted.Add(5 * time.Minute)
		if got := listTestApply(t, db, svc, checked{Project: 1, Now: first, Result: judgement{Found: []candidate{cand}}}); len(got) != 0 {
			t.Fatalf("first check toNotify = %v, want none while watching", listTestAnomalyIDs(got))
		}
		rows := listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 {
			t.Fatalf("live rows = %d, want 1", len(rows))
		}
		row := rows[0]
		if row.RaisedAt != nil || !row.Since.Equal(submitted) {
			t.Errorf("watching row since=%v raised_at=%v, want since %v and nil raised_at", row.Since, row.RaisedAt, submitted)
		}

		beforeDue := submitted.Add(grace - time.Minute)
		if got := listTestApply(t, db, svc, checked{Project: 1, Now: beforeDue, Result: judgement{Found: []candidate{cand}}}); len(got) != 0 {
			t.Fatalf("check before grace toNotify = %v, want none", listTestAnomalyIDs(got))
		}
		row = listTestRowByID(t, listTestAllRows(t, db), row.ID)
		if row.RaisedAt != nil || !row.Since.Equal(submitted) {
			t.Errorf("row before grace since=%v raised_at=%v, want since %v and nil raised_at", row.Since, row.RaisedAt, submitted)
		}

		due := submitted.Add(grace)
		got := listTestApply(t, db, svc, checked{Project: 1, Now: due, Result: judgement{Found: []candidate{cand}}})
		if len(got) != 1 {
			t.Fatalf("at grace toNotify = %v, want one anomaly", listTestAnomalyIDs(got))
		}
		row = listTestRowByID(t, listTestAllRows(t, db), row.ID)
		if row.RaisedAt == nil || !row.RaisedAt.Equal(due) {
			t.Errorf("raised_at = %v, want %v", row.RaisedAt, due)
		}
		if !row.Since.Equal(submitted) {
			t.Errorf("since = %v, want %v", row.Since, submitted)
		}
	})

	t.Run("origin unrecorded starts at first check", func(t *testing.T) {
		t.Parallel()
		db := dbtest.Open(t, Module(Options{}))
		led := listTestDefaultLedger()
		led.putItem(ledger.Item{ID: 72, Owner: 7, Assignee: 3})
		svc := listTestService(db, newFakeExternal(), led, grace)
		first := listBase.Add(5 * time.Minute)
		cand := listTestCand(KindOriginUnrecorded, "item/72", 72, "unrecorded", "", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
		if got := listTestApply(t, db, svc, checked{Project: 1, Now: first, Result: judgement{Found: []candidate{cand}}}); len(got) != 0 {
			t.Fatalf("first check toNotify = %v, want none while watching", listTestAnomalyIDs(got))
		}
		rows := listTestLiveRows(listTestAllRows(t, db))
		if len(rows) != 1 {
			t.Fatalf("live rows = %d, want 1", len(rows))
		}
		if !rows[0].Since.Equal(first) || rows[0].RaisedAt != nil {
			t.Errorf("watching row since=%v raised_at=%v, want since %v and nil raised_at", rows[0].Since, rows[0].RaisedAt, first)
		}
		listTestApply(t, db, svc, checked{Project: 1, Now: first.Add(grace), Result: judgement{Found: []candidate{cand}}})
		row := listTestRowByID(t, listTestAllRows(t, db), rows[0].ID)
		if row.RaisedAt == nil || !row.RaisedAt.Equal(first.Add(grace)) || !row.Since.Equal(first) {
			t.Errorf("row at grace since=%v raised_at=%v, want since %v and raised_at %v", row.Since, row.RaisedAt, first, first.Add(grace))
		}
	})

	t.Run("first check after grace raises", func(t *testing.T) {
		t.Parallel()
		submitted := listBase
		now := submitted.Add(25 * time.Minute)
		cand := listTestCand(KindOriginUnknown, "item/74", 74, "unknown", "unknown:logs incomplete", true, []rules.Role{rules.RoleOwner}, nil, external.SourceGitHub)
		cand.GraceFrom = submitted

		actions, err := compareList(listInput{
			Now: now, Grace: grace, Project: 1,
			Result: judgement{Found: []candidate{cand}},
		})
		if err != nil {
			t.Fatalf("compareList: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listCreateRaise {
			t.Fatalf("first check after grace actions = %s, want create raise", listTestSignatures(actions))
		}

		outages := []external.Outage{{
			Source: external.SourceGitHub,
			From:   submitted.Add(5 * time.Minute),
			To:     submitted.Add(15 * time.Minute),
			Detail: "github unavailable",
		}}
		actions, err = compareList(listInput{
			Now: now, Grace: grace, Project: 1, Outages: outages,
			Result: judgement{Found: []candidate{cand}},
		})
		if err != nil {
			t.Fatalf("compareList with outage: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listCreateWatch {
			t.Fatalf("after recovery before grace actions = %s, want create watch", listTestSignatures(actions))
		}
		actions, err = compareList(listInput{
			Now: submitted.Add(35 * time.Minute), Grace: grace, Project: 1, Outages: outages,
			Result: judgement{Found: []candidate{cand}},
		})
		if err != nil {
			t.Fatalf("compareList after recovery grace: %v", err)
		}
		if len(actions) != 1 || actions[0].Action != listCreateRaise {
			t.Fatalf("after recovery grace actions = %s, want create raise", listTestSignatures(actions))
		}
	})
}

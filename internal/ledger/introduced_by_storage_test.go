package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

func ibTestAddItem(t *testing.T, f *fixture, project external.ProjectID, kind Kind, parent ItemID, title string, issue int) ItemID {
	t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if parent != 0 {
		value := parent
		row.Parent = &value
	}
	if issue != 0 {
		value := issue
		row.Issue = &value
	}
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return tx.Create(&eventRow{ItemID: row.ID, Position: 1, At: f.clock.Now(), Event: EventCreated}).Error
	})
	if err != nil {
		t.Fatalf("creating test item %q: %v", title, err)
	}
	return row.ID
}

func ibTestLocalProjects(f *fixture) {
	f.external.FindFn = func(_ *gorm.DB, name string) (external.Project, error) {
		project, ok := f.external.projectByName(name)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %s is not registered", name)
		}
		return project, nil
	}
	f.external.GetFn = func(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
		project, ok := f.external.projectByID(id)
		if !ok {
			return external.Project{}, apperr.New(apperr.UnknownProject, "project %d is not registered", id)
		}
		return project, nil
	}
}

func ibTestAppliedMigrations(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		File string `gorm:"column:file"`
	}
	if err := db.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY file`, ModuleName).Scan(&rows).Error; err != nil {
		t.Fatalf("reading applied migrations: %v", err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.File
	}
	return out
}

func ibTestTableColumns(t *testing.T, db *gorm.DB, table string) []struct {
	Name    string `gorm:"column:name"`
	NotNull int    `gorm:"column:notnull"`
	PK      int    `gorm:"column:pk"`
} {
	t.Helper()
	var columns []struct {
		Name    string `gorm:"column:name"`
		NotNull int    `gorm:"column:notnull"`
		PK      int    `gorm:"column:pk"`
	}
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA table_info("` + table + `")`).Scan(&columns).Error
	}); err != nil {
		t.Fatalf("reading columns of %s: %v", table, err)
	}
	return columns
}

func ibTestForeignKeys(t *testing.T, db *gorm.DB, table string) map[string]string {
	t.Helper()
	var foreignKeys []struct {
		Table string `gorm:"column:table"`
		From  string `gorm:"column:from"`
		To    string `gorm:"column:to"`
	}
	if err := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		return tx.Raw(`PRAGMA foreign_key_list("` + table + `")`).Scan(&foreignKeys).Error
	}); err != nil {
		t.Fatalf("reading foreign keys of %s: %v", table, err)
	}
	out := make(map[string]string, len(foreignKeys))
	for _, fk := range foreignKeys {
		out[fk.From] = fk.Table + "." + fk.To
	}
	return out
}

// TestIntroducedByTablesAndConstraints checks the 0008 migration creates the
// two tables with their columns, keys, uniqueness and foreign keys.
func TestIntroducedByTablesAndConstraints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	if got := (defectOriginRow{}).TableName(); got != "defect_origins" {
		t.Fatalf("defectOriginRow table name = %q, want defect_origins", got)
	}
	if got := (defectOriginUnitRow{}).TableName(); got != "defect_origin_units" {
		t.Fatalf("defectOriginUnitRow table name = %q, want defect_origin_units", got)
	}
	if applied := ibTestAppliedMigrations(t, f.db); !reflect.DeepEqual(applied[len(applied)-1], "0011_pending_session.sql") {
		t.Fatalf("last applied migration = %q, want 0011_pending_session.sql", applied[len(applied)-1])
	}

	originColumns := ibTestTableColumns(t, f.db, "defect_origins")
	wantOriginColumns := []string{"item_id", "unknown", "at", "by"}
	if len(originColumns) != len(wantOriginColumns) {
		t.Fatalf("defect_origins columns = %+v, want %v", originColumns, wantOriginColumns)
	}
	originNotNull := make(map[string]int, len(originColumns))
	for i, column := range originColumns {
		if column.Name != wantOriginColumns[i] {
			t.Fatalf("defect_origins column %d = %q, want %q", i, column.Name, wantOriginColumns[i])
		}
		originNotNull[column.Name] = column.NotNull
		if column.Name == "item_id" && column.PK != 1 {
			t.Errorf("defect_origins item_id primary key flag = %d, want 1", column.PK)
		}
	}
	for _, name := range []string{"item_id", "unknown", "at"} {
		if originNotNull[name] != 1 {
			t.Errorf("defect_origins column %s NOT NULL flag = %d, want 1", name, originNotNull[name])
		}
	}
	if originNotNull["by"] != 0 {
		t.Errorf("defect_origins column by NOT NULL flag = %d, want 0", originNotNull["by"])
	}

	unitColumns := ibTestTableColumns(t, f.db, "defect_origin_units")
	wantUnitColumns := []string{"item_id", "origin_item_id"}
	if len(unitColumns) != len(wantUnitColumns) {
		t.Fatalf("defect_origin_units columns = %+v, want %v", unitColumns, wantUnitColumns)
	}
	for i, column := range unitColumns {
		if column.Name != wantUnitColumns[i] {
			t.Fatalf("defect_origin_units column %d = %q, want %q", i, column.Name, wantUnitColumns[i])
		}
		if column.NotNull != 1 {
			t.Errorf("defect_origin_units column %s NOT NULL flag = %d, want 1", column.Name, column.NotNull)
		}
		if column.PK != 0 {
			t.Errorf("defect_origin_units column %s primary key flag = %d, want 0", column.Name, column.PK)
		}
	}

	if got, want := ibTestForeignKeys(t, f.db, "defect_origins"), map[string]string{"item_id": "items.id"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("defect_origins foreign keys = %v, want %v", got, want)
	}
	if got, want := ibTestForeignKeys(t, f.db, "defect_origin_units"), map[string]string{
		"item_id": "items.id", "origin_item_id": "items.id",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("defect_origin_units foreign keys = %v, want %v", got, want)
	}

	project := f.external.addProject("example/app")
	itemA := ibTestAddItem(t, f, project, KindUnit, 0, "item A", 0)
	itemB := ibTestAddItem(t, f, project, KindUnit, 0, "item B", 0)
	itemC := ibTestAddItem(t, f, project, KindUnit, 0, "item C", 0)
	at := f.clock.Now()
	sid := f.sessions.add("architect", project)

	exec := func(query string, args ...any) error {
		return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return tx.Exec(query, args...).Error
		})
	}
	if err := exec(`INSERT INTO defect_origins (item_id, unknown, at, "by") VALUES (?, ?, ?, ?)`, itemA, "", at, sid); err != nil {
		t.Fatalf("inserting defect origin: %v", err)
	}
	if err := exec(`INSERT INTO defect_origins (item_id, unknown, at, "by") VALUES (?, ?, ?, ?)`, itemA, "again", at, sid); err == nil {
		t.Fatal("inserting a second defect origin for the same item succeeded")
	}
	if err := exec(`INSERT INTO defect_origins (item_id, unknown, at, "by") VALUES (?, ?, ?, ?)`, itemB, "日志不全", at, nil); err != nil {
		t.Fatalf("inserting unknown defect origin: %v", err)
	}

	for _, query := range []struct {
		name  string
		query string
		args  []any
	}{
		{name: "first pair", query: `INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`, args: []any{itemA, itemB}},
		{name: "same item another origin", query: `INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`, args: []any{itemA, itemC}},
		{name: "same origin another item", query: `INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`, args: []any{itemB, itemB}},
	} {
		if err := exec(query.query, query.args...); err != nil {
			t.Fatalf("%s: inserting defect origin unit: %v", query.name, err)
		}
	}
	if err := exec(`INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`, itemA, itemB); err == nil {
		t.Fatal("inserting a duplicate (item_id, origin_item_id) pair succeeded")
	}

	fkCases := []struct {
		name  string
		query string
		args  []any
	}{
		{name: "missing origin item", query: `INSERT INTO defect_origins (item_id, unknown, at) VALUES (?, ?, ?)`, args: []any{999999, "x", at}},
		{name: "missing unit item", query: `INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`, args: []any{999999, itemA}},
		{name: "missing origin unit", query: `INSERT INTO defect_origin_units (item_id, origin_item_id) VALUES (?, ?)`, args: []any{itemA, 999999}},
	}
	for _, tc := range fkCases {
		err := exec(tc.query, tc.args...)
		if err == nil {
			t.Errorf("%s: insert with a missing referenced item succeeded", tc.name)
			continue
		}
		if !errors.Is(err, gorm.ErrForeignKeyViolated) {
			t.Errorf("%s: error = %v, want gorm.ErrForeignKeyViolated", tc.name, err)
		}
	}
}

// TestIntroducedByMigrationUpgrade checks upgrading a database created before
// 0008 keeps its rows and gains both tables.
func TestIntroducedByMigrationUpgrade(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openMigrationsAt(t, path, ledgerMigrationsThrough(t, "0006_metrics_project_at.sql"))

	oldApplied := ibTestAppliedMigrations(t, old)
	for _, file := range oldApplied {
		if file >= "0008_introduced_by.sql" {
			t.Fatalf("pre-upgrade migrations = %v, want none at or after 0008", oldApplied)
		}
	}
	var existing int64
	if err := old.Raw(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('defect_origins', 'defect_origin_units')`).Scan(&existing).Error; err != nil {
		t.Fatalf("checking pre-upgrade tables: %v", err)
	}
	if existing != 0 {
		t.Fatalf("pre-upgrade defect origin tables = %d, want 0", existing)
	}

	at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	item := itemRow{ProjectID: 7, Kind: KindUnit, Title: "before upgrade", Branch: ""}
	if err := old.Create(&item).Error; err != nil {
		t.Fatalf("seeding pre-upgrade item: %v", err)
	}
	event := eventRow{ItemID: item.ID, Position: 1, At: at, Event: EventCreated}
	if err := old.Create(&event).Error; err != nil {
		t.Fatalf("seeding pre-upgrade event: %v", err)
	}
	closeOld()

	clk := testclock.New(at)
	db, _ := openMigrationsAt(t, path, Module(Options{Clock: clk}))
	newApplied := ibTestAppliedMigrations(t, db)
	found := false
	for _, file := range newApplied {
		if file == "0008_introduced_by.sql" {
			found = true
		}
	}
	if !found {
		t.Fatalf("upgraded migrations = %v, want 0008_introduced_by.sql", newApplied)
	}
	if len(newApplied) < len(oldApplied) || !reflect.DeepEqual(newApplied[:len(oldApplied)], oldApplied) {
		t.Fatalf("upgraded migrations = %v, want prefix %v", newApplied, oldApplied)
	}

	var loaded []itemRow
	if err := db.Where("id = ?", item.ID).Find(&loaded).Error; err != nil {
		t.Fatalf("reading upgraded item: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Title != "before upgrade" || loaded[0].ProjectID != 7 || loaded[0].Kind != KindUnit {
		t.Fatalf("upgraded item = %+v, want pre-upgrade item", loaded)
	}

	origin := defectOriginRow{ItemID: item.ID, Unknown: "日志不全", At: at, By: nil}
	if err := db.Create(&origin).Error; err != nil {
		t.Fatalf("creating defect origin after upgrade: %v", err)
	}
	unit := defectOriginUnitRow{ItemID: item.ID, OriginItemID: item.ID}
	if err := db.Create(&unit).Error; err != nil {
		t.Fatalf("creating defect origin unit after upgrade: %v", err)
	}
	var origins []defectOriginRow
	if err := db.Where("item_id = ?", item.ID).Find(&origins).Error; err != nil {
		t.Fatalf("reading defect origin after upgrade: %v", err)
	}
	if len(origins) != 1 || origins[0].Unknown != "日志不全" || !origins[0].At.UTC().Equal(at) {
		t.Fatalf("defect origin after upgrade = %+v, want unknown row", origins)
	}
}

func ibTestOriginEqual(got, want DefectOrigin) bool {
	return got.Item == want.Item &&
		reflect.DeepEqual(got.Items, want.Items) &&
		got.Unknown == want.Unknown &&
		got.At.Equal(want.At) &&
		got.By == want.By
}

// TestIntroducedByOriginsRead checks Origins returns registered origins for
// multiple units, across projects, unknown and unregistered units, duplicates
// and missing IDs, with a query count independent of the number of IDs or units.
func TestIntroducedByOriginsRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project1 := f.external.addProject("example/app")
	project2 := f.external.addProject("example/lib")
	sid1 := f.sessions.add("architect-a", project1)
	sid2 := f.sessions.add("architect-b", project2)

	origin1 := ibTestAddItem(t, f, project1, KindUnit, 0, "origin 1", 0)
	origin2 := ibTestAddItem(t, f, project2, KindUnit, 0, "origin 2", 0)
	origin3 := ibTestAddItem(t, f, project1, KindUnit, 0, "origin 3", 0)
	targetA := ibTestAddItem(t, f, project1, KindUnit, 0, "target A", 0)
	targetB := ibTestAddItem(t, f, project1, KindUnit, 0, "target B", 0)
	targetC := ibTestAddItem(t, f, project2, KindUnit, 0, "target C", 0)
	targetD := ibTestAddItem(t, f, project1, KindUnit, 0, "target D", 0)
	at1 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	at2 := at1.Add(time.Hour)

	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		rows := []any{
			&defectOriginRow{ItemID: targetA, Unknown: "", At: at1, By: &sid1},
			&defectOriginRow{ItemID: targetB, Unknown: "日志不全", At: at2, By: &sid2},
			&defectOriginRow{ItemID: targetD, Unknown: "登记在服务", At: at1, By: nil},
		}
		for _, row := range rows {
			if err := tx.Create(row).Error; err != nil {
				return err
			}
		}
		for _, row := range []defectOriginUnitRow{
			{ItemID: targetA, OriginItemID: origin3},
			{ItemID: targetA, OriginItemID: origin2},
			{ItemID: targetA, OriginItemID: origin1},
		} {
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding defect origins: %v", err)
	}

	ids := []ItemID{targetA, targetB, targetC, targetD, targetA, 99999999}
	got, err := f.svc.Origins(f.db, ids)
	if err != nil {
		t.Fatalf("Origins: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("Origins returned %d entries, want 3: %+v", len(got), got)
	}
	wantA := DefectOrigin{Item: targetA, Items: []ItemID{origin1, origin2, origin3}, Unknown: "", At: at1, By: sid1}
	if value, ok := got[targetA]; !ok || !ibTestOriginEqual(value, wantA) {
		t.Errorf("Origins[targetA] = %+v (present=%v), want %+v", value, ok, wantA)
	}
	wantB := DefectOrigin{Item: targetB, Items: []ItemID{}, Unknown: "日志不全", At: at2, By: sid2}
	if value, ok := got[targetB]; !ok || !ibTestOriginEqual(value, wantB) {
		t.Errorf("Origins[targetB] = %+v (present=%v), want %+v", value, ok, wantB)
	}
	wantD := DefectOrigin{Item: targetD, Items: []ItemID{}, Unknown: "登记在服务", At: at1, By: 0}
	if value, ok := got[targetD]; !ok || !ibTestOriginEqual(value, wantD) {
		t.Errorf("Origins[targetD] = %+v (present=%v), want %+v", value, ok, wantD)
	}
	if _, ok := got[targetC]; ok {
		t.Errorf("Origins included unregistered item %d", targetC)
	}
	if _, ok := got[99999999]; ok {
		t.Errorf("Origins included missing item 99999999")
	}

	empty, err := f.svc.Origins(f.db, nil)
	if err != nil {
		t.Fatalf("Origins(nil): %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("Origins(nil) = %#v, want empty map", empty)
	}
	empty, err = f.svc.Origins(f.db, []ItemID{})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("Origins([]) = (%#v, %v), want empty map and nil error", empty, err)
	}

	largeOrigins := []ItemID{
		ibTestAddItem(t, f, project1, KindUnit, 0, "large origin 1", 0),
		ibTestAddItem(t, f, project2, KindUnit, 0, "large origin 2", 0),
		ibTestAddItem(t, f, project1, KindUnit, 0, "large origin 3", 0),
	}
	largeIDs := make([]ItemID, 0, 30)
	for i := 0; i < 30; i++ {
		target := ibTestAddItem(t, f, project1, KindUnit, 0, fmt.Sprintf("large target %d", i), 0)
		largeIDs = append(largeIDs, target)
		if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			row := defectOriginRow{ItemID: target, At: at1, By: &sid1}
			if i%5 == 0 {
				row.Unknown = "未查明"
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			if row.Unknown != "" {
				return nil
			}
			for _, origin := range largeOrigins {
				if err := tx.Create(&defectOriginUnitRow{ItemID: target, OriginItemID: origin}).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seeding large defect origin %d: %v", i, err)
		}
	}

	measure := func(ids []ItemID) int {
		t.Helper()
		var callErr error
		count := loadTestCountQueries(t, f.db, func() {
			_, callErr = f.svc.Origins(f.db, ids)
		})
		if callErr != nil {
			t.Fatalf("Origins: %v", callErr)
		}
		return count
	}
	smallCount := measure([]ItemID{targetA, targetB, targetD})
	largeCount := measure(largeIDs)
	if smallCount != largeCount {
		t.Errorf("Origins query count with 3 IDs = %d, with 30 IDs = %d, want equal", smallCount, largeCount)
	}
	if smallCount != 2 {
		t.Errorf("Origins query count = %d, want 2 (one per table)", smallCount)
	}
	emptyCount := measure(nil)
	if emptyCount != 0 {
		t.Errorf("Origins query count for empty IDs = %d, want 0", emptyCount)
	}
}

// TestIntroducedByInputUnknownFields checks the introduced_by object accepts
// only items and unknown and rejects unknown fields and wrong value types.
func TestIntroducedByInputUnknownFields(t *testing.T) {
	t.Parallel()

	type envelope struct {
		IntroducedBy *ledgerIntroducedByInput `json:"introduced_by"`
	}
	invalid := []struct {
		name string
		body string
		word string
	}{
		{name: "nested extra field", body: `{"introduced_by":{"items":["15"],"extra":true}}`, word: "unknown field"},
		{name: "nested second extra field", body: `{"introduced_by":{"unknown":"why","reason":"x"}}`, word: "unknown field"},
		{name: "nested snapshot field", body: `{"introduced_by":{"items":["15"],"unknown":"","at":"2026-01-02T03:04:05Z"}}`, word: "unknown field"},
		{name: "items wrong type", body: `{"introduced_by":{"items":"15"}}`, word: "cannot unmarshal"},
		{name: "items element wrong type", body: `{"introduced_by":{"items":[15]}}`, word: "cannot unmarshal"},
		{name: "unknown wrong type", body: `{"introduced_by":{"unknown":5}}`, word: "cannot unmarshal"},
	}
	for _, tc := range invalid {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var decoded envelope
			err := json.Unmarshal([]byte(tc.body), &decoded)
			if err == nil {
				t.Fatalf("decoding %s succeeded", tc.body)
			}
			if !strings.Contains(err.Error(), tc.word) {
				t.Errorf("error = %v, want it to contain %q", err, tc.word)
			}
		})
	}

	var direct ledgerIntroducedByInput
	if err := json.Unmarshal([]byte(`{"items":["15"],"extra":1}`), &direct); err == nil {
		t.Fatal("direct decode of an introduced_by object with an unknown field succeeded")
	}

	var decoded envelope
	if err := json.Unmarshal([]byte(`{"introduced_by":{"items":["15","example/lib#8"],"unknown":""}}`), &decoded); err != nil {
		t.Fatalf("decoding valid items: %v", err)
	}
	if decoded.IntroducedBy == nil || !reflect.DeepEqual(decoded.IntroducedBy.Items, []string{"15", "example/lib#8"}) ||
		decoded.IntroducedBy.Unknown != "" {
		t.Errorf("decoded items = %+v", decoded.IntroducedBy)
	}
	decoded = envelope{}
	if err := json.Unmarshal([]byte(`{"introduced_by":{"unknown":"日志不全"}}`), &decoded); err != nil {
		t.Fatalf("decoding valid unknown: %v", err)
	}
	if decoded.IntroducedBy == nil || decoded.IntroducedBy.Unknown != "日志不全" || len(decoded.IntroducedBy.Items) != 0 {
		t.Errorf("decoded unknown = %+v", decoded.IntroducedBy)
	}
	decoded = envelope{IntroducedBy: &ledgerIntroducedByInput{Unknown: "x"}}
	if err := json.Unmarshal([]byte(`{"introduced_by":null}`), &decoded); err != nil {
		t.Fatalf("decoding null introduced_by: %v", err)
	}
	if decoded.IntroducedBy != nil {
		t.Errorf("decoded null introduced_by = %+v, want nil", decoded.IntroducedBy)
	}
}

func ibTestErrDetail(t *testing.T, err error) string {
	t.Helper()
	var coded *apperr.Error
	if !errors.As(err, &coded) || coded == nil {
		t.Fatalf("error = %v, want *apperr.Error", err)
	}
	return coded.Detail
}

// TestIntroducedBySharedValidation checks the shared shape and reference
// validation rules for writing introduced_by.
func TestIntroducedBySharedValidation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ibTestLocalProjects(f)
	project1 := f.external.addProject("example/app")
	project2 := f.external.addProject("example/lib")
	f.sessions.add("architect", project1)
	owner := ibTestAddItem(t, f, project1, KindUnit, 0, "owner unit", 70)
	unit1 := ibTestAddItem(t, f, project1, KindUnit, 0, "unit one", 15)
	unit2 := ibTestAddItem(t, f, project2, KindUnit, 0, "unit two", 8)
	unit3 := ibTestAddItem(t, f, project1, KindUnit, 0, "unit three", 20)
	task := ibTestAddItem(t, f, project1, KindTask, 0, "task owner", 9)
	workItem := ibTestAddItem(t, f, project1, KindWorkItem, owner, "work item owner", 0)

	ownerItem := Item{ID: owner, Kind: KindUnit, Title: "owner unit", Project: project1}
	taskItem := Item{ID: task, Kind: KindTask, Title: "task owner", Project: project1}
	workItemOwner := Item{ID: workItem, Kind: KindWorkItem, Title: "work item owner", Project: project1}
	ctx := withSession(t.Context(), "architect")
	updateResolver := f.svc.updateIntroducedByResolver(ctx, f.db)

	shapeCases := []struct {
		name        string
		owner       Item
		in          *ledgerIntroducedByInput
		wantTitle   string
		wantDetails []string
	}{
		{
			name:        "task owner",
			owner:       taskItem,
			in:          &ledgerIntroducedByInput{Items: []string{strconv.Itoa(int(unit1))}},
			wantTitle:   "task owner",
			wantDetails: []string{"introduced_by", "unit"},
		},
		{
			name:        "work item owner",
			owner:       workItemOwner,
			in:          &ledgerIntroducedByInput{Unknown: "日志不全"},
			wantTitle:   "work item owner",
			wantDetails: []string{"introduced_by", "unit"},
		},
		{
			name:        "both items and unknown",
			owner:       ownerItem,
			in:          &ledgerIntroducedByInput{Items: []string{strconv.Itoa(int(unit1))}, Unknown: "日志不全"},
			wantTitle:   "owner unit",
			wantDetails: []string{"introduced_by", "both"},
		},
		{
			name:        "neither empty object",
			owner:       ownerItem,
			in:          &ledgerIntroducedByInput{},
			wantTitle:   "owner unit",
			wantDetails: []string{"introduced_by", "items", "unknown"},
		},
		{
			name:        "neither whitespace unknown",
			owner:       ownerItem,
			in:          &ledgerIntroducedByInput{Unknown: " \t\n "},
			wantTitle:   "owner unit",
			wantDetails: []string{"introduced_by", "items", "unknown"},
		},
		{
			name:        "nil input",
			owner:       ownerItem,
			in:          nil,
			wantTitle:   "owner unit",
			wantDetails: []string{"introduced_by", "items", "unknown"},
		},
	}
	for _, tc := range shapeCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseIntroducedBy(tc.owner, tc.in, func(ref string) (Item, error) {
				t.Errorf("resolver called for invalid shape with ref %q", ref)
				return Item{}, nil
			})
			if err == nil {
				t.Fatal("parseIntroducedBy succeeded")
			}
			code, ok := apperr.CodeOf(err)
			if !ok || code != apperr.InvalidArgument {
				t.Fatalf("error = %v (code %q, ok=%v), want invalid-argument", err, code, ok)
			}
			detail := ibTestErrDetail(t, err)
			if !strings.Contains(detail, tc.wantTitle) {
				t.Errorf("detail = %q, want it to name %q", detail, tc.wantTitle)
			}
			for _, want := range tc.wantDetails {
				if !strings.Contains(detail, want) {
					t.Errorf("detail = %q, want it to contain %q", detail, want)
				}
			}
		})
	}

	shape, err := checkIntroducedByShape(Item{Kind: KindUnit, Title: "new unit"}, &ledgerIntroducedByInput{Items: []string{"#15"}})
	if err != nil {
		t.Fatalf("checkIntroducedByShape for new unit: %v", err)
	}
	if !reflect.DeepEqual(shape.refs, []string{"#15"}) || shape.unknown != "" {
		t.Errorf("shape = %+v, want refs [#15]", shape)
	}

	value, err := parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{Unknown: "日志不全"}, func(ref string) (Item, error) {
		t.Errorf("resolver called for unknown introduced_by with ref %q", ref)
		return Item{}, nil
	})
	if err != nil {
		t.Fatalf("parseIntroducedBy unknown: %v", err)
	}
	if value.unknown != "日志不全" || value.items == nil || len(value.items) != 0 {
		t.Errorf("unknown value = %+v, want unknown 日志不全 and empty non-nil items", value)
	}

	value, err = parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{
		Items:   []string{"#20", "example/lib#8", strconv.Itoa(int(unit1)), "#15", "#20"},
		Unknown: "   ",
	}, updateResolver)
	if err != nil {
		t.Fatalf("parseIntroducedBy items: %v", err)
	}
	wantItems := []ItemID{unit1, unit2, unit3}
	sort.Slice(wantItems, func(i, j int) bool { return wantItems[i] < wantItems[j] })
	if value.unknown != "" || !reflect.DeepEqual(value.items, wantItems) {
		t.Errorf("items value = %+v, want items %v sorted and deduplicated", value, wantItems)
	}

	errorCases := []struct {
		name        string
		refs        []string
		wantCode    apperr.Code
		wantDetails []string
	}{
		{name: "missing item ID", refs: []string{"999999"}, wantCode: apperr.NotFound, wantDetails: []string{"introduced_by.items[0]"}},
		{name: "missing issue", refs: []string{"#999"}, wantCode: apperr.NotRecorded, wantDetails: []string{"introduced_by.items[0]"}},
		{name: "unknown project", refs: []string{"missing/lib#1"}, wantCode: apperr.UnknownProject, wantDetails: []string{"introduced_by.items[0]"}},
		{name: "malformed ref", refs: []string{"not-a-ref"}, wantCode: apperr.InvalidArgument, wantDetails: []string{"introduced_by.items[0]"}},
		{name: "non-unit item", refs: []string{strconv.Itoa(int(task))}, wantCode: apperr.InvalidArgument, wantDetails: []string{"introduced_by.items[0]", "not a unit", "task owner"}},
		{name: "owner itself by ID", refs: []string{strconv.Itoa(int(owner))}, wantCode: apperr.InvalidArgument, wantDetails: []string{"introduced_by.items[0]", "itself"}},
		{name: "owner itself by issue", refs: []string{"#70"}, wantCode: apperr.InvalidArgument, wantDetails: []string{"introduced_by.items[0]", "itself"}},
		{name: "second ref missing", refs: []string{"#15", "999999"}, wantCode: apperr.NotFound, wantDetails: []string{"introduced_by.items[1]"}},
	}
	for _, tc := range errorCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{Items: tc.refs}, updateResolver)
			if err == nil {
				t.Fatal("parseIntroducedBy succeeded")
			}
			code, ok := apperr.CodeOf(err)
			if !ok || code != tc.wantCode {
				t.Fatalf("error = %v (code %q, ok=%v), want code %q", err, code, ok, tc.wantCode)
			}
			detail := ibTestErrDetail(t, err)
			for _, want := range tc.wantDetails {
				if !strings.Contains(detail, want) {
					t.Errorf("detail = %q, want it to contain %q", detail, want)
				}
			}
		})
	}
}

func ibTestFailExternalSystems(f *fixture) *int {
	calls := 0
	unavailable := func() error {
		calls++
		return apperr.New(apperr.ExternalUnavailable, "external system unavailable")
	}
	f.external.RegisterFn = func(context.Context, string, string) (external.Project, error) {
		return external.Project{}, unavailable()
	}
	f.external.LocateFn = func(context.Context, string) (string, string, error) {
		return "", "", unavailable()
	}
	f.external.ResolveCommitFn = func(context.Context, external.ProjectID, string) (external.Commit, external.CommitState, error) {
		return external.Commit{}, "", unavailable()
	}
	f.external.OnTargetFn = func(context.Context, external.ProjectID, string) (bool, error) {
		return false, unavailable()
	}
	f.external.NotReachableFn = func(context.Context, external.ProjectID, string, []string) ([]string, error) {
		return nil, unavailable()
	}
	f.external.SegmentCommitsFn = func(context.Context, external.ProjectID, string, string) ([]string, error) {
		return nil, unavailable()
	}
	f.external.ChangeSizeFn = func(context.Context, external.ProjectID, string, string) (external.Size, error) {
		return external.Size{}, unavailable()
	}
	f.external.RefreshFn = func(context.Context, external.ProjectID) error {
		return unavailable()
	}
	return &calls
}

func ibTestCheckNoExternalSystemCalls(t *testing.T, f *fixture, calls *int) {
	t.Helper()
	if *calls != 0 {
		t.Errorf("external system callbacks called %d times, want 0", *calls)
	}
	for _, method := range []string{
		"Register", "Locate", "AddClone", "Facts", "TargetCommits", "Outages",
		"ResolveCommit", "OnTarget", "NotReachable", "SegmentCommits", "ChangeSize",
		"Refresh", "Changes",
	} {
		if got := f.external.callCount(method); got != 0 {
			t.Errorf("%s called %d times, want 0", method, got)
		}
	}
}

// TestIntroducedBySharedValidationSkipsExternalSystems checks shared
// introduced_by validation on create and update paths reads only the ledger and
// project registry, never GitHub or git.
func TestIntroducedBySharedValidationSkipsExternalSystems(t *testing.T) {
	t.Parallel()

	t.Run("update path", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ibTestLocalProjects(f)
		project1 := f.external.addProject("example/app")
		project2 := f.external.addProject("example/lib")
		f.sessions.add("architect", project1)
		owner := ibTestAddItem(t, f, project1, KindUnit, 0, "owner unit", 70)
		unit1 := ibTestAddItem(t, f, project1, KindUnit, 0, "unit one", 15)
		unit2 := ibTestAddItem(t, f, project2, KindUnit, 0, "unit two", 8)
		calls := ibTestFailExternalSystems(f)
		ownerItem := Item{ID: owner, Kind: KindUnit, Title: "owner unit", Project: project1}
		ctx := withSession(t.Context(), "architect")

		var got introducedByValue
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			resolver := f.svc.updateIntroducedByResolver(ctx, tx)
			var parseErr error
			got, parseErr = parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{
				Items: []string{"#15", "example/lib#8", strconv.Itoa(int(unit1))},
			}, resolver)
			return parseErr
		})
		if err != nil {
			t.Fatalf("update path validation: %v", err)
		}
		wantItems := []ItemID{unit1, unit2}
		sort.Slice(wantItems, func(i, j int) bool { return wantItems[i] < wantItems[j] })
		if !reflect.DeepEqual(got.items, wantItems) || got.unknown != "" {
			t.Errorf("update path value = %+v, want items %v", got, wantItems)
		}
		ibTestCheckNoExternalSystemCalls(t, f, calls)
	})

	t.Run("create path", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ibTestLocalProjects(f)
		project1 := f.external.addProject("example/app")
		project2 := f.external.addProject("example/lib")
		owner := ibTestAddItem(t, f, project1, KindUnit, 0, "owner unit", 70)
		batch := ibTestAddItem(t, f, project1, KindUnit, 0, "batch unit", 41)
		existing := ibTestAddItem(t, f, project1, KindUnit, 0, "existing unit", 15)
		cross := ibTestAddItem(t, f, project2, KindUnit, 0, "cross unit", 8)
		task := ibTestAddItem(t, f, project1, KindTask, 0, "batch task", 50)
		calls := ibTestFailExternalSystems(f)

		items := []createItem{
			{kind: KindUnit, title: "owner unit", issue: createInt(70), issueValue: 70, id: owner, isNew: true},
			{kind: KindUnit, title: "batch unit", issue: createInt(41), issueValue: 41, id: batch, isNew: true},
			{kind: KindTask, title: "batch task", issue: createInt(50), issueValue: 50, id: task, isNew: true},
		}
		batchByIssue := map[int]int{70: 0, 41: 1, 50: 2}
		project, ok := f.external.projectByID(project1)
		if !ok {
			t.Fatal("project1 is missing from the fake external service")
		}
		ownerItem := Item{ID: owner, Kind: KindUnit, Title: "owner unit", Project: project1}

		var got introducedByValue
		var selfErr, selfIssueErr, taskErr error
		err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
			resolver := f.svc.createIntroducedByResolver(tx, project, batchByIssue, items)
			var parseErr error
			got, parseErr = parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{
				Items: []string{"#15", "example/lib#8", "#41", "#41"},
			}, resolver)
			if parseErr != nil {
				return parseErr
			}
			_, selfErr = parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{
				Items: []string{strconv.Itoa(int(owner))},
			}, resolver)
			_, selfIssueErr = parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{
				Items: []string{"#70"},
			}, resolver)
			_, taskErr = parseIntroducedBy(ownerItem, &ledgerIntroducedByInput{
				Items: []string{"#50"},
			}, resolver)
			return nil
		})
		if err != nil {
			t.Fatalf("create path validation: %v", err)
		}
		wantItems := []ItemID{batch, existing, cross}
		sort.Slice(wantItems, func(i, j int) bool { return wantItems[i] < wantItems[j] })
		if !reflect.DeepEqual(got.items, wantItems) || got.unknown != "" {
			t.Errorf("create path value = %+v, want items %v", got, wantItems)
		}
		for name, err := range map[string]error{"self ID": selfErr, "self issue": selfIssueErr, "task": taskErr} {
			if err == nil {
				t.Errorf("%s: parse succeeded, want invalid-argument", name)
				continue
			}
			if code, ok := apperr.CodeOf(err); !ok || code != apperr.InvalidArgument {
				t.Errorf("%s: error = %v (code %q, ok=%v), want invalid-argument", name, err, code, ok)
			}
			detail := ibTestErrDetail(t, err)
			if name != "task" && !strings.Contains(detail, "itself") {
				t.Errorf("%s: detail = %q, want it to mention itself", name, detail)
			}
			if name == "task" && !strings.Contains(detail, "not a unit") {
				t.Errorf("%s: detail = %q, want it to say not a unit", name, detail)
			}
		}
		ibTestCheckNoExternalSystemCalls(t, f, calls)
	})
}

// TestIntroducedByWriteHelpers checks inserting, replacing and reading the two
// tables, including reads in the caller's transaction and rejected invalid values.
func TestIntroducedByWriteHelpers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project1 := f.external.addProject("example/app")
	project2 := f.external.addProject("example/lib")
	sid1 := f.sessions.add("architect-a", project1)
	sid2 := f.sessions.add("architect-b", project1)
	target := ibTestAddItem(t, f, project1, KindUnit, 0, "target", 70)
	origin1 := ibTestAddItem(t, f, project1, KindUnit, 0, "origin 1", 15)
	origin2 := ibTestAddItem(t, f, project2, KindUnit, 0, "origin 2", 8)
	at1 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	at2 := at1.Add(time.Hour)
	at3 := at2.Add(time.Hour)

	value1 := introducedByValue{items: []ItemID{origin1, origin2}, unknown: ""}
	var inTx map[ItemID]DefectOrigin
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		if err := insertIntroducedBy(tx, target, value1, at1, sid1); err != nil {
			return err
		}
		var readErr error
		inTx, readErr = f.svc.Origins(tx, []ItemID{target})
		return readErr
	})
	if err != nil {
		t.Fatalf("insertIntroducedBy: %v", err)
	}
	want1 := DefectOrigin{Item: target, Items: []ItemID{origin1, origin2}, Unknown: "", At: at1, By: sid1}
	if got, ok := inTx[target]; !ok || !ibTestOriginEqual(got, want1) {
		t.Errorf("Origins inside write transaction = %+v (present=%v), want %+v", got, ok, want1)
	}

	var storedOrigins []defectOriginRow
	if readErr := f.db.Where("item_id = ?", target).Find(&storedOrigins).Error; readErr != nil {
		t.Fatalf("reading defect origin row: %v", readErr)
	}
	if len(storedOrigins) != 1 || storedOrigins[0].Unknown != "" || !storedOrigins[0].At.UTC().Equal(at1) ||
		storedOrigins[0].By == nil || *storedOrigins[0].By != sid1 {
		t.Errorf("stored defect origin = %+v, want one row with at1 and by sid1", storedOrigins)
	}
	var storedUnits []defectOriginUnitRow
	if readErr := f.db.Where("item_id = ?", target).Order("origin_item_id ASC").Find(&storedUnits).Error; readErr != nil {
		t.Fatalf("reading defect origin unit rows: %v", readErr)
	}
	if len(storedUnits) != 2 || storedUnits[0].OriginItemID != origin1 || storedUnits[1].OriginItemID != origin2 {
		t.Errorf("stored defect origin units = %+v, want %d and %d", storedUnits, origin1, origin2)
	}

	value2 := introducedByValue{items: []ItemID{}, unknown: "日志不全"}
	err = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return replaceIntroducedBy(tx, target, value2, at2, sid2)
	})
	if err != nil {
		t.Fatalf("replaceIntroducedBy unknown: %v", err)
	}
	got := ibTestReadOrigin(t, f.svc, f.db, target)
	want2 := DefectOrigin{Item: target, Items: []ItemID{}, Unknown: "日志不全", At: at2, By: sid2}
	if !ibTestOriginEqual(got, want2) {
		t.Errorf("replaced origin = %+v, want %+v", got, want2)
	}
	if count := ibTestOriginUnitCount(t, f.db, target); count != 0 {
		t.Errorf("defect_origin_units after replacing with unknown = %d, want 0", count)
	}

	value3 := introducedByValue{items: []ItemID{origin2}, unknown: ""}
	err = dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return replaceIntroducedBy(tx, target, value3, at3, sid1)
	})
	if err != nil {
		t.Fatalf("replaceIntroducedBy unit: %v", err)
	}
	got = ibTestReadOrigin(t, f.svc, f.db, target)
	want3 := DefectOrigin{Item: target, Items: []ItemID{origin2}, Unknown: "", At: at3, By: sid1}
	if !ibTestOriginEqual(got, want3) {
		t.Errorf("replaced origin = %+v, want %+v", got, want3)
	}
	if count := ibTestOriginUnitCount(t, f.db, target); count != 1 {
		t.Errorf("defect_origin_units after replacing with one unit = %d, want 1", count)
	}

	badTarget := ibTestAddItem(t, f, project1, KindUnit, 0, "bad target", 0)
	beforeBad := dbtest.Dump(t, f.db)
	badValues := []introducedByValue{
		{items: []ItemID{}, unknown: ""},
		{items: nil, unknown: " \t "},
		{items: []ItemID{origin1}, unknown: "日志不全"},
	}
	for i, bad := range badValues {
		insertErr := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return insertIntroducedBy(tx, badTarget, bad, at1, sid1)
		})
		if insertErr == nil {
			t.Errorf("insertIntroducedBy invalid value %d succeeded", i)
		}
		replaceErr := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return replaceIntroducedBy(tx, target, bad, at1, sid1)
		})
		if replaceErr == nil {
			t.Errorf("replaceIntroducedBy invalid value %d succeeded", i)
		}
		if after := dbtest.Dump(t, f.db); after != beforeBad {
			t.Fatalf("invalid value %d changed the database", i)
		}
	}

	faultTarget := ibTestAddItem(t, f, project1, KindUnit, 0, "fault target", 0)
	dbtest.FailEachWrite(t, f.db, f.fault, func() error {
		return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return insertIntroducedBy(tx, faultTarget, value1, at1, sid1)
		})
	})
	if got := ibTestReadOrigin(t, f.svc, f.db, faultTarget); !reflect.DeepEqual(got.Items, value1.items) || got.Unknown != "" {
		t.Errorf("insert after FailEachWrite = %+v, want items %v", got, value1.items)
	}
	dbtest.FailEachWrite(t, f.db, f.fault, func() error {
		return dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
			return replaceIntroducedBy(tx, faultTarget, value2, at2, sid2)
		})
	})
	if got := ibTestReadOrigin(t, f.svc, f.db, faultTarget); got.Unknown != "日志不全" || len(got.Items) != 0 {
		t.Errorf("replace after FailEachWrite = %+v, want unknown 日志不全", got)
	}
}

func ibTestReadOrigin(t *testing.T, svc *service, db *gorm.DB, id ItemID) DefectOrigin {
	t.Helper()
	var got map[ItemID]DefectOrigin
	var err error
	if readErr := dbtx.Read(t.Context(), db, func(tx *gorm.DB) error {
		got, err = svc.Origins(tx, []ItemID{id})
		return err
	}); readErr != nil {
		t.Fatalf("Origins(%d): %v", id, readErr)
	}
	return got[id]
}

func ibTestOriginUnitCount(t *testing.T, db *gorm.DB, id ItemID) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&defectOriginUnitRow{}).Where("item_id = ?", id).Count(&count).Error; err != nil {
		t.Fatalf("counting defect origin units of %d: %v", id, err)
	}
	return count
}

// TestIntroducedByHistoryChanges checks the introduced_by history read skips
// changes without introduced_by and first-registration null values and returns
// earlier snapshots in sequence order.
func TestIntroducedByHistoryChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	item := ibTestAddItem(t, f, project, KindUnit, 0, "history unit", 70)
	other := ibTestAddItem(t, f, project, KindUnit, 0, "other unit", 71)
	at := f.clock.Now()

	addChange := func(tx *gorm.DB, itemID ItemID, kind string, data string) error {
		id := itemID
		return tx.Create(&changeRow{
			ProjectID: project,
			ItemID:    &id,
			Kind:      kind,
			At:        at,
			Data:      data,
		}).Error
	}
	snap1 := `{"items":[15],"unknown":"","at":"2026-01-02T03:04:05Z","by":7}`
	snap2 := `{"items":[8],"unknown":"","at":"2026-01-03T03:04:05Z","by":9}`
	err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		rows := []struct {
			item ItemID
			kind string
			data string
		}{
			{item, ChangeItemUpdated, `{"fields":["title"],"before":{"title":"old"},"after":{"title":"new"}}`},
			{item, ChangeItemUpdated, `{"fields":["introduced_by"],"before":{"introduced_by":null},"after":{"introduced_by":` + snap1 + `}}`},
			{item, ChangeItemUpdated, `{"fields":["introduced_by"],"before":{"introduced_by":` + snap1 + `},"after":{"introduced_by":` + snap2 + `}}`},
			{item, ChangeItemUpdated, `{"fields":["title","introduced_by"],"before":{"title":"t","introduced_by":` + snap2 + `},"after":{}}`},
			{item, ChangeEvent, `{"fields":["introduced_by"],"before":{"introduced_by":` + snap1 + `},"after":{}}`},
			{other, ChangeItemUpdated, `{"fields":["introduced_by"],"before":{"introduced_by":` + snap1 + `},"after":{}}`},
		}
		for _, row := range rows {
			if err := addChange(tx, row.item, row.kind, row.data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seeding item-updated changes: %v", err)
	}

	var history []json.RawMessage
	err = dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var readErr error
		history, readErr = introducedByHistory(tx, item)
		return readErr
	})
	if err != nil {
		t.Fatalf("introducedByHistory: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("history length = %d, want 2: %s", len(history), history)
	}
	type decodedSnapshot struct {
		Items   []ItemID          `json:"items"`
		Unknown string            `json:"unknown"`
		At      time.Time         `json:"at"`
		By      session.SessionID `json:"by"`
	}
	want := []struct {
		items []ItemID
		at    time.Time
		by    session.SessionID
	}{
		{items: []ItemID{15}, at: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), by: 7},
		{items: []ItemID{8}, at: time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC), by: 9},
	}
	for i, raw := range history {
		var got decodedSnapshot
		if decodeErr := json.Unmarshal(raw, &got); decodeErr != nil {
			t.Fatalf("decoding history[%d] %s: %v", i, raw, decodeErr)
		}
		if !reflect.DeepEqual(got.Items, want[i].items) || got.Unknown != "" ||
			!got.At.Equal(want[i].at) || got.By != want[i].by {
			t.Errorf("history[%d] = %+v, want items %v at %v by %d",
				i, got, want[i].items, want[i].at, want[i].by)
		}
	}

	empty, err := introducedByHistory(f.db, 99999999)
	if err != nil {
		t.Fatalf("introducedByHistory for missing item: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("introducedByHistory for missing item = %#v, want empty non-nil slice", empty)
	}

	if err := dbtx.Write(t.Context(), f.db, func(tx *gorm.DB) error {
		return addChange(tx, other, ChangeItemUpdated, `not json`)
	}); err != nil {
		t.Fatalf("seeding invalid change: %v", err)
	}
	if _, err := introducedByHistory(f.db, other); err == nil {
		t.Fatal("introducedByHistory accepted invalid change data")
	}
}

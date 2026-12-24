package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/changelog"
	changelogdb "github.com/vislake/speed/pkg/changelog/db"
	"github.com/vislake/speed/pkg/config"
	cfgjson "github.com/vislake/speed/pkg/config/format/json"
	"github.com/vislake/speed/pkg/core"
	"github.com/vislake/speed/pkg/db"
	"github.com/vislake/speed/pkg/db/sqlite"
	speedhttp "github.com/vislake/speed/pkg/http"
	speedlog "github.com/vislake/speed/pkg/log"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/metrics"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/peers"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/testclock"
	"github.com/wangzw/devflow/internal/train"
	"github.com/wangzw/devflow/internal/worker"
)

type columnInfo struct {
	NotNull int
	PK      int
	Default string
}

func readColumns(t *testing.T, handle *gorm.DB, table string) map[string]columnInfo {
	t.Helper()
	var rows []struct {
		Name    string
		NotNull int    `gorm:"column:not_null"`
		PK      int    `gorm:"column:pk"`
		Default string `gorm:"column:dflt_value"`
	}
	if err := handle.Raw(`SELECT name, "notnull" AS not_null, pk, COALESCE(dflt_value, '') AS dflt_value FROM pragma_table_info(?)`, table).Scan(&rows).Error; err != nil {
		t.Fatalf("read columns of %s: %v", table, err)
	}
	out := make(map[string]columnInfo, len(rows))
	for _, row := range rows {
		out[row.Name] = columnInfo{NotNull: row.NotNull, PK: row.PK, Default: row.Default}
	}
	return out
}

func notificationNumbers(t *testing.T, handle *gorm.DB) []int64 {
	t.Helper()
	var rows []struct {
		Number int64
	}
	if err := handle.Raw("SELECT number FROM notifications ORDER BY number").Scan(&rows).Error; err != nil {
		t.Fatalf("read notification numbers: %v", err)
	}
	out := make([]int64, len(rows))
	for i, row := range rows {
		out[i] = row.Number
	}
	return out
}

func openNotifyMigrationsAt(t *testing.T, path string, mod core.Module) (*gorm.DB, func()) {
	t.Helper()
	reg := core.New()
	reg.Register(sqlite.Module())
	reg.Register(config.Module())
	reg.Register(mod)
	declarations := []core.Declaration{{Name: mod.Name, AllResources: true}}
	reg.Supply(dbtest.ConfigReader(t, dbtx.DSN(path)), config.ModuleName)

	opened := make(chan *gorm.DB, 1)
	finished := make(chan error, 1)
	release := make(chan struct{})
	go func() {
		finished <- reg.Drive(t.Context(), core.Drive{
			Depth:         core.StageMigrate,
			Participants:  []string{sqlite.ModuleName},
			DeclaringOnly: declarations,
			Action: func(_ context.Context, r *core.Registry) error {
				database, err := core.Resolve[db.Database](r)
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

func notifyMigrationsThrough(t *testing.T, last string) core.Module {
	t.Helper()
	entries, err := fs.ReadDir(migrationFS(), "sqlite")
	if err != nil {
		t.Fatalf("reading notify migrations: %v", err)
	}
	files := fstest.MapFS{}
	included := false
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() > last {
			continue
		}
		body, readErr := fs.ReadFile(migrationFS(), "sqlite/"+entry.Name())
		if readErr != nil {
			t.Fatalf("reading migration %s: %v", entry.Name(), readErr)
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
		Resources: []any{db.Migrations{FS: files}},
	}
}

func appliedNotifyMigrations(t *testing.T, handle *gorm.DB) []string {
	t.Helper()
	var rows []struct {
		File string `gorm:"column:file"`
	}
	if err := handle.Raw(`SELECT file FROM db_migrations WHERE module = ? ORDER BY rowid`, ModuleName).Scan(&rows).Error; err != nil {
		t.Fatalf("reading applied notify migrations: %v", err)
	}
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.File
	}
	return out
}

// TestMigrationCreatesTables checks that the notify migrations create the six
// tables with their constraints, non-reused numbers, recipient cascade, allowed
// position streams, empty shelved-change table, upgrade markers and read-position
// marker row.
func TestMigrationCreatesTables(t *testing.T) {
	t.Parallel()
	handle := dbtest.Open(t, Module(Options{}))
	db := handle.WithContext(t.Context())

	if got, want := appliedNotifyMigrations(t, db), []string{"0001_notifications.sql", "0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql", "0005_notify_read_positions.sql"}; !slices.Equal(got, want) {
		t.Errorf("applied notify migrations = %v, want %v", got, want)
	}

	for _, table := range []string{"notifications", "notification_recipients", "notify_positions", "notify_shelved", "notify_issue_marks", "notify_reads"} {
		if !db.Migrator().HasTable(table) {
			t.Errorf("table %q was not created", table)
		}
	}

	notifications := readColumns(t, db, "notifications")
	if len(notifications) != 8 {
		t.Errorf("notifications has %d columns, want 8: %v", len(notifications), notifications)
	}
	if got := notifications["number"].PK; got != 1 {
		t.Errorf("notifications.number pk = %d, want 1", got)
	}
	for _, name := range []string{"project_id", "item_id", "event", "at", "text", "data", "created_at"} {
		col, ok := notifications[name]
		if !ok {
			t.Errorf("notifications has no column %q", name)
			continue
		}
		if col.NotNull != 1 {
			t.Errorf("notifications.%s notnull = %d, want 1", name, col.NotNull)
		}
	}

	recipients := readColumns(t, db, "notification_recipients")
	if len(recipients) != 3 {
		t.Errorf("notification_recipients has %d columns, want 3: %v", len(recipients), recipients)
	}
	if got := recipients["session_id"].PK; got != 1 {
		t.Errorf("notification_recipients.session_id pk = %d, want 1", got)
	}
	if got := recipients["number"].PK; got != 2 {
		t.Errorf("notification_recipients.number pk = %d, want 2", got)
	}
	for _, name := range []string{"session_id", "number"} {
		if got := recipients[name].NotNull; got != 1 {
			t.Errorf("notification_recipients.%s notnull = %d, want 1", name, got)
		}
	}
	deliveredAt, ok := recipients["delivered_at"]
	if !ok {
		t.Error("notification_recipients has no column \"delivered_at\"")
	} else if deliveredAt.NotNull != 0 || deliveredAt.PK != 0 {
		t.Errorf("notification_recipients.delivered_at = %+v, want nullable non-key column", deliveredAt)
	}

	positions := readColumns(t, db, "notify_positions")
	if len(positions) != 2 {
		t.Errorf("notify_positions has %d columns, want 2: %v", len(positions), positions)
	}
	if got := positions["stream"].PK; got != 1 {
		t.Errorf("notify_positions.stream pk = %d, want 1", got)
	}
	for _, name := range []string{"stream", "seq"} {
		if got := positions[name].NotNull; got != 1 {
			t.Errorf("notify_positions.%s notnull = %d, want 1", name, got)
		}
	}

	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	insertNotification := func() error {
		return db.Exec("INSERT INTO notifications (event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?)",
			"anomaly", at, "hello", `{"anomalies":[1]}`, at).Error
	}
	for i := 0; i < 2; i++ {
		if err := insertNotification(); err != nil {
			t.Fatalf("insert notification %d: %v", i+1, err)
		}
	}
	if got := notificationNumbers(t, db); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("notification numbers = %v, want [1 2]", got)
	}

	var first struct {
		Number    int64 `gorm:"column:number"`
		ProjectID int64 `gorm:"column:project_id"`
		ItemID    int64 `gorm:"column:item_id"`
	}
	if err := db.Raw("SELECT number, project_id, item_id FROM notifications WHERE number = ?", 1).Scan(&first).Error; err != nil {
		t.Fatalf("read first notification: %v", err)
	}
	if first.ProjectID != 0 || first.ItemID != 0 {
		t.Errorf("first notification project_id, item_id = %d, %d, want 0, 0", first.ProjectID, first.ItemID)
	}

	if err := db.Exec("INSERT INTO notifications (at, text, data, created_at) VALUES (?, ?, ?, ?)", at, "x", "{}", at).Error; err == nil {
		t.Error("inserting a notification without event succeeded")
	}

	if err := db.Exec("INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)", 5, 2).Error; err != nil {
		t.Fatalf("insert first recipient: %v", err)
	}
	if err := db.Exec("INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)", 6, 2).Error; err != nil {
		t.Fatalf("insert second recipient: %v", err)
	}
	if err := db.Exec("INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)", 5, 2).Error; err == nil {
		t.Error("inserting a duplicate recipient succeeded")
	}
	if err := db.Exec("INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)", 7, 999).Error; err == nil {
		t.Error("inserting a recipient for a missing notification succeeded")
	}
	var recipientCount int
	if err := db.Raw("SELECT count(*) FROM notification_recipients").Scan(&recipientCount).Error; err != nil {
		t.Fatalf("count recipients: %v", err)
	}
	if recipientCount != 2 {
		t.Errorf("recipient count = %d, want 2", recipientCount)
	}
	var nullDeliveredAt int
	if err := db.Raw("SELECT count(*) FROM notification_recipients WHERE delivered_at IS NULL").Scan(&nullDeliveredAt).Error; err != nil {
		t.Fatalf("count recipients without delivered_at: %v", err)
	}
	if nullDeliveredAt != 2 {
		t.Errorf("recipients with null delivered_at = %d, want 2", nullDeliveredAt)
	}
	if err := db.Exec("DELETE FROM notifications WHERE number = ?", 2).Error; err != nil {
		t.Fatalf("delete notification 2: %v", err)
	}
	if err := db.Raw("SELECT count(*) FROM notification_recipients").Scan(&recipientCount).Error; err != nil {
		t.Fatalf("count recipients after delete: %v", err)
	}
	if recipientCount != 0 {
		t.Errorf("recipient count after deleting notification 2 = %d, want 0", recipientCount)
	}
	if err := insertNotification(); err != nil {
		t.Fatalf("insert notification after delete: %v", err)
	}
	if got := notificationNumbers(t, db); !slices.Equal(got, []int64{1, 3}) {
		t.Errorf("notification numbers after delete and insert = %v, want [1 3]", got)
	}

	var positionCount int
	if err := db.Raw("SELECT count(*) FROM notify_positions").Scan(&positionCount).Error; err != nil {
		t.Fatalf("count positions: %v", err)
	}
	if positionCount != 0 {
		t.Errorf("initial notify_positions count = %d, want 0", positionCount)
	}
	if err := db.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "other", 1).Error; err == nil {
		t.Error("inserting an unknown position stream succeeded")
	}
	if err := db.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, NULL)", "ledger").Error; err == nil {
		t.Error("inserting a null position seq succeeded")
	}
	for _, row := range []struct {
		stream string
		seq    int64
	}{{"ledger", 10}, {"external", 20}, {"train", 10}} {
		if err := db.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", row.stream, row.seq).Error; err != nil {
			t.Fatalf("insert position %s: %v", row.stream, err)
		}
	}
	if err := db.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "ledger", 99).Error; err == nil {
		t.Error("inserting a duplicate position stream succeeded")
	}
	if err := db.Raw("SELECT count(*) FROM notify_positions").Scan(&positionCount).Error; err != nil {
		t.Fatalf("count positions after failures: %v", err)
	}
	if positionCount != 3 {
		t.Errorf("notify_positions count after failed inserts = %d, want 3", positionCount)
	}

	var shelvedCount int
	if err := db.Raw("SELECT count(*) FROM notify_shelved").Scan(&shelvedCount).Error; err != nil {
		t.Fatalf("count shelved changes: %v", err)
	}
	if shelvedCount != 0 {
		t.Errorf("initial notify_shelved count = %d, want 0", shelvedCount)
	}

	shelved := readColumns(t, db, "notify_shelved")
	if len(shelved) != 7 {
		t.Errorf("notify_shelved has %d columns, want 7: %v", len(shelved), shelved)
	}
	if got := shelved["stream"].PK; got != 1 {
		t.Errorf("notify_shelved.stream pk = %d, want 1", got)
	}
	if got := shelved["seq"].PK; got != 2 {
		t.Errorf("notify_shelved.seq pk = %d, want 2", got)
	}
	for _, name := range []string{"stream", "seq", "project_id", "attempts", "last_error", "first_failed_at", "last_failed_at"} {
		col, ok := shelved[name]
		if !ok {
			t.Errorf("notify_shelved has no column %q", name)
			continue
		}
		if col.NotNull != 1 {
			t.Errorf("notify_shelved.%s notnull = %d, want 1", name, col.NotNull)
		}
	}
	for _, table := range []string{"notify_positions", "notify_shelved", "notify_issue_marks", "notify_reads"} {
		var foreignKeys []struct {
			From  string `gorm:"column:from"`
			Table string `gorm:"column:table"`
		}
		if err := db.Raw(`SELECT "from", "table" FROM pragma_foreign_key_list(?)`, table).Scan(&foreignKeys).Error; err != nil {
			t.Fatalf("read foreign keys of %s: %v", table, err)
		}
		if len(foreignKeys) != 0 {
			t.Errorf("%s foreign keys = %+v, want none", table, foreignKeys)
		}
	}

	marks := readColumns(t, db, "notify_issue_marks")
	if len(marks) != 3 {
		t.Errorf("notify_issue_marks has %d columns, want 3: %v", len(marks), marks)
	}
	if got := marks["project_id"].PK; got != 1 {
		t.Errorf("notify_issue_marks.project_id pk = %d, want 1", got)
	}
	if got := marks["issue"].PK; got != 2 {
		t.Errorf("notify_issue_marks.issue pk = %d, want 2", got)
	}
	if got := marks["seq"].PK; got != 0 {
		t.Errorf("notify_issue_marks.seq pk = %d, want 0", got)
	}
	for _, name := range []string{"project_id", "issue", "seq"} {
		col, ok := marks[name]
		if !ok {
			t.Errorf("notify_issue_marks has no column %q", name)
			continue
		}
		if col.NotNull != 1 {
			t.Errorf("notify_issue_marks.%s notnull = %d, want 1", name, col.NotNull)
		}
	}

	type issueMarkRow struct {
		ProjectID int64 `gorm:"column:project_id"`
		Issue     int64 `gorm:"column:issue"`
		Seq       int64 `gorm:"column:seq"`
	}
	var markerRows []issueMarkRow
	if err := db.Raw("SELECT project_id, issue, seq FROM notify_issue_marks ORDER BY project_id, issue").Scan(&markerRows).Error; err != nil {
		t.Fatalf("read notify_issue_marks: %v", err)
	}
	if want := []issueMarkRow{{ProjectID: 0, Issue: 0, Seq: 0}}; !slices.Equal(markerRows, want) {
		t.Errorf("initial notify_issue_marks = %+v, want %+v", markerRows, want)
	}

	if err := db.Exec("INSERT INTO notify_shelved (stream, seq, attempts, last_error, first_failed_at, last_failed_at) VALUES (?, ?, ?, ?, ?, ?)",
		"other", 1, 1, "boom", at, at).Error; err == nil {
		t.Error("inserting an unknown shelved stream succeeded")
	}
	firstFailedAt := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	lastFailedAt := firstFailedAt.Add(time.Minute)
	for _, stream := range []string{"ledger", "external", "train"} {
		if err := db.Exec("INSERT INTO notify_shelved (stream, seq, attempts, last_error, first_failed_at, last_failed_at) VALUES (?, ?, ?, ?, ?, ?)",
			stream, 7, 2, "boom", firstFailedAt, lastFailedAt).Error; err != nil {
			t.Fatalf("insert shelved change %s: %v", stream, err)
		}
	}
	if err := db.Exec("INSERT INTO notify_shelved (stream, seq, attempts, last_error, first_failed_at, last_failed_at) VALUES (?, ?, ?, ?, ?, ?)",
		"ledger", 7, 1, "duplicate", at, at).Error; err == nil {
		t.Error("inserting a duplicate shelved change succeeded")
	}
	if err := db.Raw("SELECT count(*) FROM notify_shelved").Scan(&shelvedCount).Error; err != nil {
		t.Fatalf("count shelved changes after failures: %v", err)
	}
	if shelvedCount != 3 {
		t.Errorf("notify_shelved count after failed inserts = %d, want 3", shelvedCount)
	}
	var stored struct {
		ProjectID     int64     `gorm:"column:project_id"`
		Attempts      int64     `gorm:"column:attempts"`
		LastError     string    `gorm:"column:last_error"`
		FirstFailedAt time.Time `gorm:"column:first_failed_at"`
		LastFailedAt  time.Time `gorm:"column:last_failed_at"`
	}
	if err := db.Raw(`SELECT project_id, attempts, last_error, first_failed_at, last_failed_at
		FROM notify_shelved WHERE stream = ? AND seq = ?`, "train", 7).Scan(&stored).Error; err != nil {
		t.Fatalf("read shelved change: %v", err)
	}
	if stored.ProjectID != 0 || stored.Attempts != 2 || stored.LastError != "boom" ||
		!stored.FirstFailedAt.Equal(firstFailedAt) || !stored.LastFailedAt.Equal(lastFailedAt) {
		t.Errorf("shelved change = %+v, want project 0, attempts 2, boom, %v, %v", stored, firstFailedAt, lastFailedAt)
	}

	reads := readColumns(t, db, "notify_reads")
	if len(reads) != 4 {
		t.Errorf("notify_reads has %d columns, want 4: %v", len(reads), reads)
	}
	if got := reads["session_id"].PK; got != 1 {
		t.Errorf("notify_reads.session_id pk = %d, want 1", got)
	}
	for name, wantNotNull := range map[string]int{"session_id": 1, "acked": 1, "offered": 1, "queried_at": 0} {
		col, ok := reads[name]
		if !ok {
			t.Errorf("notify_reads has no column %q", name)
			continue
		}
		if col.NotNull != wantNotNull {
			t.Errorf("notify_reads.%s notnull = %d, want %d", name, col.NotNull, wantNotNull)
		}
	}
	for _, name := range []string{"acked", "offered"} {
		if col, ok := reads[name]; ok && col.Default != "0" {
			t.Errorf("notify_reads.%s default = %q, want 0", name, col.Default)
		}
	}
	type readRow struct {
		SessionID int64      `gorm:"column:session_id"`
		Acked     int64      `gorm:"column:acked"`
		Offered   int64      `gorm:"column:offered"`
		QueriedAt *time.Time `gorm:"column:queried_at"`
	}
	var readMarkerRows []readRow
	if err := db.Raw("SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id").Scan(&readMarkerRows).Error; err != nil {
		t.Fatalf("read notify_reads marker: %v", err)
	}
	if len(readMarkerRows) != 1 || readMarkerRows[0].SessionID != 0 || readMarkerRows[0].Acked != 0 ||
		readMarkerRows[0].Offered != 0 || readMarkerRows[0].QueriedAt != nil {
		t.Fatalf("initial notify_reads = %+v, want only marker row session 0 with zero positions and null queried_at", readMarkerRows)
	}
	var readCount int
	if err := db.Raw("SELECT count(*) FROM notify_reads").Scan(&readCount).Error; err != nil {
		t.Fatalf("count notify_reads: %v", err)
	}
	if readCount != 1 {
		t.Errorf("initial notify_reads count = %d, want 1 marker row", readCount)
	}
	queriedAt := time.Date(2026, 12, 17, 12, 30, 0, 0, time.UTC)
	if err := db.Exec("INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)", 5, queriedAt).Error; err != nil {
		t.Fatalf("insert notify_reads: %v", err)
	}
	var inserted readRow
	if err := db.Raw("SELECT session_id, acked, offered, queried_at FROM notify_reads WHERE session_id = ?", 5).Scan(&inserted).Error; err != nil {
		t.Fatalf("read inserted notify_reads: %v", err)
	}
	if inserted.Acked != 0 || inserted.Offered != 0 || inserted.QueriedAt == nil || !inserted.QueriedAt.Equal(queriedAt) {
		t.Errorf("inserted notify_reads = %+v, want acked 0, offered 0, queried_at %v", inserted, queriedAt)
	}
	if err := db.Exec("INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)", 5, queriedAt).Error; err == nil {
		t.Error("inserting a duplicate notify_reads session_id succeeded")
	}
	if err := db.Exec("INSERT INTO notify_reads (session_id, queried_at) VALUES (?, NULL)", 6).Error; err != nil {
		t.Errorf("inserting a null notify_reads queried_at failed: %v", err)
	}
	if err := db.Exec("DELETE FROM notifications WHERE number = ?", 1).Error; err != nil {
		t.Fatalf("delete notification 1: %v", err)
	}
	if err := db.Raw("SELECT count(*) FROM notify_reads").Scan(&readCount).Error; err != nil {
		t.Fatalf("count notify_reads after notification delete: %v", err)
	}
	if readCount != 3 {
		t.Errorf("notify_reads count after deleting notification = %d, want 3", readCount)
	}
}

// TestMigrationUpgradeTo0002 checks that upgrading a 0001 database applies 0002,
// keeps existing positions and accepts train.
func TestMigrationUpgradeTo0002(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0001_notifications.sql"))
	if got, want := appliedNotifyMigrations(t, old), []string{"0001_notifications.sql"}; !slices.Equal(got, want) {
		t.Fatalf("pre-upgrade migrations = %v, want %v", got, want)
	}
	if old.Migrator().HasTable("notify_shelved") {
		t.Fatal("notify_shelved exists before 0002 is applied")
	}
	for _, row := range []struct {
		stream string
		seq    int64
	}{{"ledger", 10}, {"external", 20}} {
		if err := old.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", row.stream, row.seq).Error; err != nil {
			t.Fatalf("seed position %s: %v", row.stream, err)
		}
	}
	if err := old.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "train", 30).Error; err == nil {
		t.Error("inserting a train position before the upgrade succeeded")
	}
	closeOld()

	db, _ := openNotifyMigrationsAt(t, path, Module(Options{}))
	if got, want := appliedNotifyMigrations(t, db), []string{"0001_notifications.sql", "0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql", "0005_notify_read_positions.sql"}; !slices.Equal(got, want) {
		t.Fatalf("upgraded migrations = %v, want %v", got, want)
	}
	if !db.Migrator().HasTable("notify_shelved") {
		t.Fatal("notify_shelved was not created by the upgrade")
	}
	type positionRow struct {
		Stream string `gorm:"column:stream"`
		Seq    int64  `gorm:"column:seq"`
	}
	var rows []positionRow
	if err := db.Raw("SELECT stream, seq FROM notify_positions ORDER BY stream").Scan(&rows).Error; err != nil {
		t.Fatalf("read upgraded positions: %v", err)
	}
	wantRows := []positionRow{{Stream: "external", Seq: 20}, {Stream: "ledger", Seq: 10}}
	if !slices.Equal(rows, wantRows) {
		t.Fatalf("upgraded positions = %+v, want %+v", rows, wantRows)
	}
	if err := db.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "train", 30).Error; err != nil {
		t.Fatalf("insert train position after upgrade: %v", err)
	}
	if err := db.Raw("SELECT stream, seq FROM notify_positions ORDER BY stream").Scan(&rows).Error; err != nil {
		t.Fatalf("read positions after train insert: %v", err)
	}
	wantRows = append(wantRows, positionRow{Stream: "train", Seq: 30})
	if !slices.Equal(rows, wantRows) {
		t.Errorf("positions after train insert = %+v, want %+v", rows, wantRows)
	}
}

// TestMigrationUpgradeTo0003 checks that upgrading a 0002 database applies 0003,
// writes the upgrade marker from the external position, keeps existing positions
// and shelved rows, and defaults the marker to zero without an external position.
func TestMigrationUpgradeTo0003(t *testing.T) {
	t.Parallel()
	type positionRow struct {
		Stream string `gorm:"column:stream"`
		Seq    int64  `gorm:"column:seq"`
	}
	type shelvedRow struct {
		Stream        string    `gorm:"column:stream"`
		Seq           int64     `gorm:"column:seq"`
		ProjectID     int64     `gorm:"column:project_id"`
		Attempts      int64     `gorm:"column:attempts"`
		LastError     string    `gorm:"column:last_error"`
		FirstFailedAt time.Time `gorm:"column:first_failed_at"`
		LastFailedAt  time.Time `gorm:"column:last_failed_at"`
	}
	type markRow struct {
		ProjectID int64 `gorm:"column:project_id"`
		Issue     int64 `gorm:"column:issue"`
		Seq       int64 `gorm:"column:seq"`
	}
	firstFailedAt := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	lastFailedAt := firstFailedAt.Add(2 * time.Minute)

	for _, tc := range []struct {
		name        string
		externalSeq *int64
		wantSeq     int64
	}{
		{name: "with external position", externalSeq: new(int64), wantSeq: 20},
		{name: "without external position", externalSeq: nil, wantSeq: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.externalSeq != nil {
				*tc.externalSeq = 20
			}
			path := filepath.Join(t.TempDir(), "state.db")
			old, closeOld := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0002_notify_positions_shelved.sql"))
			if got, want := appliedNotifyMigrations(t, old), []string{"0001_notifications.sql", "0002_notify_positions_shelved.sql"}; !slices.Equal(got, want) {
				t.Fatalf("pre-upgrade migrations = %v, want %v", got, want)
			}
			if old.Migrator().HasTable("notify_issue_marks") {
				t.Fatal("notify_issue_marks exists before 0003 is applied")
			}
			if err := old.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "ledger", 10).Error; err != nil {
				t.Fatalf("seed ledger position: %v", err)
			}
			if tc.externalSeq != nil {
				if err := old.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", "external", *tc.externalSeq).Error; err != nil {
					t.Fatalf("seed external position: %v", err)
				}
			}
			if err := old.Exec("INSERT INTO notify_shelved (stream, seq, project_id, attempts, last_error, first_failed_at, last_failed_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
				"external", 7, 3, 2, "boom", firstFailedAt, lastFailedAt).Error; err != nil {
				t.Fatalf("seed shelved change: %v", err)
			}
			closeOld()

			db, _ := openNotifyMigrationsAt(t, path, Module(Options{}))
			if got, want := appliedNotifyMigrations(t, db), []string{"0001_notifications.sql", "0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql", "0005_notify_read_positions.sql"}; !slices.Equal(got, want) {
				t.Fatalf("upgraded migrations = %v, want %v", got, want)
			}
			var marks []markRow
			if err := db.Raw("SELECT project_id, issue, seq FROM notify_issue_marks ORDER BY project_id, issue").Scan(&marks).Error; err != nil {
				t.Fatalf("read notify_issue_marks after upgrade: %v", err)
			}
			if want := []markRow{{ProjectID: 0, Issue: 0, Seq: tc.wantSeq}}; !slices.Equal(marks, want) {
				t.Errorf("upgraded notify_issue_marks = %+v, want %+v", marks, want)
			}
			var positions []positionRow
			if err := db.Raw("SELECT stream, seq FROM notify_positions ORDER BY stream").Scan(&positions).Error; err != nil {
				t.Fatalf("read positions after upgrade: %v", err)
			}
			wantPositions := []positionRow{{Stream: "ledger", Seq: 10}}
			if tc.externalSeq != nil {
				wantPositions = append(wantPositions, positionRow{Stream: "external", Seq: *tc.externalSeq})
				slices.SortFunc(wantPositions, func(a, b positionRow) int { return strings.Compare(a.Stream, b.Stream) })
			}
			if !slices.Equal(positions, wantPositions) {
				t.Errorf("positions after upgrade = %+v, want %+v", positions, wantPositions)
			}
			var shelved []shelvedRow
			if err := db.Raw(`SELECT stream, seq, project_id, attempts, last_error, first_failed_at, last_failed_at FROM notify_shelved`).Scan(&shelved).Error; err != nil {
				t.Fatalf("read shelved changes after upgrade: %v", err)
			}
			wantShelved := []shelvedRow{{
				Stream: "external", Seq: 7, ProjectID: 3, Attempts: 2, LastError: "boom",
				FirstFailedAt: firstFailedAt, LastFailedAt: lastFailedAt,
			}}
			if !slices.Equal(shelved, wantShelved) {
				t.Errorf("shelved changes after upgrade = %+v, want %+v", shelved, wantShelved)
			}
		})
	}
}

// TestIssueMarksMigration checks the notify_issue_marks table constraints,
// upgrade marker deduplication and safe repeated execution of the 0003 SQL.
func TestIssueMarksMigration(t *testing.T) {
	t.Parallel()
	handle := dbtest.Open(t, Module(Options{}))
	db := handle.WithContext(t.Context())

	marks := readColumns(t, db, "notify_issue_marks")
	if len(marks) != 3 {
		t.Fatalf("notify_issue_marks has %d columns, want 3: %v", len(marks), marks)
	}
	if marks["project_id"].PK != 1 || marks["issue"].PK != 2 || marks["seq"].PK != 0 {
		t.Errorf("notify_issue_marks pk = project_id %d, issue %d, seq %d; want 1, 2, 0",
			marks["project_id"].PK, marks["issue"].PK, marks["seq"].PK)
	}
	for _, name := range []string{"project_id", "issue", "seq"} {
		if marks[name].NotNull != 1 {
			t.Errorf("notify_issue_marks.%s notnull = %d, want 1", name, marks[name].NotNull)
		}
	}
	var foreignKeys []struct {
		From  string `gorm:"column:from"`
		Table string `gorm:"column:table"`
	}
	if err := db.Raw(`SELECT "from", "table" FROM pragma_foreign_key_list(?)`, "notify_issue_marks").Scan(&foreignKeys).Error; err != nil {
		t.Fatalf("read foreign keys of notify_issue_marks: %v", err)
	}
	if len(foreignKeys) != 0 {
		t.Errorf("notify_issue_marks foreign keys = %+v, want none", foreignKeys)
	}

	if err := db.Exec("INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 1, 41, 100).Error; err != nil {
		t.Fatalf("insert issue mark: %v", err)
	}
	if err := db.Exec("INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 1, 41, 200).Error; err == nil {
		t.Error("inserting a duplicate issue mark succeeded")
	}
	if err := db.Exec("INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 0, 0, 99).Error; err == nil {
		t.Error("inserting a duplicate upgrade marker succeeded")
	}
	if err := db.Exec("INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 1, 42, 101).Error; err != nil {
		t.Errorf("insert a second issue in the same project: %v", err)
	}
	if err := db.Exec("INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, ?)", 2, 41, 102).Error; err != nil {
		t.Errorf("insert the same issue in another project: %v", err)
	}
	if err := db.Exec("INSERT INTO notify_issue_marks (project_id, issue, seq) VALUES (?, ?, NULL)", 3, 41).Error; err == nil {
		t.Error("inserting a null issue mark seq succeeded")
	}

	type issueMarkRow struct {
		ProjectID int64 `gorm:"column:project_id"`
		Issue     int64 `gorm:"column:issue"`
		Seq       int64 `gorm:"column:seq"`
	}
	readMarks := func() []issueMarkRow {
		t.Helper()
		var rows []issueMarkRow
		if err := db.Raw("SELECT project_id, issue, seq FROM notify_issue_marks ORDER BY project_id, issue").Scan(&rows).Error; err != nil {
			t.Fatalf("read notify_issue_marks: %v", err)
		}
		return rows
	}
	want := []issueMarkRow{
		{ProjectID: 0, Issue: 0, Seq: 0},
		{ProjectID: 1, Issue: 41, Seq: 100},
		{ProjectID: 1, Issue: 42, Seq: 101},
		{ProjectID: 2, Issue: 41, Seq: 102},
	}
	if got := readMarks(); !slices.Equal(got, want) {
		t.Fatalf("notify_issue_marks = %+v, want %+v", got, want)
	}

	if err := db.Exec("UPDATE notify_issue_marks SET seq = ? WHERE project_id = 0 AND issue = 0", 50).Error; err != nil {
		t.Fatalf("update upgrade marker: %v", err)
	}
	body, err := fs.ReadFile(migrationFS(), "sqlite/0003_notify_issue_marks.sql")
	if err != nil {
		t.Fatalf("read 0003 migration: %v", err)
	}
	if err := db.Exec(string(body)).Error; err != nil {
		t.Fatalf("re-execute 0003 migration: %v", err)
	}
	want[0].Seq = 50
	if got := readMarks(); !slices.Equal(got, want) {
		t.Errorf("notify_issue_marks after re-execution = %+v, want %+v", got, want)
	}
}

// TestMigrationNotifyReadsUpgrade checks that upgrading a 0004 database applies
// 0005, seeds the upgrade marker from the notifications sqlite_sequence value
// instead of the largest visible number, backfills delivered_at for existing
// recipients, leaves new recipients NULL and keeps notify_reads independent of
// notification deletion and retention.
func TestMigrationNotifyReadsUpgrade(t *testing.T) {
	t.Parallel()
	fresh := dbtest.Open(t, Module(Options{}))
	type readRow struct {
		SessionID int64      `gorm:"column:session_id"`
		Acked     int64      `gorm:"column:acked"`
		Offered   int64      `gorm:"column:offered"`
		QueriedAt *time.Time `gorm:"column:queried_at"`
	}
	var freshRows []readRow
	if err := fresh.Raw("SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id").Scan(&freshRows).Error; err != nil {
		t.Fatalf("read fresh notify_reads: %v", err)
	}
	if len(freshRows) != 1 || freshRows[0].SessionID != 0 || freshRows[0].Acked != 0 ||
		freshRows[0].Offered != 0 || freshRows[0].QueriedAt != nil {
		t.Fatalf("fresh notify_reads = %+v, want only marker row session 0 with zero positions and null queried_at", freshRows)
	}

	path := filepath.Join(t.TempDir(), "state.db")
	old, closeOld := openNotifyMigrationsAt(t, path, notifyMigrationsThrough(t, "0004_notify_reads.sql"))
	if got, want := appliedNotifyMigrations(t, old), []string{"0001_notifications.sql", "0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql"}; !slices.Equal(got, want) {
		t.Fatalf("pre-upgrade migrations = %v, want %v", got, want)
	}
	oldRecipients := readColumns(t, old, "notification_recipients")
	if _, ok := oldRecipients["delivered_at"]; ok {
		t.Fatal("notification_recipients.delivered_at exists before 0005 is applied")
	}
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	expiredAt := at.Add(-3 * time.Hour)
	freshAt := at.Add(-time.Hour)
	for _, row := range []struct {
		number    int64
		createdAt time.Time
		event     string
		text      string
	}{
		{1, expiredAt, "anomaly", "expired"},
		{97, freshAt, "ledger", "fresh"},
		{100, at, "anomaly", "removed"},
	} {
		if err := old.Exec("INSERT INTO notifications (number, event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?, ?)",
			row.number, row.event, at, row.text, `{"anomalies":[1]}`, row.createdAt).Error; err != nil {
			t.Fatalf("seed notification %d: %v", row.number, err)
		}
	}
	if err := old.Exec("DELETE FROM notifications WHERE number = ?", 100).Error; err != nil {
		t.Fatalf("delete notification 100: %v", err)
	}
	var oldSeq, oldMax int64
	if err := old.Raw("SELECT seq FROM sqlite_sequence WHERE name = 'notifications'").Scan(&oldSeq).Error; err != nil {
		t.Fatalf("read old notification sequence: %v", err)
	}
	if err := old.Raw("SELECT COALESCE(MAX(number), 0) FROM notifications").Scan(&oldMax).Error; err != nil {
		t.Fatalf("read old notification max: %v", err)
	}
	if oldSeq != 100 || oldMax != 97 {
		t.Fatalf("pre-upgrade sequence and max = %d, %d, want 100, 97", oldSeq, oldMax)
	}
	for _, row := range []struct {
		sessionID int64
		number    int64
	}{{5, 1}, {6, 1}, {7, 97}} {
		if err := old.Exec("INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)", row.sessionID, row.number).Error; err != nil {
			t.Fatalf("seed recipient: %v", err)
		}
	}
	for _, row := range []struct {
		stream string
		seq    int64
	}{{"ledger", 10}, {"external", 20}, {"train", 30}} {
		if err := old.Exec("INSERT INTO notify_positions (stream, seq) VALUES (?, ?)", row.stream, row.seq).Error; err != nil {
			t.Fatalf("seed position %s: %v", row.stream, err)
		}
	}
	firstFailedAt := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	lastFailedAt := firstFailedAt.Add(time.Minute)
	if err := old.Exec("INSERT INTO notify_shelved (stream, seq, attempts, last_error, first_failed_at, last_failed_at) VALUES (?, ?, ?, ?, ?, ?)",
		"train", 7, 2, "boom", firstFailedAt, lastFailedAt).Error; err != nil {
		t.Fatalf("seed shelved change: %v", err)
	}
	closeOld()

	db, _ := openNotifyMigrationsAt(t, path, Module(Options{}))
	if got, want := appliedNotifyMigrations(t, db), []string{"0001_notifications.sql", "0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql", "0005_notify_read_positions.sql"}; !slices.Equal(got, want) {
		t.Fatalf("upgraded migrations = %v, want %v", got, want)
	}
	if got := notificationNumbers(t, db); !slices.Equal(got, []int64{1, 97}) {
		t.Fatalf("upgraded notification numbers = %v, want [1 97]", got)
	}
	var notification struct {
		Event     string    `gorm:"column:event"`
		Text      string    `gorm:"column:text"`
		At        time.Time `gorm:"column:at"`
		CreatedAt time.Time `gorm:"column:created_at"`
	}
	if err := db.Raw("SELECT event, text, at, created_at FROM notifications WHERE number = ?", 97).Scan(&notification).Error; err != nil {
		t.Fatalf("read upgraded notification: %v", err)
	}
	if notification.Event != "ledger" || notification.Text != "fresh" || !notification.At.Equal(at) || !notification.CreatedAt.Equal(freshAt) {
		t.Errorf("upgraded notification = %+v, want ledger, fresh, %v, %v", notification, at, freshAt)
	}
	var markerRows []readRow
	if err := db.Raw("SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id").Scan(&markerRows).Error; err != nil {
		t.Fatalf("read upgraded notify_reads marker: %v", err)
	}
	if len(markerRows) != 1 || markerRows[0].SessionID != 0 || markerRows[0].Acked != 0 ||
		markerRows[0].Offered != 100 || markerRows[0].QueriedAt != nil {
		t.Fatalf("upgraded notify_reads marker = %+v, want session 0, acked 0, offered 100, queried_at NULL", markerRows)
	}
	var delivered []struct {
		Number      int64      `gorm:"column:number"`
		SessionID   int64      `gorm:"column:session_id"`
		DeliveredAt *time.Time `gorm:"column:delivered_at"`
	}
	if err := db.Raw("SELECT number, session_id, delivered_at FROM notification_recipients ORDER BY number, session_id").Scan(&delivered).Error; err != nil {
		t.Fatalf("read upgraded recipients: %v", err)
	}
	wantDelivered := []struct {
		number      int64
		sessionID   int64
		deliveredAt time.Time
	}{{1, 5, expiredAt}, {1, 6, expiredAt}, {97, 7, freshAt}}
	if len(delivered) != len(wantDelivered) {
		t.Fatalf("upgraded recipients = %+v, want %d rows", delivered, len(wantDelivered))
	}
	for i, want := range wantDelivered {
		row := delivered[i]
		if row.Number != want.number || row.SessionID != want.sessionID || row.DeliveredAt == nil || !row.DeliveredAt.Equal(want.deliveredAt) {
			t.Errorf("upgraded recipient[%d] = %+v, want number %d session %d delivered_at %v", i, row, want.number, want.sessionID, want.deliveredAt)
		}
	}
	if err := db.Exec("INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)", 8, 97).Error; err != nil {
		t.Fatalf("insert new recipient: %v", err)
	}
	var nullNewRecipients int
	if err := db.Raw("SELECT count(*) FROM notification_recipients WHERE session_id = ? AND number = ? AND delivered_at IS NULL", 8, 97).Scan(&nullNewRecipients).Error; err != nil {
		t.Fatalf("count new recipient delivered_at: %v", err)
	}
	if nullNewRecipients != 1 {
		t.Errorf("new recipient with NULL delivered_at = %d, want 1", nullNewRecipients)
	}
	var positions []struct {
		Stream string `gorm:"column:stream"`
		Seq    int64  `gorm:"column:seq"`
	}
	if err := db.Raw("SELECT stream, seq FROM notify_positions ORDER BY stream").Scan(&positions).Error; err != nil {
		t.Fatalf("read upgraded positions: %v", err)
	}
	wantPositions := []struct {
		Stream string `gorm:"column:stream"`
		Seq    int64  `gorm:"column:seq"`
	}{{"external", 20}, {"ledger", 10}, {"train", 30}}
	if !slices.Equal(positions, wantPositions) {
		t.Errorf("upgraded positions = %+v, want %+v", positions, wantPositions)
	}
	var shelved struct {
		ProjectID     int64     `gorm:"column:project_id"`
		Attempts      int64     `gorm:"column:attempts"`
		LastError     string    `gorm:"column:last_error"`
		FirstFailedAt time.Time `gorm:"column:first_failed_at"`
		LastFailedAt  time.Time `gorm:"column:last_failed_at"`
	}
	if err := db.Raw("SELECT project_id, attempts, last_error, first_failed_at, last_failed_at FROM notify_shelved WHERE stream = ? AND seq = ?", "train", 7).Scan(&shelved).Error; err != nil {
		t.Fatalf("read upgraded shelved change: %v", err)
	}
	if shelved.ProjectID != 0 || shelved.Attempts != 2 || shelved.LastError != "boom" ||
		!shelved.FirstFailedAt.Equal(firstFailedAt) || !shelved.LastFailedAt.Equal(lastFailedAt) {
		t.Errorf("upgraded shelved change = %+v, want project 0, attempts 2, boom, %v, %v", shelved, firstFailedAt, lastFailedAt)
	}

	queriedAt := time.Date(2026, 12, 17, 12, 30, 0, 0, time.UTC)
	if err := db.Exec("INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)", 5, queriedAt).Error; err != nil {
		t.Fatalf("insert notify_reads: %v", err)
	}
	if err := db.Exec("INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)", 8, queriedAt).Error; err != nil {
		t.Fatalf("insert second notify_reads: %v", err)
	}
	if err := db.Exec("INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)", 5, queriedAt).Error; err == nil {
		t.Error("inserting a duplicate notify_reads session_id succeeded")
	}
	if err := db.Exec("INSERT INTO notify_reads (session_id, queried_at) VALUES (?, NULL)", 9).Error; err != nil {
		t.Errorf("inserting a null notify_reads queried_at failed: %v", err)
	}
	if err := db.Exec("DELETE FROM notifications WHERE number = ?", 97).Error; err != nil {
		t.Fatalf("delete notification 97: %v", err)
	}
	m := &module{clock: testclock.New(at), retention: 2 * time.Hour, db: db}
	if err := m.deleteExpired(t.Context()); err != nil {
		t.Fatalf("delete expired notifications: %v", err)
	}
	if got := notificationNumbers(t, db); len(got) != 0 {
		t.Fatalf("remaining notifications = %v, want none", got)
	}
	var reads []readRow
	if err := db.Raw("SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id").Scan(&reads).Error; err != nil {
		t.Fatalf("read notify_reads: %v", err)
	}
	wantReads := []struct {
		sessionID int64
		acked     int64
		offered   int64
		queriedAt *time.Time
	}{{0, 0, 100, nil}, {5, 0, 0, &queriedAt}, {8, 0, 0, &queriedAt}, {9, 0, 0, nil}}
	if len(reads) != len(wantReads) {
		t.Fatalf("notify_reads after notification deletion and retention = %+v, want %d rows", reads, len(wantReads))
	}
	for i, want := range wantReads {
		row := reads[i]
		if row.SessionID != want.sessionID || row.Acked != want.acked || row.Offered != want.offered {
			t.Errorf("notify_reads[%d] = %+v, want session %d acked %d offered %d", i, row, want.sessionID, want.acked, want.offered)
		}
		if want.queriedAt == nil {
			if row.QueriedAt != nil {
				t.Errorf("notify_reads[%d].queried_at = %v, want NULL", i, *row.QueriedAt)
			}
			continue
		}
		if row.QueriedAt == nil || !row.QueriedAt.Equal(*want.queriedAt) {
			t.Errorf("notify_reads[%d].queried_at = %v, want %v", i, row.QueriedAt, *want.queriedAt)
		}
	}
}

// TestMigrationRecipientNumberIndex checks that looking up recipient rows by
// notification number searches an index on number instead of scanning the table.
func TestMigrationRecipientNumberIndex(t *testing.T) {
	t.Parallel()
	handle := dbtest.Open(t, Module(Options{}))
	db := handle.WithContext(t.Context())

	rows, err := db.Raw("EXPLAIN QUERY PLAN SELECT session_id FROM notification_recipients WHERE number = ?", 1).Rows()
	if err != nil {
		t.Fatalf("explain recipient lookup: %v", err)
	}
	t.Cleanup(func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close plan rows: %v", err)
		}
	})
	var plans []string
	for rows.Next() {
		var (
			id, parent, notUsed int
			detail              string
		)
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		plans = append(plans, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read query plan: %v", err)
	}
	plan := strings.Join(plans, "\n")
	if plan == "" {
		t.Fatal("EXPLAIN QUERY PLAN returned no rows")
	}
	if strings.Contains(plan, "SCAN notification_recipients") {
		t.Errorf("recipient lookup scans the table: %s", plan)
	}
	if !strings.Contains(plan, "SEARCH notification_recipients USING") || !strings.Contains(plan, "number") {
		t.Errorf("recipient lookup plan = %q, want a SEARCH using an index on number", plan)
	}
}

// TestModuleRetentionWiring checks that the module built through the speed
// registry deletes expired notifications on start and at each later hourly run.
func TestModuleRetentionWiring(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	clk := testclock.New(base)
	dsn := dbtx.DSN(filepath.Join(t.TempDir(), "state.db"))

	var (
		handle   *gorm.DB
		expired  int64
		expiring int64
		kept     int64
	)
	seeding := core.Module{
		Name:     "test-seed",
		Requires: []core.Requirement{{Token: (*db.Database)(nil)}},
		Provides: []core.Provision{{Token: (*external.Service)(nil)}},
		New: func(_ context.Context, reg *core.Registry) (any, error) {
			database, err := core.Resolve[db.Database](reg)
			if err != nil {
				return nil, err
			}
			handle = database.DB()
			return &fakeExternal{}, nil
		},
		Start: func(context.Context, *core.Registry, any) error {
			expired = insertRetentionNotification(t, handle, "anomaly", base, base.Add(-2*time.Hour), 11, 12)
			expiring = insertRetentionNotification(t, handle, "anomaly", base, base.Add(-time.Hour), 21)
			kept = insertRetentionNotification(t, handle, "anomaly", base, base, 31)
			return nil
		},
	}

	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(sqlite.Module())
	reg.Register(speedhttp.Module())
	reg.Register(changelogdb.Module())
	reg.Register(testDefaultsModule(t, dsn))
	reg.Register(seeding)
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), &fakeSession{}))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), &fakeLedger{}))
	reg.Register(Module(Options{Clock: clk, Retention: 2 * time.Hour}))

	reader, err := config.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg.Supply(reader, config.ModuleName)

	err = reg.Drive(t.Context(), core.Drive{
		Depth: core.StageStart,
		Participants: []string{
			sqlite.ModuleName, speedhttp.ModuleName, changelogdb.ModuleName, ModuleName, "test-seed",
			"test-session", "test-ledger",
		},
		Action: func(_ context.Context, reg *core.Registry) error {
			idler, resolveErr := core.Resolve[worker.Idler](reg)
			if resolveErr != nil {
				return resolveErr
			}
			waitRetentionFor(t, "initial retention run to delete the expired notification", func() bool {
				return slices.Equal(notificationNumbers(t, handle), []int64{expiring, kept})
			})
			waitRetentionFor(t, "retention loop idle after initial run", idler.Idle)
			if expired == expiring || expiring == kept {
				t.Fatalf("seeded notification numbers = %d, %d, %d, want distinct", expired, expiring, kept)
			}
			wantInitial := []retentionRecipientRow{
				{Number: expiring, SessionID: 21},
				{Number: kept, SessionID: 31},
			}
			if got := retentionRecipients(t, handle); !slices.Equal(got, wantInitial) {
				t.Fatalf("recipients after start = %+v, want %+v", got, wantInitial)
			}

			clk.Advance(time.Hour)
			waitRetentionFor(t, "hourly retention run to delete the newly expired notification", func() bool {
				return slices.Equal(notificationNumbers(t, handle), []int64{kept})
			})
			waitRetentionFor(t, "retention loop idle after hourly run", idler.Idle)
			wantAfterHour := []retentionRecipientRow{{Number: kept, SessionID: 31}}
			if got := retentionRecipients(t, handle); !slices.Equal(got, wantAfterHour) {
				t.Fatalf("recipients after one hour = %+v, want %+v", got, wantAfterHour)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
}

type testDefaultsDocument struct {
	body []byte
}

func (d testDefaultsDocument) Format() string { return "json" }
func (d testDefaultsDocument) Data() []byte   { return d.body }

func testDefaultsModule(t *testing.T, dsn string) core.Module {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"db.sqlite": map[string]any{"dsn": dsn},
		"http":      testHTTPSection(),
	})
	if err != nil {
		t.Fatalf("marshal config defaults: %v", err)
	}
	return core.Module{
		Name:      "test-defaults",
		Resources: []any{testDefaultsDocument{body: body}},
	}
}

func testHTTPSection() map[string]any {
	return map[string]any{
		"listeners": map[string]any{
			"main": map[string]any{"address": "127.0.0.1:0"},
		},
		"endpoints": map[string]any{
			"api": map[string]any{"listener": "main", "prefixes": []string{"/api"}},
		},
	}
}

func testHTTPConfigModule(t *testing.T) core.Module {
	t.Helper()
	body, err := json.Marshal(map[string]any{"http": testHTTPSection()})
	if err != nil {
		t.Fatalf("marshal http config: %v", err)
	}
	return core.Module{
		Name:      "test-http-config",
		Resources: []any{testDefaultsDocument{body: body}},
	}
}

func testProviderModule(name string, token any, instance any) core.Module {
	return core.Module{
		Name:     name,
		Provides: []core.Provision{{Token: token}},
		New: func(context.Context, *core.Registry) (any, error) {
			return instance, nil
		},
	}
}

type fakeDatabase struct {
	db.Database
	handle *gorm.DB
}

func (f *fakeDatabase) DB() *gorm.DB { return f.handle }

// TestModuleMigrateRejectsWrongInstance checks Migrate keeps validating the
// module instance before running any migration step.
func TestModuleMigrateRejectsWrongInstance(t *testing.T) {
	t.Parallel()
	for _, instance := range []any{struct{}{}, (*module)(nil)} {
		err := Module(Options{}).Migrate(t.Context(), nil, instance)
		if err == nil || !strings.Contains(err.Error(), "want a notify module") {
			t.Errorf("Migrate instance %T error = %v, want wrong instance type", instance, err)
		}
	}
}

// TestModuleLifecycle checks that the notify module starts and stops through
// the real speed registry and SQLite module, resolves both capabilities, and
// reports a running background worker as busy until it has returned.
func TestModuleLifecycle(t *testing.T) {
	t.Parallel()
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	dsn := dbtx.DSN(filepath.Join(t.TempDir(), "state.db"))
	ext := &fakeExternal{}
	sess := &fakeSession{}
	led := &fakeLedger{}

	runStarted := make(chan struct{})
	runReturned := make(chan struct{})
	var startedOnce, returnedOnce sync.Once
	loop := worker.New(clk, worker.Options{Name: "test-background"}, func(ctx context.Context) error {
		startedOnce.Do(func() { close(runStarted) })
		<-ctx.Done()
		returnedOnce.Do(func() { close(runReturned) })
		return nil
	})

	mod := Module(Options{Clock: clk, Retention: 2 * time.Hour})
	originalStart := mod.Start
	mod.Start = func(ctx context.Context, reg *core.Registry, instance any) error {
		m, ok := instance.(*module)
		if !ok || m == nil {
			return fmt.Errorf("notify: test Start wrapper received %T", instance)
		}
		m.background = append(m.background, loop)
		return originalStart(ctx, reg, instance)
	}

	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(sqlite.Module())
	reg.Register(speedhttp.Module())
	reg.Register(changelogdb.Module())
	reg.Register(testDefaultsModule(t, dsn))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), ext))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), sess))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), led))
	reg.Register(mod)

	reader, err := config.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg.Supply(reader, config.ModuleName)

	var (
		service Service
		idler   worker.Idler
		m       *module
	)
	err = reg.Drive(t.Context(), core.Drive{
		Depth: core.StageStart,
		Participants: []string{
			sqlite.ModuleName, speedhttp.ModuleName, changelogdb.ModuleName, ModuleName,
			"test-external", "test-session", "test-ledger",
		},
		Action: func(_ context.Context, reg *core.Registry) error {
			var resolveErr error
			service, resolveErr = core.Resolve[Service](reg)
			if resolveErr != nil {
				return resolveErr
			}
			idler, resolveErr = core.Resolve[worker.Idler](reg)
			if resolveErr != nil {
				return resolveErr
			}
			got, ok := service.(*module)
			if !ok || got == nil {
				return fmt.Errorf("resolved Service is %T, want *module", service)
			}
			m = got
			<-runStarted
			if idler.Idle() {
				return fmt.Errorf("Idle is true while the background worker is running")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}

	select {
	case <-runReturned:
	default:
		t.Fatal("background worker has not returned after Stop")
	}
	gotIdler, ok := idler.(*module)
	if !ok || gotIdler != m {
		t.Fatalf("resolved Idler is %T, want the module instance", idler)
	}
	if m.clock != clk {
		t.Errorf("module clock = %T, want the injected clock", m.clock)
	}
	if m.retention != 2*time.Hour {
		t.Errorf("module retention = %v, want %v", m.retention, 2*time.Hour)
	}
	if m.db == nil {
		t.Error("module db handle is nil")
	}
	if m.external != ext || m.session != sess || m.ledger != led {
		t.Errorf("module lower services = %T, %T, %T, want the injected fakes", m.external, m.session, m.ledger)
	}
	if m.logger != slog.Default() {
		t.Errorf("module logger = %p, want slog.Default() %p", m.logger, slog.Default())
	}
	if len(m.background) != 3 {
		t.Errorf("module background has %d items, want the retention job, the change processor and the injected worker", len(m.background))
	} else if _, ok := m.background[1].(*processor); !ok {
		t.Errorf("module background[1] = %T, want the change processor", m.background[1])
	} else if m.background[2] != loop {
		t.Errorf("module background[2] = %T, want the injected worker", m.background[2])
	}
	if !m.Idle() {
		t.Error("module is not idle after Stop")
	}
	m.Stop()
	if !m.Idle() {
		t.Error("module is not idle after a repeated Stop")
	}
}

type backgroundCallLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *backgroundCallLog) add(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *backgroundCallLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

type recordingBackground struct {
	log  *backgroundCallLog
	name string

	mu   sync.Mutex
	idle bool
	ctx  context.Context
}

func (b *recordingBackground) Idle() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.idle
}

func (b *recordingBackground) setIdle(idle bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.idle = idle
}

func (b *recordingBackground) Start(ctx context.Context) {
	b.mu.Lock()
	b.ctx = ctx
	b.mu.Unlock()
	b.log.add(b.name + ":start")
}

func (b *recordingBackground) Stop() {
	b.log.add(b.name + ":stop")
}

func (b *recordingBackground) startedContext() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ctx
}

// TestModuleBackground checks background start and stop order, logger
// propagation, Idle aggregation and Stop before or after Start.
func TestModuleBackground(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	calls := &backgroundCallLog{}
	a := &recordingBackground{log: calls, name: "a", idle: true}
	b := &recordingBackground{log: calls, name: "b", idle: true}
	m := &module{logger: logger, background: []background{a, b}}

	if !m.Idle() {
		t.Error("Idle is false while all background items are idle")
	}
	a.setIdle(false)
	if m.Idle() {
		t.Error("Idle is true while one background item is not idle")
	}
	a.setIdle(true)
	if !m.Idle() {
		t.Error("Idle is false after all background items became idle")
	}

	m.Start(t.Context())
	if got := speedlog.FromContext(a.startedContext()); got != logger {
		t.Errorf("background a received logger %p, want %p", got, logger)
	}
	if got := speedlog.FromContext(b.startedContext()); got != logger {
		t.Errorf("background b received logger %p, want %p", got, logger)
	}
	if got, want := calls.snapshot(), []string{"a:start", "b:start"}; !slices.Equal(got, want) {
		t.Errorf("start calls = %v, want %v", got, want)
	}
	m.Stop()
	if got, want := calls.snapshot(), []string{"a:start", "b:start", "b:stop", "a:stop"}; !slices.Equal(got, want) {
		t.Errorf("stop calls = %v, want reverse startup order %v", got, want)
	}
	m.Stop()

	unstartedLoop := worker.New(testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)),
		worker.Options{Name: "unstarted"}, func(context.Context) error { return nil })
	unstarted := &module{logger: logger, background: []background{unstartedLoop}}
	unstarted.Stop()
	unstarted.Stop()
	if !unstarted.Idle() {
		t.Error("module with a never-started worker is not idle after Stop")
	}
}

type testLogProvider struct {
	mu     sync.Mutex
	named  []string
	logger *slog.Logger
}

func (p *testLogProvider) Named(name string) *slog.Logger {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.named = append(p.named, name)
	return p.logger
}

func (p *testLogProvider) Redaction() speedlog.Redaction { return testRedaction{} }

func (p *testLogProvider) names() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.named)
}

type testRedaction struct{}

func (testRedaction) AddKeys(...string) {}

func (testRedaction) AddPattern(string, speedlog.Matcher) {}

// TestModuleNamedLogger checks that an assembled log capability names the
// module logger after notify.
func TestModuleNamedLogger(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := &testLogProvider{logger: logger}
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{})
	handle := assembly.DB

	reg := core.New()
	reg.Register(config.Module())
	reg.Register(cfgjson.Module())
	reg.Register(speedhttp.Module())
	reg.Register(testHTTPConfigModule(t))
	reg.Register(testProviderModule("test-log", (*speedlog.Logger)(nil), provider))
	reg.Register(testProviderModule("test-db", (*db.Database)(nil), &fakeDatabase{handle: handle}))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), &fakeExternal{}))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), &fakeSession{}))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), &fakeLedger{}))
	registerChangelogProviders(reg, assembly)
	reg.Register(Module(Options{Clock: clk, Retention: time.Hour}))

	reader, err := config.Load(t.Context(), reg, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	reg.Supply(reader, config.ModuleName)

	var m *module
	err = reg.Drive(t.Context(), core.Drive{
		Depth: core.StageStart,
		Participants: []string{
			ModuleName, speedhttp.ModuleName, "test-log", "test-db",
			"test-external", "test-session", "test-ledger",
			"test-changelog",
		},
		Action: func(_ context.Context, reg *core.Registry) error {
			service, resolveErr := core.Resolve[Service](reg)
			if resolveErr != nil {
				return resolveErr
			}
			got, ok := service.(*module)
			if !ok || got == nil {
				return fmt.Errorf("resolved Service is %T, want *module", service)
			}
			m = got
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Drive: %v", err)
	}
	if got := provider.names(); !slices.Contains(got, ModuleName) {
		t.Errorf("logger Named calls = %v, want %q", got, ModuleName)
	}
	if m.logger != logger {
		t.Errorf("module logger = %p, want provider logger %p", m.logger, logger)
	}
}

// TestModuleStoredData checks the stored notice fields and the JSON shape of
// stored data.
func TestModuleStoredData(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	notice := storedNotice{
		Number:    1,
		ProjectID: external.ProjectID(2),
		ItemID:    ledger.ItemID(3),
		Event:     "anomaly",
		At:        at,
		Text:      "text",
		Data:      `{"anomalies":[7]}`,
		CreatedAt: at,
	}
	if notice.Number != 1 || notice.ProjectID != 2 || notice.ItemID != 3 ||
		notice.Event != "anomaly" || !notice.At.Equal(at) || notice.Text != "text" ||
		notice.Data != `{"anomalies":[7]}` || !notice.CreatedAt.Equal(at) {
		t.Fatalf("storedNotice fields = %+v", notice)
	}

	cases := []struct {
		name string
		data storedData
		want string
	}{
		{
			name: "empty",
			data: storedData{},
			want: `{}`,
		},
		{
			name: "project item and anomalies",
			data: storedData{
				Project: "example/app",
				Item: &storedItem{
					Kind:   ledger.KindUnit,
					Title:  "Use default on truncation",
					Issue:  "example/app#41",
					Status: "Landed",
				},
				Anomalies: []int64{7, 9},
			},
			want: `{"project":"example/app","item":{"kind":"unit","title":"Use default on truncation","issue":"example/app#41","status":"Landed"},"anomalies":[7,9]}`,
		},
		{
			name: "item without issue",
			data: storedData{Item: &storedItem{Kind: ledger.KindTask, Title: "task", Status: "Created"}},
			want: `{"item":{"kind":"task","title":"task","status":"Created"}}`,
		},
		{
			name: "delayed",
			data: storedData{Delayed: true},
			want: `{"delayed":true}`,
		},
		{
			name: "train and delayed",
			data: storedData{
				Train:   &storedTrainMetadata{Target: "main", EventID: 7, SegmentID: 9},
				Delayed: true,
			},
			want: `{"train":{"target":"main","event_id":7,"segment_id":9},"delayed":true}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(tc.data)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if got := string(body); got != tc.want {
				t.Errorf("json = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestModuleStoredDataMetadataRead checks that publishWithMetadata stores the
// frozen U19 metadata including zero metadata and that seeded legacy JSON
// reads back with the same outward fields.
func TestModuleStoredDataMetadataRead(t *testing.T) {
	t.Parallel()
	f := newPageFixture(t)
	f.session.setNames(map[session.SessionID]string{7: "engineer-1"})
	notice := func(text string) Notice {
		return Notice{Event: recipients.EventUnitLanded, Text: text, Recipients: []session.SessionID{7}}
	}
	zero := f.publishMeta(t, notice("zero"), storedMetadata{})
	train := f.publishMeta(t, notice("train"), storedMetadata{
		Train: &storedTrainMetadata{Target: "main", EventID: 12},
	})
	segment := f.publishMeta(t, notice("segment"), storedMetadata{
		Train:   &storedTrainMetadata{Target: "main", EventID: 12, SegmentID: 34},
		Delayed: true,
	})
	const legacy = `{"anomalies":[4]}`
	old := f.insertRaw(t, recipients.EventAnomaly, "legacy", legacy, 7)

	var rows []struct {
		Number int64  `gorm:"column:number"`
		Text   string `gorm:"column:text"`
		Data   string `gorm:"column:data"`
	}
	readRows := func() []struct {
		Number int64  `gorm:"column:number"`
		Text   string `gorm:"column:text"`
		Data   string `gorm:"column:data"`
	} {
		t.Helper()
		var got []struct {
			Number int64  `gorm:"column:number"`
			Text   string `gorm:"column:text"`
			Data   string `gorm:"column:data"`
		}
		if err := f.db.Raw(`SELECT number, text, data FROM notifications ORDER BY number`).Scan(&got).Error; err != nil {
			t.Fatalf("read stored rows: %v", err)
		}
		return got
	}
	rows = readRows()
	wantData := []string{
		`{}`,
		`{"train":{"target":"main","event_id":12}}`,
		`{"train":{"target":"main","event_id":12,"segment_id":34},"delayed":true}`,
		legacy,
	}
	wantNumbers := []int64{zero, train, segment, old}
	for i := range rows {
		if rows[i].Number != wantNumbers[i] || rows[i].Data != wantData[i] {
			t.Errorf("row %d = (number %d, data %s), want (%d, %s)",
				i+1, rows[i].Number, rows[i].Data, wantNumbers[i], wantData[i])
		}
	}

	got, err := f.read(t, 7, 0)
	if err != nil {
		t.Fatalf("readPage: %v", err)
	}
	if len(got.Notifications) != 4 {
		t.Fatalf("got %d notifications, want 4", len(got.Notifications))
	}
	if zeroNotif := got.Notifications[0]; zeroNotif.Train != nil || zeroNotif.Delayed || zeroNotif.ClosedAnomalies != nil {
		t.Errorf("zero metadata notification = (%+v, %v, %v), want omitted metadata",
			zeroNotif.Train, zeroNotif.Delayed, zeroNotif.ClosedAnomalies)
	}
	if trainNotif := got.Notifications[1]; trainNotif.Train == nil ||
		trainNotif.Train.Target != "main" || trainNotif.Train.EventID != 12 || trainNotif.Train.SegmentID != 0 ||
		trainNotif.Delayed {
		t.Errorf("target train notification = (%+v, %v), want main/12/0, false", trainNotif.Train, trainNotif.Delayed)
	}
	if segNotif := got.Notifications[2]; segNotif.Train == nil ||
		segNotif.Train.Target != "main" || segNotif.Train.EventID != 12 || segNotif.Train.SegmentID != 34 ||
		!segNotif.Delayed {
		t.Errorf("segment train notification = (%+v, %v), want main/12/34, true", segNotif.Train, segNotif.Delayed)
	}
	if oldNotif := got.Notifications[3]; !slices.Equal(oldNotif.Anomalies, []int64{4}) ||
		oldNotif.Train != nil || oldNotif.Delayed || oldNotif.ClosedAnomalies != nil {
		t.Errorf("legacy notification = %+v, want anomaly [4] and no new fields", oldNotif)
	}
	after := readRows()
	if !slices.Equal(rows, after) {
		t.Errorf("readPage changed stored rows:\nbefore: %+v\nafter:  %+v", rows, after)
	}
}

type fakeNotifyPeersService struct {
	peers.Service
}

type fakeNotifyTrainManager struct {
	train.ManagerService
}

func notifyOptionalRegistry(t *testing.T, assembly *notifyAssembly, peerServices []*fakeNotifyPeersService, trainManagers []*fakeNotifyTrainManager) *core.Registry {
	t.Helper()
	reg := core.New()
	reg.Register(testProviderModule("test-db", (*db.Database)(nil), &fakeDatabase{}))
	reg.Register(testProviderModule("test-external", (*external.Service)(nil), &fakeExternal{}))
	reg.Register(testProviderModule("test-session", (*session.Service)(nil), &fakeSession{}))
	reg.Register(testProviderModule("test-ledger", (*ledger.Service)(nil), &fakeLedger{}))
	if assembly != nil {
		registerChangelogProviders(reg, assembly)
	}
	reg.Supply(&fakeDatabase{}, "test-db")
	reg.Supply(&fakeExternal{}, "test-external")
	reg.Supply(&fakeSession{}, "test-session")
	reg.Supply(&fakeLedger{}, "test-ledger")
	for i, service := range peerServices {
		name := fmt.Sprintf("test-peers-%d", i)
		reg.Register(core.Module{
			Name:     name,
			Provides: []core.Provision{{Token: (*peers.Service)(nil)}},
		})
		reg.Supply(service, name)
	}
	for i, manager := range trainManagers {
		name := fmt.Sprintf("test-train-%d", i)
		reg.Register(core.Module{
			Name:     name,
			Provides: []core.Provision{{Token: (*train.ManagerService)(nil)}},
		})
		reg.Supply(manager, name)
	}
	return reg
}

// TestWakeRegistrationModuleStartOrdering checks module Start registers the
// OnRegistered callback before reading Registered, handles an already
// registered service at startup and keeps repeated Start calls idempotent.
func TestWakeRegistrationModuleStartOrdering(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	peer := newFakePeers(clk)
	m, db := newWakeModule(t, clk, peer)
	number := seedWakeNotice(t, db, clk.Now(), session.SessionID(1))
	peer.SetRegistered(true)

	m.Start(t.Context())
	t.Cleanup(m.Stop)
	waitWakeFor(t, "module idle after startup registration", m.Idle)
	calls := peer.Calls()
	requireWakeOrder(t, calls, "on-registered", "registered")
	requireWakeOrder(t, calls, "registered", "members")
	if peer.MembersCalls() != 1 {
		t.Fatalf("Members calls = %d, want 1", peer.MembersCalls())
	}
	if !m.wake.sendsAllowed() {
		t.Fatal("send gate is closed after startup registration listing")
	}
	m.wake.mu.Lock()
	scanned := m.wake.scannedMax
	m.wake.mu.Unlock()
	if scanned != number {
		t.Fatalf("scanned max = %d, want %d", scanned, number)
	}

	m.wake.Start(t.Context())
	waitWakeFor(t, "module idle after repeated wake Start", m.Idle)
	if peer.OnRegisteredCount() != 1 {
		t.Fatalf("registered callbacks = %d, want 1 after repeated wake Start", peer.OnRegisteredCount())
	}
	if peer.RegisteredCalls() != 1 {
		t.Fatalf("Registered calls = %d, want 1 after repeated wake Start", peer.RegisteredCalls())
	}
	if peer.MembersCalls() != 1 {
		t.Fatalf("Members calls = %d, want 1 after repeated wake Start", peer.MembersCalls())
	}
}

// TestWakeRegistrationModulePeersDisabled checks a module without peers has no
// wake executor and Start/Stop never invokes any peers registration callback.
func TestWakeRegistrationModulePeersDisabled(t *testing.T) {
	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	m, _ := newWakeModule(t, clk, nil)
	if m.peers != nil || m.wake != nil {
		t.Fatalf("peers=%#v wake=%#v, want both nil", m.peers, m.wake)
	}
	m.Start(t.Context())
	t.Cleanup(m.Stop)
	waitWakeFor(t, "module idle with peers disabled", m.Idle)
	m.Stop()
	if !m.Idle() {
		t.Fatal("module Idle is false after Stop with peers disabled")
	}
}

// TestNotifyModuleOptionalPeersAndTrain checks that notify declares optional
// peers.Service and train.ManagerService requirements, stores resolved
// instances on its module fields, leaves missing ones nil and propagates other
// resolution errors.
func TestNotifyModuleOptionalPeersAndTrain(t *testing.T) {
	t.Parallel()
	mod := Module(Options{Retention: 7 * time.Minute})
	for _, token := range []any{(*peers.Service)(nil), (*train.ManagerService)(nil)} {
		want := core.Requirement{Token: token, Optional: true}
		count := 0
		for _, req := range mod.Requires {
			if req.Token == want.Token {
				count++
				if req != want {
					t.Errorf("requirement %T = %+v, want %+v", token, req, want)
				}
			}
		}
		if count != 1 {
			t.Errorf("module declares %T %d times, want once", token, count)
		}
	}
	for _, token := range []any{(*changelog.Log)(nil), (*changelog.Starter)(nil)} {
		want := core.Requirement{Token: token}
		count := 0
		for _, req := range mod.Requires {
			if req.Token == token {
				count++
				if req != want {
					t.Errorf("requirement %T = %+v, want %+v", token, req, want)
				}
			}
		}
		if count != 1 {
			t.Errorf("module declares %T %d times, want once", token, count)
		}
	}
	streamCount := 0
	for _, resource := range mod.Resources {
		if stream, ok := resource.(changelog.Stream); ok {
			streamCount++
			if stream.Name != streamNotifications || stream.Retention != 7*time.Minute {
				t.Errorf("stream resource = %+v, want %q with retention 7m", stream, streamNotifications)
			}
		}
	}
	if streamCount != 1 {
		t.Errorf("module declares %d changelog streams, want 1", streamCount)
	}

	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{})
	newModuleFrom := func(t *testing.T, peerServices []*fakeNotifyPeersService, trainManagers []*fakeNotifyTrainManager) (*module, error) {
		t.Helper()
		reg := notifyOptionalRegistry(t, assembly, peerServices, trainManagers)
		instance, err := Module(Options{Clock: clk}).New(context.Background(), reg)
		if err != nil {
			return nil, err
		}
		m, ok := instance.(*module)
		if !ok || m == nil {
			t.Fatalf("New instance = %T, want *module", instance)
		}
		return m, nil
	}

	t.Run("both present", func(t *testing.T) {
		peerSvc := &fakeNotifyPeersService{}
		trainSvc := &fakeNotifyTrainManager{}
		m, err := newModuleFrom(t, []*fakeNotifyPeersService{peerSvc}, []*fakeNotifyTrainManager{trainSvc})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if m.peers != peerSvc {
			t.Errorf("module.peers = %#v, want the injected peers service", m.peers)
		}
		if m.train != trainSvc {
			t.Errorf("module.train = %#v, want the injected train manager", m.train)
		}
		if m.changelogLog != assembly.Log {
			t.Errorf("module.changelogLog = %#v, want the real changelog log", m.changelogLog)
		}
		if m.changelogStarter != assembly.Starter {
			t.Errorf("module.changelogStarter = %#v, want the real changelog starter", m.changelogStarter)
		}
	})

	t.Run("both missing", func(t *testing.T) {
		m, err := newModuleFrom(t, nil, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if m.peers != nil {
			t.Errorf("module.peers = %#v, want nil", m.peers)
		}
		if m.train != nil {
			t.Errorf("module.train = %#v, want nil", m.train)
		}
	})

	t.Run("only peers present", func(t *testing.T) {
		peerSvc := &fakeNotifyPeersService{}
		m, err := newModuleFrom(t, []*fakeNotifyPeersService{peerSvc}, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if m.peers != peerSvc {
			t.Errorf("module.peers = %#v, want the injected peers service", m.peers)
		}
		if m.train != nil {
			t.Errorf("module.train = %#v, want nil", m.train)
		}
	})

	t.Run("only train present", func(t *testing.T) {
		trainSvc := &fakeNotifyTrainManager{}
		m, err := newModuleFrom(t, nil, []*fakeNotifyTrainManager{trainSvc})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if m.peers != nil {
			t.Errorf("module.peers = %#v, want nil", m.peers)
		}
		if m.train != trainSvc {
			t.Errorf("module.train = %#v, want the injected train manager", m.train)
		}
	})

	t.Run("peers resolution error propagates", func(t *testing.T) {
		_, err := newModuleFrom(t,
			[]*fakeNotifyPeersService{{}, {}},
			[]*fakeNotifyTrainManager{{}},
		)
		if !errors.Is(err, core.ErrAmbiguousProvider) {
			t.Errorf("New error = %v, want ErrAmbiguousProvider", err)
		}
	})

	t.Run("train resolution error propagates", func(t *testing.T) {
		_, err := newModuleFrom(t,
			[]*fakeNotifyPeersService{{}},
			[]*fakeNotifyTrainManager{{}, {}},
		)
		if !errors.Is(err, core.ErrAmbiguousProvider) {
			t.Errorf("New error = %v, want ErrAmbiguousProvider", err)
		}
	})

	t.Run("missing changelog capabilities", func(t *testing.T) {
		cases := []struct {
			name  string
			token any
			value any
		}{
			{name: "both missing"},
			{name: "log missing", token: (*changelog.Starter)(nil), value: assembly.Starter},
			{name: "starter missing", token: (*changelog.Log)(nil), value: assembly.Log},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				reg := notifyOptionalRegistry(t, nil, nil, nil)
				if tc.token != nil {
					reg.Register(core.Module{
						Name:     "test-changelog-only",
						Provides: []core.Provision{{Token: tc.token}},
					})
					reg.Supply(tc.value, "test-changelog-only")
				}
				_, err := Module(Options{Clock: clk}).New(context.Background(), reg)
				if !errors.Is(err, core.ErrMissingProvider) {
					t.Errorf("New error = %v, want ErrMissingProvider", err)
				}
			})
		}
	})
}

// TestNotifyModuleOptionalMetricsRecorder checks that notify declares
// metrics.Recorder as an optional requirement, stores an injected recorder,
// falls back to a noop recorder when none is provided and propagates other
// resolution errors.
func TestNotifyModuleOptionalMetricsRecorder(t *testing.T) {
	t.Parallel()
	mod := Module(Options{})
	want := core.Requirement{Token: (*metrics.Recorder)(nil), Optional: true}
	count := 0
	for _, req := range mod.Requires {
		if req.Token == want.Token {
			count++
			if req != want {
				t.Errorf("metrics.Recorder requirement = %+v, want %+v", req, want)
			}
		}
	}
	if count != 1 {
		t.Errorf("module declares metrics.Recorder %d times, want once", count)
	}

	clk := testclock.New(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	assembly := openNotifyDB(t, Options{})
	newModuleFrom := func(t *testing.T, recorders []*deliveryRecorder) (*module, error) {
		t.Helper()
		reg := notifyOptionalRegistry(t, assembly, nil, nil)
		for i, recorder := range recorders {
			name := fmt.Sprintf("test-metrics-recorder-%d", i)
			reg.Register(core.Module{
				Name:     name,
				Provides: []core.Provision{{Token: (*metrics.Recorder)(nil)}},
			})
			reg.Supply(recorder, name)
		}
		instance, err := Module(Options{Clock: clk}).New(context.Background(), reg)
		if err != nil {
			return nil, err
		}
		m, ok := instance.(*module)
		if !ok || m == nil {
			t.Fatalf("New instance = %T, want *module", instance)
		}
		return m, nil
	}

	t.Run("provided recorder is injected", func(t *testing.T) {
		recorder := &deliveryRecorder{}
		m, err := newModuleFrom(t, []*deliveryRecorder{recorder})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if m.recorder != recorder {
			t.Fatalf("module.recorder = %#v, want the injected recorder", m.recorder)
		}
		m.recorder.RecordHistogram(deliveryMetricName, metrics.Labels{"project": "acme/app", "channel": deliveryChannelPoll}, 1.5)
		calls := recorder.snapshot()
		if len(calls) != 1 || calls[0].name != deliveryMetricName || calls[0].seconds != 1.5 ||
			calls[0].labels["project"] != "acme/app" || calls[0].labels["channel"] != deliveryChannelPoll {
			t.Errorf("recorded calls = %+v, want one delivery sample", calls)
		}
	})

	t.Run("missing recorder falls back to noop", func(t *testing.T) {
		m, err := newModuleFrom(t, nil)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if m.recorder == nil {
			t.Fatal("module.recorder = nil, want a noop recorder")
		}
		m.recorder.RecordHistogram(deliveryMetricName, metrics.Labels{"project": "acme/app", "channel": deliveryChannelPoll}, 1.5)
		if reader, ok := m.recorder.(metrics.Reader); ok {
			if got := reader.Histograms(); len(got) != 0 {
				t.Errorf("noop recorder histograms = %+v, want none", got)
			}
		}
	})

	t.Run("resolution error propagates", func(t *testing.T) {
		_, err := newModuleFrom(t, []*deliveryRecorder{{}, {}})
		if !errors.Is(err, core.ErrAmbiguousProvider) {
			t.Errorf("New error = %v, want ErrAmbiguousProvider", err)
		}
	})
}

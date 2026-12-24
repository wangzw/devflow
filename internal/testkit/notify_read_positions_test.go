package testkit

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/notify"
)

type readPositionsRow struct {
	SessionID int64      `gorm:"column:session_id"`
	Acked     int64      `gorm:"column:acked"`
	Offered   int64      `gorm:"column:offered"`
	QueriedAt *time.Time `gorm:"column:queried_at"`
}

func withReadPositionsStateDB(t *testing.T, h *Harness, fn func(*gorm.DB)) {
	t.Helper()
	db, err := openHarnessDB(filepath.Join(h.DataDir(), "state.db"))
	if err != nil {
		t.Fatalf("testkit: opening state database: %v", err)
	}
	defer func() {
		if err := closeHarnessDB(db); err != nil {
			t.Errorf("testkit: closing state database: %v", err)
		}
	}()
	fn(db)
}

func readPositionsRows(t *testing.T, db *gorm.DB) map[int64]readPositionsRow {
	t.Helper()
	var rows []readPositionsRow
	if err := db.Raw(
		`SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id`,
	).Scan(&rows).Error; err != nil {
		t.Fatalf("testkit: reading notify_reads: %v", err)
	}
	out := make(map[int64]readPositionsRow, len(rows))
	for _, row := range rows {
		out[row.SessionID] = row
	}
	return out
}

func requireReadPositionsSessionID(t *testing.T, db *gorm.DB, name string) int64 {
	t.Helper()
	var id int64
	if err := db.Raw(`SELECT id FROM sessions WHERE name = ?`, name).Scan(&id).Error; err != nil || id == 0 {
		t.Fatalf("testkit: reading session ID for %q = %d (err %v)", name, id, err)
	}
	return id
}

func execReadPositionsSQL(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatalf("testkit: exec %q: %v", query, err)
	}
}

func registerReadPositionsPeerSession(t *testing.T, h *Harness, key, project, name, address string) *FakeSession {
	t.Helper()
	s := h.Connect(key)
	args := map[string]any{
		"name":          name,
		"takeover":      true,
		"peers_address": address,
	}
	if project != "" {
		args["project"] = project
		args["directory"] = h.Repo(project).Path()
	}
	s.Do(t, "session.register", args, nil)
	return s
}

func readPositionsCallOK(t *testing.T, s *FakeSession, tool string, args any) Result {
	t.Helper()
	r := s.Call(tool, args)
	if r.Err != nil {
		t.Fatalf("testkit: tool %s failed: %v", tool, r.Err)
	}
	if r.Status != 200 {
		t.Fatalf("testkit: tool %s answered status %d code %q body %s", tool, r.Status, r.Code, r.Body)
	}
	return r
}

func readPositionsNotifications(t *testing.T, s *FakeSession, after *int64) NotificationList {
	t.Helper()
	var args any
	if after != nil {
		args = map[string]any{"after": *after}
	}
	r := readPositionsCallOK(t, s, "notify.events", args)
	var list NotificationList
	r.Decode(t, &list)
	return list
}

func readPositionsInt64Ptr(value int64) *int64 {
	return &value
}

func copyReadPositionsFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("testkit: reading %s: %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("testkit: writing %s: %v", dst, err)
	}
}

func seedReadPositionsNotifications(t *testing.T, h *Harness, sessionID, from, to int64, at time.Time) {
	t.Helper()
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		if err := db.Transaction(func(tx *gorm.DB) error {
			for number := from; number <= to; number++ {
				if err := tx.Exec(
					`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at)
					 VALUES (?, 0, 0, 'unit-landed', ?, ?, '{}', ?)`,
					number, at, fmt.Sprintf("restore notification %d", number), at,
				).Error; err != nil {
					return err
				}
				if err := tx.Exec(
					`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
					sessionID, number,
				).Error; err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("testkit: seeding restore notifications %d..%d: %v", from, to, err)
		}
	})
}

func TestNotifyReadPositionsUpgrade(t *testing.T) {
	const (
		project       = "example/app"
		architectKey  = "upgrade-architect-session-key"
		engineerKey   = "upgrade-engineer-session-key"
		architectAddr = "architect-a@local#upgrade"
		engineerAddr  = "engineer-1@local#upgrade"
		legacyMax     = int64(100)
		keptMax       = int64(97)
	)
	oldQueriedAt := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	baseCreatedAt := oldQueriedAt.Add(-24 * time.Hour)

	fake := &FakePeers{}
	h := NewHarness(t,
		UpTo(notify.ModuleName),
		WithPeers(fake),
		WithConfig(func(c *host.Config) {
			c.External.PollInterval = 5 * time.Minute
			c.Reconcile.Interval = 5 * time.Minute
		}),
	)
	h.Start()
	h.Register(project)
	h.Settle()
	architect := registerReadPositionsPeerSession(t, h, architectKey, project, "architect-a", architectAddr)
	engineer := registerReadPositionsPeerSession(t, h, engineerKey, project, "engineer-1", engineerAddr)
	h.Settle()

	var architectID, engineerID int64
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		architectID = requireReadPositionsSessionID(t, db, "architect-a")
		engineerID = requireReadPositionsSessionID(t, db, "engineer-1")
		var notifications int64
		if err := db.Raw(`SELECT COUNT(*) FROM notifications`).Scan(&notifications).Error; err != nil {
			t.Fatalf("testkit: counting initial notifications: %v", err)
		}
		if notifications != 0 {
			t.Fatalf("initial notifications = %d, want 0 before seeding upgrade state", notifications)
		}
		var reads int64
		if err := db.Raw(`SELECT COUNT(*) FROM notify_reads`).Scan(&reads).Error; err != nil {
			t.Fatalf("testkit: counting initial notify_reads: %v", err)
		}
		if reads != 0 {
			t.Fatalf("initial notify_reads rows = %d, want 0 after startup marker migration", reads)
		}
	})

	h.Stop()
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		execReadPositionsSQL(t, db,
			`DELETE FROM db_migrations WHERE module = 'notify' AND file = '0005_notify_read_positions.sql'`)
		execReadPositionsSQL(t, db, `DROP TABLE notify_reads`)
		execReadPositionsSQL(t, db,
			`CREATE TABLE notify_reads (session_id INTEGER NOT NULL PRIMARY KEY, queried_at DATETIME)`)
		execReadPositionsSQL(t, db, `ALTER TABLE notification_recipients DROP COLUMN delivered_at`)
		if got := queryTableColumnCount(t, db, "notify_reads"); got != 2 {
			t.Fatalf("downgraded notify_reads columns = %d, want 2", got)
		}
		if got := queryTableColumnCount(t, db, "notification_recipients"); got != 2 {
			t.Fatalf("downgraded notification_recipients columns = %d, want 2 without delivered_at", got)
		}
		var migrationRows int64
		if err := db.Raw(
			`SELECT COUNT(*) FROM db_migrations WHERE module = 'notify' AND file = '0005_notify_read_positions.sql'`,
		).Scan(&migrationRows).Error; err != nil {
			t.Fatalf("testkit: reading downgraded migration record: %v", err)
		}
		if migrationRows != 0 {
			t.Fatalf("0005 migration records after downgrade = %d, want 0", migrationRows)
		}

		execReadPositionsSQL(t, db,
			`INSERT INTO notify_reads (session_id, queried_at) VALUES (?, ?)`,
			architectID, oldQueriedAt)

		for number := int64(1); number <= legacyMax; number++ {
			createdAt := baseCreatedAt.Add(time.Duration(number) * time.Second)
			switch number {
			case 10:
				createdAt = oldQueriedAt.Add(time.Hour)
			case 97:
				createdAt = oldQueriedAt.Add(-time.Hour)
			}
			execReadPositionsSQL(t, db,
				`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at)
				 VALUES (?, 0, 0, 'unit-landed', ?, ?, '{}', ?)`,
				number, createdAt, fmt.Sprintf("legacy notification %d", number), createdAt)
		}
		execReadPositionsSQL(t, db, `DELETE FROM notifications WHERE number > ?`, keptMax)
		for _, row := range []struct {
			sessionID int64
			number    int64
		}{
			{architectID, 10},
			{architectID, 97},
			{engineerID, 97},
		} {
			execReadPositionsSQL(t, db,
				`INSERT INTO notification_recipients (session_id, number) VALUES (?, ?)`,
				row.sessionID, row.number)
		}

		var sequence, maxNumber int64
		if err := db.Raw(`SELECT seq FROM sqlite_sequence WHERE name = 'notifications'`).Scan(&sequence).Error; err != nil {
			t.Fatalf("testkit: reading notifications sequence: %v", err)
		}
		if err := db.Raw(`SELECT COALESCE(MAX(number), 0) FROM notifications`).Scan(&maxNumber).Error; err != nil {
			t.Fatalf("testkit: reading max notification number: %v", err)
		}
		if sequence != legacyMax || maxNumber != keptMax {
			t.Fatalf("downgraded sequence and max = %d, %d, want %d, %d",
				sequence, maxNumber, legacyMax, keptMax)
		}
	})

	h.Start()
	fake.SetMembers(architectAddr, engineerAddr)
	fake.SetRegistered(true)
	h.WaitPeersMessage("architect startup backfill wake", fake, func(m PeersMessage) bool {
		return m.Address == architectAddr
	})
	h.WaitPeersMessage("engineer startup backfill wake", fake, func(m PeersMessage) bool {
		return m.Address == engineerAddr
	})
	h.Settle()
	wantWake := func(number int64) string {
		return fmt.Sprintf("New notifications up to %d. Call notify.events with woken=%d.", number, number)
	}
	sent := fake.Sent()
	if len(sent) != 2 {
		t.Fatalf("startup backfill peers messages = %+v, want 2", sent)
	}
	wantMessages := map[string]string{
		architectAddr: wantWake(10),
		engineerAddr:  wantWake(97),
	}
	for _, message := range sent {
		want, ok := wantMessages[message.Address]
		if !ok {
			t.Fatalf("unexpected startup backfill peers message %+v", message)
		}
		if message.Text != want {
			t.Errorf("startup backfill message to %s = %q, want %q", message.Address, message.Text, want)
		}
	}

	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		rows := readPositionsRows(t, db)
		if len(rows) != 2 {
			t.Fatalf("notify_reads rows after upgrade = %+v, want exactly 2 session rows", rows)
		}
		if _, ok := rows[0]; ok {
			t.Fatalf("notify_reads marker row survived upgrade: %+v", rows[0])
		}
		architectRow, ok := rows[architectID]
		if !ok {
			t.Fatalf("notify_reads missing existing session %d", architectID)
		}
		if architectRow.Acked != 0 || architectRow.Offered != legacyMax {
			t.Errorf("existing session row = acked %d offered %d, want 0 and %d",
				architectRow.Acked, architectRow.Offered, legacyMax)
		}
		if architectRow.QueriedAt == nil || !architectRow.QueriedAt.Equal(oldQueriedAt) {
			t.Errorf("existing session queried_at = %v, want preserved %v", architectRow.QueriedAt, oldQueriedAt)
		}
		engineerRow, ok := rows[engineerID]
		if !ok {
			t.Fatalf("notify_reads missing backfilled session %d", engineerID)
		}
		if engineerRow.Acked != 0 || engineerRow.Offered != legacyMax || engineerRow.QueriedAt != nil {
			t.Errorf("backfilled session row = acked %d offered %d queried_at %v, want 0, %d, NULL",
				engineerRow.Acked, engineerRow.Offered, engineerRow.QueriedAt, legacyMax)
		}

		for _, tc := range []struct {
			id      int64
			address string
		}{
			{architectID, architectAddr},
			{engineerID, engineerAddr},
		} {
			var address string
			if err := db.Raw(`SELECT COALESCE(peers_address, '') FROM sessions WHERE id = ?`, tc.id).Scan(&address).Error; err != nil {
				t.Fatalf("testkit: reading peers_address for session %d: %v", tc.id, err)
			}
			if address != tc.address {
				t.Errorf("session %d peers_address = %q, want unchanged %q", tc.id, address, tc.address)
			}
		}

		var deliveredRows []struct {
			SessionID   int64      `gorm:"column:session_id"`
			Number      int64      `gorm:"column:number"`
			CreatedAt   time.Time  `gorm:"column:created_at"`
			DeliveredAt *time.Time `gorm:"column:delivered_at"`
		}
		if err := db.Raw(
			`SELECT r.session_id, r.number, n.created_at, r.delivered_at
			 FROM notification_recipients r
			 JOIN notifications n ON n.number = r.number
			 ORDER BY r.session_id, r.number`,
		).Scan(&deliveredRows).Error; err != nil {
			t.Fatalf("testkit: reading old recipient delivered_at: %v", err)
		}
		if len(deliveredRows) != 3 {
			t.Fatalf("old recipient rows = %d, want 3", len(deliveredRows))
		}
		for _, row := range deliveredRows {
			if row.DeliveredAt == nil || !row.DeliveredAt.Equal(row.CreatedAt) {
				t.Errorf("old recipient (session %d number %d) delivered_at = %v, want created_at %v",
					row.SessionID, row.Number, row.DeliveredAt, row.CreatedAt)
			}
		}
	})

	engineerPage := readPositionsNotifications(t, engineer, readPositionsInt64Ptr(legacyMax))
	if engineerPage.Reset || len(engineerPage.Notifications) != 0 || engineerPage.Last != 0 || engineerPage.More {
		t.Fatalf("old after=%d on backfilled session = %+v, want adopted empty response", legacyMax, engineerPage)
	}
	architectPage := readPositionsNotifications(t, architect, readPositionsInt64Ptr(50))
	if architectPage.Reset || len(architectPage.Notifications) != 1 || architectPage.Notifications[0].Number != 97 {
		t.Fatalf("old after=50 on existing session = %+v, want adopted notification 97", architectPage)
	}

	var created struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	r := readPositionsCallOK(t, architect, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "unit", "title": "upgrade continuation unit"}},
	})
	r.Decode(t, &created)
	if len(created.Items) != 1 || created.Items[0].ID == 0 {
		t.Fatalf("ledger.create returned %+v, want one item", created)
	}
	ref := strconv.FormatInt(created.Items[0].ID, 10)
	readPositionsCallOK(t, architect, "ledger.record", map[string]any{
		"items":    []string{ref},
		"event":    "dispatched",
		"assignee": "engineer-1",
	})
	commit := h.Repo(project).RemoteHeads()["main"]
	if commit == "" {
		t.Fatal("registered project has no main commit")
	}
	readPositionsCallOK(t, architect, "ledger.record", map[string]any{
		"items":  []string{ref},
		"event":  "landed",
		"commit": commit,
	})
	h.Settle()

	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		var newRows []struct {
			Number      int64      `gorm:"column:number"`
			SessionID   int64      `gorm:"column:session_id"`
			DeliveredAt *time.Time `gorm:"column:delivered_at"`
		}
		if err := db.Raw(
			`SELECT n.number, r.session_id, r.delivered_at
			 FROM notifications n
			 JOIN notification_recipients r ON r.number = n.number
			 WHERE n.number > ?
			 ORDER BY n.number, r.session_id`,
			legacyMax,
		).Scan(&newRows).Error; err != nil {
			t.Fatalf("testkit: reading new notification recipients: %v", err)
		}
		if len(newRows) != 1 || newRows[0].Number != legacyMax+1 || newRows[0].SessionID != engineerID {
			t.Fatalf("new notification recipient rows = %+v, want one row number %d for session %d",
				newRows, legacyMax+1, engineerID)
		}
		if newRows[0].DeliveredAt != nil {
			t.Errorf("new recipient delivered_at = %v, want NULL", newRows[0].DeliveredAt)
		}
	})
	latest, err := h.ChangelogLog().Latest(Resolve[speeddb.Database](h).DB(), "notify.notifications")
	if err != nil {
		t.Fatalf("testkit: reading notify stream latest: %v", err)
	}
	if latest != legacyMax+1 {
		t.Errorf("notify stream latest after new publish = %d, want %d", latest, legacyMax+1)
	}
}

func queryTableColumnCount(t *testing.T, db *gorm.DB, table string) int64 {
	t.Helper()
	var columns []struct {
		Name string `gorm:"column:name"`
	}
	if err := db.Raw(`PRAGMA table_info(` + table + `)`).Scan(&columns).Error; err != nil {
		t.Fatalf("testkit: reading columns of %s: %v", table, err)
	}
	return int64(len(columns))
}

func TestNotifyReadPositionsRestore(t *testing.T) {
	h := NewHarness(t,
		UpTo(notify.ModuleName),
		WithConfig(func(c *host.Config) {
			c.External.PollInterval = 5 * time.Minute
			c.Reconcile.Interval = 5 * time.Minute
		}),
	)
	h.Start()
	engineer := h.Session("", "engineer-1")
	h.Settle()
	var sessionID int64
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		sessionID = requireReadPositionsSessionID(t, db, "engineer-1")
	})
	now := h.Clock().Now().UTC()
	seedReadPositionsNotifications(t, h, sessionID, 1, 3, now)
	h.Settle()

	firstPage := readPositionsNotifications(t, engineer, nil)
	if len(firstPage.Notifications) != 3 || firstPage.Reset || firstPage.Last != 3 {
		t.Fatalf("initial notifications = %+v, want [1 2 3] with last 3", firstPage)
	}
	afterOne := readPositionsNotifications(t, engineer, readPositionsInt64Ptr(1))
	if len(afterOne.Notifications) != 2 ||
		afterOne.Notifications[0].Number != 2 ||
		afterOne.Notifications[1].Number != 3 ||
		afterOne.Reset {
		t.Fatalf("after=1 notifications = %+v, want adopted [2 3]", afterOne)
	}
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		row, ok := readPositionsRows(t, db)[sessionID]
		if !ok || row.Acked != 1 || row.Offered != 3 {
			t.Fatalf("notify_reads before backup = %+v (present %v), want acked 1 offered 3", row, ok)
		}
	})

	h.Stop()
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		if err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`).Error; err != nil {
			t.Fatalf("testkit: checkpointing database before backup: %v", err)
		}
	})
	statePath := filepath.Join(h.DataDir(), "state.db")
	backupPath := filepath.Join(t.TempDir(), "state-old.db")
	copyReadPositionsFile(t, statePath, backupPath)

	h.Start()
	seedReadPositionsNotifications(t, h, sessionID, 4, 6, now)
	h.Settle()
	advanced := readPositionsNotifications(t, engineer, readPositionsInt64Ptr(3))
	if len(advanced.Notifications) != 3 ||
		advanced.Notifications[0].Number != 4 ||
		advanced.Notifications[2].Number != 6 ||
		advanced.Reset {
		t.Fatalf("advanced after=3 notifications = %+v, want adopted [4 5 6]", advanced)
	}
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		row, ok := readPositionsRows(t, db)[sessionID]
		if !ok || row.Acked != 3 || row.Offered != 6 {
			t.Fatalf("notify_reads before restore = %+v (present %v), want acked 3 offered 6", row, ok)
		}
	})

	h.Stop()
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(statePath + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatalf("testkit: removing %s: %v", statePath+suffix, err)
		}
	}
	copyReadPositionsFile(t, backupPath, statePath)

	h.Start()
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		row, ok := readPositionsRows(t, db)[sessionID]
		if !ok || row.Acked != 1 || row.Offered != 3 {
			t.Fatalf("notify_reads after restore = %+v (present %v), want restored acked 1 offered 3", row, ok)
		}
	})

	smaller := readPositionsNotifications(t, engineer, readPositionsInt64Ptr(1))
	if len(smaller.Notifications) != 2 ||
		smaller.Notifications[0].Number != 2 ||
		smaller.Notifications[1].Number != 3 ||
		smaller.Reset {
		t.Fatalf("restored after=1 notifications = %+v, want adopted [2 3]", smaller)
	}
	larger := readPositionsNotifications(t, engineer, readPositionsInt64Ptr(6))
	if len(larger.Notifications) != 2 ||
		larger.Notifications[0].Number != 2 ||
		larger.Notifications[1].Number != 3 ||
		!larger.Reset {
		t.Fatalf("restored after=6 notifications = %+v reset %v, want [2 3] with reset true",
			larger, larger.Reset)
	}
	if larger.Last != 3 {
		t.Fatalf("restored after=6 last = %d, want 3", larger.Last)
	}
	next := readPositionsNotifications(t, engineer, readPositionsInt64Ptr(larger.Last))
	if len(next.Notifications) != 0 || next.Reset || next.Last != 0 || next.More {
		t.Fatalf("restored after=last %d = %+v, want adopted empty response", larger.Last, next)
	}
	var markerCount int64
	withReadPositionsStateDB(t, h, func(db *gorm.DB) {
		if err := db.Raw(`SELECT COUNT(*) FROM notify_reads WHERE session_id = 0`).Scan(&markerCount).Error; err != nil {
			t.Fatalf("testkit: counting marker rows: %v", err)
		}
	})
	if markerCount != 0 {
		t.Errorf("marker rows after restore = %d, want 0", markerCount)
	}
}

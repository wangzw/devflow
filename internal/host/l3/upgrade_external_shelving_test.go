package l3

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	u22TimeLayout      = "2006-01-02T15:04:05.000000000Z07:00"
	u22WaitTimeout     = 15 * time.Second
	u22WaitInterval    = 50 * time.Millisecond
	u22LegacyNoticeMax = 100
)

func u22TimeText(at time.Time) string {
	return at.UTC().Format(u22TimeLayout)
}

func u22Pointer[T any](value T) *T {
	return &value
}

func u22EmptyRules(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte("status-labels: []\nwithin: []\nprevious: []\nissue-state: []\n"), 0o600); err != nil {
		t.Fatalf("write empty rules: %v", err)
	}
	return path
}

func u22OpenWritable(t *testing.T, dataDir string) (*gorm.DB, func()) {
	t.Helper()
	path := filepath.Join(dataDir, "state.db")
	db, err := gorm.Open(sqlite.Dialector(dbtx.DSN(path)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open writable database %s: %v", path, err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatalf("get connection pool for %s: %v", path, err)
	}
	return db, func() {
		if err := pool.Close(); err != nil {
			t.Errorf("close database %s: %v", path, err)
		}
	}
}

func u22Exec(t *testing.T, db *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := db.Exec(query, args...).Error; err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func u22RenameProject(t *testing.T, db *gorm.DB, name string) int64 {
	t.Helper()
	var id int64
	if err := db.Raw(`SELECT id FROM projects WHERE name = ?`, name).Scan(&id).Error; err != nil {
		t.Fatalf("read project %q id: %v", name, err)
	}
	if id == 0 {
		t.Fatalf("project %q not found", name)
	}
	return id
}

type u22IssueMark struct {
	ProjectID int64 `gorm:"column:project_id"`
	Issue     int   `gorm:"column:issue"`
	Seq       int64 `gorm:"column:seq"`
}

func u22ReadIssueMarks(t *testing.T, db *gorm.DB) []u22IssueMark {
	t.Helper()
	var rows []u22IssueMark
	if err := db.Raw(`SELECT project_id, issue, seq FROM notify_issue_marks ORDER BY project_id, issue`).Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_issue_marks: %v", err)
	}
	return rows
}

type u22NotifyRead struct {
	SessionID int64      `gorm:"column:session_id"`
	Acked     int64      `gorm:"column:acked"`
	Offered   int64      `gorm:"column:offered"`
	QueriedAt *time.Time `gorm:"column:queried_at"`
}

func u22ReadNotifyReads(t *testing.T, db *gorm.DB) []u22NotifyRead {
	t.Helper()
	var rows []u22NotifyRead
	if err := db.Raw(`SELECT session_id, acked, offered, queried_at FROM notify_reads ORDER BY session_id`).Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_reads: %v", err)
	}
	return rows
}

func u22NotifyReadsEqual(rows, want []u22NotifyRead) bool {
	if len(rows) != len(want) {
		return false
	}
	for i := range rows {
		if rows[i].SessionID != want[i].SessionID || rows[i].Acked != want[i].Acked || rows[i].Offered != want[i].Offered {
			return false
		}
		if (rows[i].QueriedAt == nil) != (want[i].QueriedAt == nil) {
			return false
		}
		if rows[i].QueriedAt != nil && !rows[i].QueriedAt.Equal(*want[i].QueriedAt) {
			return false
		}
	}
	return true
}

func u22ReadNotifyPosition(t *testing.T, db *gorm.DB, stream string) int64 {
	t.Helper()
	var seq int64
	if err := db.Raw(`SELECT seq FROM notify_positions WHERE stream = ?`, stream).Scan(&seq).Error; err != nil {
		t.Fatalf("read notify position %s: %v", stream, err)
	}
	return seq
}

type u22ExternalPosition struct {
	Positions      map[string]string
	TargetHead     string
	CIFailing      string
	CIFailingSince string
}

func u22ReadGithubPosition(t *testing.T, db *gorm.DB, projectID int64) (u22ExternalPosition, bool) {
	t.Helper()
	var row struct {
		Positions      string `gorm:"column:positions"`
		TargetHead     string `gorm:"column:target_head"`
		CIFailing      string `gorm:"column:ci_failing"`
		CIFailingSince string `gorm:"column:ci_failing_since"`
	}
	result := db.Raw(
		`SELECT COALESCE(positions, '{}') AS positions, COALESCE(target_head, '') AS target_head,
		        COALESCE(ci_failing, '') AS ci_failing, COALESCE(ci_failing_since, '') AS ci_failing_since
		 FROM external_positions WHERE project_id = ? AND source = 'github'`, projectID,
	).Scan(&row)
	if result.Error != nil {
		t.Fatalf("read github position for project %d: %v", projectID, result.Error)
	}
	if result.RowsAffected == 0 {
		return u22ExternalPosition{}, false
	}
	positions := map[string]string{}
	if strings.TrimSpace(row.Positions) != "" && row.Positions != "null" {
		if err := json.Unmarshal([]byte(row.Positions), &positions); err != nil {
			t.Fatalf("decode github positions %q: %v", row.Positions, err)
		}
	}
	return u22ExternalPosition{
		Positions:      positions,
		TargetHead:     row.TargetHead,
		CIFailing:      row.CIFailing,
		CIFailingSince: row.CIFailingSince,
	}, true
}

func u22ParseExternalTime(t *testing.T, text string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("parse external time %q: %v", text, err)
	}
	return parsed.UTC()
}

func u22NotificationCount(t *testing.T, db *gorm.DB, where string, args ...any) int64 {
	t.Helper()
	var count int64
	query := `SELECT count(*) FROM notifications`
	if where != "" {
		query += " WHERE " + where
	}
	if err := db.Raw(query, args...).Scan(&count).Error; err != nil {
		t.Fatalf("count notifications %q: %v", query, err)
	}
	return count
}

type u22ExternalChange struct {
	Seq  int64  `gorm:"column:seq"`
	Kind string `gorm:"column:kind"`
}

func u22ExternalChanges(t *testing.T, db *gorm.DB) []u22ExternalChange {
	t.Helper()
	var rows []u22ExternalChange
	if err := db.Raw(`SELECT seq, kind FROM external_changes ORDER BY seq`).Scan(&rows).Error; err != nil {
		t.Fatalf("read external_changes: %v", err)
	}
	return rows
}

func u22Count(values []string, target string) int {
	count := 0
	for _, value := range values {
		if value == target {
			count++
		}
	}
	return count
}

func u22ExternalChangeKinds(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	rows := u22ExternalChanges(t, db)
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Kind
	}
	return out
}

func u22Wait(t *testing.T, what string, pred func() bool) {
	t.Helper()
	waitUntil(t, u22WaitTimeout, u22WaitInterval, what, pred)
}

func u22WaitNotifications(t *testing.T, session *testkit.FakeSession, after int64, what string, pred func(testkit.NotificationList) bool) testkit.NotificationList {
	t.Helper()
	var matched testkit.NotificationList
	u22Wait(t, what, func() bool {
		res := session.Call("notify.events", map[string]any{"after": after})
		if res.Err != nil || res.Status != 200 {
			return false
		}
		var list testkit.NotificationList
		res.Decode(t, &list)
		if pred(list) {
			matched = list
			return true
		}
		return false
	})
	return matched
}

func u22ReconcileList(t *testing.T, session *testkit.FakeSession, project string) []upgradeAnomaly {
	t.Helper()
	res := session.Call("reconcile.list", map[string]any{"project": project})
	if res.Err != nil {
		t.Fatalf("reconcile.list failed: %v", res.Err)
	}
	if res.Status != 200 {
		t.Fatalf("reconcile.list returned HTTP %d code %q; body %s", res.Status, res.Code, res.Body)
	}
	var list upgradeReconcileList
	res.Decode(t, &list)
	return list.Anomalies
}

func u22FakeIssue(t *testing.T, gh *fakegithub.Server, project, title string, at time.Time, comments ...fakegithub.IssueComment) int {
	t.Helper()
	detail := gh.CreateIssue(project, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{
			Title:     title,
			State:     "open",
			CreatedAt: at,
			UpdatedAt: at,
		},
		Comments: comments,
	})
	if detail.Number == 0 {
		t.Fatalf("CreateIssue %q returned number 0", title)
	}
	return detail.Number
}

func u22FakeComment(id int64, author, body string, at time.Time) fakegithub.IssueComment {
	return fakegithub.IssueComment{ID: id, Author: author, Body: body, CreatedAt: at}
}

func u22FakeJob(name, conclusion string, started, completed time.Time) fakegithub.Job {
	return fakegithub.Job{
		Name:        name,
		Status:      "completed",
		Conclusion:  conclusion,
		StartedAt:   started,
		CompletedAt: completed,
	}
}

func u22FakeRun(id int64, name, commit, status, conclusion string, attempt int, created, started, updated time.Time, url string, jobs ...fakegithub.Job) fakegithub.WorkflowRun {
	return fakegithub.WorkflowRun{
		ID:         id,
		Name:       name,
		Branch:     "main",
		HeadSHA:    commit,
		Event:      "push",
		Status:     status,
		Conclusion: conclusion,
		Attempt:    attempt,
		CreatedAt:  created,
		StartedAt:  started,
		UpdatedAt:  updated,
		URL:        url,
		Jobs:       jobs,
	}
}

func u22RunURL(project string, id int64) string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d", project, id)
}

type u22ShelvedRow struct {
	ProjectID     int64     `gorm:"column:project_id"`
	Stream        string    `gorm:"column:stream"`
	Seq           int64     `gorm:"column:seq"`
	Attempts      int       `gorm:"column:attempts"`
	LastError     string    `gorm:"column:last_error"`
	FirstFailedAt time.Time `gorm:"column:first_failed_at"`
	LastFailedAt  time.Time `gorm:"column:last_failed_at"`
}

func u22ReadShelvedRows(t *testing.T, db *gorm.DB) []u22ShelvedRow {
	t.Helper()
	var rows []u22ShelvedRow
	if err := db.Raw(`SELECT project_id, stream, seq, attempts, last_error, first_failed_at, last_failed_at
		FROM notify_shelved ORDER BY stream, seq`).Scan(&rows).Error; err != nil {
		t.Fatalf("read notify_shelved: %v", err)
	}
	return rows
}

func u22FindShelvedRow(rows []u22ShelvedRow, stream string, seq int64) (u22ShelvedRow, bool) {
	for _, row := range rows {
		if row.Stream == stream && row.Seq == seq {
			return row, true
		}
	}
	return u22ShelvedRow{}, false
}

func u22ShelvedEqual(a, b u22ShelvedRow) bool {
	return a.ProjectID == b.ProjectID && a.Stream == b.Stream && a.Seq == b.Seq &&
		a.Attempts == b.Attempts && a.LastError == b.LastError &&
		a.FirstFailedAt.Equal(b.FirstFailedAt) && a.LastFailedAt.Equal(b.LastFailedAt)
}

func u22CountLogRecords(path, message string, match func(map[string]any) bool) (int, error) {
	records, err := restartReadLogRecords(path)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, record := range records {
		if record["msg"] == message && (match == nil || match(record)) {
			count++
		}
	}
	return count, nil
}

func u22LogMatches(record map[string]any, stream string, seq, project int64, errorText string) bool {
	return fmt.Sprint(record["stream"]) == stream &&
		fmt.Sprint(record["seq"]) == strconv.FormatInt(seq, 10) &&
		fmt.Sprint(record["project"]) == strconv.FormatInt(project, 10) &&
		(errorText == "" || fmt.Sprint(record["error"]) == errorText)
}

func u22LogErrorContains(record map[string]any, fragment string) bool {
	errText, _ := record["error"].(string)
	return strings.Contains(errText, fragment)
}

func u22ScheduledRoundCount(t *testing.T, path string) int {
	t.Helper()
	count, err := u22CountLogRecords(path, "reconcile: scheduled round finished", nil)
	if err != nil {
		t.Fatalf("read reconcile round log from %s: %v", path, err)
	}
	return count
}

func u22WaitScheduledRounds(t *testing.T, path string, before, extra int) {
	t.Helper()
	u22Wait(t, fmt.Sprintf("at least %d reconcile scheduled rounds after %d", extra, before), func() bool {
		count, err := u22CountLogRecords(path, "reconcile: scheduled round finished", nil)
		return err == nil && count >= before+extra
	})
}

// TestUpgradeExternalHistoryOfflineMigrate builds a pre-upgrade database with
// legacy issue-comment changes and position keys, runs offline migrate, then
// starts the real service to verify the notify issue-mark migration, comment
// baseline and deduplication, CI baseline and carried upgrade round, new
// notification numbering, and restart persistence.
func TestUpgradeExternalHistoryOfflineMigrate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	oldComment1At := now.Add(-3 * time.Hour)
	oldComment2At := now.Add(-150 * time.Minute)
	oldSince := now.Add(-2 * time.Hour)
	carriedCommit := "c12carried0000000000000000000000000000000"
	attempt1Created := now.Add(-4 * time.Hour)
	attempt1Started := attempt1Created
	attempt1Finished := now.Add(-210 * time.Minute)
	attempt2Started := now.Add(-1 * time.Hour)
	runURL := u22RunURL("example/old-history", 120)

	env := sandbox.Setup(t)
	projectA := "example/old-history"
	projectB := "example/no-position"
	repoA := env.Repo(projectA)
	repoB := env.Repo(projectB)
	f := newProcessFixture(t,
		withFakeGitHub(),
		withRulesFile(u22EmptyRules(t)),
		withProcessConfig(func(c *processConfig) {
			c.PollInterval = 200 * time.Millisecond
			c.ReconcileInterval = 200 * time.Millisecond
			c.ReconcileGrace = 24 * time.Hour
		}),
		withProcessTrainEnabled(false),
		withProcessObserveEnabled(false),
	)
	f.github.SetRepo(projectA, fakegithub.Repo{Heads: repoA.RemoteHeads})
	f.github.SetRepo(projectB, fakegithub.Repo{Heads: repoB.RemoteHeads})

	// Create the current schema and a valid registered project, session and
	// owner item, then stop the service before downgrading the new tables.
	migrate := f.run(t, "migrate", "--config", f.configPath)
	if migrate.Code != 0 || migrate.Signal != 0 {
		t.Fatalf("fresh migrate exited %s; stderr:\n%s", exitDescription(migrate.Code, migrate.Signal), strings.TrimRight(migrate.Stderr, "\n"))
	}
	priming := f.startServeReady(t)
	baseURL := "http://" + f.address
	registerProjectHTTP(t, baseURL, repoA.Path())
	registerProjectHTTP(t, baseURL, repoB.Path())
	sessionKey := "u22-upgrade-session-key"
	session := testkit.Connect(t, baseURL, sessionKey)
	registerSession(t, session, projectA, repoA.Path(), "architect-1")
	registerSession(t, testkit.Connect(t, baseURL, "u22-upgrade-engineer-session-key"), "", "", "engineer-1")
	var ownerCreated upgradeCreated
	session.Do(t, "ledger.create", map[string]any{
		"project": projectA,
		"items":   []map[string]any{{"kind": "task", "title": "Upgrade owner task", "issue": 1}},
	}, &ownerCreated)
	if len(ownerCreated.Items) != 1 || ownerCreated.Items[0].ID == 0 {
		t.Fatalf("owner item creation returned %+v, want one item", ownerCreated.Items)
	}
	ownerItemID := ownerCreated.Items[0].ID
	u22Wait(t, "priming notify position to consume owner creation", func() bool {
		db, closeDB := openReadOnlyDB(t, filepath.Join(f.dataDir, "state.db"))
		defer closeDB()
		var maxSeq int64
		if err := db.Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&maxSeq).Error; err != nil {
			return false
		}
		return u22ReadNotifyPosition(t, db, "ledger") >= maxSeq
	})
	stop := priming.stop(t, syscall.SIGTERM)
	if stop.Code != 0 || stop.Signal != 0 {
		t.Fatalf("priming serve exited %s; stderr:\n%s", exitDescription(stop.Code, stop.Signal), strings.TrimRight(stop.Stderr, "\n"))
	}
	assertServeOutputClean(t, stop)

	// Downgrade the schema to the pre-upgrade shape and seed legacy state.
	writeDB, closeWrite := u22OpenWritable(t, f.dataDir)
	readDB, closeRead := openReadOnlyDB(t, filepath.Join(f.dataDir, "state.db"))
	projectAID := u22RenameProject(t, readDB, projectA)
	projectBID := u22RenameProject(t, readDB, projectB)
	closeRead()

	u22Exec(t, writeDB, `DROP TABLE external_issue_comments`)
	u22Exec(t, writeDB, `DROP TABLE external_ci_attempts`)
	u22Exec(t, writeDB, `DROP TABLE external_ci_tracked`)
	u22Exec(t, writeDB, `DROP TABLE external_ci_carried`)
	u22Exec(t, writeDB, `DELETE FROM db_migrations WHERE module = 'external' AND file IN (?, ?, ?)`,
		"0004_external_issue_comments.sql", "0005_external_ci_history.sql", "0006_external_ci_upgrade_seed.sql")

	u22Exec(t, writeDB, `DROP TABLE notify_reads`)
	u22Exec(t, writeDB, `DROP TABLE notify_issue_marks`)
	u22Exec(t, writeDB, `DROP TABLE notify_shelved`)
	u22Exec(t, writeDB, `ALTER TABLE notification_recipients DROP COLUMN delivered_at`)
	u22Exec(t, writeDB, `CREATE TABLE notify_positions_old (stream TEXT NOT NULL PRIMARY KEY CHECK (stream IN ('ledger', 'external')), seq INTEGER NOT NULL)`)
	u22Exec(t, writeDB, `INSERT INTO notify_positions_old (stream, seq) SELECT stream, seq FROM notify_positions WHERE stream IN ('ledger', 'external')`)
	u22Exec(t, writeDB, `DROP TABLE notify_positions`)
	u22Exec(t, writeDB, `ALTER TABLE notify_positions_old RENAME TO notify_positions`)
	u22Exec(t, writeDB, `DELETE FROM db_migrations WHERE module = 'notify' AND file IN (?, ?, ?, ?)`,
		"0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql", "0005_notify_read_positions.sql")
	var readPositionMigrationRows int64
	if err := writeDB.Raw(`SELECT COUNT(*) FROM db_migrations WHERE module = 'notify' AND file = ?`,
		"0005_notify_read_positions.sql").Scan(&readPositionMigrationRows).Error; err != nil {
		t.Fatalf("count downgraded read-position migration rows: %v", err)
	}
	if readPositionMigrationRows != 0 {
		t.Fatalf("downgraded read-position migration rows = %d, want 0", readPositionMigrationRows)
	}
	var deliveredAtColumns int64
	if err := writeDB.Raw(`SELECT COUNT(*) FROM pragma_table_info('notification_recipients') WHERE name = 'delivered_at'`).Scan(&deliveredAtColumns).Error; err != nil {
		t.Fatalf("count downgraded delivered_at columns: %v", err)
	}
	if deliveredAtColumns != 0 {
		t.Fatalf("downgraded delivered_at columns = %d, want 0", deliveredAtColumns)
	}

	// Reset notifications to a legacy maximum of 100.
	u22Exec(t, writeDB, `DELETE FROM notification_recipients`)
	u22Exec(t, writeDB, `DELETE FROM notifications`)
	u22Exec(t, writeDB, `DELETE FROM sqlite_sequence WHERE name = 'notifications'`)
	u22Exec(t, writeDB,
		`INSERT INTO notifications (number, project_id, item_id, event, at, text, data, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		u22LegacyNoticeMax, 0, 0, "legacy", now, "legacy notification", "{}", now)

	// Reset external observation state and seed legacy comments, positions and
	// an unfinished target CI round.
	for _, table := range []string{
		"external_changes", "external_issues", "external_branches", "external_worktrees",
		"external_pull_requests", "external_target_commits", "external_target_ci",
		"external_outages", "external_positions",
	} {
		u22Exec(t, writeDB, `DELETE FROM `+table)
	}
	u22Exec(t, writeDB, `DELETE FROM sqlite_sequence WHERE name = 'external_changes'`)
	commentData1, _ := json.Marshal(map[string]any{
		"issue": 1, "comment_id": 1001, "author": "alice", "body": "old comment one",
		"url": fmt.Sprintf("https://github.com/%s/issues/1#issuecomment-1001", projectA),
	})
	commentData2, _ := json.Marshal(map[string]any{
		"issue": 2, "comment_id": 1002, "author": "bob", "body": "old comment two",
		"url": fmt.Sprintf("https://github.com/%s/issues/2#issuecomment-1002", projectA),
	})
	u22Exec(t, writeDB, `INSERT INTO external_changes (seq, project_id, kind, at, data) VALUES (?, ?, 'issue-comment', ?, ?)`,
		1, projectAID, u22TimeText(oldComment1At), string(commentData1))
	u22Exec(t, writeDB, `INSERT INTO external_changes (seq, project_id, kind, at, data) VALUES (?, ?, 'issue-comment', ?, ?)`,
		2, projectAID, u22TimeText(oldComment2At), string(commentData2))

	u22Exec(t, writeDB, `UPDATE projects SET registered_at = ? WHERE id = ?`, oldSince.Add(-time.Hour), projectAID)

	processed, _ := json.Marshal(map[string]string{
		"1001": oldComment1At.Format(time.RFC3339),
		"1002": oldComment2At.Format(time.RFC3339),
	})
	oldPositions, _ := json.Marshal(map[string]string{
		"comments.since":     oldSince.Format(time.RFC3339),
		"comments.processed": string(processed),
		"issues.since":       oldSince.Format(time.RFC3339),
		"pulls.since":        oldSince.Format(time.RFC3339),
	})
	failureJSON, _ := json.Marshal(struct {
		Commit     string
		Attempt    int
		StartedAt  time.Time
		FinishedAt time.Time
		Failed     []string
		URL        string
	}{
		Commit: carriedCommit, Attempt: 1, StartedAt: attempt1Started,
		FinishedAt: attempt1Finished, Failed: []string{"unit"}, URL: runURL,
	})
	u22Exec(t, writeDB,
		`INSERT INTO external_positions (project_id, source, read_at, failures, first_failure_at, positions, target_head, ci_failing, ci_failing_since)
		 VALUES (?, 'github', NULL, 0, NULL, ?, ?, ?, ?)`,
		projectAID, string(oldPositions), repoA.RemoteHeads()["main"], string(failureJSON), u22TimeText(attempt1Finished))
	u22Exec(t, writeDB,
		`INSERT INTO external_target_ci (project_id, "commit", attempt, announced, "run", started_at, finished_at, result, failed, url, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?, ?, ?)`,
		projectAID, carriedCommit, 2, 1, 120, u22TimeText(attempt2Started), "none", "[]", runURL, u22TimeText(attempt1Created))

	var maxLedgerSeq int64
	if err := writeDB.Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&maxLedgerSeq).Error; err != nil {
		t.Fatalf("read max ledger change seq: %v", err)
	}
	u22Exec(t, writeDB, `DELETE FROM notify_positions`)
	u22Exec(t, writeDB, `INSERT INTO notify_positions (stream, seq) VALUES ('ledger', ?), ('external', ?)`, maxLedgerSeq, 2)
	closeWrite()
	if err := os.Remove(filepath.Join(f.dataDir, "schema.fingerprint")); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove schema fingerprint: %v", err)
	}
	// Seed FakeGitHub state needed by the first post-upgrade service start.
	issue1 := u22FakeIssue(t, f.github, projectA, "Old issue one", oldComment1At,
		u22FakeComment(1001, "alice", "old comment one", oldComment1At))
	issue2 := u22FakeIssue(t, f.github, projectA, "Old issue two", oldComment2At,
		u22FakeComment(1002, "bob", "old comment two", oldComment2At))
	if issue1 != 1 || issue2 != 2 {
		t.Fatalf("fake issue numbers = %d, %d, want 1, 2", issue1, issue2)
	}
	f.github.SetRunAttempt(projectA, 120, 1, u22FakeRun(120, "e2e", carriedCommit, "completed", "failure", 1,
		attempt1Created, attempt1Started, attempt1Finished, runURL,
		u22FakeJob("unit", "failure", attempt1Started, attempt1Finished)))
	f.github.SetRun(projectA, u22FakeRun(120, "e2e", carriedCommit, "in_progress", "", 2,
		attempt1Created, attempt2Started, attempt2Started, runURL))

	// Offline migrate applies only the declared SQL migrations and seeds the
	// marker without running module Migrate or ensuring CI baselines.
	migrated := f.run(t, "migrate", "--config", f.configPath)
	if migrated.Code != 0 || migrated.Signal != 0 {
		t.Fatalf("upgrade migrate exited %s; stderr:\n%s", exitDescription(migrated.Code, migrated.Signal), strings.TrimRight(migrated.Stderr, "\n"))
	}
	postRead, closePostRead := openReadOnlyDB(t, filepath.Join(f.dataDir, "state.db"))
	for _, file := range []string{"0004_external_issue_comments.sql", "0005_external_ci_history.sql", "0006_external_ci_upgrade_seed.sql"} {
		if got := queryInt(t, f.dataDir, `SELECT count(*) FROM db_migrations WHERE module = 'external' AND file = ?`, file); got != 1 {
			t.Errorf("external migration %s rows = %d, want 1", file, got)
		}
	}
	for _, file := range []string{"0002_notify_positions_shelved.sql", "0003_notify_issue_marks.sql", "0004_notify_reads.sql", "0005_notify_read_positions.sql"} {
		if got := queryInt(t, f.dataDir, `SELECT count(*) FROM db_migrations WHERE module = 'notify' AND file = ?`, file); got != 1 {
			t.Errorf("notify migration %s rows = %d, want 1", file, got)
		}
	}
	var commentRows []struct {
		CommentID int64  `gorm:"column:comment_id"`
		Issue     int    `gorm:"column:issue"`
		CreatedAt string `gorm:"column:created_at"`
		Seq       int64  `gorm:"column:seq"`
	}
	if err := postRead.Raw(`SELECT comment_id, issue, COALESCE(created_at, '') AS created_at, seq FROM external_issue_comments ORDER BY seq`).Scan(&commentRows).Error; err != nil {
		t.Fatalf("read backfilled comments: %v", err)
	}
	if len(commentRows) != 2 || commentRows[0].CommentID != 1001 || commentRows[0].Issue != 1 || commentRows[0].Seq != 1 ||
		commentRows[0].CreatedAt != u22TimeText(oldComment1At) ||
		commentRows[1].CommentID != 1002 || commentRows[1].Issue != 2 || commentRows[1].Seq != 2 ||
		commentRows[1].CreatedAt != u22TimeText(oldComment2At) {
		t.Fatalf("backfilled comments = %+v, want comments 1001/1/seq 1 and 1002/2/seq 2 with old creation times", commentRows)
	}
	var carriedRows []struct {
		Commit       string `gorm:"column:commit"`
		CreatedAt    string `gorm:"column:created_at"`
		Announced    int    `gorm:"column:announced"`
		Listing      string `gorm:"column:listing"`
		ListFailedAt string `gorm:"column:list_failed_at"`
		ListFailures int    `gorm:"column:list_failures"`
	}
	if err := postRead.Raw(`SELECT "commit", created_at, announced, listing, COALESCE(list_failed_at, '') AS list_failed_at, list_failures FROM external_ci_carried`).Scan(&carriedRows).Error; err != nil {
		t.Fatalf("read external_ci_carried: %v", err)
	}
	if len(carriedRows) != 1 || carriedRows[0].Commit != carriedCommit || carriedRows[0].CreatedAt != u22TimeText(attempt1Created) ||
		carriedRows[0].Announced != 1 || carriedRows[0].Listing != "" || carriedRows[0].ListFailedAt != "" || carriedRows[0].ListFailures != 0 {
		t.Fatalf("external_ci_carried = %+v, want seeded commit/created/announced/listing", carriedRows)
	}
	var trackedRows []struct {
		Run        int64  `gorm:"column:run"`
		Commit     string `gorm:"column:commit"`
		CreatedAt  string `gorm:"column:created_at"`
		TrackedAt  string `gorm:"column:tracked_at"`
		LastReadAt string `gorm:"column:last_read_at"`
	}
	if err := postRead.Raw(`SELECT "run", "commit", created_at, COALESCE(tracked_at, '') AS tracked_at, COALESCE(last_read_at, '') AS last_read_at FROM external_ci_tracked`).Scan(&trackedRows).Error; err != nil {
		t.Fatalf("read external_ci_tracked: %v", err)
	}
	if len(trackedRows) != 1 || trackedRows[0].Run != 120 || trackedRows[0].Commit != carriedCommit ||
		trackedRows[0].CreatedAt != u22TimeText(attempt1Created) || trackedRows[0].TrackedAt != "" || trackedRows[0].LastReadAt != "" {
		t.Fatalf("external_ci_tracked = %+v, want seeded run 120 without tracked/read times", trackedRows)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM external_ci_attempts`); got != 0 {
		t.Errorf("external_ci_attempts rows after offline migrate = %d, want 0", got)
	}
	posA, okA := u22ReadGithubPosition(t, postRead, projectAID)
	if !okA {
		t.Fatal("project A github position missing after offline migrate")
	}
	if _, ok := posA.Positions["comments.processed"]; ok {
		t.Errorf("project A comments.processed after offline migrate = %q, want removed", posA.Positions["comments.processed"])
	}
	if got := posA.Positions["comments.since"]; got != oldSince.Format(time.RFC3339) {
		t.Errorf("project A comments.since after offline migrate = %q, want %q", got, oldSince.Format(time.RFC3339))
	}
	for _, key := range []string{"comments.baseline", "ci.baseline", "ci.since"} {
		if got, ok := posA.Positions[key]; ok {
			t.Errorf("project A position %s after offline migrate = %q, want absent", key, got)
		}
	}
	if _, ok := u22ReadGithubPosition(t, postRead, projectBID); ok {
		t.Errorf("project B github position exists after offline migrate, want absent")
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM notify_reads`); got != 1 {
		t.Errorf("notify_reads rows after offline migrate = %d, want 1 marker row", got)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM notify_reads WHERE session_id = 0 AND acked = 0 AND offered = ? AND queried_at IS NULL`, u22LegacyNoticeMax); got != 1 {
		t.Errorf("notify_reads marker after offline migrate count = %d, want 1 with acked 0, offered %d, null queried_at", got, u22LegacyNoticeMax)
	}
	var architectSessionID, engineerSessionID int64
	if err := postRead.Raw(`SELECT id FROM sessions WHERE name = ?`, "architect-1").Scan(&architectSessionID).Error; err != nil || architectSessionID == 0 {
		t.Fatalf("read architect session id = %d (err %v), want registered session", architectSessionID, err)
	}
	if err := postRead.Raw(`SELECT id FROM sessions WHERE name = ?`, "engineer-1").Scan(&engineerSessionID).Error; err != nil || engineerSessionID == 0 {
		t.Fatalf("read engineer session id = %d (err %v), want registered session", engineerSessionID, err)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM notify_shelved`); got != 0 {
		t.Errorf("notify_shelved rows after offline migrate = %d, want 0", got)
	}
	marks := u22ReadIssueMarks(t, postRead)
	wantMarks := []u22IssueMark{{ProjectID: 0, Issue: 0, Seq: 2}}
	if !slices.Equal(marks, wantMarks) {
		t.Errorf("notify_issue_marks after offline migrate = %+v, want %+v", marks, wantMarks)
	}
	if got := u22ReadNotifyPosition(t, postRead, "external"); got != 2 {
		t.Errorf("notify external position after offline migrate = %d, want 2", got)
	}
	closePostRead()
	preQueriedAt := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	writeDB, closeWrite = u22OpenWritable(t, f.dataDir)
	u22Exec(t, writeDB, `INSERT INTO notify_reads (session_id, acked, offered, queried_at) VALUES (?, ?, ?, ?)`,
		engineerSessionID, 40, 30, preQueriedAt)
	closeWrite()

	// First serve runs notify.Migrate, ensures CI baselines and reads external
	// state. Hold the initial CI list requests before they respond so the
	// baseline-35d starting position remains observable before a successful
	// round advances ci.since, without counting failures toward outages.
	releaseCI := make(chan struct{})
	var releaseCIOnce sync.Once
	releaseCIRounds := func() {
		releaseCIOnce.Do(func() { close(releaseCI) })
	}
	defer releaseCIRounds()
	holdCI := func() bool {
		<-releaseCI
		return false
	}
	f.github.AbortAt("GET /repos/example/old-history/actions/runs", fakegithub.HookBefore, holdCI)
	f.github.AbortAt("GET /repos/example/no-position/actions/runs", fakegithub.HookBefore, holdCI)
	firstStart := time.Now().UTC().Add(-2 * time.Second)
	proc := f.startServeReady(t)
	firstReady := time.Now().UTC()
	session = testkit.Connect(t, baseURL, sessionKey)
	readDB, closeRead = openReadOnlyDB(t, filepath.Join(f.dataDir, "state.db"))
	defer closeRead()

	u22Wait(t, "notify issue marks migrated and marker removed", func() bool {
		rows := u22ReadIssueMarks(t, readDB)
		want := []u22IssueMark{
			{ProjectID: projectAID, Issue: 1, Seq: 2},
			{ProjectID: projectAID, Issue: 2, Seq: 2},
		}
		return slices.Equal(rows, want)
	})
	u22Wait(t, "notify reads marker migrated and session rows backfilled", func() bool {
		want := []u22NotifyRead{
			{SessionID: architectSessionID, Acked: 0, Offered: u22LegacyNoticeMax, QueriedAt: nil},
			{SessionID: engineerSessionID, Acked: 40, Offered: u22LegacyNoticeMax, QueriedAt: &preQueriedAt},
		}
		return u22NotifyReadsEqual(u22ReadNotifyReads(t, readDB), want)
	})
	var readPositionMarkerRows int64
	if err := readDB.Raw(`SELECT COUNT(*) FROM notify_reads WHERE session_id = 0`).Scan(&readPositionMarkerRows).Error; err != nil {
		t.Fatalf("count notify_reads marker rows after startup: %v", err)
	}
	if readPositionMarkerRows != 0 {
		t.Errorf("notify_reads marker rows after startup = %d, want 0", readPositionMarkerRows)
	}
	u22Wait(t, "project A and B initial CI baselines and comments baseline", func() bool {
		a, aOK := u22ReadGithubPosition(t, readDB, projectAID)
		b, bOK := u22ReadGithubPosition(t, readDB, projectBID)
		return aOK && a.Positions["ci.baseline"] != "" && a.Positions["ci.since"] != "" &&
			a.Positions["comments.baseline"] != "" &&
			bOK && b.Positions["ci.baseline"] != "" && b.Positions["ci.since"] != ""
	})
	posA, _ = u22ReadGithubPosition(t, readDB, projectAID)
	posB, _ := u22ReadGithubPosition(t, readDB, projectBID)
	baseA := u22ParseExternalTime(t, posA.Positions["ci.baseline"])
	if baseA.Before(firstStart) || baseA.After(firstReady.Add(5*time.Second)) {
		t.Errorf("project A ci.baseline = %v, want near startup between %v and %v", baseA, firstStart, firstReady.Add(5*time.Second))
	}
	if got, want := posA.Positions["ci.since"], baseA.Add(-35*24*time.Hour).UTC().Format(u22TimeLayout); got != want {
		t.Errorf("project A ci.since = %q, want baseline minus 35 days %q", got, want)
	}
	if got := posA.Positions["comments.baseline"]; got != oldSince.Format(time.RFC3339) {
		t.Errorf("project A comments.baseline = %q, want %q", got, oldSince.Format(time.RFC3339))
	}
	if _, ok := posA.Positions["comments.processed"]; ok {
		t.Errorf("project A comments.processed after serve = %q, want removed", posA.Positions["comments.processed"])
	}
	baseB := u22ParseExternalTime(t, posB.Positions["ci.baseline"])
	if baseB.Before(firstStart) || baseB.After(firstReady.Add(5*time.Second)) {
		t.Errorf("project B ci.baseline = %v, want near startup", baseB)
	}
	if got, want := posB.Positions["ci.since"], baseB.Add(-35*24*time.Hour).UTC().Format(u22TimeLayout); got != want {
		t.Errorf("project B ci.since = %q, want baseline minus 35 days %q", got, want)
	}
	releaseCIRounds()
	u22Wait(t, "first CI rounds to finish and clear recheck", func() bool {
		a, aOK := u22ReadGithubPosition(t, readDB, projectAID)
		b, bOK := u22ReadGithubPosition(t, readDB, projectBID)
		if !aOK || !bOK {
			return false
		}
		_, hasRecheckA := a.Positions["ci.recheck"]
		_, hasRecheckB := b.Positions["ci.recheck"]
		return !hasRecheckA && !hasRecheckB
	})
	if got := u22ReadNotifyPosition(t, readDB, "external"); got != 2 {
		t.Errorf("notify external position after first serve = %d, want 2", got)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM external_ci_carried WHERE "commit" = ? AND listing = 'done'`, carriedCommit); got != 1 {
		t.Errorf("carried row listing done count = %d, want 1", got)
	}
	if got := u22NotificationCount(t, readDB, `number > ?`, u22LegacyNoticeMax); got != 0 {
		t.Errorf("new notifications after upgrade startup = %d, want 0", got)
	}
	if got := u22ExternalChangeKinds(t, readDB); !slices.Equal(got, []string{"issue-comment", "issue-comment"}) {
		t.Errorf("external changes after upgrade startup = %v, want legacy two issue-comment rows", got)
	}

	// Editing an old comment is read again but stays before the new baseline.
	beforeEditRequests := len(f.github.Requests())
	f.github.EditComment(projectA, 1, 1, "old comment one edited")
	u22Wait(t, "comments read after editing old comment", func() bool {
		reqs := f.github.Requests()
		if len(reqs) <= beforeEditRequests {
			return false
		}
		found := false
		for _, req := range reqs[beforeEditRequests:] {
			if strings.HasSuffix(req.Path, "/issues/comments") {
				found = true
				break
			}
		}
		return found
	})
	editMark := time.Now().UTC()
	u22Wait(t, "external source read after old comment edit", func() bool {
		pos, ok := u22ReadGithubPosition(t, readDB, projectAID)
		if !ok {
			return false
		}
		var readAt string
		if err := readDB.Raw(`SELECT COALESCE(read_at, '') FROM external_positions WHERE project_id = ? AND source = 'github'`, projectAID).Scan(&readAt).Error; err != nil {
			return false
		}
		if readAt == "" {
			return false
		}
		parsed, err := time.Parse(time.RFC3339Nano, readAt)
		if err != nil {
			return false
		}
		_ = pos
		return !parsed.Before(editMark)
	})
	if got := u22ExternalChangeKinds(t, readDB); !slices.Equal(got, []string{"issue-comment", "issue-comment"}) {
		t.Errorf("external changes after editing old comment = %v, want unchanged two issue-comment rows", got)
	}
	if got := u22NotificationCount(t, readDB, `number > ?`, u22LegacyNoticeMax); got != 0 {
		t.Errorf("new notifications after editing old comment = %d, want 0", got)
	}

	// Removing and writing back the old issue, and registering another old
	// issue, must not summarize earlier comments.
	session.Do(t, "ledger.update", map[string]any{"item": strconv.FormatInt(ownerItemID, 10), "issue": 0}, nil)
	u22Wait(t, "ledger update clearing issue processed", func() bool {
		var maxSeq int64
		if err := readDB.Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&maxSeq).Error; err != nil {
			return false
		}
		return u22ReadNotifyPosition(t, readDB, "ledger") >= maxSeq
	})
	session.Do(t, "ledger.update", map[string]any{"item": strconv.FormatInt(ownerItemID, 10), "issue": 1}, nil)
	u22Wait(t, "ledger update restoring issue processed", func() bool {
		var maxSeq int64
		if err := readDB.Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&maxSeq).Error; err != nil {
			return false
		}
		return u22ReadNotifyPosition(t, readDB, "ledger") >= maxSeq
	})
	var oldIssueCreated upgradeCreated
	session.Do(t, "ledger.create", map[string]any{
		"project": projectA,
		"items":   []map[string]any{{"kind": "task", "title": "Old issue two item", "issue": 2}},
	}, &oldIssueCreated)
	if len(oldIssueCreated.Items) != 1 || oldIssueCreated.Items[0].ID == 0 {
		t.Fatalf("old issue two item creation returned %+v, want one item", oldIssueCreated.Items)
	}
	u22Wait(t, "ledger creation binding old issue processed", func() bool {
		var maxSeq int64
		if err := readDB.Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&maxSeq).Error; err != nil {
			return false
		}
		return u22ReadNotifyPosition(t, readDB, "ledger") >= maxSeq
	})
	marksAfterBinding := u22ReadIssueMarks(t, readDB)
	wantMarksAfterBinding := []u22IssueMark{
		{ProjectID: projectAID, Issue: 1, Seq: 2},
		{ProjectID: projectAID, Issue: 2, Seq: 2},
	}
	if !slices.Equal(marksAfterBinding, wantMarksAfterBinding) {
		t.Errorf("issue marks after writeback and second issue = %+v, want %+v", marksAfterBinding, wantMarksAfterBinding)
	}
	if got := u22NotificationCount(t, readDB, `number > ?`, u22LegacyNoticeMax); got != 0 {
		t.Errorf("new notifications after old issue writeback/registration = %d, want 0", got)
	}

	// A new comment produces issue-comment notification number 101.
	if err := f.github.Comment(projectA, 1, "carol", "new comment after upgrade"); err != nil {
		t.Fatalf("add new comment after upgrade: %v", err)
	}
	firstNew := u22WaitNotifications(t, session, u22LegacyNoticeMax, "issue-comment notification 101", func(list testkit.NotificationList) bool {
		return len(list.Notifications) == 1 && list.Notifications[0].Number == 101 &&
			list.Notifications[0].Event == "issue-comment"
	})
	notice := firstNew.Notifications[0]
	if notice.Text == "" || !strings.Contains(notice.Text, "new comment after upgrade") {
		t.Errorf("first new notification text = %q, want new comment body", notice.Text)
	}
	if notice.Project != projectA || notice.Item == nil || notice.Item.ID != ownerItemID {
		t.Errorf("first new notification project/item = %q/%+v, want %q/%d", notice.Project, notice.Item, projectA, ownerItemID)
	}
	if !slices.Equal(notice.Recipients, []string{"architect-1"}) {
		t.Errorf("first new notification recipients = %v, want [architect-1]", notice.Recipients)
	}
	changes := u22ExternalChanges(t, readDB)
	if len(changes) != 3 || changes[2].Seq != 3 || changes[2].Kind != "issue-comment" {
		t.Errorf("external changes after new comment = %+v, want new issue-comment seq 3", changes)
	}
	var newComment struct {
		CommentID int64  `gorm:"column:comment_id"`
		Issue     int    `gorm:"column:issue"`
		Seq       int64  `gorm:"column:seq"`
		CreatedAt string `gorm:"column:created_at"`
	}
	if err := readDB.Raw(`SELECT comment_id, issue, seq, COALESCE(created_at, '') AS created_at FROM external_issue_comments ORDER BY seq DESC LIMIT 1`).Scan(&newComment).Error; err != nil {
		t.Fatalf("read new issue comment row: %v", err)
	}
	if newComment.CommentID != 1003 || newComment.Issue != 1 || newComment.Seq != 3 || newComment.CreatedAt == "" {
		t.Errorf("new issue comment row = %+v, want comment 1003 issue 1 seq 3", newComment)
	}
	u22Wait(t, "issue mark advanced after new comment", func() bool {
		rows := u22ReadIssueMarks(t, readDB)
		return slices.Equal(rows, []u22IssueMark{
			{ProjectID: projectAID, Issue: 1, Seq: 3},
			{ProjectID: projectAID, Issue: 2, Seq: 2},
		})
	})
	if got := u22ReadNotifyPosition(t, readDB, "external"); got != 3 {
		t.Errorf("notify external position after new comment = %d, want 3", got)
	}

	// Completing the carried run emits only the new recovery result, never
	// another failure for the already announced attempt.
	completedAt := time.Now().UTC()
	f.github.SetRun(projectA, u22FakeRun(120, "e2e", carriedCommit, "completed", "success", 2,
		attempt1Created, attempt2Started, completedAt, runURL,
		u22FakeJob("unit", "success", attempt2Started, completedAt)))
	afterRecovery := u22WaitNotifications(t, session, 101, "target-ci-recovered notification 102", func(list testkit.NotificationList) bool {
		return len(list.Notifications) == 1 && list.Notifications[0].Number == 102 &&
			list.Notifications[0].Event == "target-ci-recovered"
	})
	recovery := afterRecovery.Notifications[0]
	if recovery.Project != projectA || recovery.Item != nil {
		t.Errorf("recovery notification project/item = %q/%+v, want %q/nil", recovery.Project, recovery.Item, projectA)
	}
	if !slices.Equal(recovery.Recipients, []string{"architect-1"}) {
		t.Errorf("recovery notification recipients = %v, want [architect-1]", recovery.Recipients)
	}
	if got := u22NotificationCount(t, readDB, `number > ?`, u22LegacyNoticeMax); got != 2 {
		t.Errorf("new notifications after carried recovery = %d, want exactly 2", got)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM notifications WHERE number > ? AND event = 'target-ci-failed'`, u22LegacyNoticeMax); got != 0 {
		t.Errorf("new target-ci-failed notifications = %d, want 0 (already announced failure must not repeat)", got)
	}
	kinds := u22ExternalChangeKinds(t, readDB)
	if !slices.Contains(kinds, "target-ci-recovered") || !slices.Contains(kinds, "target-ci-finished") {
		t.Errorf("external change kinds after carried completion = %v, want recovered and finished", kinds)
	}
	if count := u22Count(kinds, "target-ci-recovered"); count != 1 {
		t.Errorf("target-ci-recovered change count = %d, want 1", count)
	}
	if count := u22Count(kinds, "target-ci-finished"); count != 1 {
		t.Errorf("target-ci-finished change count = %d, want 1", count)
	}
	for _, table := range []string{"external_ci_carried", "external_ci_tracked"} {
		if got := queryInt(t, f.dataDir, `SELECT count(*) FROM `+table); got != 0 {
			t.Errorf("%s rows after carried completion = %d, want 0", table, got)
		}
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM external_ci_attempts WHERE project_id = ? AND "commit" = ?`, projectAID, carriedCommit); got != 2 {
		t.Errorf("external_ci_attempts rows for carried round = %d, want 2", got)
	}
	var targetCI struct {
		Attempt   int    `gorm:"column:attempt"`
		Announced int    `gorm:"column:announced"`
		Result    string `gorm:"column:result"`
	}
	if err := readDB.Raw(`SELECT attempt, announced, result FROM external_target_ci WHERE project_id = ? AND "commit" = ?`, projectAID, carriedCommit).Scan(&targetCI).Error; err != nil {
		t.Fatalf("read target CI row after carried completion: %v", err)
	}
	if targetCI.Attempt != 2 || targetCI.Announced != 2 || targetCI.Result != "passed" {
		t.Errorf("target CI row after carried completion = %+v, want attempt 2 announced 2 passed", targetCI)
	}

	// Persist positions, marks and CI baselines across a clean restart without
	// repeating notifications.
	beforeStop, okA := u22ReadGithubPosition(t, readDB, projectAID)
	if !okA {
		t.Fatal("project A github position missing before restart")
	}
	beforeStopB, okB := u22ReadGithubPosition(t, readDB, projectBID)
	if !okB {
		t.Fatal("project B github position missing before restart")
	}
	beforeMarks := u22ReadIssueMarks(t, readDB)
	beforeNotifyPositions := map[string]int64{
		"ledger":   u22ReadNotifyPosition(t, readDB, "ledger"),
		"external": u22ReadNotifyPosition(t, readDB, "external"),
	}
	beforeCIBaseline := beforeStop.Positions["ci.baseline"]
	beforeCIJudged := beforeStop.Positions["ci.judged"]
	beforeCISince := beforeStop.Positions["ci.since"]
	beforeCIBaselineB := beforeStopB.Positions["ci.baseline"]
	beforeCIJudgedB := beforeStopB.Positions["ci.judged"]
	beforeCISinceB := beforeStopB.Positions["ci.since"]
	beforeTargetHead := beforeStop.TargetHead
	beforeCIFailing := beforeStop.CIFailing
	beforeCIFailingSince := beforeStop.CIFailingSince
	beforeCommentsSince := beforeStop.Positions["comments.since"]
	beforeCommentCount := queryInt(t, f.dataDir, `SELECT count(*) FROM external_issue_comments`)
	beforeChangeCount := queryInt(t, f.dataDir, `SELECT count(*) FROM external_changes`)
	beforeAttemptCount := queryInt(t, f.dataDir, `SELECT count(*) FROM external_ci_attempts`)
	beforeNotificationCount := u22NotificationCount(t, readDB, "")

	stop = proc.stop(t, syscall.SIGTERM)
	if stop.Code != 0 || stop.Signal != 0 {
		t.Fatalf("first upgraded serve exited %s; stderr:\n%s", exitDescription(stop.Code, stop.Signal), strings.TrimRight(stop.Stderr, "\n"))
	}
	assertServeOutputClean(t, stop)

	restartBefore := len(f.github.Requests())
	proc = restartRestartServe(t, f, nil)
	session = testkit.Connect(t, baseURL, sessionKey)
	u22Wait(t, "post-restart external poll", func() bool {
		return len(f.github.Requests()) > restartBefore
	})
	restartReadStart := time.Now().UTC()
	u22Wait(t, "post-restart external source read", func() bool {
		var readAt string
		if err := readDB.Raw(`SELECT COALESCE(read_at, '') FROM external_positions WHERE project_id = ? AND source = 'github'`, projectAID).Scan(&readAt).Error; err != nil {
			return false
		}
		if readAt == "" {
			return false
		}
		parsed, err := time.Parse(time.RFC3339Nano, readAt)
		return err == nil && !parsed.Before(restartReadStart)
	})

	afterStop, okA := u22ReadGithubPosition(t, readDB, projectAID)
	if !okA {
		t.Fatal("project A github position missing after restart")
	}
	afterStopB, okB := u22ReadGithubPosition(t, readDB, projectBID)
	if !okB {
		t.Fatal("project B github position missing after restart")
	}
	if got := afterStop.Positions["comments.baseline"]; got != beforeStop.Positions["comments.baseline"] {
		t.Errorf("comments.baseline after restart = %q, want unchanged %q", got, beforeStop.Positions["comments.baseline"])
	}
	if got := afterStop.Positions["comments.since"]; got == "" || beforeCommentsSince == "" {
		t.Errorf("comments.since after restart = %q (before %q), want both present", got, beforeCommentsSince)
	} else {
		before, errBefore := time.Parse(time.RFC3339, beforeCommentsSince)
		after, errAfter := time.Parse(time.RFC3339, got)
		if errBefore != nil || errAfter != nil || after.Before(before) {
			t.Errorf("comments.since after restart = %q, want not before %q", got, beforeCommentsSince)
		}
	}
	if got := afterStop.Positions["ci.baseline"]; got != beforeCIBaseline {
		t.Errorf("project A ci.baseline after restart = %q, want unchanged %q", got, beforeCIBaseline)
	}
	if got := afterStop.Positions["ci.judged"]; got != beforeCIJudged {
		t.Errorf("project A ci.judged after restart = %q, want unchanged %q", got, beforeCIJudged)
	}
	if got := afterStop.Positions["ci.since"]; got == "" || beforeCISince == "" {
		t.Errorf("project A ci.since after restart = %q (before %q), want both present", got, beforeCISince)
	} else {
		before, errBefore := time.Parse(u22TimeLayout, beforeCISince)
		after, errAfter := time.Parse(u22TimeLayout, got)
		if errBefore != nil || errAfter != nil || after.Before(before) {
			t.Errorf("project A ci.since after restart = %q, want not before %q", got, beforeCISince)
		}
	}
	if got := afterStopB.Positions["ci.baseline"]; got != beforeCIBaselineB {
		t.Errorf("project B ci.baseline after restart = %q, want unchanged %q", got, beforeCIBaselineB)
	}
	if got := afterStopB.Positions["ci.judged"]; got != beforeCIJudgedB {
		t.Errorf("project B ci.judged after restart = %q, want unchanged %q", got, beforeCIJudgedB)
	}
	if got := afterStopB.Positions["ci.since"]; got == "" || beforeCISinceB == "" {
		t.Errorf("project B ci.since after restart = %q (before %q), want both present", got, beforeCISinceB)
	} else {
		before, errBefore := time.Parse(u22TimeLayout, beforeCISinceB)
		after, errAfter := time.Parse(u22TimeLayout, got)
		if errBefore != nil || errAfter != nil || after.Before(before) {
			t.Errorf("project B ci.since after restart = %q, want not before %q", got, beforeCISinceB)
		}
	}
	if afterStop.TargetHead != beforeTargetHead || afterStop.CIFailing != beforeCIFailing ||
		afterStop.CIFailingSince != beforeCIFailingSince {
		t.Errorf("project A github position columns after restart = target %q failing %q since %q, want unchanged %q/%q/%q",
			afterStop.TargetHead, afterStop.CIFailing, afterStop.CIFailingSince,
			beforeTargetHead, beforeCIFailing, beforeCIFailingSince)
	}
	if got := u22ReadIssueMarks(t, readDB); !slices.Equal(got, beforeMarks) {
		t.Errorf("issue marks after restart = %+v, want unchanged %+v", got, beforeMarks)
	}
	if got := u22ReadNotifyPosition(t, readDB, "ledger"); got != beforeNotifyPositions["ledger"] {
		t.Errorf("notify ledger position after restart = %d, want %d", got, beforeNotifyPositions["ledger"])
	}
	if got := u22ReadNotifyPosition(t, readDB, "external"); got != beforeNotifyPositions["external"] {
		t.Errorf("notify external position after restart = %d, want %d", got, beforeNotifyPositions["external"])
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM external_issue_comments`); got != beforeCommentCount {
		t.Errorf("external_issue_comments rows after restart = %d, want %d", got, beforeCommentCount)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM external_changes`); got != beforeChangeCount {
		t.Errorf("external_changes rows after restart = %d, want %d", got, beforeChangeCount)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM external_ci_attempts`); got != beforeAttemptCount {
		t.Errorf("external_ci_attempts rows after restart = %d, want %d", got, beforeAttemptCount)
	}
	if got := u22NotificationCount(t, readDB, ""); got != beforeNotificationCount {
		t.Errorf("notifications count after restart = %d, want %d", got, beforeNotificationCount)
	}
	afterRestartList := u22WaitNotifications(t, session, u22LegacyNoticeMax, "restart returns the same two notifications", func(list testkit.NotificationList) bool {
		return len(list.Notifications) == 2
	})
	if afterRestartList.Notifications[0].Number != 101 || afterRestartList.Notifications[1].Number != 102 ||
		afterRestartList.Notifications[0].Event != "issue-comment" || afterRestartList.Notifications[1].Event != "target-ci-recovered" {
		t.Errorf("notifications after restart = %+v, want issue-comment 101 then target-ci-recovered 102", afterRestartList.Notifications)
	}
	stop = proc.stop(t, syscall.SIGTERM)
	if stop.Code != 0 || stop.Signal != 0 {
		t.Fatalf("restarted serve exited %s; stderr:\n%s", exitDescription(stop.Code, stop.Signal), strings.TrimRight(stop.Stderr, "\n"))
	}
	assertServeOutputClean(t, stop)
}

// TestRestartNotificationShelvingProjectZeroAndTrainDisabled injects boundary
// shelved rows while the service is stopped, restarts with train and observe
// disabled, and checks unregistered-train retention, Project=0 logging and
// retention, expiry drops, notification-shelved reconciliation, and repeated
// restart cleanup.
func TestRestartNotificationShelvingProjectZeroAndTrainDisabled(t *testing.T) {
	env := sandbox.Setup(t)
	project := "example/shelving"
	repo := env.Repo(project)
	f := newProcessFixture(t,
		withFakeGitHub(),
		withRulesFile(u22EmptyRules(t)),
		withProcessConfig(func(c *processConfig) {
			c.PollInterval = time.Hour
			c.ReconcileInterval = 200 * time.Millisecond
			c.ReconcileGrace = 24 * time.Hour
		}),
	)
	f.github.SetRepo(project, fakegithub.Repo{Heads: repo.RemoteHeads})

	// Prime a project, owner session and owner item, then create a no-op
	// item-updated ledger change that a Project=0 shelved row can restore.
	first := f.startServeReady(t)
	baseURL := "http://" + f.address
	registerProjectHTTP(t, baseURL, repo.Path())
	sessionKey := "u22-shelving-restart-session-key"
	session := testkit.Connect(t, baseURL, sessionKey)
	registerSession(t, session, project, repo.Path(), "architect-1")
	var ownerCreated upgradeCreated
	session.Do(t, "ledger.create", map[string]any{
		"project": project,
		"items":   []map[string]any{{"kind": "task", "title": "Shelving owner task"}},
	}, &ownerCreated)
	if len(ownerCreated.Items) != 1 || ownerCreated.Items[0].ID == 0 {
		t.Fatalf("owner item creation returned %+v, want one item", ownerCreated.Items)
	}
	ownerItemID := ownerCreated.Items[0].ID
	u22Wait(t, "priming notify position to consume owner creation", func() bool {
		return queryInt(t, f.dataDir, `SELECT count(*) FROM ledger_changes WHERE seq > (SELECT seq FROM notify_positions WHERE stream = 'ledger')`) == 0
	})
	session.Do(t, "ledger.update", map[string]any{
		"item":  strconv.FormatInt(ownerItemID, 10),
		"title": "Shelving owner task updated",
	}, nil)
	u22Wait(t, "priming notify position to consume title update", func() bool {
		return queryInt(t, f.dataDir, `SELECT count(*) FROM ledger_changes WHERE seq > (SELECT seq FROM notify_positions WHERE stream = 'ledger')`) == 0
	})
	stop := first.stop(t, syscall.SIGTERM)
	if stop.Code != 0 || stop.Signal != 0 {
		t.Fatalf("priming serve exited %s; stderr:\n%s", exitDescription(stop.Code, stop.Signal), strings.TrimRight(stop.Stderr, "\n"))
	}
	assertServeOutputClean(t, stop)

	writeDB, closeWrite := u22OpenWritable(t, f.dataDir)
	projectID := u22RenameProject(t, writeDB, project)
	var updateSeq int64
	if err := writeDB.Raw(`SELECT COALESCE(MAX(seq), 0) FROM ledger_changes`).Scan(&updateSeq).Error; err != nil {
		t.Fatalf("read latest ledger change seq: %v", err)
	}
	var updateKind string
	if err := writeDB.Raw(`SELECT kind FROM ledger_changes WHERE seq = ?`, updateSeq).Scan(&updateKind).Error; err != nil {
		t.Fatalf("read latest ledger change kind: %v", err)
	}
	if updateKind != "item-updated" {
		t.Fatalf("latest priming ledger change kind = %q, want item-updated", updateKind)
	}
	baselineNotificationCount := u22NotificationCount(t, writeDB, "")
	var baselineLastNumber int64
	if err := writeDB.Raw(`SELECT COALESCE(MAX(number), 0) FROM notifications`).Scan(&baselineLastNumber).Error; err != nil {
		t.Fatalf("read baseline notification number: %v", err)
	}

	now := time.Now().UTC()
	recentLedgerFirst := now.Add(-3 * time.Hour)
	recentLedgerLast := now.Add(-time.Hour)
	recentTrainFirst := now.Add(-2 * time.Hour)
	recentTrainLast := now.Add(-30 * time.Minute)
	recentMissingFirst := now.Add(-90 * time.Minute)
	recentMissingLast := now.Add(-45 * time.Minute)
	expiredFirst := now.Add(-8 * 24 * time.Hour)
	expiredLast := now.Add(-7*24*time.Hour - time.Hour)
	seeded := []struct {
		stream, lastError string
		seq               int64
		project           int64
		attempts          int
		first, last       time.Time
	}{
		{"ledger", "project zero restored error", updateSeq, 0, 1, recentLedgerFirst, recentLedgerLast},
		{"train", "train recent failure", 901, projectID, 2, recentTrainFirst, recentTrainLast},
		{"external", "project zero missing error", 999998, 0, 1, recentMissingFirst, recentMissingLast},
		{"train", "train expired failure", 902, 0, 3, expiredFirst, expiredLast},
		{"external", "project zero expired failure", 999999, 0, 2, expiredFirst.Add(-time.Hour), expiredLast.Add(-time.Hour)},
	}
	for _, row := range seeded {
		u22Exec(t, writeDB,
			`INSERT INTO notify_shelved (stream, seq, project_id, attempts, last_error, first_failed_at, last_failed_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			row.stream, row.seq, row.project, row.attempts, row.lastError, row.first, row.last)
	}
	closeWrite()

	readDB, closeRead := openReadOnlyDB(t, filepath.Join(f.dataDir, "state.db"))
	defer closeRead()
	seededRows := u22ReadShelvedRows(t, readDB)
	recentTrainBaseline, ok := u22FindShelvedRow(seededRows, "train", 901)
	if !ok {
		t.Fatalf("seeded recent train row missing from %+v", seededRows)
	}
	if baselineAnomalies := queryInt(t, f.dataDir, `SELECT count(*) FROM anomalies`); baselineAnomalies != 0 {
		t.Fatalf("priming anomalies = %d, want none", baselineAnomalies)
	}
	initialRounds := u22ScheduledRoundCount(t, f.logPath)

	f.config.TrainEnabled = u22Pointer(false)
	f.config.ObserveEnabled = u22Pointer(false)
	f.writeConfig(t)

	// First disabled restart: drop expired rows, restore the resolvable
	// Project=0 row, retry the unresolved Project=0 row, retain the train rows
	// according to their source and expiry state, and raise one anomaly notice.
	proc := restartRestartServe(t, f, nil)
	session = testkit.Connect(t, baseURL, sessionKey)
	u22Wait(t, "startup retry rows after disabled restart", func() bool {
		rows := u22ReadShelvedRows(t, readDB)
		if len(rows) != 2 {
			return false
		}
		trainRow, trainOK := u22FindShelvedRow(rows, "train", 901)
		missingRow, missingOK := u22FindShelvedRow(rows, "external", 999998)
		return trainOK && u22ShelvedEqual(trainRow, recentTrainBaseline) &&
			missingOK && missingRow.ProjectID == 0 && missingRow.Attempts == 2 &&
			strings.Contains(missingRow.LastError, "external change 999998")
	})
	u22Wait(t, "restored Project=0 shelved row log", func() bool {
		count, err := u22CountLogRecords(f.logPath, "notify: restored shelved change", func(record map[string]any) bool {
			return u22LogMatches(record, "ledger", updateSeq, 0, "")
		})
		return err == nil && count == 1
	})
	u22Wait(t, "expired train drop log", func() bool {
		count, err := u22CountLogRecords(f.logPath, "notify: dropped shelved change after 7 days", func(record map[string]any) bool {
			return u22LogMatches(record, "train", 902, 0, "train expired failure")
		})
		return err == nil && count == 1
	})
	u22Wait(t, "expired Project=0 drop log", func() bool {
		count, err := u22CountLogRecords(f.logPath, "notify: dropped shelved change after 7 days", func(record map[string]any) bool {
			return u22LogMatches(record, "external", 999999, 0, "") && u22LogErrorContains(record, "external change 999999")
		})
		return err == nil && count == 1
	})

	var anomaly upgradeAnomaly
	u22Wait(t, "notification-shelved anomaly for project", func() bool {
		list := u22ReconcileList(t, session, project)
		if len(list) != 1 || list[0].Kind != "notification-shelved" {
			return false
		}
		anomaly = list[0]
		return true
	})
	for _, want := range []string{project, "1 shelved notification changes from train", "latest error: train recent failure"} {
		if !strings.Contains(anomaly.Text, want) {
			t.Errorf("notification-shelved anomaly text = %q, want it to contain %q", anomaly.Text, want)
		}
	}
	noticeList := u22WaitNotifications(t, session, baselineLastNumber, "one anomaly notification", func(list testkit.NotificationList) bool {
		return len(list.Notifications) == 1 && list.Notifications[0].Event == "anomaly"
	})
	notice := noticeList.Notifications[0]
	if !slices.Equal(notice.Anomalies, []int64{anomaly.ID}) {
		t.Errorf("anomaly notification anomalies = %v, want [%d]", notice.Anomalies, anomaly.ID)
	}
	if !slices.Equal(notice.Recipients, []string{"architect-1"}) {
		t.Errorf("anomaly notification recipients = %v, want [architect-1]", notice.Recipients)
	}
	if notice.Project != project || notice.Item != nil {
		t.Errorf("anomaly notification project/item = %q/%+v, want %q/nil", notice.Project, notice.Item, project)
	}
	if notice.Delayed {
		t.Errorf("anomaly notification delayed = true, want false")
	}
	if got := u22NotificationCount(t, readDB, `number > ?`, baselineLastNumber); got != 1 {
		t.Errorf("new notifications after disabled restart = %d, want 1", got)
	}
	if got := u22NotificationCount(t, readDB, `project_id = 0`); got != 0 {
		t.Errorf("notifications for project zero = %d, want 0", got)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM anomalies WHERE project_id = 0`); got != 0 {
		t.Errorf("anomalies for project zero = %d, want 0", got)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM anomalies WHERE project_id = ? AND kind = 'notification-shelved' AND cleared_at IS NULL`, projectID); got != 1 {
		t.Errorf("live notification-shelved anomalies = %d, want 1", got)
	}
	u22WaitScheduledRounds(t, f.logPath, initialRounds, 2)
	if got := u22NotificationCount(t, readDB, `number > ?`, baselineLastNumber); got != 1 {
		t.Errorf("new notifications after repeated reconcile rounds = %d, want 1", got)
	}
	for _, tc := range []struct {
		msg   string
		match func(map[string]any) bool
	}{
		{"notify: restored shelved change", func(record map[string]any) bool {
			return fmt.Sprint(record["stream"]) == "train" && fmt.Sprint(record["seq"]) == "901"
		}},
		{"notify: dropped shelved change after 7 days", func(record map[string]any) bool {
			return fmt.Sprint(record["stream"]) == "train" && fmt.Sprint(record["seq"]) == "901"
		}},
	} {
		count, err := u22CountLogRecords(f.logPath, tc.msg, tc.match)
		if err != nil {
			t.Fatalf("read log for train 901: %v", err)
		}
		if count != 0 {
			t.Errorf("train 901 %s log count = %d, want 0", tc.msg, count)
		}
	}
	stop = proc.stop(t, syscall.SIGTERM)
	if stop.Code != 0 || stop.Signal != 0 {
		t.Fatalf("first disabled serve exited %s; stderr:\n%s", exitDescription(stop.Code, stop.Signal), strings.TrimRight(stop.Stderr, "\n"))
	}
	assertServeOutputClean(t, stop)

	// Second disabled restart keeps the recent train row unchanged, retains
	// the unresolved Project=0 row, and does not duplicate logs or notices.
	roundsBeforeSecond := u22ScheduledRoundCount(t, f.logPath)
	proc = restartRestartServe(t, f, nil)
	session = testkit.Connect(t, baseURL, sessionKey)
	u22Wait(t, "second restart rows retained", func() bool {
		rows := u22ReadShelvedRows(t, readDB)
		if len(rows) != 2 {
			return false
		}
		trainRow, trainOK := u22FindShelvedRow(rows, "train", 901)
		missingRow, missingOK := u22FindShelvedRow(rows, "external", 999998)
		return trainOK && u22ShelvedEqual(trainRow, recentTrainBaseline) &&
			missingOK && missingRow.ProjectID == 0 && missingRow.Attempts == 3 &&
			strings.Contains(missingRow.LastError, "external change 999998")
	})
	u22WaitScheduledRounds(t, f.logPath, roundsBeforeSecond, 2)
	if got := u22NotificationCount(t, readDB, `number > ?`, baselineLastNumber); got != 1 {
		t.Errorf("new notifications after second disabled restart = %d, want 1", got)
	}
	currentAnomalies := u22ReconcileList(t, session, project)
	if len(currentAnomalies) != 1 || currentAnomalies[0].ID != anomaly.ID {
		t.Errorf("anomalies after second restart = %+v, want unchanged anomaly %d", currentAnomalies, anomaly.ID)
	}
	for _, tc := range []struct {
		msg   string
		count int
		match func(map[string]any) bool
	}{
		{"notify: restored shelved change", 1, func(record map[string]any) bool { return u22LogMatches(record, "ledger", updateSeq, 0, "") }},
		{"notify: dropped shelved change after 7 days", 1, func(record map[string]any) bool {
			return u22LogMatches(record, "train", 902, 0, "train expired failure")
		}},
		{"notify: dropped shelved change after 7 days", 1, func(record map[string]any) bool {
			return u22LogMatches(record, "external", 999999, 0, "") && u22LogErrorContains(record, "external change 999999")
		}},
	} {
		count, err := u22CountLogRecords(f.logPath, tc.msg, tc.match)
		if err != nil {
			t.Fatalf("read log after second restart: %v", err)
		}
		if count != tc.count {
			t.Errorf("log %q count after second restart = %d, want %d", tc.msg, count, tc.count)
		}
	}
	stop = proc.stop(t, syscall.SIGTERM)
	if stop.Code != 0 || stop.Signal != 0 {
		t.Fatalf("second disabled serve exited %s; stderr:\n%s", exitDescription(stop.Code, stop.Signal), strings.TrimRight(stop.Stderr, "\n"))
	}
	assertServeOutputClean(t, stop)

	// Expiring the project's train row while train is disabled drops it through
	// the unregistered-source expiry path and clears only its anomaly without a
	// new notification; the remaining Project=0 row stays retained and silent.
	writeDB, closeWrite = u22OpenWritable(t, f.dataDir)
	u22Exec(t, writeDB,
		`UPDATE notify_shelved SET first_failed_at = ?, last_failed_at = ? WHERE stream = 'train' AND seq = 901`,
		now.Add(-8*24*time.Hour), now.Add(-7*24*time.Hour-time.Hour))
	closeWrite()
	roundsBeforeThird := u22ScheduledRoundCount(t, f.logPath)
	proc = restartRestartServe(t, f, nil)
	session = testkit.Connect(t, baseURL, sessionKey)
	u22Wait(t, "only unresolved Project=0 row remains after project train expiry", func() bool {
		rows := u22ReadShelvedRows(t, readDB)
		if len(rows) != 1 {
			return false
		}
		row := rows[0]
		return row.ProjectID == 0 && row.Stream == "external" && row.Seq == 999998 &&
			row.Attempts == 4 && strings.Contains(row.LastError, "external change 999998")
	})
	u22Wait(t, "expired project train drop log", func() bool {
		count, err := u22CountLogRecords(f.logPath, "notify: dropped shelved change after 7 days", func(record map[string]any) bool {
			return u22LogMatches(record, "train", 901, projectID, "train recent failure")
		})
		return err == nil && count == 1
	})
	u22Wait(t, "project anomaly cleared after shelving rows removed", func() bool {
		return len(u22ReconcileList(t, session, project)) == 0
	})
	u22Wait(t, "old anomaly row marked cleared", func() bool {
		return queryInt(t, f.dataDir, `SELECT count(*) FROM anomalies WHERE id = ? AND cleared_at IS NOT NULL`, anomaly.ID) == 1
	})
	u22WaitScheduledRounds(t, f.logPath, roundsBeforeThird, 2)
	if got := u22NotificationCount(t, readDB, `number > ?`, baselineLastNumber); got != 1 {
		t.Errorf("new notifications after clearing shelving = %d, want 1", got)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM anomalies WHERE project_id = 0`); got != 0 {
		t.Errorf("anomalies for project zero after clearing = %d, want 0", got)
	}
	if got := queryInt(t, f.dataDir, `SELECT count(*) FROM anomalies WHERE cleared_at IS NULL AND project_id = ?`, projectID); got != 0 {
		t.Errorf("live anomalies after clearing = %d, want 0", got)
	}
	// The set of new notifications remains the single anomaly notice even
	// though the Project=0 row survives multiple restarts.
	u22WaitNotifications(t, session, baselineLastNumber, "stale notifications after clear", func(list testkit.NotificationList) bool {
		return len(list.Notifications) == 1 && list.Notifications[0].Number == notice.Number
	})
	if got := u22NotificationCount(t, readDB, ""); got != baselineNotificationCount+1 {
		t.Errorf("total notifications after clearing = %d, want %d", got, baselineNotificationCount+1)
	}
	for _, tc := range []struct {
		msg   string
		count int
		match func(map[string]any) bool
	}{
		{"notify: restored shelved change", 1, func(record map[string]any) bool { return u22LogMatches(record, "ledger", updateSeq, 0, "") }},
		{"notify: dropped shelved change after 7 days", 1, func(record map[string]any) bool {
			return u22LogMatches(record, "train", 902, 0, "train expired failure")
		}},
		{"notify: dropped shelved change after 7 days", 1, func(record map[string]any) bool {
			return u22LogMatches(record, "external", 999999, 0, "") && u22LogErrorContains(record, "external change 999999")
		}},
		{"notify: dropped shelved change after 7 days", 1, func(record map[string]any) bool {
			return u22LogMatches(record, "train", 901, projectID, "train recent failure")
		}},
		{"notify: dropped shelved change after 7 days", 0, func(record map[string]any) bool {
			return fmt.Sprint(record["stream"]) == "external" && fmt.Sprint(record["seq"]) == "999998"
		}},
	} {
		count, err := u22CountLogRecords(f.logPath, tc.msg, tc.match)
		if err != nil {
			t.Fatalf("read final log: %v", err)
		}
		if count != tc.count {
			t.Errorf("final log %q count = %d, want %d", tc.msg, count, tc.count)
		}
	}
	stop = proc.stop(t, syscall.SIGTERM)
	if stop.Code != 0 || stop.Signal != 0 {
		t.Fatalf("third disabled serve exited %s; stderr:\n%s", exitDescription(stop.Code, stop.Signal), strings.TrimRight(stop.Stderr, "\n"))
	}
	assertServeOutputClean(t, stop)
}

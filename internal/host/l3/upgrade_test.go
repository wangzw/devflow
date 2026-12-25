package l3

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vislake/speed/pkg/core"
	sqlite "github.com/vislake/speed/pkg/db/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/wangzw/devflow/internal/clock"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
)

const (
	upgradeProject              = "acme/widget"
	upgradeStaleNotificationNum = 61
	upgradeWaitTimeout          = 10 * time.Second
	upgradeWaitInterval         = 50 * time.Millisecond
	upgradeStartTimeout         = 30 * time.Second
	upgradeStopTimeout          = 10 * time.Second
)

type upgradeCreated struct {
	Items []struct {
		ID int64 `json:"id"`
	} `json:"items"`
}

type upgradeShow struct {
	Item struct {
		ID    int64   `json:"id"`
		Kind  string  `json:"kind"`
		Title string  `json:"title"`
		Issue *string `json:"issue"`
	} `json:"item"`
	Items  []json.RawMessage `json:"items"`
	Events []struct {
		ID    int64  `json:"id"`
		Event string `json:"event"`
		By    string `json:"by"`
	} `json:"events"`
}

type upgradeAnomaly struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type upgradeReconcileList struct {
	Anomalies []upgradeAnomaly `json:"anomalies"`
}

type upgradeNotificationList struct {
	testkit.NotificationList
	Wake               bool  `json:"wake"`
	ReportPeersAddress *bool `json:"report_peers_address"`
}

// TestUpgradeMigrationFailureResumes checks that a failed new migration leaves
// no content behind, reports its module and file, and resumes on the next start
// without redoing the earlier migration or losing ledger data.
func TestUpgradeMigrationFailureResumes(t *testing.T) {
	env := sandbox.Setup(t)
	f := newProcessFixture(t, withFakeGitHub())
	repo := env.Repo(upgradeProject)
	f.github.SetRepo(upgradeProject, fakegithub.Repo{Heads: repo.RemoteHeads})

	firstMigration := "CREATE TABLE upgrade_first (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO upgrade_first (id, note) VALUES (1, 'first');"
	brokenMigration := "CREATE TABLE upgrade_second (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO missing_upgrade_table (id) VALUES (1);"
	fixedMigration := "CREATE TABLE upgrade_second (id INTEGER PRIMARY KEY, note TEXT); INSERT INTO upgrade_second (id, note) VALUES (7, 'fixed');"
	files := map[string]string{"0001_first.sql": firstMigration}

	inst, err := startUpgradeInstance(t, f, files)
	if err != nil {
		t.Fatalf("first start with one migration: %v", err)
	}
	baseURL := "http://" + inst.Addr()
	registerProjectHTTP(t, baseURL, repo.Path())

	sessionKey := "upgrade-migration-session-key"
	session := testkit.Connect(t, baseURL, sessionKey)
	registerSession(t, session, upgradeProject, repo.Path(), "engineer-1")

	taskID, unitID := createItemsAndEvents(t, session)
	before := showItem(t, session, unitID)
	if len(before.Events) != 3 {
		t.Fatalf("unit %d has %d events before stop, want created, dispatched and started", unitID, len(before.Events))
	}
	if before.Item.Kind != "unit" || before.Item.Title != "Upgrade unit" {
		t.Fatalf("unit %d show item = %+v, want kind unit and title Upgrade unit", unitID, before.Item)
	}
	taskShow := showItem(t, session, taskID)
	if taskShow.Item.Kind != "task" || taskShow.Item.Title != "Upgrade task" {
		t.Fatalf("task %d show item = %+v, want kind task and title Upgrade task", taskID, taskShow.Item)
	}

	stopUpgradeInstance(t, inst)
	firstAppliedAt := queryString(t, f.dataDir, "SELECT applied_at FROM db_migrations WHERE module = ? AND file = ?", dbtest.MigrationsModule, "0001_first.sql")

	files["0002_broken.sql"] = brokenMigration
	_, err = startUpgradeInstance(t, f, files)
	var startErr *host.StartError
	if !errors.As(err, &startErr) {
		t.Fatalf("start with broken second migration error = %T %v, want *host.StartError", err, err)
	}
	if startErr.Kind != host.StartMigration {
		t.Fatalf("start with broken second migration kind = %q, want %q", startErr.Kind, host.StartMigration)
	}
	for _, want := range []string{dbtest.MigrationsModule, "0002_broken.sql"} {
		if !strings.Contains(startErr.Error(), want) {
			t.Errorf("start error %q does not contain %q", startErr.Error(), want)
		}
	}
	if got := queryInt(t, f.dataDir, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'upgrade_second'"); got != 0 {
		t.Errorf("table upgrade_second exists with count %d after failed migration, want it absent", got)
	}
	if got := queryInt(t, f.dataDir, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", dbtest.MigrationsModule, "0002_broken.sql"); got != 0 {
		t.Errorf("failed migration has %d db_migrations records, want 0", got)
	}
	if got := queryInt(t, f.dataDir, "SELECT count(*) FROM upgrade_first"); got != 1 {
		t.Errorf("upgrade_first has %d rows after failed migration, want 1", got)
	}

	files["0002_broken.sql"] = fixedMigration
	inst, err = startUpgradeInstance(t, f, files)
	if err != nil {
		t.Fatalf("start after fixing second migration: %v", err)
	}
	if got := queryString(t, f.dataDir, "SELECT applied_at FROM db_migrations WHERE module = ? AND file = ?", dbtest.MigrationsModule, "0001_first.sql"); got != firstAppliedAt {
		t.Errorf("first migration applied_at = %q after restart, want unchanged %q", got, firstAppliedAt)
	}
	if got := queryInt(t, f.dataDir, "SELECT count(*) FROM upgrade_first"); got != 1 {
		t.Errorf("upgrade_first has %d rows after fixed startup, want 1", got)
	}
	if got := queryInt(t, f.dataDir, "SELECT count(*) FROM upgrade_second WHERE id = 7 AND note = 'fixed'"); got != 1 {
		t.Errorf("upgrade_second has %d fixed rows, want 1", got)
	}
	if got := queryInt(t, f.dataDir, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", dbtest.MigrationsModule, "0002_broken.sql"); got != 1 {
		t.Errorf("fixed migration has %d db_migrations records, want 1", got)
	}

	afterSession := testkit.Connect(t, "http://"+inst.Addr(), sessionKey)
	after := showItem(t, afterSession, unitID)
	if after.Item.ID != before.Item.ID || after.Item.Title != before.Item.Title {
		t.Errorf("unit after restart = %+v, want %+v", after.Item, before.Item)
	}
	if after.Item.Issue != nil {
		t.Errorf("unit issue = %v, want none", *after.Item.Issue)
	}
	if len(after.Events) != len(before.Events) {
		t.Fatalf("unit event count after restart = %d, want %d", len(after.Events), len(before.Events))
	}
	for i := range before.Events {
		if after.Events[i].ID != before.Events[i].ID || after.Events[i].Event != before.Events[i].Event || after.Events[i].By != before.Events[i].By {
			t.Errorf("unit event %d after restart = %+v, want %+v", i, after.Events[i], before.Events[i])
		}
	}
	stopUpgradeInstance(t, inst)
}

// TestUpgradeCorruptDatabaseRebuildsLedger checks REQ-operations-029 with the
// real program: a corrupt middle page refuses startup without changing the
// database, and after moving the database and its sidecars the service starts
// with an empty ledger, resets notifications to 1, and lists an open issue as
// unrecorded.
func TestUpgradeCorruptDatabaseRebuildsLedger(t *testing.T) {
	env := sandbox.Setup(t)
	f := newProcessFixture(t, withFakeGitHub(), withProcessConfig(func(c *processConfig) {
		c.PollInterval = 200 * time.Millisecond
		c.ReconcileInterval = 200 * time.Millisecond
		c.ReconcileGrace = time.Second
	}))
	repo := env.Repo(upgradeProject)
	f.github.SetRepo(upgradeProject, fakegithub.Repo{Heads: repo.RemoteHeads})
	f.github.SetIssue(upgradeProject, fakegithub.Issue{Number: 1, Title: "Open issue", State: "open"})

	dbPath := filepath.Join(f.dataDir, "state.db")
	sessionKey := "upgrade-corruption-session-key"

	first := f.startServeReady(t)
	addProject := f.run(t, "project", "add", repo.Path(), "--config", f.configPath)
	if addProject.Code != 0 {
		t.Fatalf("project add exit = %s, want 0; stderr:\n%s", exitDescription(addProject.Code, addProject.Signal), strings.TrimRight(addProject.Stderr, "\n"))
	}
	if !strings.Contains(addProject.Stdout, upgradeProject) || !strings.Contains(addProject.Stdout, "main") {
		t.Errorf("project add output = %q, want project name and target branch main", addProject.Stdout)
	}
	session := testkit.Connect(t, "http://"+f.address, sessionKey)
	registerSession(t, session, upgradeProject, repo.Path(), "engineer-1")

	var created upgradeCreated
	session.Do(t, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "task", "title": "Before corruption", "issue": 1}},
	}, &created)
	if len(created.Items) != 1 {
		t.Fatalf("ledger.create before corruption returned %d items, want 1", len(created.Items))
	}
	oldTaskID := created.Items[0].ID

	stopRes := first.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("stopping first service = %s, want exit code 0; stderr:\n%s", exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)

	corruptMiddlePage(t, dbPath)
	corruptSnapshot := snapshotDurableFiles(t, dbPath)

	failed := f.startServe(t)
	failedRes := failed.waitReady(t, f.readyURL())
	if !failedRes.Exited {
		t.Fatalf("devflow serve with corrupt database stayed up: %+v", failedRes)
	}
	if failedRes.ExitCode != 1 || failedRes.ExitSignal != 0 {
		t.Errorf("devflow serve with corrupt database exit = %s, want exit code 1", exitDescription(failedRes.ExitCode, failedRes.ExitSignal))
	}
	for _, want := range []string{dbPath, "state.db-wal", "state.db-shm", "Move", "empty ledger"} {
		if !strings.Contains(failedRes.Stderr, want) {
			t.Errorf("corrupt startup stderr %q does not contain %q", failedRes.Stderr, want)
		}
	}
	assertSnapshotUnchanged(t, dbPath, corruptSnapshot, "after failed startup on corrupt database")

	backupDir := filepath.Join(f.dir, "corrupt-backup")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatalf("create backup directory %s: %v", backupDir, err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := dbPath + suffix
		if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			t.Fatalf("stat %s: %v", src, err)
		}
		dst := filepath.Join(backupDir, filepath.Base(src))
		if err := os.Rename(src, dst); err != nil {
			t.Fatalf("move %s to %s: %v", src, dst, err)
		}
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database %s still exists after moving it away: %v", dbPath, err)
	}

	second := f.startServeReady(t)
	notRegistered := session.Call("notify.events", nil)
	if notRegistered.Err != nil {
		t.Fatalf("notify.events on rebuilt ledger failed: %v", notRegistered.Err)
	}
	if notRegistered.Status != http.StatusUnauthorized || notRegistered.Code != "not-registered" {
		t.Errorf("notify.events before re-registering name = HTTP %d code %q, want 401 not-registered; body %s",
			notRegistered.Status, notRegistered.Code, notRegistered.Body)
	}

	addProject = f.run(t, "project", "add", repo.Path(), "--config", f.configPath)
	if addProject.Code != 0 {
		t.Fatalf("project add after rebuild exit = %s, want 0; stderr:\n%s", exitDescription(addProject.Code, addProject.Signal), strings.TrimRight(addProject.Stderr, "\n"))
	}
	registerSession(t, session, upgradeProject, repo.Path(), "engineer-1")

	var emptyShow upgradeShow
	session.Do(t, "ledger.show", map[string]any{}, &emptyShow)
	if len(emptyShow.Items) != 0 {
		t.Errorf("rebuilt ledger has %d open items, want 0", len(emptyShow.Items))
	}
	if got := session.Call("ledger.show", map[string]any{"item": strconv.FormatInt(oldTaskID, 10)}); got.Err != nil {
		t.Fatalf("ledger.show on old item after rebuild: %v", got.Err)
	} else if got.Status != http.StatusNotFound {
		t.Errorf("ledger.show on old item %d after rebuild = HTTP %d, want 404; body %s", oldTaskID, got.Status, got.Body)
	}

	// The open issue anomaly is project-wide, so the project needs an owned item
	// for the anomaly notification to have a recipient.
	var ownerTask upgradeCreated
	session.Do(t, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "task", "title": "Owner after rebuild"}},
	}, &ownerTask)
	if len(ownerTask.Items) != 1 {
		t.Fatalf("ledger.create after rebuild returned %d items, want 1", len(ownerTask.Items))
	}

	var anomaly upgradeAnomaly
	waitUntil(t, upgradeWaitTimeout, upgradeWaitInterval, "open issue to become an unrecorded anomaly", func() bool {
		list := callReconcileList(t, session)
		for _, candidate := range list.Anomalies {
			if candidate.Kind == "issue-unrecorded" {
				anomaly = candidate
				return true
			}
		}
		return false
	})
	if !strings.Contains(anomaly.Text, "acme/widget#1") {
		t.Errorf("issue-unrecorded anomaly text = %q, want it to mention acme/widget#1", anomaly.Text)
	}

	var notifications upgradeNotificationList
	waitUntil(t, upgradeWaitTimeout, upgradeWaitInterval, "notification number 1 for the anomaly", func() bool {
		res := session.Call("notify.events", map[string]any{"after": upgradeStaleNotificationNum})
		if res.Err != nil {
			return false
		}
		if res.Status != http.StatusOK {
			t.Fatalf("notify.events after rebuild = HTTP %d code %q; body %s", res.Status, res.Code, res.Body)
		}
		var list upgradeNotificationList
		res.Decode(t, &list)
		if len(list.Notifications) == 1 && list.Notifications[0].Number == 1 {
			notifications = list
			return true
		}
		return false
	})
	firstNotice := notifications.Notifications[0]
	if firstNotice.Event != "anomaly" {
		t.Errorf("notification 1 event = %q, want anomaly", firstNotice.Event)
	}
	if !containsInt64(firstNotice.Anomalies, anomaly.ID) {
		t.Errorf("notification 1 anomalies = %v, want to contain anomaly %d", firstNotice.Anomalies, anomaly.ID)
	}
	if !containsString(firstNotice.Recipients, "engineer-1") {
		t.Errorf("notification 1 recipients = %v, want engineer-1", firstNotice.Recipients)
	}
	if notifications.Last != 1 {
		t.Errorf("notification list last = %d, want 1", notifications.Last)
	}

	stopRes = second.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("stopping rebuilt service = %s, want exit code 0; stderr:\n%s", exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)
}

// TestUpgradeUnknownMigrationRejected checks that a migration record the
// program does not know refuses startup with exit code 1, tells the user to
// start the newer version, and leaves the database unchanged.
func TestUpgradeUnknownMigrationRejected(t *testing.T) {
	t.Parallel()

	f := newProcessFixture(t)
	first := f.startServeReady(t)
	stopRes := first.stop(t, syscall.SIGTERM)
	if stopRes.Code != 0 || stopRes.Signal != 0 {
		t.Fatalf("stopping first service = %s, want exit code 0; stderr:\n%s", exitDescription(stopRes.Code, stopRes.Signal), strings.TrimRight(stopRes.Stderr, "\n"))
	}
	assertServeOutputClean(t, stopRes)

	dbPath := filepath.Join(f.dataDir, "state.db")
	const unknownModule = "future-module"
	const unknownFile = "0007_future.sql"
	insertMigrationRecord(t, dbPath, unknownModule, unknownFile)
	before := snapshotDurableFiles(t, dbPath)

	rejected := f.startServe(t)
	res := rejected.waitReady(t, f.readyURL())
	if !res.Exited {
		t.Fatalf("devflow serve with unknown migration stayed up: %+v", res)
	}
	if res.ExitCode != 1 || res.ExitSignal != 0 {
		t.Errorf("devflow serve with unknown migration exit = %s, want exit code 1", exitDescription(res.ExitCode, res.ExitSignal))
	}
	for _, want := range []string{dbPath, unknownModule, unknownFile, "newer version"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("unknown migration stderr %q does not contain %q", res.Stderr, want)
		}
	}
	assertSnapshotUnchanged(t, dbPath, before, "after rejected unknown migration")
	if got := queryInt(t, f.dataDir, "SELECT count(*) FROM db_migrations WHERE module = ? AND file = ?", unknownModule, unknownFile); got != 1 {
		t.Errorf("unknown migration record count after rejected startup = %d, want 1", got)
	}
}

func startUpgradeInstance(t *testing.T, f *processFixture, files map[string]string) (*host.Instance, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), upgradeStartTimeout)
	defer cancel()
	clk := clock.Real()
	var diagnostics bytes.Buffer
	inst, err := host.Start(ctx, host.StartOptions{
		DataDir: f.dataDir,
		Load: func() (host.Config, error) {
			cfg, err := host.LoadConfig(f.configPath)
			if err != nil {
				return cfg, err
			}
			cfg.Address = "127.0.0.1:0"
			return cfg, nil
		},
		Clock:             clk,
		ConfigDiagnostics: &diagnostics,
		Modules: func(c host.Config) []core.Module {
			modules := host.DefaultModules(c, clk)
			return append(modules, dbtest.Migrations(t, files), core.Module{
				Name:      "l3-slow-statement-defaults",
				Resources: []any{dbtest.SlowStatementDefaults()},
			})
		},
	})
	for _, line := range strings.Split(diagnostics.String(), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), upgradeStopTimeout)
		defer stopCancel()
		if stopErr := inst.Stop(stopCtx); stopErr != nil {
			inst.Kill()
			t.Errorf("stopping in-process service during cleanup: %v", stopErr)
		}
	})
	return inst, nil
}

func stopUpgradeInstance(t *testing.T, inst *host.Instance) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), upgradeStopTimeout)
	defer cancel()
	if err := inst.Stop(ctx); err != nil {
		t.Fatalf("stopping in-process service: %v", err)
	}
}

func registerProjectHTTP(t *testing.T, baseURL, path string) {
	t.Helper()
	payload, err := json.Marshal(struct {
		Path string `json:"path"`
	}{Path: path})
	if err != nil {
		t.Fatalf("encode project registration body: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/projects", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build project registration request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("register project %s: %v", path, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read project registration response: %v", readErr)
	}
	if closeErr != nil {
		t.Errorf("close project registration response: %v", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register project %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
}

func registerSession(t *testing.T, session *testkit.FakeSession, project, repoPath, name string) {
	t.Helper()
	args := map[string]any{"name": name, "takeover": true}
	if project != "" {
		args["project"] = project
		args["directory"] = repoPath
	}
	session.Do(t, "session.register", args, nil)
}

func createItemsAndEvents(t *testing.T, session *testkit.FakeSession) (taskID, unitID int64) {
	t.Helper()
	var tasks upgradeCreated
	session.Do(t, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "task", "title": "Upgrade task", "issue": 1}},
	}, &tasks)
	if len(tasks.Items) != 1 || tasks.Items[0].ID == 0 {
		t.Fatalf("ledger.create task returned %+v, want one item with ID", tasks.Items)
	}
	taskID = tasks.Items[0].ID

	var units upgradeCreated
	session.Do(t, "ledger.create", map[string]any{
		"items": []map[string]any{{"kind": "unit", "title": "Upgrade unit", "parent": strconv.FormatInt(taskID, 10)}},
	}, &units)
	if len(units.Items) != 1 || units.Items[0].ID == 0 {
		t.Fatalf("ledger.create unit returned %+v, want one item with ID", units.Items)
	}
	unitID = units.Items[0].ID

	session.Do(t, "ledger.record", map[string]any{
		"items":    []string{strconv.FormatInt(unitID, 10)},
		"event":    "dispatched",
		"assignee": "engineer-1",
	}, nil)
	session.Do(t, "ledger.record", map[string]any{
		"items": []string{strconv.FormatInt(unitID, 10)},
		"event": "started",
	}, nil)
	return taskID, unitID
}

func showItem(t *testing.T, session *testkit.FakeSession, id int64) upgradeShow {
	t.Helper()
	var out upgradeShow
	session.Do(t, "ledger.show", map[string]any{"item": strconv.FormatInt(id, 10)}, &out)
	return out
}

func callReconcileList(t *testing.T, session *testkit.FakeSession) upgradeReconcileList {
	t.Helper()
	res := session.Call("reconcile.list", map[string]any{})
	if res.Err != nil {
		t.Fatalf("reconcile.list failed: %v", res.Err)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("reconcile.list returned HTTP %d code %q; body %s", res.Status, res.Code, res.Body)
	}
	var list upgradeReconcileList
	res.Decode(t, &list)
	return list
}

func waitUntil(t *testing.T, timeout, interval time.Duration, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if ready() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out after %s waiting for %s", timeout, what)
		}
		timer := time.NewTimer(interval)
		<-timer.C
	}
}

func corruptMiddlePage(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read database %s: %v", path, err)
	}
	if len(data) < 18 {
		t.Fatalf("database %s is %d bytes, too small to hold a header", path, len(data))
	}
	pageSize := int(binary.BigEndian.Uint16(data[16:18]))
	if pageSize == 1 {
		pageSize = 65536
	}
	if pageSize < 512 {
		t.Fatalf("database %s reports invalid page size %d", path, pageSize)
	}
	if len(data) <= 3*pageSize {
		t.Fatalf("database %s is %d bytes, need more than three %d-byte pages to corrupt a middle page", path, len(data), pageSize)
	}
	page := make([]byte, pageSize)
	for i := range page {
		page[i] = byte(i*7 + 3)
	}
	copy(data[2*pageSize:3*pageSize], page)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write corrupt middle page to %s: %v", path, err)
	}
}

type durableFileState struct {
	exists bool
	data   []byte
}

type durableSnapshot struct {
	files map[string]durableFileState
}

func durableFilePaths(dbPath string) []string {
	return []string{dbPath, dbPath + "-wal", dbPath + "-shm"}
}

func snapshotDurableFiles(t *testing.T, dbPath string) durableSnapshot {
	t.Helper()
	out := durableSnapshot{files: make(map[string]durableFileState, 3)}
	for _, path := range durableFilePaths(dbPath) {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			out.files[path] = durableFileState{}
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		out.files[path] = durableFileState{exists: true, data: data}
	}
	return out
}

func compareDurableSnapshots(dbPath string, before, after durableSnapshot) []string {
	var problems []string
	for _, path := range durableFilePaths(dbPath) {
		want := before.files[path]
		got := after.files[path]
		switch {
		case want.exists && !got.exists:
			problems = append(problems, fmt.Sprintf("%s was removed", path))
		case !want.exists && got.exists:
			problems = append(problems, fmt.Sprintf("%s appeared on disk (%d bytes)", path, len(got.data)))
		case want.exists && got.exists && !bytes.Equal(want.data, got.data):
			problems = append(problems, fmt.Sprintf("%s changed on disk", path))
		}
	}
	return problems
}

func assertSnapshotUnchanged(t *testing.T, dbPath string, before durableSnapshot, when string) {
	t.Helper()
	after := snapshotDurableFiles(t, dbPath)
	for _, problem := range compareDurableSnapshots(dbPath, before, after) {
		t.Errorf("%s: %s", when, problem)
	}
}

// TestUpgradeDurableSnapshotComparison checks that the durable snapshot comparison detects added, removed and changed files.
func TestUpgradeDurableSnapshotComparison(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	if err := os.WriteFile(dbPath, []byte("database"), 0o600); err != nil {
		t.Fatalf("write %s: %v", dbPath, err)
	}
	before := snapshotDurableFiles(t, dbPath)
	if problems := compareDurableSnapshots(dbPath, before, snapshotDurableFiles(t, dbPath)); len(problems) != 0 {
		t.Fatalf("unchanged snapshot reported problems: %v", problems)
	}

	walPath := dbPath + "-wal"
	if err := os.WriteFile(walPath, []byte("frame"), 0o600); err != nil {
		t.Fatalf("write %s: %v", walPath, err)
	}
	problems := compareDurableSnapshots(dbPath, before, snapshotDurableFiles(t, dbPath))
	if joined := strings.Join(problems, "\n"); !strings.Contains(joined, "state.db-wal") || !strings.Contains(joined, "appeared") {
		t.Errorf("added WAL file problems = %v, want it reported as appeared", problems)
	}

	withWAL := snapshotDurableFiles(t, dbPath)
	if err := os.WriteFile(walPath, []byte("other"), 0o600); err != nil {
		t.Fatalf("rewrite %s: %v", walPath, err)
	}
	problems = compareDurableSnapshots(dbPath, withWAL, snapshotDurableFiles(t, dbPath))
	if joined := strings.Join(problems, "\n"); !strings.Contains(joined, "state.db-wal") || !strings.Contains(joined, "changed") {
		t.Errorf("changed WAL file problems = %v, want it reported as changed", problems)
	}

	if err := os.Remove(dbPath); err != nil {
		t.Fatalf("remove %s: %v", dbPath, err)
	}
	problems = compareDurableSnapshots(dbPath, before, snapshotDurableFiles(t, dbPath))
	if joined := strings.Join(problems, "\n"); !strings.Contains(joined, "state.db") || !strings.Contains(joined, "removed") {
		t.Errorf("removed database problems = %v, want it reported as removed", problems)
	}
}

func readOnlyDSN(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String() + "?mode=ro&_pragma=busy_timeout(5000)&_timezone=UTC"
}

func openReadOnlyDB(t *testing.T, dbPath string) (*gorm.DB, func()) {
	t.Helper()
	handle, err := gorm.Open(sqlite.Dialector(readOnlyDSN(dbPath)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open database %s read-only: %v", dbPath, err)
	}
	pool, err := handle.DB()
	if err != nil {
		t.Fatalf("get database pool for %s: %v", dbPath, err)
	}
	return handle, func() {
		if err := pool.Close(); err != nil {
			t.Errorf("close database %s: %v", dbPath, err)
		}
	}
}

func queryInt(t *testing.T, dataDir, query string, args ...any) int {
	t.Helper()
	dbPath := filepath.Join(dataDir, "state.db")
	db, closeDB := openReadOnlyDB(t, dbPath)
	defer closeDB()
	var value int
	if err := db.Raw(query, args...).Scan(&value).Error; err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func queryString(t *testing.T, dataDir, query string, args ...any) string {
	t.Helper()
	dbPath := filepath.Join(dataDir, "state.db")
	db, closeDB := openReadOnlyDB(t, dbPath)
	defer closeDB()
	var value string
	if err := db.Raw(query, args...).Scan(&value).Error; err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return value
}

func insertMigrationRecord(t *testing.T, dbPath, module, file string) {
	t.Helper()
	handle, err := gorm.Open(sqlite.Dialector(dbtx.DSN(dbPath)), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open database %s: %v", dbPath, err)
	}
	pool, err := handle.DB()
	if err != nil {
		t.Fatalf("get database pool for %s: %v", dbPath, err)
	}
	defer func() {
		if err := pool.Close(); err != nil {
			t.Errorf("close database %s: %v", dbPath, err)
		}
	}()
	if err := handle.Exec(
		"INSERT INTO db_migrations (module, file, applied_at) VALUES (?, ?, ?)",
		module, file, time.Now().UTC(),
	).Error; err != nil {
		t.Fatalf("insert migration record (%s, %s): %v", module, file, err)
	}
}

func containsInt64(values []int64, target int64) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

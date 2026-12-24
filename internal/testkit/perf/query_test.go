//go:build perf

package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	queryLimit           = 200 * time.Millisecond
	responseLimit        = 1 << 20
	growthAnomalies      = 300
	growthTargetCommits  = 5000
	growthFastImportFile = "perf-target.txt"

	fullProjects                = 4
	fullSessions                = 10
	fullOpenFirst               = 300
	fullOpenOther               = 100
	fullTaskCount               = 401
	fullEndedTasks              = 371
	fullCompletedTaskEvents     = 371
	fullTotalEventRows          = 100_950
	fullDeletedEvents           = 950
	fullBookUnitMinEvents       = 200
	fullBookTaskUnits           = 6
	fullNotificationsPerSession = 300
	queryNotificationRetention  = 30 * 24 * time.Hour
)

// TestQueries measures the query tools through FakeSession on a full ledger
// and logs three data-growth timings without upper limits: a baseline reconcile
// check, reconcile.list with three hundred anomalies, and one reconcile check
// with five thousand target commits.
func TestQueries(t *testing.T) {
	t.Logf("perf: machine: %d CPUs, %s/%s", runtime.NumCPU(), runtime.GOOS, runtime.GOARCH)
	book := sharedFullBook(t)
	checkFullBook(t, book)
	largest := book.Projects[0]
	session := book.Sessions[0]

	t.Run("ledger.show project", func(t *testing.T) {
		args := map[string]any{"project": largest}
		res := session.Call("ledger.show", args)
		requireQueryOK(t, "ledger.show project", res)
		if len(res.Body) > responseLimit {
			t.Fatalf("perf: ledger.show project response is %d bytes, over 1 MiB", len(res.Body))
		}
		var body map[string]json.RawMessage
		res.Decode(t, &body)
		t.Logf("perf: ledger.show project response: %d bytes", len(res.Body))
		Measure(t, "ledger.show project", queryLimit, queryCall(session, "ledger.show", args))
	})

	for _, item := range []struct {
		label string
		ref   string
	}{
		{label: "unit", ref: book.Unit},
		{label: "task", ref: book.Task},
	} {
		t.Run("ledger.show item "+item.label, func(t *testing.T) {
			args := map[string]any{"item": item.ref, "project": largest}
			res := session.Call("ledger.show", args)
			requireQueryOK(t, "ledger.show item "+item.label, res)
			if len(res.Body) > responseLimit {
				t.Fatalf("perf: ledger.show item %s response is %d bytes, over 1 MiB", item.label, len(res.Body))
			}
			var body map[string]json.RawMessage
			res.Decode(t, &body)
			t.Logf("perf: ledger.show item %s response: %d bytes", item.label, len(res.Body))
			Measure(t, "ledger.show item "+item.label, queryLimit, queryCall(session, "ledger.show", args))
		})
	}

	t.Run("reconcile.list project", func(t *testing.T) {
		args := map[string]any{"project": largest}
		res := session.Call("reconcile.list", args)
		requireQueryOK(t, "reconcile.list project", res)
		var body struct {
			Anomalies []struct {
				Kind string `json:"kind"`
			} `json:"anomalies"`
		}
		res.Decode(t, &body)
		previousMismatch := 0
		for _, anomaly := range body.Anomalies {
			if anomaly.Kind == "previous-mismatch" {
				previousMismatch++
			}
		}
		if len(body.Anomalies) == 0 || previousMismatch == 0 {
			t.Fatalf("perf: reconcile.list project returned %d anomalies and %d previous-mismatch, want shipped rules baseline anomalies",
				len(body.Anomalies), previousMismatch)
		}
		t.Logf("perf: reconcile.list project returned %d anomalies, %d previous-mismatch", len(body.Anomalies), previousMismatch)
		Measure(t, "reconcile.list project", queryLimit, queryCall(session, "reconcile.list", args))
	})

	t.Run("reconcile.list item", func(t *testing.T) {
		args := map[string]any{"item": book.Unit, "project": largest}
		res := session.Call("reconcile.list", args)
		requireQueryOK(t, "reconcile.list item", res)
		var body struct {
			Anomalies []json.RawMessage `json:"anomalies"`
		}
		res.Decode(t, &body)
		t.Logf("perf: reconcile.list item returned %d anomalies", len(body.Anomalies))
		Measure(t, "reconcile.list item", queryLimit, queryCall(session, "reconcile.list", args))
	})

	t.Run("notify.events backlog", func(t *testing.T) {
		args := map[string]any{"after": int64(0)}
		res := session.Call("notify.events", args)
		requireQueryOK(t, "notify.events backlog", res)
		var page struct {
			Notifications []json.RawMessage `json:"notifications"`
			More          bool              `json:"more"`
		}
		res.Decode(t, &page)
		if len(page.Notifications) == 0 || !page.More {
			t.Fatalf("perf: notify.events after 0 returned %d notifications and more=%v, want a backlog over one page",
				len(page.Notifications), page.More)
		}
		t.Logf("perf: notify.events backlog page returned %d notifications, more=%v", len(page.Notifications), page.More)
		Measure(t, "notify.events backlog", queryLimit, queryCall(session, "notify.events", args))
	})

	t.Run("notify.events idle", func(t *testing.T) {
		after := highestNotificationNumber(t, session)
		args := map[string]any{"after": after}
		res := session.Call("notify.events", args)
		requireQueryOK(t, "notify.events idle", res)
		var page struct {
			Notifications []json.RawMessage `json:"notifications"`
			More          bool              `json:"more"`
			Reset         bool              `json:"reset"`
		}
		res.Decode(t, &page)
		if page.Reset {
			t.Fatalf("perf: notify.events after %d reset, want an adopted idle query", after)
		}
		if len(page.Notifications) != 0 || page.More {
			t.Fatalf("perf: notify.events after %d returned %d notifications and more=%v, want an empty list",
				after, len(page.Notifications), page.More)
		}
		t.Logf("perf: notify.events idle after %d returned an empty list", after)
		Measure(t, "notify.events idle", queryLimit, queryCall(session, "notify.events", args))
	})

	prepareGrowthLedger(t, book)

	t.Run("record-only reconcile.list with 300 anomalies", func(t *testing.T) {
		args := map[string]any{"project": largest}
		res := session.Call("reconcile.list", args)
		requireQueryOK(t, "reconcile.list growth", res)
		var body struct {
			Anomalies []struct {
				Item *struct {
					ID int64 `json:"id"`
				} `json:"item"`
			} `json:"anomalies"`
		}
		res.Decode(t, &body)
		items := make(map[int64]bool, len(body.Anomalies))
		for _, anomaly := range body.Anomalies {
			if anomaly.Item != nil {
				items[anomaly.Item.ID] = true
			}
		}
		if len(items) < growthAnomalies {
			t.Fatalf("perf: reconcile.list returned %d anomalies on %d distinct items, want at least %d distinct items",
				len(body.Anomalies), len(items), growthAnomalies)
		}
		start := time.Now()
		res = session.Call("reconcile.list", args)
		elapsed := time.Since(start)
		requireQueryOK(t, "reconcile.list growth", res)
		t.Logf("perf: record-only reconcile.list with %d anomalies on %d distinct items: %s",
			len(body.Anomalies), len(items), elapsed)
	})

	t.Run("record-only reconcile check with 5000 target commits", func(t *testing.T) {
		repo := book.H.Repo(largest)
		createTargetCommits(t, repo, growthTargetCommits)

		tx := book.H.DB()
		ext := testkit.Resolve[external.Service](book.H)
		project, err := ext.Find(tx, largest)
		if err != nil {
			t.Fatalf("perf: finding project %q: %v", largest, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		if err := ext.Refresh(ctx, project.ID); err != nil {
			cancel()
			t.Fatalf("perf: refreshing project %q: %v", largest, err)
		}
		cancel()
		book.H.Settle()
		commits, err := ext.TargetCommits(tx, project.ID)
		if err != nil {
			t.Fatalf("perf: reading target commits: %v", err)
		}
		if len(commits) != growthTargetCommits {
			t.Fatalf("perf: project has %d target commits after observation, want %d", len(commits), growthTargetCommits)
		}

		projects, err := ext.List(tx)
		if err != nil {
			t.Fatalf("perf: listing projects: %v", err)
		}
		readAtBefore := snapshotExternalReads(t, ext, tx, projects)
		var targetRowsBefore int64
		if err := tx.Raw(`SELECT COUNT(*) FROM anomalies WHERE project_id = ? AND kind = ? AND cleared_at IS NULL`,
			int64(project.ID), "target-commit-unrecorded").Scan(&targetRowsBefore).Error; err != nil {
			t.Fatalf("perf: counting target-commit anomalies before check: %v", err)
		}
		if targetRowsBefore != 0 {
			t.Fatalf("perf: found %d pre-existing target-commit-unrecorded rows, want 0", targetRowsBefore)
		}
		logOffset := serviceLogSize(t, book)

		start := time.Now()
		book.H.Clock().Advance(10 * time.Minute)
		book.H.Settle()
		elapsed := time.Since(start)

		var targetRows int64
		if err := tx.Raw(`SELECT COUNT(*) FROM anomalies WHERE project_id = ? AND kind = ? AND cleared_at IS NULL`,
			int64(project.ID), "target-commit-unrecorded").Scan(&targetRows).Error; err != nil {
			t.Fatalf("perf: counting target-commit anomalies after check: %v", err)
		}
		if targetRows != growthTargetCommits {
			t.Fatalf("perf: reconcile wrote %d target-commit-unrecorded rows for %d target commits",
				targetRows, growthTargetCommits)
		}
		readAtAfter := snapshotExternalReads(t, ext, tx, projects)
		for id, before := range readAtBefore {
			for source, at := range before {
				if !readAtAfter[id][source].Equal(at) {
					t.Fatalf("perf: external source %s of project %d was re-read at %s during the reconcile window, want %s",
						source, id, readAtAfter[id][source], at)
				}
			}
		}
		scheduledRounds := 0
		for _, line := range serviceLogSince(t, book, logOffset) {
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("perf: decoding service log line %q: %v", line, err)
			}
			msg, _ := entry["msg"].(string)
			module, _ := entry["module"].(string)
			if msg == "observation round" {
				t.Fatalf("perf: external observation ran during the reconcile window: %s", line)
			}
			if msg == "worker: run failed" {
				t.Fatalf("perf: background worker failed during the reconcile window: %s", line)
			}
			if module == "reconcile" && msg == "reconcile: scheduled round finished" {
				scheduledRounds++
				if _, failed := entry["error"]; failed {
					t.Fatalf("perf: reconcile scheduled round failed: %s", line)
				}
			}
		}
		if scheduledRounds != 1 {
			t.Fatalf("perf: reconcile scheduled rounds in the window = %d, want 1", scheduledRounds)
		}
		t.Logf("perf: record-only reconcile check with %d target commits: %s (%d anomaly rows)",
			len(commits), elapsed, targetRows)
	})
}

func requireQueryOK(t *testing.T, name string, res testkit.Result) {
	t.Helper()
	if res.Err != nil {
		t.Fatalf("perf: %s: %v", name, res.Err)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("perf: %s: status %d, code %q, body %s", name, res.Status, res.Code, res.Body)
	}
}

func queryCall(session *testkit.FakeSession, tool string, args any) func() error {
	return func() error {
		res := session.Call(tool, args)
		if res.Err != nil {
			return res.Err
		}
		if res.Status != http.StatusOK {
			return fmt.Errorf("status %d, code %q, body %s", res.Status, res.Code, res.Body)
		}
		return nil
	}
}

func highestNotificationNumber(t *testing.T, session *testkit.FakeSession) int64 {
	t.Helper()
	var highest int64
	after := int64(0)
	for {
		res := session.Call("notify.events", map[string]any{"after": after})
		requireQueryOK(t, "notify.events pagination", res)
		var page struct {
			Notifications []json.RawMessage `json:"notifications"`
			Last          int64             `json:"last"`
			More          bool              `json:"more"`
		}
		res.Decode(t, &page)
		if len(page.Notifications) == 0 {
			break
		}
		if page.Last > highest {
			highest = page.Last
		}
		if !page.More {
			break
		}
		if page.Last <= after {
			t.Fatalf("perf: notify.events pagination did not advance past %d", after)
		}
		after = page.Last
	}
	if highest == 0 {
		t.Fatal("perf: no notifications found in the built ledger")
	}
	return highest
}

type growthUpdateArgs struct {
	Item  string `json:"item"`
	Issue *int   `json:"issue"`
}

func prepareGrowthLedger(t *testing.T, book *Book) {
	t.Helper()
	largest := book.Projects[0]
	session := book.Sessions[0]

	ext := testkit.Resolve[external.Service](book.H)
	project, err := ext.Find(book.H.DB(), largest)
	if err != nil {
		t.Fatalf("perf: finding project %q: %v", largest, err)
	}
	led := testkit.Resolve[ledger.Service](book.H)
	ended := true
	units, err := led.List(book.H.DB(), ledger.Filter{
		Project: project.ID,
		Kinds:   []ledger.Kind{ledger.KindUnit},
		Ended:   &ended,
	})
	if err != nil {
		t.Fatalf("perf: listing ended units of %q: %v", largest, err)
	}
	var selected []int64
	for _, unit := range units {
		if len(selected) == growthAnomalies {
			break
		}
		deps, depsErr := led.Dependencies(book.H.DB(), unit.ID)
		if depsErr != nil {
			t.Fatalf("perf: loading dependencies of item %d: %v", unit.ID, depsErr)
		}
		if len(deps) != 0 {
			continue
		}
		events, eventsErr := led.Events(book.H.DB(), unit.ID)
		if eventsErr != nil {
			t.Fatalf("perf: loading events of item %d: %v", unit.ID, eventsErr)
		}
		if len(events) >= 10 && len(events) <= 30 {
			selected = append(selected, int64(unit.ID))
		}
	}
	if len(selected) != growthAnomalies {
		t.Fatalf("perf: found %d ended units without dependencies and with ten to thirty events, want %d",
			len(selected), growthAnomalies)
	}
	for i, id := range selected {
		issue := i + 1
		session.Do(t, "ledger.update", growthUpdateArgs{
			Item:  strconv.FormatInt(id, 10),
			Issue: &issue,
		}, nil)
		book.H.GitHub().SetIssue(largest, fakegithub.Issue{
			Number: issue,
			Title:  fmt.Sprintf("perf anomaly issue %d", issue),
			State:  "open",
		})
	}
	book.H.Settle()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	if err := ext.Refresh(ctx, project.ID); err != nil {
		cancel()
		t.Fatalf("perf: refreshing project %q: %v", largest, err)
	}
	cancel()
	book.H.Settle()

	book.H.Restart(testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 10 * time.Minute
	}))
	book.H.Settle()
	// Advance past the twenty-minute grace without recording an idle gap.
	start := time.Now()
	book.H.Clock().Advance(21 * time.Minute)
	book.H.Settle()
	t.Logf("perf: record-only reconcile check with 0 target commits and %d anomalies: %s",
		growthAnomalies, time.Since(start))
}

func checkFullBook(t *testing.T, book *Book) {
	t.Helper()
	if len(book.Projects) != fullProjects {
		t.Fatalf("perf: Book.Projects has %d entries, want %d", len(book.Projects), fullProjects)
	}
	if len(book.Sessions) != fullSessions {
		t.Fatalf("perf: Book.Sessions has %d entries, want %d", len(book.Sessions), fullSessions)
	}
	tx := book.H.DB()
	led := testkit.Resolve[ledger.Service](book.H)
	ext := testkit.Resolve[external.Service](book.H)
	sessions := testkit.Resolve[session.Service](book.H)
	projects, err := ext.List(tx)
	if err != nil {
		t.Fatalf("perf: listing projects: %v", err)
	}
	if len(projects) != fullProjects {
		t.Fatalf("perf: registered projects = %d, want %d", len(projects), fullProjects)
	}
	projectIDs := make(map[string]external.ProjectID, len(projects))
	for _, project := range projects {
		projectIDs[project.Name] = project.ID
	}
	for i, name := range book.Projects {
		if _, ok := projectIDs[name]; !ok {
			t.Fatalf("perf: project %q is not registered", name)
		}
		for j := 0; j < i; j++ {
			if book.Projects[j] == name {
				t.Fatalf("perf: duplicate project name %q", name)
			}
		}
	}
	open := false
	openItems, err := led.List(tx, ledger.Filter{Ended: &open})
	if err != nil {
		t.Fatalf("perf: listing open items: %v", err)
	}
	openByProject := make(map[external.ProjectID]int, len(projects))
	for _, item := range openItems {
		openByProject[item.Project]++
	}
	for i, name := range book.Projects {
		want := fullOpenOther
		if i == 0 {
			want = fullOpenFirst
		}
		if got := openByProject[projectIDs[name]]; got != want {
			t.Fatalf("perf: project %q has %d open items, want %d", name, got, want)
		}
	}
	tasks, err := led.List(tx, ledger.Filter{Kinds: []ledger.Kind{ledger.KindTask}})
	if err != nil {
		t.Fatalf("perf: listing tasks: %v", err)
	}
	if len(tasks) != fullTaskCount {
		t.Fatalf("perf: tasks = %d, want %d", len(tasks), fullTaskCount)
	}
	endedTasks := 0
	for _, task := range tasks {
		if task.Ended {
			endedTasks++
		}
	}
	if endedTasks != fullEndedTasks {
		t.Fatalf("perf: ended tasks = %d, want %d", endedTasks, fullEndedTasks)
	}
	var completedTaskEvents int64
	if err := tx.Raw(
		`SELECT COUNT(*) FROM events e JOIN items i ON i.id = e.item_id WHERE i.kind = ? AND e.event = ? AND e.deleted_at IS NULL`,
		string(ledger.KindTask), string(ledger.EventCompleted)).Scan(&completedTaskEvents).Error; err != nil {
		t.Fatalf("perf: counting completed task events: %v", err)
	}
	if completedTaskEvents != fullCompletedTaskEvents {
		t.Fatalf("perf: completed task events = %d, want %d", completedTaskEvents, fullCompletedTaskEvents)
	}
	var eventRows, deletedRows int64
	if err := tx.Raw(`SELECT COUNT(*) FROM events`).Scan(&eventRows).Error; err != nil {
		t.Fatalf("perf: counting events: %v", err)
	}
	if err := tx.Raw(`SELECT COUNT(*) FROM events WHERE deleted_at IS NOT NULL`).Scan(&deletedRows).Error; err != nil {
		t.Fatalf("perf: counting deleted events: %v", err)
	}
	if eventRows != fullTotalEventRows || deletedRows != fullDeletedEvents {
		t.Fatalf("perf: events = %d total, %d deleted; want %d, %d",
			eventRows, deletedRows, fullTotalEventRows, fullDeletedEvents)
	}

	bookUnitID, err := parseItemReference(book.Unit)
	if err != nil {
		t.Fatalf("perf: Book.Unit %q: %v", book.Unit, err)
	}
	bookUnit, err := led.Get(tx, ledger.ItemID(bookUnitID))
	if err != nil {
		t.Fatalf("perf: loading Book.Unit %d: %v", bookUnitID, err)
	}
	if bookUnit.Kind != ledger.KindUnit || bookUnit.Ended {
		t.Fatalf("perf: Book.Unit %d is kind %s ended=%v, want an open unit", bookUnitID, bookUnit.Kind, bookUnit.Ended)
	}
	unitEvents, err := led.Events(tx, bookUnit.ID)
	if err != nil {
		t.Fatalf("perf: loading Book.Unit events: %v", err)
	}
	if len(unitEvents) < fullBookUnitMinEvents {
		t.Fatalf("perf: Book.Unit has %d events, want at least %d", len(unitEvents), fullBookUnitMinEvents)
	}
	bookTaskID, err := parseItemReference(book.Task)
	if err != nil {
		t.Fatalf("perf: Book.Task %q: %v", book.Task, err)
	}
	bookTask, err := led.Get(tx, ledger.ItemID(bookTaskID))
	if err != nil {
		t.Fatalf("perf: loading Book.Task %d: %v", bookTaskID, err)
	}
	if bookTask.Kind != ledger.KindTask || bookTask.Ended {
		t.Fatalf("perf: Book.Task %d is kind %s ended=%v, want an open task", bookTaskID, bookTask.Kind, bookTask.Ended)
	}
	taskUnits, err := led.List(tx, ledger.Filter{Parent: bookTask.ID, Kinds: []ledger.Kind{ledger.KindUnit}})
	if err != nil {
		t.Fatalf("perf: listing Book.Task units: %v", err)
	}
	if len(taskUnits) != fullBookTaskUnits {
		t.Fatalf("perf: Book.Task %d has %d units, want %d", bookTaskID, len(taskUnits), fullBookTaskUnits)
	}

	firstProjectID := projectIDs[book.Projects[0]]
	registered, err := sessions.All(tx)
	if err != nil {
		t.Fatalf("perf: listing sessions: %v", err)
	}
	if len(registered) != fullSessions {
		t.Fatalf("perf: registered sessions = %d, want %d", len(registered), fullSessions)
	}
	for _, reg := range registered {
		if reg.Project != firstProjectID {
			t.Fatalf("perf: session %q project = %d, want first project %d", reg.Name, reg.Project, firstProjectID)
		}
	}
	cutoff := book.H.Clock().Now().Add(-queryNotificationRetention)
	for i, fakeSession := range book.Sessions {
		if fakeSession == nil {
			t.Fatalf("perf: Book.Sessions[%d] is nil", i)
		}
		notifications := 0
		for _, notice := range sessionNotifications(t, fakeSession) {
			if notice.At.After(cutoff) {
				notifications++
			}
		}
		if notifications < fullNotificationsPerSession {
			t.Fatalf("perf: session %d has %d notifications in retention, want at least %d",
				i, notifications, fullNotificationsPerSession)
		}
	}
	t.Logf("perf: full ledger checks passed: %d ended tasks, %d completed task events, %d event rows",
		endedTasks, completedTaskEvents, eventRows)
}

func snapshotExternalReads(
	t *testing.T,
	ext external.Service,
	tx *gorm.DB,
	projects []external.Project,
) map[external.ProjectID]map[external.Source]time.Time {
	t.Helper()
	out := make(map[external.ProjectID]map[external.Source]time.Time, len(projects))
	for _, project := range projects {
		facts, err := ext.Facts(tx, project.ID)
		if err != nil {
			t.Fatalf("perf: reading facts of project %d: %v", project.ID, err)
		}
		reads := make(map[external.Source]time.Time, len(facts.ReadAt))
		for source, at := range facts.ReadAt {
			reads[source] = at
		}
		out[project.ID] = reads
	}
	return out
}

func serviceLogSize(t *testing.T, book *Book) int64 {
	t.Helper()
	path := filepath.Join(book.H.DataDir(), "logs", "devflow.log")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("perf: reading service log size: %v", err)
	}
	return info.Size()
}

func serviceLogSince(t *testing.T, book *Book, offset int64) []string {
	t.Helper()
	path := filepath.Join(book.H.DataDir(), "logs", "devflow.log")
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("perf: opening service log: %v", err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		t.Fatalf("perf: seeking service log: %v", err)
	}
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("perf: reading service log: %v", err)
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func createTargetCommits(t *testing.T, repo *testkit.SandboxRepo, count int) {
	t.Helper()
	clone := repo.Path()
	base := repo.RemoteHeads()["main"]
	if base == "" {
		t.Fatal("perf: target branch main has no head")
	}

	var stream bytes.Buffer
	stream.WriteString("feature done\n")
	parent := base
	for i := 1; i <= count; i++ {
		message := fmt.Sprintf("perf target commit %d\n", i)
		when := int64(1767225600 + i)
		fmt.Fprintf(&stream, "commit refs/heads/perf-target\nmark :%d\n", i)
		fmt.Fprintf(&stream, "author Devflow Sandbox <sandbox@devflow.invalid> %d +0000\n", when)
		fmt.Fprintf(&stream, "committer Devflow Sandbox <sandbox@devflow.invalid> %d +0000\n", when)
		fmt.Fprintf(&stream, "data %d\n%s", len(message), message)
		if i == 1 {
			fmt.Fprintf(&stream, "from %s\n", parent)
		} else {
			fmt.Fprintf(&stream, "from :%d\n", i-1)
		}
		fmt.Fprintf(&stream, "M 100644 inline %s\ndata 2\nx\n", growthFastImportFile)
	}
	stream.WriteString("done\n")

	repo.Edit(clone, func() {
		cmd := exec.Command("git", "-C", clone, "fast-import", "--quiet")
		cmd.Stdin = bytes.NewReader(stream.Bytes())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("perf: fast-importing %d commits: %v\n%s", count, err, out)
		}
	})
	if _, err := repo.Git(clone, "rev-parse", "--verify", "refs/heads/perf-target"); err != nil {
		t.Fatalf("perf: resolving perf-target branch: %v", err)
	}
	repo.ResetTarget("perf-target")
	if _, err := repo.Git(clone, "update-ref", "-d", "refs/heads/perf-target"); err != nil {
		t.Fatalf("perf: deleting perf-target branch: %v", err)
	}
}

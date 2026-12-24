package notices

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/notify"
	"github.com/wangzw/devflow/internal/notify/recipients"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const project = "acme/widget"

func startHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, opts...)
	h.Start()
	h.Register(project)
	t.Cleanup(h.Stop)
	return h
}

// startHarnessUpTo starts the real modules through upTo and registers project.
// UpTo(reconcile.ModuleName) uses an empty rules file so reconcile raises only
// anomalies the scenario is testing; later caller options still win.
func startHarnessUpTo(t *testing.T, upTo string, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	all := make([]testkit.Option, 0, len(opts)+2)
	if upTo != "" {
		all = append(all, testkit.UpTo(upTo))
	}
	if upTo == reconcile.ModuleName {
		all = append(all, testkit.WithRules(emptyReconcileRules(t)))
	}
	all = append(all, opts...)
	return startHarness(t, all...)
}

func emptyReconcileRules(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte("status-labels: []\nwithin: []\nprevious: []\nissue-state: []\n"), 0o600); err != nil {
		t.Fatalf("writing empty reconcile rules: %v", err)
	}
	return path
}

func newSessions(t *testing.T, h *testkit.Harness) (architect, engineer *testkit.FakeSession) {
	t.Helper()
	architect = h.Session(project, "architect-a")
	engineer = h.Session(project, "engineer-1")
	return architect, engineer
}

func landedAndWaitingUnits(t *testing.T, h *testkit.Harness, owner, assignee *testkit.FakeSession) (landed, waiting *scene.Unit) {
	t.Helper()
	taskID, _ := scene.Task(t, h, project, owner, "Notify task")
	landed = scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:  "Landed unit",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	waiting = scene.NewUnit(t, h, project, owner, assignee, scene.Options{
		Title:  "Waiting unit",
		Parent: taskID,
		DependsOn: []map[string]any{{
			"on":     landed.ID,
			"until":  string(ledger.EventLanded),
			"blocks": string(ledger.StepStart),
			"reason": "waits for the landed unit",
		}},
	})
	return landed, waiting
}

func taskWithOwner(t *testing.T, h *testkit.Harness, owner *testkit.FakeSession) string {
	t.Helper()
	taskID, _ := scene.Task(t, h, project, owner, "CI task")
	return taskID
}

func ledgerItemAndEvents(t *testing.T, h *testkit.Harness, id string) (ledger.Item, []ledger.EventRecord) {
	t.Helper()
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("parsing item ID %q: %v", id, err)
	}
	svc := testkit.Resolve[ledger.Service](h)
	var item ledger.Item
	var events []ledger.EventRecord
	err = dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		item, getErr = svc.Get(tx, ledger.ItemID(number))
		if getErr != nil {
			return getErr
		}
		events, getErr = svc.Events(tx, ledger.ItemID(number))
		return getErr
	})
	if err != nil {
		t.Fatalf("reading ledger item %s: %v", id, err)
	}
	return item, events
}

func projectFacts(t *testing.T, h *testkit.Harness, name string) external.Facts {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var facts external.Facts
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		p, findErr := ext.Find(tx, name)
		if findErr != nil {
			return findErr
		}
		var factsErr error
		facts, factsErr = ext.Facts(tx, p.ID)
		return factsErr
	})
	if err != nil {
		t.Fatalf("reading external facts for %s: %v", name, err)
	}
	return facts
}

func describeNotifications(list []testkit.Notification) string {
	if len(list) == 0 {
		return "[]"
	}
	parts := make([]string, len(list))
	for i, n := range list {
		parts[i] = fmt.Sprintf("#%d %s", n.Number, n.Event)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func singleEvent(t *testing.T, list []testkit.Notification, event string) testkit.Notification {
	t.Helper()
	var found []testkit.Notification
	for _, n := range list {
		if n.Event == event {
			found = append(found, n)
		}
	}
	if len(found) != 1 {
		t.Fatalf("notifications = %s, want exactly one %s", describeNotifications(list), event)
	}
	return found[0]
}

func assertEvents(t *testing.T, list []testkit.Notification, want ...string) {
	t.Helper()
	got := make([]string, len(list))
	for i, n := range list {
		got[i] = n.Event
	}
	slices.Sort(got)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedWant)
	if !slices.Equal(got, sortedWant) {
		t.Fatalf("notifications = %s, want events %v", describeNotifications(list), sortedWant)
	}
}

func assertRecipients(t *testing.T, n testkit.Notification, want ...string) {
	t.Helper()
	got := slices.Clone(n.Recipients)
	slices.Sort(got)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedWant)
	if !slices.Equal(got, sortedWant) {
		t.Fatalf("notification #%d %s recipients = %v, want %v", n.Number, n.Event, got, sortedWant)
	}
}

func assertItem(t *testing.T, n testkit.Notification, wantID string) {
	t.Helper()
	if wantID == "" {
		if n.Item != nil {
			t.Fatalf("notification #%d %s item = %+v, want none", n.Number, n.Event, *n.Item)
		}
		return
	}
	number, err := strconv.ParseInt(wantID, 10, 64)
	if err != nil {
		t.Fatalf("parsing item ID %q: %v", wantID, err)
	}
	if n.Item == nil || n.Item.ID != number {
		t.Fatalf("notification #%d %s item = %+v, want item %d", n.Number, n.Event, n.Item, number)
	}
}

func assertUniqueAscendingNumbers(t *testing.T, list []testkit.Notification) {
	t.Helper()
	for i, n := range list {
		if n.Number <= 0 {
			t.Fatalf("notification %d (%s) has number %d", i, n.Event, n.Number)
		}
		if i > 0 && n.Number <= list[i-1].Number {
			t.Fatalf("notifications %s are not in ascending number order", describeNotifications(list))
		}
	}
}

func assertEventsInOrder(t *testing.T, list []testkit.Notification, want ...string) {
	t.Helper()
	got := make([]string, len(list))
	for i, n := range list {
		got[i] = n.Event
	}
	if !slices.Equal(got, want) {
		t.Fatalf("notifications = %s, want events in order %v", describeNotifications(list), want)
	}
}

func assertDelayed(t *testing.T, n testkit.Notification, want bool) {
	t.Helper()
	if n.Delayed != want {
		t.Fatalf("notification #%d %s delayed = %v, want %v (text %q)", n.Number, n.Event, n.Delayed, want, n.Text)
	}
}

func assertTextContains(t *testing.T, n testkit.Notification, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(n.Text, part) {
			t.Fatalf("notification #%d %s text = %q, want it to contain %q", n.Number, n.Event, n.Text, part)
		}
	}
}

func runURL(id int64) string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d", project, id)
}

func workflowRun(id int64, name, commit, status, conclusion string, attempt int, created, started, updated time.Time, jobs ...fakegithub.Job) fakegithub.WorkflowRun {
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
		URL:        runURL(id),
		Jobs:       jobs,
	}
}

func setWorkflowAttempt(h *testkit.Harness, run fakegithub.WorkflowRun) {
	h.GitHub().SetRunAttempt(project, run.ID, run.Attempt, run)
	h.GitHub().SetRun(project, run)
}

func completedJob(name, conclusion string, started, completed time.Time) fakegithub.Job {
	return fakegithub.Job{
		Name:        name,
		Status:      "completed",
		Conclusion:  conclusion,
		StartedAt:   started,
		CompletedAt: completed,
	}
}

// presetIssueWithComments stores issue number with creation time createdAt and
// appends comments whose creation times are set explicitly.
func presetIssueWithComments(t *testing.T, h *testkit.Harness, number int, title string, createdAt time.Time, comments ...fakegithub.IssueComment) {
	t.Helper()
	h.GitHub().SetIssue(project, fakegithub.Issue{
		Number:    number,
		Title:     title,
		State:     "open",
		CreatedAt: createdAt,
		UpdatedAt: createdAt,
	})
	if len(comments) == 0 {
		return
	}
	if err := h.GitHub().ChangeIssue(project, number, func(detail *fakegithub.IssueDetail) {
		detail.Comments = append(detail.Comments, comments...)
	}); err != nil {
		t.Fatalf("presetting comments on issue %d: %v", number, err)
	}
}

func issueComment(author, body string, at time.Time) fakegithub.IssueComment {
	return fakegithub.IssueComment{Author: author, Body: body, CreatedAt: at}
}

// createIssueWithComments creates an issue with the next repository number and
// the given comments.
func createIssueWithComments(t *testing.T, h *testkit.Harness, title string, createdAt time.Time, comments ...fakegithub.IssueComment) int {
	t.Helper()
	detail := h.GitHub().CreateIssue(project, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{
			Title:     title,
			State:     "open",
			CreatedAt: createdAt,
			UpdatedAt: createdAt,
		},
		Comments: comments,
	})
	return detail.Number
}

// addIssueComment appends a comment written at the harness clock's current time.
func addIssueComment(t *testing.T, h *testkit.Harness, issue int, author, body string) {
	t.Helper()
	if err := h.GitHub().Comment(project, issue, author, body); err != nil {
		t.Fatalf("adding comment to issue %d: %v", issue, err)
	}
}

// addIssueCommentAt appends a comment with an explicit creation and update time.
func addIssueCommentAt(t *testing.T, h *testkit.Harness, issue int, author, body string, at time.Time) {
	t.Helper()
	if err := h.GitHub().ChangeIssue(project, issue, func(detail *fakegithub.IssueDetail) {
		detail.Comments = append(detail.Comments, fakegithub.IssueComment{
			Author:    author,
			Body:      body,
			CreatedAt: at,
		})
	}); err != nil {
		t.Fatalf("adding comment at %v to issue %d: %v", at, issue, err)
	}
}

// editIssueComment replaces the body of the issue's nth comment, counting from 1.
func editIssueComment(t *testing.T, h *testkit.Harness, issue, n int, body string) {
	t.Helper()
	h.GitHub().EditComment(project, issue, n, body)
}

// setAttemptOutcome stores one completed attempt of runID. With no explicit
// jobs it records one job named after the workflow with the same conclusion.
func setAttemptOutcome(h *testkit.Harness, runID int64, attempt int, commit, workflowName, conclusion string, created, started, completed time.Time, jobs ...fakegithub.Job) {
	if len(jobs) == 0 {
		jobs = []fakegithub.Job{completedJob(workflowName, conclusion, started, completed)}
	}
	setWorkflowAttempt(h, workflowRun(runID, workflowName, commit, "completed", conclusion, attempt, created, started, completed, jobs...))
}

func setAttemptFailed(h *testkit.Harness, runID int64, attempt int, commit, workflowName string, created, started, completed time.Time, failedJobs ...string) {
	jobs := make([]fakegithub.Job, len(failedJobs))
	for i, name := range failedJobs {
		jobs[i] = completedJob(name, "failure", started, completed)
	}
	setAttemptOutcome(h, runID, attempt, commit, workflowName, "failure", created, started, completed, jobs...)
}

func setAttemptPassed(h *testkit.Harness, runID int64, attempt int, commit, workflowName string, created, started, completed time.Time, passedJobs ...string) {
	jobs := make([]fakegithub.Job, len(passedJobs))
	for i, name := range passedJobs {
		jobs[i] = completedJob(name, "success", started, completed)
	}
	setAttemptOutcome(h, runID, attempt, commit, workflowName, "success", created, started, completed, jobs...)
}

func setWorkflowAttempts(h *testkit.Harness, runs ...fakegithub.WorkflowRun) {
	for _, run := range runs {
		setWorkflowAttempt(h, run)
	}
}

func cloneForTargetMove(t *testing.T, h *testkit.Harness, name string) string {
	t.Helper()
	dir := h.Repo(project).Clone(name)
	h.Settle()
	return dir
}

func pushTargetAdvance(t *testing.T, h *testkit.Harness, dir string, files map[string]string) string {
	t.Helper()
	repo := h.Repo(project)
	if _, err := repo.Git(dir, "fetch", "-q", "origin"); err != nil {
		t.Fatalf("fetching the target branch into %s: %v", dir, err)
	}
	if _, err := repo.Git(dir, "merge", "-q", "--ff-only", "origin/main"); err != nil {
		t.Fatalf("fast-forwarding %s to origin/main: %v", dir, err)
	}
	head := repo.Commit(dir, files)
	repo.Push(dir, "main")
	return head
}

type issueMarkKey struct {
	ProjectID int64
	Issue     int
}

// readIssueMarks reads notify_issue_marks through a read-only transaction.
func readIssueMarks(t *testing.T, h *testkit.Harness) map[issueMarkKey]int64 {
	t.Helper()
	var rows []struct {
		ProjectID int64 `gorm:"column:project_id"`
		Issue     int   `gorm:"column:issue"`
		Seq       int64 `gorm:"column:seq"`
	}
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Raw(`SELECT project_id, issue, seq FROM notify_issue_marks ORDER BY project_id, issue`).Scan(&rows).Error
	})
	if err != nil {
		t.Fatalf("reading notify_issue_marks: %v", err)
	}
	marks := make(map[issueMarkKey]int64, len(rows))
	for _, row := range rows {
		marks[issueMarkKey{ProjectID: row.ProjectID, Issue: row.Issue}] = row.Seq
	}
	return marks
}

// readNotifyPositions reads notify_positions through a read-only transaction.
func readNotifyPositions(t *testing.T, h *testkit.Harness) map[string]int64 {
	t.Helper()
	var rows []struct {
		Stream string `gorm:"column:stream"`
		Seq    int64  `gorm:"column:seq"`
	}
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Raw(`SELECT stream, seq FROM notify_positions ORDER BY stream`).Scan(&rows).Error
	})
	if err != nil {
		t.Fatalf("reading notify_positions: %v", err)
	}
	positions := make(map[string]int64, len(rows))
	for _, row := range rows {
		positions[row.Stream] = row.Seq
	}
	return positions
}

// readShelvedChanges reads notify_shelved through notify.Service.Shelved.
func readShelvedChanges(t *testing.T, h *testkit.Harness) []notify.ShelvedChange {
	t.Helper()
	svc := testkit.Resolve[notify.Service](h)
	var rows []notify.ShelvedChange
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var readErr error
		rows, readErr = svc.Shelved(tx)
		return readErr
	})
	if err != nil {
		t.Fatalf("reading notify_shelved: %v", err)
	}
	return rows
}

type externalPositionRow struct {
	ReadAt         string
	Positions      map[string]string
	TargetHead     string
	CIFailing      string
	CIFailingSince string
}

// readExternalPositions reads the external_positions rows for projectName keyed
// by source.
func readExternalPositions(t *testing.T, h *testkit.Harness, projectName string) map[string]externalPositionRow {
	t.Helper()
	var rows []struct {
		Source         string         `gorm:"column:source"`
		ReadAt         sql.NullString `gorm:"column:read_at"`
		Positions      string         `gorm:"column:positions"`
		TargetHead     sql.NullString `gorm:"column:target_head"`
		CIFailing      sql.NullString `gorm:"column:ci_failing"`
		CIFailingSince sql.NullString `gorm:"column:ci_failing_since"`
	}
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Raw(
			`SELECT e.source, e.read_at, e.positions, e.target_head, e.ci_failing, e.ci_failing_since
			 FROM external_positions e JOIN projects p ON p.id = e.project_id
			 WHERE p.name = ? ORDER BY e.source`, projectName,
		).Scan(&rows).Error
	})
	if err != nil {
		t.Fatalf("reading external_positions for %s: %v", projectName, err)
	}
	out := make(map[string]externalPositionRow, len(rows))
	for _, row := range rows {
		positions := make(map[string]string)
		if row.Positions != "" && row.Positions != "null" {
			if err := json.Unmarshal([]byte(row.Positions), &positions); err != nil {
				t.Fatalf("decoding positions of external source %s: %v", row.Source, err)
			}
		}
		out[row.Source] = externalPositionRow{
			ReadAt:         row.ReadAt.String,
			Positions:      positions,
			TargetHead:     row.TargetHead.String,
			CIFailing:      row.CIFailing.String,
			CIFailingSince: row.CIFailingSince.String,
		}
	}
	return out
}

var errBlockedWrite = errors.New("notices: blocked write")

// writeBlocker is a test database plugin that fails matching writes while
// armed. It supports disarming and counts matching writes that it rejected.
type writeBlocker struct {
	mu       sync.Mutex
	armed    bool
	triggers int
	match    func(query string, args []any) bool
}

func newTableWriteBlocker(table string) *writeBlocker {
	want := strings.ToLower(table)
	return &writeBlocker{match: func(query string, _ []any) bool {
		return writtenSQLTable(query) == want
	}}
}

func newNotificationEventBlocker(event string) *writeBlocker {
	return &writeBlocker{match: func(query string, args []any) bool {
		if writtenSQLTable(query) != "notifications" {
			return false
		}
		for _, arg := range args {
			if value, ok := arg.(string); ok && value == event {
				return true
			}
		}
		return false
	}}
}

func writtenSQLTable(query string) string {
	tokens := strings.Fields(strings.ToLower(query))
	if len(tokens) == 0 {
		return ""
	}
	tableAt := -1
	switch tokens[0] {
	case "insert", "replace":
		i := 1
		if i+1 < len(tokens) && tokens[i] == "or" {
			i += 2
		}
		if i < len(tokens) && tokens[i] == "into" {
			tableAt = i + 1
		}
	case "update":
		i := 1
		if i+1 < len(tokens) && tokens[i] == "or" {
			i += 2
		}
		tableAt = i
	case "delete":
		if len(tokens) > 1 && tokens[1] == "from" {
			tableAt = 2
		}
	}
	if tableAt <= 0 || tableAt >= len(tokens) {
		return ""
	}
	token := tokens[tableAt]
	if index := strings.IndexByte(token, '('); index >= 0 {
		token = token[:index]
	}
	token = strings.Trim(token, `"'`+"`[]")
	if index := strings.LastIndexByte(token, '.'); index >= 0 {
		token = token[index+1:]
	}
	return token
}

func (b *writeBlocker) Plugin() speeddb.Plugin {
	return speeddb.Plugin{Plugin: writeBlockerPlugin{blocker: b}}
}

func (b *writeBlocker) Arm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = true
	b.triggers = 0
}

func (b *writeBlocker) Disarm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = false
}

func (b *writeBlocker) TriggerCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.triggers
}

func (b *writeBlocker) Fired() bool {
	return b.TriggerCount() > 0
}

func (b *writeBlocker) before(query string, args ...any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.armed || !b.match(query, args) {
		return nil
	}
	b.triggers++
	return errBlockedWrite
}

type writeBlockerPlugin struct {
	blocker *writeBlocker
}

func (p writeBlockerPlugin) Name() string {
	return fmt.Sprintf("notices:write-blocker:%p", p.blocker)
}

func (p writeBlockerPlugin) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name      string
		processor notificationCallbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	for _, registration := range registrations {
		original := registration.processor.Get(registration.name)
		if original == nil {
			return fmt.Errorf("notices: GORM callback %q not found", registration.name)
		}
		if err := registration.processor.Replace(registration.name, p.wrapExecution(original)); err != nil {
			return err
		}
	}
	return nil
}

func (p writeBlockerPlugin) wrapExecution(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &writeBlockerConnPool{inner: inner, blocker: p.blocker}
		defer func() {
			tx.Statement.ConnPool = inner
		}()
		original(tx)
	}
}

type writeBlockerConnPool struct {
	inner   gorm.ConnPool
	blocker *writeBlocker
}

func (p *writeBlockerConnPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.inner.PrepareContext(ctx, query)
}

func (p *writeBlockerConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.blocker.before(query, args...); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *writeBlockerConnPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.blocker.before(query, args...); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *writeBlockerConnPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if err := p.blocker.before(query, args...); err != nil {
		return writeBlockerErrorRow(err)
	}
	return p.inner.QueryRowContext(ctx, query, args...)
}

var (
	writeBlockerErrorRowOnce sync.Once
	writeBlockerErrorRowDB   *sql.DB
)

func writeBlockerErrorRow(err error) *sql.Row {
	writeBlockerErrorRowOnce.Do(func() {
		writeBlockerErrorRowDB = sql.OpenDB(notificationBlockerErrorConnector{err: err})
	})
	return writeBlockerErrorRowDB.QueryRowContext(context.Background(), "")
}

var errBlockedDependencyNotice = errors.New("notices: blocked dependency-met notification write")

// dependencyNotificationBlocker is a test database plugin that fails the
// insert of the dependency-met notification while armed. It leaves the first
// notification and its position committed and stops before the second
// notification's transaction commits.
type dependencyNotificationBlocker struct {
	mu    sync.Mutex
	armed bool
	fired bool
}

func (b *dependencyNotificationBlocker) Plugin() speeddb.Plugin {
	return speeddb.Plugin{Plugin: dependencyNotificationBlockerPlugin{blocker: b}}
}

func (b *dependencyNotificationBlocker) Arm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = true
	b.fired = false
}

func (b *dependencyNotificationBlocker) Fired() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.fired
}

func (b *dependencyNotificationBlocker) before(query string, args ...any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.armed {
		return nil
	}
	lower := strings.TrimSpace(strings.ToLower(query))
	if !strings.HasPrefix(lower, "insert into notifications ") &&
		!strings.HasPrefix(lower, `insert into "notifications" `) {
		return nil
	}
	matched := false
	for _, arg := range args {
		if event, ok := arg.(string); ok && event == recipients.EventDependencyMet {
			matched = true
			break
		}
	}
	if !matched {
		return nil
	}
	b.fired = true
	return errBlockedDependencyNotice
}

type dependencyNotificationBlockerPlugin struct {
	blocker *dependencyNotificationBlocker
}

func (p dependencyNotificationBlockerPlugin) Name() string {
	return "notices:block-dependency-notification-write"
}

type notificationCallbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

func (p dependencyNotificationBlockerPlugin) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name      string
		processor notificationCallbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
		{"gorm:query", g.Callback().Query()},
		{"gorm:row", g.Callback().Row()},
	}
	for _, registration := range registrations {
		original := registration.processor.Get(registration.name)
		if original == nil {
			return fmt.Errorf("notices: GORM callback %q not found", registration.name)
		}
		if err := registration.processor.Replace(registration.name, p.wrapExecution(original)); err != nil {
			return err
		}
	}
	return nil
}

func (p dependencyNotificationBlockerPlugin) wrapExecution(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &dependencyNotificationBlockerConnPool{inner: inner, blocker: p.blocker}
		defer func() {
			tx.Statement.ConnPool = inner
		}()
		original(tx)
	}
}

type dependencyNotificationBlockerConnPool struct {
	inner   gorm.ConnPool
	blocker *dependencyNotificationBlocker
}

func (p *dependencyNotificationBlockerConnPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.inner.PrepareContext(ctx, query)
}

func (p *dependencyNotificationBlockerConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.blocker.before(query, args...); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *dependencyNotificationBlockerConnPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.blocker.before(query, args...); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *dependencyNotificationBlockerConnPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if err := p.blocker.before(query, args...); err != nil {
		return notificationBlockerErrorRow(err)
	}
	return p.inner.QueryRowContext(ctx, query, args...)
}

type notificationBlockerErrorConnector struct {
	err error
}

func (c notificationBlockerErrorConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, c.err
}

func (c notificationBlockerErrorConnector) Driver() driver.Driver {
	return notificationBlockerErrorDriver(c)
}

type notificationBlockerErrorDriver struct {
	err error
}

func (d notificationBlockerErrorDriver) Open(string) (driver.Conn, error) {
	return nil, d.err
}

var (
	notificationBlockerErrorRowOnce sync.Once
	notificationBlockerErrorRowDB   *sql.DB
)

func notificationBlockerErrorRow(err error) *sql.Row {
	notificationBlockerErrorRowOnce.Do(func() {
		notificationBlockerErrorRowDB = sql.OpenDB(notificationBlockerErrorConnector{err: err})
	})
	return notificationBlockerErrorRowDB.QueryRowContext(context.Background(), "")
}

// readExternalChangeKinds returns the project's external_changes kinds in
// sequence order.
func readExternalChangeKinds(t *testing.T, h *testkit.Harness, projectName string) []string {
	t.Helper()
	var kinds []string
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Raw(
			`SELECT c.kind FROM external_changes c JOIN projects p ON p.id = c.project_id
			 WHERE p.name = ? ORDER BY c.seq ASC`, projectName,
		).Scan(&kinds).Error
	})
	if err != nil {
		t.Fatalf("reading external_changes for %s: %v", projectName, err)
	}
	return kinds
}

type externalCICounts struct {
	Attempts int
	Tracked  int
	Carried  int
	TargetCI int
}

// readExternalCICounts returns the project's CI history and projection row
// counts.
func readExternalCICounts(t *testing.T, h *testkit.Harness, projectName string) externalCICounts {
	t.Helper()
	var out externalCICounts
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		tables := []struct {
			table string
			into  *int
		}{
			{"external_ci_attempts", &out.Attempts},
			{"external_ci_tracked", &out.Tracked},
			{"external_ci_carried", &out.Carried},
			{"external_target_ci", &out.TargetCI},
		}
		for _, entry := range tables {
			var count int
			if err := tx.Raw(
				`SELECT count(*) FROM `+entry.table+` t JOIN projects p ON p.id = t.project_id WHERE p.name = ?`,
				projectName,
			).Scan(&count).Error; err != nil {
				return err
			}
			*entry.into = count
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reading CI table counts for %s: %v", projectName, err)
	}
	return out
}

// seedShelvedChanges inserts rows into notify_shelved as test fixtures for
// cases that cannot arise from the assembled L1 modules, such as Project=0.
func seedShelvedChanges(t *testing.T, h *testkit.Harness, rows ...notify.ShelvedChange) {
	t.Helper()
	err := dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
		for _, row := range rows {
			if err := tx.Exec(
				`INSERT INTO notify_shelved
				 (stream, seq, project_id, attempts, last_error, first_failed_at, last_failed_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?)`,
				row.Source, row.Seq, int64(row.Project), row.Attempts, row.LastError,
				row.FirstFailedAt, row.LastFailedAt,
			).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seeding notify_shelved: %v", err)
	}
}

// setShelvedFirstFailedAt moves a shelved row's first failure time to exercise
// expiry without stepping the manual clock through every retry hour.
func setShelvedFirstFailedAt(t *testing.T, h *testkit.Harness, source string, seq int64, at time.Time) {
	t.Helper()
	err := dbtx.Write(t.Context(), h.DB(), func(tx *gorm.DB) error {
		return tx.Exec(
			`UPDATE notify_shelved SET first_failed_at = ? WHERE stream = ? AND seq = ?`,
			at, source, seq,
		).Error
	})
	if err != nil {
		t.Fatalf("updating first_failed_at for %s/%d: %v", source, seq, err)
	}
}

// readServiceLogRecords parses the JSON lines currently written to the
// service log.
func readServiceLogRecords(t *testing.T, h *testkit.Harness) []map[string]any {
	t.Helper()
	path := filepath.Join(h.DataDir(), "logs", "devflow.log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading service log %s: %v", path, err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	records := make([]map[string]any, 0, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("service log line %d is not JSON: %v: %s", i+1, err, line)
		}
		records = append(records, record)
	}
	return records
}

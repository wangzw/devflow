package notices

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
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
	"github.com/wangzw/devflow/internal/notify/recipients"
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

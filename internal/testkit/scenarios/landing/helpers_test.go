package landing

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	speeddb "github.com/vislake/speed/pkg/db"
	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/session"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

const (
	testProject = "acme/widget"
	testTarget  = "main"
)

func newHarness(t *testing.T, opts ...testkit.Option) *testkit.Harness {
	t.Helper()
	h := testkit.NewHarness(t, opts...)
	h.Start()
	return h
}

func slowIntervals() testkit.Option {
	return testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 5 * time.Minute
		c.Reconcile.Interval = 5 * time.Minute
	})
}

func setupProject(t *testing.T, h *testkit.Harness, project string) (owner, assignee *testkit.FakeSession) {
	t.Helper()
	h.Register(project)
	owner = h.Session(project, "architect-a")
	assignee = h.Session(project, "engineer-1")
	h.Settle()
	return owner, assignee
}

func parseItemID(t *testing.T, id string) ledger.ItemID {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatalf("parsing item ID %q: %v", id, err)
	}
	return ledger.ItemID(n)
}

func projectOf(t *testing.T, h *testkit.Harness, name string) external.Project {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var project external.Project
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var findErr error
		project, findErr = ext.Find(tx, name)
		return findErr
	})
	if err != nil {
		t.Fatalf("finding project %q: %v", name, err)
	}
	return project
}

func itemOf(t *testing.T, h *testkit.Harness, id string) ledger.Item {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	itemID := parseItemID(t, id)
	var item ledger.Item
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		item, getErr = svc.Get(tx, itemID)
		return getErr
	})
	if err != nil {
		t.Fatalf("reading item %s: %v", id, err)
	}
	return item
}

func eventsOf(t *testing.T, h *testkit.Harness, id string) []ledger.EventRecord {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	itemID := parseItemID(t, id)
	var events []ledger.EventRecord
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		events, getErr = svc.Events(tx, itemID)
		return getErr
	})
	if err != nil {
		t.Fatalf("reading events of item %s: %v", id, err)
	}
	return events
}

func metricsOf(t *testing.T, h *testkit.Harness, id string) []ledger.Metric {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	itemID := parseItemID(t, id)
	var metrics []ledger.Metric
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		metrics, getErr = svc.Metrics(tx, ledger.Filter{Item: itemID})
		return getErr
	})
	if err != nil {
		t.Fatalf("reading metrics of item %s: %v", id, err)
	}
	return metrics
}

func stepMetOf(t *testing.T, h *testkit.Harness, id string, step ledger.Step) bool {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	itemID := parseItemID(t, id)
	var met bool
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		met, getErr = svc.StepMet(tx, itemID, step)
		return getErr
	})
	if err != nil {
		t.Fatalf("reading step %s met for item %s: %v", step, id, err)
	}
	return met
}

func lastChangeSeq(t *testing.T, h *testkit.Harness) int64 {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var seq int64
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		seq, getErr = svc.LastSeq(tx)
		return getErr
	})
	if err != nil {
		t.Fatalf("reading last ledger change sequence: %v", err)
	}
	return seq
}

func changesAfter(t *testing.T, h *testkit.Harness, after int64) []ledger.Change {
	t.Helper()
	svc := testkit.Resolve[ledger.Service](h)
	var changes []ledger.Change
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		cursor := after
		for {
			page, getErr := svc.Changes(tx, cursor, 1000)
			if getErr != nil {
				return getErr
			}
			changes = append(changes, page...)
			if len(page) < 1000 {
				return nil
			}
			cursor = page[len(page)-1].Seq
		}
	})
	if err != nil {
		t.Fatalf("reading ledger changes after %d: %v", after, err)
	}
	return changes
}

type externalState struct {
	project       external.Project
	facts         external.Facts
	targetCommits []external.TargetCommit
	changes       []external.Change
}

func readExternalState(t *testing.T, h *testkit.Harness, project string, after int64) externalState {
	t.Helper()
	ext := testkit.Resolve[external.Service](h)
	var state externalState
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		found, findErr := ext.Find(tx, project)
		if findErr != nil {
			return findErr
		}
		state.project = found
		facts, factsErr := ext.Facts(tx, found.ID)
		if factsErr != nil {
			return factsErr
		}
		state.facts = facts
		commits, commitsErr := ext.TargetCommits(tx, found.ID)
		if commitsErr != nil {
			return commitsErr
		}
		state.targetCommits = commits
		changes, changesErr := ext.Changes(tx, after, 1000)
		if changesErr != nil {
			return changesErr
		}
		state.changes = changes
		return nil
	})
	if err != nil {
		t.Fatalf("reading external state for %q: %v", project, err)
	}
	return state
}

func refreshProject(t *testing.T, h *testkit.Harness, project string) {
	t.Helper()
	p := projectOf(t, h, project)
	ext := testkit.Resolve[external.Service](h)
	if err := ext.Refresh(t.Context(), p.ID); err != nil {
		t.Fatalf("refreshing project %q: %v", project, err)
	}
	h.Settle()
}

func sessionByName(t *testing.T, h *testkit.Harness, name string) session.Session {
	t.Helper()
	svc := testkit.Resolve[session.Service](h)
	var found session.Session
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		found, getErr = svc.ByName(tx, name)
		return getErr
	})
	if err != nil {
		t.Fatalf("looking up session %q: %v", name, err)
	}
	return found
}

func unitOf(t *testing.T, h *testkit.Harness, project, commit string) (ledger.ItemID, bool) {
	t.Helper()
	p := projectOf(t, h, project)
	svc := testkit.Resolve[ledger.Service](h)
	var (
		id    ledger.ItemID
		found bool
	)
	err := dbtx.Read(t.Context(), h.DB(), func(tx *gorm.DB) error {
		var getErr error
		id, found, getErr = svc.UnitOf(tx, p.ID, commit)
		return getErr
	})
	if err != nil {
		t.Fatalf("looking up unit of commit %s in %q: %v", commit, project, err)
	}
	return id, found
}

type recordResult struct {
	Records []struct {
		Item struct {
			ID int64 `json:"id"`
		} `json:"item"`
		Event     string    `json:"event"`
		EventID   int64     `json:"event_id"`
		At        time.Time `json:"at"`
		Duplicate bool      `json:"duplicate"`
	} `json:"records"`
}

func recordLedger(t *testing.T, s *testkit.FakeSession, args map[string]any) recordResult {
	t.Helper()
	var out recordResult
	s.Do(t, "ledger.record", args, &out)
	if len(out.Records) == 0 {
		t.Fatalf("ledger.record returned no records")
	}
	return out
}

func recordBoarded(t *testing.T, s *testkit.FakeSession, itemID, branch, commit, base string) recordResult {
	t.Helper()
	return recordLedger(t, s, map[string]any{
		"items":  []string{itemID},
		"event":  string(ledger.EventBoarded),
		"branch": branch,
		"commit": commit,
		"base":   base,
	})
}

func deleteLedgerEvent(t *testing.T, s *testkit.FakeSession, eventID int64, reason string) {
	t.Helper()
	s.Do(t, "ledger.delete", map[string]any{
		"event":  eventID,
		"reason": reason,
	}, nil)
}

func anomaliesOfKind(list []scene.Anomaly, kind reconcile.Kind) []scene.Anomaly {
	out := make([]scene.Anomaly, 0)
	for _, anomaly := range list {
		if anomaly.Kind == string(kind) {
			out = append(out, anomaly)
		}
	}
	return out
}

func anomalyForItem(list []scene.Anomaly, kind reconcile.Kind, item string) (scene.Anomaly, bool) {
	for _, anomaly := range list {
		if anomaly.Kind == string(kind) && anomaly.Item == item {
			return anomaly, true
		}
	}
	return scene.Anomaly{}, false
}

func notificationsByEvent(list []testkit.Notification, event string) []testkit.Notification {
	out := make([]testkit.Notification, 0)
	for _, n := range list {
		if n.Event == event {
			out = append(out, n)
		}
	}
	return out
}

func assertRecipients(t *testing.T, got, want []string) {
	t.Helper()
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	if !slices.Equal(g, w) {
		t.Fatalf("recipients = %v, want %v", got, want)
	}
}

func refValue(t *testing.T, repo *testkit.SandboxRepo, dir, ref string) string {
	t.Helper()
	out, err := repo.Git(dir, "rev-parse", "--verify", ref)
	if err != nil {
		t.Fatalf("resolving %s in %s: %v", ref, dir, err)
	}
	return strings.TrimSpace(out)
}

func refExists(repo *testkit.SandboxRepo, dir, ref string) bool {
	_, err := repo.Git(dir, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

func commitExists(repo *testkit.SandboxRepo, dir, commit string) bool {
	_, err := repo.Git(dir, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

// buildSegmentBranch replays startAt..workTip onto base in a temporary
// worktree, creates branch at the replayed tip in dir, and pushes it.
func buildSegmentBranch(t *testing.T, h *testkit.Harness, project, dir, branch, base, workTip string) (tip, startAt string) {
	t.Helper()
	repo := h.Repo(project)
	h.Settle()
	mbOut, err := repo.Git(dir, "merge-base", base, workTip)
	if err != nil {
		t.Fatalf("finding merge base of %s and %s: %v", base, workTip, err)
	}
	startAt = strings.TrimSpace(mbOut)
	if startAt == base {
		tip = workTip
	} else {
		listOut, listErr := repo.Git(dir, "rev-list", "--reverse", startAt+".."+workTip)
		if listErr != nil {
			t.Fatalf("listing commits %s..%s: %v", startAt, workTip, listErr)
		}
		commits := strings.Fields(listOut)
		if len(commits) == 0 {
			tip = base
		} else {
			worktree := filepath.Join(t.TempDir(), "segment")
			if _, addErr := repo.Git(dir, "worktree", "add", "-q", "--detach", worktree, base); addErr != nil {
				t.Fatalf("adding temporary worktree at %s: %v", base, addErr)
			}
			args := append([]string{"cherry-pick"}, commits...)
			if _, pickErr := repo.Git(worktree, args...); pickErr != nil {
				_, _ = repo.Git(worktree, "cherry-pick", "--abort")
				_, _ = repo.Git(dir, "worktree", "remove", worktree)
				t.Fatalf("replaying commits onto %s: %v", base, pickErr)
			}
			headOut, headErr := repo.Git(worktree, "rev-parse", "HEAD")
			removeArgs := []string{"worktree", "remove", worktree}
			if _, removeErr := repo.Git(dir, removeArgs...); removeErr != nil {
				t.Fatalf("removing temporary worktree %s: %v", worktree, removeErr)
			}
			if headErr != nil {
				t.Fatalf("reading replayed tip: %v", headErr)
			}
			tip = strings.TrimSpace(headOut)
		}
	}
	if _, err := repo.Git(dir, "branch", "-f", branch, tip); err != nil {
		t.Fatalf("creating segment branch %s: %v", branch, err)
	}
	repo.Push(dir, branch)
	return tip, startAt
}

// fastImportOrphanHistory writes count root-connected commits to ref in one
// git fast-import invocation inside one Repo.Edit call and returns the tip.
func fastImportOrphanHistory(t *testing.T, repo *testkit.SandboxRepo, dir, ref string, count int) string {
	t.Helper()
	if count <= 0 {
		t.Fatalf("fast-import history count must be positive, got %d", count)
	}
	var stream strings.Builder
	for i := 1; i <= count; i++ {
		when := int64(1767312000 + i)
		message := fmt.Sprintf("rewrite commit %d", i)
		content := fmt.Sprintf("rewrite %d\n", i)
		fmt.Fprintf(&stream, "commit %s\n", ref)
		fmt.Fprintf(&stream, "mark :%d\n", i)
		fmt.Fprintf(&stream, "author Devflow Sandbox <sandbox@devflow.invalid> %d +0000\n", when)
		fmt.Fprintf(&stream, "committer Devflow Sandbox <sandbox@devflow.invalid> %d +0000\n", when)
		fmt.Fprintf(&stream, "data %d\n%s\n", len(message), message)
		if i > 1 {
			fmt.Fprintf(&stream, "from :%d\n", i-1)
		}
		fmt.Fprintf(&stream, "M 100644 inline rewritten.txt\ndata %d\n%s\n", len(content), content)
	}
	repo.Edit(dir, func() {
		cmd := exec.Command("git", "-C", dir, "fast-import", "--quiet")
		cmd.Stdin = strings.NewReader(stream.String())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fast-import %d commits into %s: %v\n%s", count, ref, err, out)
		}
	})
	out, err := repo.Git(dir, "rev-parse", "--verify", ref)
	if err != nil {
		t.Fatalf("resolving fast-import ref %s: %v", ref, err)
	}
	return strings.TrimSpace(out)
}

func mustGit(t *testing.T, repo *testkit.SandboxRepo, dir string, args ...string) {
	t.Helper()
	if _, err := repo.Git(dir, args...); err != nil {
		t.Fatalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
	}
}

// cleanCloneHistory moves the local main branch to tip, removes tempRef, and
// prunes reflog and unreachable objects so old commits are gone from the clone.
func cleanCloneHistory(t *testing.T, repo *testkit.SandboxRepo, dir, tip, tempRef string) {
	t.Helper()
	repo.Edit(dir, func() {
		mustGit(t, repo, dir, "fetch", "--no-write-fetch-head", "-q", "origin", "+refs/heads/"+testTarget+":refs/remotes/origin/"+testTarget)
		mustGit(t, repo, dir, "checkout", "-q", "-B", testTarget, tip)
		mustGit(t, repo, dir, "update-ref", "-d", tempRef)
		mustGit(t, repo, dir, "reflog", "expire", "--expire=now", "--all")
		mustGit(t, repo, dir, "gc", "--prune=now", "--quiet")
	})
}

var errBlockedEventWrite = errors.New("landing: blocked events table write")

// eventWriteBlocker is a test database plugin that fails writes to the events
// table while armed. It lets a test stop between the external target move
// transaction and the ledger landing transaction.
type eventWriteBlocker struct {
	mu    sync.Mutex
	armed bool
	fired bool
}

func (b *eventWriteBlocker) Plugin() speeddb.Plugin {
	return speeddb.Plugin{Plugin: eventBlockerPlugin{blocker: b}}
}

func (b *eventWriteBlocker) Arm() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.armed = true
	b.fired = false
}

func (b *eventWriteBlocker) Fired() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.fired
}

func (b *eventWriteBlocker) before(query string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.armed {
		return nil
	}
	lower := strings.TrimSpace(strings.ToLower(query))
	if !strings.Contains(lower, "events") {
		return nil
	}
	isWrite := strings.HasPrefix(lower, "insert ") ||
		strings.HasPrefix(lower, "update ") ||
		strings.HasPrefix(lower, "delete ") ||
		strings.HasPrefix(lower, "replace ") ||
		strings.HasPrefix(lower, "with ")
	if !isWrite {
		return nil
	}
	b.fired = true
	return errBlockedEventWrite
}

type eventBlockerPlugin struct {
	blocker *eventWriteBlocker
}

func (p eventBlockerPlugin) Name() string {
	return "landing:block-events-write"
}

type eventCallbackProcessor interface {
	Get(string) func(*gorm.DB)
	Replace(string, func(*gorm.DB)) error
}

func (p eventBlockerPlugin) Initialize(g *gorm.DB) error {
	registrations := []struct {
		name      string
		processor eventCallbackProcessor
	}{
		{"gorm:create", g.Callback().Create()},
		{"gorm:update", g.Callback().Update()},
		{"gorm:delete", g.Callback().Delete()},
		{"gorm:raw", g.Callback().Raw()},
	}
	for _, registration := range registrations {
		original := registration.processor.Get(registration.name)
		if original == nil {
			return fmt.Errorf("landing: GORM callback %q not found", registration.name)
		}
		if err := registration.processor.Replace(registration.name, p.wrapExecution(original)); err != nil {
			return err
		}
	}
	return nil
}

func (p eventBlockerPlugin) wrapExecution(original func(*gorm.DB)) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if tx.Error != nil || tx.DryRun || tx.Statement == nil || tx.Statement.ConnPool == nil {
			original(tx)
			return
		}
		inner := tx.Statement.ConnPool
		tx.Statement.ConnPool = &eventBlockerConnPool{inner: inner, blocker: p.blocker}
		defer func() {
			tx.Statement.ConnPool = inner
		}()
		original(tx)
	}
}

type eventBlockerConnPool struct {
	inner   gorm.ConnPool
	blocker *eventWriteBlocker
}

func (p *eventBlockerConnPool) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.inner.PrepareContext(ctx, query)
}

func (p *eventBlockerConnPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := p.blocker.before(query); err != nil {
		return nil, err
	}
	return p.inner.ExecContext(ctx, query, args...)
}

func (p *eventBlockerConnPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if err := p.blocker.before(query); err != nil {
		return nil, err
	}
	return p.inner.QueryContext(ctx, query, args...)
}

func (p *eventBlockerConnPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if err := p.blocker.before(query); err != nil {
		return blockerErrorRow(err)
	}
	return p.inner.QueryRowContext(ctx, query, args...)
}

type blockerErrorConnector struct {
	err error
}

func (c blockerErrorConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, c.err
}

func (c blockerErrorConnector) Driver() driver.Driver {
	return blockerErrorDriver(c)
}

type blockerErrorDriver struct {
	err error
}

func (d blockerErrorDriver) Open(string) (driver.Conn, error) {
	return nil, d.err
}

var (
	blockerErrorRowOnce sync.Once
	blockerErrorRowDB   *sql.DB
)

func blockerErrorRow(err error) *sql.Row {
	blockerErrorRowOnce.Do(func() {
		blockerErrorRowDB = sql.OpenDB(blockerErrorConnector{err: err})
	})
	return blockerErrorRowDB.QueryRowContext(context.Background(), "")
}

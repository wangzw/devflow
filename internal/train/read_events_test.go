package train

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/metrics"
)

func readEventsInt64Ptr(value int64) *int64 {
	return &value
}

type readEventsTestResult struct {
	page EventsPage
	err  error
}

func readEventsAsync(t *testing.T, svc *Service, ctx context.Context, q EventsQuery) <-chan readEventsTestResult {
	t.Helper()
	ch := make(chan readEventsTestResult, 1)
	go func() {
		page, err := svc.ReadEvents(ctx, q)
		ch <- readEventsTestResult{page: page, err: err}
	}()
	return ch
}

func readEventsWaitResult(t *testing.T, ch <-chan readEventsTestResult) readEventsTestResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(eventsTestHangTimeout):
		t.Fatal("timed out waiting for ReadEvents result")
		return readEventsTestResult{}
	}
}

// readEventsReadTxHold blocks a read-only transaction after its first SELECT,
// leaving its WAL snapshot open while the test completes competing writes.
type readEventsReadTxHold struct {
	entered     chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
	mu          sync.Mutex
	armed       bool
	triggered   bool
}

func newReadEventsReadTxHold(t *testing.T, db *gorm.DB) *readEventsReadTxHold {
	t.Helper()
	hold := &readEventsReadTxHold{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	const callbackName = "test:readevents-hold-read-transaction"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(queryDB *gorm.DB) {
		if _, ok := queryDB.Statement.ConnPool.(gorm.TxCommitter); !ok {
			return
		}
		if writeTx, ok := queryDB.Statement.ConnPool.(interface{ IsWriteTransaction() bool }); ok && writeTx.IsWriteTransaction() {
			return
		}
		statement := queryDB.Statement.SQL.String()
		if queryDB.Statement.Table != "train_targets" && !strings.Contains(statement, "train_targets") {
			return
		}
		hold.mu.Lock()
		if !hold.armed || hold.triggered {
			hold.mu.Unlock()
			return
		}
		hold.triggered = true
		hold.mu.Unlock()
		close(hold.entered)
		<-hold.release
	}); err != nil {
		t.Fatalf("registering read transaction hold callback: %v", err)
	}
	t.Cleanup(func() {
		hold.releaseRead()
		_ = db.Callback().Query().Remove(callbackName)
	})
	return hold
}

func (h *readEventsReadTxHold) arm() {
	h.mu.Lock()
	h.armed = true
	h.mu.Unlock()
}

func (h *readEventsReadTxHold) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-h.entered:
	case <-time.After(eventsTestHangTimeout):
		t.Fatal("timed out waiting for held read transaction")
	}
}

func (h *readEventsReadTxHold) releaseRead() {
	h.releaseOnce.Do(func() { close(h.release) })
}

func readEventsAllowOverlappingConnections(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("reaching test connection pool: %v", err)
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)
	t.Cleanup(func() {
		sqlDB.SetMaxOpenConns(0)
		sqlDB.SetMaxIdleConns(2)
	})
}

// readEventsInstallControlledActor stops the real target actor and replaces it
// with one whose done channel the test closes without waking the signal.
func readEventsInstallControlledActor(t *testing.T, env *eventsTestEnv) *targetActor {
	t.Helper()
	stopCtx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	defer cancel()
	if err := env.actor.stop(stopCtx); err != nil {
		t.Fatalf("stopping original actor: %v", err)
	}
	controlled := &targetActor{
		s:        env.svc,
		target:   env.actor.target,
		repo:     env.repo,
		ready:    make(chan struct{}),
		done:     make(chan struct{}),
		watchers: make(map[watcher]struct{}),
		change:   make(chan struct{}),
		eventCh:  make(chan struct{}),
	}
	env.svc.mu.Lock()
	env.svc.actors[controlled.target] = controlled
	env.svc.mu.Unlock()
	env.actor = controlled
	t.Cleanup(func() {
		select {
		case <-controlled.done:
		default:
			close(controlled.done)
		}
	})
	return controlled
}

func readEventsCloseActorDone(actor *targetActor) {
	select {
	case <-actor.done:
	default:
		close(actor.done)
	}
}

// readEventsConnectionGate opens connections on the same database file and
// blocks acquisitions after blockAfter connections until released or the
// acquisition context ends, so a test can observe the read boundary directly.
type readEventsConnectionGate struct {
	inner       driver.Driver
	dsn         string
	blockAfter  int
	mu          sync.Mutex
	opens       int
	blockedOnce sync.Once
	blocked     chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
}

func (g *readEventsConnectionGate) Connect(ctx context.Context) (driver.Conn, error) {
	g.mu.Lock()
	g.opens++
	open := g.opens
	g.mu.Unlock()
	if g.blockAfter > 0 && open > g.blockAfter {
		g.blockedOnce.Do(func() { close(g.blocked) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-g.release:
		}
	}
	return g.inner.Open(g.dsn)
}

func (g *readEventsConnectionGate) Driver() driver.Driver { return g.inner }

func (g *readEventsConnectionGate) openCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.opens
}

func (g *readEventsConnectionGate) blockedStarted() bool {
	select {
	case <-g.blocked:
		return true
	default:
		return false
	}
}

func (g *readEventsConnectionGate) releaseConnections() {
	g.releaseOnce.Do(func() { close(g.release) })
}

// readEventsControlledPool delegates ordinary queries to the original pool
// while dbtx.Read's Connection path uses the gated pool.
type readEventsControlledPool struct {
	gorm.ConnPool
	db *sql.DB
}

func (p *readEventsControlledPool) GetDBConn() (*sql.DB, error) { return p.db, nil }

func readEventsInstallConnectionGate(t *testing.T, db *gorm.DB, blockAfter int) *readEventsConnectionGate {
	t.Helper()
	rows, err := db.Raw("SELECT file FROM pragma_database_list WHERE name = 'main'").Rows()
	if err != nil {
		t.Fatalf("reading database path: %v", err)
	}
	var file string
	if rows.Next() {
		if scanErr := rows.Scan(&file); scanErr != nil {
			_ = rows.Close()
			t.Fatalf("scanning database path: %v", scanErr)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatalf("iterating database path: %v", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("closing database path rows: %v", err)
	}
	if file == "" {
		t.Fatal("main database has no file path")
	}
	base, err := sql.Open("sqlite", "")
	if err != nil {
		t.Fatalf("opening sqlite driver: %v", err)
	}
	inner := base.Driver()
	if err := base.Close(); err != nil {
		t.Fatalf("closing sqlite driver handle: %v", err)
	}
	gate := &readEventsConnectionGate{
		inner:      inner,
		dsn:        dbtx.DSN(file),
		blockAfter: blockAfter,
		blocked:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	pool := sql.OpenDB(gate)
	pool.SetMaxIdleConns(0)
	original := db.ConnPool
	originalStatement := original
	if db.Statement != nil && db.Statement.ConnPool != nil {
		originalStatement = db.Statement.ConnPool
	}
	wrapped := &readEventsControlledPool{ConnPool: original, db: pool}
	db.ConnPool = wrapped
	if db.Statement != nil {
		db.Statement.ConnPool = wrapped
	}
	t.Cleanup(func() {
		gate.releaseConnections()
		db.ConnPool = original
		if db.Statement != nil {
			db.Statement.ConnPool = originalStatement
		}
		if closeErr := pool.Close(); closeErr != nil {
			t.Errorf("closing gated pool: %v", closeErr)
		}
	})
	return gate
}

// readEventsArmCancelAfterRead cancels ctx once the next read transaction has
// run its final post-state query, after the loop-top context check.
func readEventsArmCancelAfterRead(t *testing.T, db *gorm.DB, ctx *eventsTestCanceledContext) func() {
	t.Helper()
	var (
		mu           sync.Mutex
		armed        bool
		totalChanges int
		canceled     bool
	)
	const callbackName = "test:readevents-cancel-after-read"
	if err := db.Callback().Row().After("gorm:row").Register(callbackName, func(queryDB *gorm.DB) {
		statement := strings.ToLower(queryDB.Statement.SQL.String())
		mu.Lock()
		defer mu.Unlock()
		if !armed || canceled {
			return
		}
		if strings.Contains(statement, "total_changes") {
			totalChanges++
			return
		}
		if totalChanges >= 2 && strings.Contains(statement, "pragma schema_version") {
			canceled = true
			ctx.cancel()
		}
	}); err != nil {
		t.Fatalf("registering read completion callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Row().Remove(callbackName) })
	return func() {
		mu.Lock()
		armed = true
		totalChanges = 0
		mu.Unlock()
	}
}

func TestReadEventsEmptyPageSinceAndUntil(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 3)
	latest := seeded[len(seeded)-1].ID

	page, err := env.svc.ReadEvents(context.Background(), EventsQuery{Target: "main"})
	if err != nil {
		t.Fatalf("ReadEvents with nil Since: %v", err)
	}
	if page.Events == nil || len(page.Events) != 0 {
		t.Errorf("events = %#v, want non-nil empty slice", page.Events)
	}
	if page.NextCursor != latest || page.HasMore {
		t.Errorf("next_cursor=%d has_more=%v, want %d false", page.NextCursor, page.HasMore, latest)
	}

	page, err = env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
	})
	if err != nil {
		t.Fatalf("ReadEvents from zero: %v", err)
	}
	if got, want := eventsTestIDs(page.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
		t.Errorf("event ids = %v, want %v", got, want)
	}
	if page.NextCursor != latest || page.HasMore {
		t.Errorf("next_cursor=%d has_more=%v, want %d false", page.NextCursor, page.HasMore, latest)
	}

	page, err = env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(seeded[0].ID),
	})
	if err != nil {
		t.Fatalf("ReadEvents from first event: %v", err)
	}
	if got, want := eventsTestIDs(page.Events), []int64{seeded[1].ID, seeded[2].ID}; !slices.Equal(got, want) {
		t.Errorf("event ids after first = %v, want %v", got, want)
	}

	page, err = env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(latest),
	})
	if err != nil {
		t.Fatalf("ReadEvents at latest cursor: %v", err)
	}
	if page.Events == nil || len(page.Events) != 0 || page.NextCursor != latest || page.HasMore {
		t.Errorf("at latest = %+v, want empty non-nil at %d", page, latest)
	}

	page, err = env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
		Until:  readEventsInt64Ptr(seeded[1].ID),
	})
	if err != nil {
		t.Fatalf("ReadEvents until second event: %v", err)
	}
	if got, want := eventsTestIDs(page.Events), []int64{seeded[0].ID, seeded[1].ID}; !slices.Equal(got, want) {
		t.Errorf("until ids = %v, want %v", got, want)
	}
	if page.NextCursor != seeded[1].ID || page.HasMore {
		t.Errorf("until next_cursor=%d has_more=%v, want %d false", page.NextCursor, page.HasMore, seeded[1].ID)
	}

	page, err = env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
		Until:  readEventsInt64Ptr(0),
	})
	if err != nil {
		t.Fatalf("ReadEvents until zero: %v", err)
	}
	if page.Events == nil || len(page.Events) != 0 || page.NextCursor != 0 || page.HasMore {
		t.Errorf("until zero = %+v, want non-nil empty at 0", page)
	}

	page, err = env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
		Until:  readEventsInt64Ptr(latest + 10),
	})
	if err != nil {
		t.Fatalf("ReadEvents until above latest with zero wait: %v", err)
	}
	if got, want := eventsTestIDs(page.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
		t.Errorf("until above latest ids = %v, want %v", got, want)
	}

	var nilCtx context.Context
	page, err = env.svc.ReadEvents(nilCtx, EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
	})
	if err != nil {
		t.Fatalf("ReadEvents with nil context: %v", err)
	}
	if got, want := eventsTestIDs(page.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
		t.Errorf("nil context ids = %v, want %v", got, want)
	}
}

func TestReadEventsParameterValidation(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 2)
	latest := seeded[len(seeded)-1].ID

	invalidCases := []struct {
		name  string
		query EventsQuery
		check func(t *testing.T, ext apperr.Extensions)
	}{
		{"negative wait", EventsQuery{Target: "main", Wait: -time.Second}, nil},
		{"wait above maximum", EventsQuery{Target: "main", Wait: eventsMaxWait + time.Nanosecond}, nil},
		{"negative limit", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Limit: -1}, nil},
		{"limit above maximum", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Limit: eventsMaxLimit + 1}, nil},
		{"negative since", EventsQuery{Target: "main", Since: readEventsInt64Ptr(-1)}, func(t *testing.T, ext apperr.Extensions) {
			if ext["latest_cursor"] != latest {
				t.Errorf("latest_cursor ext = %v, want %d", ext["latest_cursor"], latest)
			}
		}},
		{"since above latest", EventsQuery{Target: "main", Since: readEventsInt64Ptr(latest + 1)}, func(t *testing.T, ext apperr.Extensions) {
			if ext["latest_cursor"] != latest {
				t.Errorf("latest_cursor ext = %v, want %d", ext["latest_cursor"], latest)
			}
		}},
		{"negative until", EventsQuery{Target: "main", Until: readEventsInt64Ptr(-1)}, nil},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.svc.ReadEvents(context.Background(), tc.query)
			code, status, ext := eventsTestProblem(t, err)
			if code != "urn:devflow:invalid-argument" || status != 400 {
				t.Fatalf("error = %s status %d, want invalid-argument 400", code, status)
			}
			if tc.check != nil {
				tc.check(t, ext)
			}
		})
	}

	validCases := []struct {
		name  string
		query EventsQuery
		check func(t *testing.T, page EventsPage)
	}{
		{"limit one", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Limit: 1}, func(t *testing.T, page EventsPage) {
			if len(page.Events) != 1 || !page.HasMore {
				t.Errorf("limit 1 = %+v, want one event and has_more", page)
			}
		}},
		{"limit maximum", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Limit: eventsMaxLimit}, func(t *testing.T, page EventsPage) {
			if len(page.Events) != len(seeded) || page.HasMore {
				t.Errorf("limit maximum = %+v, want all events", page)
			}
		}},
		{"wait zero", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Wait: 0}, nil},
		{"wait maximum", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Wait: eventsMaxWait}, nil},
		{"until zero", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Until: readEventsInt64Ptr(0)}, func(t *testing.T, page EventsPage) {
			if page.Events == nil || len(page.Events) != 0 {
				t.Errorf("until zero = %+v, want non-nil empty", page)
			}
		}},
		{"until latest", EventsQuery{Target: "main", Since: readEventsInt64Ptr(0), Until: readEventsInt64Ptr(latest)}, func(t *testing.T, page EventsPage) {
			if len(page.Events) != len(seeded) {
				t.Errorf("until latest = %+v, want all events", page)
			}
		}},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			page, err := env.svc.ReadEvents(context.Background(), tc.query)
			if err != nil {
				t.Fatalf("ReadEvents(%+v) error = %v", tc.query, err)
			}
			if tc.check != nil {
				tc.check(t, page)
			}
		})
	}
}

func TestReadEventsTargetValidation(t *testing.T) {
	cfg, gh := eventsTestParts(nil)
	env := eventsTestBuildEnv(t, newStoreTestDB(t), actorTestProject(7, "acme/app"), cfg, gh, nil)
	ghCallsBefore := gh.totalCalls()

	_, err := env.svc.ReadEvents(context.Background(), EventsQuery{})
	code, status, ext := eventsTestProblem(t, err)
	if code != "urn:devflow:invalid-argument" || status != 400 {
		t.Fatalf("empty target = %s status %d, want invalid-argument 400", code, status)
	}
	if ext["target"] != "" {
		t.Errorf("empty target extension = %v, want empty", ext["target"])
	}
	if allowed, ok := ext["allowed_targets"].([]string); !ok || !slices.Equal(allowed, []string{"main", "integ/*"}) {
		t.Errorf("allowed_targets = %#v", ext["allowed_targets"])
	}

	_, err = env.svc.ReadEvents(context.Background(), EventsQuery{Target: "dev"})
	code, status, ext = eventsTestProblem(t, err)
	if code != "urn:devflow:invalid-argument" || status != 400 {
		t.Fatalf("disallowed target = %s status %d, want invalid-argument 400", code, status)
	}
	if ext["target"] != "dev" {
		t.Errorf("target extension = %v, want dev", ext["target"])
	}

	_, err = env.svc.ReadEvents(context.Background(), EventsQuery{Target: "integ/unregistered"})
	code, status, _ = eventsTestProblem(t, err)
	if code != "urn:devflow:not-found" || status != 404 {
		t.Errorf("unregistered target = %s status %d, want not-found 404", code, status)
	}

	row, found, loadErr := env.svc.store.targetByKey(env.db, env.repo, "main")
	if loadErr != nil || !found {
		t.Fatalf("loading target row: found=%v err=%v", found, loadErr)
	}
	invalidAt := env.now
	row.InvalidAt = &invalidAt
	row.Updated = env.now
	if updateErr := env.svc.store.updateTarget(env.db, row); updateErr != nil {
		t.Fatalf("marking target invalid: %v", updateErr)
	}
	_, err = env.svc.ReadEvents(context.Background(), EventsQuery{Target: "main"})
	code, status, _ = eventsTestProblem(t, err)
	if code != "urn:devflow:not-found" || status != 404 {
		t.Errorf("invalid target = %s status %d, want not-found 404", code, status)
	}
	if calls := gh.totalCalls(); calls != ghCallsBefore {
		t.Errorf("GitHub BranchHead calls = %d, want unchanged from %d", calls, ghCallsBefore)
	}
}

func TestReadEventsCursorExpired(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seeded := eventsTestSeed(t, env, 4)
	oldest := seeded[1].ID
	latest := seeded[3].ID
	eventsTestDeleteEventsThrough(t, env.db, env.svc.store, env.repo, "main", oldest)

	for _, since := range []int64{0, oldest - 1} {
		_, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(since),
		})
		code, status, ext := eventsTestProblem(t, err)
		if code != "urn:devflow:cursor-expired" || status != 410 {
			t.Fatalf("since %d = %s status %d, want cursor-expired 410", since, code, status)
		}
		if ext["oldest_supported_cursor"] != oldest || ext["latest_cursor"] != latest {
			t.Errorf("since %d extensions = %v, want oldest %d latest %d", since, ext, oldest, latest)
		}
	}

	_, err := env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(-1),
	})
	code, status, ext := eventsTestProblem(t, err)
	if code != "urn:devflow:invalid-argument" || status != 400 {
		t.Fatalf("negative since with expired history = %s status %d, want invalid-argument 400", code, status)
	}
	if ext["latest_cursor"] != latest {
		t.Errorf("negative since latest_cursor = %v, want %d", ext["latest_cursor"], latest)
	}

	page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(oldest),
	})
	if err != nil {
		t.Fatalf("ReadEvents at oldest supported cursor: %v", err)
	}
	if got, want := eventsTestIDs(page.Events), []int64{seeded[2].ID, seeded[3].ID}; !slices.Equal(got, want) {
		t.Errorf("boundary ids = %v, want %v", got, want)
	}
	if page.NextCursor != latest || page.HasMore {
		t.Errorf("boundary next_cursor=%d has_more=%v", page.NextCursor, page.HasMore)
	}

	eventsTestDeleteEventsForTarget(t, env.db, env.svc.store, env.repo, "main")
	_, err = env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(latest - 1),
	})
	code, status, ext = eventsTestProblem(t, err)
	if code != "urn:devflow:cursor-expired" || status != 410 {
		t.Fatalf("after all events deleted = %s status %d, want cursor-expired 410", code, status)
	}
	if ext["oldest_supported_cursor"] != latest || ext["latest_cursor"] != latest {
		t.Errorf("after delete all extensions = %v, want both %d", ext, latest)
	}
	for _, q := range []EventsQuery{
		{Target: "main", Since: readEventsInt64Ptr(latest)},
		{Target: "main"},
	} {
		page, err = env.svc.ReadEvents(context.Background(), q)
		if err != nil {
			t.Fatalf("ReadEvents after all events removed %+v: %v", q, err)
		}
		if page.Events == nil || len(page.Events) != 0 || page.NextCursor != latest || page.HasMore {
			t.Errorf("empty retained response = %+v, want empty non-nil at %d", page, latest)
		}
	}
}

func TestReadEventsPaginationAndHasMore(t *testing.T) {
	t.Run("multiple pages", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 5)
		e1, e2, e3, e4, e5 := seeded[0].ID, seeded[1].ID, seeded[2].ID, seeded[3].ID, seeded[4].ID

		cases := []struct {
			name        string
			since       int64
			limit       int
			wantIDs     []int64
			wantNext    int64
			wantHasMore bool
		}{
			{"first page", 0, 2, []int64{e1, e2}, e2, true},
			{"second page", e2, 2, []int64{e3, e4}, e4, true},
			{"last page", e4, 2, []int64{e5}, e5, false},
			{"empty page", e5, 2, nil, e5, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
					Target: "main",
					Since:  readEventsInt64Ptr(tc.since),
					Limit:  tc.limit,
				})
				if err != nil {
					t.Fatalf("ReadEvents: %v", err)
				}
				if got := eventsTestIDs(page.Events); !slices.Equal(got, tc.wantIDs) {
					t.Errorf("event ids = %v, want %v", got, tc.wantIDs)
				}
				if page.NextCursor != tc.wantNext || page.HasMore != tc.wantHasMore {
					t.Errorf("next_cursor=%d has_more=%v, want %d %v", page.NextCursor, page.HasMore, tc.wantNext, tc.wantHasMore)
				}
				if page.Events == nil {
					t.Error("Events slice is nil, want non-nil")
				}
			})
		}
	})

	t.Run("default and boundary limits", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, eventsDefaultLimit+1)

		page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
		})
		if err != nil {
			t.Fatalf("ReadEvents default limit: %v", err)
		}
		if len(page.Events) != eventsDefaultLimit {
			t.Fatalf("event count = %d, want %d", len(page.Events), eventsDefaultLimit)
		}
		if page.NextCursor != seeded[eventsDefaultLimit-1].ID || !page.HasMore {
			t.Errorf("default page next_cursor=%d has_more=%v", page.NextCursor, page.HasMore)
		}
		if page.Events[0].ID != seeded[0].ID || page.Events[eventsDefaultLimit-1].ID != seeded[eventsDefaultLimit-1].ID {
			t.Errorf("default page endpoints = %d..%d", page.Events[0].ID, page.Events[len(page.Events)-1].ID)
		}

		next, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(page.NextCursor),
		})
		if err != nil {
			t.Fatalf("ReadEvents continuation: %v", err)
		}
		if len(next.Events) != 1 || next.Events[0].ID != seeded[eventsDefaultLimit].ID || next.NextCursor != seeded[eventsDefaultLimit].ID || next.HasMore {
			t.Errorf("continuation = %+v, want final event %d", next, seeded[eventsDefaultLimit].ID)
		}

		one, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
			Limit:  1,
		})
		if err != nil {
			t.Fatalf("ReadEvents limit 1: %v", err)
		}
		if len(one.Events) != 1 || one.Events[0].ID != seeded[0].ID || one.NextCursor != seeded[0].ID || !one.HasMore {
			t.Errorf("limit 1 = %+v, want first event and has_more", one)
		}

		maximum, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
			Limit:  eventsMaxLimit,
		})
		if err != nil {
			t.Fatalf("ReadEvents limit 1000: %v", err)
		}
		if len(maximum.Events) != len(seeded) || maximum.NextCursor != seeded[len(seeded)-1].ID || maximum.HasMore {
			t.Errorf("limit 1000 = %d events next_cursor=%d has_more=%v", len(maximum.Events), maximum.NextCursor, maximum.HasMore)
		}
	})
}

func TestReadEventsPageByteBudget(t *testing.T) {
	t.Run("stops before budget and keeps has_more", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		big := strings.Repeat("x", 230000)
		drafts := make([]EventDraft, 3)
		for i := range drafts {
			drafts[i] = EventDraft{
				Type: eventTypeSegmentFailed,
				At:   env.now.Add(time.Duration(i) * time.Second),
				Payload: SegmentFailedPayload{
					Target:        "main",
					SchemaVersion: 1,
					SegmentID:     int64(i + 1),
					RunIDs:        []int64{int64(900 + i)},
					Failure: FailureEvidence{
						Checks:        []FailureCheck{},
						DiffFiles:     []string{big},
						DiffFileCount: 1,
						Attempts:      1,
					},
				},
			}
		}
		seeded, _ := storeTestAppend(t, env.db, env.svc.store, env.repo, "main", drafts...)

		page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
		})
		if err != nil {
			t.Fatalf("ReadEvents with large events: %v", err)
		}
		if len(page.Events) != 2 {
			t.Fatalf("returned %d events, want 2 within budget", len(page.Events))
		}
		if page.Events[0].ID != seeded[0].ID || page.Events[1].ID != seeded[1].ID {
			t.Errorf("returned ids = %v", eventsTestIDs(page.Events))
		}
		if page.NextCursor != seeded[1].ID || !page.HasMore {
			t.Errorf("next_cursor=%d has_more=%v, want %d true", page.NextCursor, page.HasMore, seeded[1].ID)
		}
		first, err := json.Marshal(page.Events[0])
		if err != nil {
			t.Fatalf("encoding first event: %v", err)
		}
		second, err := json.Marshal(page.Events[1])
		if err != nil {
			t.Fatalf("encoding second event: %v", err)
		}
		third, err := json.Marshal(seeded[2])
		if err != nil {
			t.Fatalf("encoding third event: %v", err)
		}
		used := len(first) + 1 + len(second)
		if used > eventsPageBudget {
			t.Errorf("page used %d bytes, exceeds budget %d", used, eventsPageBudget)
		}
		if used+1+len(third) <= eventsPageBudget {
			t.Errorf("page with third event would be %d bytes, want over budget %d", used+1+len(third), eventsPageBudget)
		}

		limited, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
			Limit:  1,
		})
		if err != nil {
			t.Fatalf("ReadEvents limit 1: %v", err)
		}
		if len(limited.Events) != 1 || limited.NextCursor != seeded[0].ID || !limited.HasMore {
			t.Errorf("limit 1 = %+v, want first event and has_more", limited)
		}
	})

	t.Run("first event admitted over budget", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		payload := fmt.Sprintf(`{"target":"main","schema_version":1,"since":"%s","reason":%q,"requested_by":"tester"}`,
			env.now.Format(time.RFC3339), strings.Repeat("x", eventsPageBudget+64*1024))
		rows := make([]eventRow, 2)
		for i := range rows {
			rows[i] = eventRow{
				Repo:    env.repo,
				Target:  "main",
				At:      env.now.Add(time.Duration(i) * time.Second),
				Type:    eventTypeTargetPaused,
				Payload: payload,
			}
			if err := env.db.Table("train_events").Create(&rows[i]).Error; err != nil {
				t.Fatalf("inserting oversized event row %d: %v", i, err)
			}
		}
		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target: found=%v err=%v", found, err)
		}
		row.LastCursor = rows[1].ID
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("updating target cursor: %v", err)
		}

		page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
			Limit:  10,
		})
		if err != nil {
			t.Fatalf("ReadEvents with oversized first event: %v", err)
		}
		if len(page.Events) != 1 || page.Events[0].ID != rows[0].ID {
			t.Fatalf("events = %v, want only first oversized event %d", eventsTestIDs(page.Events), rows[0].ID)
		}
		raw, err := json.Marshal(page.Events[0])
		if err != nil {
			t.Fatalf("encoding oversized event: %v", err)
		}
		if len(raw) <= eventsPageBudget {
			t.Errorf("event serialized to %d bytes, want over budget %d", len(raw), eventsPageBudget)
		}
		if page.NextCursor != rows[0].ID || !page.HasMore {
			t.Errorf("next_cursor=%d has_more=%v, want %d true", page.NextCursor, page.HasMore, rows[0].ID)
		}

		next, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(rows[0].ID),
			Limit:  10,
		})
		if err != nil {
			t.Fatalf("ReadEvents second oversized event: %v", err)
		}
		if len(next.Events) != 1 || next.Events[0].ID != rows[1].ID || next.HasMore {
			t.Errorf("second page = %v has_more=%v, want event %d false", eventsTestIDs(next.Events), next.HasMore, rows[1].ID)
		}
	})
}

func TestReadEventsWaitWakesTimeoutAndMeter(t *testing.T) {
	t.Run("wakes on commit and accumulates meter", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		meter := metrics.NewWaitMeter()

		ctx1, cancel1 := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
		defer cancel1()
		ch := readEventsAsync(t, env.svc, ctx1, EventsQuery{Target: "main", Wait: 30 * time.Second})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		env.clk.Advance(2 * time.Second)
		if result, err := env.actor.commit(context.Background(), func(_ *gorm.DB, _ *eventBatch) error {
			return nil
		}); err != nil || len(result.Events) != 0 {
			t.Fatalf("empty commit = %+v err=%v, want no events", result, err)
		}
		env.clk.Advance(3 * time.Second)
		committed := eventsTestCommit(t, env, eventsTestDraft(env.clk.Now(), "woke"))
		result := readEventsWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("ReadEvents after commit: %v", result.err)
		}
		if len(result.page.Events) != 1 || result.page.Events[0].ID != committed[0].ID {
			t.Fatalf("response events = %+v, want committed event %d", result.page.Events, committed[0].ID)
		}
		if result.page.NextCursor != committed[0].ID || result.page.HasMore {
			t.Errorf("next_cursor=%d has_more=%v, want %d false", result.page.NextCursor, result.page.HasMore, committed[0].ID)
		}
		if got, want := meter.Total(), 5*time.Second; got != want {
			t.Errorf("meter total after first wait = %v, want %v", got, want)
		}

		ctx2, cancel2 := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
		defer cancel2()
		since := result.page.NextCursor
		ch = readEventsAsync(t, env.svc, ctx2, EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(since),
			Wait:   30 * time.Second,
		})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("second wait timer = %v, want 30s", d)
		}
		env.clk.Advance(7 * time.Second)
		committed = eventsTestCommit(t, env, eventsTestDraft(env.clk.Now(), "woke-again"))
		result = readEventsWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("second ReadEvents after commit: %v", result.err)
		}
		if len(result.page.Events) != 1 || result.page.Events[0].ID != committed[0].ID {
			t.Fatalf("second response events = %+v, want committed event %d", result.page.Events, committed[0].ID)
		}
		if got, want := meter.Total(), 12*time.Second; got != want {
			t.Errorf("meter total after second wait = %v, want %v", got, want)
		}
	})

	t.Run("wait timeout returns empty", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		capture := &runtimeErrorsTestHandler{}
		env.svc.logger = slog.New(capture)
		meter := metrics.NewWaitMeter()
		ctx, cancel := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
		defer cancel()
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		env.clk.Advance(30 * time.Second)
		result := readEventsWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("ReadEvents wait timeout: %v", result.err)
		}
		if result.page.Events == nil || len(result.page.Events) != 0 || result.page.NextCursor != 0 || result.page.HasMore {
			t.Errorf("timeout page = %+v, want non-nil empty at 0", result.page)
		}
		if got, want := meter.Total(), 30*time.Second; got != want {
			t.Errorf("meter total = %v, want %v", got, want)
		}
		if records := capture.snapshot(); len(records) != 0 {
			t.Errorf("timeout logged %+v, want no logs", records)
		}
	})

	t.Run("no wait and immediate events record no meter", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 2)
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)

		page, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Wait: 0})
		if err != nil {
			t.Fatalf("ReadEvents zero wait: %v", err)
		}
		if len(page.Events) != 0 || page.HasMore {
			t.Errorf("zero wait page = %+v, want empty", page)
		}
		page, err = env.svc.ReadEvents(ctx, EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
			Wait:   30 * time.Second,
		})
		if err != nil {
			t.Fatalf("ReadEvents immediate events: %v", err)
		}
		if got, want := eventsTestIDs(page.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
			t.Errorf("event ids = %v, want %v", got, want)
		}
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
		select {
		case d := <-env.clk.afterCh:
			t.Errorf("unexpected wait timer %v", d)
		default:
		}
	})
}

func TestReadEventsWaitUntil(t *testing.T) {
	t.Run("until reached returns immediately", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 2)
		e1, e2 := seeded[0].ID, seeded[1].ID
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		page, err := env.svc.ReadEvents(ctx, EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
			Until:  readEventsInt64Ptr(e1),
			Wait:   30 * time.Second,
		})
		if err != nil {
			t.Fatalf("ReadEvents until first event: %v", err)
		}
		if len(page.Events) != 1 || page.Events[0].ID != e1 || page.NextCursor != e1 || page.HasMore {
			t.Errorf("until first event page = %+v", page)
		}

		page, err = env.svc.ReadEvents(ctx, EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(e2),
			Until:  readEventsInt64Ptr(e2),
			Wait:   30 * time.Second,
		})
		if err != nil {
			t.Fatalf("ReadEvents at until latest: %v", err)
		}
		if page.Events == nil || len(page.Events) != 0 || page.NextCursor != e2 || page.HasMore {
			t.Errorf("until latest page = %+v, want empty non-nil at %d", page, e2)
		}

		page, err = env.svc.ReadEvents(ctx, EventsQuery{
			Target: "main",
			Until:  readEventsInt64Ptr(e1),
			Wait:   30 * time.Second,
		})
		if err != nil {
			t.Fatalf("ReadEvents omitted since with older until: %v", err)
		}
		if page.Events == nil || len(page.Events) != 0 || page.NextCursor != e2 || page.HasMore {
			t.Errorf("omitted since older until page = %+v, want empty at %d", page, e2)
		}
	})

	t.Run("until above latest waits then wakes", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 1)
		e1 := seeded[0].ID
		meter := metrics.NewWaitMeter()
		ctx, cancel := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
		defer cancel()
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(e1),
			Until:  readEventsInt64Ptr(e1 + 5),
			Wait:   30 * time.Second,
		})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		env.clk.Advance(4 * time.Second)
		committed := eventsTestCommit(t, env, eventsTestDraft(env.clk.Now(), "before-until"))
		result := readEventsWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("ReadEvents until wake: %v", result.err)
		}
		if len(result.page.Events) != 1 || result.page.Events[0].ID != committed[0].ID || result.page.NextCursor != committed[0].ID {
			t.Errorf("until wake page = %+v, want event %d", result.page, committed[0].ID)
		}
		if got, want := meter.Total(), 4*time.Second; got != want {
			t.Errorf("meter total = %v, want %v", got, want)
		}
	})

	t.Run("until above latest times out", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		seeded := eventsTestSeed(t, env, 1)
		e1 := seeded[0].ID
		meter := metrics.NewWaitMeter()
		ctx, cancel := context.WithTimeout(metrics.WithWaitMeter(context.Background(), meter), eventsTestHangTimeout)
		defer cancel()
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(e1),
			Until:  readEventsInt64Ptr(e1 + 5),
			Wait:   30 * time.Second,
		})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		env.clk.Advance(30 * time.Second)
		result := readEventsWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("ReadEvents until timeout: %v", result.err)
		}
		if result.page.Events == nil || len(result.page.Events) != 0 || result.page.NextCursor != e1 || result.page.HasMore {
			t.Errorf("until timeout page = %+v, want empty at %d", result.page, e1)
		}
		if got, want := meter.Total(), 30*time.Second; got != want {
			t.Errorf("meter total = %v, want %v", got, want)
		}
	})
}

func TestReadEventsWaitContextCancelAndDeadline(t *testing.T) {
	t.Run("context cancel", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		capture := &runtimeErrorsTestHandler{}
		env.svc.logger = slog.New(capture)
		meter := metrics.NewWaitMeter()
		ctx, cancel := context.WithCancel(metrics.WithWaitMeter(context.Background(), meter))
		defer cancel()
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

		env.clk.waitForAfter(t)
		env.clk.Advance(2 * time.Second)
		cancel()
		result := readEventsWaitResult(t, ch)
		eventsTestRequireBaseProblem(t, result.err)
		eventsTestRequireLog(t, capture, slog.LevelInfo, "train request canceled by caller", "context canceled")
		if got, want := meter.Total(), 2*time.Second; got != want {
			t.Errorf("meter total = %v, want %v", got, want)
		}
	})

	t.Run("context deadline", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		capture := &runtimeErrorsTestHandler{}
		env.svc.logger = slog.New(capture)
		meter := metrics.NewWaitMeter()
		ctx := newEventsTestDeadlineContext(metrics.WithWaitMeter(context.Background(), meter))
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})

		env.clk.waitForAfter(t)
		env.clk.Advance(2 * time.Second)
		ctx.expire(context.DeadlineExceeded)
		result := readEventsWaitResult(t, ch)
		eventsTestRequireBaseProblem(t, result.err)
		eventsTestRequireLog(t, capture, slog.LevelError, "train request context ended", "deadline exceeded")
		if got, want := meter.Total(), 2*time.Second; got != want {
			t.Errorf("meter total = %v, want %v", got, want)
		}
	})

	t.Run("pre-canceled context", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		meter := metrics.NewWaitMeter()
		ctx, cancel := context.WithCancel(metrics.WithWaitMeter(context.Background(), meter))
		cancel()
		_, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})
		eventsTestRequireBaseProblem(t, err)
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
	})
}

func TestReadEventsWaitActorStop(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	ch := readEventsAsync(t, env.svc, context.Background(), EventsQuery{Target: "main", Wait: 30 * time.Second})
	env.clk.waitForAfter(t)

	stopCtx, stopCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
	defer stopCancel()
	if err := env.actor.stop(stopCtx); err != nil {
		t.Fatalf("stopping actor: %v", err)
	}
	result := readEventsWaitResult(t, ch)
	if result.err == nil {
		t.Fatal("ReadEvents after actor stop returned nil error")
	}
	var perr *apperr.Error
	if !errors.As(result.err, &perr) || perr == nil {
		t.Fatalf("error %T %v is not *apperr.Error", result.err, result.err)
	}
	if perr.Code != apperr.Stopping {
		t.Errorf("problem code = %s, want stopping", perr.Code)
	}
	wire := apperr.Problem(perr)
	if wire.Status != 503 || wire.Type != "urn:devflow:stopping" {
		t.Errorf("problem = %+v, want 503 urn:devflow:stopping", wire)
	}
	if !errors.Is(result.err, errActorStopped) {
		t.Errorf("errors.Is(error, errActorStopped) = false, want true")
	}
	if !errors.Is(perr.Cause, errActorStopped) {
		t.Errorf("cause = %v, want errActorStopped", perr.Cause)
	}
}

// eventsTestCanceledContext reports a canceled error without closing Done so
// the actor.done wait branch must check ctx.Err before reporting stopping.
type eventsTestCanceledContext struct {
	context.Context
	mu  sync.Mutex
	err error
}

func (c *eventsTestCanceledContext) Done() <-chan struct{} { return nil }

func (c *eventsTestCanceledContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *eventsTestCanceledContext) cancel() {
	c.mu.Lock()
	c.err = context.Canceled
	c.mu.Unlock()
}

func TestReadEventsWaitActorStopFinalCheck(t *testing.T) {
	t.Run("invalidated retired target returns not found", func(t *testing.T) {
		env := newEventsTestEnvOnDB(t, newWALStoreTestDB(t), nil)
		readEventsAllowOverlappingConnections(t, env.db)
		hold := newReadEventsReadTxHold(t, env.db)
		ch := readEventsAsync(t, env.svc, context.Background(), EventsQuery{Target: "main", Wait: 30 * time.Second})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		hold.arm()
		// Timeout the wait so a stale page would otherwise be returned immediately.
		env.clk.Advance(30 * time.Second)
		hold.waitEntered(t)

		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target row: found=%v err=%v", found, err)
		}
		invalidAt := env.clk.Now()
		row.InvalidAt = &invalidAt
		row.Updated = invalidAt
		if err := env.svc.store.updateTarget(env.db, row); err != nil {
			t.Fatalf("marking target invalid: %v", err)
		}
		env.svc.retireActor(env.actor)
		select {
		case <-env.actor.done:
		case <-time.After(eventsTestHangTimeout):
			t.Fatal("timed out waiting for actor retirement")
		}
		hold.releaseRead()
		result := readEventsWaitResult(t, ch)
		code, status, _ := eventsTestProblem(t, result.err)
		if code != "urn:devflow:not-found" || status != 404 {
			t.Errorf("retired invalid target = %s status %d, want not-found 404", code, status)
		}
	})

	t.Run("context cancel outranks actor stop", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		actor := readEventsInstallControlledActor(t, env)
		ctx := &eventsTestCanceledContext{Context: context.Background()}
		armCancel := readEventsArmCancelAfterRead(t, env.db, ctx)
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		// Closing done without closing the event signal wakes the wait loop
		// directly; cancellation then happens after the loop-top context check.
		armCancel()
		readEventsCloseActorDone(actor)
		result := readEventsWaitResult(t, ch)
		eventsTestRequireBaseProblem(t, result.err)
		if errors.Is(result.err, errActorStopped) {
			t.Errorf("error = %v, want context problem not errActorStopped", result.err)
		}
	})

	t.Run("caller cancel before final read skips connection", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		gate := readEventsInstallConnectionGate(t, env.db, 3)
		actor := readEventsInstallControlledActor(t, env)
		ctx := &eventsTestCanceledContext{Context: context.Background()}
		armCancel := readEventsArmCancelAfterRead(t, env.db, ctx)
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		armCancel()
		readEventsCloseActorDone(actor)
		select {
		case result := <-ch:
			eventsTestRequireBaseProblem(t, result.err)
			if errors.Is(result.err, errActorStopped) {
				t.Errorf("error = %v, want context problem not errActorStopped", result.err)
			}
			if got := gate.openCount(); got != 3 {
				t.Errorf("connections opened = %d, want 3 without a fresh read", got)
			}
			if gate.blockedStarted() {
				t.Error("fresh read started after caller cancellation")
			}
		case <-gate.blocked:
			t.Fatalf("fresh read started a connection after caller cancellation: opens=%d ctxErr=%v", gate.openCount(), ctx.Err())
		case <-time.After(eventsTestHangTimeout):
			t.Fatal("timed out waiting for canceled ReadEvents result")
		}
	})

	t.Run("deadline expires while final read waits for connection", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		gate := readEventsInstallConnectionGate(t, env.db, 3)
		actor := readEventsInstallControlledActor(t, env)
		ctx := newEventsTestDeadlineContext(context.Background())
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		readEventsCloseActorDone(actor)
		select {
		case <-gate.blocked:
		case <-time.After(eventsTestHangTimeout):
			t.Fatal("timed out waiting for final read connection acquisition")
		}
		ctx.expire(context.DeadlineExceeded)
		select {
		case result := <-ch:
			eventsTestRequireBaseProblem(t, result.err)
			if errors.Is(result.err, errActorStopped) {
				t.Errorf("error = %v, want context problem not errActorStopped", result.err)
			}
			if got := gate.openCount(); got != 4 {
				t.Errorf("connections opened = %d, want 4 with the fresh read", got)
			}
		case <-time.After(eventsTestHangTimeout):
			t.Fatal("ReadEvents ignored the caller deadline while the final read waited for a connection")
		}
	})

	t.Run("committed events returned when actor stops", func(t *testing.T) {
		env := newEventsTestEnvOnDB(t, newWALStoreTestDB(t), nil)
		readEventsAllowOverlappingConnections(t, env.db)
		hold := newReadEventsReadTxHold(t, env.db)
		ch := readEventsAsync(t, env.svc, context.Background(), EventsQuery{Target: "main", Wait: 30 * time.Second})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}
		hold.arm()
		// Timeout the wait so a stale page would otherwise be returned immediately.
		env.clk.Advance(30 * time.Second)
		hold.waitEntered(t)

		committed := eventsTestCommit(t, env, eventsTestDraft(env.clk.Now(), "before-stop"))
		stopCtx, stopCancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer stopCancel()
		if err := env.actor.stop(stopCtx); err != nil {
			t.Fatalf("stopping actor: %v", err)
		}
		hold.releaseRead()
		result := readEventsWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("ReadEvents after committed event and actor stop: %v", result.err)
		}
		if got, want := eventsTestIDs(result.page.Events), []int64{committed[0].ID}; !slices.Equal(got, want) {
			t.Errorf("event ids = %v, want %v", got, want)
		}
		if result.page.NextCursor != committed[0].ID || result.page.HasMore {
			t.Errorf("next_cursor=%d has_more=%v, want %d false", result.page.NextCursor, result.page.HasMore, committed[0].ID)
		}
	})
}

func TestReadEventsWaitReleasesConnectionAndNoMeterOnErrors(t *testing.T) {
	t.Run("wait releases database connection and lock", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		sqlDB, err := env.db.DB()
		if err != nil {
			t.Fatalf("reaching test connection pool: %v", err)
		}
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { sqlDB.SetMaxOpenConns(0) })

		ctx, cancel := context.WithTimeout(context.Background(), eventsTestHangTimeout)
		defer cancel()
		ch := readEventsAsync(t, env.svc, ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})
		if d := env.clk.waitForAfter(t); d != 30*time.Second {
			t.Fatalf("wait timer = %v, want 30s", d)
		}

		queryCtx, queryCancel := context.WithTimeout(context.Background(), time.Second)
		defer queryCancel()
		if err := env.db.WithContext(queryCtx).Transaction(func(tx *gorm.DB) error {
			res := tx.Table("train_targets").
				Where("repo = ? AND target = ?", env.repo, "main").
				UpdateColumn("updated", env.now.Add(time.Hour))
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return fmt.Errorf("updated rows = %d, want 1", res.RowsAffected)
			}
			return nil
		}); err != nil {
			t.Fatalf("database write while ReadEvents waits: %v", err)
		}

		env.clk.Advance(30 * time.Second)
		result := readEventsWaitResult(t, ch)
		if result.err != nil {
			t.Fatalf("ReadEvents wait: %v", result.err)
		}
	})

	t.Run("invalid parameter records no meter", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)
		_, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Wait: eventsMaxWait + time.Second})
		code, status, _ := eventsTestProblem(t, err)
		if code != "urn:devflow:invalid-argument" || status != 400 {
			t.Fatalf("error = %s status %d, want invalid-argument 400", code, status)
		}
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
	})

	t.Run("first read failure records no meter", func(t *testing.T) {
		env := newEventsTestEnv(t, nil)
		if err := env.db.Exec("DROP TABLE train_events").Error; err != nil {
			t.Fatalf("dropping train_events: %v", err)
		}
		meter := metrics.NewWaitMeter()
		ctx := metrics.WithWaitMeter(context.Background(), meter)
		_, err := env.svc.ReadEvents(ctx, EventsQuery{Target: "main", Wait: 30 * time.Second})
		eventsTestRequireBaseProblem(t, err)
		if got := meter.Total(); got != 0 {
			t.Errorf("meter total = %v, want 0", got)
		}
	})
}

func TestReadEventsReadOnlyTransaction(t *testing.T) {
	t.Run("queries run in read-only transactions without writes", func(t *testing.T) {
		cfg, gh := eventsTestParts(nil)
		env := eventsTestBuildEnv(t, newStoreTestDB(t), actorTestProject(7, "acme/app"), cfg, gh, nil)
		seeded := eventsTestSeed(t, env, 2)
		ghCallsBefore := gh.totalCalls()

		var (
			mu                        sync.Mutex
			insideTarget, insideEvent int
			outsideEvent              int
			writes                    []string
			removeOnce                sync.Once
		)
		recordQuery := func(queryDB *gorm.DB) {
			statement := queryDB.Statement.SQL.String()
			table := queryDB.Statement.Table
			isTarget := strings.Contains(table, "train_targets") || strings.Contains(statement, "train_targets")
			isEvent := strings.Contains(table, "train_events") || strings.Contains(statement, "train_events")
			if !isTarget && !isEvent {
				return
			}
			_, inTx := queryDB.Statement.ConnPool.(gorm.TxCommitter)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case isEvent && inTx:
				insideEvent++
			case isEvent && !inTx:
				outsideEvent++
			case isTarget && inTx:
				insideTarget++
			}
		}
		recordWrite := func(queryDB *gorm.DB) {
			mu.Lock()
			writes = append(writes, queryDB.Statement.Table)
			mu.Unlock()
		}
		const (
			queryCallback  = "test:readevents-readonly-query"
			createCallback = "test:readevents-readonly-create"
			updateCallback = "test:readevents-readonly-update"
			deleteCallback = "test:readevents-readonly-delete"
		)
		env.db.Callback().Query().After("gorm:query").Register(queryCallback, recordQuery)
		env.db.Callback().Create().Before("gorm:create").Register(createCallback, recordWrite)
		env.db.Callback().Update().Before("gorm:update").Register(updateCallback, recordWrite)
		env.db.Callback().Delete().Before("gorm:delete").Register(deleteCallback, recordWrite)
		remove := func() {
			removeOnce.Do(func() {
				env.db.Callback().Query().Remove(queryCallback)
				env.db.Callback().Create().Remove(createCallback)
				env.db.Callback().Update().Remove(updateCallback)
				env.db.Callback().Delete().Remove(deleteCallback)
			})
		}
		t.Cleanup(remove)

		page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
			Target: "main",
			Since:  readEventsInt64Ptr(0),
		})
		if err != nil {
			t.Fatalf("ReadEvents: %v", err)
		}
		if got, want := eventsTestIDs(page.Events), eventsTestIDs(seeded); !slices.Equal(got, want) {
			t.Errorf("event ids = %v, want %v", got, want)
		}
		remove()

		mu.Lock()
		gotInsideTarget, gotInsideEvent := insideTarget, insideEvent
		gotOutsideEvent := outsideEvent
		gotWrites := append([]string(nil), writes...)
		mu.Unlock()
		if gotInsideTarget < 2 {
			t.Errorf("target queries inside transaction = %d, want at least 2", gotInsideTarget)
		}
		if gotInsideEvent < 1 {
			t.Errorf("event queries inside transaction = %d, want at least 1", gotInsideEvent)
		}
		if gotOutsideEvent != 0 {
			t.Errorf("event queries outside transaction = %d, want 0", gotOutsideEvent)
		}
		if len(gotWrites) != 0 {
			t.Errorf("write callbacks = %v, want none", gotWrites)
		}
		if calls := gh.totalCalls(); calls != ghCallsBefore {
			t.Errorf("GitHub calls = %d, want unchanged from %d", calls, ghCallsBefore)
		}
		row, found, err := env.svc.store.targetByKey(env.db, env.repo, "main")
		if err != nil || !found {
			t.Fatalf("loading target after ReadEvents: found=%v err=%v", found, err)
		}
		if row.LastCursor != seeded[len(seeded)-1].ID {
			t.Errorf("persisted last_cursor = %d, want %d", row.LastCursor, seeded[len(seeded)-1].ID)
		}
		var count int64
		if err := env.db.Table("train_events").Where("repo = ? AND target = ?", env.repo, "main").Count(&count).Error; err != nil {
			t.Fatalf("counting events after ReadEvents: %v", err)
		}
		if count != int64(len(seeded)) {
			t.Errorf("persisted event count = %d, want %d", count, len(seeded))
		}
	})

	t.Run("reads under write lock", func(t *testing.T) {
		env := newEventsTestEnvOnDB(t, newWALStoreTestDB(t), nil)
		seeded := eventsTestSeed(t, env, 1)
		readOnlyHoldWALWriteLock(t, env.db, env.repo, "main")
		var page EventsPage
		readOnlyCallUnderWriteLock(t, "ReadEvents", func(ctx context.Context) error {
			var err error
			page, err = env.svc.ReadEvents(ctx, EventsQuery{
				Target: "main",
				Since:  readEventsInt64Ptr(0),
			})
			return err
		})
		if len(page.Events) != 1 || page.Events[0].ID != seeded[0].ID {
			t.Errorf("events = %+v, want one event %d", page.Events, seeded[0].ID)
		}
		if page.NextCursor != seeded[0].ID || page.HasMore {
			t.Errorf("next_cursor=%d has_more=%v, want %d false", page.NextCursor, page.HasMore, seeded[0].ID)
		}
	})
}

func TestReadEventsProjectIsolation(t *testing.T) {
	db := newStoreTestDB(t)
	cfg, gh := eventsTestParts(nil)
	envA := eventsTestBuildEnv(t, db, actorTestProject(7, "acme/one"), cfg, gh, nil)
	envB := eventsTestBuildEnv(t, db, actorTestProject(8, "acme/two"), cfg, gh, nil)
	if envA.repo == envB.repo {
		t.Fatalf("project keys = %q and %q, want distinct", envA.repo, envB.repo)
	}
	ghCallsBefore := gh.totalCalls()

	a1, _ := storeTestAppend(t, db, envA.svc.store, envA.repo, "main", eventsTestDraft(envA.now, "a-1"))
	b1, _ := storeTestAppend(t, db, envB.svc.store, envB.repo, "main", eventsTestDraft(envB.now, "b-1"))
	a2, _ := storeTestAppend(t, db, envA.svc.store, envA.repo, "main", eventsTestDraft(envA.now.Add(time.Second), "a-2"))
	b2, _ := storeTestAppend(t, db, envB.svc.store, envB.repo, "main", eventsTestDraft(envB.now.Add(time.Second), "b-2"))
	if got, want := []int64{a1[0].ID, b1[0].ID, a2[0].ID, b2[0].ID}, []int64{1, 2, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("interleaved global event ids = %v, want %v", got, want)
	}

	readPage := func(t *testing.T, env *eventsTestEnv, q EventsQuery) EventsPage {
		t.Helper()
		page, err := env.svc.ReadEvents(context.Background(), q)
		if err != nil {
			t.Fatalf("ReadEvents(%+v): %v", q, err)
		}
		return page
	}

	pageA := readPage(t, envA, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	if got, want := eventsTestIDs(pageA.Events), []int64{a1[0].ID, a2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project A events = %v, want %v", got, want)
	}
	if pageA.NextCursor != a2[0].ID || pageA.HasMore {
		t.Errorf("project A next_cursor=%d has_more=%v", pageA.NextCursor, pageA.HasMore)
	}
	if len(pageA.Events) != 2 || pageA.Events[0].Reason != "a-1" || pageA.Events[1].Reason != "a-2" {
		t.Errorf("project A payloads = %+v, want a-1 and a-2", pageA.Events)
	}

	pageB := readPage(t, envB, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	if got, want := eventsTestIDs(pageB.Events), []int64{b1[0].ID, b2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project B events = %v, want %v", got, want)
	}
	if pageB.NextCursor != b2[0].ID || pageB.HasMore {
		t.Errorf("project B next_cursor=%d has_more=%v", pageB.NextCursor, pageB.HasMore)
	}
	if len(pageB.Events) != 2 || pageB.Events[0].Reason != "b-1" || pageB.Events[1].Reason != "b-2" {
		t.Errorf("project B payloads = %+v, want b-1 and b-2", pageB.Events)
	}

	pageAGap := readPage(t, envA, EventsQuery{Target: "main", Since: readEventsInt64Ptr(b1[0].ID)})
	if got, want := eventsTestIDs(pageAGap.Events), []int64{a2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project A events after shared cursor = %v, want %v", got, want)
	}
	pageBGap := readPage(t, envB, EventsQuery{Target: "main", Since: readEventsInt64Ptr(a1[0].ID)})
	if got, want := eventsTestIDs(pageBGap.Events), []int64{b1[0].ID, b2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project B events after shared cursor = %v, want %v", got, want)
	}

	omittedB := readPage(t, envB, EventsQuery{Target: "main"})
	if len(omittedB.Events) != 0 || omittedB.NextCursor != b2[0].ID || omittedB.HasMore {
		t.Errorf("project B nil since = %+v, want empty at %d", omittedB, b2[0].ID)
	}

	eventsTestDeleteEventsThrough(t, db, envA.svc.store, envA.repo, "main", a2[0].ID)
	_, err := envA.svc.ReadEvents(context.Background(), EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	code, status, ext := eventsTestProblem(t, err)
	if code != "urn:devflow:cursor-expired" || status != 410 {
		t.Fatalf("project A expired cursor = %s status %d, want cursor-expired 410", code, status)
	}
	if ext["oldest_supported_cursor"] != a2[0].ID || ext["latest_cursor"] != a2[0].ID {
		t.Errorf("project A expired extensions = %v, want oldest and latest %d", ext, a2[0].ID)
	}
	pageBAfterDelete := readPage(t, envB, EventsQuery{Target: "main", Since: readEventsInt64Ptr(0)})
	if got, want := eventsTestIDs(pageBAfterDelete.Events), []int64{b1[0].ID, b2[0].ID}; !slices.Equal(got, want) {
		t.Errorf("project B events after project A cleanup = %v, want %v", got, want)
	}
	pageAEmpty := readPage(t, envA, EventsQuery{Target: "main", Since: readEventsInt64Ptr(a2[0].ID)})
	if len(pageAEmpty.Events) != 0 || pageAEmpty.NextCursor != a2[0].ID || pageAEmpty.HasMore {
		t.Errorf("project A at latest after cleanup = %+v, want empty at %d", pageAEmpty, a2[0].ID)
	}
	if calls := gh.totalCalls(); calls != ghCallsBefore {
		t.Errorf("GitHub calls = %d, want unchanged from %d", calls, ghCallsBefore)
	}
}

func TestReadEventsSixteenEventKindsAndInternalColumns(t *testing.T) {
	env := newEventsTestEnv(t, nil)
	seg := segmentRow{
		Repo:        env.repo,
		Target:      "main",
		Branch:      "train/main/meta",
		Kind:        "segment",
		Base:        "base",
		Head:        "seg-head",
		Tag:         "tag",
		RequestedBy: "tester",
		State:       "accepted",
		AcceptedAt:  env.now,
	}
	if err := env.svc.store.insertSegment(env.db, &seg); err != nil {
		t.Fatalf("inserting segment: %v", err)
	}

	types := []string{
		eventTypeSegmentAccepted, eventTypeSegmentRetryRequested, eventTypeRunStarted, eventTypeRunFinished,
		eventTypeSegmentFailed, eventTypeSegmentPassed, eventTypeSegmentVoided, eventTypeSegmentBlocked,
		eventTypeSegmentLanded, eventTypeTargetBreakageOpened, eventTypeTargetBreakageClosed, eventTypeTargetPaused,
		eventTypeTargetResumed, eventTypeTargetChangedExternally, eventTypeTargetMissing, eventTypeTargetCapacityAvailable,
	}
	at := env.now
	drafts := []EventDraft{
		{Type: eventTypeSegmentAccepted, At: at.Add(0 * time.Second), Payload: SegmentAcceptedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, Kind: "segment", Branch: "train/main/meta",
			Base: "base", Head: "seg-head", Tag: "tag", RequestedBy: "tester",
		}},
		{Type: eventTypeSegmentRetryRequested, At: at.Add(1 * time.Second), Payload: SegmentRetryRequestedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RequestedBy: "tester", RunIDs: []int64{1},
		}},
		{Type: eventTypeRunStarted, At: at.Add(2 * time.Second), Payload: RunStartedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunID: 10, RunURL: "https://example.test/run/10",
			Trigger: "initial", StartedAt: at,
		}},
		{Type: eventTypeRunFinished, At: at.Add(3 * time.Second), Payload: RunFinishedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunID: 10, RunURL: "https://example.test/run/10",
			Verdict: "passed", Conclusion: "success", StartedAt: at, EndedAt: at.Add(time.Minute),
			FailedJobs: []string{}, FailedTests: []string{},
		}},
		{Type: eventTypeSegmentFailed, At: at.Add(4 * time.Second), Payload: SegmentFailedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunIDs: []int64{10},
			Failure: FailureEvidence{Checks: []FailureCheck{}, DiffFiles: []string{}, DiffFileCount: 0, Attempts: 1},
		}},
		{Type: eventTypeSegmentPassed, At: at.Add(5 * time.Second), Payload: SegmentPassedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, RunIDs: []int64{10}, AcceptedFailure: true, Reason: "flaky",
		}},
		{Type: eventTypeSegmentVoided, At: at.Add(6 * time.Second), Payload: SegmentVoidedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, Branch: "train/main/meta", Head: "seg-head",
			Reason: "superseded", ReasonDetail: "", By: "tester", NextBase: "base",
		}},
		{Type: eventTypeSegmentBlocked, At: at.Add(7 * time.Second), Payload: SegmentBlockedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, BlockedBy: "", Detail: "",
		}},
		{Type: eventTypeSegmentLanded, At: at.Add(8 * time.Second), Payload: SegmentLandedPayload{
			Target: "main", SchemaVersion: 1, SegmentID: seg.ID, Base: "base", Head: "seg-head",
			LandedAt: at.Add(2 * time.Minute), DurationSeconds: 120,
		}},
		{Type: eventTypeTargetBreakageOpened, At: at.Add(9 * time.Second), Payload: TargetBreakageOpenedPayload{
			Target: "main", SchemaVersion: 1, Since: at, Failing: []FailureCheck{}, LastPassed: "base",
		}},
		{Type: eventTypeTargetBreakageClosed, At: at.Add(10 * time.Second), Payload: TargetBreakageClosedPayload{
			Target: "main", SchemaVersion: 1, Since: at, ClosedAt: at.Add(time.Minute),
			FixedBy: FixedBy{SegmentID: seg.ID, Head: "seg-head"},
		}},
		{Type: eventTypeTargetPaused, At: at.Add(11 * time.Second), Payload: TargetPausedPayload{
			Target: "main", SchemaVersion: 1, Since: at, Reason: "pause", RequestedBy: "tester",
		}},
		{Type: eventTypeTargetResumed, At: at.Add(12 * time.Second), Payload: TargetResumedPayload{
			Target: "main", SchemaVersion: 1, Since: at, Reason: "go", RequestedBy: "tester",
		}},
		{Type: eventTypeTargetChangedExternally, At: at.Add(13 * time.Second), Payload: TargetChangedExternallyPayload{
			Target: "main", SchemaVersion: 1, PreviousHead: "prev", NewHead: "next", VoidedSegments: []int64{},
		}},
		{Type: eventTypeTargetMissing, At: at.Add(14 * time.Second), Payload: TargetMissingPayload{
			Target: "main", SchemaVersion: 1, LastHead: "next", VoidedSegments: []int64{},
		}},
		{Type: eventTypeTargetCapacityAvailable, At: at.Add(15 * time.Second), Payload: TargetCapacityAvailablePayload{
			Target: "main", SchemaVersion: 1, Open: 0, Capacity: 0,
		}},
	}
	seeded, _ := storeTestAppend(t, env.db, env.svc.store, env.repo, "main", drafts...)

	rows := eventMetadataRows(t, env.db, env.repo, "main")
	if len(rows) != len(drafts) {
		t.Fatalf("stored event rows = %d, want %d", len(rows), len(drafts))
	}
	if rows[0].SegmentBranch != "train/main/meta" || rows[0].SegmentHead != "seg-head" {
		t.Errorf("first row internal columns = (%q, %q), want populated", rows[0].SegmentBranch, rows[0].SegmentHead)
	}

	page, err := env.svc.ReadEvents(context.Background(), EventsQuery{
		Target: "main",
		Since:  readEventsInt64Ptr(0),
		Limit:  100,
	})
	if err != nil {
		t.Fatalf("ReadEvents all kinds: %v", err)
	}
	if len(page.Events) != len(types) {
		t.Fatalf("events = %d, want %d", len(page.Events), len(types))
	}
	if page.HasMore || page.NextCursor != seeded[len(seeded)-1].ID {
		t.Errorf("next_cursor=%d has_more=%v, want %d false", page.NextCursor, page.HasMore, seeded[len(seeded)-1].ID)
	}
	for i, wantType := range types {
		event := page.Events[i]
		if event.Type != wantType {
			t.Errorf("event %d type = %q, want %q", i, event.Type, wantType)
		}
		if event.ID != seeded[i].ID {
			t.Errorf("event %d id = %d, want %d", i, event.ID, seeded[i].ID)
		}
		if event.Target != "main" || event.SchemaVersion != 1 || event.At.IsZero() {
			t.Errorf("event %d envelope = target %q schema %d at %v", i, event.Target, event.SchemaVersion, event.At)
		}
		eventMetadataAssertNoInternalFields(t, event)
		raw, marshalErr := json.Marshal(event)
		if marshalErr != nil {
			t.Fatalf("marshalling event %d: %v", i, marshalErr)
		}
		var fields map[string]json.RawMessage
		if unmarshalErr := json.Unmarshal(raw, &fields); unmarshalErr != nil {
			t.Fatalf("decoding event %d JSON: %v", i, unmarshalErr)
		}
		for _, key := range []string{"id", "type", "at", "target", "schema_version"} {
			if _, ok := fields[key]; !ok {
				t.Errorf("event %d JSON lacks envelope field %q", i, key)
			}
		}
	}

	got := page.Events
	if got[0].SegmentID != seg.ID || got[0].Kind != "segment" || got[0].Branch != "train/main/meta" || got[0].RequestedBy != "tester" {
		t.Errorf("segment_accepted = %+v", got[0])
	}
	if got[1].SegmentID != seg.ID || !slices.Equal(got[1].RunIDs, []int64{1}) || got[1].RequestedBy != "tester" {
		t.Errorf("segment_retry_requested = %+v", got[1])
	}
	if got[2].SegmentID != seg.ID || got[2].RunID != 10 || got[2].RunURL != "https://example.test/run/10" ||
		got[2].Trigger != "initial" || !got[2].StartedAt.Equal(at) {
		t.Errorf("run_started = %+v", got[2])
	}
	if got[3].SegmentID != seg.ID || got[3].RunID != 10 || got[3].Verdict != "passed" || got[3].Conclusion != "success" {
		t.Errorf("run_finished = %+v", got[3])
	}
	if got[4].SegmentID != seg.ID || got[4].Failure == nil || !slices.Equal(got[4].RunIDs, []int64{10}) {
		t.Errorf("segment_failed = %+v", got[4])
	}
	if got[5].SegmentID != seg.ID || !got[5].AcceptedFailure || got[5].Reason != "flaky" || !slices.Equal(got[5].RunIDs, []int64{10}) {
		t.Errorf("segment_passed = %+v", got[5])
	}
	if got[6].SegmentID != seg.ID || got[6].Branch != "train/main/meta" || got[6].Head != "seg-head" ||
		got[6].Reason != "superseded" || got[6].By != "tester" || got[6].NextBase != "base" {
		t.Errorf("segment_voided = %+v", got[6])
	}
	if got[7].SegmentID != seg.ID || got[7].BlockedBy != "" || got[7].Detail != "" {
		t.Errorf("segment_blocked = %+v, want zero blocked_by/detail", got[7])
	}
	if got[8].SegmentID != seg.ID || !got[8].LandedAt.Equal(at.Add(2*time.Minute)) || got[8].DurationSeconds != 120 {
		t.Errorf("segment_landed = %+v", got[8])
	}
	if !got[9].Since.Equal(at) || got[9].LastPassed != "base" || got[9].Failing == nil || len(got[9].Failing) != 0 {
		t.Errorf("target_breakage_opened = %+v", got[9])
	}
	if !got[10].Since.Equal(at) || !got[10].ClosedAt.Equal(at.Add(time.Minute)) ||
		got[10].FixedBy == nil || got[10].FixedBy.SegmentID != seg.ID || got[10].FixedBy.Head != "seg-head" {
		t.Errorf("target_breakage_closed = %+v", got[10])
	}
	if got[11].Reason != "pause" || got[11].RequestedBy != "tester" || !got[11].Since.Equal(at) {
		t.Errorf("target_paused = %+v", got[11])
	}
	if got[12].Reason != "go" || got[12].RequestedBy != "tester" || !got[12].Since.Equal(at) {
		t.Errorf("target_resumed = %+v", got[12])
	}
	if got[13].PreviousHead != "prev" || got[13].NewHead != "next" || got[13].VoidedSegments == nil || len(got[13].VoidedSegments) != 0 {
		t.Errorf("target_changed_externally = %+v", got[13])
	}
	if got[14].LastHead != "next" || got[14].VoidedSegments == nil || len(got[14].VoidedSegments) != 0 {
		t.Errorf("target_missing = %+v", got[14])
	}
	if got[15].SegmentID != 0 || got[15].Open != 0 || got[15].Capacity != 0 || got[15].Target != "main" {
		t.Errorf("target_capacity_available = %+v, want zero open/capacity and no segment", got[15])
	}

	blockedRaw, err := json.Marshal(got[7])
	if err != nil {
		t.Fatalf("marshalling segment_blocked: %v", err)
	}
	var blockedFields map[string]json.RawMessage
	if err := json.Unmarshal(blockedRaw, &blockedFields); err != nil {
		t.Fatalf("decoding segment_blocked: %v", err)
	}
	if string(blockedFields["blocked_by"]) != `""` {
		t.Errorf("segment_blocked blocked_by = %s, want empty string", blockedFields["blocked_by"])
	}
	if string(blockedFields["detail"]) != `""` {
		t.Errorf("segment_blocked detail = %s, want empty string", blockedFields["detail"])
	}
	if _, ok := blockedFields["segment_id"]; !ok {
		t.Errorf("segment_blocked JSON lacks segment_id: %s", blockedRaw)
	}

	capacityRaw, err := json.Marshal(got[15])
	if err != nil {
		t.Fatalf("marshalling target_capacity_available: %v", err)
	}
	var capacityFields map[string]json.RawMessage
	if err := json.Unmarshal(capacityRaw, &capacityFields); err != nil {
		t.Fatalf("decoding target_capacity_available: %v", err)
	}
	if string(capacityFields["open"]) != "0" || string(capacityFields["capacity"]) != "0" {
		t.Errorf("target_capacity_available open/capacity = %s/%s, want zero values", capacityFields["open"], capacityFields["capacity"])
	}
	if _, ok := capacityFields["segment_id"]; ok {
		t.Errorf("target_capacity_available JSON includes segment_id: %s", capacityRaw)
	}
	if _, ok := capacityFields["branch"]; ok {
		t.Errorf("target_capacity_available JSON includes branch: %s", capacityRaw)
	}
}

// TestReadEventsMethodExpressions freezes the I-11 Service method signatures.
func TestReadEventsMethodExpressions(t *testing.T) {
	var _ func(*Service, context.Context, StatusRequest) (StatusResponse, int64, error) = (*Service).StatusWithCursor
	var _ func(*Service, context.Context, EventsQuery) (EventsPage, error) = (*Service).ReadEvents
}

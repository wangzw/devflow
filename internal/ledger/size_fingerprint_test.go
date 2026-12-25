package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

// TestSizeFingerprintCoversReadyRows checks ready fields, state transitions,
// deletion, and project isolation.
func TestSizeFingerprintCoversReadyRows(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "1111111"})
	landed := e.event("architect-a", newEvent{Item: unit, Event: EventLanded, Commit: "2222222"})
	fp := func() string {
		t.Helper()
		got, err := e.f.svc.SizeFingerprint(e.f.db, e.project, 0)
		if err != nil {
			t.Fatalf("SizeFingerprint: %v", err)
		}
		return got
	}
	update := func(event EventID, values map[string]any) {
		t.Helper()
		if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", event).Updates(values).Error; err != nil {
			t.Fatalf("updating size row for event %d: %v", event, err)
		}
	}

	pending := fp()
	if pending == "" {
		t.Fatal("SizeFingerprint returned empty string")
	}
	if again := fp(); again != pending {
		t.Fatalf("SizeFingerprint changed on repeat: %q -> %q", pending, again)
	}

	update(submitted, map[string]any{
		"state": string(SizeReady), "base": "b0b0b0b0", "base_derived": true, "commits": 2,
		"code_files": 1, "code_added": 5, "code_deleted": 1,
		"test_files": 1, "test_added": 3, "test_deleted": 0,
		"docs_files": 0, "docs_added": 0, "docs_deleted": 0,
		"generated_files": 0, "generated_added": 0, "generated_deleted": 0,
	})
	ready := fp()
	if ready == pending {
		t.Error("making a size ready did not change SizeFingerprint")
	}
	update(submitted, map[string]any{"code_added": 9})
	changed := fp()
	if changed == ready {
		t.Error("changing size values did not change SizeFingerprint")
	}

	// A second project's ready size does not change project one's fingerprint.
	project2 := e.f.external.addProject("example/other")
	item2 := itemRow{ProjectID: project2, Kind: KindUnit, Title: "other unit"}
	if err := e.f.db.Create(&item2).Error; err != nil {
		t.Fatalf("creating other project item: %v", err)
	}
	event2 := eventRow{ItemID: item2.ID, Position: 1, At: time.Now().UTC(), Event: EventSubmitted, Commit: "3333333"}
	if err := e.f.db.Create(&event2).Error; err != nil {
		t.Fatalf("creating other project event: %v", err)
	}
	if err := e.f.db.Create(&sizeRow{EventID: event2.ID, State: SizeReady, Base: "a0a0a0a0"}).Error; err != nil {
		t.Fatalf("creating other project size: %v", err)
	}
	if got := fp(); got != changed {
		t.Errorf("other project size changed project one fingerprint: %q -> %q", changed, got)
	}
	other, err := e.f.svc.SizeFingerprint(e.f.db, project2, 0)
	if err != nil {
		t.Fatalf("SizeFingerprint for other project: %v", err)
	}
	if other == changed || other == "" {
		t.Errorf("other project fingerprint = %q, want distinct non-empty value", other)
	}
	batch, err := e.f.svc.SizeFingerprints(e.f.db, []external.ProjectID{e.project, project2, e.project}, 0)
	if err != nil {
		t.Fatalf("SizeFingerprints: %v", err)
	}
	if len(batch) != 2 || batch[e.project] != changed || batch[project2] != other {
		t.Errorf("SizeFingerprints = %+v, want project %d=%q and project %d=%q",
			batch, e.project, changed, project2, other)
	}

	update(submitted, map[string]any{"state": string(SizeNoCommits)})
	if got := fp(); got == changed {
		t.Error("removing ready state did not change SizeFingerprint")
	}
	update(submitted, map[string]any{"state": string(SizeReady)})
	if got := fp(); got != changed {
		t.Errorf("restoring ready state changed SizeFingerprint: %q -> %q", changed, got)
	}
	if err := e.f.db.Where("event_id = ?", submitted).Delete(&sizeRow{}).Error; err != nil {
		t.Fatalf("deleting size row: %v", err)
	}
	if got := fp(); got == changed {
		t.Error("deleting the ready row did not change SizeFingerprint")
	}
	update(landed, map[string]any{"state": string(SizeReady), "base": "c0c0c0c0"})
	deletedEvent := fp()
	if err := e.f.db.Model(&eventRow{}).Where("id = ?", landed).Update("deleted_at", time.Now().UTC()).Error; err != nil {
		t.Fatalf("marking event deleted: %v", err)
	}
	if got := fp(); got == deletedEvent {
		t.Error("deleting the event did not change SizeFingerprint")
	}
}

// TestSizeFingerprintBaselineFilter checks only ready rows after the baseline
// contribute to the fingerprint so a lagging baseline does not rescan history.
func TestSizeFingerprintBaselineFilter(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	first := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "1111111"})
	second := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "2222222"})
	for _, id := range []EventID{first, second} {
		if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", id).Updates(map[string]any{
			"state": string(SizeReady), "base": "b0b0b0b0", "code_added": 1,
		}).Error; err != nil {
			t.Fatalf("making size of event %d ready: %v", id, err)
		}
	}
	fp := func(after EventID) string {
		t.Helper()
		got, err := e.f.svc.SizeFingerprint(e.f.db, e.project, after)
		if err != nil {
			t.Fatalf("SizeFingerprint(after=%d): %v", after, err)
		}
		return got
	}
	update := func(event EventID, values map[string]any) {
		t.Helper()
		if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", event).Updates(values).Error; err != nil {
			t.Fatalf("updating size row for event %d: %v", event, err)
		}
	}

	all := fp(0)
	afterFirst := fp(first)
	if all == afterFirst {
		t.Fatalf("baseline excluding the first ready row did not change fingerprint: %q", all)
	}
	update(first, map[string]any{"code_added": 50})
	if got := fp(first); got != afterFirst {
		t.Errorf("changing a ready row at or before the baseline changed fingerprint: %q -> %q", afterFirst, got)
	}
	if got := fp(0); got == all {
		t.Error("changing a ready row after baseline zero did not change fingerprint")
	}
	changeBeforeSecond := fp(first)
	update(second, map[string]any{"code_added": 70})
	if got := fp(first); got == changeBeforeSecond {
		t.Error("changing the ready row after the baseline did not change fingerprint")
	}
	empty := fp(second)
	if got := fp(second); got != empty {
		t.Errorf("fingerprint after the last event changed: %q -> %q", empty, got)
	}
	update(second, map[string]any{"code_added": 90})
	if got := fp(second); got != empty {
		t.Errorf("changing a ready row at or before the baseline changed empty fingerprint: %q -> %q", empty, got)
	}
}

// TestSizeFingerprintQueryFailure checks a canceled context is returned as a
// cancellation error instead of an empty fingerprint.
func TestSizeFingerprintQueryFailure(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := e.f.svc.SizeFingerprint(e.f.db.WithContext(ctx), e.project, 0)
	if !errors.Is(err, context.Canceled) || got != "" {
		t.Errorf("SizeFingerprint with canceled context = (%q, %v), want (empty, context canceled)", got, err)
	}
}

func TestTransactionCanceled(t *testing.T) {
	t.Parallel()
	active := context.Background()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	txWith := func(ctx context.Context) *gorm.DB {
		return &gorm.DB{Statement: &gorm.Statement{Context: ctx}}
	}
	closedRows := func() error {
		return fmt.Errorf("ledger: fingerprinting change sizes: %w", errors.New("sql: Rows are closed"))
	}
	cases := []struct {
		name string
		tx   *gorm.DB
		err  error
		want bool
	}{
		{"nil error", txWith(canceled), nil, false},
		{"nil transaction", nil, closedRows(), false},
		{"nil statement", &gorm.DB{}, closedRows(), false},
		{"nil context", &gorm.DB{Statement: &gorm.Statement{}}, closedRows(), false},
		{"active context closed rows", txWith(active), closedRows(), false},
		{"active context cancellation error", txWith(active), context.Canceled, false},
		{"canceled context wrapped cancellation", txWith(canceled), fmt.Errorf("ledger: loading: %w", context.Canceled), true},
		{"canceled context cancellation", txWith(canceled), context.Canceled, true},
		{"canceled context wrapped deadline", txWith(canceled), fmt.Errorf("ledger: loading: %w", context.DeadlineExceeded), true},
		{"canceled context wrapped tx done", txWith(canceled), fmt.Errorf("ledger: loading: %w", sql.ErrTxDone), true},
		{"canceled context closed rows", txWith(canceled), closedRows(), true},
		{"canceled context plain failure", txWith(canceled), errors.New("plain failure"), false},
		{"canceled context injected query failure", txWith(canceled), errors.New("fingerprint query injected failure"), false},
		{"deadline context deadline exceeded", txWith(expired), fmt.Errorf("ledger: loading: %w", context.DeadlineExceeded), true},
		{"deadline context closed rows", txWith(expired), closedRows(), true},
		{"deadline context plain failure", txWith(expired), errors.New("plain failure"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := transactionCanceled(tc.tx, tc.err); got != tc.want {
				t.Errorf("transactionCanceled = %v, want %v (err %v)", got, tc.want, tc.err)
			}
		})
	}
}

func TestSizeFingerprintQueryFailureLogsError(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	other := e.f.external.addProject("example/other")

	var logBuf bytes.Buffer
	e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	const callbackName = "ledger-test-fail-fingerprint-query"
	if err := e.f.db.Callback().Row().Before("gorm:row").Register(callbackName, func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "FROM event_sizes") {
			tx.AddError(errors.New("fingerprint query injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering fingerprint query failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Row().Remove(callbackName); err != nil {
			t.Errorf("removing fingerprint query failure: %v", err)
		}
	})
	decode := func() map[string]any {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
		if len(lines) != 1 || lines[0] == "" {
			t.Fatalf("failed SizeFingerprints log lines = %q, want one ERROR record", logBuf.String())
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
			t.Fatalf("decoding SizeFingerprints log %q: %v", lines[0], err)
		}
		return record
	}
	after := EventID(7)

	var batch map[external.ProjectID]string
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var readErr error
		batch, readErr = e.f.svc.SizeFingerprints(tx, []external.ProjectID{e.project, other}, after)
		return readErr
	})
	if err == nil || !strings.Contains(err.Error(), "fingerprint query injected failure") || batch != nil {
		t.Errorf("SizeFingerprints with failed query = (%+v, %v), want nil and injected failure", batch, err)
	}
	record := decode()
	if record["level"] != "ERROR" || record["msg"] != "ledger: fingerprinting change sizes failed" {
		t.Errorf("SizeFingerprints log = %v, want ERROR fingerprinting change sizes failed", record)
	}
	if got, ok := record["after"].(float64); !ok || got != float64(after) {
		t.Errorf("SizeFingerprints log after = %v, want %d", record["after"], after)
	}
	projects, ok := record["projects"].([]any)
	if !ok || len(projects) != 2 || projects[0] != float64(e.project) || projects[1] != float64(other) {
		t.Errorf("SizeFingerprints log projects = %v, want [%d %d]", record["projects"], e.project, other)
	}
	if _, exists := record["project"]; exists {
		t.Errorf("SizeFingerprints log has project attribute: %v", record)
	}
	if text, _ := record["error"].(string); !strings.Contains(text, "fingerprint query injected failure") {
		t.Errorf("SizeFingerprints log error = %v, want fingerprint query injected failure", record["error"])
	}

	logBuf.Reset()
	var one string
	err = dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var readErr error
		one, readErr = e.f.svc.SizeFingerprint(tx, e.project, after)
		return readErr
	})
	if err == nil || !strings.Contains(err.Error(), "fingerprint query injected failure") || one != "" {
		t.Errorf("SizeFingerprint with failed query = (%q, %v), want empty and injected failure", one, err)
	}
	record = decode()
	if record["level"] != "ERROR" || record["msg"] != "ledger: fingerprinting change sizes failed" {
		t.Errorf("SizeFingerprint log = %v, want ERROR fingerprinting change sizes failed", record)
	}
	if got, ok := record["project"].(float64); !ok || got != float64(e.project) {
		t.Errorf("SizeFingerprint log project = %v, want %d", record["project"], e.project)
	}
	if got, ok := record["after"].(float64); !ok || got != float64(after) {
		t.Errorf("SizeFingerprint log after = %v, want %d", record["after"], after)
	}
	if _, exists := record["projects"]; exists {
		t.Errorf("SizeFingerprint log has projects attribute: %v", record)
	}
	if text, _ := record["error"].(string); !strings.Contains(text, "fingerprint query injected failure") {
		t.Errorf("SizeFingerprint log error = %v, want fingerprint query injected failure", record["error"])
	}
}

type sizeDeadlineContext struct {
	done    chan struct{}
	expired atomic.Bool
	err     atomic.Pointer[error]
}

func newSizeDeadlineContext() *sizeDeadlineContext {
	return &sizeDeadlineContext{done: make(chan struct{})}
}

func (*sizeDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *sizeDeadlineContext) Done() <-chan struct{} { return c.done }

func (c *sizeDeadlineContext) Err() error {
	select {
	case <-c.done:
		return *c.err.Load()
	default:
		return nil
	}
}

func (*sizeDeadlineContext) Value(any) any { return nil }

func (c *sizeDeadlineContext) expire() {
	if !c.expired.CompareAndSwap(false, true) {
		return
	}
	err := context.DeadlineExceeded
	c.err.Store(&err)
	close(c.done)
}

func newReadySizeEnv(t *testing.T) *sizeEnv {
	t.Helper()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: "c1c1c1c1"})
	if err := e.f.db.Model(&sizeRow{}).Where("event_id = ?", submitted).Updates(map[string]any{
		"state": string(SizeReady), "base": "b0b0b0b0", "code_added": 1,
	}).Error; err != nil {
		t.Fatalf("making size of event %d ready: %v", submitted, err)
	}
	return e
}

func installCancelSizeFingerprintQuery(t *testing.T, e *sizeEnv, expire func()) {
	t.Helper()
	const callbackName = "ledger-test-cancel-size-fingerprint"
	if err := e.f.db.Callback().Row().After("gorm:row").Register(callbackName, func(tx *gorm.DB) {
		if !strings.Contains(tx.Statement.SQL.String(), "FROM event_sizes") {
			return
		}
		rows, ok := tx.Statement.Dest.(*sql.Rows)
		if !ok {
			t.Errorf("fingerprint row query destination = %T, want *sql.Rows", tx.Statement.Dest)
			return
		}
		expire()
		waitCanceledSizeRows(t, rows)
	}); err != nil {
		t.Fatalf("registering fingerprint cancellation callback: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Row().Remove(callbackName); err != nil {
			t.Errorf("removing fingerprint cancellation callback: %v", err)
		}
	})
}

func waitCanceledSizeRows(t *testing.T, rows *sql.Rows) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for rows.Err() == nil {
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for canceled fingerprint rows to close")
		default:
			runtime.Gosched()
		}
	}
}

func requireNoCanceledSizeFingerprintLog(t *testing.T, logBuf *bytes.Buffer) {
	t.Helper()
	if text := logBuf.String(); strings.Contains(text, `"level":"ERROR"`) ||
		strings.Contains(text, "ledger: fingerprinting change sizes failed") {
		t.Errorf("cancellation wrote failure log: %q", text)
	}
}

// TestSizeFingerprintCancellationDoesNotLogError checks that cancelling the
// transaction context while the fingerprint rows are open is reported as a
// cancellation error without a failure log, rather than returning a partial
// fingerprint.
func TestSizeFingerprintCancellationDoesNotLogError(t *testing.T) {
	t.Parallel()
	t.Run("canceled", func(t *testing.T) {
		e := newReadySizeEnv(t)
		var logBuf bytes.Buffer
		e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		installCancelSizeFingerprintQuery(t, e, cancel)

		var got map[external.ProjectID]string
		err := dbtx.Read(ctx, e.f.db, func(tx *gorm.DB) error {
			var readErr error
			got, readErr = e.f.svc.SizeFingerprints(tx, []external.ProjectID{e.project}, 0)
			return readErr
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("SizeFingerprints read error = %v, want context.Canceled", err)
		}
		if got != nil {
			t.Errorf("SizeFingerprints returned partial result %+v", got)
		}
		requireNoCanceledSizeFingerprintLog(t, &logBuf)
	})

	t.Run("deadline", func(t *testing.T) {
		e := newReadySizeEnv(t)
		var logBuf bytes.Buffer
		e.f.svc.logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		ctx := newSizeDeadlineContext()
		installCancelSizeFingerprintQuery(t, e, ctx.expire)

		var got map[external.ProjectID]string
		err := dbtx.Read(ctx, e.f.db, func(tx *gorm.DB) error {
			var readErr error
			got, readErr = e.f.svc.SizeFingerprints(tx, []external.ProjectID{e.project}, 0)
			return readErr
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("SizeFingerprints read error = %v, want context.DeadlineExceeded", err)
		}
		if got != nil {
			t.Errorf("SizeFingerprints returned partial result %+v", got)
		}
		requireNoCanceledSizeFingerprintLog(t, &logBuf)
	})
}

func seedReadySizeRows(t testing.TB, e *sizeEnv, project external.ProjectID, count int) EventID {
	t.Helper()
	item := itemRow{ProjectID: project, Kind: KindUnit, Title: fmt.Sprintf("%d ready rows", count)}
	if err := e.f.db.Create(&item).Error; err != nil {
		t.Fatalf("creating item for ready rows: %v", err)
	}
	at := time.Now().UTC()
	const chunk = 500
	for start := 0; start < count; start += chunk {
		n := min(chunk, count-start)
		firstPosition := start + 1
		lastPosition := start + n
		if err := e.f.db.Exec(`
			WITH RECURSIVE seq(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM seq WHERE x < ?)
			INSERT INTO events (item_id, position, at, event, "commit")
			SELECT ?, ? - 1 + x, ?, 'submitted', 'c1c1c1c1' FROM seq
		`, n, int64(item.ID), firstPosition, at).Error; err != nil {
			t.Fatalf("creating events %d to %d: %v", firstPosition, lastPosition, err)
		}
		if err := e.f.db.Exec(`
			INSERT INTO event_sizes (
				event_id, state, base, base_derived, commits,
				code_files, code_added, code_deleted,
				test_files, test_added, test_deleted,
				docs_files, docs_added, docs_deleted,
				generated_files, generated_added, generated_deleted
			)
			SELECT e.id, 'ready', 'b0b0b0b0', 1, 2,
			       3, 1 + (e.id % 1000), 1,
			       2, 1 + (e.id % 500), 0,
			       1, 1 + (e.id % 250), 0,
			       0, 0, 0
			FROM events AS e
			WHERE e.item_id = ? AND e.position BETWEEN ? AND ?
			ORDER BY e.id ASC
		`, int64(item.ID), firstPosition, lastPosition).Error; err != nil {
			t.Fatalf("creating ready size rows %d to %d: %v", firstPosition, lastPosition, err)
		}
	}
	var last EventID
	if err := e.f.db.Model(&eventRow{}).Where("item_id = ?", item.ID).
		Select("MAX(id)").Scan(&last).Error; err != nil {
		t.Fatalf("finding last ready event: %v", err)
	}
	return last
}

// TestSizeFingerprintTenThousandReadyRows measures the cost of fingerprinting
// ten thousand ready size rows across four projects and checks the fingerprint
// stays bounded by the baseline.
func TestSizeFingerprintTenThousandReadyRows(t *testing.T) {
	e := newSizeEnv(t)
	const (
		projects   = 4
		perProject = 2_500
	)
	projectIDs := []external.ProjectID{e.project}
	for i := 1; i < projects; i++ {
		projectIDs = append(projectIDs, e.f.external.addProject(fmt.Sprintf("example/ready-%d", i)))
	}
	var last EventID
	for _, project := range projectIDs {
		if end := seedReadySizeRows(t, e, project, perProject); end > last {
			last = end
		}
	}

	start := time.Now()
	got, err := e.f.svc.SizeFingerprints(e.f.db, projectIDs, 0)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SizeFingerprints with %d ready rows: %v", projects*perProject, err)
	}
	if len(got) != projects {
		t.Fatalf("SizeFingerprints entries = %d, want %d", len(got), projects)
	}
	for _, project := range projectIDs {
		if got[project] == "" {
			t.Fatalf("SizeFingerprints[%d] is empty", project)
		}
	}
	t.Logf("SizeFingerprints scanned %d ready rows across %d projects in %s",
		projects*perProject, projects, elapsed)
	if elapsed > 5*time.Second {
		t.Errorf("SizeFingerprints on %d ready rows took %s, want at most 5s", projects*perProject, elapsed)
	}
	again, err := e.f.svc.SizeFingerprints(e.f.db, projectIDs, 0)
	if err != nil {
		t.Fatalf("repeated SizeFingerprints: %v", err)
	}
	if !reflect.DeepEqual(again, got) {
		t.Error("repeated SizeFingerprints changed with no writes")
	}

	start = time.Now()
	empty, err := e.f.svc.SizeFingerprints(e.f.db, projectIDs, last)
	baselineElapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SizeFingerprints after the last event: %v", err)
	}
	for _, project := range projectIDs {
		if empty[project] == got[project] {
			t.Errorf("baseline filtering did not exclude ready rows for project %d", project)
		}
	}
	t.Logf("SizeFingerprints after the last event skipped %d ready rows in %s",
		projects*perProject, baselineElapsed)
}

package l1train

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

const (
	// dbConstraintCleanupInterval is distinct from the harness poll interval and
	// other fixture timers so exact waiter counts identify the cleanup timer.
	dbConstraintCleanupInterval    = 90 * time.Second
	dbConstraintIsolationBranch    = "train/main/shared"
	dbConstraintIsolationCheckRun  = int64(9301)
	dbConstraintIsolationSuite     = int64(9401)
	dbConstraintIsolationRun       = int64(9501)
	dbConstraintIsolationJob       = int64(9601)
	dbConstraintFailedCheckContext = "unit"
)

type dbConstraintColumn struct {
	Name    string
	Type    string
	NotNull bool
}

type dbConstraintIndex struct {
	Name    string
	Unique  bool
	Partial bool
	Columns []string
}

type dbConstraintForeignKey struct {
	Table    string
	From     string
	To       string
	OnDelete string
}

func dbConstraintQuote(name string) string {
	return "'" + strings.ReplaceAll(name, "'", "''") + "'"
}

func dbConstraintTables(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		t.Fatalf("l1train: listing sqlite tables: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("l1train: scanning table name: %v", err)
		}
		out[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("l1train: iterating table names: %v", err)
	}
	return out
}

func dbConstraintColumns(t *testing.T, db *sql.DB, table string) map[string]dbConstraintColumn {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + dbConstraintQuote(table) + ")")
	if err != nil {
		t.Fatalf("l1train: reading table_info(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]dbConstraintColumn{}
	for rows.Next() {
		var (
			cid      int
			name     string
			typ      string
			notNull  int
			dflt     sql.NullString
			primaryK int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &primaryK); err != nil {
			t.Fatalf("l1train: scanning table_info(%s): %v", table, err)
		}
		out[name] = dbConstraintColumn{Name: name, Type: typ, NotNull: notNull != 0}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("l1train: iterating table_info(%s): %v", table, err)
	}
	return out
}

func dbConstraintIndexes(t *testing.T, db *sql.DB, table string) []dbConstraintIndex {
	t.Helper()
	type rawIndex struct {
		name    string
		unique  bool
		partial bool
	}
	raw := func() []rawIndex {
		rows, err := db.Query("PRAGMA index_list(" + dbConstraintQuote(table) + ")")
		if err != nil {
			t.Fatalf("l1train: reading index_list(%s): %v", table, err)
		}
		defer func() { _ = rows.Close() }()
		var items []rawIndex
		for rows.Next() {
			var (
				seq     int
				name    string
				unique  int
				origin  string
				partial int
			)
			if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
				t.Fatalf("l1train: scanning index_list(%s): %v", table, err)
			}
			items = append(items, rawIndex{name: name, unique: unique != 0, partial: partial != 0})
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("l1train: iterating index_list(%s): %v", table, err)
		}
		return items
	}()
	out := make([]dbConstraintIndex, 0, len(raw))
	for _, item := range raw {
		out = append(out, dbConstraintIndex{
			Name:    item.name,
			Unique:  item.unique,
			Partial: item.partial,
			Columns: dbConstraintIndexColumns(t, db, item.name),
		})
	}
	return out
}

func dbConstraintIndexColumns(t *testing.T, db *sql.DB, index string) []string {
	t.Helper()
	rows, err := db.Query("PRAGMA index_info(" + dbConstraintQuote(index) + ")")
	if err != nil {
		t.Fatalf("l1train: reading index_info(%s): %v", index, err)
	}
	defer func() { _ = rows.Close() }()
	type column struct {
		seqno int
		name  string
	}
	var cols []column
	for rows.Next() {
		var (
			seqno int
			cid   int
			name  sql.NullString
		)
		if err := rows.Scan(&seqno, &cid, &name); err != nil {
			t.Fatalf("l1train: scanning index_info(%s): %v", index, err)
		}
		cols = append(cols, column{seqno: seqno, name: name.String})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("l1train: iterating index_info(%s): %v", index, err)
	}
	sort.Slice(cols, func(i, j int) bool { return cols[i].seqno < cols[j].seqno })
	out := make([]string, len(cols))
	for i, item := range cols {
		out[i] = item.name
	}
	return out
}

func dbConstraintFindIndex(indexes []dbConstraintIndex, unique bool, columns ...string) (dbConstraintIndex, bool) {
	for _, idx := range indexes {
		if idx.Unique != unique {
			continue
		}
		if slices.Equal(idx.Columns, columns) {
			return idx, true
		}
	}
	return dbConstraintIndex{}, false
}

func dbConstraintForeignKeys(t *testing.T, db *sql.DB, table string) []dbConstraintForeignKey {
	t.Helper()
	rows, err := db.Query("PRAGMA foreign_key_list(" + dbConstraintQuote(table) + ")")
	if err != nil {
		t.Fatalf("l1train: reading foreign_key_list(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var out []dbConstraintForeignKey
	for rows.Next() {
		var (
			id       int
			seq      int
			tableRef string
			from     string
			to       sql.NullString
			onUpdate string
			onDelete string
			match    string
		)
		if err := rows.Scan(&id, &seq, &tableRef, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			t.Fatalf("l1train: scanning foreign_key_list(%s): %v", table, err)
		}
		out = append(out, dbConstraintForeignKey{Table: tableRef, From: from, To: to.String, OnDelete: onDelete})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("l1train: iterating foreign_key_list(%s): %v", table, err)
	}
	return out
}

func dbConstraintHasForeignKey(fks []dbConstraintForeignKey, from, table, onDelete string) bool {
	for _, fk := range fks {
		if fk.From == from && fk.Table == table && strings.EqualFold(fk.OnDelete, onDelete) {
			return true
		}
	}
	return false
}

func dbConstraintSchemaSQL(t *testing.T, db *sql.DB, typ, name string) string {
	t.Helper()
	var text sql.NullString
	err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type = ? AND name = ?", typ, name).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("l1train: reading sqlite_master %s %s: %v", typ, name, err)
	}
	return text.String
}

func dbConstraintCount(t *testing.T, db *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("l1train: query %q: %v", query, err)
	}
	return count
}

func dbConstraintWait(t *testing.T, f *Fixture, what string, cond func() bool) {
	t.Helper()
	f.Harness.WaitFor(what, cond)
}

func dbConstraintWaitCleanupTimer(t *testing.T, f *Fixture, what string) {
	t.Helper()
	f.Harness.WaitFor(what, func() bool {
		deadline := f.Clock().Now().Add(dbConstraintCleanupInterval)
		return f.Clock().WaitersFor(dbConstraintCleanupInterval) == 1 &&
			f.Clock().WaitersAt(deadline) == 1
	})
}

func dbConstraintAdvanceCleanup(t *testing.T, f *Fixture, d time.Duration) {
	t.Helper()
	f.Harness.WaitTrainIdle()
	dbConstraintWaitCleanupTimer(t, f, "train cleanup timer armed")
	f.Clock().Advance(d)
	dbConstraintWaitCleanupTimer(t, f, "train cleanup timer re-armed")
	f.Harness.WaitTrainIdle()
}

func dbConstraintRetentionOptions() []FixtureOption {
	// The long poll interval keeps periodic train ticks quiet on the manual
	// clock; cleanup runs on its own distinct shorter interval so timer counts
	// identify it exactly.
	return []FixtureOption{
		WithPollInterval(7 * 24 * time.Hour),
		WithTrainConfig(func(c *train.Config) {
			c.HistoryRetention = 30 * 24 * time.Hour
			c.EventRetention = 30 * 24 * time.Hour
			c.CleanupInterval = dbConstraintCleanupInterval
		}),
	}
}

func dbConstraintStartRetention(t *testing.T, project string) *Fixture {
	t.Helper()
	opts := append([]FixtureOption{WithProject(project)}, dbConstraintRetentionOptions()...)
	f := NewFixture(t, opts...).Start()
	f.MustSync()
	return f
}

func dbConstraintCancel(t *testing.T, p *ProjectFixture, id int64, reason string) {
	t.Helper()
	if _, err := p.Service().Cancel(p.Context(), train.CancelRequest{
		ID: id, Reason: reason, RequestedBy: p.SessionName,
	}); err != nil {
		t.Fatalf("l1train: train.cancel for segment %d: %v", id, err)
	}
	p.WaitIdle()
}

func dbConstraintPause(t *testing.T, p *ProjectFixture, reason string) {
	t.Helper()
	if _, err := p.Service().Pause(p.Context(), train.PauseRequest{
		Target: p.Target, Reason: reason, RequestedBy: "ops",
	}); err != nil {
		t.Fatalf("l1train: train.pause for project %q: %v", p.Name, err)
	}
	p.WaitIdle()
}

func dbConstraintResume(t *testing.T, p *ProjectFixture, reason string) {
	t.Helper()
	if _, err := p.Service().Resume(p.Context(), train.ResumeRequest{
		Target: p.Target, Reason: reason, RequestedBy: "ops",
	}); err != nil {
		t.Fatalf("l1train: train.resume for project %q: %v", p.Name, err)
	}
	p.WaitIdle()
}

func dbConstraintSeedFailedSegment(t *testing.T, p *ProjectFixture, branch string) int64 {
	t.Helper()
	head, base := p.CreateSegmentBranch(branch, map[string]string{"change.txt": "change\n"})
	check := p.ScriptRequiredCheck(dbConstraintFailedCheckContext, head, branch)
	submitted := p.MustSubmit(train.SubmitRequest{
		Branch: branch,
		Head:   head,
		Base:   base,
		Tag:    "failure",
	})
	p.MustSync()
	seg := p.RequireOpenSegment(submitted.SegmentID)
	if seg.State != "checking" || seg.CheckPR == nil || *seg.CheckPR <= 0 {
		t.Fatalf("l1train: segment %d after starting checks = %+v, want checking with check_pr", submitted.SegmentID, seg)
	}
	p.CompleteCheck(check, "failure")
	p.MustTick()
	p.RequireState(submitted.SegmentID, "failed")
	return submitted.SegmentID
}

func dbConstraintSegmentState(t *testing.T, db *sql.DB, id int64) string {
	t.Helper()
	var state string
	if err := db.QueryRow("SELECT state FROM train_segments WHERE id = ?", id).Scan(&state); err != nil {
		t.Fatalf("l1train: reading segment %d state: %v", id, err)
	}
	return state
}

func dbConstraintSegmentRepoState(t *testing.T, db *sql.DB, id int64) (repo, state string) {
	t.Helper()
	if err := db.QueryRow("SELECT repo, state FROM train_segments WHERE id = ?", id).Scan(&repo, &state); err != nil {
		t.Fatalf("l1train: reading segment %d repo and state: %v", id, err)
	}
	return repo, state
}

func dbConstraintProjectRepoKeys(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SELECT id, name FROM projects ORDER BY id")
	if err != nil {
		t.Fatalf("l1train: reading registered projects: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var (
			id   int64
			name string
		)
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatalf("l1train: scanning registered project: %v", err)
		}
		out[strings.ToLower(name)] = fmt.Sprintf("project:%d", id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("l1train: iterating registered projects: %v", err)
	}
	return out
}

func dbConstraintScriptIsolationCheck(t *testing.T, f *Fixture, p *ProjectFixture, branch, head string) {
	t.Helper()
	now := f.Clock().Now().UTC()
	runURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d", p.Name, dbConstraintIsolationRun)
	jobURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d/job/%d", p.Name, dbConstraintIsolationRun, dbConstraintIsolationJob)
	f.GitHub().SetProtection(p.Name, p.Target, fakegithub.RequiredCheck{Context: dbConstraintFailedCheckContext, AppID: 1})
	f.GitHub().SetChecks(p.Name, head, fakegithub.CheckRun{
		ID:           dbConstraintIsolationCheckRun,
		Name:         dbConstraintFailedCheckContext,
		AppID:        1,
		Status:       "in_progress",
		CheckSuiteID: dbConstraintIsolationSuite,
		HeadSHA:      head,
		StartedAt:    now,
		DetailsURL:   runURL,
	})
	f.GitHub().SetWorkflowRuns(p.Name, fakegithub.WorkflowRun{
		ID:           dbConstraintIsolationRun,
		Name:         dbConstraintFailedCheckContext,
		HeadBranch:   branch,
		HeadSHA:      head,
		Event:        "pull_request",
		Status:       "in_progress",
		Attempt:      1,
		RunAttempt:   1,
		CheckSuiteID: dbConstraintIsolationSuite,
		CreatedAt:    now,
		StartedAt:    now,
		UpdatedAt:    now,
		URL:          runURL,
		Jobs: []fakegithub.Job{{
			ID:        dbConstraintIsolationJob,
			RunID:     dbConstraintIsolationRun,
			Name:      dbConstraintFailedCheckContext,
			Status:    "in_progress",
			URL:       jobURL,
			StartedAt: now,
		}},
	})
}

func dbConstraintRequireChecking(t *testing.T, p *ProjectFixture, id int64) train.SegmentStatus {
	t.Helper()
	status := p.MustStatus()
	if len(status.Segments) != 1 {
		t.Fatalf("l1train: project %q status segments = %+v, want only segment %d", p.Name, status.Segments, id)
	}
	seg, ok := openSegment(status, id)
	if !ok || seg.State != "checking" || seg.CheckPR == nil || *seg.CheckPR <= 0 {
		t.Fatalf("l1train: project %q segment %d = %+v, want checking with check_pr", p.Name, id, seg)
	}
	p.RequireState(id, "checking")
	return seg
}

// TestDBConstraintsSchemaMetadata checks that migrations create the train
// tables, columns, unique and partial indexes and foreign keys observed through
// the shared Harness database handle.
func TestDBConstraintsSchemaMetadata(t *testing.T) {
	f := NewFixture(t, WithProject("example/schema")).Start()
	f.MustSync()
	db := f.SQLDB()

	tables := dbConstraintTables(t, db)
	trainTables := []string{
		"train_targets",
		"train_segments",
		"train_runs",
		"train_check_runs",
		"train_failures",
		"train_actions",
		"train_events",
	}
	for _, name := range trainTables {
		if !tables[name] {
			t.Errorf("l1train: table %q is missing from sqlite schema", name)
		}
		col, ok := dbConstraintColumns(t, db, name)["repo"]
		if !ok || !col.NotNull || !strings.EqualFold(col.Type, "TEXT") {
			t.Errorf("l1train: %s.repo = %+v (present=%t), want TEXT NOT NULL", name, col, ok)
		}
	}

	segmentCols := dbConstraintColumns(t, db, "train_segments")
	for _, name := range []string{"repo", "target", "branch", "head", "state", "ended", "check_wait_count", "check_wait_names"} {
		if _, ok := segmentCols[name]; !ok {
			t.Errorf("l1train: train_segments column %q is missing", name)
		}
	}
	checkRunCols := dbConstraintColumns(t, db, "train_check_runs")
	if col, ok := checkRunCols["run_id"]; !ok || col.NotNull {
		t.Errorf("l1train: train_check_runs.run_id = %+v (present=%t), want nullable", col, ok)
	}
	if col, ok := checkRunCols["segment_id"]; !ok || !col.NotNull {
		t.Errorf("l1train: train_check_runs.segment_id = %+v (present=%t), want not null", col, ok)
	}
	failureCols := dbConstraintColumns(t, db, "train_failures")
	if col, ok := failureCols["run_id"]; !ok || col.NotNull {
		t.Errorf("l1train: train_failures.run_id = %+v (present=%t), want nullable", col, ok)
	}

	targetIndexes := dbConstraintIndexes(t, db, "train_targets")
	if _, ok := dbConstraintFindIndex(targetIndexes, true, "repo", "target"); !ok {
		t.Errorf("l1train: train_targets unique index on (repo, target) is missing: %+v", targetIndexes)
	}

	segmentIndexes := dbConstraintIndexes(t, db, "train_segments")
	partial, ok := dbConstraintFindIndex(segmentIndexes, true, "repo", "branch")
	if !ok {
		t.Errorf("l1train: train_segments partial unique index on (repo, branch) is missing: %+v", segmentIndexes)
	} else if partial.Name != "idx_train_segments_repo_branch_open" || !partial.Partial {
		t.Errorf("l1train: train_segments partial unique index = %+v, want idx_train_segments_repo_branch_open partial", partial)
	}
	partialSQL := strings.Join(strings.Fields(strings.ToUpper(dbConstraintSchemaSQL(t, db, "index", "idx_train_segments_repo_branch_open"))), " ")
	if !strings.Contains(partialSQL, "UNIQUE INDEX") || !strings.Contains(partialSQL, "ON TRAIN_SEGMENTS (REPO, BRANCH)") || !strings.Contains(partialSQL, "WHERE ENDED IS NULL") {
		t.Errorf("l1train: idx_train_segments_repo_branch_open SQL = %q, want partial unique index on open segments", partialSQL)
	}
	for _, wantCols := range [][]string{{"repo", "target", "state", "id"}, {"repo", "ended"}} {
		if _, ok := dbConstraintFindIndex(segmentIndexes, false, wantCols...); !ok {
			t.Errorf("l1train: train_segments index on %v is missing: %+v", wantCols, segmentIndexes)
		}
	}

	runIndexes := dbConstraintIndexes(t, db, "train_runs")
	if _, ok := dbConstraintFindIndex(runIndexes, true, "repo", "github_run_id", "run_attempt"); !ok {
		t.Errorf("l1train: train_runs unique index on (repo, github_run_id, run_attempt) is missing: %+v", runIndexes)
	}
	for _, wantCols := range [][]string{{"repo", "segment_id"}, {"repo", "started"}, {"repo", "ended"}} {
		if _, ok := dbConstraintFindIndex(runIndexes, false, wantCols...); !ok {
			t.Errorf("l1train: train_runs index on %v is missing: %+v", wantCols, runIndexes)
		}
	}
	runFKs := dbConstraintForeignKeys(t, db, "train_runs")
	if !dbConstraintHasForeignKey(runFKs, "segment_id", "train_segments", "CASCADE") {
		t.Errorf("l1train: train_runs foreign key segment_id -> train_segments cascade is missing: %+v", runFKs)
	}

	checkRunIndexes := dbConstraintIndexes(t, db, "train_check_runs")
	if _, ok := dbConstraintFindIndex(checkRunIndexes, true, "repo", "check_run_id"); !ok {
		t.Errorf("l1train: train_check_runs unique index on (repo, check_run_id) is missing: %+v", checkRunIndexes)
	}
	if _, ok := dbConstraintFindIndex(checkRunIndexes, true, "run_id", "check_run_id"); !ok {
		t.Errorf("l1train: train_check_runs unique index on (run_id, check_run_id) is missing: %+v", checkRunIndexes)
	}
	for _, wantCols := range [][]string{{"repo", "name", "completed"}, {"repo", "segment_id"}, {"repo", "run_id"}} {
		if _, ok := dbConstraintFindIndex(checkRunIndexes, false, wantCols...); !ok {
			t.Errorf("l1train: train_check_runs index on %v is missing: %+v", wantCols, checkRunIndexes)
		}
	}
	checkRunFKs := dbConstraintForeignKeys(t, db, "train_check_runs")
	if !dbConstraintHasForeignKey(checkRunFKs, "run_id", "train_runs", "CASCADE") {
		t.Errorf("l1train: train_check_runs foreign key run_id -> train_runs cascade is missing: %+v", checkRunFKs)
	}
	if !dbConstraintHasForeignKey(checkRunFKs, "segment_id", "train_segments", "CASCADE") {
		t.Errorf("l1train: train_check_runs foreign key segment_id -> train_segments cascade is missing: %+v", checkRunFKs)
	}

	failureIndexes := dbConstraintIndexes(t, db, "train_failures")
	for _, wantCols := range [][]string{{"repo", "run_id"}, {"repo", "segment_id"}} {
		if _, ok := dbConstraintFindIndex(failureIndexes, false, wantCols...); !ok {
			t.Errorf("l1train: train_failures index on %v is missing: %+v", wantCols, failureIndexes)
		}
	}
	failureFKs := dbConstraintForeignKeys(t, db, "train_failures")
	if !dbConstraintHasForeignKey(failureFKs, "run_id", "train_runs", "CASCADE") {
		t.Errorf("l1train: train_failures foreign key run_id -> train_runs cascade is missing: %+v", failureFKs)
	}
	if !dbConstraintHasForeignKey(failureFKs, "segment_id", "train_segments", "CASCADE") {
		t.Errorf("l1train: train_failures foreign key segment_id -> train_segments cascade is missing: %+v", failureFKs)
	}

	actionIndexes := dbConstraintIndexes(t, db, "train_actions")
	if _, ok := dbConstraintFindIndex(actionIndexes, false, "repo", "status", "created"); !ok {
		t.Errorf("l1train: train_actions index on (repo, status, created) is missing: %+v", actionIndexes)
	}

	eventIndexes := dbConstraintIndexes(t, db, "train_events")
	for _, wantCols := range [][]string{{"repo", "target", "id"}, {"repo", "at"}} {
		if _, ok := dbConstraintFindIndex(eventIndexes, false, wantCols...); !ok {
			t.Errorf("l1train: train_events index on %v is missing: %+v", wantCols, eventIndexes)
		}
	}
	eventsSQL := strings.ToUpper(dbConstraintSchemaSQL(t, db, "table", "train_events"))
	if !strings.Contains(eventsSQL, "INTEGER PRIMARY KEY AUTOINCREMENT") {
		t.Errorf("l1train: train_events table SQL = %q, want INTEGER PRIMARY KEY AUTOINCREMENT", eventsSQL)
	}

	var foreignKeysOn int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeysOn); err != nil {
		t.Fatalf("l1train: reading foreign_keys pragma: %v", err)
	}
	if foreignKeysOn != 1 {
		t.Fatalf("l1train: foreign_keys = %d, want 1 for the Harness database connection", foreignKeysOn)
	}
}

// TestDBPartialUniqueAndRuntimeDedup checks that the partial unique open
// segment index allows branch reuse after a segment ends and that repeated
// check observation keeps one run and check-run row.
func TestDBPartialUniqueAndRuntimeDedup(t *testing.T) {
	t.Run("partial unique allows same branch after segment ends", func(t *testing.T) {
		f := NewFixture(t, WithProject("example/reuse")).Start()
		f.MustSync()
		base := f.TargetHead()
		const branch = "train/main/reuse"
		head, branchBase := f.CreateSegmentBranch(branch, map[string]string{"reuse.txt": "1\n"})
		if branchBase != base {
			t.Fatalf("l1train: segment base = %q, want target head %q", branchBase, base)
		}
		req := train.SubmitRequest{
			Branch: branch,
			Head:   head,
			Base:   base,
			Tag:    "reuse",
		}
		first := f.MustSubmit(req)
		dbConstraintCancel(t, f.ProjectFixture, first.SegmentID, "requeue later")
		f.RequireState(first.SegmentID, "voided")

		second := f.MustSubmit(req)
		f.WaitIdle()
		if second.SegmentID <= first.SegmentID {
			t.Fatalf("l1train: second segment id = %d, want greater than %d", second.SegmentID, first.SegmentID)
		}
		f.RequireState(second.SegmentID, "checking")

		db := f.SQLDB()
		if total := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_segments WHERE branch = ?", branch); total != 2 {
			t.Fatalf("l1train: segments for reused branch = %d, want 2", total)
		}
		if open := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_segments WHERE branch = ? AND ended IS NULL", branch); open != 1 {
			t.Fatalf("l1train: open segments for reused branch = %d, want 1", open)
		}
		var (
			firstState string
			firstEnded int
		)
		if err := db.QueryRow("SELECT state, CASE WHEN ended IS NULL THEN 0 ELSE 1 END FROM train_segments WHERE id = ?", first.SegmentID).Scan(&firstState, &firstEnded); err != nil {
			t.Fatalf("l1train: reading first segment row: %v", err)
		}
		if firstState != "voided" || firstEnded != 1 {
			t.Fatalf("l1train: first segment = state %q ended %d, want voided ended", firstState, firstEnded)
		}
	})

	t.Run("repeated observation keeps one run and check row", func(t *testing.T) {
		f := NewFixture(t, WithProject("example/dedup")).Start()
		f.MustSync()
		base := f.TargetHead()
		f.GitHub().SetProtection(f.Name, f.Target, fakegithub.RequiredCheck{Context: dbConstraintFailedCheckContext, AppID: 1})
		f.GitHub().SetChecks(f.Name, base, fakegithub.CheckRun{
			ID: 9101, Name: dbConstraintFailedCheckContext, AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 9201,
		})
		const branch = "train/main/dedup"
		head, branchBase := f.CreateSegmentBranch(branch, map[string]string{"dedup.txt": "1\n"})
		if branchBase != base {
			t.Fatalf("l1train: segment base = %q, want target head %q", branchBase, base)
		}
		submitted := f.MustSubmit(train.SubmitRequest{
			Branch: branch,
			Head:   head,
			Base:   branchBase,
			Tag:    "dedup",
		})
		f.MustSync()
		seg := f.RequireOpenSegment(submitted.SegmentID)
		if seg.CheckPR == nil || *seg.CheckPR <= 0 {
			t.Fatalf("l1train: segment %d check_pr not set: %+v", submitted.SegmentID, seg)
		}
		pr := *seg.CheckPR

		f.GitHub().SetChecks(f.Name, head, fakegithub.CheckRun{
			ID: 9301, Name: dbConstraintFailedCheckContext, AppID: 1, Status: "in_progress", CheckSuiteID: 9401, HeadSHA: head,
		})
		f.GitHub().SetWorkflowRuns(f.Name, fakegithub.WorkflowRun{
			ID: 9501, Name: "ci", Event: "pull_request", Status: "in_progress",
			HeadSHA: head, HeadBranch: branch, CheckSuiteID: 9401, Attempt: 1, RunAttempt: 1,
			URL: "https://example.test/runs/9501", PullRequests: []int{pr},
			Jobs: []fakegithub.Job{{
				ID: 9601, RunID: 9501, Name: dbConstraintFailedCheckContext, Status: "in_progress", URL: "https://example.test/jobs/9601",
			}},
		})
		for i := 0; i < 2; i++ {
			f.MustTick()
			f.RequireState(submitted.SegmentID, "checking")
		}

		db := f.SQLDB()
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs WHERE segment_id = ?", submitted.SegmentID); count != 1 {
			t.Fatalf("l1train: runs for segment = %d, want 1", count)
		}
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs WHERE github_run_id = 9501 AND run_attempt = 1"); count != 1 {
			t.Fatalf("l1train: runs for github run/attempt = %d, want 1", count)
		}
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_check_runs WHERE check_run_id = 9301"); count != 1 {
			t.Fatalf("l1train: check_runs for check-run id = %d, want 1", count)
		}
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_check_runs WHERE check_run_id = 9301 AND run_id IS NOT NULL"); count != 1 {
			t.Fatalf("l1train: check_runs with linked run = %d, want 1", count)
		}
	})
}

// TestDBCascadeCleanupDeletesChildren checks that retention cleanup deletes
// runs, check runs and failures together with their expired voided segment.
func TestDBCascadeCleanupDeletesChildren(t *testing.T) {
	f := dbConstraintStartRetention(t, "example/cascade")
	segmentID := dbConstraintSeedFailedSegment(t, f.ProjectFixture, "train/main/cascade")
	db := f.SQLDB()
	if state := dbConstraintSegmentState(t, db, segmentID); state != "failed" {
		t.Fatalf("l1train: segment state = %q, want failed", state)
	}
	for _, query := range []string{
		"SELECT COUNT(*) FROM train_runs WHERE segment_id = ?",
		"SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?",
		"SELECT COUNT(*) FROM train_failures WHERE segment_id = ?",
	} {
		if count := dbConstraintCount(t, db, query, segmentID); count != 1 {
			t.Fatalf("l1train: %s before cleanup = %d, want 1", query, count)
		}
	}

	dbConstraintCancel(t, f.ProjectFixture, segmentID, "cleanup cascade")
	f.RequireState(segmentID, "voided")

	dbConstraintAdvanceCleanup(t, f, 31*24*time.Hour)
	dbConstraintWait(t, f, "expired segment cleanup", func() bool {
		return dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_segments WHERE id = ?", segmentID) == 0
	})

	for _, query := range []string{
		"SELECT COUNT(*) FROM train_segments WHERE id = ?",
		"SELECT COUNT(*) FROM train_runs WHERE segment_id = ?",
		"SELECT COUNT(*) FROM train_check_runs WHERE segment_id = ?",
		"SELECT COUNT(*) FROM train_failures WHERE segment_id = ?",
	} {
		if count := dbConstraintCount(t, db, query, segmentID); count != 0 {
			t.Fatalf("l1train: %s after cleanup = %d, want 0", query, count)
		}
	}
	if runs := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs"); runs != 0 {
		t.Fatalf("l1train: total runs after cleanup = %d, want 0", runs)
	}
	if checkRuns := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_check_runs"); checkRuns != 0 {
		t.Fatalf("l1train: total check_runs after cleanup = %d, want 0", checkRuns)
	}
	if failures := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_failures"); failures != 0 {
		t.Fatalf("l1train: total failures after cleanup = %d, want 0", failures)
	}
	if targets := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_targets WHERE target = ?", DefaultTarget); targets != 1 {
		t.Fatalf("l1train: targets after segment cleanup = %d, want 1", targets)
	}
}

// TestDBEventSequenceSurvivesCleanup checks that event ids, the target cursor
// and the autoincrement sequence continue after event retention cleanup.
func TestDBEventSequenceSurvivesCleanup(t *testing.T) {
	f := dbConstraintStartRetention(t, "example/events")
	p := f.ProjectFixture
	dbConstraintPause(t, p, "maintenance")
	dbConstraintResume(t, p, "done")
	db := f.SQLDB()
	if before := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_events"); before != 2 {
		t.Fatalf("l1train: events before cleanup = %d, want 2", before)
	}
	var maxID, cursor int64
	if err := db.QueryRow("SELECT COALESCE(MAX(id), 0) FROM train_events").Scan(&maxID); err != nil {
		t.Fatalf("l1train: reading max event id: %v", err)
	}
	if err := db.QueryRow("SELECT last_cursor FROM train_targets WHERE target = ?", DefaultTarget).Scan(&cursor); err != nil {
		t.Fatalf("l1train: reading target cursor: %v", err)
	}
	if maxID <= 0 || cursor != maxID {
		t.Fatalf("l1train: max event id = %d target last_cursor = %d, want equal and positive", maxID, cursor)
	}
	var seqBefore int64
	if err := db.QueryRow("SELECT seq FROM sqlite_sequence WHERE name = 'train_events'").Scan(&seqBefore); err != nil {
		t.Fatalf("l1train: reading event sqlite_sequence: %v", err)
	}
	if seqBefore != maxID {
		t.Fatalf("l1train: events sqlite_sequence = %d, want %d", seqBefore, maxID)
	}

	dbConstraintAdvanceCleanup(t, f, 31*24*time.Hour)
	dbConstraintWait(t, f, "expired event cleanup", func() bool {
		return dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_events") == 0
	})
	var cursorAfter, cleanedAfter, seqAfter int64
	if err := db.QueryRow("SELECT last_cursor, cleaned_event_id FROM train_targets WHERE target = ?", DefaultTarget).Scan(&cursorAfter, &cleanedAfter); err != nil {
		t.Fatalf("l1train: reading target cursor after cleanup: %v", err)
	}
	if cursorAfter != cursor {
		t.Fatalf("l1train: target last_cursor after cleanup = %d, want unchanged %d", cursorAfter, cursor)
	}
	if cleanedAfter != cursor {
		t.Fatalf("l1train: target cleaned_event_id after cleanup = %d, want %d", cleanedAfter, cursor)
	}
	if err := db.QueryRow("SELECT seq FROM sqlite_sequence WHERE name = 'train_events'").Scan(&seqAfter); err != nil {
		t.Fatalf("l1train: reading event sqlite_sequence after cleanup: %v", err)
	}
	if seqAfter < maxID {
		t.Fatalf("l1train: events sqlite_sequence after cleanup = %d, want at least %d", seqAfter, maxID)
	}

	dbConstraintPause(t, p, "second maintenance")
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_events"); count != 1 {
		t.Fatalf("l1train: events after new operation = %d, want 1", count)
	}
	var newID, newCursor, newSeq int64
	if err := db.QueryRow("SELECT MAX(id) FROM train_events").Scan(&newID); err != nil {
		t.Fatalf("l1train: reading new event id: %v", err)
	}
	if newID <= maxID {
		t.Fatalf("l1train: new event id = %d, want greater than %d", newID, maxID)
	}
	if err := db.QueryRow("SELECT last_cursor FROM train_targets WHERE target = ?", DefaultTarget).Scan(&newCursor); err != nil {
		t.Fatalf("l1train: reading target cursor after new event: %v", err)
	}
	if newCursor != newID {
		t.Fatalf("l1train: target last_cursor after new event = %d, want %d", newCursor, newID)
	}
	if err := db.QueryRow("SELECT seq FROM sqlite_sequence WHERE name = 'train_events'").Scan(&newSeq); err != nil {
		t.Fatalf("l1train: reading event sqlite_sequence after new event: %v", err)
	}
	if newSeq != newID {
		t.Fatalf("l1train: events sqlite_sequence after new event = %d, want %d", newSeq, newID)
	}
	_, statusCursor, err := p.Service().StatusWithCursor(p.Context(), train.StatusRequest{Target: p.Target})
	if err != nil {
		t.Fatalf("l1train: train.status after new event: %v", err)
	}
	if statusCursor != newID {
		t.Fatalf("l1train: status cursor = %d, want %d", statusCursor, newID)
	}
}

// TestDBProjectIsolation checks that two projects sharing one database keep
// identical target, segment branch and GitHub run identities separate.
func TestDBProjectIsolation(t *testing.T) {
	const (
		alpha = "example/alpha"
		beta  = "example/beta"
	)
	f := NewFixture(t,
		WithProject(alpha),
		WithSecondProject(beta, DefaultTarget),
	).Start()
	f.SyncAll()
	alphaProject := f.Project(alpha)
	betaProject := f.Project(beta)
	db := f.SQLDB()

	repoKeys := dbConstraintProjectRepoKeys(t, db)
	alphaRepo := repoKeys[strings.ToLower(alpha)]
	betaRepo := repoKeys[strings.ToLower(beta)]
	if alphaRepo == "" || betaRepo == "" || alphaRepo == betaRepo {
		t.Fatalf("l1train: project repo keys = %+v, want distinct keys for %s and %s", repoKeys, alpha, beta)
	}
	if total := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_targets WHERE target = ?", DefaultTarget); total != 2 {
		t.Fatalf("l1train: targets named %q = %d, want one per project", DefaultTarget, total)
	}
	for _, repo := range []string{alphaRepo, betaRepo} {
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_targets WHERE repo = ? AND target = ?", repo, DefaultTarget); count != 1 {
			t.Fatalf("l1train: targets for repo %q = %d, want 1", repo, count)
		}
	}

	alphaHead, alphaBase := alphaProject.CreateSegmentBranch(dbConstraintIsolationBranch, map[string]string{"change.txt": "alpha\n"})
	betaHead, betaBase := betaProject.CreateSegmentBranch(dbConstraintIsolationBranch, map[string]string{"change.txt": "beta\n"})
	if alphaHead == betaHead {
		t.Fatalf("l1train: alpha and beta segment heads are equal (%s)", alphaHead)
	}
	dbConstraintScriptIsolationCheck(t, f, alphaProject, dbConstraintIsolationBranch, alphaHead)
	dbConstraintScriptIsolationCheck(t, f, betaProject, dbConstraintIsolationBranch, betaHead)

	alphaSubmit := alphaProject.MustSubmit(train.SubmitRequest{
		Branch: dbConstraintIsolationBranch,
		Head:   alphaHead,
		Base:   alphaBase,
		Tag:    "isolation",
	})
	alphaProject.MustSync()
	betaSubmit := betaProject.MustSubmit(train.SubmitRequest{
		Branch: dbConstraintIsolationBranch,
		Head:   betaHead,
		Base:   betaBase,
		Tag:    "isolation",
	})
	betaProject.MustSync()
	if alphaSubmit.SegmentID == betaSubmit.SegmentID {
		t.Fatalf("l1train: alpha and beta segment ids are equal (%d)", alphaSubmit.SegmentID)
	}
	dbConstraintRequireChecking(t, alphaProject, alphaSubmit.SegmentID)
	dbConstraintRequireChecking(t, betaProject, betaSubmit.SegmentID)

	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_segments WHERE branch = ?", dbConstraintIsolationBranch); count != 2 {
		t.Fatalf("l1train: segments for shared branch = %d, want 2", count)
	}
	for _, tc := range []struct {
		name string
		repo string
		id   int64
		head string
	}{
		{name: alpha, repo: alphaRepo, id: alphaSubmit.SegmentID, head: alphaHead},
		{name: beta, repo: betaRepo, id: betaSubmit.SegmentID, head: betaHead},
	} {
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_segments WHERE repo = ? AND id = ? AND branch = ? AND target = ? AND head = ?",
			tc.repo, tc.id, dbConstraintIsolationBranch, DefaultTarget, tc.head); count != 1 {
			t.Fatalf("l1train: segment row for %s repo %q id %d = %d, want 1", tc.name, tc.repo, tc.id, count)
		}
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs WHERE repo = ? AND github_run_id = ? AND run_attempt = 1 AND segment_id = ?",
			tc.repo, dbConstraintIsolationRun, tc.id); count != 1 {
			t.Fatalf("l1train: run row for %s repo %q run %d = %d, want 1", tc.name, tc.repo, dbConstraintIsolationRun, count)
		}
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_check_runs WHERE repo = ? AND check_run_id = ? AND segment_id = ? AND run_id IS NOT NULL",
			tc.repo, dbConstraintIsolationCheckRun, tc.id); count != 1 {
			t.Fatalf("l1train: check run row for %s repo %q check run %d = %d, want 1", tc.name, tc.repo, dbConstraintIsolationCheckRun, count)
		}
		var runID int64
		if err := db.QueryRow("SELECT run_id FROM train_check_runs WHERE repo = ? AND check_run_id = ?", tc.repo, dbConstraintIsolationCheckRun).Scan(&runID); err != nil {
			t.Fatalf("l1train: reading linked run id for %s: %v", tc.name, err)
		}
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs WHERE id = ? AND repo = ? AND segment_id = ?", runID, tc.repo, tc.id); count != 1 {
			t.Fatalf("l1train: check run %d links to run %d outside %s segment %d", dbConstraintIsolationCheckRun, runID, tc.name, tc.id)
		}
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs WHERE github_run_id = ? AND run_attempt = 1", dbConstraintIsolationRun); count != 2 {
		t.Fatalf("l1train: runs for shared GitHub run id = %d, want 2", count)
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_check_runs WHERE check_run_id = ?", dbConstraintIsolationCheckRun); count != 2 {
		t.Fatalf("l1train: check runs for shared check-run id = %d, want 2", count)
	}
	for _, repo := range []string{alphaRepo, betaRepo} {
		if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_events WHERE repo = ? AND target = ?", repo, DefaultTarget); count == 0 {
			t.Fatalf("l1train: events for repo %q target %q = 0, want at least one", repo, DefaultTarget)
		}
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_events WHERE repo NOT IN (?, ?)", alphaRepo, betaRepo); count != 0 {
		t.Fatalf("l1train: events outside alpha and beta repos = %d, want 0", count)
	}
	for _, tc := range []struct {
		project *ProjectFixture
		own     int64
		other   int64
	}{
		{project: alphaProject, own: alphaSubmit.SegmentID, other: betaSubmit.SegmentID},
		{project: betaProject, own: betaSubmit.SegmentID, other: alphaSubmit.SegmentID},
	} {
		events := tc.project.MustEvents("0")
		foundAccepted := false
		for _, event := range events.Events {
			if event.Target != DefaultTarget {
				t.Errorf("l1train: project %q event target = %q, want %q", tc.project.Name, event.Target, DefaultTarget)
			}
			if event.SegmentID == tc.other {
				t.Errorf("l1train: project %q sees other project's segment %d: %+v", tc.project.Name, tc.other, event)
			}
			if event.Type == "segment_accepted" && event.SegmentID == tc.own {
				foundAccepted = true
			}
		}
		if !foundAccepted {
			t.Fatalf("l1train: project %q events lack segment_accepted for segment %d: %+v", tc.project.Name, tc.own, events.Events)
		}
	}

	now := f.Clock().Now().UTC()
	betaRunURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d", beta, dbConstraintIsolationRun)
	betaJobURL := fmt.Sprintf("https://github.example/%s/actions/runs/%d/job/%d", beta, dbConstraintIsolationRun, dbConstraintIsolationJob)
	f.GitHub().SetChecks(beta, betaHead, fakegithub.CheckRun{
		ID:           dbConstraintIsolationCheckRun,
		Name:         dbConstraintFailedCheckContext,
		AppID:        1,
		Status:       "completed",
		Conclusion:   "failure",
		CheckSuiteID: dbConstraintIsolationSuite,
		HeadSHA:      betaHead,
		StartedAt:    now,
		CompletedAt:  now,
		DetailsURL:   betaRunURL,
	})
	f.GitHub().SetWorkflowRuns(beta, fakegithub.WorkflowRun{
		ID:           dbConstraintIsolationRun,
		Name:         dbConstraintFailedCheckContext,
		HeadBranch:   dbConstraintIsolationBranch,
		HeadSHA:      betaHead,
		Event:        "pull_request",
		Status:       "completed",
		Conclusion:   "failure",
		Attempt:      1,
		RunAttempt:   1,
		CheckSuiteID: dbConstraintIsolationSuite,
		CreatedAt:    now,
		StartedAt:    now,
		UpdatedAt:    now,
		URL:          betaRunURL,
		Jobs: []fakegithub.Job{{
			ID:          dbConstraintIsolationJob,
			RunID:       dbConstraintIsolationRun,
			Name:        dbConstraintFailedCheckContext,
			Status:      "completed",
			Conclusion:  "failure",
			URL:         betaJobURL,
			StartedAt:   now,
			CompletedAt: now,
		}},
	})
	betaProject.MustTick()
	betaProject.RequireState(betaSubmit.SegmentID, "failed")
	alphaProject.MustTick()
	alphaProject.RequireState(alphaSubmit.SegmentID, "checking")

	betaRepoRow, betaState := dbConstraintSegmentRepoState(t, db, betaSubmit.SegmentID)
	if betaRepoRow != betaRepo || betaState != "failed" {
		t.Fatalf("l1train: beta segment repo/state = %q/%q, want %q/failed", betaRepoRow, betaState, betaRepo)
	}
	alphaRepoRow, alphaState := dbConstraintSegmentRepoState(t, db, alphaSubmit.SegmentID)
	if alphaRepoRow != alphaRepo || alphaState != "checking" {
		t.Fatalf("l1train: alpha segment repo/state = %q/%q, want %q/checking", alphaRepoRow, alphaState, alphaRepo)
	}
	if total := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_failures"); total != 1 {
		t.Fatalf("l1train: failure rows = %d, want 1", total)
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_failures WHERE repo = ? AND segment_id = ?", betaRepo, betaSubmit.SegmentID); count != 1 {
		t.Fatalf("l1train: beta failure rows = %d, want 1", count)
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_failures WHERE repo = ?", alphaRepo); count != 0 {
		t.Fatalf("l1train: alpha failure rows = %d, want 0", count)
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs WHERE repo = ? AND github_run_id = ? AND conclusion = 'failure'", betaRepo, dbConstraintIsolationRun); count != 1 {
		t.Fatalf("l1train: beta failed runs = %d, want 1", count)
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_runs WHERE repo = ? AND github_run_id = ? AND conclusion = ''", alphaRepo, dbConstraintIsolationRun); count != 1 {
		t.Fatalf("l1train: alpha in-progress runs = %d, want 1", count)
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_check_runs WHERE repo = ? AND check_run_id = ? AND conclusion = 'failure'", betaRepo, dbConstraintIsolationCheckRun); count != 1 {
		t.Fatalf("l1train: beta failed check runs = %d, want 1", count)
	}
	if count := dbConstraintCount(t, db, "SELECT COUNT(*) FROM train_check_runs WHERE repo = ? AND check_run_id = ? AND conclusion = ''", alphaRepo, dbConstraintIsolationCheckRun); count != 1 {
		t.Fatalf("l1train: alpha in-progress check runs = %d, want 1", count)
	}
}

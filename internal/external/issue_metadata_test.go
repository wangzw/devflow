package external

import (
	"io/fs"
	"net/http"
	"reflect"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vislake/speed/pkg/core"
	speeddb "github.com/vislake/speed/pkg/db"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/testclock"
)

// insertOldIssueRow stores an issue row with the columns present before the metadata migration.
func insertOldIssueRow(t *testing.T, m *module, id ProjectID, number int, title string, open bool) {
	t.Helper()
	if err := m.db.Exec(
		`INSERT INTO external_issues (project_id, number, title, is_open, state_labels)
		 VALUES (?, ?, ?, ?, '[]')`,
		id, number, title, boolInt(open),
	).Error; err != nil {
		t.Fatalf("insert old issue %d: %v", number, err)
	}
}

func seedIssuePositions(t *testing.T, m *module, id ProjectID, since, fullAt string) {
	t.Helper()
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		if err := w.SetPosition(issueSinceKey, since); err != nil {
			return err
		}
		return w.SetPosition(issueFullKey, fullAt)
	})
}

// TestIssueMetadataListParsing checks that a list read parses type.name and
// created_at in UTC, leaves an absent type empty and makes no extra request.
func TestIssueMetadataListParsing(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	created := t0.Add(-2 * time.Hour)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "typed", State: "open", Type: "Bug",
		CreatedAt: created, UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "untyped", State: "open",
		CreatedAt: created.Add(time.Minute), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	facts := f.facts(t)
	one, ok := issueByNumber(facts, 1)
	if !ok {
		t.Fatal("issue 1 missing from facts")
	}
	if one.Type != "Bug" || !one.CreatedAt.Equal(created) || one.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 1 = %+v, want type Bug and created_at %v UTC", one, created)
	}
	two, ok := issueByNumber(facts, 2)
	if !ok {
		t.Fatal("issue 2 missing from facts")
	}
	if two.Type != "" || !two.CreatedAt.Equal(created.Add(time.Minute)) || two.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 2 = %+v, want empty type and created_at %v UTC", two, created.Add(time.Minute))
	}
	if requests := f.server.Requests(); len(requests) != 1 || requests[0].Path != issueListPath {
		t.Errorf("requests = %+v, want only the original issue list request", requests)
	}
}

// TestIssueMetadataCreatedAtOffsetResponse checks that a created_at with a
// non-UTC offset is stored and returned in UTC.
func TestIssueMetadataCreatedAtOffsetResponse(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	called := 0
	transport := issueRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == issueListPath {
			called++
			body := `[{"number":1,"title":"offset","state":"open","labels":[],` +
				`"created_at":"2026-05-06T15:08:09+08:00","updated_at":"2026-05-06T15:08:09+08:00",` +
				`"repository_url":"https://api.github.com/repos/example/app","type":{"name":"Bug"}}]`
			return issueJSONResponse(req, http.StatusOK, body), nil
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	f.m.gh = issueClient(t, f, transport)
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	if called != 1 {
		t.Errorf("list requests = %d, want 1", called)
	}
	one, ok := issueByNumber(f.facts(t), 1)
	if !ok {
		t.Fatal("issue 1 missing from facts")
	}
	want := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	if one.Type != "Bug" || !one.CreatedAt.Equal(want) || one.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 1 = %+v, want type Bug and created_at %v UTC", one, want)
	}
}

// TestIssueMetadataSingleQuery checks that a daily compare single-issue read
// parses type.name and created_at for typed and untyped issues.
func TestIssueMetadataSingleQuery(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	createdOne := t0.Add(-3 * time.Hour)
	createdTwo := t0.Add(-2 * time.Hour)
	for _, issue := range []fakegithub.Issue{
		{Number: 1, Title: "open", State: "open", CreatedAt: createdOne, UpdatedAt: t0.Add(-time.Minute)},
		{Number: 2, Title: "closes typed", State: "open", Type: "Task", CreatedAt: createdTwo, UpdatedAt: t0.Add(-10 * time.Minute)},
		{Number: 3, Title: "closes untyped", State: "open", CreatedAt: createdTwo, UpdatedAt: t0.Add(-9 * time.Minute)},
	} {
		f.setIssue(issue)
	}
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	f.advanceToFullDue(t)
	closedAt := f.clock.Now()
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "closes typed", State: "closed", Type: "Bug",
		CreatedAt: createdOne, UpdatedAt: t0.Add(-10 * time.Minute), ClosedAt: closedAt,
	})
	f.setIssue(fakegithub.Issue{
		Number: 3, Title: "closes untyped", State: "closed",
		CreatedAt: createdTwo, UpdatedAt: t0.Add(-9 * time.Minute), ClosedAt: closedAt,
	})
	if err := f.run(t); err != nil {
		t.Fatalf("daily compare read: %v", err)
	}
	facts := f.facts(t)
	two, ok := issueByNumber(facts, 2)
	if !ok {
		t.Fatal("issue 2 missing from facts")
	}
	if two.Open || two.Type != "Bug" || !two.CreatedAt.Equal(createdOne) || two.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 2 = %+v, want closed, type Bug, created_at %v UTC", two, createdOne)
	}
	three, ok := issueByNumber(facts, 3)
	if !ok {
		t.Fatal("issue 3 missing from facts")
	}
	if three.Open || three.Type != "" || !three.CreatedAt.Equal(createdTwo) || three.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 3 = %+v, want closed, empty type, created_at %v UTC", three, createdTwo)
	}
	if reqs := issueRequestsPath(f.server, issueListPath+"/2"); len(reqs) != 1 || reqs[0].Status != http.StatusOK {
		t.Errorf("issue 2 queries = %+v, want one 200", reqs)
	}
	if reqs := issueRequestsPath(f.server, issueListPath+"/3"); len(reqs) != 1 || reqs[0].Status != http.StatusOK {
		t.Errorf("issue 3 queries = %+v, want one 200", reqs)
	}
}

// TestIssueMetadataSnapshotRoundTrip checks that issue type and created_at
// round-trip through the snapshot, update separately and store UTC values.
func TestIssueMetadataSnapshotRoundTrip(t *testing.T) {
	t.Parallel()

	m := openModule(t, Options{Clock: testclock.New(testSnapshotStart)})
	id := addProject(t, m, Project{
		Name: "example/app", Target: "main", Baseline: "base", RegisteredAt: testSnapshotStart,
	}, "/clone")
	plusEight := time.FixedZone("plus8", 8*60*60)
	created := time.Date(2026, 3, 5, 15, 8, 9, 0, plusEight)
	issues := []Issue{
		{Number: 10, Title: "typed", Open: true, StateLabels: []string{"bug"}, Type: "Bug", CreatedAt: created},
		{Number: 2, Title: "untyped", Open: true, StateLabels: []string{}},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutIssues(issues) })

	var got []Issue
	facts, err := m.Facts(m.db, id)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	got = facts.Issues
	want := []Issue{
		{Number: 2, Title: "untyped", Open: true, StateLabels: []string{}},
		{Number: 10, Title: "typed", Open: true, StateLabels: []string{"bug"}, Type: "Bug", CreatedAt: created.UTC()},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Facts.Issues = %+v, want %+v", got, want)
	}
	if got[1].CreatedAt.Location() != time.UTC {
		t.Errorf("created_at location = %v, want UTC", got[1].CreatedAt.Location())
	}

	var typeText, createdText string
	if err := m.db.Raw(
		`SELECT type, created_at FROM external_issues WHERE project_id = ? AND number = ?`, id, 10,
	).Row().Scan(&typeText, &createdText); err != nil {
		t.Fatalf("read raw typed issue: %v", err)
	}
	const createdStored = "2026-03-05T07:08:09.000000000Z"
	if typeText != "Bug" || createdText != createdStored {
		t.Errorf("raw typed issue = %q/%q, want Bug/%q", typeText, createdText, createdStored)
	}
	var createdIsNull int
	if err := m.db.Raw(
		`SELECT created_at IS NULL FROM external_issues WHERE project_id = ? AND number = ?`, id, 2,
	).Scan(&createdIsNull).Error; err != nil {
		t.Fatalf("read raw untyped issue: %v", err)
	}
	if createdIsNull != 1 {
		t.Errorf("untyped created_at IS NULL = %d, want 1", createdIsNull)
	}

	updatedCreated := time.Date(2026, 4, 6, 17, 8, 9, 0, plusEight)
	updated := []Issue{
		{Number: 10, Title: "typed", Open: true, StateLabels: []string{"bug"}, Type: "Task", CreatedAt: updatedCreated},
		{Number: 2, Title: "untyped", Open: true, StateLabels: []string{}},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutIssues(updated) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Issues()
		return err
	})
	want[1].Type = "Task"
	want[1].CreatedAt = updatedCreated.UTC()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Issues after update = %+v, want %+v", got, want)
	}

	onlyType := []Issue{
		{Number: 10, Title: "typed", Open: true, StateLabels: []string{"bug"}, Type: "Feature", CreatedAt: updatedCreated},
		{Number: 2, Title: "untyped", Open: true, StateLabels: []string{}},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutIssues(onlyType) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Issues()
		return err
	})
	want[1].Type = "Feature"
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Issues after type-only update = %+v, want %+v", got, want)
	}

	onlyCreated := []Issue{
		{Number: 10, Title: "typed", Open: true, StateLabels: []string{"bug"}, Type: "Feature", CreatedAt: created},
		{Number: 2, Title: "untyped", Open: true, StateLabels: []string{}},
	}
	snapshotWrite(t, m, id, func(w *snapshotWriter) error { return w.PutIssues(onlyCreated) })
	snapshotWrite(t, m, id, func(w *snapshotWriter) error {
		var err error
		got, err = w.Issues()
		return err
	})
	want[1].CreatedAt = created.UTC()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Issues after created_at-only update = %+v, want %+v", got, want)
	}
}

// TestIssueMetadataMigrationDefaults checks that upgrading from 0002 gives old
// issue rows an empty type and a null created_at.
func TestIssueMetadataMigrationDefaults(t *testing.T) {
	t.Parallel()

	files := fstest.MapFS{}
	for _, name := range []string{"0001_projects.sql", "0002_observation.sql"} {
		body, err := fs.ReadFile(migrationFiles, "migrations/sqlite/"+name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		files["sqlite/"+name] = &fstest.MapFile{Data: body}
	}
	oldModule := core.Module{
		Name:      ModuleName,
		Resources: []any{speeddb.Migrations{FS: files}},
	}
	dir := t.TempDir()
	first := &fixedTempDirTB{TB: t, dir: dir}
	t.Cleanup(first.runCleanups)
	firstDB := dbtest.Open(first, oldModule)
	if err := firstDB.Exec(
		`INSERT INTO projects (repo_id, name, target, baseline, clone, registered_at) VALUES (?, ?, ?, ?, ?, ?)`,
		42, "example/old", "main", "base", "/clone", testSnapshotStart,
	).Error; err != nil {
		t.Fatalf("insert old project: %v", err)
	}
	var projectID ProjectID
	if err := firstDB.Raw(`SELECT id FROM projects WHERE repo_id = ?`, 42).Scan(&projectID).Error; err != nil {
		t.Fatalf("read old project id: %v", err)
	}
	if err := firstDB.Exec(
		`INSERT INTO external_issues (project_id, number, title, is_open, state_labels)
		 VALUES (?, ?, ?, ?, '[]')`,
		projectID, 7, "old issue", 1,
	).Error; err != nil {
		t.Fatalf("insert old issue: %v", err)
	}
	first.runCleanups()

	second := &fixedTempDirTB{TB: t, dir: dir}
	t.Cleanup(second.runCleanups)
	db := dbtest.Open(second, Module(Options{Clock: testclock.New(testSnapshotStart)}))
	var typeText string
	var createdIsNull int
	if err := db.Raw(
		`SELECT type, created_at IS NULL FROM external_issues WHERE project_id = ? AND number = ?`, projectID, 7,
	).Row().Scan(&typeText, &createdIsNull); err != nil {
		t.Fatalf("read migrated issue: %v", err)
	}
	if typeText != "" || createdIsNull != 1 {
		t.Errorf("migrated issue columns = %q/%d, want empty/NULL", typeText, createdIsNull)
	}
	m := newModule(Options{Clock: testclock.New(testSnapshotStart)}, db)
	facts, err := m.Facts(db, projectID)
	if err != nil {
		t.Fatalf("Facts: %v", err)
	}
	issue, ok := issueByNumber(facts, 7)
	if !ok || issue.Type != "" || !issue.CreatedAt.IsZero() {
		t.Errorf("migrated issue = %+v ok=%v, want empty type and zero created_at", issue, ok)
	}
}

// TestIssueMetadataBackfillUpgrade checks that an upgraded project reads every
// issue once, fills metadata, keeps old rows outside the list and later reads
// incrementally.
func TestIssueMetadataBackfillUpgrade(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	createdThree := t0.Add(-3 * time.Hour)
	createdOne := t0.Add(-2 * time.Hour)
	createdTwo := t0.Add(-110 * time.Minute)
	f.setIssue(fakegithub.Issue{
		Number: 3, Title: "old bug three", State: "open", Type: "Bug",
		CreatedAt: createdThree, UpdatedAt: t0.Add(-2 * time.Hour),
	})
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "bug one", State: "open", Type: "Bug",
		CreatedAt: createdOne, UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "plain two", State: "open",
		CreatedAt: createdTwo, UpdatedAt: t0.Add(-9 * time.Minute),
	})
	insertOldIssueRow(t, f.m, f.id, 3, "old bug three", true)
	insertOldIssueRow(t, f.m, f.id, 1, "bug one", true)
	insertOldIssueRow(t, f.m, f.id, 99, "gone from list", true)
	const oldSinceText = "2026-05-06T06:08:09Z"
	const fullAtText = "2026-05-06T07:08:09Z"
	seedIssuePositions(t, f.m, f.id, oldSinceText, fullAtText)
	if got := f.positions(t).Get("issues.metadata"); got != "" {
		t.Fatalf("simulated upgrade already has metadata marker %q", got)
	}

	if err := f.run(t); err != nil {
		t.Fatalf("backfill read: %v", err)
	}
	requests := f.server.Requests()
	if len(requests) != 1 {
		t.Fatalf("backfill requests = %d, want 1: %+v", len(requests), requests)
	}
	if requests[0].Path != issueListPath {
		t.Errorf("backfill request path = %q, want %q", requests[0].Path, issueListPath)
	}
	q := requestQuery(t, requests[0])
	if q.Get("state") != "all" || q.Get("sort") != "created" || q.Get("direction") != "asc" || q.Get("since") != "" {
		t.Errorf("backfill query = %q, want full created read without since", requests[0].Query)
	}
	facts := f.facts(t)
	if nums := issueNumbers(facts); !reflect.DeepEqual(nums, []int{1, 2, 3, 99}) {
		t.Fatalf("issues after backfill = %v, want [1 2 3 99] keeping row 99", nums)
	}
	three, _ := issueByNumber(facts, 3)
	if three.Type != "Bug" || !three.CreatedAt.Equal(createdThree) || three.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 3 after backfill = %+v, want Bug at %v UTC", three, createdThree)
	}
	one, _ := issueByNumber(facts, 1)
	if one.Type != "Bug" || !one.CreatedAt.Equal(createdOne) || one.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 1 after backfill = %+v, want Bug at %v UTC", one, createdOne)
	}
	two, _ := issueByNumber(facts, 2)
	if two.Type != "" || !two.CreatedAt.Equal(createdTwo) || two.CreatedAt.Location() != time.UTC {
		t.Errorf("issue 2 after backfill = %+v, want empty type at %v UTC", two, createdTwo)
	}
	old, _ := issueByNumber(facts, 99)
	if old.Type != "" || !old.CreatedAt.IsZero() {
		t.Errorf("old row 99 after backfill = %+v, want unchanged metadata", old)
	}
	after := f.positions(t)
	if got := after.Get("issues.metadata"); got != "1" {
		t.Errorf("metadata marker = %q, want %q", got, "1")
	}
	if got := after.Get(issueSinceKey); got != oldSinceText {
		t.Errorf("since after backfill = %q, want unchanged %q", got, oldSinceText)
	}
	if got := after.Get(issueFullKey); got != fullAtText {
		t.Errorf("full_at after backfill = %q, want unchanged %q", got, fullAtText)
	}

	if err := f.run(t); err != nil {
		t.Fatalf("incremental read after backfill: %v", err)
	}
	requests = f.server.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests after second round = %d, want 2: %+v", len(requests), requests)
	}
	q = requestQuery(t, requests[1])
	if requests[1].Path != issueListPath || q.Get("sort") != "updated" || q.Get("state") != "all" ||
		q.Get("direction") != "asc" || q.Get("since") != oldSinceText {
		t.Errorf("second round request = %s?%s, want incremental from %s", requests[1].Path, requests[1].Query, oldSinceText)
	}
	const nextSinceText = "2026-05-06T06:54:09Z"
	if got := f.positions(t).Get(issueSinceKey); got != nextSinceText {
		t.Errorf("since after incremental read = %q, want %q", got, nextSinceText)
	}
}

// TestIssueMetadataBackfillKeepsDailyCompare checks that backfill does not
// replace the daily full comparison and still removes a deleted open issue.
func TestIssueMetadataBackfillKeepsDailyCompare(t *testing.T) {
	t.Parallel()

	f := newIssueFixture(t)
	t0 := issueStart
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "keep", State: "open", Type: "Bug",
		CreatedAt: t0.Add(-2 * time.Hour), UpdatedAt: t0.Add(-10 * time.Minute),
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "delete", State: "open",
		CreatedAt: t0.Add(-2 * time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("first read: %v", err)
	}
	const fullAtText = "2026-05-06T07:08:09Z"
	snapshotWrite(t, f.m, f.id, func(w *snapshotWriter) error {
		if err := w.SetPosition("issues.metadata", ""); err != nil {
			return err
		}
		return w.SetPosition(issueFullKey, "2026-05-05T06:08:09Z")
	})
	f.setIssue(fakegithub.Issue{
		Number: 2, Title: "delete", State: "open", Deleted: true,
		CreatedAt: t0.Add(-2 * time.Hour), UpdatedAt: t0.Add(-9 * time.Minute),
	})
	if err := f.run(t); err != nil {
		t.Fatalf("backfill with daily compare: %v", err)
	}
	if nums := issueNumbers(f.facts(t)); !reflect.DeepEqual(nums, []int{1}) {
		t.Errorf("issues after backfill with daily compare = %v, want [1]", nums)
	}
	pos := f.positions(t)
	if got := pos.Get("issues.metadata"); got != "1" {
		t.Errorf("metadata marker = %q, want 1", got)
	}
	if got := pos.Get(issueFullKey); got != fullAtText {
		t.Errorf("full_at = %q, want updated to %q by daily compare", got, fullAtText)
	}
}

// TestIssueMetadataBackfillFailEachWrite checks that a failed write during
// backfill leaves fields and marker unset, and a retry writes both.
func TestIssueMetadataBackfillFailEachWrite(t *testing.T) {
	t.Parallel()

	fault := dbtest.NewWriteFault()
	f := newIssueFixture(t, snapshotFaultModule(fault))
	t0 := issueStart
	created := t0.Add(-2 * time.Hour)
	f.setIssue(fakegithub.Issue{
		Number: 1, Title: "bug one", State: "open", Type: "Bug",
		CreatedAt: created, UpdatedAt: t0.Add(-10 * time.Minute),
	})
	insertOldIssueRow(t, f.m, f.id, 1, "bug one", true)
	seedIssuePositions(t, f.m, f.id, "2026-05-06T06:08:09Z", "2026-05-06T07:08:09Z")
	p := f.part(t)
	dbtest.FailEachWrite(t, f.m.db, fault, func() error {
		return runPart(t, f.m, f.id, p)
	})
	facts := f.facts(t)
	one, ok := issueByNumber(facts, 1)
	if !ok || one.Type != "Bug" || !one.CreatedAt.Equal(created) {
		t.Errorf("issue 1 after FailEachWrite retry = %+v ok=%v, want Bug at %v", one, ok, created)
	}
	if got := f.positions(t).Get("issues.metadata"); got != "1" {
		t.Errorf("metadata marker after retry = %q, want 1", got)
	}
}

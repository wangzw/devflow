package external

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func commentsQueryModule(t *testing.T) (*gorm.DB, *module) {
	t.Helper()
	db := dbtest.Open(t, Module(Options{}))
	return db, newModule(Options{}, db)
}

func insertCommentsQueryProject(t *testing.T, db *gorm.DB, id int64, name string) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO projects (id, repo_id, name, target, baseline, clone, registered_at)
		 VALUES (?, ?, ?, 'main', 'base', '', ?)`,
		id, id, name, timeText(testSnapshotStart),
	).Error; err != nil {
		t.Fatalf("insert project %d: %v", id, err)
	}
}

func insertCommentsQueryRow(t *testing.T, db *gorm.DB, project int64, comment, issue int64, createdAt any, seq int64) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO external_issue_comments (project_id, comment_id, issue, created_at, seq)
		 VALUES (?, ?, ?, ?, ?)`,
		project, comment, issue, createdAt, seq,
	).Error; err != nil {
		t.Fatalf("insert comment %d: %v", comment, err)
	}
}

func commentsQueryAt(minutes int) string {
	return timeText(time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC).Add(time.Duration(minutes) * time.Minute))
}

func TestIssueCommentsBoundariesExclusionLatestAndIsolation(t *testing.T) {
	t.Parallel()
	db, m := commentsQueryModule(t)
	insertCommentsQueryProject(t, db, 1, "example/one")
	insertCommentsQueryProject(t, db, 2, "example/two")

	insertCommentsQueryRow(t, db, 1, 10, 7, commentsQueryAt(5), 5)
	insertCommentsQueryRow(t, db, 1, 11, 7, commentsQueryAt(6), 6)
	insertCommentsQueryRow(t, db, 1, 12, 7, commentsQueryAt(7), 7)
	insertCommentsQueryRow(t, db, 1, 13, 7, commentsQueryAt(8), 8)
	insertCommentsQueryRow(t, db, 1, 14, 7, commentsQueryAt(10), 10)
	// Same project, other issue and other project, same issue: must not count.
	insertCommentsQueryRow(t, db, 1, 20, 8, commentsQueryAt(50), 6)
	insertCommentsQueryRow(t, db, 2, 21, 7, commentsQueryAt(50), 7)

	cases := []struct {
		name           string
		id             ProjectID
		issue          int
		after, through int64
		except         []int64
		wantCount      int
		wantLatest     int // minutes after base; -1 means zero
	}{
		{name: "range", id: 1, issue: 7, after: 5, through: 8, wantCount: 3, wantLatest: 8},
		{name: "after excluded", id: 1, issue: 7, after: 6, through: 8, wantCount: 2, wantLatest: 8},
		{name: "through included", id: 1, issue: 7, after: 5, through: 7, wantCount: 2, wantLatest: 7},
		{name: "except", id: 1, issue: 7, after: 5, through: 8, except: []int64{7}, wantCount: 2, wantLatest: 8},
		{name: "except latest", id: 1, issue: 7, after: 5, through: 8, except: []int64{8}, wantCount: 2, wantLatest: 7},
		{name: "except empty", id: 1, issue: 7, after: 5, through: 8, except: []int64{}, wantCount: 3, wantLatest: 8},
		{name: "except nil", id: 1, issue: 7, after: 5, through: 8, except: nil, wantCount: 3, wantLatest: 8},
		{name: "all excepted", id: 1, issue: 7, after: 5, through: 8, except: []int64{6, 7, 8}, wantCount: 0, wantLatest: -1},
		{name: "after equals through", id: 1, issue: 7, after: 8, through: 8, wantCount: 0, wantLatest: -1},
		{name: "after past through", id: 1, issue: 7, after: 10, through: 5, wantCount: 0, wantLatest: -1},
		{name: "missing issue", id: 1, issue: 99, after: 0, through: 100, wantCount: 0, wantLatest: -1},
		{name: "missing project", id: 99, issue: 7, after: 0, through: 100, wantCount: 0, wantLatest: -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := IssueComments(db, tc.id, tc.issue, tc.after, tc.through, tc.except)
			if err != nil {
				t.Fatalf("IssueComments: %v", err)
			}
			if got.Count != tc.wantCount {
				t.Fatalf("Count = %d, want %d", got.Count, tc.wantCount)
			}
			wantLatest := time.Time{}
			if tc.wantLatest >= 0 {
				wantLatest = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC).Add(time.Duration(tc.wantLatest) * time.Minute)
			}
			if !got.Latest.Equal(wantLatest) {
				t.Fatalf("Latest = %v, want %v", got.Latest, wantLatest)
			}
			viaService, err := m.IssueComments(db, tc.id, tc.issue, tc.after, tc.through, tc.except)
			if err != nil {
				t.Fatalf("Service.IssueComments: %v", err)
			}
			if viaService != got {
				t.Fatalf("Service.IssueComments = %+v, package = %+v", viaService, got)
			}
		})
	}
}

func TestIssueCommentsLargeExclusionAndTimeErrors(t *testing.T) {
	t.Parallel()
	db, m := commentsQueryModule(t)
	insertCommentsQueryProject(t, db, 1, "example/one")
	insertCommentsQueryRow(t, db, 1, 1000, 7, commentsQueryAt(1), 1000)
	insertCommentsQueryRow(t, db, 1, 1001, 7, nil, 1001)
	insertCommentsQueryRow(t, db, 1, 1002, 7, "", 1002)
	insertCommentsQueryRow(t, db, 1, 1003, 7, commentsQueryAt(3), 1003)

	// Exclusion values are filtered in memory while rows stream in keyset
	// batches, so many values do not affect the query parameters.
	except := make([]int64, 0, 1003)
	for seq := int64(-1000); seq < 0; seq++ {
		except = append(except, seq)
	}
	except = append(except, 1000, 1001, 1002)
	got, err := IssueComments(db, 1, 7, 0, 2000, except)
	if err != nil {
		t.Fatalf("IssueComments large except: %v", err)
	}
	if got.Count != 1 || !got.Latest.Equal(time.Date(2026, 2, 3, 4, 8, 6, 0, time.UTC)) {
		t.Fatalf("large except result = %+v, want one row at +3m", got)
	}
	viaService, err := m.IssueComments(db, 1, 7, 0, 2000, except)
	if err != nil || viaService != got {
		t.Fatalf("Service.IssueComments large except = %+v, %v; want %+v", viaService, err, got)
	}

	// Rows with no creation time count, with latest left zero when all are empty.
	empty, err := IssueComments(db, 1, 7, 1000, 1002, nil)
	if err != nil {
		t.Fatalf("IssueComments empty times: %v", err)
	}
	if empty.Count != 2 || !empty.Latest.IsZero() {
		t.Fatalf("empty times = %+v, want Count 2 and zero Latest", empty)
	}

	insertCommentsQueryRow(t, db, 1, 1004, 7, "not-a-time", 1004)
	if _, err := IssueComments(db, 1, 7, 0, 2000, nil); err == nil {
		t.Fatal("IssueComments with malformed created_at returned nil error")
	}
	if _, err := m.IssueComments(db, 1, 7, 0, 2000, nil); err == nil {
		t.Fatal("Service.IssueComments with malformed created_at returned nil error")
	}
}

func TestIssueCommentsExclusionAboveParameterLimitAndBatches(t *testing.T) {
	t.Parallel()
	db, m := commentsQueryModule(t)
	insertCommentsQueryProject(t, db, 1, "example/one")
	const total = 1200
	for seq := int64(1); seq <= total; seq++ {
		insertCommentsQueryRow(t, db, 1, seq, 7, commentsQueryAt(int(seq)), seq)
	}

	excludedSeqs := []int64{1, 500, 501, 1000, 1200}
	except := make([]int64, 0, 33000+len(excludedSeqs))
	for seq := int64(1); seq <= 33000; seq++ {
		except = append(except, -seq)
	}
	except = append(except, excludedSeqs...)

	got, err := IssueComments(db, 1, 7, 0, total, except)
	if err != nil {
		t.Fatalf("IssueComments parameter limit except: %v", err)
	}
	if got.Count != total-len(excludedSeqs) {
		t.Fatalf("Count = %d, want %d", got.Count, total-len(excludedSeqs))
	}
	wantLatest := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC).Add((total - 1) * time.Minute)
	if !got.Latest.Equal(wantLatest) {
		t.Fatalf("Latest = %v, want %v", got.Latest, wantLatest)
	}
	viaService, err := m.IssueComments(db, 1, 7, 0, total, except)
	if err != nil || viaService != got {
		t.Fatalf("Service.IssueComments = %+v, %v; want %+v", viaService, err, got)
	}

	// A malformed creation time in a later batch still reaches the caller.
	insertCommentsQueryRow(t, db, 1, 2000, 7, "not-a-time", 1201)
	if _, err := IssueComments(db, 1, 7, 0, 1201, nil); err == nil {
		t.Fatal("IssueComments with malformed created_at in later batch returned nil error")
	}
}

func TestIssueCommentsReadOnlyTransactionNoWritesOrWake(t *testing.T) {
	t.Parallel()
	db, m := commentsQueryModule(t)
	insertCommentsQueryProject(t, db, 1, "example/one")
	insertCommentsQueryRow(t, db, 1, 1, 7, commentsQueryAt(1), 1)

	tx := db.Begin(&sql.TxOptions{ReadOnly: true})
	if tx.Error != nil {
		t.Fatalf("begin read-only transaction: %v", tx.Error)
	}
	wake := m.Subscribe()
	got, err := IssueComments(tx, 1, 7, 0, 1, nil)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("IssueComments in read-only tx: %v", err)
	}
	if got.Count != 1 {
		_ = tx.Rollback()
		t.Fatalf("Count = %d, want 1", got.Count)
	}
	viaService, err := m.IssueComments(tx, 1, 7, 0, 1, nil)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("Service.IssueComments in read-only tx: %v", err)
	}
	if viaService != got {
		_ = tx.Rollback()
		t.Fatalf("Service.IssueComments = %+v, package = %+v", viaService, got)
	}
	refs, err := CommentedIssues(tx, 1)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("CommentedIssues in read-only tx: %v", err)
	}
	if len(refs) != 1 || refs[0] != (IssueRef{ProjectID: 1, Issue: 7}) {
		_ = tx.Rollback()
		t.Fatalf("refs = %+v, want one ref for project 1 issue 7", refs)
	}
	serviceRefs, err := m.CommentedIssues(tx, 1)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("Service.CommentedIssues in read-only tx: %v", err)
	}
	if !slices.Equal(serviceRefs, refs) {
		_ = tx.Rollback()
		t.Fatalf("Service.CommentedIssues = %+v, package = %+v", serviceRefs, refs)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback read-only tx: %v", err)
	}
	select {
	case <-wake:
		t.Fatal("read-only queries woke subscribers")
	default:
	}

	var count int
	if err := db.Raw(`SELECT COUNT(*) FROM external_issue_comments`).Scan(&count).Error; err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("comment rows = %d after read-only queries, want 1", count)
	}
}

func TestCommentedIssuesThroughDedupSortAndIsolation(t *testing.T) {
	t.Parallel()
	db, m := commentsQueryModule(t)
	insertCommentsQueryProject(t, db, 1, "example/one")
	insertCommentsQueryProject(t, db, 2, "example/two")

	insertCommentsQueryRow(t, db, 2, 1, 3, commentsQueryAt(1), 10)
	insertCommentsQueryRow(t, db, 1, 2, 8, commentsQueryAt(1), 5)
	insertCommentsQueryRow(t, db, 1, 3, 7, commentsQueryAt(1), 5)
	insertCommentsQueryRow(t, db, 1, 4, 7, commentsQueryAt(9), 20)
	insertCommentsQueryRow(t, db, 2, 5, 1, commentsQueryAt(1), 100)
	// No ledger or issue entry tables are needed; rows alone define the answer.

	cases := []struct {
		name    string
		through int64
		want    []IssueRef
	}{
		{name: "below all sequences", through: 4, want: []IssueRef{}},
		{name: "through boundary", through: 10, want: []IssueRef{{1, 7}, {1, 8}, {2, 3}}},
		{name: "includes later", through: 100, want: []IssueRef{{1, 7}, {1, 8}, {2, 1}, {2, 3}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CommentedIssues(db, tc.through)
			if err != nil {
				t.Fatalf("CommentedIssues: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("CommentedIssues = %+v, want %+v", got, tc.want)
			}
			viaService, err := m.CommentedIssues(db, tc.through)
			if err != nil {
				t.Fatalf("Service.CommentedIssues: %v", err)
			}
			if !slices.Equal(viaService, tc.want) {
				t.Fatalf("Service.CommentedIssues = %+v, want %+v", viaService, tc.want)
			}
		})
	}
}

func TestCommentedIssuesEmptyTableAndServiceInterface(t *testing.T) {
	t.Parallel()
	db, m := commentsQueryModule(t)
	var svc Service = m
	refs, err := svc.CommentedIssues(db, 10)
	if err != nil {
		t.Fatalf("CommentedIssues empty table: %v", err)
	}
	if len(refs) != 0 {
		t.Fatalf("CommentedIssues on empty table = %+v, want empty", refs)
	}
	if _, err := svc.IssueComments(db, 1, 7, 0, 10, nil); err != nil {
		t.Fatalf("IssueComments missing project: %v", err)
	}
}

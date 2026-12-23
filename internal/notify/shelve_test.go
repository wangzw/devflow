package notify

import (
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

// TestShelvedRoundTripAndOrder checks Shelved returns rows ordered by project, source, and sequence.
func TestShelvedRoundTripAndOrder(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{})).WithContext(t.Context())
	m := &module{}

	empty, err := m.Shelved(db)
	if err != nil {
		t.Fatalf("Shelved on empty table: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("Shelved on empty table = %+v, want no rows", empty)
	}

	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	rows := []ShelvedChange{
		{Project: 2, Source: "ledger", Seq: 5, Attempts: 2, LastError: "ledger five", FirstFailedAt: base.Add(5 * time.Minute), LastFailedAt: base.Add(9 * time.Minute)},
		{Project: 0, Source: "external", Seq: 9, Attempts: 1, LastError: "no project", FirstFailedAt: base.Add(9 * time.Minute), LastFailedAt: base.Add(10 * time.Minute)},
		{Project: 2, Source: "external", Seq: 3, Attempts: 4, LastError: "external three", FirstFailedAt: base.Add(3 * time.Minute), LastFailedAt: base.Add(8 * time.Minute)},
		{Project: 2, Source: "ledger", Seq: 2, Attempts: 1, LastError: "ledger two", FirstFailedAt: base.Add(2 * time.Minute), LastFailedAt: base.Add(4 * time.Minute)},
		{Project: 2, Source: "train", Seq: 1, Attempts: 3, LastError: "train one", FirstFailedAt: base.Add(time.Minute), LastFailedAt: base.Add(7 * time.Minute)},
		{Project: 1, Source: "train", Seq: 4, Attempts: 1, LastError: "train four", FirstFailedAt: base.Add(4 * time.Minute), LastFailedAt: base.Add(6 * time.Minute)},
	}
	for _, row := range rows {
		if err := db.Exec(`INSERT INTO notify_shelved
			(stream, seq, project_id, attempts, last_error, first_failed_at, last_failed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			row.Source, row.Seq, row.Project, row.Attempts, row.LastError,
			row.FirstFailedAt, row.LastFailedAt).Error; err != nil {
			t.Fatalf("insert shelved %s/%d: %v", row.Source, row.Seq, err)
		}
	}

	got, err := m.Shelved(db)
	if err != nil {
		t.Fatalf("Shelved: %v", err)
	}
	want := []ShelvedChange{
		rows[1],
		rows[5],
		rows[2],
		rows[3],
		rows[0],
		rows[4],
	}
	if len(got) != len(want) {
		t.Fatalf("Shelved returned %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Project != want[i].Project ||
			got[i].Source != want[i].Source ||
			got[i].Seq != want[i].Seq ||
			got[i].Attempts != want[i].Attempts ||
			got[i].LastError != want[i].LastError ||
			!got[i].FirstFailedAt.Equal(want[i].FirstFailedAt) ||
			!got[i].LastFailedAt.Equal(want[i].LastFailedAt) {
			t.Errorf("Shelved[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestShelvedReadsCallerTransactionWithoutCommit checks Shelved reads uncommitted rows in the caller transaction without committing.
func TestShelvedReadsCallerTransactionWithoutCommit(t *testing.T) {
	t.Parallel()
	handle := dbtest.Open(t, Module(Options{})).WithContext(t.Context())
	m := &module{}
	at := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)

	tx := handle.Begin()
	if tx.Error != nil {
		t.Fatalf("begin transaction: %v", tx.Error)
	}
	if err := insertShelved(tx, ShelvedChange{
		Project:       external.ProjectID(3),
		Source:        "ledger",
		Seq:           12,
		Attempts:      1,
		LastError:     "temporary failure",
		FirstFailedAt: at,
		LastFailedAt:  at,
	}); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("insert in caller transaction: %v", err)
	}

	got, err := m.Shelved(tx)
	if err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("Shelved in caller transaction: %v", err)
	}
	if len(got) != 1 || got[0].Seq != 12 || got[0].Project != 3 {
		_ = tx.Rollback().Error
		t.Fatalf("Shelved in caller transaction = %+v, want the uncommitted row", got)
	}

	var outside int
	if err := handle.Raw("SELECT count(*) FROM notify_shelved").Scan(&outside).Error; err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("count outside transaction: %v", err)
	}
	if outside != 0 {
		_ = tx.Rollback().Error
		t.Fatalf("notify_shelved has %d rows outside the caller transaction, want 0", outside)
	}

	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("rollback caller transaction: %v", err)
	}
	if err := handle.Raw("SELECT count(*) FROM notify_shelved").Scan(&outside).Error; err != nil {
		t.Fatalf("count after rollback: %v", err)
	}
	if outside != 0 {
		t.Fatalf("notify_shelved has %d rows after rollback, want 0", outside)
	}
}

// TestShelvedReturnsDatabaseError checks Shelved returns a database error when notify_shelved is missing.
func TestShelvedReturnsDatabaseError(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{})).WithContext(t.Context())
	if err := db.Exec("DROP TABLE notify_shelved").Error; err != nil {
		t.Fatalf("drop notify_shelved: %v", err)
	}
	if _, err := (&module{}).Shelved(db); err == nil {
		t.Fatal("Shelved returned nil error with notify_shelved missing")
	}
}

// TestShelvedTableHelpers checks the shelving table insert, list, claim, update, and delete helpers.
func TestShelvedTableHelpers(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{})).WithContext(t.Context())
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	first := ShelvedChange{
		Project:       2,
		Source:        "train",
		Seq:           7,
		Attempts:      1,
		LastError:     "first error",
		FirstFailedAt: at,
		LastFailedAt:  at,
	}
	second := ShelvedChange{
		Project:       0,
		Source:        "external",
		Seq:           3,
		Attempts:      1,
		LastError:     "second error",
		FirstFailedAt: at.Add(time.Minute),
		LastFailedAt:  at.Add(time.Minute),
	}
	if err := insertShelved(db, first); err != nil {
		t.Fatalf("insertShelved first: %v", err)
	}
	if err := insertShelved(db, second); err != nil {
		t.Fatalf("insertShelved second: %v", err)
	}

	listed, err := listShelvedForRetry(db)
	if err != nil {
		t.Fatalf("listShelvedForRetry: %v", err)
	}
	if len(listed) != 2 || listed[0].Source != "train" || listed[1].Source != "external" {
		t.Fatalf("listShelvedForRetry = %+v, want train then external by first failure time", listed)
	}

	claimed, ok, err := claimShelved(db, "train", 7)
	if err != nil {
		t.Fatalf("claimShelved: %v", err)
	}
	if !ok || claimed.Project != 2 || claimed.Seq != 7 || claimed.Attempts != 1 {
		t.Fatalf("claimShelved = %+v, %v, want train/7 attempts 1", claimed, ok)
	}
	if _, ok, err := claimShelved(db, "train", 99); err != nil || ok {
		t.Fatalf("claimShelved missing row = %v, %v, want false, nil", ok, err)
	}

	lastFailedAt := at.Add(time.Hour)
	if err := updateShelvedFailure(db, "train", 7, "retry error", lastFailedAt); err != nil {
		t.Fatalf("updateShelvedFailure: %v", err)
	}
	updated, ok, err := claimShelved(db, "train", 7)
	if err != nil || !ok {
		t.Fatalf("claimShelved after update = %v, %v", ok, err)
	}
	if updated.Attempts != 2 || updated.LastError != "retry error" ||
		!updated.FirstFailedAt.Equal(at) || !updated.LastFailedAt.Equal(lastFailedAt) {
		t.Errorf("updated shelved change = %+v, want attempts 2, retry error, first %v, last %v", updated, at, lastFailedAt)
	}

	if err := deleteShelved(db, "train", 7); err != nil {
		t.Fatalf("deleteShelved: %v", err)
	}
	if _, ok, err := claimShelved(db, "train", 7); err != nil || ok {
		t.Fatalf("claimShelved after delete = %v, %v, want false, nil", ok, err)
	}
}

// TestListShelvedForRetryOrder confirms earlier first failure times come first
// across sources, with ties broken by ledger, external, train, then sequence.
func TestListShelvedForRetryOrder(t *testing.T) {
	t.Parallel()
	db := dbtest.Open(t, Module(Options{})).WithContext(t.Context())
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	rows := []ShelvedChange{
		{Project: 1, Source: "train", Seq: 4, Attempts: 1, LastError: "tie train", FirstFailedAt: base, LastFailedAt: base},
		{Project: 1, Source: "external", Seq: 9, Attempts: 1, LastError: "tie external nine", FirstFailedAt: base, LastFailedAt: base},
		{Project: 1, Source: "ledger", Seq: 5, Attempts: 1, LastError: "tie ledger five", FirstFailedAt: base, LastFailedAt: base},
		{Project: 1, Source: "train", Seq: 1, Attempts: 1, LastError: "earliest train", FirstFailedAt: base.Add(-time.Hour), LastFailedAt: base},
		{Project: 1, Source: "external", Seq: 2, Attempts: 1, LastError: "tie external two", FirstFailedAt: base, LastFailedAt: base},
		{Project: 1, Source: "ledger", Seq: 1, Attempts: 1, LastError: "tie ledger one", FirstFailedAt: base, LastFailedAt: base},
	}
	for _, row := range rows {
		if err := insertShelved(db, row); err != nil {
			t.Fatalf("insert shelved %s/%d: %v", row.Source, row.Seq, err)
		}
	}
	got, err := listShelvedForRetry(db)
	if err != nil {
		t.Fatalf("listShelvedForRetry: %v", err)
	}
	want := []ShelvedChange{
		rows[3],
		rows[5],
		rows[2],
		rows[4],
		rows[1],
		rows[0],
	}
	if len(got) != len(want) {
		t.Fatalf("listShelvedForRetry returned %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Source != want[i].Source || got[i].Seq != want[i].Seq ||
			!got[i].FirstFailedAt.Equal(want[i].FirstFailedAt) {
			t.Errorf("listShelvedForRetry[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestShelvedPublishedCallsHook checks Published invokes the published hook on every call.
func TestShelvedPublishedCallsHook(t *testing.T) {
	original := publishedHook
	t.Cleanup(func() { publishedHook = original })

	calls := 0
	publishedHook = func() { calls++ }
	m := &module{}
	m.Published()
	m.Published()
	if calls != 2 {
		t.Fatalf("Published hook calls = %d, want 2", calls)
	}
}

package ledger

import (
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/testkit/dbtest"
)

func lcJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("ledger test: encoding JSON: %v", err)
	}
	return data
}

func lcCIFinished(t *testing.T, project external.ProjectID, attempt int, started, finished time.Time) external.Change {
	t.Helper()
	return external.Change{
		ProjectID: project,
		Kind:      external.ChangeTargetCIFinished,
		At:        finished,
		Data: lcJSON(t, external.TargetCIFinishedData{
			Commit:     "0123456789abcdef",
			Attempt:    attempt,
			StartedAt:  started,
			FinishedAt: finished,
		}),
	}
}

func lcMetrics(t *testing.T, f *fixture) []metricRow {
	t.Helper()
	var rows []metricRow
	if err := f.db.Order("project_id ASC, at ASC, value ASC").Find(&rows).Error; err != nil {
		t.Fatalf("ledger test: loading metrics: %v", err)
	}
	return rows
}

func lcPosition(t *testing.T, f *fixture) (int64, bool) {
	t.Helper()
	var rows []changePositionRow
	if err := f.db.Where("name = ?", externalChangesPosition).Limit(1).Find(&rows).Error; err != nil {
		t.Fatalf("ledger test: loading position: %v", err)
	}
	if len(rows) == 0 {
		return 0, false
	}
	return rows[0].Seq, true
}

func lcSetPosition(t *testing.T, f *fixture, seq int64) {
	t.Helper()
	if err := f.db.Create(&changePositionRow{Name: externalChangesPosition, Seq: seq}).Error; err != nil {
		t.Fatalf("ledger test: saving position: %v", err)
	}
}

// TestLandingChangesRecordsTargetCI checks REQ-ledger-031: a finished first target CI round writes a target-ci metric in seconds stamped at write time.
func TestLandingChangesRecordsTargetCI(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	started := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	finished := started.Add(12 * time.Minute)
	f.external.addChange(lcCIFinished(t, project, 1, started, finished))
	writeAt := f.clock.Now().Add(5 * time.Minute)
	f.clock.Advance(5 * time.Minute)

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("readChanges: %v", err)
	}
	if seen != 1 {
		t.Fatalf("seen = %d, want 1", seen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 1 {
		t.Fatalf("metric count = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.ProjectID != project || row.ItemID != nil || row.EventID != nil ||
		row.Name != targetCIMetricName || row.Value != 720 || !row.At.Equal(writeAt) {
		t.Fatalf("metric = %+v, want project %d target-ci 720 at %v", row, project, writeAt)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 1 {
		t.Fatalf("position = (%d, %v), want (1, true)", pos, ok)
	}
}

// TestLandingChangesZeroDurationForReversedTimes checks a target CI round that finished before it started records zero seconds.
func TestLandingChangesZeroDurationForReversedTimes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	started := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, project, 1, started, started.Add(-time.Minute)))

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("readChanges: %v", err)
	}
	if seen != 1 {
		t.Fatalf("seen = %d, want 1", seen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 1 || rows[0].Value != 0 {
		t.Fatalf("metrics = %+v, want one metric with value 0", rows)
	}
}

// TestLandingChangesSkipsNonFirstAttempts checks only attempt 1 writes a metric while later attempts still advance the position.
func TestLandingChangesSkipsNonFirstAttempts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, project, 2, base, base.Add(5*time.Minute)))
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(12*time.Minute)))
	f.external.addChange(lcCIFinished(t, project, 2, base.Add(12*time.Minute), base.Add(13*time.Minute)))

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("readChanges: %v", err)
	}
	if seen != 3 {
		t.Fatalf("seen = %d, want 3", seen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 1 || rows[0].Value != 720 {
		t.Fatalf("metrics = %+v, want one metric with value 720", rows)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 3 {
		t.Fatalf("position = (%d, %v), want (3, true)", pos, ok)
	}
}

// TestLandingChangesSkipsOtherKinds checks changes of other kinds write no metric, even with unparseable data, and still advance the position.
func TestLandingChangesSkipsOtherKinds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	changes := []external.Change{
		{ProjectID: project, Kind: external.ChangeIssueComment, At: at, Data: json.RawMessage("{")},
		{ProjectID: project, Kind: external.ChangeTargetMoved, At: at, Data: json.RawMessage(`{"from":"a","to":"b"}`)},
		{ProjectID: project, Kind: external.ChangeTargetCIFailed, At: at, Data: json.RawMessage(`{}`)},
		{ProjectID: project, Kind: external.ChangeTargetCIRecovered, At: at, Data: json.RawMessage(`{}`)},
	}
	for _, change := range changes {
		f.external.addChange(change)
	}

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("readChanges: %v", err)
	}
	if seen != 4 {
		t.Fatalf("seen = %d, want 4", seen)
	}
	if rows := lcMetrics(t, f); len(rows) != 0 {
		t.Fatalf("metrics = %+v, want none", rows)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 4 {
		t.Fatalf("position = (%d, %v), want (4, true)", pos, ok)
	}
}

// TestLandingChangesRecordsMetricsPerProject checks interleaved changes from several projects write each metric under its own project.
func TestLandingChangesRecordsMetricsPerProject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := f.external.addProject("example/one")
	second := f.external.addProject("example/two")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, first, 1, base, base.Add(5*time.Minute)))
	f.external.addChange(lcCIFinished(t, second, 1, base, base.Add(7*time.Minute)))
	f.external.addChange(lcCIFinished(t, first, 2, base, base.Add(9*time.Minute)))
	f.external.addChange(lcCIFinished(t, second, 1, base, base.Add(2*time.Minute)))

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("readChanges: %v", err)
	}
	if seen != 4 {
		t.Fatalf("seen = %d, want 4", seen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 3 {
		t.Fatalf("metric count = %d, want 3", len(rows))
	}
	got := make(map[external.ProjectID][]float64)
	for _, row := range rows {
		if row.Name != targetCIMetricName || row.ItemID != nil || row.EventID != nil {
			t.Fatalf("unexpected metric row %+v", row)
		}
		got[row.ProjectID] = append(got[row.ProjectID], row.Value)
	}
	for _, values := range got {
		sort.Float64s(values)
	}
	want := map[external.ProjectID][]float64{
		first:  {300},
		second: {120, 420},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("metric values by project = %v, want %v", got, want)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 4 {
		t.Fatalf("position = (%d, %v), want (4, true)", pos, ok)
	}
}

// TestLandingChangesWriteFailureLeavesPosition checks a failed write rolls back its metric and position, and the next run writes one metric rather than two.
func TestLandingChangesWriteFailureLeavesPosition(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(12*time.Minute)))

	f.fault.Arm(2)
	seen, err := f.svc.landing.readChanges(t.Context())
	if !errors.Is(err, dbtest.ErrInjected) {
		t.Fatalf("readChanges error = %v, want injected write failure", err)
	}
	if seen != 1 {
		t.Fatalf("seen on error = %d, want 1", seen)
	}
	if rows := lcMetrics(t, f); len(rows) != 0 {
		t.Fatalf("metrics after failed write = %+v, want none", rows)
	}
	if pos, ok := lcPosition(t, f); ok {
		t.Fatalf("position after failed write = (%d, true), want absent", pos)
	}

	f.fault.Arm(0)
	seen, err = f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("retry readChanges: %v", err)
	}
	if seen != 1 {
		t.Fatalf("retry seen = %d, want 1", seen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 1 || rows[0].Value != 720 {
		t.Fatalf("metrics after retry = %+v, want one metric with value 720", rows)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 1 {
		t.Fatalf("position after retry = (%d, %v), want (1, true)", pos, ok)
	}
}

// TestLandingChangesFailEachWrite checks each failed write leaves the database unchanged and the first complete run records every metric once.
func TestLandingChangesFailEachWrite(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(time.Minute)))
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(2*time.Minute)))

	var lastSeen int64
	dbtest.FailEachWrite(t, f.db, f.fault, func() error {
		seen, err := f.svc.landing.readChanges(t.Context())
		lastSeen = seen
		return err
	})
	if lastSeen != 2 {
		t.Fatalf("seen on completed run = %d, want 2", lastSeen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 2 || rows[0].Value != 60 || rows[1].Value != 120 {
		t.Fatalf("metrics = %+v, want values 60 and 120", rows)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 2 {
		t.Fatalf("position = (%d, %v), want (2, true)", pos, ok)
	}
}

// TestLandingChangesStartsAtBeginningAndContinues checks changes are read from sequence zero when no position exists and later runs continue from the saved position.
func TestLandingChangesStartsAtBeginningAndContinues(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(time.Minute)))
	f.external.addChange(lcCIFinished(t, project, 2, base, base.Add(2*time.Minute)))

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("first readChanges: %v", err)
	}
	if seen != 2 {
		t.Fatalf("first seen = %d, want 2", seen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 1 || rows[0].Value != 60 {
		t.Fatalf("metrics after first run = %+v, want one metric with value 60", rows)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 2 {
		t.Fatalf("position after first run = (%d, %v), want (2, true)", pos, ok)
	}

	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(5*time.Minute)))
	seen, err = f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("second readChanges: %v", err)
	}
	if seen != 3 {
		t.Fatalf("second seen = %d, want 3", seen)
	}
	rows = lcMetrics(t, f)
	if len(rows) != 2 || rows[0].Value != 60 || rows[1].Value != 300 {
		t.Fatalf("metrics after second run = %+v, want values 60 and 300", rows)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 3 {
		t.Fatalf("position after second run = (%d, %v), want (3, true)", pos, ok)
	}
}

// TestLandingChangesResumesFromSavedPosition checks changes at or before an existing position are not applied again.
func TestLandingChangesResumesFromSavedPosition(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(time.Minute)))
	f.external.addChange(lcCIFinished(t, project, 2, base, base.Add(2*time.Minute)))
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(3*time.Minute)))
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(4*time.Minute)))
	lcSetPosition(t, f, 2)

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("readChanges: %v", err)
	}
	if seen != 4 {
		t.Fatalf("seen = %d, want 4", seen)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 2 || rows[0].Value != 180 || rows[1].Value != 240 {
		t.Fatalf("metrics = %+v, want values 180 and 240", rows)
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 4 {
		t.Fatalf("position = (%d, %v), want (4, true)", pos, ok)
	}
}

// TestLandingChangesNoChanges checks a run with no new changes keeps the saved position and returns it as seen.
func TestLandingChangesNoChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(time.Minute)))
	if _, err := f.svc.landing.readChanges(t.Context()); err != nil {
		t.Fatalf("first readChanges: %v", err)
	}

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("second readChanges: %v", err)
	}
	if seen != 1 {
		t.Fatalf("seen with no new changes = %d, want 1", seen)
	}
	if rows := lcMetrics(t, f); len(rows) != 1 {
		t.Fatalf("metric count = %d, want 1", len(rows))
	}
	if pos, ok := lcPosition(t, f); !ok || pos != 1 {
		t.Fatalf("position = (%d, %v), want (1, true)", pos, ok)
	}
}

// TestLandingChangesMalformedDataFailsWithoutAdvancing checks unparseable target-ci-finished data returns an error naming its sequence, leaves earlier changes uncommitted, and still reports the tail seen.
func TestLandingChangesMalformedDataFailsWithoutAdvancing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for range 9 {
		f.external.addChange(external.Change{
			ProjectID: project,
			Kind:      external.ChangeTargetMoved,
			At:        base,
			Data:      json.RawMessage(`{}`),
		})
	}
	f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(12*time.Minute)))
	f.external.addChange(external.Change{
		ProjectID: project,
		Kind:      external.ChangeTargetCIFinished,
		At:        base,
		Data:      json.RawMessage(`{"attempt":1,`),
	})

	seen, err := f.svc.landing.readChanges(t.Context())
	if err == nil {
		t.Fatal("readChanges succeeded, want decoding error")
	}
	if seen != 11 {
		t.Fatalf("seen on error = %d, want 11", seen)
	}
	if !strings.Contains(err.Error(), "11") {
		t.Fatalf("error = %q, want sequence 11", err)
	}
	if rows := lcMetrics(t, f); len(rows) != 0 {
		t.Fatalf("metrics after decoding error = %+v, want none", rows)
	}
	if pos, ok := lcPosition(t, f); ok {
		t.Fatalf("position after decoding error = (%d, true), want absent", pos)
	}
}

// TestLandingChangesReadsAllPages checks changes spanning several pages are all applied before the position advances to the tail.
func TestLandingChangesReadsAllPages(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.external.addProject("example/app")
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	total := 2*readChangesPageSize + 3
	for i := range total {
		if i%readChangesPageSize == 0 {
			f.external.addChange(lcCIFinished(t, project, 1, base, base.Add(time.Duration(i+1)*time.Second)))
			continue
		}
		f.external.addChange(external.Change{
			ProjectID: project,
			Kind:      external.ChangeTargetMoved,
			At:        base,
			Data:      json.RawMessage(`{}`),
		})
	}

	seen, err := f.svc.landing.readChanges(t.Context())
	if err != nil {
		t.Fatalf("readChanges: %v", err)
	}
	if int(seen) != total {
		t.Fatalf("seen = %d, want %d", seen, total)
	}
	rows := lcMetrics(t, f)
	if len(rows) != 3 {
		t.Fatalf("metric count = %d, want 3", len(rows))
	}
	for i, row := range rows {
		want := float64(i*readChangesPageSize + 1)
		if row.Value != want {
			t.Fatalf("metric %d value = %v, want %v", i, row.Value, want)
		}
	}
	if pos, ok := lcPosition(t, f); !ok || int(pos) != total {
		t.Fatalf("position = (%d, %v), want (%d, true)", pos, ok, total)
	}
}

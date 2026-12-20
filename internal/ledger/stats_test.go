package ledger

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/session"
)

type statsEnv struct {
	t *testing.T
	f *fixture
}

func newStatsEnv(t *testing.T) *statsEnv {
	t.Helper()
	return &statsEnv{t: t, f: newFixture(t)}
}

func (e *statsEnv) project(name string) external.ProjectID {
	return e.f.external.addProject(name)
}

func (e *statsEnv) item(project external.ProjectID, kind Kind, parent ItemID, title string) ItemID {
	e.t.Helper()
	row := itemRow{ProjectID: project, Kind: kind, Title: title}
	if parent != 0 {
		p := parent
		row.Parent = &p
	}
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("stats test: creating item: %v", err)
	}
	return row.ID
}

func (e *statsEnv) session(name string, project external.ProjectID) session.SessionID {
	return e.f.sessions.add(name, project)
}

func (e *statsEnv) event(as string, ev newEvent) EventID {
	e.t.Helper()
	return e.f.event(e.t, as, ev)
}

func (e *statsEnv) addMetric(row metricRow) {
	e.t.Helper()
	if err := e.f.db.Create(&row).Error; err != nil {
		e.t.Fatalf("stats test: creating metric: %v", err)
	}
}

func (e *statsEnv) recordStartedTo(project external.ProjectID, kind Kind, parent ItemID, to Event, d time.Duration) ItemID {
	e.t.Helper()
	item := e.item(project, kind, parent, "item")
	e.event("", newEvent{Item: item, Event: EventCreated})
	e.f.clock.Advance(time.Second)
	e.event("", newEvent{Item: item, Event: EventStarted})
	e.f.clock.Advance(d)
	e.event("", newEvent{Item: item, Event: to})
	return item
}

func statsRead[T any](t *testing.T, f *fixture, fn func(tx *gorm.DB) (T, error)) T {
	t.Helper()
	var out T
	err := dbtx.Read(t.Context(), f.db, func(tx *gorm.DB) error {
		var err error
		out, err = fn(tx)
		return err
	})
	if err != nil {
		t.Fatalf("stats test: reading: %v", err)
	}
	return out
}

func statsMetrics(t *testing.T, f *fixture, filter Filter) []Metric {
	t.Helper()
	return statsRead(t, f, func(tx *gorm.DB) ([]Metric, error) {
		return f.svc.Metrics(tx, filter)
	})
}

type statsUsualResult struct {
	median time.Duration
	count  int
}

func statsUsual(t *testing.T, f *fixture, project external.ProjectID, kind Kind, from Event, to []Event) (time.Duration, int) {
	t.Helper()
	got := statsRead(t, f, func(tx *gorm.DB) (statsUsualResult, error) {
		median, count, err := f.svc.Usual(tx, project, kind, from, to)
		return statsUsualResult{median: median, count: count}, err
	})
	return got.median, got.count
}

func statsUsualCI(t *testing.T, f *fixture, project external.ProjectID) (time.Duration, int) {
	t.Helper()
	got := statsRead(t, f, func(tx *gorm.DB) (statsUsualResult, error) {
		median, count, err := f.svc.UsualCI(tx, project)
		return statsUsualResult{median: median, count: count}, err
	})
	return got.median, got.count
}

func statsBranches(t *testing.T, f *fixture, project external.ProjectID) []RegisteredBranch {
	t.Helper()
	return statsRead(t, f, func(tx *gorm.DB) ([]RegisteredBranch, error) {
		return f.svc.RegisteredBranches(tx, project)
	})
}

func statsLastRecorded(t *testing.T, f *fixture, id session.SessionID) time.Time {
	t.Helper()
	return statsRead(t, f, func(tx *gorm.DB) (time.Time, error) {
		return f.svc.LastRecorded(tx, id)
	})
}

func statsCheckMetrics(t *testing.T, got, want []Metric) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("metric count = %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Item != w.Item || g.Kind != w.Kind || g.Event != w.Event ||
			g.Name != w.Name || g.Value != w.Value || !g.At.Equal(w.At) {
			t.Fatalf("metric %d = %+v, want %+v", i, g, w)
		}
	}
}

func statsMetricNames(metrics []Metric) []string {
	names := make([]string, len(metrics))
	for i, metric := range metrics {
		names[i] = metric.Name
	}
	return names
}

// TestStatsMetricsFiltersAndOrder checks each metric filter, combined filters, ordering, and filled fields.
func TestStatsMetricsFiltersAndOrder(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p1 := e.project("example/app")
	p2 := e.project("example/other")
	unit := e.item(p1, KindUnit, 0, "unit")
	task := e.item(p1, KindTask, 0, "task")
	wi := e.item(p1, KindWorkItem, unit, "work item")
	otherUnit := e.item(p2, KindUnit, 0, "other unit")

	_ = e.event("", newEvent{Item: unit, Event: EventCreated})
	wiEvent := e.event("", newEvent{Item: wi, Event: EventCreated})
	base := e.f.clock.Now()
	t1 := base.Add(time.Minute)
	t2 := base.Add(2 * time.Minute)

	unitID, taskID, wiID, otherID := unit, task, wi, otherUnit
	e.addMetric(metricRow{ProjectID: p1, ItemID: &unitID, Name: "unit-metric", Value: 1.5, At: t2})
	e.addMetric(metricRow{ProjectID: p1, ItemID: &taskID, Name: "task-metric", Value: 2, At: t1})
	e.addMetric(metricRow{ProjectID: p1, ItemID: &wiID, EventID: &wiEvent, Name: "unit-metric", Value: 3, At: t2})
	e.addMetric(metricRow{ProjectID: p1, Name: "project-metric", Value: 4, At: t1})
	e.addMetric(metricRow{ProjectID: p2, ItemID: &otherID, Name: "unit-metric", Value: 5, At: t1})

	unitMetric := Metric{Item: unit, Kind: KindUnit, Name: "unit-metric", Value: 1.5, At: t2}
	taskMetric := Metric{Item: task, Kind: KindTask, Name: "task-metric", Value: 2, At: t1}
	wiMetric := Metric{Item: wi, Kind: KindWorkItem, Event: wiEvent, Name: "unit-metric", Value: 3, At: t2}
	projectMetric := Metric{Name: "project-metric", Value: 4, At: t1}
	otherMetric := Metric{Item: otherUnit, Kind: KindUnit, Name: "unit-metric", Value: 5, At: t1}

	t2InUTC8 := t2.In(time.FixedZone("UTC+8", 8*3600))
	cases := []struct {
		name   string
		filter Filter
		want   []Metric
	}{
		{"project", Filter{Project: p1}, []Metric{taskMetric, projectMetric, unitMetric, wiMetric}},
		{"other project", Filter{Project: p2}, []Metric{otherMetric}},
		{"kind unit", Filter{Project: p1, Kinds: []Kind{KindUnit}}, []Metric{unitMetric}},
		{"kind task", Filter{Project: p1, Kinds: []Kind{KindTask}}, []Metric{taskMetric}},
		{"kinds unit and work item", Filter{Project: p1, Kinds: []Kind{KindUnit, KindWorkItem}}, []Metric{unitMetric, wiMetric}},
		{"all kinds excludes itemless", Filter{Project: p1, Kinds: []Kind{KindTask, KindUnit, KindWorkItem}}, []Metric{taskMetric, unitMetric, wiMetric}},
		{"item", Filter{Project: p1, Item: unit}, []Metric{unitMetric}},
		{"item work item", Filter{Project: p1, Item: wi}, []Metric{wiMetric}},
		{"items", Filter{Project: p1, Items: []ItemID{unit, wi}}, []Metric{unitMetric, wiMetric}},
		{"items duplicate", Filter{Project: p1, Items: []ItemID{wi, unit, wi}}, []Metric{unitMetric, wiMetric}},
		{"items empty", Filter{Project: p1, Items: []ItemID{}}, []Metric{taskMetric, projectMetric, unitMetric, wiMetric}},
		{"items other project", Filter{Project: p1, Items: []ItemID{otherUnit}}, []Metric{}},
		{"since inclusive", Filter{Project: p1, Since: t1}, []Metric{taskMetric, projectMetric, unitMetric, wiMetric}},
		{"since excludes earlier", Filter{Project: p1, Since: t2InUTC8}, []Metric{unitMetric, wiMetric}},
		{"metric name", Filter{Project: p1, MetricName: "unit-metric"}, []Metric{unitMetric, wiMetric}},
		{"metric name single", Filter{Project: p1, MetricName: "task-metric"}, []Metric{taskMetric}},
		{"combined", Filter{Project: p1, Kinds: []Kind{KindWorkItem}, Item: wi, Since: t2, MetricName: "unit-metric"}, []Metric{wiMetric}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			statsCheckMetrics(t, statsMetrics(t, e.f, tc.filter), tc.want)
		})
	}

	empty := statsMetrics(t, e.f, Filter{Project: p1, Kinds: []Kind{KindTask}, Item: unit})
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty metrics = %#v, want a non-nil empty slice", empty)
	}
}

// TestStatsMetricsNamePrefixLiteral checks that a .. name suffix matches a literal prefix without wildcard expansion.
func TestStatsMetricsNamePrefixLiteral(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	base := e.f.clock.Now()
	names := []string{
		"started..submitted",
		"started..approved",
		"started..other",
		"startedx..submitted",
		"a_b..x",
		"axb..x",
		"a%b..x",
		"aXb..x",
		"tokens",
		"tokens-extra",
	}
	for i, name := range names {
		e.addMetric(metricRow{ProjectID: p, Name: name, Value: float64(i + 1), At: base})
	}

	cases := []struct {
		name   string
		filter string
		want   []string
	}{
		{"event prefix", "started..", []string{"started..submitted", "started..approved", "started..other"}},
		{"underscore literal", "a_b..", []string{"a_b..x"}},
		{"percent literal", "a%b..", []string{"a%b..x"}},
		{"exact name", "started..submitted", []string{"started..submitted"}},
		{"exact simple name", "tokens", []string{"tokens"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := statsMetrics(t, e.f, Filter{Project: p, MetricName: tc.filter})
			if names := statsMetricNames(got); !reflect.DeepEqual(names, tc.want) {
				t.Fatalf("metric names = %v, want %v", names, tc.want)
			}
		})
	}
}

// TestStatsUsualMedianOdd checks the median of an odd number of durations.
func TestStatsUsualMedianOdd(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	for _, d := range []time.Duration{10 * time.Second, 30 * time.Second, 20 * time.Second} {
		e.recordStartedTo(p, KindUnit, 0, EventSubmitted, d)
	}
	median, count := statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventSubmitted})
	if median != 20*time.Second || count != 3 {
		t.Fatalf("Usual = %v, %d; want 20s, 3", median, count)
	}
}

// TestStatsUsualMedianEven checks the median of an even number of durations.
func TestStatsUsualMedianEven(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	for _, d := range []time.Duration{10 * time.Second, 40 * time.Second, 30 * time.Second, 20 * time.Second} {
		e.recordStartedTo(p, KindUnit, 0, EventSubmitted, d)
	}
	median, count := statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventSubmitted})
	if median != 25*time.Second || count != 4 {
		t.Fatalf("Usual = %v, %d; want 25s, 4", median, count)
	}
}

// TestStatsUsualKindsSeparate checks that durations of units and work items with the same event names stay separate.
func TestStatsUsualKindsSeparate(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	parent := e.item(p, KindUnit, 0, "parent")
	e.event("", newEvent{Item: parent, Event: EventCreated})
	for _, d := range []time.Duration{10 * time.Second, 20 * time.Second} {
		e.recordStartedTo(p, KindUnit, 0, EventCompleted, d)
	}
	e.recordStartedTo(p, KindWorkItem, parent, EventCompleted, 100*time.Second)

	median, count := statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventCompleted})
	if median != 15*time.Second || count != 2 {
		t.Fatalf("unit Usual = %v, %d; want 15s, 2", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindWorkItem, EventStarted, []Event{EventCompleted})
	if median != 100*time.Second || count != 1 {
		t.Fatalf("work item Usual = %v, %d; want 100s, 1", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindUnit, EventStarted, nil)
	if median != 15*time.Second || count != 2 {
		t.Fatalf("unit Usual with empty to = %v, %d; want 15s, 2", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindWorkItem, EventStarted, nil)
	if median != 100*time.Second || count != 1 {
		t.Fatalf("work item Usual with empty to = %v, %d; want 100s, 1", median, count)
	}
}

// TestStatsUsualToAndWithdrawn checks explicit destinations and that an empty to drops withdrawals.
func TestStatsUsualToAndWithdrawn(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	e.recordStartedTo(p, KindUnit, 0, EventSubmitted, 10*time.Second)
	e.recordStartedTo(p, KindUnit, 0, EventApproved, 30*time.Second)
	e.recordStartedTo(p, KindUnit, 0, EventWithdrawn, 100*time.Second)

	median, count := statsUsual(t, e.f, p, KindUnit, EventStarted, nil)
	if median != 20*time.Second || count != 2 {
		t.Fatalf("Usual with empty to = %v, %d; want 20s, 2", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventSubmitted})
	if median != 10*time.Second || count != 1 {
		t.Fatalf("Usual to submitted = %v, %d; want 10s, 1", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventSubmitted, EventApproved})
	if median != 20*time.Second || count != 2 {
		t.Fatalf("Usual to submitted or approved = %v, %d; want 20s, 2", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventWithdrawn})
	if median != 100*time.Second || count != 1 {
		t.Fatalf("Usual to withdrawn = %v, %d; want 100s, 1", median, count)
	}
}

// TestStatsUsualNoRecords checks that Usual reports zero records as zero without an error.
func TestStatsUsualNoRecords(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	median, count := statsUsual(t, e.f, p, KindUnit, EventStarted, nil)
	if median != 0 || count != 0 {
		t.Fatalf("Usual with no records = %v, %d; want 0, 0", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventSubmitted})
	if median != 0 || count != 0 {
		t.Fatalf("Usual with explicit to and no records = %v, %d; want 0, 0", median, count)
	}
}

// TestStatsUsualCIProjectOnly checks that UsualCI counts only the project's own target-ci durations.
func TestStatsUsualCIProjectOnly(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	evenProject := e.project("example/even")
	oddProject := e.project("example/odd")
	noiseProject := e.project("example/noise")
	emptyProject := e.project("example/empty")
	base := e.f.clock.Now()
	addTargetCI := func(project external.ProjectID, values ...float64) {
		for i, value := range values {
			e.addMetric(metricRow{ProjectID: project, Name: "target-ci", Value: value, At: base.Add(time.Duration(i) * time.Second)})
		}
	}
	addTargetCI(evenProject, 10, 20, 30, 40)
	addTargetCI(oddProject, 1, 5, 3)
	addTargetCI(noiseProject, 1000, 1000, 1000, 1000, 1000)
	e.addMetric(metricRow{ProjectID: evenProject, Name: "target-cix", Value: 5000, At: base})
	e.addMetric(metricRow{ProjectID: evenProject, Name: "tokens", Value: 99, At: base})

	median, count := statsUsualCI(t, e.f, evenProject)
	if median != 25*time.Second || count != 4 {
		t.Fatalf("even project UsualCI = %v, %d; want 25s, 4", median, count)
	}
	median, count = statsUsualCI(t, e.f, oddProject)
	if median != 3*time.Second || count != 3 {
		t.Fatalf("odd project UsualCI = %v, %d; want 3s, 3", median, count)
	}
	median, count = statsUsualCI(t, e.f, emptyProject)
	if median != 0 || count != 0 {
		t.Fatalf("empty project UsualCI = %v, %d; want 0, 0", median, count)
	}
}

// TestStatsRegisteredBranches checks which events register branches, their order, duplicates, project filtering, and deletions.
func TestStatsRegisteredBranches(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p1 := e.project("example/app")
	p2 := e.project("example/other")
	emptyProject := e.project("example/empty")
	u1 := e.item(p1, KindUnit, 0, "u1")
	u2 := e.item(p1, KindUnit, 0, "u2")
	uOther := e.item(p2, KindUnit, 0, "other")

	e.event("", newEvent{Item: u1, Event: EventCreated})
	workEvent := e.event("", newEvent{Item: u1, Event: EventStarted, Branch: "feat/work"})
	_ = e.event("", newEvent{Item: u1, Event: EventStarted, Branch: ""})
	sharedSegment := e.event("", newEvent{Item: u2, Event: EventBoarded, Branch: "feat/shared", Commit: "c2", Base: "b2"})
	segmentEvent := e.event("", newEvent{Item: u1, Event: EventBoarded, Branch: "feat/seg", Commit: "c1", Base: "b1"})
	sharedWork := e.event("", newEvent{Item: u1, Event: EventStarted, Branch: "feat/shared"})
	deletedStarted := e.event("", newEvent{Item: u1, Event: EventStarted, Branch: "feat/deleted"})
	deletedBoarded := e.event("", newEvent{Item: u2, Event: EventBoarded, Branch: "feat/deleted-seg", Commit: "c3", Base: "b3"})
	otherEvent := e.event("", newEvent{Item: uOther, Event: EventStarted, Branch: "feat/other"})

	now := e.f.clock.Now()
	for _, id := range []EventID{deletedStarted, deletedBoarded} {
		if err := e.f.db.Model(&eventRow{}).Where("id = ?", id).Update("deleted_at", now).Error; err != nil {
			t.Fatalf("stats test: deleting event %d: %v", id, err)
		}
	}

	got := statsBranches(t, e.f, p1)
	want := []RegisteredBranch{
		{Item: u1, Event: workEvent, Branch: "feat/work", Use: UseWork},
		{Item: u2, Event: sharedSegment, Branch: "feat/shared", Use: UseSegment},
		{Item: u1, Event: segmentEvent, Branch: "feat/seg", Use: UseSegment},
		{Item: u1, Event: sharedWork, Branch: "feat/shared", Use: UseWork},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("registered branches = %+v, want %+v", got, want)
	}
	otherGot := statsBranches(t, e.f, p2)
	wantOther := []RegisteredBranch{{Item: uOther, Event: otherEvent, Branch: "feat/other", Use: UseWork}}
	if !reflect.DeepEqual(otherGot, wantOther) {
		t.Fatalf("other project branches = %+v, want %+v", otherGot, wantOther)
	}
	emptyGot := statsBranches(t, e.f, emptyProject)
	if emptyGot == nil || len(emptyGot) != 0 {
		t.Fatalf("empty branches = %#v, want a non-nil empty slice", emptyGot)
	}
}

// TestStatsLastRecorded checks LastRecorded takes the latest time from multiple out-of-order changes and decisions and returns zero when none exists.
func TestStatsLastRecorded(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	decisionOnly := e.session("decision-only", p)
	both := e.session("both", p)
	changeLater := e.session("change-later", p)
	changeOnly := e.session("change-only", p)
	decisionsOnly := e.session("decisions-only", p)
	unit := e.item(p, KindUnit, 0, "unit")
	base := e.f.clock.Now()
	addDecision := func(by session.SessionID, at time.Time) {
		e.t.Helper()
		row := decisionRow{ProjectID: p, ItemID: &unit, By: &by, Question: "q", At: at}
		if err := e.f.db.Create(&row).Error; err != nil {
			e.t.Fatalf("stats test: creating decision: %v", err)
		}
	}
	addChange := func(by session.SessionID, at time.Time) {
		e.t.Helper()
		row := changeRow{
			ProjectID: p, ItemID: &unit, Kind: ChangeEvent, At: at, By: &by,
			Data: `{"event":"started","backfilled":false}`,
		}
		if err := e.f.db.Create(&row).Error; err != nil {
			e.t.Fatalf("stats test: creating change: %v", err)
		}
	}

	addDecision(decisionOnly, base.Add(10*time.Minute))
	addChange(both, base.Add(5*time.Minute))
	addDecision(both, base.Add(40*time.Minute))
	addChange(both, base.Add(20*time.Minute))
	addDecision(changeLater, base.Add(50*time.Minute))
	addDecision(changeLater, base.Add(5*time.Minute))
	addChange(changeLater, base.Add(60*time.Minute))
	addChange(changeOnly, base.Add(30*time.Minute))
	addChange(changeOnly, base.Add(70*time.Minute))
	addChange(changeOnly, base.Add(50*time.Minute))
	addDecision(decisionsOnly, base.Add(80*time.Minute))
	addDecision(decisionsOnly, base.Add(20*time.Minute))

	cases := []struct {
		name string
		id   session.SessionID
		want time.Time
	}{
		{"decision only", decisionOnly, base.Add(10 * time.Minute)},
		{"later decision", both, base.Add(40 * time.Minute)},
		{"later change", changeLater, base.Add(60 * time.Minute)},
		{"three changes", changeOnly, base.Add(70 * time.Minute)},
		{"two decisions", decisionsOnly, base.Add(80 * time.Minute)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := statsLastRecorded(t, e.f, tc.id)
			if !got.Equal(tc.want) {
				t.Fatalf("LastRecorded = %v, want %v", got, tc.want)
			}
		})
	}
	if got := statsLastRecorded(t, e.f, session.SessionID(999)); got != (time.Time{}) {
		t.Fatalf("LastRecorded for unknown session = %v, want the zero time", got)
	}
}

// TestStatsUsualProjectOnly checks Usual counts only the project's own durations for explicit and empty to lists.
func TestStatsUsualProjectOnly(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	other := e.project("example/other")
	e.recordStartedTo(p, KindUnit, 0, EventSubmitted, 10*time.Second)
	e.recordStartedTo(p, KindUnit, 0, EventSubmitted, 30*time.Second)
	e.recordStartedTo(p, KindUnit, 0, EventApproved, 50*time.Second)
	e.recordStartedTo(other, KindUnit, 0, EventSubmitted, 1000*time.Second)
	e.recordStartedTo(other, KindUnit, 0, EventApproved, 3000*time.Second)

	median, count := statsUsual(t, e.f, p, KindUnit, EventStarted, []Event{EventSubmitted})
	if median != 20*time.Second || count != 2 {
		t.Fatalf("Usual to submitted = %v, %d; want 20s, 2", median, count)
	}
	median, count = statsUsual(t, e.f, p, KindUnit, EventStarted, nil)
	if median != 30*time.Second || count != 3 {
		t.Fatalf("Usual with empty to = %v, %d; want 30s, 3", median, count)
	}
}

type statsCapturedStatement struct {
	sql  string
	vars []any
}

func statsCaptureStatements(t *testing.T, db *gorm.DB, fn func()) []statsCapturedStatement {
	t.Helper()
	var mu sync.Mutex
	var out []statsCapturedStatement
	const name = "ledger-test-stats-capture"
	capture := func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		mu.Lock()
		out = append(out, statsCapturedStatement{
			sql:  tx.Statement.SQL.String(),
			vars: append([]any(nil), tx.Statement.Vars...),
		})
		mu.Unlock()
	}
	queryCB := db.Callback().Query()
	if err := queryCB.After("gorm:query").Register(name, capture); err != nil {
		t.Fatalf("registering query statement capture: %v", err)
	}
	rowCB := db.Callback().Row()
	if err := rowCB.After("gorm:row").Register(name, capture); err != nil {
		t.Fatalf("registering row statement capture: %v", err)
	}
	defer func() {
		if err := queryCB.Remove(name); err != nil {
			t.Errorf("removing query statement capture: %v", err)
		}
		if err := rowCB.Remove(name); err != nil {
			t.Errorf("removing row statement capture: %v", err)
		}
	}()
	fn()
	return out
}

type statsPlanRow struct {
	Detail string `gorm:"column:detail"`
}

func statsExplain(t *testing.T, db *gorm.DB, sql string, vars ...any) string {
	t.Helper()
	var rows []statsPlanRow
	if err := db.Raw("EXPLAIN QUERY PLAN "+sql, vars...).Scan(&rows).Error; err != nil {
		t.Fatalf("explaining %s: %v", sql, err)
	}
	details := make([]string, len(rows))
	for i, row := range rows {
		details[i] = row.Detail
	}
	return strings.Join(details, "\n")
}

// TestStatsLastRecordedUsesByAtIndexes checks LastRecorded query plans use the by-at indexes without sorting temporaries.
func TestStatsLastRecordedUsesByAtIndexes(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	id := e.session("reader", p)
	captured := statsCaptureStatements(t, e.f.db, func() {
		_ = statsLastRecorded(t, e.f, id)
	})
	checked := 0
	atChecked, waitStartChecked, waitEndChecked := 0, 0, 0
	for _, stmt := range captured {
		var wantIndex string
		switch {
		case strings.Contains(stmt.sql, "ORDER BY at DESC"):
			atChecked++
		case strings.Contains(stmt.sql, "ORDER BY started_at DESC"):
			wantIndex = "idx_waits_started_by_at"
			waitStartChecked++
		case strings.Contains(stmt.sql, "ORDER BY ended_at DESC"):
			wantIndex = "idx_waits_ended_by_at"
			waitEndChecked++
		default:
			continue
		}
		checked++
		plan := statsExplain(t, e.f.db, stmt.sql, stmt.vars...)
		if strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("plan for %q uses TEMP B-TREE: %s", stmt.sql, plan)
		}
		if wantIndex != "" {
			if !strings.Contains(plan, wantIndex) {
				t.Errorf("plan for %q does not use %s: %s", stmt.sql, wantIndex, plan)
			}
		} else if !strings.Contains(plan, "idx_ledger_changes_by") && !strings.Contains(plan, "idx_decisions_by") {
			t.Errorf("plan for %q does not use a by-at index: %s", stmt.sql, plan)
		}
	}
	if checked != 4 {
		t.Fatalf("captured %d LastRecorded queries, want 4", checked)
	}
	if atChecked != 2 || waitStartChecked != 1 || waitEndChecked != 1 {
		t.Fatalf("captured LastRecorded queries: changes/decisions=%d wait starts=%d wait ends=%d, want 2, 1, 1",
			atChecked, waitStartChecked, waitEndChecked)
	}
}

// TestMetricsSinceUsesProjectAtIndex checks a project-since Metrics query scans
// the project-at index in order without a temporary sort.
func TestMetricsSinceUsesProjectAtIndex(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	unit := e.item(p, KindUnit, 0, "unit")
	now := e.f.clock.Now()
	e.addMetric(metricRow{ProjectID: p, ItemID: &unit, Name: "started..submitted", Value: 10, At: now})

	captured := statsCaptureStatements(t, e.f.db, func() {
		_ = statsMetrics(t, e.f, Filter{Project: p, Since: now.Add(-time.Hour)})
	})
	found := false
	for _, stmt := range captured {
		if !strings.Contains(stmt.sql, "metrics.at >=") {
			continue
		}
		found = true
		plan := statsExplain(t, e.f.db, stmt.sql, stmt.vars...)
		if !strings.Contains(plan, "idx_metrics_project_at") {
			t.Errorf("Metrics plan does not use idx_metrics_project_at: %s", plan)
		}
		if strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("Metrics plan uses TEMP B-TREE: %s", plan)
		}
	}
	if !found {
		t.Errorf("Metrics did not query metrics.at with a lower bound: %v", captured)
	}
}

// TestStatsPrefixQueriesUseNameRange checks Usual and Metrics prefix filters use a name range condition.
func TestStatsPrefixQueriesUseNameRange(t *testing.T) {
	t.Parallel()
	e := newStatsEnv(t)
	p := e.project("example/app")
	unit := e.item(p, KindUnit, 0, "unit")
	e.addMetric(metricRow{ProjectID: p, ItemID: &unit, Name: "started..submitted", Value: 10, At: e.f.clock.Now()})

	check := func(name string, fn func(), wantIndex string) {
		t.Helper()
		captured := statsCaptureStatements(t, e.f.db, fn)
		found := false
		seenSQL := make([]string, 0, len(captured))
		for _, stmt := range captured {
			seenSQL = append(seenSQL, stmt.sql)
			if !strings.Contains(stmt.sql, "metrics.name >=") {
				continue
			}
			found = true
			if !strings.Contains(stmt.sql, "metrics.name < ?") {
				t.Errorf("%s SQL has no upper range bound: %s", name, stmt.sql)
			}
			plan := statsExplain(t, e.f.db, stmt.sql, stmt.vars...)
			if !strings.Contains(plan, wantIndex) {
				t.Errorf("%s plan does not use %s: %s", name, wantIndex, plan)
			}
			if !strings.Contains(plan, "name>?") || !strings.Contains(plan, "name<?") {
				t.Errorf("%s plan has no name range constraint: %s", name, plan)
			}
		}
		if !found {
			t.Errorf("%s did not query metrics.name with a range; captured %v", name, seenSQL)
		}
	}

	check("Usual", func() {
		_, _ = statsUsual(t, e.f, p, KindUnit, EventStarted, nil)
	}, "idx_metrics_project_name_at")
	check("Metrics", func() {
		_ = statsMetrics(t, e.f, Filter{Project: p, MetricName: "started.."})
	}, "idx_metrics_project_name_at")
}

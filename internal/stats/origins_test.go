package stats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/external"
	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
)

type originsFakeLedger struct {
	ledger.Service
	eventsSinceRecords []ledger.EventRecord
	eventsSinceErr     error
	eventsSinceCalls   []originsEventsSinceCall
	originsFrom        ledger.ItemID
	originsFromErr     error
	originsFromCalls   int
	items              map[ledger.ItemID]ledger.Item
	getManyErr         error
	getManyErrCall     int
	getManyCalls       [][]ledger.ItemID
	originsMap         map[ledger.ItemID]ledger.DefectOrigin
	originsErr         error
	originsCalls       [][]ledger.ItemID
	tracesMap          map[ledger.ItemID][]ledger.OriginTrace
	tracesErr          error
	tracesCalls        [][]ledger.ItemID
}

type originsEventsSinceCall struct {
	project external.ProjectID
	events  []ledger.Event
	since   time.Time
}

func (f *originsFakeLedger) EventsSince(_ *gorm.DB, project external.ProjectID, events []ledger.Event, since time.Time) ([]ledger.EventRecord, error) {
	f.eventsSinceCalls = append(f.eventsSinceCalls, originsEventsSinceCall{
		project: project,
		events:  append([]ledger.Event(nil), events...),
		since:   since,
	})
	if f.eventsSinceErr != nil {
		return nil, f.eventsSinceErr
	}
	return append([]ledger.EventRecord(nil), f.eventsSinceRecords...), nil
}

func (f *originsFakeLedger) OriginsFrom(_ *gorm.DB) (ledger.ItemID, error) {
	f.originsFromCalls++
	if f.originsFromErr != nil {
		return 0, f.originsFromErr
	}
	return f.originsFrom, nil
}

func (f *originsFakeLedger) GetMany(_ *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.Item, error) {
	call := len(f.getManyCalls) + 1
	f.getManyCalls = append(f.getManyCalls, append([]ledger.ItemID(nil), ids...))
	if f.getManyErr != nil && (f.getManyErrCall == 0 || f.getManyErrCall == call) {
		return nil, f.getManyErr
	}
	out := make(map[ledger.ItemID]ledger.Item, len(ids))
	for _, id := range ids {
		item, ok := f.items[id]
		if !ok {
			return nil, fmt.Errorf("origins test: item %d is missing", id)
		}
		out[id] = item
	}
	return out, nil
}

func (f *originsFakeLedger) Origins(_ *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID]ledger.DefectOrigin, error) {
	f.originsCalls = append(f.originsCalls, append([]ledger.ItemID(nil), ids...))
	if f.originsErr != nil {
		return nil, f.originsErr
	}
	out := make(map[ledger.ItemID]ledger.DefectOrigin, len(ids))
	for _, id := range ids {
		if origin, ok := f.originsMap[id]; ok {
			out[id] = origin
		}
	}
	return out, nil
}

func (f *originsFakeLedger) Traces(_ *gorm.DB, ids []ledger.ItemID) (map[ledger.ItemID][]ledger.OriginTrace, error) {
	f.tracesCalls = append(f.tracesCalls, append([]ledger.ItemID(nil), ids...))
	if f.tracesErr != nil {
		return nil, f.tracesErr
	}
	out := make(map[ledger.ItemID][]ledger.OriginTrace, len(ids))
	for _, id := range ids {
		if traces, ok := f.tracesMap[id]; ok {
			out[id] = append([]ledger.OriginTrace(nil), traces...)
		}
	}
	return out, nil
}

type originsFakeExternal struct {
	external.Service
	facts     external.Facts
	factsErr  error
	projects  map[external.ProjectID]external.Project
	getErr    error
	calls     []string
	factsIDs  []external.ProjectID
	getIDs    []external.ProjectID
	forbidden []string
}

func (e *originsFakeExternal) recordForbidden(name string) error {
	e.calls = append(e.calls, name)
	e.forbidden = append(e.forbidden, name)
	return fmt.Errorf("origins test: unexpected external call %s", name)
}

func (e *originsFakeExternal) Facts(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
	e.calls = append(e.calls, "Facts")
	e.factsIDs = append(e.factsIDs, id)
	if e.factsErr != nil {
		return external.Facts{}, e.factsErr
	}
	return e.facts, nil
}

func (e *originsFakeExternal) Get(_ *gorm.DB, id external.ProjectID) (external.Project, error) {
	e.calls = append(e.calls, "Get")
	e.getIDs = append(e.getIDs, id)
	if e.getErr != nil {
		return external.Project{}, e.getErr
	}
	project, ok := e.projects[id]
	if !ok {
		return external.Project{}, fmt.Errorf("origins test: project %d is missing", id)
	}
	return project, nil
}

func (e *originsFakeExternal) Register(_ context.Context, _, _ string) (external.Project, error) {
	return external.Project{}, e.recordForbidden("Register")
}

func (e *originsFakeExternal) Locate(_ context.Context, _ string) (string, string, error) {
	return "", "", e.recordForbidden("Locate")
}

func (e *originsFakeExternal) AddClone(_ *gorm.DB, _ external.ProjectID, _ string) error {
	return e.recordForbidden("AddClone")
}

func (e *originsFakeExternal) Find(_ *gorm.DB, _ string) (external.Project, error) {
	return external.Project{}, e.recordForbidden("Find")
}

func (e *originsFakeExternal) List(_ *gorm.DB) ([]external.Project, error) {
	return nil, e.recordForbidden("List")
}

func (e *originsFakeExternal) TargetCommits(_ *gorm.DB, _ external.ProjectID) ([]external.TargetCommit, error) {
	return nil, e.recordForbidden("TargetCommits")
}

func (e *originsFakeExternal) Outages(_ *gorm.DB, _ external.ProjectID, _ time.Time) ([]external.Outage, error) {
	return nil, e.recordForbidden("Outages")
}

func (e *originsFakeExternal) ResolveCommit(_ context.Context, _ external.ProjectID, _ string) (external.Commit, external.CommitState, error) {
	return external.Commit{}, external.CommitUnknown, e.recordForbidden("ResolveCommit")
}

func (e *originsFakeExternal) OnTarget(_ context.Context, _ external.ProjectID, _ string) (bool, error) {
	return false, e.recordForbidden("OnTarget")
}

func (e *originsFakeExternal) NotReachable(_ context.Context, _ external.ProjectID, _ string, _ []string) ([]string, error) {
	return nil, e.recordForbidden("NotReachable")
}

func (e *originsFakeExternal) SegmentCommits(_ context.Context, _ external.ProjectID, _, _ string) ([]string, error) {
	return nil, e.recordForbidden("SegmentCommits")
}

func (e *originsFakeExternal) ChangeSize(_ context.Context, _ external.ProjectID, _, _ string) (external.Size, error) {
	return external.Size{}, e.recordForbidden("ChangeSize")
}

func (e *originsFakeExternal) Blame(_ context.Context, _ external.ProjectID, _ string) ([]external.Blamed, error) {
	return nil, e.recordForbidden("Blame")
}

func (e *originsFakeExternal) Refresh(_ context.Context, _ external.ProjectID) error {
	return e.recordForbidden("Refresh")
}

func (e *originsFakeExternal) Changes(_ *gorm.DB, _ int64, _ int) ([]external.Change, error) {
	return nil, e.recordForbidden("Changes")
}

func (e *originsFakeExternal) Subscribe() <-chan struct{} {
	_ = e.recordForbidden("Subscribe")
	return nil
}

type originsFakeReconcile struct {
	reconcile.Service
	conflicts map[ledger.ItemID]reconcile.OriginConflict
	err       error
	calls     [][]ledger.ItemID
}

func (f *originsFakeReconcile) OriginConflicts(_ *gorm.DB, items []ledger.ItemID) (map[ledger.ItemID]reconcile.OriginConflict, error) {
	f.calls = append(f.calls, append([]ledger.ItemID(nil), items...))
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[ledger.ItemID]reconcile.OriginConflict, len(items))
	for _, id := range items {
		if conflict, ok := f.conflicts[id]; ok {
			out[id] = conflict
		}
	}
	return out, nil
}

type originsFixture struct {
	t         *testing.T
	loc       *time.Location
	project   external.Project
	rng       dateRange
	ledger    *originsFakeLedger
	external  *originsFakeExternal
	reconcile *originsFakeReconcile
}

func newOriginsFixture(t *testing.T, from, to string) *originsFixture {
	t.Helper()
	loc := time.FixedZone("UTC+8", 8*3600)
	rangeSetLocal(t, loc)
	project := external.Project{ID: 1, Name: "example/app", Target: "main"}
	_, rng, err := parseQuery(project.Name, from, to, time.Date(2026, 12, 20, 0, 0, 0, 0, loc))
	if err != nil {
		t.Fatalf("parseQuery: %v", err)
	}
	return &originsFixture{
		t:       t,
		loc:     loc,
		project: project,
		rng:     rng,
		ledger: &originsFakeLedger{
			items:      make(map[ledger.ItemID]ledger.Item),
			originsMap: make(map[ledger.ItemID]ledger.DefectOrigin),
			tracesMap:  make(map[ledger.ItemID][]ledger.OriginTrace),
		},
		external: &originsFakeExternal{
			projects: map[external.ProjectID]external.Project{project.ID: project},
		},
		reconcile: &originsFakeReconcile{conflicts: make(map[ledger.ItemID]reconcile.OriginConflict)},
	}
}

func (f *originsFixture) local(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, f.loc)
}

func (f *originsFixture) run() (OriginsReport, error) {
	deps := readerDeps{external: f.external, ledger: f.ledger, reconcile: f.reconcile}
	return computeOrigins(nil, deps, f.project, f.rng)
}

func originsUnitItem(id ledger.ItemID, project external.ProjectID, issue int, title string, status ledger.Event) ledger.Item {
	return ledger.Item{
		ID:      id,
		Project: project,
		Kind:    ledger.KindUnit,
		Title:   title,
		Issue:   issue,
		Status:  status,
		Ended:   status == ledger.EventLanded || status == ledger.EventCompleted || status == ledger.EventWithdrawn,
	}
}

func originsIssue(number int, typ, title string, createdAt time.Time) external.Issue {
	return external.Issue{Number: number, Type: typ, Title: title, CreatedAt: createdAt}
}

func originsLanding(event ledger.EventID, item ledger.ItemID, position int, at time.Time) ledger.EventRecord {
	return ledger.EventRecord{ID: event, Item: item, Position: position, At: at, Event: ledger.EventLanded}
}

func originsRowIDs(rows []OriginRow) []ledger.ItemID {
	ids := make([]ledger.ItemID, len(rows))
	for i, row := range rows {
		ids[i] = row.Item.ID
	}
	return ids
}

func originsViewIDs(views []ItemView) []ledger.ItemID {
	ids := make([]ledger.ItemID, len(views))
	for i, view := range views {
		ids[i] = view.ID
	}
	return ids
}

func originsRequireRowIDs(t *testing.T, label string, rows []OriginRow, want ...ledger.ItemID) {
	t.Helper()
	got := originsRowIDs(rows)
	if !slices.Equal(got, want) {
		t.Fatalf("%s units = %v, want %v", label, got, want)
	}
}

func originsRequireViewIDs(t *testing.T, label string, views []ItemView, want ...ledger.ItemID) {
	t.Helper()
	got := originsViewIDs(views)
	if !slices.Equal(got, want) {
		t.Fatalf("%s items = %v, want %v", label, got, want)
	}
}

func originsRequireTime(t *testing.T, label string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	if got.Location() != time.Local {
		t.Errorf("%s location = %v, want %v", label, got.Location(), time.Local)
	}
}

func originsRequireTimePtr(t *testing.T, label string, got *time.Time, want time.Time) {
	t.Helper()
	if want.IsZero() {
		if got != nil {
			t.Fatalf("%s = %v, want nil", label, *got)
		}
		return
	}
	if got == nil {
		t.Fatalf("%s = nil, want %v", label, want)
	}
	originsRequireTime(t, label, *got, want)
}

func originsRequireStringPtr(t *testing.T, label string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %q", label, want)
	}
	if *got != want {
		t.Fatalf("%s = %q, want %q", label, *got, want)
	}
}

func originsRequireLine(t *testing.T, label string, got TraceLine, fix, commit string, lines int) {
	t.Helper()
	if got.Fix != fix || got.Commit != commit || got.Lines != lines {
		t.Fatalf("%s = %+v, want fix %q commit %q lines %d", label, got, fix, commit, lines)
	}
}

// TestOriginsWalkthrough covers the design walkthrough table and requirements 014 through 020.
func TestOriginsWalkthrough(t *testing.T) {
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	f.ledger.originsFrom = 60
	f.external.projects[2] = external.Project{ID: 2, Name: "example/lib", Target: "main"}
	createdAt := f.local(2026, 11, 20, 9, 0)
	f.external.facts = external.Facts{Issues: []external.Issue{
		originsIssue(60, "Bug", "Fix export rounding", createdAt),
		originsIssue(61, "Bug", "Fix date parsing", createdAt),
		originsIssue(62, "Bug", "Fix import encoding", createdAt),
		originsIssue(64, "Bug", "Fix concurrency", createdAt),
		originsIssue(65, "Bug", "Fix header", createdAt),
		originsIssue(66, "Bug", "Fix footer", createdAt),
		originsIssue(68, "Bug", "Fix cache", createdAt),
		originsIssue(81, "Task", "Task change", createdAt),
	}}
	units := []struct {
		id     ledger.ItemID
		issue  int
		title  string
		status ledger.Event
	}{
		{60, 60, "Pre-enable fix", ledger.EventLanded},
		{70, 60, "Fix export rounding", ledger.EventLanded},
		{71, 61, "Fix date parsing", ledger.EventLanded},
		{72, 62, "Fix import encoding", ledger.EventLanded},
		{73, 63, "Snapshot missing issue", ledger.EventLanded},
		{74, 64, "Fix concurrency", ledger.EventLanded},
		{75, 65, "Fix header", ledger.EventLanded},
		{76, 66, "Fix footer", ledger.EventLanded},
		{80, 81, "Task change", ledger.EventLanded},
		{84, 68, "Fix cache", ledger.EventStarted},
	}
	for _, u := range units {
		f.ledger.items[u.id] = originsUnitItem(u.id, 1, u.issue, u.title, u.status)
	}
	f.ledger.items[8] = originsUnitItem(8, 2, 8, "Token store", ledger.EventCompleted)
	f.ledger.items[15] = originsUnitItem(15, 1, 44, "Export to CSV", ledger.EventLanded)
	f.ledger.items[12] = originsUnitItem(12, 1, 41, "Import rounding", ledger.EventLanded)
	f.ledger.items[18] = originsUnitItem(18, 1, 47, "Header tweak", ledger.EventLanded)

	at70First := f.local(2026, 12, 3, 9, 0)
	at70 := f.local(2026, 12, 5, 12, 0)
	at71 := f.local(2026, 12, 5, 13, 0)
	at72 := f.local(2026, 12, 5, 14, 0)
	at74 := f.local(2026, 12, 5, 15, 0)
	at75 := f.local(2026, 12, 5, 16, 0)
	at76 := f.local(2026, 12, 5, 17, 0)
	at84 := f.local(2026, 12, 6, 9, 0)
	f.ledger.eventsSinceRecords = []ledger.EventRecord{
		originsLanding(841, 84, 2, at84),
		originsLanding(702, 70, 4, at70),
		originsLanding(701, 70, 2, at70First),
		originsLanding(711, 71, 2, at71),
		originsLanding(721, 72, 2, at72),
		originsLanding(741, 74, 2, at74),
		originsLanding(751, 75, 2, at75),
		originsLanding(761, 76, 2, at76),
		originsLanding(601, 60, 2, f.local(2026, 12, 5, 10, 0)),
		originsLanding(801, 80, 2, f.local(2026, 12, 5, 18, 0)),
		originsLanding(731, 73, 2, f.local(2026, 12, 5, 19, 0)),
		originsLanding(851, 85, 2, f.rng.End),
	}

	originAt := f.local(2026, 12, 4, 10, 0)
	tracedAt70 := f.local(2026, 12, 5, 12, 5)
	fixAt70 := f.local(2026, 12, 5, 12, 4)
	f.ledger.originsMap[70] = ledger.DefectOrigin{Item: 70, Items: []ledger.ItemID{15, 8}, At: originAt}
	f.ledger.tracesMap[70] = []ledger.OriginTrace{
		{Event: 701, Item: 70, Current: false, State: ledger.TraceReady, TracedAt: tracedAt70.Add(-time.Hour), Lines: []ledger.TraceLine{{Fix: "old", Commit: "old", Unit: 12, Lines: 99}}},
		{
			Event: 702, Item: 70, Current: true, State: ledger.TraceReady, TracedAt: tracedAt70,
			Fixes: []ledger.TraceFix{{Commit: "9c1", State: ledger.TraceReady, TracedAt: fixAt70}},
			Lines: []ledger.TraceLine{
				{Fix: "9c1", Commit: "5e2", Unit: 0, Lines: 2},
				{Fix: "9c1", Commit: "d1", Unit: 15, Lines: 10},
				{Fix: "9c1", Commit: "self", Unit: 70, Lines: 4},
			},
		},
	}

	tracedAt71 := f.local(2026, 12, 5, 13, 5)
	f.ledger.originsMap[71] = ledger.DefectOrigin{Item: 71, Unknown: "logs incomplete", At: originAt}
	f.ledger.tracesMap[71] = []ledger.OriginTrace{{
		Event: 711, Item: 71, Current: true, State: ledger.TraceReady, TracedAt: tracedAt71,
		Fixes: []ledger.TraceFix{{Commit: "a1", State: ledger.TraceReady, TracedAt: tracedAt71}},
		Lines: []ledger.TraceLine{
			{Fix: "a1", Commit: "c2", Unit: 12, Lines: 1},
			{Fix: "a1", Commit: "c1", Unit: 12, Lines: 3},
		},
	}}

	f.ledger.tracesMap[72] = []ledger.OriginTrace{{
		Event: 721, Item: 72, Current: true, State: ledger.TracePending, Detail: "", Fixes: []ledger.TraceFix{},
	}}

	tracedAt74 := f.local(2026, 12, 5, 15, 5)
	f.ledger.originsMap[74] = ledger.DefectOrigin{Item: 74, Items: []ledger.ItemID{15}, At: originAt}
	f.ledger.tracesMap[74] = []ledger.OriginTrace{{
		Event: 741, Item: 74, Current: true, State: ledger.TraceUnavailable, Detail: "merge commit", TracedAt: tracedAt74,
		Fixes: []ledger.TraceFix{{Commit: "m1", State: ledger.TraceUnavailable, Detail: "merge commit", TracedAt: tracedAt74}},
		Lines: []ledger.TraceLine{{Fix: "m1", Commit: "ignored", Unit: 12, Lines: 5}},
	}}

	origin75 := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: originAt}
	tracedAt75 := f.local(2026, 12, 5, 16, 5)
	trace75 := ledger.OriginTrace{
		Event: 751, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: tracedAt75,
		Fixes: []ledger.TraceFix{{Commit: "1d0", State: ledger.TraceReady, TracedAt: tracedAt75}},
		Lines: []ledger.TraceLine{{Fix: "1d0", Commit: "77e", Unit: 12, Lines: 6}},
	}
	dismissedAt75 := f.local(2026, 12, 5, 16, 30)
	f.ledger.originsMap[75] = origin75
	f.ledger.tracesMap[75] = []ledger.OriginTrace{trace75}
	f.reconcile.conflicts[75] = reconcile.OriginConflict{
		Anomaly:        1,
		DismissedAt:    dismissedAt75,
		Reason:         "traced a formatting-only commit",
		DismissedBasis: reconcile.OriginBasis(origin75, trace75),
	}

	f.ledger.originsMap[76] = ledger.DefectOrigin{Item: 76, Items: []ledger.ItemID{15}, At: originAt}
	f.ledger.tracesMap[76] = []ledger.OriginTrace{{
		Event: 761, Item: 76, Current: true, State: ledger.TraceReady, TracedAt: tracedAt75,
		Fixes: []ledger.TraceFix{{Commit: "1d0", State: ledger.TraceReady, TracedAt: tracedAt75}},
		Lines: []ledger.TraceLine{{Fix: "1d0", Commit: "a2", Unit: 12, Lines: 3}},
	}}

	f.ledger.originsMap[84] = ledger.DefectOrigin{Item: 84, Items: []ledger.ItemID{15}, At: originAt}
	f.ledger.tracesMap[84] = []ledger.OriginTrace{{
		Event: 841, Item: 84, Current: true, State: ledger.TraceReady, TracedAt: tracedAt75,
		Fixes: []ledger.TraceFix{{Commit: "f1", State: ledger.TraceReady, TracedAt: tracedAt75}},
		Lines: []ledger.TraceLine{{Fix: "f1", Commit: "c1", Unit: 15, Lines: 5}},
	}}

	report, err := f.run()
	if err != nil {
		t.Fatalf("computeOrigins: %v", err)
	}
	if report.Project != "example/app" || report.From != "2026-12-01" || report.To != "2026-12-07" {
		t.Fatalf("report header = %s %s..%s, want example/app 2026-12-01..2026-12-07", report.Project, report.From, report.To)
	}
	originsRequireRowIDs(t, "walkthrough", report.Units, 70, 71, 72, 74, 75, 76, 84)

	if len(f.ledger.eventsSinceCalls) != 1 {
		t.Fatalf("EventsSince calls = %d, want 1", len(f.ledger.eventsSinceCalls))
	}
	call := f.ledger.eventsSinceCalls[0]
	if call.project != 1 || !slices.Equal(call.events, []ledger.Event{ledger.EventLanded}) || !call.since.Equal(f.rng.Start) {
		t.Errorf("EventsSince call = %+v, want project 1 landed since %v", call, f.rng.Start)
	}
	if f.ledger.originsFromCalls != 1 {
		t.Errorf("OriginsFrom calls = %d, want 1", f.ledger.originsFromCalls)
	}
	if !slices.Equal(f.external.calls, []string{"Facts", "Get"}) {
		t.Errorf("external calls = %v, want Facts and Get only", f.external.calls)
	}
	if !slices.Equal(f.external.factsIDs, []external.ProjectID{1}) {
		t.Errorf("Facts IDs = %v, want [1]", f.external.factsIDs)
	}
	if !slices.Equal(f.external.getIDs, []external.ProjectID{2}) {
		t.Errorf("Get IDs = %v, want [2]", f.external.getIDs)
	}
	if len(f.external.forbidden) != 0 {
		t.Errorf("forbidden external calls = %v, want none", f.external.forbidden)
	}
	if !reflect.DeepEqual(f.reconcile.calls, [][]ledger.ItemID{{75, 76}}) {
		t.Errorf("OriginConflicts calls = %v, want [[75 76]]", f.reconcile.calls)
	}

	row70 := report.Units[0]
	if row70.Item.ID != 70 || row70.Item.Title != "Fix export rounding" || row70.Item.Status != "Landed" {
		t.Errorf("unit 70 item = %+v", row70.Item)
	}
	originsRequireStringPtr(t, "unit 70 item issue", row70.Item.Issue, "example/app#60")
	originsRequireTime(t, "unit 70 landed_at", row70.LandedAt, at70)
	if row70.Issue.Number != 60 || row70.Issue.Title != "Fix export rounding" {
		t.Errorf("unit 70 issue = %+v", row70.Issue)
	}
	originsRequireTime(t, "unit 70 issue created_at", row70.Issue.CreatedAt, createdAt)
	if row70.IntroducedBy.State != "units" || row70.IntroducedBy.Unknown != nil {
		t.Errorf("unit 70 introduced_by = %+v", row70.IntroducedBy)
	}
	originsRequireViewIDs(t, "unit 70 introduced_by", row70.IntroducedBy.Items, 8, 15)
	originsRequireStringPtr(t, "unit 70 introduced item 8 issue", row70.IntroducedBy.Items[0].Issue, "example/lib#8")
	originsRequireStringPtr(t, "unit 70 introduced item 15 issue", row70.IntroducedBy.Items[1].Issue, "example/app#44")
	if row70.Trace.State != ledger.TraceReady || row70.Trace.Detail != "" {
		t.Errorf("unit 70 trace state = %+v", row70.Trace)
	}
	originsRequireTimePtr(t, "unit 70 trace traced_at", row70.Trace.TracedAt, tracedAt70)
	if len(row70.Trace.Fixes) != 1 || row70.Trace.Fixes[0].Commit != "9c1" || row70.Trace.Fixes[0].State != ledger.TraceReady {
		t.Errorf("unit 70 trace fixes = %+v", row70.Trace.Fixes)
	}
	originsRequireTimePtr(t, "unit 70 fix traced_at", row70.Trace.Fixes[0].TracedAt, fixAt70)
	if len(row70.Trace.Units) != 1 || row70.Trace.Units[0].Item.ID != 15 || row70.Trace.Units[0].Lines != 10 {
		t.Errorf("unit 70 trace units = %+v", row70.Trace.Units)
	}
	if len(row70.Trace.Unmatched) != 1 {
		t.Fatalf("unit 70 trace unmatched = %+v, want 1", row70.Trace.Unmatched)
	}
	originsRequireLine(t, "unit 70 unmatched", row70.Trace.Unmatched[0], "9c1", "5e2", 2)
	if row70.Status != "agree" {
		t.Errorf("unit 70 status = %q, want agree", row70.Status)
	}
	originsRequireViewIDs(t, "unit 70 common", row70.Common, 15)
	if row70.Dismissal != nil {
		t.Errorf("unit 70 dismissal = %+v, want nil", row70.Dismissal)
	}

	row71 := report.Units[1]
	if row71.IntroducedBy.State != "unknown" || len(row71.IntroducedBy.Items) != 0 {
		t.Errorf("unit 71 introduced_by = %+v", row71.IntroducedBy)
	}
	originsRequireStringPtr(t, "unit 71 unknown", row71.IntroducedBy.Unknown, "logs incomplete")
	if len(row71.Trace.Units) != 1 || row71.Trace.Units[0].Item.ID != 12 || row71.Trace.Units[0].Lines != 4 {
		t.Errorf("unit 71 trace units = %+v", row71.Trace.Units)
	}
	if len(row71.Trace.Units[0].Commits) != 2 {
		t.Fatalf("unit 71 trace commits = %+v, want 2", row71.Trace.Units[0].Commits)
	}
	originsRequireLine(t, "unit 71 commit 0", row71.Trace.Units[0].Commits[0], "a1", "c1", 3)
	originsRequireLine(t, "unit 71 commit 1", row71.Trace.Units[0].Commits[1], "a1", "c2", 1)
	if row71.Status != "traced-only" || row71.Dismissal != nil {
		t.Errorf("unit 71 status/dismissal = %q %+v", row71.Status, row71.Dismissal)
	}

	row72 := report.Units[2]
	if row72.IntroducedBy.State != "unrecorded" || row72.IntroducedBy.Unknown != nil || len(row72.IntroducedBy.Items) != 0 {
		t.Errorf("unit 72 introduced_by = %+v", row72.IntroducedBy)
	}
	if row72.Trace.State != ledger.TracePending || row72.Trace.Detail != "fix commits not known yet" {
		t.Errorf("unit 72 trace = %+v", row72.Trace)
	}
	if row72.Trace.TracedAt != nil || len(row72.Trace.Fixes) != 0 || len(row72.Trace.Units) != 0 || len(row72.Trace.Unmatched) != 0 {
		t.Errorf("unit 72 trace lists = %+v", row72.Trace)
	}
	if row72.Status != "none" || row72.Dismissal != nil {
		t.Errorf("unit 72 status/dismissal = %q %+v", row72.Status, row72.Dismissal)
	}

	row74 := report.Units[3]
	if row74.Trace.State != ledger.TraceUnavailable || row74.Trace.Detail != "merge commit" {
		t.Errorf("unit 74 trace = %+v", row74.Trace)
	}
	originsRequireTimePtr(t, "unit 74 traced_at", row74.Trace.TracedAt, tracedAt74)
	if len(row74.Trace.Fixes) != 1 || row74.Trace.Fixes[0].Commit != "m1" || row74.Trace.Fixes[0].State != ledger.TraceUnavailable || row74.Trace.Fixes[0].Detail != "merge commit" {
		t.Errorf("unit 74 fixes = %+v", row74.Trace.Fixes)
	}
	if len(row74.Trace.Units) != 0 || len(row74.Trace.Unmatched) != 0 {
		t.Errorf("unit 74 non-ready trace lines = %+v %+v", row74.Trace.Units, row74.Trace.Unmatched)
	}
	if row74.Status != "recorded-only" || row74.Dismissal != nil {
		t.Errorf("unit 74 status/dismissal = %q %+v", row74.Status, row74.Dismissal)
	}

	row75 := report.Units[4]
	originsRequireViewIDs(t, "unit 75 introduced_by", row75.IntroducedBy.Items, 18)
	if row75.Status != "conflict" {
		t.Fatalf("unit 75 status = %q, want conflict", row75.Status)
	}
	if row75.Dismissal == nil || !row75.Dismissal.Dismissed {
		t.Fatalf("unit 75 dismissal = %+v, want dismissed", row75.Dismissal)
	}
	originsRequireStringPtr(t, "unit 75 dismissal reason", row75.Dismissal.Reason, "traced a formatting-only commit")
	originsRequireTimePtr(t, "unit 75 dismissal at", row75.Dismissal.At, dismissedAt75)

	row76 := report.Units[5]
	if row76.Status != "conflict" {
		t.Fatalf("unit 76 status = %q, want conflict", row76.Status)
	}
	if row76.Dismissal == nil || row76.Dismissal.Dismissed || row76.Dismissal.Reason != nil || row76.Dismissal.At != nil {
		t.Errorf("unit 76 dismissal = %+v, want not dismissed with null reason and time", row76.Dismissal)
	}

	row84 := report.Units[6]
	if row84.Item.Status != "In progress" {
		t.Errorf("unit 84 status label = %q, want In progress", row84.Item.Status)
	}
	if row84.Status != "agree" || row84.Dismissal != nil {
		t.Errorf("unit 84 status/dismissal = %q %+v", row84.Status, row84.Dismissal)
	}
	originsRequireViewIDs(t, "unit 84 common", row84.Common, 15)
}

// TestOriginsSelection checks landing selection, period bounds, state independence, and filters.
func TestOriginsSelection(t *testing.T) {
	t.Run("latest position beats later registration", func(t *testing.T) {
		f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
		f.ledger.items[20] = originsUnitItem(20, 1, 20, "Backfilled landing", ledger.EventLanded)
		f.ledger.items[30] = originsUnitItem(30, 1, 30, "Older trace writer", ledger.EventLanded)
		f.ledger.items[31] = originsUnitItem(31, 1, 31, "Selected trace writer", ledger.EventLanded)
		f.external.facts.Issues = []external.Issue{
			originsIssue(20, "Bug", "Backfilled landing", f.local(2026, 11, 1, 0, 0)),
			originsIssue(30, "Bug", "Older trace writer", f.local(2026, 11, 1, 0, 0)),
			originsIssue(31, "Bug", "Selected trace writer", f.local(2026, 11, 1, 0, 0)),
		}
		first := f.local(2026, 12, 3, 10, 0)
		backfill := f.local(2026, 12, 4, 10, 0)
		f.ledger.eventsSinceRecords = []ledger.EventRecord{
			originsLanding(202, 20, 2, first),
			originsLanding(201, 20, 1, backfill),
		}
		f.ledger.originsMap[20] = ledger.DefectOrigin{Item: 20, Items: []ledger.ItemID{31}, At: f.local(2026, 12, 2, 0, 0)}
		f.ledger.tracesMap[20] = []ledger.OriginTrace{
			{Event: 201, Item: 20, Current: false, State: ledger.TraceReady, TracedAt: backfill, Lines: []ledger.TraceLine{{Fix: "f1", Commit: "c1", Unit: 30, Lines: 9}}},
			{Event: 202, Item: 20, Current: true, State: ledger.TraceReady, TracedAt: first, Lines: []ledger.TraceLine{{Fix: "f2", Commit: "c2", Unit: 31, Lines: 1}}},
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		originsRequireRowIDs(t, "position selection", report.Units, 20)
		row := report.Units[0]
		originsRequireTime(t, "landed_at", row.LandedAt, first)
		if len(row.Trace.Units) != 1 || row.Trace.Units[0].Item.ID != 31 {
			t.Errorf("trace units = %+v, want unit 31 from the event at position 2", row.Trace.Units)
		}
		if row.Trace.Units[0].Commits[0].Commit != "c2" {
			t.Errorf("trace commit = %q, want c2", row.Trace.Units[0].Commits[0].Commit)
		}
	})

	t.Run("period bounds", func(t *testing.T) {
		f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
		ids := []ledger.ItemID{49, 50, 51, 52, 53}
		for _, id := range ids {
			f.ledger.items[id] = originsUnitItem(id, 1, int(id), "Bug fix", ledger.EventLanded)
			f.external.facts.Issues = append(f.external.facts.Issues,
				originsIssue(int(id), "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0)))
		}
		f.ledger.eventsSinceRecords = []ledger.EventRecord{
			originsLanding(491, 49, 2, f.rng.Start.Add(-time.Nanosecond)),
			originsLanding(501, 50, 2, f.rng.Start),
			originsLanding(511, 51, 2, f.rng.End.Add(-time.Nanosecond)),
			originsLanding(521, 52, 2, f.rng.End),
			originsLanding(531, 53, 2, f.rng.End.Add(9*time.Hour)),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		originsRequireRowIDs(t, "period bounds", report.Units, 50, 51)
	})

	t.Run("reopened and withdrawn units stay listed", func(t *testing.T) {
		f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
		f.ledger.items[60] = originsUnitItem(60, 1, 60, "Withdrawn fix", ledger.EventWithdrawn)
		f.ledger.items[61] = originsUnitItem(61, 1, 61, "Reopened fix", ledger.EventReopened)
		f.ledger.items[62] = originsUnitItem(62, 1, 62, "Restarted fix", ledger.EventStarted)
		f.ledger.items[63] = originsUnitItem(63, 1, 63, "Never landed", ledger.EventCompleted)
		for _, id := range []int{60, 61, 62, 63} {
			f.external.facts.Issues = append(f.external.facts.Issues,
				originsIssue(id, "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0)))
		}
		at := f.local(2026, 12, 5, 10, 0)
		f.ledger.eventsSinceRecords = []ledger.EventRecord{
			originsLanding(601, 60, 2, at),
			originsLanding(611, 61, 2, at.Add(time.Minute)),
			originsLanding(621, 62, 2, at.Add(2*time.Minute)),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		originsRequireRowIDs(t, "state independence", report.Units, 60, 61, 62)
		wantStatus := []string{"Withdrawn", "Reopened", "In progress"}
		for i, want := range wantStatus {
			if report.Units[i].Item.Status != want {
				t.Errorf("unit %d status = %q, want %q", report.Units[i].Item.ID, report.Units[i].Item.Status, want)
			}
		}
	})

	t.Run("later landing does not replace period landing or trace", func(t *testing.T) {
		f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
		f.ledger.items[70] = originsUnitItem(70, 1, 70, "Period fix", ledger.EventLanded)
		f.ledger.items[72] = originsUnitItem(72, 1, 72, "Period writer", ledger.EventLanded)
		f.ledger.items[73] = originsUnitItem(73, 1, 73, "Later writer", ledger.EventLanded)
		f.external.facts.Issues = []external.Issue{
			originsIssue(70, "Bug", "Period fix", f.local(2026, 11, 1, 0, 0)),
			originsIssue(72, "Bug", "Period writer", f.local(2026, 11, 1, 0, 0)),
			originsIssue(73, "Bug", "Later writer", f.local(2026, 11, 1, 0, 0)),
		}
		periodAt := f.local(2026, 12, 5, 12, 0)
		laterAt := f.local(2026, 12, 8, 9, 0)
		f.ledger.eventsSinceRecords = []ledger.EventRecord{
			originsLanding(701, 70, 2, periodAt),
			originsLanding(702, 70, 4, laterAt),
		}
		f.ledger.originsMap[70] = ledger.DefectOrigin{Item: 70, Items: []ledger.ItemID{72}, At: periodAt}
		f.ledger.tracesMap[70] = []ledger.OriginTrace{
			{Event: 701, Item: 70, Current: false, State: ledger.TraceReady, TracedAt: periodAt, Lines: []ledger.TraceLine{{Fix: "f1", Commit: "c1", Unit: 72, Lines: 4}}},
			{Event: 702, Item: 70, Current: true, State: ledger.TraceReady, TracedAt: laterAt, Lines: []ledger.TraceLine{{Fix: "f2", Commit: "c2", Unit: 73, Lines: 6}}},
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		if len(report.Units) != 1 {
			t.Fatalf("units = %+v, want 1", report.Units)
		}
		row := report.Units[0]
		originsRequireTime(t, "landed_at", row.LandedAt, periodAt)
		if len(row.Trace.Units) != 1 || row.Trace.Units[0].Item.ID != 72 || row.Trace.Units[0].Lines != 4 {
			t.Errorf("trace units = %+v, want unit 72 lines 4 from period landing", row.Trace.Units)
		}
		if row.Status != "agree" {
			t.Errorf("status = %q, want agree", row.Status)
		}
	})

	t.Run("filters originsFrom non-Bug and missing snapshot", func(t *testing.T) {
		f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
		f.ledger.originsFrom = 100
		ids := []ledger.ItemID{99, 100, 101, 102, 103, 104, 105}
		for _, id := range ids {
			f.ledger.items[id] = originsUnitItem(id, 1, int(id), "Bug fix", ledger.EventLanded)
		}
		f.external.facts.Issues = []external.Issue{
			originsIssue(99, "Bug", "Before origins from", f.local(2026, 11, 1, 0, 0)),
			originsIssue(100, "Bug", "At origins from", f.local(2026, 11, 1, 0, 0)),
			originsIssue(101, "Bug", "Listed bug", f.local(2026, 11, 1, 0, 0)),
			originsIssue(102, "Task", "Task type", f.local(2026, 11, 1, 0, 0)),
			originsIssue(105, "bug", "Lowercase type", f.local(2026, 11, 1, 0, 0)),
		}
		at := f.local(2026, 12, 5, 10, 0)
		records := make([]ledger.EventRecord, 0, len(ids))
		for i, id := range ids {
			records = append(records, originsLanding(ledger.EventID(1000+i), id, 2, at.Add(time.Duration(i)*time.Minute)))
		}
		f.ledger.eventsSinceRecords = records
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		originsRequireRowIDs(t, "filters", report.Units, 101)
	})
}

// TestOriginsIntroducedBy checks the three introduced-by states, sorting, and cross-project item views.
func TestOriginsIntroducedBy(t *testing.T) {
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	f.external.projects[2] = external.Project{ID: 2, Name: "example/lib", Target: "main"}
	f.ledger.items[5] = originsUnitItem(5, 1, 5, "Core parser", ledger.EventLanded)
	f.ledger.items[7] = originsUnitItem(7, 2, 7, "Library codec", ledger.EventCompleted)
	for _, id := range []ledger.ItemID{10, 11, 12, 13} {
		f.ledger.items[id] = originsUnitItem(id, 1, int(id), "Bug fix", ledger.EventLanded)
		f.external.facts.Issues = append(f.external.facts.Issues,
			originsIssue(int(id), "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0)))
	}
	at := f.local(2026, 12, 5, 10, 0)
	f.ledger.eventsSinceRecords = []ledger.EventRecord{
		originsLanding(101, 10, 2, at),
		originsLanding(111, 11, 2, at.Add(time.Minute)),
		originsLanding(121, 12, 2, at.Add(2*time.Minute)),
		originsLanding(131, 13, 2, at.Add(3*time.Minute)),
	}
	f.ledger.originsMap[10] = ledger.DefectOrigin{Item: 10, Items: []ledger.ItemID{7, 5, 7}, At: at}
	f.ledger.originsMap[11] = ledger.DefectOrigin{Item: 11, Unknown: "logs incomplete", At: at}
	f.ledger.originsMap[13] = ledger.DefectOrigin{Item: 13, At: at}

	report, err := f.run()
	if err != nil {
		t.Fatalf("computeOrigins: %v", err)
	}
	originsRequireRowIDs(t, "introduced_by", report.Units, 10, 11, 12, 13)

	row10 := report.Units[0]
	if row10.IntroducedBy.State != "units" || row10.IntroducedBy.Unknown != nil {
		t.Errorf("unit 10 introduced_by = %+v", row10.IntroducedBy)
	}
	originsRequireViewIDs(t, "unit 10 introduced_by", row10.IntroducedBy.Items, 5, 7)
	originsRequireStringPtr(t, "unit 10 item 5 issue", row10.IntroducedBy.Items[0].Issue, "example/app#5")
	originsRequireStringPtr(t, "unit 10 item 7 issue", row10.IntroducedBy.Items[1].Issue, "example/lib#7")
	if row10.Status != "recorded-only" {
		t.Errorf("unit 10 status = %q, want recorded-only", row10.Status)
	}

	row11 := report.Units[1]
	if row11.IntroducedBy.State != "unknown" || len(row11.IntroducedBy.Items) != 0 {
		t.Errorf("unit 11 introduced_by = %+v", row11.IntroducedBy)
	}
	originsRequireStringPtr(t, "unit 11 unknown", row11.IntroducedBy.Unknown, "logs incomplete")
	if row11.Status != "none" {
		t.Errorf("unit 11 status = %q, want none", row11.Status)
	}

	row12 := report.Units[2]
	if row12.IntroducedBy.State != "unrecorded" || row12.IntroducedBy.Unknown != nil || len(row12.IntroducedBy.Items) != 0 {
		t.Errorf("unit 12 introduced_by = %+v", row12.IntroducedBy)
	}

	row13 := report.Units[3]
	if row13.IntroducedBy.State != "unrecorded" || row13.IntroducedBy.Unknown != nil || len(row13.IntroducedBy.Items) != 0 {
		t.Errorf("unit 13 empty introduced_by = %+v", row13.IntroducedBy)
	}

	if !slices.Equal(f.external.calls, []string{"Facts", "Get"}) || !slices.Equal(f.external.getIDs, []external.ProjectID{2}) {
		t.Errorf("external calls = %v IDs = %v, want Facts and Get 2", f.external.calls, f.external.getIDs)
	}
}

// TestTraceReadyGrouping checks ready trace grouping, ordering, line totals, unmatched lines, and self-line removal.
func TestTraceReadyGrouping(t *testing.T) {
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	f.external.projects[2] = external.Project{ID: 2, Name: "example/lib", Target: "main"}
	f.ledger.items[20] = originsUnitItem(20, 1, 20, "Bug fix", ledger.EventLanded)
	f.ledger.items[30] = originsUnitItem(30, 1, 30, "Writer A", ledger.EventLanded)
	f.ledger.items[31] = originsUnitItem(31, 2, 31, "Writer B", ledger.EventLanded)
	f.external.facts.Issues = []external.Issue{originsIssue(20, "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0))}
	at := f.local(2026, 12, 5, 10, 0)
	rawTime := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	f.ledger.eventsSinceRecords = []ledger.EventRecord{originsLanding(201, 20, 2, at)}
	f.ledger.originsMap[20] = ledger.DefectOrigin{Item: 20, Items: []ledger.ItemID{30}, At: at}
	f.ledger.tracesMap[20] = []ledger.OriginTrace{{
		Event: 201, Item: 20, Current: true, State: ledger.TraceReady, TracedAt: rawTime,
		Fixes: []ledger.TraceFix{
			{Commit: "b2", State: ledger.TraceReady, TracedAt: rawTime},
			{Commit: "a1", State: ledger.TraceUnavailable, Detail: "merge commit", TracedAt: rawTime},
			{Commit: "c3", State: ledger.TraceFixUntried},
		},
		Lines: []ledger.TraceLine{
			{Fix: "b2", Commit: "z9", Unit: 30, Lines: 5},
			{Fix: "a1", Commit: "m2", Unit: 30, Lines: 7},
			{Fix: "a1", Commit: "m1", Unit: 30, Lines: 3},
			{Fix: "b2", Commit: "c1", Unit: 31, Lines: 2},
			{Fix: "b2", Commit: "u1", Unit: 0, Lines: 6},
			{Fix: "a1", Commit: "u2", Unit: 0, Lines: 4},
			{Fix: "a1", Commit: "u0", Unit: 0, Lines: 2},
			{Fix: "a1", Commit: "self", Unit: 20, Lines: 99},
			{Fix: "b2", Commit: "z0", Unit: 30, Lines: 1},
		},
	}}

	report, err := f.run()
	if err != nil {
		t.Fatalf("computeOrigins: %v", err)
	}
	if len(report.Units) != 1 {
		t.Fatalf("units = %+v, want 1", report.Units)
	}
	row := report.Units[0]
	trace := row.Trace
	if trace.State != ledger.TraceReady || trace.Detail != "" {
		t.Fatalf("trace state = %+v", trace)
	}
	originsRequireTime(t, "trace traced_at", *trace.TracedAt, rawTime.In(f.loc))
	if len(trace.Fixes) != 3 {
		t.Fatalf("fixes = %+v, want 3", trace.Fixes)
	}
	wantCommits := []string{"b2", "a1", "c3"}
	wantStates := []string{ledger.TraceReady, ledger.TraceUnavailable, ledger.TraceFixUntried}
	for i, fix := range trace.Fixes {
		if fix.Commit != wantCommits[i] || fix.State != wantStates[i] {
			t.Errorf("fix %d = %+v, want commit %q state %q", i, fix, wantCommits[i], wantStates[i])
		}
	}
	originsRequireTimePtr(t, "fix 0 traced_at", trace.Fixes[0].TracedAt, rawTime.In(f.loc))
	originsRequireTimePtr(t, "fix 1 traced_at", trace.Fixes[1].TracedAt, rawTime.In(f.loc))
	if trace.Fixes[2].TracedAt != nil {
		t.Errorf("untried fix traced_at = %v, want nil", trace.Fixes[2].TracedAt)
	}
	if trace.Fixes[1].Detail != "merge commit" {
		t.Errorf("unavailable fix detail = %q, want merge commit", trace.Fixes[1].Detail)
	}
	if len(trace.Units) != 2 {
		t.Fatalf("trace units = %+v, want 2", trace.Units)
	}
	unit30, unit31 := trace.Units[0], trace.Units[1]
	if unit30.Item.ID != 30 || unit30.Lines != 16 {
		t.Errorf("trace unit 30 = %+v, want lines 16", unit30)
	}
	want30 := []TraceLine{
		{Fix: "a1", Commit: "m1", Lines: 3},
		{Fix: "a1", Commit: "m2", Lines: 7},
		{Fix: "b2", Commit: "z0", Lines: 1},
		{Fix: "b2", Commit: "z9", Lines: 5},
	}
	if !reflect.DeepEqual(unit30.Commits, want30) {
		t.Errorf("trace unit 30 commits = %+v, want %+v", unit30.Commits, want30)
	}
	if unit31.Item.ID != 31 || unit31.Lines != 2 || len(unit31.Commits) != 1 {
		t.Errorf("trace unit 31 = %+v", unit31)
	}
	originsRequireStringPtr(t, "trace unit 31 issue", unit31.Item.Issue, "example/lib#31")
	originsRequireLine(t, "trace unit 31 commit", unit31.Commits[0], "b2", "c1", 2)
	wantUnmatched := []TraceLine{
		{Fix: "a1", Commit: "u0", Lines: 2},
		{Fix: "a1", Commit: "u2", Lines: 4},
		{Fix: "b2", Commit: "u1", Lines: 6},
	}
	if !reflect.DeepEqual(trace.Unmatched, wantUnmatched) {
		t.Errorf("unmatched = %+v, want %+v", trace.Unmatched, wantUnmatched)
	}
	if row.Status != "agree" {
		t.Errorf("status = %q, want agree", row.Status)
	}
	originsRequireViewIDs(t, "common", row.Common, 30)
	if !slices.Equal(f.external.calls, []string{"Facts", "Get"}) || !slices.Equal(f.external.getIDs, []external.ProjectID{2}) {
		t.Errorf("external calls = %v IDs = %v, want Facts and Get 2", f.external.calls, f.external.getIDs)
	}
}

func originsSingleTraceRow(t *testing.T, raw *ledger.OriginTrace, hasTrace bool, origin *ledger.DefectOrigin) (*originsFixture, OriginRow) {
	t.Helper()
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	unitID := ledger.ItemID(50)
	f.ledger.items[unitID] = originsUnitItem(unitID, 1, 50, "Bug fix", ledger.EventLanded)
	f.external.facts.Issues = []external.Issue{originsIssue(50, "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0))}
	at := f.local(2026, 12, 5, 10, 0)
	f.ledger.eventsSinceRecords = []ledger.EventRecord{originsLanding(501, unitID, 2, at)}
	if hasTrace {
		f.ledger.tracesMap[unitID] = []ledger.OriginTrace{*raw}
	}
	if origin != nil {
		f.ledger.originsMap[unitID] = *origin
	}
	report, err := f.run()
	if err != nil {
		t.Fatalf("computeOrigins: %v", err)
	}
	if len(report.Units) != 1 {
		t.Fatalf("units = %+v, want 1", report.Units)
	}
	return f, report.Units[0]
}

// TestOriginsTracePendingAndUnavailable checks pending details, fix lists, untried times, and unavailable reasons.
func TestOriginsTracePendingAndUnavailable(t *testing.T) {
	rawTime := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	rawLater := time.Date(2026, 12, 5, 2, 30, 0, 0, time.UTC)

	t.Run("pending without fix commits", func(t *testing.T) {
		raw := &ledger.OriginTrace{
			Event: 501, Item: 50, Current: true, State: ledger.TracePending,
			Lines: []ledger.TraceLine{{Fix: "x", Commit: "y", Unit: 12, Lines: 3}},
		}
		f, row := originsSingleTraceRow(t, raw, true, nil)
		if row.Trace.State != ledger.TracePending || row.Trace.Detail != "fix commits not known yet" {
			t.Errorf("trace = %+v", row.Trace)
		}
		if row.Trace.TracedAt != nil || len(row.Trace.Fixes) != 0 || len(row.Trace.Units) != 0 || len(row.Trace.Unmatched) != 0 {
			t.Errorf("trace fields = %+v", row.Trace)
		}
		originsRequireTime(t, "landed_at", row.LandedAt, f.local(2026, 12, 5, 10, 0))
	})

	t.Run("pending uses first pending fix detail", func(t *testing.T) {
		raw := &ledger.OriginTrace{
			Event: 501, Item: 50, Current: true, State: ledger.TracePending,
			TracedAt: rawLater,
			Fixes: []ledger.TraceFix{
				{Commit: "f1", State: ledger.TracePending, Detail: "timed out (30 seconds)", TracedAt: rawTime},
				{Commit: "f2", State: ledger.TracePending, Detail: "git failed", TracedAt: rawLater},
				{Commit: "f3", State: ledger.TraceFixUntried},
			},
			Lines: []ledger.TraceLine{{Fix: "f1", Commit: "c1", Unit: 12, Lines: 2}},
		}
		f, row := originsSingleTraceRow(t, raw, true, nil)
		if row.Trace.State != ledger.TracePending || row.Trace.Detail != "timed out (30 seconds)" {
			t.Errorf("trace state/detail = %q %q", row.Trace.State, row.Trace.Detail)
		}
		originsRequireTimePtr(t, "trace traced_at", row.Trace.TracedAt, rawLater.In(f.loc))
		if len(row.Trace.Fixes) != 3 {
			t.Fatalf("fixes = %+v, want 3", row.Trace.Fixes)
		}
		originsRequireTimePtr(t, "fix 0 traced_at", row.Trace.Fixes[0].TracedAt, rawTime.In(f.loc))
		originsRequireTimePtr(t, "fix 1 traced_at", row.Trace.Fixes[1].TracedAt, rawLater.In(f.loc))
		if row.Trace.Fixes[2].TracedAt != nil || row.Trace.Fixes[2].State != ledger.TraceFixUntried {
			t.Errorf("untried fix = %+v", row.Trace.Fixes[2])
		}
		if len(row.Trace.Units) != 0 || len(row.Trace.Unmatched) != 0 {
			t.Errorf("pending trace lines = %+v %+v", row.Trace.Units, row.Trace.Unmatched)
		}
	})

	t.Run("pending skips earlier non-pending fix detail", func(t *testing.T) {
		raw := &ledger.OriginTrace{
			Event: 501, Item: 50, Current: true, State: ledger.TracePending,
			TracedAt: rawLater,
			Fixes: []ledger.TraceFix{
				{Commit: "a0", State: ledger.TraceUnavailable, Detail: "merge commit", TracedAt: rawTime},
				{Commit: "b1", State: ledger.TraceReady, Detail: "ready detail", TracedAt: rawTime},
				{Commit: "c2", State: ledger.TracePending, Detail: "timed out (30 seconds)", TracedAt: rawLater},
				{Commit: "d3", State: ledger.TracePending, Detail: "git failed", TracedAt: rawLater},
				{Commit: "e4", State: ledger.TraceFixUntried},
			},
			Lines: []ledger.TraceLine{{Fix: "a0", Commit: "c1", Unit: 12, Lines: 2}},
		}
		f, row := originsSingleTraceRow(t, raw, true, nil)
		if row.Trace.State != ledger.TracePending || row.Trace.Detail != "timed out (30 seconds)" {
			t.Errorf("trace state/detail = %q %q, want pending and first pending fix detail", row.Trace.State, row.Trace.Detail)
		}
		originsRequireTimePtr(t, "trace traced_at", row.Trace.TracedAt, rawLater.In(f.loc))
		if len(row.Trace.Fixes) != 5 {
			t.Fatalf("fixes = %+v, want 5", row.Trace.Fixes)
		}
		if row.Trace.Fixes[0].Detail != "merge commit" || row.Trace.Fixes[1].Detail != "ready detail" ||
			row.Trace.Fixes[2].Detail != "timed out (30 seconds)" || row.Trace.Fixes[3].Detail != "git failed" {
			t.Errorf("fixes = %+v, want earlier details preserved and pending details listed", row.Trace.Fixes)
		}
	})

	t.Run("pending with only untried fixes", func(t *testing.T) {
		raw := &ledger.OriginTrace{
			Event: 501, Item: 50, Current: true, State: ledger.TracePending,
			Fixes: []ledger.TraceFix{
				{Commit: "u1", State: ledger.TraceFixUntried},
				{Commit: "u2", State: ledger.TraceFixUntried},
			},
			Lines: []ledger.TraceLine{{Fix: "u1", Commit: "c1", Unit: 12, Lines: 2}},
		}
		f, row := originsSingleTraceRow(t, raw, true, nil)
		if row.Trace.State != ledger.TracePending || row.Trace.Detail != "not traced yet" {
			t.Errorf("trace state/detail = %q %q", row.Trace.State, row.Trace.Detail)
		}
		if row.Trace.TracedAt != nil {
			t.Errorf("trace traced_at = %v, want nil", row.Trace.TracedAt)
		}
		if len(row.Trace.Fixes) != 2 || row.Trace.Fixes[0].TracedAt != nil || row.Trace.Fixes[1].TracedAt != nil {
			t.Errorf("untried fixes = %+v", row.Trace.Fixes)
		}
		if len(row.Trace.Units) != 0 || len(row.Trace.Unmatched) != 0 {
			t.Errorf("pending trace lines = %+v %+v", row.Trace.Units, row.Trace.Unmatched)
		}
		originsRequireTime(t, "landed_at", row.LandedAt, f.local(2026, 12, 5, 10, 0))
	})

	t.Run("pending explicit detail preserved", func(t *testing.T) {
		raw := &ledger.OriginTrace{
			Event: 501, Item: 50, Current: true, State: ledger.TracePending,
			Detail:   "git failed: shallow clone",
			TracedAt: rawLater,
			Fixes:    []ledger.TraceFix{{Commit: "f1", State: ledger.TracePending, Detail: "timed out (30 seconds)", TracedAt: rawLater}},
		}
		f, row := originsSingleTraceRow(t, raw, true, nil)
		if row.Trace.Detail != "git failed: shallow clone" {
			t.Errorf("trace detail = %q, want explicit detail", row.Trace.Detail)
		}
		originsRequireTimePtr(t, "trace traced_at", row.Trace.TracedAt, rawLater.In(f.loc))
	})

	t.Run("unavailable reason", func(t *testing.T) {
		raw := &ledger.OriginTrace{
			Event: 501, Item: 50, Current: true, State: ledger.TraceUnavailable,
			Detail:   "merge commit",
			TracedAt: rawTime,
			Fixes:    []ledger.TraceFix{{Commit: "m1", State: ledger.TraceUnavailable, Detail: "merge commit", TracedAt: rawTime}},
			Lines:    []ledger.TraceLine{{Fix: "m1", Commit: "c1", Unit: 12, Lines: 4}},
		}
		f, row := originsSingleTraceRow(t, raw, true, nil)
		if row.Trace.State != ledger.TraceUnavailable || row.Trace.Detail != "merge commit" {
			t.Errorf("trace state/detail = %q %q", row.Trace.State, row.Trace.Detail)
		}
		originsRequireTimePtr(t, "trace traced_at", row.Trace.TracedAt, rawTime.In(f.loc))
		if len(row.Trace.Fixes) != 1 || row.Trace.Fixes[0].Commit != "m1" || row.Trace.Fixes[0].State != ledger.TraceUnavailable || row.Trace.Fixes[0].Detail != "merge commit" {
			t.Errorf("fixes = %+v", row.Trace.Fixes)
		}
		originsRequireTimePtr(t, "fix traced_at", row.Trace.Fixes[0].TracedAt, rawTime.In(f.loc))
		if len(row.Trace.Units) != 0 || len(row.Trace.Unmatched) != 0 {
			t.Errorf("unavailable trace lines = %+v %+v", row.Trace.Units, row.Trace.Unmatched)
		}
		if row.Status != "none" {
			t.Errorf("status = %q, want none", row.Status)
		}
	})
}

// TestOriginsMissingTraceRow checks that a selected landing without a stored trace row is pending and not traced yet.
func TestOriginsMissingTraceRow(t *testing.T) {
	_, row := originsSingleTraceRow(t, nil, false, nil)
	if row.Trace.State != ledger.TracePending || row.Trace.Detail != "not traced yet" {
		t.Errorf("trace state/detail = %q %q", row.Trace.State, row.Trace.Detail)
	}
	if row.Trace.TracedAt != nil || len(row.Trace.Fixes) != 0 || len(row.Trace.Units) != 0 || len(row.Trace.Unmatched) != 0 {
		t.Errorf("missing trace fields = %+v", row.Trace)
	}
	if row.Status != "none" {
		t.Errorf("status = %q, want none", row.Status)
	}
}

// TestOriginsComparisonStatuses checks the five comparison conclusions, common sorting, and unmatched exclusion.
func TestOriginsComparisonStatuses(t *testing.T) {
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	selected := []ledger.ItemID{10, 11, 12, 13, 14, 15, 16}
	for _, id := range selected {
		f.ledger.items[id] = originsUnitItem(id, 1, int(id), "Bug fix", ledger.EventLanded)
		f.external.facts.Issues = append(f.external.facts.Issues,
			originsIssue(int(id), "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0)))
	}
	for _, id := range []ledger.ItemID{20, 21, 22, 23, 24} {
		f.ledger.items[id] = originsUnitItem(id, 1, int(id), "Writer", ledger.EventLanded)
	}
	at := f.local(2026, 12, 5, 10, 0)
	for i, id := range selected {
		f.ledger.eventsSinceRecords = append(f.ledger.eventsSinceRecords,
			originsLanding(ledger.EventID(100+i), id, 2, at.Add(time.Duration(i)*time.Minute)))
	}
	ready := func(event ledger.EventID, unit ledger.ItemID, lines ...ledger.TraceLine) []ledger.OriginTrace {
		return []ledger.OriginTrace{{
			Event: event, Item: unit, Current: true, State: ledger.TraceReady, TracedAt: at, Lines: lines,
		}}
	}
	unmatched := ledger.TraceLine{Fix: "f1", Commit: "c1", Unit: 0, Lines: 2}
	f.ledger.tracesMap[10] = ready(100, 10, unmatched)
	f.ledger.originsMap[11] = ledger.DefectOrigin{Item: 11, Items: []ledger.ItemID{20}, At: at}
	f.ledger.tracesMap[11] = ready(101, 11, unmatched)
	f.ledger.tracesMap[12] = ready(102, 12, ledger.TraceLine{Fix: "f1", Commit: "c2", Unit: 21, Lines: 3})
	f.ledger.originsMap[13] = ledger.DefectOrigin{Item: 13, Unknown: "logs incomplete", At: at}
	f.ledger.tracesMap[13] = ready(103, 13, ledger.TraceLine{Fix: "f1", Commit: "c3", Unit: 21, Lines: 3})
	f.ledger.originsMap[14] = ledger.DefectOrigin{Item: 14, Items: []ledger.ItemID{22, 21}, At: at}
	f.ledger.tracesMap[14] = ready(104, 14,
		ledger.TraceLine{Fix: "f1", Commit: "c4", Unit: 23, Lines: 1},
		ledger.TraceLine{Fix: "f1", Commit: "c5", Unit: 21, Lines: 2})
	f.ledger.originsMap[15] = ledger.DefectOrigin{Item: 15, Items: []ledger.ItemID{22}, At: at}
	f.ledger.tracesMap[15] = ready(105, 15, ledger.TraceLine{Fix: "f1", Commit: "c6", Unit: 23, Lines: 4})
	f.ledger.originsMap[16] = ledger.DefectOrigin{Item: 16, Items: []ledger.ItemID{24, 22}, At: at}
	f.ledger.tracesMap[16] = ready(106, 16,
		ledger.TraceLine{Fix: "f1", Commit: "c7", Unit: 22, Lines: 2},
		ledger.TraceLine{Fix: "f1", Commit: "c8", Unit: 24, Lines: 3})

	report, err := f.run()
	if err != nil {
		t.Fatalf("computeOrigins: %v", err)
	}
	originsRequireRowIDs(t, "comparison", report.Units, 10, 11, 12, 13, 14, 15, 16)
	wantStatus := map[ledger.ItemID]string{
		10: "none",
		11: "recorded-only",
		12: "traced-only",
		13: "traced-only",
		14: "agree",
		15: "conflict",
		16: "agree",
	}
	for _, row := range report.Units {
		if row.Status != wantStatus[row.Item.ID] {
			t.Errorf("unit %d status = %q, want %q", row.Item.ID, row.Status, wantStatus[row.Item.ID])
		}
	}
	if report.Units[0].Common == nil || len(report.Units[0].Common) != 0 {
		t.Errorf("unit 10 common = %#v, want non-nil empty", report.Units[0].Common)
	}
	if len(report.Units[1].Trace.Units) != 0 || len(report.Units[1].Trace.Unmatched) != 1 {
		t.Errorf("unit 11 trace = %+v, want unmatched only", report.Units[1].Trace)
	}
	if len(report.Units[0].Trace.Units) != 0 || len(report.Units[0].Trace.Unmatched) != 1 {
		t.Errorf("unit 10 trace = %+v, want unmatched only", report.Units[0].Trace)
	}
	originsRequireViewIDs(t, "unit 14 common", report.Units[4].Common, 21)
	originsRequireViewIDs(t, "unit 16 common", report.Units[6].Common, 22, 24)
	if len(report.Units[5].Common) != 0 {
		t.Errorf("unit 15 common = %+v, want empty", report.Units[5].Common)
	}
	if report.Units[5].Dismissal == nil || report.Units[5].Dismissal.Dismissed {
		t.Errorf("unit 15 dismissal = %+v, want not dismissed", report.Units[5].Dismissal)
	}
	if report.Units[4].Dismissal != nil || report.Units[6].Dismissal != nil {
		t.Errorf("agree rows dismissal = %+v %+v, want nil", report.Units[4].Dismissal, report.Units[6].Dismissal)
	}
}

// TestOriginsLocalTimeConversion checks that UTC ledger times are converted to the local time zone.
func TestOriginsLocalTimeConversion(t *testing.T) {
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	f.ledger.items[75] = originsUnitItem(75, 1, 65, "Fix header", ledger.EventLanded)
	f.ledger.items[18] = originsUnitItem(18, 1, 47, "Header tweak", ledger.EventLanded)
	f.ledger.items[12] = originsUnitItem(12, 1, 41, "Import rounding", ledger.EventLanded)
	issueUTC := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	f.external.facts.Issues = []external.Issue{originsIssue(65, "Bug", "Fix header", issueUTC)}
	landingUTC := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	traceUTC := time.Date(2026, 12, 5, 1, 30, 0, 0, time.UTC)
	dismissedUTC := time.Date(2026, 12, 5, 4, 30, 0, 0, time.UTC)
	origin := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: landingUTC.Add(-time.Hour)}
	trace := ledger.OriginTrace{
		Event: 751, Item: 75, Current: true, State: ledger.TraceReady, TracedAt: traceUTC,
		Fixes: []ledger.TraceFix{{Commit: "1d0", State: ledger.TraceReady, TracedAt: traceUTC}},
		Lines: []ledger.TraceLine{{Fix: "1d0", Commit: "77e", Unit: 12, Lines: 6}},
	}
	f.ledger.eventsSinceRecords = []ledger.EventRecord{originsLanding(751, 75, 2, landingUTC)}
	f.ledger.originsMap[75] = origin
	f.ledger.tracesMap[75] = []ledger.OriginTrace{trace}
	f.reconcile.conflicts[75] = reconcile.OriginConflict{
		Anomaly: 1, DismissedAt: dismissedUTC, Reason: "formatting-only commit",
		DismissedBasis: reconcile.OriginBasis(origin, trace),
	}
	report, err := f.run()
	if err != nil {
		t.Fatalf("computeOrigins: %v", err)
	}
	if len(report.Units) != 1 {
		t.Fatalf("units = %+v, want 1", report.Units)
	}
	row := report.Units[0]
	if row.Status != "conflict" || row.Dismissal == nil || !row.Dismissal.Dismissed {
		t.Fatalf("row = %+v, want dismissed conflict", row)
	}
	originsRequireTime(t, "landed_at", row.LandedAt, landingUTC.In(f.loc))
	originsRequireTime(t, "issue.created_at", row.Issue.CreatedAt, issueUTC.In(f.loc))
	originsRequireTimePtr(t, "trace.traced_at", row.Trace.TracedAt, traceUTC.In(f.loc))
	originsRequireTimePtr(t, "fix.traced_at", row.Trace.Fixes[0].TracedAt, traceUTC.In(f.loc))
	originsRequireTimePtr(t, "dismissed_at", row.Dismissal.At, dismissedUTC.In(f.loc))
}

func newOriginsConflictFixture(t *testing.T, current bool) (*originsFixture, ledger.DefectOrigin, ledger.OriginTrace) {
	t.Helper()
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	f.ledger.items[75] = originsUnitItem(75, 1, 65, "Fix header", ledger.EventLanded)
	f.ledger.items[18] = originsUnitItem(18, 1, 47, "Header tweak", ledger.EventLanded)
	f.ledger.items[12] = originsUnitItem(12, 1, 41, "Import rounding", ledger.EventLanded)
	f.external.facts.Issues = []external.Issue{originsIssue(65, "Bug", "Fix header", f.local(2026, 11, 1, 0, 0))}
	at := f.local(2026, 12, 5, 16, 0)
	origin := ledger.DefectOrigin{Item: 75, Items: []ledger.ItemID{18}, At: at.Add(-time.Hour)}
	trace := ledger.OriginTrace{
		Event: 751, Item: 75, Current: current, State: ledger.TraceReady, TracedAt: at.Add(-30 * time.Minute),
		Fixes: []ledger.TraceFix{{Commit: "1d0", State: ledger.TraceReady, TracedAt: at.Add(-30 * time.Minute)}},
		Lines: []ledger.TraceLine{{Fix: "1d0", Commit: "77e", Unit: 12, Lines: 6}},
	}
	f.ledger.eventsSinceRecords = []ledger.EventRecord{originsLanding(751, 75, 2, at)}
	f.ledger.originsMap[75] = origin
	f.ledger.tracesMap[75] = []ledger.OriginTrace{trace}
	return f, origin, trace
}

// TestDismissalRules checks dismissal matching, basis and current-trace conditions, and non-conflict rows.
func TestDismissalRules(t *testing.T) {
	t.Run("dismissed when basis matches current conflict", func(t *testing.T) {
		f, origin, trace := newOriginsConflictFixture(t, true)
		dismissedAt := f.local(2026, 12, 5, 16, 30)
		f.reconcile.conflicts[75] = reconcile.OriginConflict{
			Anomaly:        1,
			DismissedAt:    dismissedAt,
			Reason:         "formatting-only commit",
			DismissedBasis: reconcile.OriginBasis(origin, trace),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		row := report.Units[0]
		if row.Status != "conflict" || row.Dismissal == nil || !row.Dismissal.Dismissed {
			t.Fatalf("row = %+v, want dismissed conflict", row)
		}
		originsRequireStringPtr(t, "reason", row.Dismissal.Reason, "formatting-only commit")
		originsRequireTimePtr(t, "dismissed_at", row.Dismissal.At, dismissedAt)
		if !reflect.DeepEqual(f.reconcile.calls, [][]ledger.ItemID{{75}}) {
			t.Errorf("OriginConflicts calls = %v, want [[75]]", f.reconcile.calls)
		}
	})

	t.Run("not dismissed when basis differs", func(t *testing.T) {
		f, origin, trace := newOriginsConflictFixture(t, true)
		dismissedAt := f.local(2026, 12, 5, 16, 30)
		oldBasis := reconcile.OriginBasis(origin, trace)
		changed := origin
		changed.At = origin.At.Add(time.Minute)
		f.ledger.originsMap[75] = changed
		f.reconcile.conflicts[75] = reconcile.OriginConflict{
			Anomaly:        1,
			DismissedAt:    dismissedAt,
			Reason:         "formatting-only commit",
			DismissedBasis: oldBasis,
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		row := report.Units[0]
		if row.Status != "conflict" || row.Dismissal == nil || row.Dismissal.Dismissed || row.Dismissal.Reason != nil || row.Dismissal.At != nil {
			t.Errorf("row = %+v, want conflict not dismissed with null reason and time", row)
		}
	})

	t.Run("not dismissed when trace changed since dismissal", func(t *testing.T) {
		f, origin, trace := newOriginsConflictFixture(t, true)
		dismissedAt := f.local(2026, 12, 5, 16, 30)
		oldTrace := trace
		oldTrace.TracedAt = oldTrace.TracedAt.Add(-time.Hour)
		f.reconcile.conflicts[75] = reconcile.OriginConflict{
			Anomaly:        1,
			DismissedAt:    dismissedAt,
			Reason:         "formatting-only commit",
			DismissedBasis: reconcile.OriginBasis(origin, oldTrace),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		row := report.Units[0]
		if row.Status != "conflict" || row.Dismissal == nil || row.Dismissal.Dismissed || row.Dismissal.Reason != nil || row.Dismissal.At != nil {
			t.Errorf("row = %+v, want conflict not dismissed with null reason and time", row)
		}
	})

	t.Run("not dismissed when anomaly missing", func(t *testing.T) {
		f, _, _ := newOriginsConflictFixture(t, true)
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		row := report.Units[0]
		if row.Status != "conflict" || row.Dismissal == nil || row.Dismissal.Dismissed || row.Dismissal.Reason != nil || row.Dismissal.At != nil {
			t.Errorf("row = %+v, want conflict not dismissed", row)
		}
		if !reflect.DeepEqual(f.reconcile.calls, [][]ledger.ItemID{{75}}) {
			t.Errorf("OriginConflicts calls = %v, want [[75]]", f.reconcile.calls)
		}
	})

	t.Run("not dismissed when dismissal time is zero", func(t *testing.T) {
		f, origin, trace := newOriginsConflictFixture(t, true)
		f.reconcile.conflicts[75] = reconcile.OriginConflict{
			Anomaly:        1,
			Reason:         "unused reason",
			DismissedBasis: reconcile.OriginBasis(origin, trace),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		row := report.Units[0]
		if row.Dismissal == nil || row.Dismissal.Dismissed || row.Dismissal.Reason != nil || row.Dismissal.At != nil {
			t.Errorf("row dismissal = %+v, want not dismissed", row.Dismissal)
		}
	})

	t.Run("not dismissed when listed trace is not current", func(t *testing.T) {
		f, origin, trace := newOriginsConflictFixture(t, false)
		dismissedAt := f.local(2026, 12, 5, 16, 30)
		f.reconcile.conflicts[75] = reconcile.OriginConflict{
			Anomaly:        1,
			DismissedAt:    dismissedAt,
			Reason:         "formatting-only commit",
			DismissedBasis: reconcile.OriginBasis(origin, trace),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		row := report.Units[0]
		if row.Status != "conflict" || row.Dismissal == nil || row.Dismissal.Dismissed || row.Dismissal.Reason != nil || row.Dismissal.At != nil {
			t.Errorf("row = %+v, want conflict not dismissed", row)
		}
		if len(f.reconcile.calls) != 0 {
			t.Errorf("OriginConflicts calls = %v, want none for non-current trace", f.reconcile.calls)
		}
	})

	t.Run("non-conflict has no dismissal field", func(t *testing.T) {
		f, origin, _ := newOriginsConflictFixture(t, true)
		origin.Items = []ledger.ItemID{12}
		f.ledger.originsMap[75] = origin
		trace := f.ledger.tracesMap[75][0]
		f.reconcile.conflicts[75] = reconcile.OriginConflict{
			Anomaly:        1,
			DismissedAt:    f.local(2026, 12, 5, 16, 30),
			Reason:         "unused reason",
			DismissedBasis: reconcile.OriginBasis(origin, trace),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		row := report.Units[0]
		if row.Status != "agree" {
			t.Fatalf("status = %q, want agree", row.Status)
		}
		if row.Dismissal != nil {
			t.Errorf("dismissal = %+v, want nil for non-conflict", row.Dismissal)
		}
		if len(f.reconcile.calls) != 0 {
			t.Errorf("OriginConflicts calls = %v, want none for non-conflict", f.reconcile.calls)
		}
	})
}

func newOriginsErrorFixture(t *testing.T) (*originsFixture, error, error, error) {
	t.Helper()
	f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
	f.external.projects[2] = external.Project{ID: 2, Name: "example/lib", Target: "main"}
	f.ledger.items[70] = originsUnitItem(70, 1, 60, "Bug fix", ledger.EventLanded)
	f.ledger.items[8] = originsUnitItem(8, 2, 8, "Origin writer", ledger.EventCompleted)
	f.ledger.items[12] = originsUnitItem(12, 1, 12, "Trace writer", ledger.EventLanded)
	f.external.facts.Issues = []external.Issue{originsIssue(60, "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0))}
	at := f.local(2026, 12, 5, 10, 0)
	trace := ledger.OriginTrace{
		Event: 701, Item: 70, Current: true, State: ledger.TraceReady, TracedAt: at,
		Fixes: []ledger.TraceFix{{Commit: "f1", State: ledger.TraceReady, TracedAt: at}},
		Lines: []ledger.TraceLine{{Fix: "f1", Commit: "c1", Unit: 12, Lines: 5}},
	}
	f.ledger.eventsSinceRecords = []ledger.EventRecord{originsLanding(701, 70, 2, at)}
	f.ledger.originsMap[70] = ledger.DefectOrigin{Item: 70, Items: []ledger.ItemID{8}, At: at}
	f.ledger.tracesMap[70] = []ledger.OriginTrace{trace}
	return f, errors.New("events since failed"), errors.New("origins from failed"), errors.New("get many failed")
}

// TestOriginsReadErrors checks that every read failure is returned without partial results.
func TestOriginsReadErrors(t *testing.T) {
	t.Run("events since", func(t *testing.T) {
		f, errEvents, _, _ := newOriginsErrorFixture(t)
		f.ledger.eventsSinceErr = errEvents
		report, err := f.run()
		if !errors.Is(err, errEvents) {
			t.Fatalf("error = %v, want %v", err, errEvents)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("origins from", func(t *testing.T) {
		f, _, errOriginsFrom, _ := newOriginsErrorFixture(t)
		f.ledger.originsFromErr = errOriginsFrom
		report, err := f.run()
		if !errors.Is(err, errOriginsFrom) {
			t.Fatalf("error = %v, want %v", err, errOriginsFrom)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("first get many", func(t *testing.T) {
		f, _, _, errGetMany := newOriginsErrorFixture(t)
		f.ledger.getManyErr = errGetMany
		f.ledger.getManyErrCall = 1
		report, err := f.run()
		if !errors.Is(err, errGetMany) {
			t.Fatalf("error = %v, want %v", err, errGetMany)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("facts", func(t *testing.T) {
		f, _, _, _ := newOriginsErrorFixture(t)
		errFacts := errors.New("facts failed")
		f.external.factsErr = errFacts
		report, err := f.run()
		if !errors.Is(err, errFacts) {
			t.Fatalf("error = %v, want %v", err, errFacts)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("origins", func(t *testing.T) {
		f, _, _, _ := newOriginsErrorFixture(t)
		errOrigins := errors.New("origins failed")
		f.ledger.originsErr = errOrigins
		report, err := f.run()
		if !errors.Is(err, errOrigins) {
			t.Fatalf("error = %v, want %v", err, errOrigins)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("traces", func(t *testing.T) {
		f, _, _, _ := newOriginsErrorFixture(t)
		errTraces := errors.New("traces failed")
		f.ledger.tracesErr = errTraces
		report, err := f.run()
		if !errors.Is(err, errTraces) {
			t.Fatalf("error = %v, want %v", err, errTraces)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("second get many", func(t *testing.T) {
		f, _, _, errGetMany := newOriginsErrorFixture(t)
		f.ledger.getManyErr = errGetMany
		f.ledger.getManyErrCall = 2
		report, err := f.run()
		if !errors.Is(err, errGetMany) {
			t.Fatalf("error = %v, want %v", err, errGetMany)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("external get", func(t *testing.T) {
		f, _, _, _ := newOriginsErrorFixture(t)
		errGet := errors.New("get project failed")
		f.external.getErr = errGet
		report, err := f.run()
		if !errors.Is(err, errGet) {
			t.Fatalf("error = %v, want %v", err, errGet)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})

	t.Run("origin conflicts", func(t *testing.T) {
		f, _, _, _ := newOriginsErrorFixture(t)
		errConflicts := errors.New("origin conflicts failed")
		f.reconcile.err = errConflicts
		report, err := f.run()
		if !errors.Is(err, errConflicts) {
			t.Fatalf("error = %v, want %v", err, errConflicts)
		}
		if len(report.Units) != 0 {
			t.Errorf("partial units = %+v", report.Units)
		}
	})
}

// TestOriginsOrderingAndEmpty checks empty report output and ordering by landing time then item ID.
func TestOriginsOrderingAndEmpty(t *testing.T) {
	t.Run("empty report", func(t *testing.T) {
		f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		if report.Project != "example/app" || report.From != "2026-12-01" || report.To != "2026-12-07" {
			t.Errorf("header = %+v", report)
		}
		if report.Units == nil || len(report.Units) != 0 {
			t.Errorf("units = %#v, want non-nil empty", report.Units)
		}
		data, err := json.Marshal(report)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if !strings.Contains(string(data), `"units":[]`) {
			t.Errorf("JSON = %s, want empty units array", data)
		}
		if len(f.external.calls) != 0 || len(f.reconcile.calls) != 0 || len(f.ledger.getManyCalls) != 0 || len(f.ledger.originsCalls) != 0 || len(f.ledger.tracesCalls) != 0 {
			t.Errorf("unexpected reads on empty report: ledger %v external %v reconcile %v",
				f.ledger.getManyCalls, f.external.calls, f.reconcile.calls)
		}
		if len(f.ledger.eventsSinceCalls) != 1 || f.ledger.originsFromCalls != 1 {
			t.Errorf("EventsSince calls = %d OriginsFrom calls = %d, want 1 each", len(f.ledger.eventsSinceCalls), f.ledger.originsFromCalls)
		}
	})

	t.Run("order by landing time then item id", func(t *testing.T) {
		f := newOriginsFixture(t, "2026-12-01", "2026-12-07")
		ids := []ledger.ItemID{9, 8, 20}
		for _, id := range ids {
			f.ledger.items[id] = originsUnitItem(id, 1, int(id), "Bug fix", ledger.EventLanded)
			f.external.facts.Issues = append(f.external.facts.Issues,
				originsIssue(int(id), "Bug", "Bug fix", f.local(2026, 11, 1, 0, 0)))
		}
		early := f.local(2026, 12, 3, 10, 0)
		same := f.local(2026, 12, 5, 10, 0)
		f.ledger.eventsSinceRecords = []ledger.EventRecord{
			originsLanding(901, 9, 2, same),
			originsLanding(801, 8, 2, same),
			originsLanding(201, 20, 2, early),
		}
		report, err := f.run()
		if err != nil {
			t.Fatalf("computeOrigins: %v", err)
		}
		originsRequireRowIDs(t, "ordering", report.Units, 20, 8, 9)
	})
}

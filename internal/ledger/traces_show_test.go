package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/dbtx"
	"github.com/wangzw/devflow/internal/external"
)

type traceShowFixWire struct {
	Commit   string     `json:"commit"`
	State    string     `json:"state"`
	Detail   string     `json:"detail"`
	TracedAt *time.Time `json:"traced_at"`
}

type traceShowLineWire struct {
	Fix    string `json:"fix"`
	Commit string `json:"commit"`
	Lines  int    `json:"lines"`
}

type traceShowUnitWire struct {
	Item    ledgerItem          `json:"item"`
	Lines   int                 `json:"lines"`
	Commits []traceShowLineWire `json:"commits"`
}

type traceShowWire struct {
	Event     int64               `json:"event"`
	Current   bool                `json:"current"`
	State     string              `json:"state"`
	Detail    string              `json:"detail"`
	TracedAt  *time.Time          `json:"traced_at"`
	Fixes     []traceShowFixWire  `json:"fixes"`
	Units     []traceShowUnitWire `json:"units"`
	Unmatched []traceShowLineWire `json:"unmatched"`
}

type traceShowFixSeed struct {
	Commit   string
	State    string
	Detail   string
	Timeouts int
	TracedAt *time.Time
}

type traceShowLineSeed struct {
	Fix    string
	Commit string
	Origin *ItemID
	Lines  int
}

func traceShowFacts(e *showEnv, issues ...external.Issue) {
	e.f.external.FactsFn = func(_ *gorm.DB, id external.ProjectID) (external.Facts, error) {
		if id != e.app {
			return external.Facts{}, nil
		}
		return external.Facts{Issues: issues}, nil
	}
}

func traceShowSeed(
	t *testing.T,
	e *showEnv,
	event EventID,
	item ItemID,
	state, detail string,
	tracedAt *time.Time,
	fixes []traceShowFixSeed,
	lines []traceShowLineSeed,
) {
	t.Helper()
	err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		if err := deleteOriginTrace(tx, event); err != nil {
			return err
		}
		trace := originTraceRow{EventID: event, ItemID: item, State: state, Detail: detail, TracedAt: tracedAt}
		if err := tx.Create(&trace).Error; err != nil {
			return err
		}
		for _, fix := range fixes {
			row := originTraceFixRow{
				EventID: event, FixCommit: fix.Commit, State: fix.State,
				Detail: fix.Detail, Timeouts: fix.Timeouts, TracedAt: fix.TracedAt,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		for _, line := range lines {
			row := originTraceLineRow{
				EventID: event, FixCommit: line.Fix, Commit: line.Commit,
				OriginItemID: line.Origin, Lines: line.Lines,
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seeding origin trace for event %d: %v", event, err)
	}
}

func traceShowSetOriginsFrom(t *testing.T, e *showEnv, value ItemID) {
	t.Helper()
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return tx.Model(&positionRow{}).Where("name = ?", originsFromPosition).
			Update("seq", int64(value)).Error
	}); err != nil {
		t.Fatalf("updating origins-from to %d: %v", value, err)
	}
}

func traceShowLanding(t *testing.T, e *showEnv, item ItemID, commit string, before EventID) EventID {
	t.Helper()
	return e.event("engineer-1", newEvent{
		Item: item, Event: EventLanded, Commit: commit, Reason: "landing " + commit, Before: before,
	})
}

func traceShowDeleteLanding(t *testing.T, e *showEnv, event EventID) {
	t.Helper()
	e.deleteEvent(event, "engineer-1", "recorded by mistake")
	if err := dbtx.Write(t.Context(), e.f.db, func(tx *gorm.DB) error {
		return deleteOriginTrace(tx, event)
	}); err != nil {
		t.Fatalf("deleting origin trace for event %d: %v", event, err)
	}
}

func traceShowRead(
	t *testing.T,
	e *showEnv,
	as string,
	id ItemID,
) ([]traceShowWire, []json.RawMessage, string) {
	t.Helper()
	raw := e.rawOK(as, map[string]string{"item": strconv.Itoa(int(id))})
	obj := showObject(t, raw)
	tracesRaw, ok := obj["origin_traces"]
	if !ok {
		t.Fatalf("item %d response has no origin_traces: %s", id, raw)
	}
	rawArray := showArray(t, tracesRaw)
	var traces []traceShowWire
	if err := json.Unmarshal(tracesRaw, &traces); err != nil {
		t.Fatalf("decoding origin_traces %s: %v", tracesRaw, err)
	}
	return traces, rawArray, string(tracesRaw)
}

func traceShowTraceByEvent(t *testing.T, traces []traceShowWire, event EventID) traceShowWire {
	t.Helper()
	for _, trace := range traces {
		if trace.Event == int64(event) {
			return trace
		}
	}
	t.Fatalf("origin_traces %+v lack event %d", traces, event)
	return traceShowWire{}
}

func traceShowAssertObject(t *testing.T, label string, raw json.RawMessage, want ...string) map[string]json.RawMessage {
	t.Helper()
	showAssertKeys(t, label, raw, want...)
	return showObject(t, raw)
}

func traceShowAssertLocalTime(t *testing.T, label string, got *time.Time, want *time.Time) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Errorf("%s = %s, want null", label, got.Format(time.RFC3339Nano))
		}
		return
	}
	if got == nil {
		t.Errorf("%s = null, want %s", label, want.Format(time.RFC3339Nano))
		return
	}
	if !got.Equal(*want) {
		t.Errorf("%s = %s, want instant %s", label, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		return
	}
	_, gotOffset := got.Zone()
	_, localOffset := want.In(time.Local).Zone()
	if gotOffset != localOffset {
		t.Errorf("%s = %s has offset %d, want local offset %d",
			label, got.Format(time.RFC3339Nano), gotOffset, localOffset)
	}
}

func traceShowRenameSession(t *testing.T, e *showEnv, oldName, newName string) {
	t.Helper()
	e.f.sessions.mu.Lock()
	defer e.f.sessions.mu.Unlock()
	current, ok := e.f.sessions.byName[oldName]
	if !ok {
		t.Fatalf("session %q is not registered", oldName)
	}
	delete(e.f.sessions.byName, oldName)
	current.Name = newName
	e.f.sessions.byID[current.ID] = current
	e.f.sessions.byName[newName] = current
}

// TestTraceShowAcceptanceExample checks REQ-ledger-097: a unit returns its
// introduced_by, one modification history entry and two landing traces with
// their full evidence.
func TestTraceShowAcceptanceExample(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	traceShowFacts(e, external.Issue{Number: 70, Type: "Bug"})
	unit12 := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unit 12", "issue": 12,
	})[0]
	unit15 := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unit 15", "issue": 15,
	})[0]
	unit70 := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unit 70", "issue": 70,
		"introduced_by": map[string]any{"items": []string{"#12"}},
	})[0]
	createAt := e.f.clock.Now()
	e.f.clock.Advance(time.Hour)
	if res := e.f.call(t, "architect", "update", map[string]any{
		"item":          strconv.Itoa(int(unit70)),
		"introduced_by": map[string]any{"items": []string{"#15"}},
	}); res.Status != 200 {
		t.Fatalf("update introduced_by status = %d, body = %s", res.Status, res.Body)
	}
	updateAt := e.f.clock.Now()

	e.f.clock.Advance(10 * time.Minute)
	landing1At := e.f.clock.Now()
	landing1 := e.event("engineer-1", newEvent{
		Item: unit70, Event: EventLanded, Commit: "fix1", Reason: "first landing",
	})
	e.f.clock.Advance(10 * time.Minute)
	landing2At := e.f.clock.Now()
	landing2 := e.event("engineer-1", newEvent{
		Item: unit70, Event: EventLanded, Commit: "fix2", Reason: "second landing",
	})

	traceShowSeed(t, e, landing1, unit70, TracePending, traceDetailNotTraced, nil,
		[]traceShowFixSeed{{Commit: "fix1", State: TraceFixUntried}}, nil)
	traceShowSeed(t, e, landing2, unit70, TraceReady, "", &landing2At,
		[]traceShowFixSeed{
			{Commit: "fix3", State: TraceUnavailable, Detail: "merge commit", TracedAt: &landing2At},
			{Commit: "fix1", State: TraceReady, TracedAt: &landing1At},
			{Commit: "fix2", State: TraceReady, TracedAt: &landing2At},
		},
		[]traceShowLineSeed{
			{Fix: "fix2", Commit: "cNone", Origin: nil, Lines: 2},
			{Fix: "fix1", Commit: "cSelf", Origin: showItemPtr(unit70), Lines: 3},
			{Fix: "fix2", Commit: "c15b", Origin: showItemPtr(unit15), Lines: 4},
			{Fix: "fix1", Commit: "c15", Origin: showItemPtr(unit15), Lines: 5},
		})

	raw := e.rawOK("engineer-2", map[string]string{"item": strconv.Itoa(int(unit70))})
	obj := showObject(t, raw)
	ibsRequireIntroducedBy(t, "unit 70 introduced_by", obj["introduced_by"], ibsTestIntroducedBy{
		Items: []ledgerItem{{
			ID: int64(unit15), Kind: KindUnit, Title: "Unit 15",
			Issue: createString("example/app#15"), Status: EventCreated.Label(),
		}},
		Unknown: "",
		At:      updateAt,
		By:      "architect",
		History: []ibsTestEntry{{
			Items: []ledgerItem{{
				ID: int64(unit12), Kind: KindUnit, Title: "Unit 12",
				Issue: createString("example/app#12"), Status: EventCreated.Label(),
			}},
			Unknown: "",
			At:      createAt,
			By:      "architect",
		}},
	})

	tracesRaw := obj["origin_traces"]
	rawTraces := showArray(t, tracesRaw)
	if len(rawTraces) != 2 {
		t.Fatalf("origin_traces = %s, want 2 traces", tracesRaw)
	}
	var traces []traceShowWire
	if err := json.Unmarshal(tracesRaw, &traces); err != nil {
		t.Fatalf("decoding origin_traces: %v", err)
	}
	if len(traces) != 2 || traces[0].Event != int64(landing1) || traces[1].Event != int64(landing2) {
		t.Fatalf("origin_traces events = %+v, want %d then %d", traces, landing1, landing2)
	}
	first := traceShowAssertObject(t, "first trace", rawTraces[0],
		"event", "current", "state", "detail", "traced_at", "fixes", "units", "unmatched")
	traceShowAssertObject(t, "second trace", rawTraces[1],
		"event", "current", "state", "detail", "traced_at", "fixes", "units", "unmatched")
	if traces[0].Current || !traces[1].Current {
		t.Errorf("origin_traces current = %v/%v, want false/true", traces[0].Current, traces[1].Current)
	}
	if traces[0].State != TracePending || traces[0].Detail != traceDetailNotTraced {
		t.Errorf("first trace state/detail = %q/%q, want pending/%q", traces[0].State, traces[0].Detail, traceDetailNotTraced)
	}
	if traces[0].TracedAt != nil {
		t.Errorf("first trace traced_at = %v, want null", traces[0].TracedAt)
	}
	showAssertNull(t, "first trace traced_at raw", first["traced_at"])
	showAssertEmptyArray(t, "first trace units", first["units"])
	showAssertEmptyArray(t, "first trace unmatched", first["unmatched"])
	firstFixes := showArray(t, first["fixes"])
	if len(firstFixes) != 1 {
		t.Fatalf("first trace fixes = %s, want 1 untried fix", first["fixes"])
	}
	firstFix := traceShowAssertObject(t, "first fix", firstFixes[0], "commit", "state", "detail", "traced_at")
	showAssertNull(t, "first fix traced_at", firstFix["traced_at"])
	if traces[0].Fixes[0].Commit != "fix1" || traces[0].Fixes[0].State != TraceFixUntried ||
		traces[0].Fixes[0].Detail != "" || traces[0].Fixes[0].TracedAt != nil {
		t.Errorf("first trace fix = %+v, want untried fix1", traces[0].Fixes[0])
	}

	secondRaw := rawTraces[1]
	if traces[1].State != TraceReady || traces[1].Detail != "" || traces[1].Event != int64(landing2) {
		t.Errorf("second trace = %+v, want ready state without detail", traces[1])
	}
	traceShowAssertLocalTime(t, "second trace traced_at", traces[1].TracedAt, &landing2At)
	if len(traces[1].Fixes) != 3 {
		t.Fatalf("second trace fixes = %+v, want 3", traces[1].Fixes)
	}
	rawFixes := showArray(t, showObject(t, secondRaw)["fixes"])
	wantFixes := []traceShowFixWire{
		{Commit: "fix1", State: TraceReady, TracedAt: &landing1At},
		{Commit: "fix2", State: TraceReady, TracedAt: &landing2At},
		{Commit: "fix3", State: TraceUnavailable, Detail: "merge commit", TracedAt: &landing2At},
	}
	for i, want := range wantFixes {
		traceShowAssertObject(t, "second fix", rawFixes[i], "commit", "state", "detail", "traced_at")
		got := traces[1].Fixes[i]
		if got.Commit != want.Commit || got.State != want.State || got.Detail != want.Detail {
			t.Errorf("second fix %d = %+v, want %+v", i, got, want)
		}
		traceShowAssertLocalTime(t, "second fix "+want.Commit+" traced_at", got.TracedAt, want.TracedAt)
	}

	if len(traces[1].Units) != 1 {
		t.Fatalf("second trace units = %+v, want 1 unit", traces[1].Units)
	}
	rawUnits := showArray(t, showObject(t, secondRaw)["units"])
	unitObj := traceShowAssertObject(t, "second unit", rawUnits[0], "item", "lines", "commits")
	itemObj := traceShowAssertObject(t, "second unit item", unitObj["item"], "id", "kind", "title", "issue", "status")
	if string(itemObj["issue"]) != `"example/app#15"` {
		t.Errorf("second unit item issue = %s, want example/app#15", itemObj["issue"])
	}
	unit := traces[1].Units[0]
	if unit.Item.ID != int64(unit15) || unit.Item.Kind != KindUnit || unit.Item.Title != "Unit 15" ||
		unit.Item.Issue == nil || *unit.Item.Issue != "example/app#15" || unit.Item.Status != EventCreated.Label() {
		t.Errorf("second unit item = %+v, want unit %d", unit.Item, unit15)
	}
	if unit.Lines != 9 {
		t.Errorf("second unit lines = %d, want 9", unit.Lines)
	}
	wantCommits := []traceShowLineWire{
		{Fix: "fix1", Commit: "c15", Lines: 5},
		{Fix: "fix2", Commit: "c15b", Lines: 4},
	}
	if len(unit.Commits) != len(wantCommits) {
		t.Fatalf("second unit commits = %+v, want %+v", unit.Commits, wantCommits)
	}
	rawCommits := showArray(t, unitObj["commits"])
	for i, want := range wantCommits {
		traceShowAssertObject(t, "second unit commit", rawCommits[i], "fix", "commit", "lines")
		if unit.Commits[i] != want {
			t.Errorf("second unit commit %d = %+v, want %+v", i, unit.Commits[i], want)
		}
	}
	rawUnmatched := showArray(t, showObject(t, secondRaw)["unmatched"])
	if len(rawUnmatched) != 1 {
		t.Fatalf("second trace unmatched = %s, want 1", showObject(t, secondRaw)["unmatched"])
	}
	traceShowAssertObject(t, "second unmatched", rawUnmatched[0], "fix", "commit", "lines")
	if traces[1].Unmatched[0] != (traceShowLineWire{Fix: "fix2", Commit: "cNone", Lines: 2}) {
		t.Errorf("second trace unmatched = %+v, want fix2 cNone 2", traces[1].Unmatched)
	}
	if strings.Contains(string(tracesRaw), "cSelf") {
		t.Errorf("origin_traces includes self lines: %s", tracesRaw)
	}
}

// TestTraceShowEligibility checks only units after OriginsFrom whose snapshot
// issue type is Bug list traces, while tasks, work items and project queries
// keep their key sets.
func TestTraceShowEligibility(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	traceShowFacts(e,
		external.Issue{Number: 60, Type: "Bug"},
		external.Issue{Number: 70, Type: "Bug"},
		external.Issue{Number: 71, Type: "Task"},
		external.Issue{Number: 74, Type: "bug"},
		external.Issue{Number: 75, Type: "Bug"},
	)
	preUpgrade := e.create("architect", "", map[string]any{
		"kind": "unit", "title": "Unit 60", "issue": 60,
	})[0]
	traceShowSetOriginsFrom(t, e, preUpgrade)

	bugUnit := e.create("architect", "", map[string]any{"kind": "unit", "title": "Bug 70", "issue": 70})[0]
	taskUnit := e.create("architect", "", map[string]any{"kind": "unit", "title": "Task 71", "issue": 71})[0]
	missingUnit := e.create("architect", "", map[string]any{"kind": "unit", "title": "Missing 72", "issue": 72})[0]
	noIssueUnit := e.create("architect", "", map[string]any{"kind": "unit", "title": "No issue"})[0]
	lowerUnit := e.create("architect", "", map[string]any{"kind": "unit", "title": "Lower 74", "issue": 74})[0]
	plainBug := e.create("architect", "", map[string]any{"kind": "unit", "title": "Bug 75", "issue": 75})[0]

	seeded := []ItemID{preUpgrade, bugUnit, taskUnit, missingUnit, noIssueUnit, lowerUnit}
	for i, unit := range seeded {
		event := traceShowLanding(t, e, unit, "land"+strconv.Itoa(i), 0)
		traceShowSeed(t, e, event, unit, TraceReady, "", nil,
			[]traceShowFixSeed{{Commit: "fix" + strconv.Itoa(i), State: TraceReady}}, nil)
	}

	for _, tc := range []struct {
		label string
		id    ItemID
		want  int
	}{
		{"pre-upgrade", preUpgrade, 0},
		{"bug", bugUnit, 1},
		{"task issue type", taskUnit, 0},
		{"missing snapshot issue", missingUnit, 0},
		{"no issue", noIssueUnit, 0},
		{"wrong case issue type", lowerUnit, 0},
		{"bug without traces", plainBug, 0},
	} {
		traces, _, raw := traceShowRead(t, e, "engineer-1", tc.id)
		if len(traces) != tc.want {
			t.Errorf("%s origin_traces = %s, want %d traces", tc.label, raw, tc.want)
		}
		if tc.want == 0 && strings.TrimSpace(raw) != "[]" {
			t.Errorf("%s origin_traces raw = %s, want []", tc.label, strings.TrimSpace(raw))
		}
	}

	task := e.create("architect", "", map[string]any{"kind": "task", "title": "Task 90", "issue": 90})[0]
	work := e.create("architect", "", map[string]any{
		"kind": "work-item", "title": "Work under bug", "parent": strconv.Itoa(int(bugUnit)),
	})[0]
	for _, id := range []ItemID{task, work} {
		raw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(id))})
		if _, ok := showObject(t, raw)["origin_traces"]; ok {
			t.Errorf("item %d response includes origin_traces: %s", id, raw)
		}
	}

	projectRaw := e.rawOK("engineer-1", map[string]string{})
	showAssertKeys(t, "project response", projectRaw, hcShowProjectKeys...)
	if strings.Contains(string(projectRaw), "origin_traces") {
		t.Errorf("project response includes origin_traces: %s", projectRaw)
	}
}

// TestTraceShowPendingDetails checks pending details, null traced_at values,
// empty fix arrays and the fix states untried, pending and unavailable.
func TestTraceShowPendingDetails(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	traceShowFacts(e, external.Issue{Number: 70, Type: "Bug"})
	unit15 := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit 15", "issue": 15})[0]
	unit70 := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit 70", "issue": 70})[0]

	noFixEvent := traceShowLanding(t, e, unit70, "land0", 0)
	untriedEvent := traceShowLanding(t, e, unit70, "land1", 0)
	pendingEvent := traceShowLanding(t, e, unit70, "land2", 0)
	unavailableEvent := traceShowLanding(t, e, unit70, "land3", 0)
	partialEvent := traceShowLanding(t, e, unit70, "land4", 0)

	pendingAt := e.f.clock.Now().UTC().Add(-time.Hour)
	unavailableAt := e.f.clock.Now().UTC().Add(-30 * time.Minute)
	readyAt := e.f.clock.Now().UTC().Add(-20 * time.Minute)

	traceShowSeed(t, e, noFixEvent, unit70, TracePending, traceDetailFixUnknown, nil, nil, nil)
	traceShowSeed(t, e, untriedEvent, unit70, TracePending, traceDetailNotTraced, nil,
		[]traceShowFixSeed{{Commit: "a1", State: TraceFixUntried}}, nil)
	traceShowSeed(t, e, pendingEvent, unit70, TracePending, "git failed", &pendingAt,
		[]traceShowFixSeed{
			{Commit: "b2", State: TracePending, Detail: "git failed", TracedAt: &pendingAt},
			{Commit: "a1", State: TraceFixUntried},
		}, nil)
	traceShowSeed(t, e, unavailableEvent, unit70, TraceUnavailable, "merge commit", &unavailableAt,
		[]traceShowFixSeed{
			{Commit: "m1", State: TraceUnavailable, Detail: "merge commit", TracedAt: &unavailableAt},
			{Commit: "m0", State: TraceUnavailable, Detail: "commit no longer exists", TracedAt: &unavailableAt},
		}, nil)
	traceShowSeed(t, e, partialEvent, unit70, TracePending, traceDetailNotTraced, &readyAt,
		[]traceShowFixSeed{
			{Commit: "r1", State: TraceReady, TracedAt: &readyAt},
			{Commit: "r2", State: TraceFixUntried},
		},
		[]traceShowLineSeed{
			{Fix: "r1", Commit: "c15", Origin: showItemPtr(unit15), Lines: 5},
			{Fix: "r1", Commit: "cSelf", Origin: showItemPtr(unit70), Lines: 2},
		})

	traces, _, _ := traceShowRead(t, e, "engineer-1", unit70)
	if len(traces) != 5 {
		t.Fatalf("origin_traces count = %d, want 5", len(traces))
	}
	noFix := traceShowTraceByEvent(t, traces, noFixEvent)
	if noFix.Detail != traceDetailFixUnknown || noFix.TracedAt != nil || len(noFix.Fixes) != 0 ||
		len(noFix.Units) != 0 || len(noFix.Unmatched) != 0 {
		t.Errorf("no-fix pending trace = %+v, want detail %q with empty arrays", noFix, traceDetailFixUnknown)
	}
	untried := traceShowTraceByEvent(t, traces, untriedEvent)
	if untried.Detail != traceDetailNotTraced || untried.TracedAt != nil || len(untried.Fixes) != 1 ||
		untried.Fixes[0].State != TraceFixUntried || untried.Fixes[0].Detail != "" || untried.Fixes[0].TracedAt != nil {
		t.Errorf("untried pending trace = %+v, want not traced yet with null times", untried)
	}
	pending := traceShowTraceByEvent(t, traces, pendingEvent)
	if pending.Detail != "git failed" || len(pending.Fixes) != 2 ||
		pending.Fixes[0].Commit != "a1" || pending.Fixes[0].State != TraceFixUntried ||
		pending.Fixes[1].Commit != "b2" || pending.Fixes[1].State != TracePending ||
		pending.Fixes[1].Detail != "git failed" {
		t.Errorf("pending trace = %+v, want sorted untried then pending fixes", pending)
	}
	traceShowAssertLocalTime(t, "pending trace traced_at", pending.TracedAt, &pendingAt)
	traceShowAssertLocalTime(t, "pending fix traced_at", pending.Fixes[1].TracedAt, &pendingAt)
	unavailable := traceShowTraceByEvent(t, traces, unavailableEvent)
	if unavailable.State != TraceUnavailable || unavailable.Detail != "merge commit" ||
		len(unavailable.Fixes) != 2 || unavailable.Fixes[0].Commit != "m0" ||
		unavailable.Fixes[1].Commit != "m1" || len(unavailable.Units) != 0 || len(unavailable.Unmatched) != 0 {
		t.Errorf("unavailable trace = %+v, want sorted unavailable fixes and empty evidence", unavailable)
	}
	traceShowAssertLocalTime(t, "unavailable trace traced_at", unavailable.TracedAt, &unavailableAt)
	partial := traceShowTraceByEvent(t, traces, partialEvent)
	if len(partial.Fixes) != 2 || partial.Fixes[0].Commit != "r1" || partial.Fixes[0].State != TraceReady ||
		partial.Fixes[1].Commit != "r2" || partial.Fixes[1].State != TraceFixUntried {
		t.Errorf("partial pending trace fixes = %+v, want ready r1 then untried r2", partial.Fixes)
	}
	if len(partial.Units) != 0 || len(partial.Unmatched) != 0 {
		t.Errorf("partial pending trace listed evidence: units=%+v unmatched=%+v", partial.Units, partial.Unmatched)
	}

	raw := e.rawOK("engineer-1", map[string]string{"item": strconv.Itoa(int(unit70))})
	rawTraces := showArray(t, showObject(t, raw)["origin_traces"])
	noFixObj := traceShowAssertObject(t, "no-fix trace", rawTraces[0],
		"event", "current", "state", "detail", "traced_at", "fixes", "units", "unmatched")
	showAssertNull(t, "no-fix traced_at", noFixObj["traced_at"])
	showAssertEmptyArray(t, "no-fix fixes", noFixObj["fixes"])
	showAssertEmptyArray(t, "no-fix units", noFixObj["units"])
	showAssertEmptyArray(t, "no-fix unmatched", noFixObj["unmatched"])
	partialIndex := -1
	for i, trace := range traces {
		if trace.Event == int64(partialEvent) {
			partialIndex = i
		}
	}
	if partialIndex < 0 {
		t.Fatalf("origin_traces lack partial event %d", partialEvent)
	}
	partialObj := traceShowAssertObject(t, "partial trace", rawTraces[partialIndex],
		"event", "current", "state", "detail", "traced_at", "fixes", "units", "unmatched")
	showAssertEmptyArray(t, "partial units", partialObj["units"])
	showAssertEmptyArray(t, "partial unmatched", partialObj["unmatched"])

	var wired []ledgerOriginTrace
	err := dbtx.Read(t.Context(), e.f.db, func(tx *gorm.DB) error {
		var err error
		wired, err = e.f.svc.wireOriginTraces(tx, []OriginTrace{{
			Event: partialEvent, Item: unit70, Current: true, State: TracePending,
			Detail: traceDetailNotTraced,
			Fixes:  []TraceFix{{Commit: "r1", State: TraceReady, TracedAt: readyAt}},
			Lines:  []TraceLine{{Fix: "r1", Commit: "c15", Unit: unit15, Lines: 5}},
		}})
		return err
	})
	if err != nil {
		t.Fatalf("wiring pending trace: %v", err)
	}
	if len(wired) != 1 || len(wired[0].Units) != 0 || len(wired[0].Unmatched) != 0 {
		t.Errorf("wired pending trace = %+v, want no units or unmatched lines", wired)
	}
}

// TestTraceShowEvidenceOrderAndCurrent checks unit grouping, unmatched lines,
// self-line removal, landing order, current selection and deletion shifting
// current to an earlier landing.
func TestTraceShowEvidenceOrderAndCurrent(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	traceShowFacts(e, external.Issue{Number: 70, Type: "Bug"})
	low := e.create("architect", "", map[string]any{"kind": "unit", "title": "Low ID unit", "issue": 16})[0]
	high := e.create("architect", "", map[string]any{"kind": "unit", "title": "High ID unit", "issue": 15})[0]
	webUnit := e.create("web-architect", "example/web", map[string]any{"kind": "unit", "title": "Web unit", "issue": 5})[0]
	unit70 := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit 70", "issue": 70})[0]

	event1 := traceShowLanding(t, e, unit70, "land1", 0)
	event2 := traceShowLanding(t, e, unit70, "land2", 0)
	event3 := traceShowLanding(t, e, unit70, "land3", event1)

	readyAt := e.f.clock.Now().UTC().Add(-time.Hour)
	unavailableAt := e.f.clock.Now().UTC().Add(-2 * time.Hour)
	traceShowSeed(t, e, event3, unit70, TraceUnavailable, traceDetailNoLines, &unavailableAt,
		[]traceShowFixSeed{{Commit: "f0", State: TraceReady, TracedAt: &unavailableAt}}, nil)
	traceShowSeed(t, e, event1, unit70, TraceReady, "", &readyAt,
		[]traceShowFixSeed{
			{Commit: "f2", State: TraceReady, TracedAt: &readyAt},
			{Commit: "f1", State: TraceReady, TracedAt: &readyAt},
		},
		[]traceShowLineSeed{
			{Fix: "f2", Commit: "c9", Origin: showItemPtr(high), Lines: 4},
			{Fix: "f1", Commit: "c3", Origin: showItemPtr(low), Lines: 2},
			{Fix: "f1", Commit: "c2", Origin: showItemPtr(high), Lines: 3},
			{Fix: "f2", Commit: "c8", Origin: showItemPtr(webUnit), Lines: 1},
			{Fix: "f2", Commit: "c7", Origin: nil, Lines: 6},
			{Fix: "f1", Commit: "c1", Origin: nil, Lines: 5},
			{Fix: "f1", Commit: "c0", Origin: showItemPtr(unit70), Lines: 99},
		})
	traceShowSeed(t, e, event2, unit70, TracePending, traceDetailNotTraced, nil, nil, nil)

	before, rawBefore, rawText := traceShowRead(t, e, "engineer-1", unit70)
	if len(before) != 3 {
		t.Fatalf("origin_traces = %s, want 3 traces", rawText)
	}
	wantOrder := []EventID{event3, event1, event2}
	wantCurrent := []bool{false, false, true}
	for i, event := range wantOrder {
		if before[i].Event != int64(event) || before[i].Current != wantCurrent[i] {
			t.Errorf("trace %d = event %d current %v, want event %d current %v",
				i, before[i].Event, before[i].Current, event, wantCurrent[i])
		}
	}
	if strings.Contains(rawText, "c0") {
		t.Errorf("origin_traces includes self line c0: %s", rawText)
	}
	ready := before[1]
	if ready.State != TraceReady || len(ready.Units) != 3 || len(ready.Unmatched) != 2 {
		t.Fatalf("ready trace = %+v, want 3 units and 2 unmatched lines", ready)
	}
	ordered := []ItemID{low, high, webUnit}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	wantLines := map[ItemID]int{low: 2, high: 7, webUnit: 1}
	for i, id := range ordered {
		unit := ready.Units[i]
		if unit.Item.ID != int64(id) || unit.Lines != wantLines[id] {
			t.Errorf("unit %d = %+v, want item %d with %d lines", i, unit, id, wantLines[id])
		}
	}
	if ready.Units[0].Item.Issue == nil || *ready.Units[0].Item.Issue != "example/app#16" ||
		ready.Units[1].Item.Issue == nil || *ready.Units[1].Item.Issue != "example/app#15" ||
		ready.Units[2].Item.Issue == nil || *ready.Units[2].Item.Issue != "example/web#5" {
		t.Errorf("unit items = %+v, want issues from each project", ready.Units)
	}
	if len(ready.Units[1].Commits) != 2 ||
		ready.Units[1].Commits[0] != (traceShowLineWire{Fix: "f1", Commit: "c2", Lines: 3}) ||
		ready.Units[1].Commits[1] != (traceShowLineWire{Fix: "f2", Commit: "c9", Lines: 4}) {
		t.Errorf("high unit commits = %+v, want sorted f1 c2 then f2 c9", ready.Units[1].Commits)
	}
	wantUnmatched := []traceShowLineWire{
		{Fix: "f1", Commit: "c1", Lines: 5},
		{Fix: "f2", Commit: "c7", Lines: 6},
	}
	if !reflect.DeepEqual(ready.Unmatched, wantUnmatched) {
		t.Errorf("unmatched = %+v, want %+v", ready.Unmatched, wantUnmatched)
	}
	rawReady := showObject(t, rawBefore[1])
	rawUnits := showArray(t, rawReady["units"])
	for i, rawUnit := range rawUnits {
		obj := traceShowAssertObject(t, "unit", rawUnit, "item", "lines", "commits")
		itemObj := traceShowAssertObject(t, "unit item", obj["item"], "id", "kind", "title", "issue", "status")
		if string(itemObj["kind"]) != `"unit"` {
			t.Errorf("unit %d item kind = %s", i, itemObj["kind"])
		}
		for _, rawCommit := range showArray(t, obj["commits"]) {
			traceShowAssertObject(t, "unit commit", rawCommit, "fix", "commit", "lines")
		}
	}
	for _, rawLine := range showArray(t, rawReady["unmatched"]) {
		traceShowAssertObject(t, "unmatched", rawLine, "fix", "commit", "lines")
	}
	beforeEvent1 := traceShowTraceByEvent(t, before, event1)
	if beforeEvent1.Current {
		t.Error("event1 is current before deleting the later landing")
	}

	traceShowDeleteLanding(t, e, event2)
	after, rawAfter, _ := traceShowRead(t, e, "engineer-1", unit70)
	if len(after) != 2 || after[0].Event != int64(event3) || after[1].Event != int64(event1) {
		t.Fatalf("origin_traces after deletion = %+v, want %d then %d", after, event3, event1)
	}
	if after[0].Current || !after[1].Current {
		t.Errorf("current after deletion = %v/%v, want false/true", after[0].Current, after[1].Current)
	}
	wantEvent1 := beforeEvent1
	wantEvent1.Current = true
	if !reflect.DeepEqual(after[1], wantEvent1) {
		t.Errorf("earlier trace changed after deletion: got %+v, want %+v", after[1], wantEvent1)
	}
	if len(rawAfter) != 2 {
		t.Fatalf("raw origin_traces after deletion = %d, want 2", len(rawAfter))
	}
}

// TestTraceShowLocalTimesAndSessionRename checks trace times use the local
// zone and renaming sessions does not change the trace output.
func TestTraceShowLocalTimesAndSessionRename(t *testing.T) {
	t.Parallel()
	e := newShowEnv(t)
	traceShowFacts(e, external.Issue{Number: 70, Type: "Bug"})
	unit15 := e.create("architect", "", map[string]any{"kind": "unit", "title": "Unit 15", "issue": 15})[0]
	unit70 := e.create("engineer-1", "", map[string]any{"kind": "unit", "title": "Unit 70", "issue": 70})[0]
	event := traceShowLanding(t, e, unit70, "land", 0)
	traceAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	fixAt := time.Date(2026, 3, 4, 4, 6, 7, 0, time.UTC)
	traceShowSeed(t, e, event, unit70, TraceReady, "", &traceAt,
		[]traceShowFixSeed{{Commit: "f1", State: TraceReady, TracedAt: &fixAt}},
		[]traceShowLineSeed{{Fix: "f1", Commit: "c1", Origin: showItemPtr(unit15), Lines: 3}})

	before, _, _ := traceShowRead(t, e, "architect", unit70)
	if len(before) != 1 {
		t.Fatalf("origin_traces = %+v, want 1", before)
	}
	traceShowAssertLocalTime(t, "trace traced_at", before[0].TracedAt, &traceAt)
	if len(before[0].Fixes) != 1 {
		t.Fatalf("trace fixes = %+v, want 1", before[0].Fixes)
	}
	traceShowAssertLocalTime(t, "fix traced_at", before[0].Fixes[0].TracedAt, &fixAt)

	traceShowRenameSession(t, e, "engineer-1", "engineer-renamed")
	traceShowRenameSession(t, e, "architect", "architect-renamed")
	after, _, _ := traceShowRead(t, e, "engineer-2", unit70)
	if !reflect.DeepEqual(after, before) {
		t.Errorf("origin_traces after session rename = %+v, want %+v", after, before)
	}
}

type traceOpenAPISchema struct {
	Type       any                        `json:"type"`
	Format     string                     `json:"format"`
	Ref        string                     `json:"$ref"`
	Properties map[string]json.RawMessage `json:"properties"`
	Items      json.RawMessage            `json:"items"`
	Required   []string                   `json:"required"`
}

func traceOpenAPILoad(t *testing.T) map[string]traceOpenAPISchema {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("openapi", "ledger_show.json"))
	if err != nil {
		t.Fatalf("reading ledger_show.json: %v", err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]traceOpenAPISchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decoding ledger_show.json: %v", err)
	}
	return doc.Components.Schemas
}

func traceOpenAPIRef(t *testing.T, label string, raw json.RawMessage) traceOpenAPISchema {
	t.Helper()
	var schema traceOpenAPISchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decoding %s: %v", label, err)
	}
	return schema
}

func traceOpenAPIAssertKeys(t *testing.T, label string, properties map[string]json.RawMessage, want ...string) {
	t.Helper()
	got := make([]string, 0, len(properties))
	for key := range properties {
		got = append(got, key)
	}
	sort.Strings(got)
	expected := append([]string(nil), want...)
	sort.Strings(expected)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("%s properties = %v, want %v", label, got, expected)
	}
}

// TestTraceOpenAPIFragment checks ledger_show.json publishes the trace
// structures and their references.
func TestTraceOpenAPIFragment(t *testing.T) {
	t.Parallel()
	schemas := traceOpenAPILoad(t)
	for _, name := range []string{
		"ledgerOriginTrace", "ledgerTraceFix", "ledgerTraceUnit", "ledgerTraceLine",
	} {
		if _, ok := schemas[name]; !ok {
			t.Fatalf("ledger_show.json lacks schema %s", name)
		}
	}

	show, ok := schemas["ledgerShowOutput"]
	if !ok {
		t.Fatal("ledger_show.json lacks ledgerShowOutput")
	}
	tracesRaw, ok := show.Properties["origin_traces"]
	if !ok {
		t.Fatal("ledgerShowOutput lacks origin_traces")
	}
	traces := traceOpenAPIRef(t, "ledgerShowOutput.origin_traces", tracesRaw)
	if traces.Type != "array" {
		t.Errorf("origin_traces type = %v, want array", traces.Type)
	}
	if items := traceOpenAPIRef(t, "origin_traces.items", traces.Items); items.Ref != "#/components/schemas/ledgerOriginTrace" {
		t.Errorf("origin_traces.items ref = %q, want ledgerOriginTrace", items.Ref)
	}

	origin := schemas["ledgerOriginTrace"]
	traceOpenAPIAssertKeys(t, "ledgerOriginTrace", origin.Properties,
		"event", "current", "state", "detail", "traced_at", "fixes", "units", "unmatched")
	if schema := traceOpenAPIRef(t, "ledgerOriginTrace.fixes", origin.Properties["fixes"]); schema.Type != "array" ||
		traceOpenAPIRef(t, "ledgerOriginTrace.fixes.items", schema.Items).Ref != "#/components/schemas/ledgerTraceFix" {
		t.Errorf("ledgerOriginTrace.fixes = %s", origin.Properties["fixes"])
	}
	if schema := traceOpenAPIRef(t, "ledgerOriginTrace.units", origin.Properties["units"]); schema.Type != "array" ||
		traceOpenAPIRef(t, "ledgerOriginTrace.units.items", schema.Items).Ref != "#/components/schemas/ledgerTraceUnit" {
		t.Errorf("ledgerOriginTrace.units = %s", origin.Properties["units"])
	}
	if schema := traceOpenAPIRef(t, "ledgerOriginTrace.unmatched", origin.Properties["unmatched"]); schema.Type != "array" ||
		traceOpenAPIRef(t, "ledgerOriginTrace.unmatched.items", schema.Items).Ref != "#/components/schemas/ledgerTraceLine" {
		t.Errorf("ledgerOriginTrace.unmatched = %s", origin.Properties["unmatched"])
	}

	fix := schemas["ledgerTraceFix"]
	traceOpenAPIAssertKeys(t, "ledgerTraceFix", fix.Properties, "commit", "state", "detail", "traced_at")
	unit := schemas["ledgerTraceUnit"]
	traceOpenAPIAssertKeys(t, "ledgerTraceUnit", unit.Properties, "item", "lines", "commits")
	if schema := traceOpenAPIRef(t, "ledgerTraceUnit.item", unit.Properties["item"]); schema.Ref != "#/components/schemas/ledgerItem" {
		t.Errorf("ledgerTraceUnit.item = %s, want ledgerItem ref", unit.Properties["item"])
	}
	if schema := traceOpenAPIRef(t, "ledgerTraceUnit.commits", unit.Properties["commits"]); schema.Type != "array" ||
		traceOpenAPIRef(t, "ledgerTraceUnit.commits.items", schema.Items).Ref != "#/components/schemas/ledgerTraceLine" {
		t.Errorf("ledgerTraceUnit.commits = %s", unit.Properties["commits"])
	}
	line := schemas["ledgerTraceLine"]
	traceOpenAPIAssertKeys(t, "ledgerTraceLine", line.Properties, "fix", "commit", "lines")

	for _, pair := range []struct {
		label  string
		schema traceOpenAPISchema
		prop   string
	}{
		{"ledgerOriginTrace", origin, "traced_at"},
		{"ledgerTraceFix", fix, "traced_at"},
	} {
		property := traceOpenAPIRef(t, pair.label+"."+pair.prop, pair.schema.Properties[pair.prop])
		if property.Format != "date-time" {
			t.Errorf("%s.%s format = %q, want date-time", pair.label, pair.prop, property.Format)
		}
		if !reflect.DeepEqual(property.Type, []any{"null", "string"}) {
			t.Errorf("%s.%s type = %v, want [null string]", pair.label, pair.prop, property.Type)
		}
	}
}

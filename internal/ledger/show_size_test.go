package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/external"
)

func showSizeShow(t *testing.T, e *sizeEnv, item ItemID) (ledgerShowOutput, json.RawMessage) {
	t.Helper()
	res := e.f.call(t, "architect-a", "show", map[string]string{"item": strconv.FormatInt(int64(item), 10)})
	if res.Status != http.StatusOK || res.Code != "" {
		t.Fatalf("ledger.show status = %d code = %q body = %s", res.Status, res.Code, res.Body)
	}
	return showDecode(t, res.Body), res.Body
}

func showSizeEvent(t *testing.T, out ledgerShowOutput, id EventID) ledgerEvent {
	t.Helper()
	for _, event := range out.Events {
		if event.ID == int64(id) {
			return event
		}
	}
	t.Fatalf("event %d missing from show events %+v", id, out.Events)
	return ledgerEvent{}
}

func showSizeRawEvent(t *testing.T, raw json.RawMessage, id EventID) map[string]json.RawMessage {
	t.Helper()
	root := showObject(t, raw)
	for _, eventRaw := range showArray(t, root["events"]) {
		eventMap := showObject(t, eventRaw)
		if string(eventMap["id"]) == strconv.FormatInt(int64(id), 10) {
			return eventMap
		}
	}
	t.Fatalf("event %d missing from raw show events %s", id, root["events"])
	return nil
}

func showSizeRequireLines(t *testing.T, label string, raw json.RawMessage, want external.Lines) {
	t.Helper()
	showAssertKeys(t, label, raw, "files", "added", "deleted")
	obj := showObject(t, raw)
	decode := func(key string) int {
		t.Helper()
		var value int
		if err := json.Unmarshal(obj[key], &value); err != nil {
			t.Fatalf("%s.%s: %v", label, key, err)
		}
		return value
	}
	if got := decode("files"); got != want.Files {
		t.Errorf("%s files = %d, want %d", label, got, want.Files)
	}
	if got := decode("added"); got != want.Added {
		t.Errorf("%s added = %d, want %d", label, got, want.Added)
	}
	if got := decode("deleted"); got != want.Deleted {
		t.Errorf("%s deleted = %d, want %d", label, got, want.Deleted)
	}
}

func showSizeRequireReadyRaw(t *testing.T, label string, raw json.RawMessage, want external.Size) {
	t.Helper()
	showAssertKeys(t, label, raw, "state", "commits", "base", "base_derived", "code", "test", "docs", "generated")
	obj := showObject(t, raw)
	var state string
	if err := json.Unmarshal(obj["state"], &state); err != nil {
		t.Fatalf("%s.state: %v", label, err)
	}
	if state != string(SizeReady) {
		t.Errorf("%s state = %q, want %q", label, state, SizeReady)
	}
	var commits int
	if err := json.Unmarshal(obj["commits"], &commits); err != nil {
		t.Fatalf("%s.commits: %v", label, err)
	}
	if commits != len(want.Commits) {
		t.Errorf("%s commits = %d, want %d", label, commits, len(want.Commits))
	}
	var base string
	if err := json.Unmarshal(obj["base"], &base); err != nil {
		t.Fatalf("%s.base: %v", label, err)
	}
	if base != want.Base {
		t.Errorf("%s base = %q, want %q", label, base, want.Base)
	}
	var derived bool
	if err := json.Unmarshal(obj["base_derived"], &derived); err != nil {
		t.Fatalf("%s.base_derived: %v", label, err)
	}
	if derived != want.BaseDerived {
		t.Errorf("%s base_derived = %v, want %v", label, derived, want.BaseDerived)
	}
	showSizeRequireLines(t, label+".code", obj["code"], want.Code)
	showSizeRequireLines(t, label+".test", obj["test"], want.Test)
	showSizeRequireLines(t, label+".docs", obj["docs"], want.Docs)
	showSizeRequireLines(t, label+".generated", obj["generated"], want.Generated)
}

func showSizeRequireStateOnly(t *testing.T, label string, raw json.RawMessage, want SizeState) {
	t.Helper()
	showAssertKeys(t, label, raw, "state")
	var state string
	if err := json.Unmarshal(showObject(t, raw)["state"], &state); err != nil {
		t.Fatalf("%s.state: %v", label, err)
	}
	if state != string(want) {
		t.Errorf("%s state = %q, want %q", label, state, want)
	}
}

func showSizeRequireNonReadyDecoded(t *testing.T, label string, size *ledgerSize, want SizeState) {
	t.Helper()
	if size == nil {
		t.Fatalf("%s size is nil, want state %q", label, want)
	}
	if size.State != want {
		t.Errorf("%s state = %q, want %q", label, size.State, want)
	}
	if size.Commits != nil || size.Base != nil || size.BaseDerived != nil ||
		size.Code != nil || size.Test != nil || size.Docs != nil || size.Generated != nil {
		t.Errorf("%s size = %+v, want only state", label, *size)
	}
}

func showSizeRequireReadyDecoded(t *testing.T, label string, size *ledgerSize, want external.Size) {
	t.Helper()
	if size == nil {
		t.Fatalf("%s size is nil", label)
	}
	if size.State != SizeReady {
		t.Fatalf("%s state = %q, want %q", label, size.State, SizeReady)
	}
	if size.Commits == nil || *size.Commits != len(want.Commits) {
		t.Errorf("%s commits = %v, want %d", label, size.Commits, len(want.Commits))
	}
	if size.Base == nil || *size.Base != want.Base {
		t.Errorf("%s base = %v, want %q", label, size.Base, want.Base)
	}
	if size.BaseDerived == nil || *size.BaseDerived != want.BaseDerived {
		t.Errorf("%s base_derived = %v, want %v", label, size.BaseDerived, want.BaseDerived)
	}
	checkLines := func(name string, got *ledgerSizeLines, expected external.Lines) {
		t.Helper()
		if got == nil {
			t.Errorf("%s %s = nil, want %+v", label, name, expected)
			return
		}
		if got.Files != expected.Files || got.Added != expected.Added || got.Deleted != expected.Deleted {
			t.Errorf("%s %s = %+v, want %+v", label, name, *got, expected)
		}
	}
	checkLines("code", size.Code, want.Code)
	checkLines("test", size.Test, want.Test)
	checkLines("docs", size.Docs, want.Docs)
	checkLines("generated", size.Generated, want.Generated)
}

func showSizeRequireAbsent(t *testing.T, label string, rawEvent map[string]json.RawMessage, event ledgerEvent) {
	t.Helper()
	if raw, ok := rawEvent["size"]; ok {
		t.Errorf("%s raw event writes size: %s", label, raw)
	}
	if event.Size != nil {
		t.Errorf("%s decoded size = %+v, want nil", label, *event.Size)
	}
}

func showSizeWorkItem(t *testing.T, e *sizeEnv, unit ItemID, title string) ItemID {
	t.Helper()
	parent := unit
	row := itemRow{ProjectID: e.project, Kind: KindWorkItem, Parent: &parent, Title: title}
	sizeMust(t, e.f.db.Create(&row).Error, "creating work item")
	e.f.event(t, "architect-a", newEvent{Item: row.ID, Event: EventCreated})
	return row.ID
}

// TestShowSizeReadySubmittedAndLanded checks REQ-ledger-055 through ledger.show:
// submitted and landed events each report their own categorized size, and ready
// categories with zero counts still write three zeros.
func TestShowSizeReadySubmittedAndLanded(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2, Base: sizeC1,
	}).Records[0].EventID)
	landed := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC3, Base: sizeC2,
	}).Records[0].EventID)

	submittedWant := external.Size{
		Base:        sizeC1,
		BaseDerived: false,
		Commits:     []string{sizeC2},
		Code:        external.Lines{Files: 1, Added: 12, Deleted: 3},
		Test:        external.Lines{Files: 1, Added: 8, Deleted: 1},
		Docs:        external.Lines{Files: 1, Added: 5, Deleted: 2},
		Generated:   external.Lines{Files: 2, Added: 7, Deleted: 4},
		Rules:       1,
	}
	landedWant := external.Size{
		Base:        sizeC2,
		BaseDerived: false,
		Commits:     []string{sizeC3, sizeC4},
		Code:        external.Lines{Files: 2, Added: 30, Deleted: 6},
		Test:        external.Lines{Files: 1, Added: 4, Deleted: 0},
		Docs:        external.Lines{Files: 0, Added: 0, Deleted: 0},
		Generated:   external.Lines{Files: 0, Added: 0, Deleted: 0},
		Rules:       1,
	}
	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		switch tip {
		case sizeC2:
			if base != sizeC1 {
				t.Errorf("submitted base = %q, want %q", base, sizeC1)
			}
			return submittedWant, nil
		case sizeC3:
			if base != sizeC2 {
				t.Errorf("landed base = %q, want %q", base, sizeC2)
			}
			return landedWant, nil
		default:
			return external.Size{}, fmt.Errorf("unexpected tip %q", tip)
		}
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")

	out, raw := showSizeShow(t, e, unit)
	submittedEvent := showSizeEvent(t, out, submitted)
	landedEvent := showSizeEvent(t, out, landed)
	showSizeRequireReadyDecoded(t, "submitted", submittedEvent.Size, submittedWant)
	showSizeRequireReadyDecoded(t, "landed", landedEvent.Size, landedWant)

	submittedRaw := showSizeRawEvent(t, raw, submitted)
	landedRaw := showSizeRawEvent(t, raw, landed)
	showSizeRequireReadyRaw(t, "submitted size", submittedRaw["size"], submittedWant)
	showSizeRequireReadyRaw(t, "landed size", landedRaw["size"], landedWant)

	for _, event := range out.Events {
		if event.ID == int64(submitted) || event.ID == int64(landed) {
			continue
		}
		rawEvent := showSizeRawEvent(t, raw, EventID(event.ID))
		showSizeRequireAbsent(t, fmt.Sprintf("event %d", event.ID), rawEvent, event)
	}
}

// TestShowSizeSurvivesCleanup checks REQ-ledger-056: a stored ready size is
// still returned after the commits are gone and ChangeSize cannot run again.
func TestShowSizeSurvivesCleanup(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2, Base: sizeC1,
	}).Records[0].EventID)

	want := external.Size{
		Base:        sizeC1,
		BaseDerived: false,
		Commits:     []string{sizeC2},
		Code:        external.Lines{Files: 1, Added: 9, Deleted: 2},
		Test:        external.Lines{Files: 1, Added: 4, Deleted: 1},
		Docs:        external.Lines{},
		Generated:   external.Lines{},
		Rules:       1,
	}
	calls := 0
	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		calls++
		if tip != sizeC2 || base != sizeC1 {
			t.Errorf("ChangeSize(%q, %q), want (%q, %q)", tip, base, sizeC2, sizeC1)
		}
		return want, nil
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	if calls != 1 {
		t.Fatalf("ChangeSize calls after fill = %d, want 1", calls)
	}

	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		t.Errorf("ChangeSize(%q, %q) called while showing a stored size", tip, base)
		return external.Size{}, errors.New("commits removed")
	})
	out, raw := showSizeShow(t, e, unit)
	if calls != 1 {
		t.Errorf("ChangeSize calls after show = %d, want 1", calls)
	}
	event := showSizeEvent(t, out, submitted)
	showSizeRequireReadyDecoded(t, "submitted", event.Size, want)
	rawEvent := showSizeRawEvent(t, raw, submitted)
	showSizeRequireReadyRaw(t, "submitted size", rawEvent["size"], want)
}

// TestShowSizeNotReadyStatesOnlyState checks REQ-ledger-057: pending,
// no-commits and unavailable sizes write only their state.
func TestShowSizeNotReadyStatesOnlyState(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	noCommits := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Note: "no commit",
	}).Records[0].EventID)
	unavailable := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventLanded, Commit: sizeC1,
	}).Records[0].EventID)

	calculatorCalls := 0
	e.setSizeCalculator(func(_ context.Context, _ external.ProjectID, tip, base string) (external.Size, error) {
		calculatorCalls++
		return external.Size{}, fmt.Errorf("unexpected ChangeSize(%q, %q)", tip, base)
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	pending := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2, Base: sizeC1,
	}).Records[0].EventID)
	if calculatorCalls != 0 {
		t.Fatalf("ChangeSize calls = %d, want 0", calculatorCalls)
	}

	out, raw := showSizeShow(t, e, unit)
	cases := []struct {
		id    EventID
		state SizeState
	}{
		{noCommits, SizeNoCommits},
		{unavailable, SizeUnavailable},
		{pending, SizePending},
	}
	for _, tc := range cases {
		event := showSizeEvent(t, out, tc.id)
		showSizeRequireNonReadyDecoded(t, fmt.Sprintf("event %d", tc.id), event.Size, tc.state)
		rawEvent := showSizeRawEvent(t, raw, tc.id)
		showSizeRequireStateOnly(t, fmt.Sprintf("event %d size", tc.id), rawEvent["size"], tc.state)
	}
}

// TestShowSizeDerivedBase checks REQ-ledger-058: a submitted event without a
// base reports the derived base and its flag.
func TestShowSizeDerivedBase(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	submitted := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2,
	}).Records[0].EventID)

	want := external.Size{
		Base:        sizeDerived,
		BaseDerived: true,
		Commits:     []string{sizeC2},
		Code:        external.Lines{Files: 1, Added: 5, Deleted: 1},
		Test:        external.Lines{},
		Docs:        external.Lines{},
		Generated:   external.Lines{},
		Rules:       1,
	}
	var calls []sizeCalcCall
	e.setSizeCalculator(func(_ context.Context, project external.ProjectID, tip, base string) (external.Size, error) {
		calls = append(calls, sizeCalcCall{project: project, tip: tip, base: base})
		return want, nil
	})
	sizeMust(t, e.runFillSizes(t.Context()), "fillSizes")
	if len(calls) != 1 || calls[0].tip != sizeC2 || calls[0].base != "" {
		t.Fatalf("ChangeSize calls = %+v, want tip %q with empty base", calls, sizeC2)
	}

	out, raw := showSizeShow(t, e, unit)
	event := showSizeEvent(t, out, submitted)
	showSizeRequireReadyDecoded(t, "submitted", event.Size, want)
	rawEvent := showSizeRawEvent(t, raw, submitted)
	showSizeRequireReadyRaw(t, "submitted size", rawEvent["size"], want)
}

// TestShowSizeAbsentOnOtherAndDeletedEvents checks that other event kinds, a
// deleted event and a submitted event without a size row write no size.
func TestShowSizeAbsentOnOtherAndDeletedEvents(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	approved := e.event("architect-a", newEvent{Item: unit, Event: EventApproved})
	sizeMust(t, e.f.db.Create(&sizeRow{EventID: approved, State: SizeReady, Base: sizeC1}).Error,
		"creating stray size row")
	noRow := e.event("architect-a", newEvent{Item: unit, Event: EventSubmitted, Commit: sizeC3})
	sizeMust(t, e.f.db.Where("event_id = ?", noRow).Delete(&sizeRow{}).Error, "removing size row")
	deleted := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2, Base: sizeC1,
	}).Records[0].EventID)
	e.delete("architect-a", deleted, "mistake")

	out, raw := showSizeShow(t, e, unit)
	if event := showSizeEvent(t, out, deleted); event.Deleted == nil {
		t.Errorf("deleted event = %+v, want deletion record", event)
	}
	for _, event := range out.Events {
		rawEvent := showSizeRawEvent(t, raw, EventID(event.ID))
		showSizeRequireAbsent(t, fmt.Sprintf("event %d", event.ID), rawEvent, event)
	}
}

// TestShowSizePlanMetrics checks that dispatch plan sizes appear with event_id
// and at in the item metrics and in the event metrics.
func TestShowSizePlanMetrics(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	e.f.sessions.add("engineer-a", e.project)
	unit := e.item(KindUnit, "unit")
	first := showSizeWorkItem(t, e, unit, "first")
	second := showSizeWorkItem(t, e, unit, "second")
	third := showSizeWorkItem(t, e, unit, "third")
	showSizeWorkItem(t, e, unit, "fourth")
	sizeMust(t, e.f.db.Create(&dependencyRow{
		ItemID: second, DependsOn: first, Until: EventStarted, Blocks: StepStart, Reason: "chain",
	}).Error, "creating dependency")
	sizeMust(t, e.f.db.Create(&dependencyRow{
		ItemID: third, DependsOn: second, Until: EventStarted, Blocks: StepStart, Reason: "chain",
	}).Error, "creating dependency")
	dispatch := EventID(e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventDispatched, Assignee: "engineer-a",
	}).Records[0].EventID)

	out, raw := showSizeShow(t, e, unit)
	dispatchEvent := showSizeEvent(t, out, dispatch)
	want := map[string]float64{
		"plan-work-items":    4,
		"plan-longest-chain": 3,
		"plan-first-batch":   2,
	}
	foundItem := make(map[string]bool, len(want))
	for _, metric := range out.Metrics {
		expected, ok := want[metric.Name]
		if !ok {
			continue
		}
		foundItem[metric.Name] = true
		if metric.Value != expected {
			t.Errorf("item metric %s = %v, want %v", metric.Name, metric.Value, expected)
		}
		if metric.EventID == nil || *metric.EventID != int64(dispatch) {
			t.Errorf("item metric %s event_id = %v, want %d", metric.Name, metric.EventID, dispatch)
		}
		if !metric.At.Equal(dispatchEvent.At) {
			t.Errorf("item metric %s at = %v, want event time %v", metric.Name, metric.At, dispatchEvent.At)
		}
	}
	for name := range want {
		if !foundItem[name] {
			t.Errorf("item metrics missing %s: %+v", name, out.Metrics)
		}
	}
	for name, expected := range want {
		got, ok := dispatchEvent.Metrics[name]
		if !ok || got != expected {
			t.Errorf("dispatch event metrics[%s] = %v (present %v), want %v", name, got, ok, expected)
		}
	}

	root := showObject(t, raw)
	foundRaw := make(map[string]bool, len(want))
	for _, rawMetric := range showArray(t, root["metrics"]) {
		metricObj := showObject(t, rawMetric)
		showAssertKeys(t, "ledgerMetric", rawMetric, "name", "value", "event_id", "at")
		var name string
		if err := json.Unmarshal(metricObj["name"], &name); err != nil {
			t.Fatalf("decoding metric name: %v", err)
		}
		expected, ok := want[name]
		if !ok {
			continue
		}
		foundRaw[name] = true
		var value float64
		if err := json.Unmarshal(metricObj["value"], &value); err != nil {
			t.Fatalf("decoding metric %s value: %v", name, err)
		}
		if value != expected {
			t.Errorf("raw metric %s value = %v, want %v", name, value, expected)
		}
		if string(metricObj["event_id"]) != strconv.FormatInt(int64(dispatch), 10) {
			t.Errorf("raw metric %s event_id = %s, want %d", name, metricObj["event_id"], dispatch)
		}
		var at time.Time
		if err := json.Unmarshal(metricObj["at"], &at); err != nil {
			t.Fatalf("decoding metric %s at: %v", name, err)
		}
		if !at.Equal(dispatchEvent.At) {
			t.Errorf("raw metric %s at = %v, want %v", name, at, dispatchEvent.At)
		}
	}
	for name := range want {
		if !foundRaw[name] {
			t.Errorf("raw metrics missing %s: %s", name, root["metrics"])
		}
	}
}

// TestShowSizeReadFailure checks that a failed size read fails ledger.show.
func TestShowSizeReadFailure(t *testing.T) {
	t.Parallel()
	e := newSizeEnv(t)
	unit := e.item(KindUnit, "unit")
	e.record("architect-a", ledgerRecordInput{
		Items: []string{fmt.Sprint(unit)}, Event: EventSubmitted, Commit: sizeC2, Base: sizeC1,
	})

	var fired atomic.Bool
	const callbackName = "ledger-test-fail-event-sizes-read"
	if err := e.f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "event_sizes" {
			fired.Store(true)
			tx.AddError(errors.New("event_sizes read injected failure"))
		}
	}); err != nil {
		t.Fatalf("registering event_sizes read failure: %v", err)
	}
	t.Cleanup(func() {
		if err := e.f.db.Callback().Query().Remove(callbackName); err != nil {
			t.Errorf("removing event_sizes read failure: %v", err)
		}
	})

	res := e.f.call(t, "architect-a", "show", map[string]string{"item": strconv.FormatInt(int64(unit), 10)})
	if !fired.Load() {
		t.Fatal("event_sizes read failure did not fire")
	}
	if res.Status != http.StatusInternalServerError || res.Code != apperr.Internal {
		t.Fatalf("ledger.show status = %d code = %q body = %s, want internal error",
			res.Status, res.Code, res.Body)
	}
}

func showSizeSortedKeys(values map[string]map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// TestShowSizeOpenAPI checks the embedded ledger_show fragment exposes the
// size schema with the expected fields and descriptions.
func TestShowSizeOpenAPI(t *testing.T) {
	t.Parallel()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(ledgerShowDocument, &doc); err != nil {
		t.Fatalf("decoding ledger_show document: %v", err)
	}
	eventSchema, ok := doc.Components.Schemas["ledgerEvent"]
	if !ok {
		t.Fatal("ledger_show fragment has no ledgerEvent schema")
	}
	sizeProp, ok := eventSchema.Properties["size"]
	if !ok {
		t.Fatal("ledgerEvent has no size property")
	}
	if ref, _ := sizeProp["$ref"].(string); ref != "#/components/schemas/ledgerSize" {
		t.Errorf("ledgerEvent.size ref = %q, want ledgerSize", ref)
	}
	if desc, _ := sizeProp["description"].(string); desc == "" {
		t.Error("ledgerEvent.size has no description")
	}

	sizeSchema, ok := doc.Components.Schemas["ledgerSize"]
	if !ok {
		t.Fatal("ledger_show fragment has no ledgerSize schema")
	}
	wantSizeKeys := []string{"base", "base_derived", "code", "commits", "docs", "generated", "state", "test"}
	if got := showSizeSortedKeys(sizeSchema.Properties); !slices.Equal(got, wantSizeKeys) {
		t.Errorf("ledgerSize properties = %v, want %v", got, wantSizeKeys)
	}
	for name, prop := range sizeSchema.Properties {
		if desc, _ := prop["description"].(string); desc == "" {
			t.Errorf("ledgerSize.%s has no description", name)
		}
	}
	for _, name := range []string{"code", "test", "docs", "generated"} {
		if ref, _ := sizeSchema.Properties[name]["$ref"].(string); ref != "#/components/schemas/ledgerSizeLines" {
			t.Errorf("ledgerSize.%s ref = %q, want ledgerSizeLines", name, ref)
		}
	}

	linesSchema, ok := doc.Components.Schemas["ledgerSizeLines"]
	if !ok {
		t.Fatal("ledger_show fragment has no ledgerSizeLines schema")
	}
	wantLineKeys := []string{"added", "deleted", "files"}
	if got := showSizeSortedKeys(linesSchema.Properties); !slices.Equal(got, wantLineKeys) {
		t.Errorf("ledgerSizeLines properties = %v, want %v", got, wantLineKeys)
	}
	for name, prop := range linesSchema.Properties {
		if typ, _ := prop["type"].(string); typ != "integer" {
			t.Errorf("ledgerSizeLines.%s type = %v, want integer", name, prop["type"])
		}
		if desc, _ := prop["description"].(string); desc == "" {
			t.Errorf("ledgerSizeLines.%s has no description", name)
		}
	}
}

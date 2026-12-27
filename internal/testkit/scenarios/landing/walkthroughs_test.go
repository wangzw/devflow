package landing

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/scenarios/scene"
)

// TestLandingCrashBetweenLandingAndNotify covers the design-testing.md walkthrough
// ("the service crashes after landing and the notice is not lost") and the crash recovery position where landing
// is recorded but notifications are not processed (REQ-notice-023).
func TestLandingCrashBetweenLandingAndNotify(t *testing.T) {
	h := newHarness(t, testkit.UpTo(ledger.ModuleName))
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Crash task")
	u12 := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "First unit",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	u15 := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Second unit",
		Parent: taskID,
		DependsOn: []map[string]any{{
			"on":     u12.ID,
			"until":  string(ledger.EventLanded),
			"blocks": string(ledger.StepBoard),
			"reason": "unit 15 waits for unit 12 to land before boarding",
		}},
		Until: ledger.EventApproved,
	})
	u12.CompleteWorkItems()
	u15.CompleteWorkItems()
	if stepMetOf(t, h, u15.ID, ledger.StepBoard) {
		t.Fatalf("unit %s board step is met before unit %s lands", u15.ID, u12.ID)
	}

	beforeLanding := lastChangeSeq(t, h)
	h.Settle()
	repo := h.Repo(testProject)
	repo.Land(u12.Segment)
	h.Elapse(time.Minute)

	if item := itemOf(t, h, u12.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit %s status after landing = %s, want landed", u12.ID, item.Status)
	}
	u12Events := eventsOf(t, h, u12.ID)
	landedCount := 0
	var landed ledger.EventRecord
	for _, event := range u12Events {
		if event.Event == ledger.EventLanded {
			landedCount++
			landed = event
		}
	}
	if landedCount != 1 {
		t.Fatalf("unit %s has %d landed events, want 1", u12.ID, landedCount)
	}
	if landed.By != 0 || landed.Commit != u12.Tip {
		t.Fatalf("service landed event = %+v, want no recorder and commit %s", landed, u12.Tip)
	}
	if !stepMetOf(t, h, u15.ID, ledger.StepBoard) {
		t.Fatalf("unit %s board step is not met after unit %s lands", u15.ID, u12.ID)
	}

	changes := changesAfter(t, h, beforeLanding)
	if len(changes) != 3 {
		t.Fatalf("ledger changes after landing = %d (%+v), want 3", len(changes), changes)
	}
	landedItem := parseItemID(t, u12.ID)
	waiterItem := parseItemID(t, u15.ID)
	if changes[0].Kind != ledger.ChangeEvent || changes[0].Item != landedItem {
		t.Fatalf("first change = %+v, want event change of unit %s", changes[0], u12.ID)
	}
	var landedData ledger.EventData
	if err := json.Unmarshal(changes[0].Data, &landedData); err != nil {
		t.Fatalf("decoding landed event change: %v", err)
	}
	if landedData.Event != ledger.EventLanded {
		t.Fatalf("first change event = %s, want landed", landedData.Event)
	}
	if changes[1].Kind != ledger.ChangeDependencyMet || changes[1].Item != waiterItem {
		t.Fatalf("second change = %+v, want dependency-met change of unit %s", changes[1], u15.ID)
	}
	var dependencyData ledger.DependencyData
	if err := json.Unmarshal(changes[1].Data, &dependencyData); err != nil {
		t.Fatalf("decoding dependency change: %v", err)
	}
	if dependencyData.Step != ledger.StepBoard || dependencyData.CausedByItem != landedItem || dependencyData.CausedByEvent != ledger.EventLanded {
		t.Fatalf("dependency change data = %+v, want board met from unit %s landed", dependencyData, u12.ID)
	}
	if changes[2].Kind != ledger.ChangeEventSized || changes[2].Item != landedItem || changes[2].Ref != int64(landed.ID) {
		t.Fatalf("third change = %+v, want event-sized change of landed event %d", changes[2], landed.ID)
	}

	// Notify was not assembled above, so the ledger changes remained pending.
	// Restarting with every module must save one transaction per notification;
	// notify ignores event-sized changes, leaving both to engineer-1 and numbered from one.
	h.Kill()
	h.Restart(testkit.UpTo(""))
	h.Settle()
	got := scene.Received(t, h, assignee, 0)
	if len(got) != 2 {
		t.Fatalf("engineer-1 received %d notifications after restart: %+v", len(got), got)
	}
	if got[0].Number != 1 || got[1].Number != 2 {
		t.Fatalf("notification numbers = %d, %d, want 1, 2", got[0].Number, got[1].Number)
	}
	if got[0].Event != "unit-landed" || got[0].Item == nil || got[0].Item.ID != int64(landedItem) {
		t.Fatalf("first notification = %+v, want unit-landed for unit %s", got[0], u12.ID)
	}
	if got[1].Event != "dependency-met" || got[1].Item == nil || got[1].Item.ID != int64(waiterItem) {
		t.Fatalf("second notification = %+v, want dependency-met for unit %s", got[1], u15.ID)
	}
	for i, n := range got {
		assertRecipients(t, n.Recipients, []string{"engineer-1"})
		if i == 0 && n.Number != 1 {
			t.Fatalf("first notification number = %d", n.Number)
		}
	}

	h.Kill()
	h.Restart()
	h.Settle()
	again := scene.Received(t, h, assignee, 0)
	if len(again) != len(got) {
		t.Fatalf("notifications after second restart = %d, want %d", len(again), len(got))
	}
	for i := range got {
		if again[i].Number != got[i].Number || again[i].Event != got[i].Event ||
			again[i].Text != got[i].Text || !slices.Equal(again[i].Recipients, got[i].Recipients) {
			t.Fatalf("notification %d changed after restart: before %+v, after %+v", i, got[i], again[i])
		}
	}
	if landed := eventsOf(t, h, u12.ID); countEvents(landed, ledger.EventLanded) != 1 {
		t.Fatalf("unit %s landed events after restart = %d, want 1", u12.ID, countEvents(landed, ledger.EventLanded))
	}
}

// TestLandingCrashBetweenTargetMoveAndLanding covers the crash recovery
// position where the target branch move is written but landing is not yet
// registered (design-testing.md walkthroughs, fixed crash recovery cases). The harness
// is assembled up to ledger because the scene needs the ledger to board the
// unit. UpTo cannot be used to stop after the external target move: the data
// directory is already migrated through ledger, and host rejects opening a
// migrated data directory with a shorter module list (design-host.md upgrade
// rules). A write-failure plugin at the ledger layer blocks the landing event
// write instead, stopping at the same state between the external move
// transaction and the ledger landing transaction.
func TestLandingCrashBetweenTargetMoveAndLanding(t *testing.T) {
	blocker := &eventWriteBlocker{}
	h := newHarness(t, testkit.UpTo(ledger.ModuleName), testkit.WithPlugins(blocker.Plugin()))
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "Before landing task")
	u := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Landed after upstream write",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	u.CompleteWorkItems()
	// Keep the task open so landing the unit does not append children-ended.
	_ = scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Open sibling unit",
		Parent: taskID,
	})
	h.Settle()

	blocker.Arm()
	repo := h.Repo(testProject)
	repo.Land(u.Segment)
	h.Elapse(time.Minute)
	if !blocker.Fired() {
		t.Fatalf("landing write blocker did not fire during target observation")
	}
	observedAt := h.Clock().Now().UTC()

	ext := readExternalState(t, h, testProject, 0)
	if ext.facts.TargetHead != u.Tip {
		t.Fatalf("external target head after write = %s, want segment tip %s", ext.facts.TargetHead, u.Tip)
	}
	if len(ext.changes) != 1 {
		t.Fatalf("external changes after target move = %+v, want one", ext.changes)
	}
	if ext.changes[0].Kind != "target-moved" {
		t.Fatalf("external change kind = %s, want target-moved", ext.changes[0].Kind)
	}
	var moved struct {
		From   string `json:"from"`
		To     string `json:"to"`
		Forced bool   `json:"forced"`
	}
	if err := json.Unmarshal(ext.changes[0].Data, &moved); err != nil {
		t.Fatalf("decoding target move change: %v", err)
	}
	if moved.From != u.Base || moved.To != u.Tip || moved.Forced {
		t.Fatalf("target move = %+v, want %s -> %s not forced", moved, u.Base, u.Tip)
	}
	if ext.facts.ReadAt["remote"].IsZero() {
		t.Fatalf("remote read time is zero after external observation")
	}

	h.Elapse(time.Minute)
	if item := itemOf(t, h, u.ID); item.Status != ledger.EventBoarded {
		t.Fatalf("unit status after blocked landing = %s, want boarded", item.Status)
	}
	if countEvents(eventsOf(t, h, u.ID), ledger.EventLanded) != 0 {
		t.Fatalf("unit %s has a landed event before recovery", u.ID)
	}
	restartAt := h.Clock().Now().UTC()
	if !restartAt.After(observedAt) {
		t.Fatalf("clock after second round = %s, want after %s", restartAt, observedAt)
	}
	h.Kill()
	h.Restart(testkit.UpTo(""), testkit.WithPlugins())
	h.Settle()

	events := eventsOf(t, h, u.ID)
	if countEvents(events, ledger.EventLanded) != 1 {
		t.Fatalf("unit %s has %d landed events, want 1", u.ID, countEvents(events, ledger.EventLanded))
	}
	landed := events[len(events)-1]
	if landed.Event != ledger.EventLanded || landed.By != 0 || landed.Commit != u.Tip {
		t.Fatalf("landed event = %+v, want service landing of %s", landed, u.Tip)
	}
	if !landed.At.Equal(restartAt) || !landed.At.After(observedAt) {
		t.Fatalf("landed event time = %s, want restart time %s (after observation %s)", landed.At, restartAt, observedAt)
	}
	if item := itemOf(t, h, u.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit status after restart = %s, want landed", item.Status)
	}

	got := scene.Received(t, h, assignee, 0)
	if len(got) != 1 {
		t.Fatalf("engineer-1 received %d notifications, want 1: %+v", len(got), got)
	}
	if got[0].Event != "unit-landed" || got[0].Item == nil || got[0].Item.ID != int64(parseItemID(t, u.ID)) {
		t.Fatalf("notification = %+v, want unit-landed for unit %s", got[0], u.ID)
	}
	assertRecipients(t, got[0].Recipients, []string{"engineer-1"})

	h.Kill()
	h.Restart()
	h.Settle()
	again := scene.Received(t, h, assignee, 0)
	if len(again) != 1 || again[0].Number != got[0].Number {
		t.Fatalf("notifications after second restart = %+v, want the single notification %d", again, got[0].Number)
	}
	if countEvents(eventsOf(t, h, u.ID), ledger.EventLanded) != 1 {
		t.Fatalf("unit %s has duplicate landed events after second restart", u.ID)
	}
}

// TestLandingWalkthroughExternalStepOne covers step 1 of the design-external.md
// walkthrough: moving the target tip to the registered segment writes the snapshot,
// adds the two new target commits, and appends one target-moved change
// (REQ-reconcile-015, REQ-ledger-033).
func TestLandingWalkthroughExternalStepOne(t *testing.T) {
	h := newHarness(t)
	owner, assignee := setupProject(t, h, testProject)
	taskID, _ := scene.Task(t, h, testProject, owner, "External walkthrough")
	h.Elapse(time.Minute)

	initial := readExternalState(t, h, testProject, 0)
	c10 := initial.facts.TargetHead
	if c10 == "" {
		t.Fatalf("initial target head is empty")
	}
	if len(initial.targetCommits) != 0 {
		t.Fatalf("initial target commits = %+v, want none", initial.targetCommits)
	}
	if len(initial.changes) != 0 {
		t.Fatalf("initial external changes = %+v, want none", initial.changes)
	}

	repo := h.Repo(testProject)
	u := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Two-commit segment",
		Parent: taskID,
		Until:  ledger.EventStarted,
	})
	c11 := u.Commit
	h.Settle()
	repo.Commit(repo.Path(), map[string]string{"second.txt": "second\n"})
	u.To(ledger.EventSubmitted)
	u.To(ledger.EventApproved)
	u.To(ledger.EventBoarded)
	c12 := u.Tip
	if u.Base != c10 {
		t.Fatalf("segment base = %s, want initial target head %s", u.Base, c10)
	}
	if c12 == c11 {
		t.Fatalf("segment tip %s did not advance from first unit commit", c12)
	}
	if parent := refValue(t, repo, repo.Path(), c12+"^"); parent != c11 {
		t.Fatalf("segment tip parent = %s, want %s", parent, c11)
	}

	before := readExternalState(t, h, testProject, 0)
	if before.facts.TargetHead != c10 {
		t.Fatalf("target head before landing = %s, want %s", before.facts.TargetHead, c10)
	}

	u.To(ledger.EventLanded)
	if got := refValue(t, repo, repo.Path(), "refs/remotes/origin/"+testTarget); got != c12 {
		t.Fatalf("origin/%s after landing = %s, want fetched segment tip %s", testTarget, got, c12)
	}

	after := readExternalState(t, h, testProject, 0)
	if after.facts.TargetHead != c12 {
		t.Fatalf("target head after landing = %s, want %s", after.facts.TargetHead, c12)
	}
	if after.project.Baseline != c10 {
		t.Fatalf("project baseline after fast-forward = %s, want unchanged %s", after.project.Baseline, c10)
	}
	if len(after.targetCommits) != 2 {
		t.Fatalf("target commits after landing = %+v, want %s and %s", after.targetCommits, c11, c12)
	}
	if after.targetCommits[0].Commit != c11 || after.targetCommits[1].Commit != c12 {
		t.Fatalf("target commits = %+v, want %s then %s", after.targetCommits, c11, c12)
	}
	if len(after.changes) != 1 {
		t.Fatalf("external changes after landing = %+v, want one", after.changes)
	}
	change := after.changes[0]
	if change.Seq != 1 || change.Kind != "target-moved" {
		t.Fatalf("change = %+v, want seq 1 target-moved", change)
	}
	var moved struct {
		From   string `json:"from"`
		To     string `json:"to"`
		Forced bool   `json:"forced"`
	}
	if err := json.Unmarshal(change.Data, &moved); err != nil {
		t.Fatalf("decoding target-moved change: %v", err)
	}
	if moved.From != c10 || moved.To != c12 || moved.Forced {
		t.Fatalf("target-moved data = %+v, want %s -> %s not forced", moved, c10, c12)
	}

	if item := itemOf(t, h, u.ID); item.Status != ledger.EventLanded {
		t.Fatalf("unit status after target move = %s, want landed", item.Status)
	}
	events := eventsOf(t, h, u.ID)
	if len(events) == 0 || events[len(events)-1].Event != ledger.EventLanded ||
		events[len(events)-1].By != 0 || events[len(events)-1].Commit != c12 {
		t.Fatalf("last unit event = %+v, want service landing of %s", eventsLast(events), c12)
	}
	received := scene.Received(t, h, assignee, 0)
	landedNotices := notificationsByEvent(received, "unit-landed")
	if len(landedNotices) != 1 || landedNotices[0].Item == nil || landedNotices[0].Item.ID != int64(parseItemID(t, u.ID)) {
		t.Fatalf("engineer-1 notifications = %+v, want one unit-landed for unit %s", received, u.ID)
	}
}

// TestLandingWalkthroughLedger covers the table in the design-ledger.md walkthrough:
// backfilled second submission, reassignment, dependency-met when unit 11
// lands, boarding with a merge segment, duplicate retry, and service landing
// with its duration (REQ-ledger-017, REQ-ledger-030, REQ-ledger-033).
func TestLandingWalkthroughLedger(t *testing.T) {
	h := newHarness(t)
	owner, assignee := setupProject(t, h, testProject)
	engineer2 := h.Session(testProject, "engineer-2")
	h.Settle()
	taskID, _ := scene.Task(t, h, testProject, owner, "Ledger walkthrough")

	u11 := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Unit 11",
		Parent: taskID,
		Until:  ledger.EventBoarded,
	})
	u12 := scene.NewUnit(t, h, testProject, owner, assignee, scene.Options{
		Title:  "Unit 12",
		Parent: taskID,
		DependsOn: []map[string]any{{
			"on":     u11.ID,
			"until":  string(ledger.EventLanded),
			"blocks": string(ledger.StepBoard),
			"reason": "unit 12 waits for unit 11 to land before boarding",
		}},
		Until: ledger.EventReturned,
	})

	repo := h.Repo(testProject)
	h.Settle()
	repo.Commit(repo.Path(), map[string]string{"unit12-second.txt": "second attempt\n"})
	u12.To(ledger.EventStarted)
	c2 := u12.Commit
	// The walkthrough deliberately omits the second submission; record the
	// approval directly so event 7 is approved C2 without a submitted event.
	owner.Do(t, "ledger.record", map[string]any{
		"items":  []string{u12.ID},
		"event":  string(ledger.EventApproved),
		"commit": c2,
	}, nil)

	events := eventsOf(t, h, u12.ID)
	if len(events) != 7 {
		t.Fatalf("unit %s events before backfill = %d, want 7: %v", u12.ID, len(events), eventKinds(events))
	}
	wantBefore := []ledger.Event{
		ledger.EventCreated, ledger.EventDispatched, ledger.EventStarted,
		ledger.EventSubmitted, ledger.EventReturned, ledger.EventStarted, ledger.EventApproved,
	}
	for i, want := range wantBefore {
		if events[i].Event != want {
			t.Fatalf("event %d = %s, want %s", i+1, events[i].Event, want)
		}
	}
	if events[6].Commit != c2 {
		t.Fatalf("approved event commit = %s, want %s", events[6].Commit, c2)
	}
	approvedID := events[6].ID
	approvedAt := events[6].At
	metricsBefore := metricsOf(t, h, u12.ID)
	approvedMetric, ok := findMetric(metricsBefore, "started..approved")
	if !ok {
		t.Fatalf("metrics %v missing started..approved written on approval", metricNames(metricsBefore))
	}
	if want := approvedAt.Sub(events[5].At).Seconds(); approvedMetric.Value != want {
		t.Fatalf("started..approved duration = %v, want %v", approvedMetric.Value, want)
	}

	seqBeforeBackfill := lastChangeSeq(t, h)
	backfill := recordLedger(t, assignee, map[string]any{
		"items":  []string{u12.ID},
		"event":  string(ledger.EventSubmitted),
		"commit": c2,
		"before": approvedID,
	})
	if backfill.Records[0].Duplicate {
		t.Fatalf("backfilled submitted event was reported as duplicate")
	}
	h.Settle()
	events = eventsOf(t, h, u12.ID)
	if len(events) != 8 {
		t.Fatalf("unit %s events after backfill = %d, want 8", u12.ID, len(events))
	}
	for i := 0; i < 6; i++ {
		if events[i].Event != wantBefore[i] {
			t.Fatalf("event %d changed after backfill: %s, want %s", i+1, events[i].Event, wantBefore[i])
		}
	}
	if events[6].Event != ledger.EventSubmitted || events[6].Commit != c2 || !events[6].Backfilled {
		t.Fatalf("backfilled event = %+v, want backfilled submitted of %s", events[6], c2)
	}
	if events[7].Event != ledger.EventApproved || events[7].ID != approvedID || events[7].Commit != c2 {
		t.Fatalf("approved event after backfill = %+v, want original event %d", events[7], approvedID)
	}
	if item := itemOf(t, h, u12.ID); item.Status != ledger.EventApproved {
		t.Fatalf("unit status after backfill = %s, want approved", item.Status)
	}
	backfillChanges := changesAfter(t, h, seqBeforeBackfill)
	backfillChange, ok := findItemEventChange(t, backfillChanges, u12.ID, ledger.EventSubmitted)
	if !ok {
		t.Fatalf("changes after backfill = %+v, want submitted event change of unit %s", backfillChanges, u12.ID)
	}
	if backfillChange.Item != parseItemID(t, u12.ID) || backfillChange.Kind != ledger.ChangeEvent {
		t.Fatalf("backfill event change = %+v, want event change of unit %s", backfillChange, u12.ID)
	}
	var eventData ledger.EventData
	if err := json.Unmarshal(backfillChange.Data, &eventData); err != nil {
		t.Fatalf("decoding backfill change data: %v", err)
	}
	if eventData.Event != ledger.EventSubmitted || !eventData.Backfilled {
		t.Fatalf("backfill change data = %+v, want submitted with backfilled true", eventData)
	}
	var sizedChanges []ledger.Change
	for _, change := range backfillChanges {
		if change.Kind == ledger.ChangeEventSized {
			sizedChanges = append(sizedChanges, change)
		}
	}
	if len(sizedChanges) != 1 {
		t.Fatalf("event-sized changes after backfill = %+v, want exactly one", sizedChanges)
	}
	if sizedChanges[0].Item != parseItemID(t, u12.ID) || sizedChanges[0].Ref != backfill.Records[0].EventID {
		t.Fatalf("event-sized change = %+v, want unit %s event %d", sizedChanges[0], u12.ID, backfill.Records[0].EventID)
	}
	if metricsAfter := metricsOf(t, h, u12.ID); !metricSnapshotsEqual(metricsBefore, metricsAfter) {
		t.Fatalf("backfill changed metrics: before %+v, after %+v", metricsBefore, metricsAfter)
	}

	h.Elapse(time.Minute)
	dispatchAt := h.Clock().Now().UTC()
	if !dispatchAt.After(approvedAt) {
		t.Fatalf("clock after elapse = %s, want after approved time %s", dispatchAt, approvedAt)
	}
	owner.Do(t, "ledger.record", map[string]any{
		"items":    []string{u12.ID},
		"event":    string(ledger.EventDispatched),
		"assignee": "engineer-2",
	}, nil)
	engineer2ID := sessionByName(t, h, "engineer-2").ID
	item := itemOf(t, h, u12.ID)
	if item.Status != ledger.EventApproved || item.Assignee != engineer2ID {
		t.Fatalf("unit after reassignment = %+v, want approved assigned to engineer-2 (%d)", item, engineer2ID)
	}
	if !item.StepStartedAt.Equal(dispatchAt) {
		t.Fatalf("StepStartedAt after reassignment = %s, want dispatch time %s", item.StepStartedAt, dispatchAt)
	}
	events = eventsOf(t, h, u12.ID)
	if len(events) != 9 || events[8].Event != ledger.EventDispatched || events[8].Assignee != engineer2ID {
		t.Fatalf("events after reassignment = %v, want dispatched to engineer-2 as event 9", eventKinds(events))
	}

	seqBeforeUnit11Landing := lastChangeSeq(t, h)
	h.Settle()
	repo.Land(u11.Segment)
	h.Elapse(time.Minute)
	events11 := eventsOf(t, h, u11.ID)
	if len(events11) == 0 || events11[len(events11)-1].Event != ledger.EventLanded || events11[len(events11)-1].By != 0 {
		t.Fatalf("unit 11 last event = %+v, want service landing", eventsLast(events11))
	}
	if waiter := itemOf(t, h, u12.ID); waiter.Status != ledger.EventApproved {
		t.Fatalf("unit 12 status after unit 11 landed = %s, want approved", waiter.Status)
	}
	if events12 := eventsOf(t, h, u12.ID); len(events12) != 9 {
		t.Fatalf("unit 12 events changed when unit 11 landed: %d, want 9", len(events12))
	}
	if !stepMetOf(t, h, u12.ID, ledger.StepBoard) {
		t.Fatalf("unit 12 board step is not met after unit 11 lands")
	}
	dependencyChange := findDependencyChange(t, changesAfter(t, h, seqBeforeUnit11Landing), u12.ID)
	if dependencyChange.Kind != ledger.ChangeDependencyMet {
		t.Fatalf("dependency change = %+v, want dependency-met", dependencyChange)
	}
	var depData ledger.DependencyData
	if err := json.Unmarshal(dependencyChange.Data, &depData); err != nil {
		t.Fatalf("decoding dependency change: %v", err)
	}
	if depData.Step != ledger.StepBoard || depData.CausedByItem != parseItemID(t, u11.ID) || depData.CausedByEvent != ledger.EventLanded {
		t.Fatalf("dependency change data = %+v, want board met by unit 11 landed", depData)
	}

	h.Settle()
	targetHead := repo.RemoteHeads()[testTarget]
	if targetHead != u11.Tip {
		t.Fatalf("target head after unit 11 landing = %s, want %s", targetHead, u11.Tip)
	}
	segment := "train/main/walkthrough-12"
	segmentTip, _ := buildSegmentBranch(t, h, testProject, repo.Path(), segment, targetHead, u12.Commit)
	boarded := recordBoarded(t, engineer2, u12.ID, segment, segmentTip, targetHead)
	boardedID := boarded.Records[0].EventID
	boardedAt := h.Clock().Now().UTC()
	item = itemOf(t, h, u12.ID)
	if item.Status != ledger.EventBoarded {
		t.Fatalf("unit status after boarding = %s, want boarded", item.Status)
	}
	events = eventsOf(t, h, u12.ID)
	if len(events) != 10 || events[9].Event != ledger.EventBoarded || events[9].By != engineer2ID {
		t.Fatalf("events after boarding = %v, want event 10 boarded by engineer-2", eventKinds(events))
	}
	boardEvent := events[9]
	if boardEvent.ID != ledger.EventID(boardedID) {
		t.Fatalf("boarded event ID = %d, want %d", boardEvent.ID, boardedID)
	}
	if boardEvent.Commit != segmentTip || boardEvent.Base != targetHead || boardEvent.Branch != segment {
		t.Fatalf("boarded event = %+v, want branch %s tip %s base %s", boardEvent, segment, segmentTip, targetHead)
	}
	if boardEvent.BoardMet == nil || !*boardEvent.BoardMet {
		t.Fatalf("boarded event BoardMet = %v, want true", boardEvent.BoardMet)
	}
	metrics := metricsOf(t, h, u12.ID)
	approvedBoarded, ok := findMetric(metrics, "approved..boarded")
	if !ok {
		t.Fatalf("metrics %v missing approved..boarded", metricNames(metrics))
	}
	if got, want := approvedBoarded.Value, boardedAt.Sub(approvedAt).Seconds(); got != want {
		t.Fatalf("approved..boarded duration = %v, want %v", got, want)
	}

	retry := recordBoarded(t, engineer2, u12.ID, segment, segmentTip, targetHead)
	if !retry.Records[0].Duplicate || retry.Records[0].EventID != boardedID {
		t.Fatalf("retry record = %+v, want duplicate of event %d", retry.Records[0], boardedID)
	}
	if eventsAfterRetry := eventsOf(t, h, u12.ID); len(eventsAfterRetry) != 10 {
		t.Fatalf("events after duplicate retry = %d, want 10", len(eventsAfterRetry))
	}

	seqBeforeLanding := lastChangeSeq(t, h)
	h.Settle()
	repo.Land(segment)
	h.Elapse(time.Minute)
	landedAt := h.Clock().Now().UTC()
	item = itemOf(t, h, u12.ID)
	if item.Status != ledger.EventLanded {
		t.Fatalf("unit status after landing = %s, want landed", item.Status)
	}
	events = eventsOf(t, h, u12.ID)
	if len(events) != 11 || events[10].Event != ledger.EventLanded || events[10].By != 0 {
		t.Fatalf("events after landing = %v, want event 11 landed without recorder", eventKinds(events))
	}
	if events[10].Commit != segmentTip {
		t.Fatalf("landed event commit = %s, want segment tip %s", events[10].Commit, segmentTip)
	}
	metrics = metricsOf(t, h, u12.ID)
	boardedLanded, ok := findMetric(metrics, "boarded..landed")
	if !ok {
		t.Fatalf("metrics %v missing boarded..landed", metricNames(metrics))
	}
	if got, want := boardedLanded.Value, landedAt.Sub(boardedAt).Seconds(); got != want {
		t.Fatalf("boarded..landed duration = %v, want %v", got, want)
	}
	landingChanges := changesAfter(t, h, seqBeforeLanding)
	landedChange, found := findItemEventChange(t, landingChanges, u12.ID, ledger.EventLanded)
	if !found {
		t.Fatalf("changes after landing = %+v, want event change of unit %s landed", landingChanges, u12.ID)
	}
	if landedChange.Kind != ledger.ChangeEvent {
		t.Fatalf("landing change kind = %s, want event", landedChange.Kind)
	}
}

func countEvents(events []ledger.EventRecord, event ledger.Event) int {
	count := 0
	for _, record := range events {
		if record.Event == event {
			count++
		}
	}
	return count
}

func eventKinds(events []ledger.EventRecord) []ledger.Event {
	out := make([]ledger.Event, len(events))
	for i, event := range events {
		out[i] = event.Event
	}
	return out
}

func eventsLast(events []ledger.EventRecord) ledger.EventRecord {
	if len(events) == 0 {
		return ledger.EventRecord{}
	}
	return events[len(events)-1]
}

func findDependencyChange(t *testing.T, changes []ledger.Change, itemID string) ledger.Change {
	t.Helper()
	item := parseItemID(t, itemID)
	for _, change := range changes {
		if change.Item == item && (change.Kind == ledger.ChangeDependencyMet || change.Kind == ledger.ChangeDependencyUnmet) {
			return change
		}
	}
	t.Fatalf("no dependency change for unit %s in changes %+v", itemID, changes)
	return ledger.Change{}
}

func findItemEventChange(t *testing.T, changes []ledger.Change, itemID string, event ledger.Event) (ledger.Change, bool) {
	t.Helper()
	item := parseItemID(t, itemID)
	for _, change := range changes {
		if change.Item != item || change.Kind != ledger.ChangeEvent {
			continue
		}
		var data ledger.EventData
		if err := json.Unmarshal(change.Data, &data); err != nil {
			continue
		}
		if data.Event == event {
			return change, true
		}
	}
	return ledger.Change{}, false
}

func findMetric(metrics []ledger.Metric, name string) (ledger.Metric, bool) {
	for _, metric := range metrics {
		if metric.Name == name {
			return metric, true
		}
	}
	return ledger.Metric{}, false
}

func metricNames(metrics []ledger.Metric) []string {
	out := make([]string, len(metrics))
	for i, metric := range metrics {
		out[i] = metric.Name
	}
	return out
}

func metricSnapshotsEqual(before, after []ledger.Metric) bool {
	if len(before) != len(after) {
		return false
	}
	type snapshot struct {
		name  string
		value float64
	}
	makeSet := func(metrics []ledger.Metric) []snapshot {
		out := make([]snapshot, len(metrics))
		for i, metric := range metrics {
			out[i] = snapshot{name: metric.Name, value: metric.Value}
		}
		return out
	}
	return slices.Equal(makeSet(before), makeSet(after))
}

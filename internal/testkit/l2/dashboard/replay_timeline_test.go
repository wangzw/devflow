package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
)

type replayItemViewWire struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Title  string  `json:"title"`
	Issue  *string `json:"issue"`
	Status string  `json:"status"`
}

type replayItemWire struct {
	ID     int64               `json:"id"`
	Kind   string              `json:"kind"`
	Title  string              `json:"title"`
	Issue  *string             `json:"issue"`
	Status string              `json:"status"`
	Parent *replayItemViewWire `json:"parent"`
}

type replayStateWire struct {
	Item   replayItemViewWire `json:"item"`
	Status string             `json:"status"`
	Since  time.Time          `json:"since"`
	Rework bool               `json:"rework"`
}

type replayCauseWire struct {
	Kind         string              `json:"kind"`
	ID           int64               `json:"id"`
	Text         string              `json:"text"`
	Deleted      bool                `json:"deleted"`
	Item         *replayItemViewWire `json:"item"`
	Event        *string             `json:"event"`
	Question     *string             `json:"question"`
	QuestionHTML *string             `json:"question_html"`
	WaitKind     *string             `json:"wait_kind"`
	Reason       *string             `json:"reason"`
	ReasonHTML   *string             `json:"reason_html"`
}

func (c replayCauseWire) showFields() replayCauseWire {
	return replayCauseWire{Kind: c.Kind, ID: c.ID, Text: c.Text, Deleted: c.Deleted}
}

func replayShowFields(causes []replayCauseWire) []replayCauseWire {
	out := make([]replayCauseWire, 0, len(causes))
	for _, cause := range causes {
		out = append(out, cause.showFields())
	}
	return out
}

func replayStringPointerEqual(got *string, want string) bool {
	return got != nil && *got == want
}

type replayEventWire struct {
	ID          int64              `json:"id"`
	At          time.Time          `json:"at"`
	OccurredAt  *time.Time         `json:"occurred_at"`
	DisplayAt   time.Time          `json:"display_at"`
	By          string             `json:"by"`
	Item        replayItemViewWire `json:"item"`
	Event       string             `json:"event"`
	Commit      string             `json:"commit"`
	Note        string             `json:"note"`
	NoteHTML    string             `json:"note_html"`
	Reason      string             `json:"reason"`
	ReasonHTML  string             `json:"reason_html"`
	Causes      []replayCauseWire  `json:"causes"`
	CorrectedAt *time.Time         `json:"corrected_at"`
	Backfilled  bool               `json:"backfilled"`
}

type replayEventCursorWire struct {
	DisplayAt time.Time `json:"display_at"`
	ID        int64     `json:"id"`
}

type replayWaitWire struct {
	ID              int64               `json:"id"`
	Item            *replayItemViewWire `json:"item"`
	Kind            string              `json:"kind"`
	WaitedSession   *string             `json:"waited_session"`
	WaitedItem      *replayItemViewWire `json:"waited_item"`
	Reason          string              `json:"reason"`
	ReasonHTML      string              `json:"reason_html"`
	StartedAt       time.Time           `json:"started_at"`
	StartedBy       string              `json:"started_by"`
	StartOccurredAt *time.Time          `json:"start_occurred_at"`
	EndedAt         *time.Time          `json:"ended_at"`
	EndedBy         *string             `json:"ended_by"`
	EndedHow        *string             `json:"ended_how"`
	EndOccurredAt   *time.Time          `json:"end_occurred_at"`
}

type replayPendingWire struct {
	ID             int64               `json:"id"`
	Item           *replayItemViewWire `json:"item"`
	Kind           string              `json:"kind"`
	Question       string              `json:"question"`
	QuestionHTML   string              `json:"question_html"`
	Context        string              `json:"context"`
	Options        []string            `json:"options"`
	Recommendation string              `json:"recommendation"`
	By             string              `json:"by"`
	At             time.Time           `json:"at"`
	Resolution     *string             `json:"resolution"`
	ResolutionHTML *string             `json:"resolution_html"`
	ResolvedBy     *string             `json:"resolved_by"`
	ResolvedAt     *time.Time          `json:"resolved_at"`
}

type replayCorrectionWire struct {
	At      time.Time                  `json:"at"`
	By      string                     `json:"by"`
	Why     string                     `json:"why"`
	WhyHTML string                     `json:"why_html"`
	Before  map[string]json.RawMessage `json:"before"`
}

type replayDecisionWire struct {
	ID           int64                  `json:"id"`
	Source       string                 `json:"source"`
	Question     string                 `json:"question"`
	QuestionHTML string                 `json:"question_html"`
	Options      []string               `json:"options"`
	Choice       string                 `json:"choice"`
	ChoiceHTML   string                 `json:"choice_html"`
	Reason       string                 `json:"reason"`
	ReasonHTML   string                 `json:"reason_html"`
	Undo         string                 `json:"undo"`
	By           string                 `json:"by"`
	At           time.Time              `json:"at"`
	Corrections  []replayCorrectionWire `json:"corrections"`
}

type replayAnomalyWire struct {
	ID                int64               `json:"id"`
	Kind              string              `json:"kind"`
	Item              *replayItemViewWire `json:"item"`
	Text              string              `json:"text"`
	Recipients        []string            `json:"recipients"`
	RaisedAt          time.Time           `json:"raised_at"`
	DismissedAt       *time.Time          `json:"dismissed_at"`
	DismissReason     *string             `json:"dismiss_reason"`
	DismissReasonHTML *string             `json:"dismiss_reason_html"`
	DismissDecision   *int64              `json:"dismiss_decision"`
	ClearedAt         *time.Time          `json:"cleared_at"`
}

type replayGapWire struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type replayTokensWire struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheCreation int64 `json:"cache_creation"`
	Sum           int64 `json:"sum"`
}

type replayBucketWire struct {
	Start         time.Time        `json:"start"`
	ActiveSeconds float64          `json:"active_seconds"`
	Requests      int              `json:"requests"`
	Errors        int              `json:"errors"`
	ToolCalls     int              `json:"tool_calls"`
	ToolFailures  int              `json:"tool_failures"`
	Compactions   int              `json:"compactions"`
	Subagents     int              `json:"subagents"`
	Tokens        replayTokensWire `json:"tokens"`
}

type replayDayWire struct {
	Day           string           `json:"day"`
	ActiveSeconds float64          `json:"active_seconds"`
	Requests      int              `json:"requests"`
	Errors        int              `json:"errors"`
	ToolCalls     int              `json:"tool_calls"`
	ToolFailures  int              `json:"tool_failures"`
	Compactions   int              `json:"compactions"`
	Subagents     int              `json:"subagents"`
	Tokens        replayTokensWire `json:"tokens"`
}

type replaySessionWire struct {
	Session string             `json:"session"`
	Buckets []replayBucketWire `json:"buckets"`
	Days    []replayDayWire    `json:"days"`
}

type replayDropWire struct {
	Day    string `json:"day"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type replayResponseWire struct {
	Now           time.Time              `json:"now"`
	From          time.Time              `json:"from"`
	To            time.Time              `json:"to"`
	Projects      []string               `json:"projects"`
	BucketSeconds int                    `json:"bucket_seconds"`
	RawSince      time.Time              `json:"raw_since"`
	Items         []replayItemWire       `json:"items"`
	Initial       []replayStateWire      `json:"initial"`
	Events        []replayEventWire      `json:"events"`
	Next          *replayEventCursorWire `json:"next"`
	Waits         []replayWaitWire       `json:"waits"`
	Pendings      []replayPendingWire    `json:"pendings"`
	Decisions     []replayDecisionWire   `json:"decisions"`
	Anomalies     []replayAnomalyWire    `json:"anomalies"`
	Gaps          []replayGapWire        `json:"gaps"`
	Sessions      []replaySessionWire    `json:"sessions"`
	SessionsNext  *string                `json:"sessions_next"`
	Drops         []replayDropWire       `json:"drops"`
}

type replayShowEventWire struct {
	ID         int64             `json:"id"`
	At         time.Time         `json:"at"`
	By         string            `json:"by"`
	Event      string            `json:"event"`
	Commit     string            `json:"commit"`
	Note       string            `json:"note"`
	NoteHTML   string            `json:"note_html"`
	Reason     string            `json:"reason"`
	ReasonHTML string            `json:"reason_html"`
	Causes     []replayCauseWire `json:"causes"`
	OccurredAt *time.Time        `json:"occurred_at"`
	Backfilled bool              `json:"backfilled"`
}

type replayShowWire struct {
	Events    []replayShowEventWire    `json:"events"`
	Decisions []replayShowDecisionWire `json:"decisions"`
}

type replayShowDecisionWire struct {
	ID          int64                  `json:"id"`
	Corrections []replayCorrectionWire `json:"corrections"`
}

type replayRecordResultWire struct {
	EventID   int64              `json:"event_id"`
	At        time.Time          `json:"at"`
	Event     string             `json:"event"`
	Duplicate bool               `json:"duplicate"`
	Item      replayItemViewWire `json:"item"`
}

type replayRecordOutputWire struct {
	Records []replayRecordResultWire `json:"records"`
}

func replayGet(t *testing.T, baseURL string, project string, from, to time.Time) replayResponseWire {
	t.Helper()
	params := url.Values{}
	if project != "" {
		params.Set("project", project)
	}
	params.Set("from", from.UTC().Format(time.RFC3339Nano))
	params.Set("to", to.UTC().Format(time.RFC3339Nano))
	target := baseURL + "/api/v1/replay?" + params.Encode()
	resp, err := http.Get(target)
	if err != nil {
		t.Fatalf("replay: GET %s: %v", target, err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("replay: reading %s: %v", target, readErr)
	}
	if closeErr != nil {
		t.Errorf("replay: closing %s: %v", target, closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replay: GET %s answered %d: %s", target, resp.StatusCode, raw)
	}
	var out replayResponseWire
	dataDecodeStrict(t, raw, &out)
	return out
}

func replayShow(t *testing.T, s *testkit.FakeSession, itemID int64) replayShowWire {
	t.Helper()
	var out replayShowWire
	dataDoJSON(t, s, "ledger.show", map[string]any{"item": strconv.FormatInt(itemID, 10)}, &out)
	return out
}

func replayCreateItem(t *testing.T, s *testkit.FakeSession, project, reason string, item map[string]any) int64 {
	t.Helper()
	body := map[string]any{"project": project, "items": []map[string]any{item}}
	if reason != "" {
		body["reason"] = reason
	}
	var out dataCreateOutput
	dataDoJSON(t, s, "ledger.create", body, &out)
	if len(out.Items) != 1 || out.Items[0].ID == 0 {
		t.Fatalf("replay: ledger.create %v returned %+v, want one item", item, out.Items)
	}
	return out.Items[0].ID
}

func replayRecord(t *testing.T, s *testkit.FakeSession, event string, ids []int64, extra map[string]any) []replayRecordResultWire {
	t.Helper()
	refs := make([]string, len(ids))
	for i, id := range ids {
		refs[i] = strconv.FormatInt(id, 10)
	}
	args := map[string]any{"items": refs, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	var out replayRecordOutputWire
	dataDoJSON(t, s, "ledger.record", args, &out)
	if len(out.Records) != len(ids) {
		t.Fatalf("replay: ledger.record %s returned %d records, want %d: %+v", event, len(out.Records), len(ids), out.Records)
	}
	for i, rec := range out.Records {
		if rec.EventID == 0 || rec.Duplicate {
			t.Fatalf("replay: ledger.record %s record %d = %+v, want new event", event, i, rec)
		}
	}
	return out.Records
}

func replayRecordOne(t *testing.T, s *testkit.FakeSession, event string, id int64, extra map[string]any) replayRecordResultWire {
	t.Helper()
	records := replayRecord(t, s, event, []int64{id}, extra)
	return records[0]
}

func replayPlanMetrics() []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": 1},
		{"name": "plan-code-lines", "value": 0},
		{"name": "plan-review-lines", "value": 0},
		{"name": "plan-files", "value": 0},
	}
}

type replayWaitWriteWire struct {
	Wait struct {
		ID        int64      `json:"id"`
		Kind      string     `json:"kind"`
		StartedAt time.Time  `json:"started_at"`
		EndedAt   *time.Time `json:"ended_at"`
	} `json:"wait"`
	Duplicate bool `json:"duplicate"`
}

func replayStartWait(t *testing.T, s *testkit.FakeSession, args map[string]any) (int64, time.Time) {
	t.Helper()
	var out replayWaitWriteWire
	dataDoJSON(t, s, "ledger.start_wait", args, &out)
	if out.Duplicate || out.Wait.ID == 0 {
		t.Fatalf("replay: ledger.start_wait %v returned %+v, want a new wait", args, out)
	}
	return out.Wait.ID, out.Wait.StartedAt
}

func replayEndWait(t *testing.T, s *testkit.FakeSession, id int64) time.Time {
	t.Helper()
	var out replayWaitWriteWire
	dataDoJSON(t, s, "ledger.end_wait", map[string]any{"wait": id}, &out)
	if out.Duplicate || out.Wait.ID != id || out.Wait.EndedAt == nil {
		t.Fatalf("replay: ledger.end_wait %d returned %+v, want ended wait", id, out)
	}
	return *out.Wait.EndedAt
}

func replayAdvance(t *testing.T, h *testkit.Harness, d time.Duration) {
	t.Helper()
	h.Settle()
	h.Clock().Advance(d)
	h.Settle()
}

func replayAdvanceTo(t *testing.T, h *testkit.Harness, target time.Time) {
	t.Helper()
	h.Settle()
	now := h.Clock().Now()
	if target.Before(now) {
		t.Fatalf("replay: target %s is before clock %s", target, now)
	}
	if target.After(now) {
		h.Clock().Advance(target.Sub(now))
		h.Settle()
	}
}

func replayFindItem(t *testing.T, items []replayItemWire, id int64) replayItemWire {
	t.Helper()
	for _, item := range items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("replay: item %d not found in %+v", id, items)
	return replayItemWire{}
}

func replayFindEvent(t *testing.T, events []replayEventWire, id int64) replayEventWire {
	t.Helper()
	for _, event := range events {
		if event.ID == id {
			return event
		}
	}
	t.Fatalf("replay: event %d not found in %+v", id, events)
	return replayEventWire{}
}

func replayShowEvent(t *testing.T, show replayShowWire, eventID int64) replayShowEventWire {
	t.Helper()
	for _, event := range show.Events {
		if event.ID == eventID {
			return event
		}
	}
	t.Fatalf("replay: show event %d not found in %+v", eventID, show.Events)
	return replayShowEventWire{}
}

func replayRequireCausesMatchShow(t *testing.T, what string, got []replayCauseWire, show replayShowEventWire) {
	t.Helper()
	if got == nil {
		t.Fatalf("replay: %s causes = null, want array", what)
	}
	want := show.Causes
	if want == nil {
		want = []replayCauseWire{}
	}
	if !reflect.DeepEqual(replayShowFields(got), replayShowFields(want)) {
		t.Errorf("replay: %s causes = %+v, ledger.show causes = %+v", what, got, want)
	}
}

func replayFindWait(t *testing.T, waits []replayWaitWire, id int64) replayWaitWire {
	t.Helper()
	for _, wait := range waits {
		if wait.ID == id {
			return wait
		}
	}
	t.Fatalf("replay: wait %d not found in %+v", id, waits)
	return replayWaitWire{}
}

func replayFindPending(t *testing.T, pendings []replayPendingWire, id int64) replayPendingWire {
	t.Helper()
	for _, pending := range pendings {
		if pending.ID == id {
			return pending
		}
	}
	t.Fatalf("replay: pending %d not found in %+v", id, pendings)
	return replayPendingWire{}
}

func replayFindDecision(t *testing.T, decisions []replayDecisionWire, id int64) replayDecisionWire {
	t.Helper()
	for _, decision := range decisions {
		if decision.ID == id {
			return decision
		}
	}
	t.Fatalf("replay: decision %d not found in %+v", id, decisions)
	return replayDecisionWire{}
}

func replaySessionNames(entries []replaySessionWire) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Session)
	}
	return out
}

// TestReplayTimelineEventCauses covers design-testing.md fixed cases 231 and 232.
func TestReplayTimelineEventCauses(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = time.Minute
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()

	architect := h.Session(dataApp, "architect-a")
	engineer1 := h.Session(dataApp, "engineer-1")
	engineer2 := h.Session(dataApp, "engineer-2")
	h.Settle()

	t0 := h.Clock().Now()
	task := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "task", "title": "Replay task 9"})
	taskRef := strconv.FormatInt(task, 10)
	unit17 := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "unit", "title": "Unit 17 landed by service", "parent": taskRef})
	unit18 := replayCreateItem(t, architect, dataApp, "", map[string]any{
		"kind": "unit", "title": "Unit 18 waits for 17", "parent": taskRef,
		"depends_on": []map[string]any{{
			"on": strconv.FormatInt(unit17, 10), "until": "landed", "blocks": "start", "reason": "wait for unit 17 landing",
		}},
	})
	unit20 := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "unit", "title": "Unit 20 deleted cause", "parent": taskRef})
	unit23 := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "unit", "title": "Unit 23 decision cause", "parent": taskRef})
	unit24 := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "unit", "title": "Unit 24 pending cause", "parent": taskRef})
	unit15 := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "unit", "title": "Unit 15 wait cause", "parent": taskRef})
	targetUnit := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "unit", "title": "Deleted cause target"})

	for _, id := range []int64{unit18, unit20, unit23, unit24, unit15} {
		replayRecordOne(t, architect, "dispatched", id, map[string]any{"assignee": "engineer-1"})
	}
	targetStarted := replayRecordOne(t, engineer1, "started", targetUnit, nil)

	decisionID := dataDecide(t, architect, map[string]any{
		"project":  dataApp,
		"item":     strconv.FormatInt(unit23, 10),
		"source":   "user",
		"question": "Replay user decision for unit 23?",
		"choice":   "Proceed",
	})
	pendingID := dataRaise(t, architect, map[string]any{
		"project":  dataApp,
		"item":     strconv.FormatInt(unit24, 10),
		"kind":     "decision",
		"question": "Replay pending for unit 24?",
		"context":  "Pending context for unit 24",
		"options":  []string{"Yes", "No"},
	})
	dataAdvance(t, h, time.Minute)
	dataResolve(t, architect, pendingID, "Yes")

	from := t0.Add(5 * time.Minute)
	replayAdvanceTo(t, h, from)

	dataLandUnit(t, h, dataApp, unit17, "replay-timeline-17", "replay-17.txt", architect)
	landedAt := h.Clock().Now()
	for _, event := range replayShow(t, architect, unit17).Events {
		if event.Event == "landed" {
			landedAt = event.At
			break
		}
	}

	targetStartedID := targetStarted.EventID

	replayAdvanceTo(t, h, landedAt.Add(2*time.Minute))
	replayRecordOne(t, architect, "dispatched", unit18, map[string]any{"assignee": "engineer-2"})
	unit18Started := replayRecordOne(t, engineer2, "started", unit18, nil)

	replayAdvanceTo(t, h, landedAt.Add(3*time.Minute))
	unit20Started := replayRecordOne(t, engineer1, "started", unit20, map[string]any{
		"causes": []map[string]any{{"kind": "event", "id": targetStartedID}},
	})

	replayAdvanceTo(t, h, landedAt.Add(4*time.Minute))
	dataDoJSON(t, architect, "ledger.delete", map[string]any{
		"event":  targetStartedID,
		"reason": "that cause event was recorded by mistake",
	}, nil)

	replayAdvanceTo(t, h, landedAt.Add(5*time.Minute))
	taskCompleted := replayRecordOne(t, architect, "completed", task, map[string]any{"note": "Replay task is done"})

	replayAdvanceTo(t, h, landedAt.Add(6*time.Minute))
	unit23Started := replayRecordOne(t, engineer1, "started", unit23, map[string]any{
		"causes": []map[string]any{{"kind": "decision", "id": decisionID}},
	})
	unit24Started := replayRecordOne(t, engineer1, "started", unit24, map[string]any{
		"causes": []map[string]any{{"kind": "pending", "id": pendingID}},
	})

	replayAdvanceTo(t, h, landedAt.Add(7*time.Minute))
	waitID, waitStartedAt := replayStartWait(t, engineer1, map[string]any{
		"item": strconv.FormatInt(unit15, 10), "kind": "load", "reason": "waiting for machine load in timeline",
	})
	replayAdvanceTo(t, h, landedAt.Add(8*time.Minute))
	unit15Started := replayRecordOne(t, engineer1, "started", unit15, map[string]any{
		"causes": []map[string]any{{"kind": "wait", "id": waitID}},
	})

	to := landedAt.Add(10 * time.Minute)
	replayAdvanceTo(t, h, to)

	resp := replayGet(t, h.URL(), dataApp, from, to)
	if !resp.Now.Equal(to) {
		t.Errorf("replay now = %s, want %s", resp.Now, to)
	}

	show17 := replayShow(t, architect, unit17)
	var boardedID int64
	for _, event := range show17.Events {
		if event.Event == "boarded" {
			boardedID = event.ID
		}
	}
	if boardedID == 0 {
		t.Fatalf("replay: unit 17 has no boarded event: %+v", show17.Events)
	}
	show18 := replayShow(t, architect, unit18)
	show20 := replayShow(t, architect, unit20)
	show23 := replayShow(t, architect, unit23)
	show24 := replayShow(t, architect, unit24)
	show15 := replayShow(t, architect, unit15)
	showTask := replayShow(t, architect, task)

	started18 := replayFindEvent(t, resp.Events, unit18Started.EventID)
	if started18.Event != "started" || started18.By != "engineer-2" || started18.Item.ID != unit18 ||
		started18.OccurredAt != nil || started18.Backfilled || !started18.DisplayAt.Equal(started18.At) {
		t.Errorf("unit 18 started event = %+v", started18)
	}
	if started18.Causes == nil || len(started18.Causes) != 0 {
		t.Errorf("unit 18 started causes = %#v, want empty array", started18.Causes)
	}
	replayRequireCausesMatchShow(t, "unit 18 started", started18.Causes, replayShowEvent(t, show18, unit18Started.EventID))

	completed := replayFindEvent(t, resp.Events, taskCompleted.EventID)
	if completed.Event != "completed" || completed.Item.ID != task || completed.OccurredAt != nil {
		t.Errorf("task completed event = %+v", completed)
	}
	if completed.Causes == nil || len(completed.Causes) != 0 {
		t.Errorf("task completed causes = %#v, want empty array", completed.Causes)
	}
	replayRequireCausesMatchShow(t, "task completed", completed.Causes, replayShowEvent(t, showTask, taskCompleted.EventID))

	landed := replayFindEvent(t, resp.Events, show17EventID(t, show17, "landed"))
	if landed.Event != "landed" || landed.By != "service" || landed.Item.ID != unit17 || landed.Item.Status != "Landed" {
		t.Errorf("unit 17 landed event = %+v", landed)
	}
	if len(landed.Causes) != 1 || landed.Causes[0].Kind != "event" || landed.Causes[0].ID != boardedID ||
		landed.Causes[0].Deleted {
		t.Errorf("unit 17 landed causes = %+v, want boarded event %d", landed.Causes, boardedID)
	}
	if cause := landed.Causes[0]; cause.Item == nil || cause.Item.ID != unit17 || cause.Item.Title != "Unit 17 landed by service" || cause.Item.Status != "Landed" ||
		!replayStringPointerEqual(cause.Event, "boarded") || cause.Question != nil || cause.WaitKind != nil || cause.Reason != nil {
		t.Errorf("unit 17 landed cause = %+v, want item %d and event boarded", cause, unit17)
	}
	showLanded := replayShowEvent(t, show17, landed.ID)
	replayRequireCausesMatchShow(t, "unit 17 landed", landed.Causes, showLanded)
	if showLanded.By != "service" {
		t.Errorf("ledger.show unit 17 landed by = %q, want service", showLanded.By)
	}

	started20 := replayFindEvent(t, resp.Events, unit20Started.EventID)
	if len(started20.Causes) != 1 || started20.Causes[0].Kind != "event" ||
		started20.Causes[0].ID != targetStartedID || !started20.Causes[0].Deleted {
		t.Errorf("unit 20 started causes = %+v, want deleted event %d", started20.Causes, targetStartedID)
	}
	wantDeletedCauseText := fmt.Sprintf("Unit %d (%s) In progress", targetUnit, dataApp)
	if len(started20.Causes) != 1 || started20.Causes[0].Text != wantDeletedCauseText {
		t.Errorf("unit 20 cause text = %+v, want %q", started20.Causes, wantDeletedCauseText)
	}
	if cause := started20.Causes[0]; cause.Item == nil || cause.Item.ID != targetUnit || cause.Item.Title != "Deleted cause target" || !replayStringPointerEqual(cause.Event, "started") {
		t.Errorf("unit 20 cause = %+v, want item %d and event started", cause, targetUnit)
	}
	replayRequireCausesMatchShow(t, "unit 20 started", started20.Causes, replayShowEvent(t, show20, unit20Started.EventID))
	if targetStarted.EventID == 0 || !targetStarted.At.Before(from) {
		t.Errorf("target cause event at %s, want before period start %s", targetStarted.At, from)
	}

	checkCausedStart := func(name string, event replayRecordResultWire, wantKind string, wantID int64, show replayShowWire) {
		t.Helper()
		got := replayFindEvent(t, resp.Events, event.EventID)
		if got.Event != "started" || len(got.Causes) != 1 || got.Causes[0].Kind != wantKind ||
			got.Causes[0].ID != wantID || got.Causes[0].Deleted {
			t.Errorf("%s causes = %+v, want kind %s id %d", name, got.Causes, wantKind, wantID)
		}
		replayRequireCausesMatchShow(t, name, got.Causes, replayShowEvent(t, show, event.EventID))
	}
	checkCausedStart("unit 23 started", unit23Started, "decision", decisionID, show23)
	checkCausedStart("unit 24 started", unit24Started, "pending", pendingID, show24)
	checkCausedStart("unit 15 started", unit15Started, "wait", waitID, show15)
	checkCauseFields := func(name string, event replayRecordResultWire, check func(cause replayCauseWire) bool) {
		t.Helper()
		cause := replayFindEvent(t, resp.Events, event.EventID).Causes[0]
		if !check(cause) {
			t.Errorf("%s cause = %+v", name, cause)
		}
	}
	checkCauseFields("unit 23 started", unit23Started, func(c replayCauseWire) bool {
		return replayStringPointerEqual(c.Question, "Replay user decision for unit 23?") && c.Item == nil && c.Event == nil && c.WaitKind == nil && c.Reason == nil
	})
	checkCauseFields("unit 24 started", unit24Started, func(c replayCauseWire) bool {
		return replayStringPointerEqual(c.Question, "Replay pending for unit 24?") && c.Item == nil && c.Event == nil && c.WaitKind == nil && c.Reason == nil
	})
	checkCauseFields("unit 15 started", unit15Started, func(c replayCauseWire) bool {
		return replayStringPointerEqual(c.WaitKind, "load") && replayStringPointerEqual(c.Reason, "waiting for machine load in timeline") && c.Item == nil && c.Event == nil && c.Question == nil
	})

	wait := replayFindWait(t, resp.Waits, waitID)
	if wait.Kind != "load" || wait.StartedBy != "engineer-1" || !wait.StartedAt.Equal(waitStartedAt) ||
		wait.EndedBy != nil || wait.EndedHow == nil || *wait.EndedHow != "service" {
		t.Errorf("unit 15 wait = %+v, want load wait started by engineer-1 and ended by service", wait)
	}

	taskEntry := replayFindItem(t, resp.Items, task)
	if taskEntry.Parent != nil {
		t.Errorf("task %d parent = %+v, want null", task, taskEntry.Parent)
	}
	for _, id := range []int64{unit17, unit18, unit20, unit23, unit24, unit15} {
		entry := replayFindItem(t, resp.Items, id)
		if entry.Parent == nil {
			t.Errorf("item %d parent = nil, want task %d", id, task)
			continue
		}
		want := replayItemViewWire{
			ID: taskEntry.ID, Kind: taskEntry.Kind, Title: taskEntry.Title,
			Issue: taskEntry.Issue, Status: taskEntry.Status,
		}
		if !reflect.DeepEqual(*entry.Parent, want) {
			t.Errorf("item %d parent = %+v, want %+v", id, *entry.Parent, want)
		}
	}
}

func show17EventID(t *testing.T, show replayShowWire, event string) int64 {
	t.Helper()
	for _, entry := range show.Events {
		if entry.Event == event {
			return entry.ID
		}
	}
	t.Fatalf("replay: event %s not found in show %+v", event, show.Events)
	return 0
}

// TestReplayTimelineReworkInitial covers design-testing.md fixed case 233.
func TestReplayTimelineReworkInitial(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()

	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Settle()

	normal := replayCreateItem(t, architect, dataApp, "normal unit", map[string]any{"kind": "unit", "title": "Normal in-progress unit"})
	unit21 := replayCreateItem(t, architect, dataApp, "unit 21", map[string]any{"kind": "unit", "title": "Unit 21 reworks after submitting"})
	unit22 := replayCreateItem(t, architect, dataApp, "unit 22", map[string]any{"kind": "unit", "title": "Unit 22 reworks after approval"})

	for _, id := range []int64{normal, unit21, unit22} {
		replayRecordOne(t, architect, "dispatched", id, map[string]any{"assignee": "engineer-1"})
	}
	normalStarted := replayRecordOne(t, engineer, "started", normal, nil)
	for _, id := range []int64{unit21, unit22} {
		replayRecordOne(t, engineer, "started", id, nil)
		replayRecordOne(t, engineer, "submitted", id, map[string]any{"note": "ready for review"})
	}
	replayRecordOne(t, architect, "approved", unit22, map[string]any{"note": "looks good"})

	rework21At := h.Clock().Now().Add(time.Minute)
	replayAdvanceTo(t, h, rework21At)
	rework21 := replayRecordOne(t, engineer, "started", unit21, nil)

	rework22At := rework21At.Add(time.Minute)
	replayAdvanceTo(t, h, rework22At)
	rework22 := replayRecordOne(t, engineer, "started", unit22, nil)

	from := rework22At.Add(time.Minute)
	to := from.Add(10 * time.Minute)
	replayAdvanceTo(t, h, to)

	resp := replayGet(t, h.URL(), dataApp, from, to)
	if len(resp.Initial) != 3 {
		t.Fatalf("replay initial = %+v, want normal, unit 21 and unit 22", resp.Initial)
	}
	wantOrder := []struct {
		id     int64
		rework bool
		since  time.Time
	}{
		{normal, false, normalStarted.At},
		{unit21, true, rework21At},
		{unit22, true, rework22At},
	}
	for i, want := range wantOrder {
		got := resp.Initial[i]
		if got.Item.ID != want.id || got.Status != "started" || got.Item.Status != "In progress" ||
			got.Rework != want.rework || !got.Since.Equal(want.since) {
			t.Errorf("initial[%d] = %+v, want item %d event status started rework %t since %s",
				i, got, want.id, want.rework, want.since)
		}
		entry := replayFindItem(t, resp.Items, want.id)
		wantItem := replayItemViewWire{ID: entry.ID, Kind: entry.Kind, Title: entry.Title, Issue: entry.Issue, Status: entry.Status}
		if !reflect.DeepEqual(got.Item, wantItem) {
			t.Errorf("initial[%d].item = %+v, want items[] entry %+v", i, got.Item, wantItem)
		}
	}
	if resp.Initial[0].Since.After(resp.Initial[1].Since) || resp.Initial[1].Since.After(resp.Initial[2].Since) {
		t.Errorf("initial order = %s, %s, %s, want ascending since",
			resp.Initial[0].Since, resp.Initial[1].Since, resp.Initial[2].Since)
	}
	if !resp.Initial[1].Since.Equal(rework21.At) || !resp.Initial[2].Since.Equal(rework22.At) {
		t.Errorf("initial rework since = %s, %s, want event order %s, %s",
			resp.Initial[1].Since, resp.Initial[2].Since, rework21.At, rework22.At)
	}
	show21 := replayShow(t, engineer, unit21)
	show22 := replayShow(t, engineer, unit22)
	if last := replayShowEvent(t, show21, rework21.EventID); !last.At.Equal(resp.Initial[1].Since) ||
		len(show21.Events) < 4 || show21.Events[len(show21.Events)-1].Event != "started" {
		t.Errorf("unit 21 show events = %+v, want rework started last at initial.since %s", show21.Events, resp.Initial[1].Since)
	}
	if last := replayShowEvent(t, show22, rework22.EventID); !last.At.Equal(resp.Initial[2].Since) ||
		len(show22.Events) < 5 || show22.Events[len(show22.Events)-1].Event != "started" {
		t.Errorf("unit 22 show events = %+v, want rework started last at initial.since %s", show22.Events, resp.Initial[2].Since)
	}
}

// TestReplayTimelineSessionSources covers design-testing.md fixed case 238.
func TestReplayTimelineSessionSources(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()

	fixture := h.Session(dataApp, "fixture-owner")
	waitA := h.Session(dataApp, "wait-start-a")
	waitB := h.Session(dataApp, "wait-end-b")
	waitC := h.Session(dataApp, "wait-service-c")
	pendingD := h.Session(dataApp, "pending-raise-d")
	pendingE := h.Session(dataApp, "pending-resolve-e")
	decisionF := h.Session(dataApp, "decision-f")
	waitG := h.Session(dataApp, "wait-itemless-end-g")
	_ = h.Session(dataApp, "anomaly-recipient-h")
	h.Settle()

	var anomalyRecipientID int64
	if err := h.DB().Raw(`SELECT id FROM sessions WHERE name = ?`, "anomaly-recipient-h").Scan(&anomalyRecipientID).Error; err != nil {
		t.Fatalf("replay: reading anomaly recipient session id: %v", err)
	}
	if anomalyRecipientID == 0 {
		t.Fatal("replay: anomaly recipient session id = 0")
	}

	base := h.Clock().Now()
	from := base.Add(time.Minute)
	unitC := replayCreateItem(t, fixture, dataApp, "fixture unit", map[string]any{"kind": "unit", "title": "Wait service unit"})
	replayAdvanceTo(t, h, base.Add(2*time.Minute))

	waitAID, waitAAt := replayStartWait(t, waitA, map[string]any{
		"project": dataApp, "kind": "answer", "waited_session": "wait-end-b",
		"reason": "itemless wait ended by session b",
	})
	fixtureWaitID, _ := replayStartWait(t, fixture, map[string]any{
		"project": dataApp, "kind": "answer", "waited_session": "wait-itemless-end-g",
		"reason": "itemless wait ended by session g",
	})
	replayAdvanceTo(t, h, base.Add(3*time.Minute))
	waitAEndAt := replayEndWait(t, waitB, waitAID)
	replayEndWait(t, waitG, fixtureWaitID)

	replayAdvanceTo(t, h, base.Add(4*time.Minute))
	waitCID, waitCAt := replayStartWait(t, waitC, map[string]any{
		"item": strconv.FormatInt(unitC, 10), "kind": "load", "reason": "waiting for service end in timeline",
	})
	replayRecordOne(t, fixture, "withdrawn", unitC, map[string]any{"note": "unit withdrawn while wait is open"})

	replayAdvanceTo(t, h, base.Add(5*time.Minute))
	pendingID := dataRaise(t, pendingD, map[string]any{
		"project": dataApp, "kind": "decision", "question": "Timeline pending resolved by session e?",
		"context": "Pending context", "options": []string{"Yes", "No"},
	})
	replayAdvanceTo(t, h, base.Add(6*time.Minute))
	pendingResolvedAt := dataResolve(t, pendingE, pendingID, "Yes")

	replayAdvanceTo(t, h, base.Add(7*time.Minute))
	decisionID := dataDecide(t, decisionF, map[string]any{
		"project": dataApp, "question": "Timeline itemless decision?",
		"options": []string{"One", "Two"}, "choice": "One", "reason": "Because timeline", "undo": "Undo timeline",
	})

	replayAdvanceTo(t, h, base.Add(8*time.Minute))
	anomalyRaisedAt := h.Clock().Now()
	if err := h.DB().Exec(
		`INSERT INTO anomalies (project_id, kind, "key", since, "text", tell, basis, raised_at, raised_to)
		 VALUES ((SELECT id FROM projects WHERE name = ?), 'issue-unrecorded', ?, ?, ?, '["owner"]', '{"basis":"","tips":[]}', ?, ?)`,
		dataApp, "replay-timeline/anomaly-recipient", anomalyRaisedAt, "timeline anomaly only for session h", anomalyRaisedAt,
		fmt.Sprintf("[%d]", anomalyRecipientID),
	).Error; err != nil {
		t.Fatalf("replay: inserting anomaly for session h: %v", err)
	}

	to := base.Add(12 * time.Minute)
	replayAdvanceTo(t, h, to)

	resp := replayGet(t, h.URL(), dataApp, from, to)
	names := replaySessionNames(resp.Sessions)
	wantSessions := []string{
		"wait-start-a", "wait-end-b", "wait-service-c",
		"pending-raise-d", "pending-resolve-e",
		"decision-f", "wait-itemless-end-g", "anomaly-recipient-h",
	}
	for _, name := range wantSessions {
		if !slices.Contains(names, name) {
			t.Errorf("replay sessions = %v, missing %q", names, name)
		}
	}
	if !slices.IsSorted(names) {
		t.Errorf("replay sessions = %v, want sorted by name", names)
	}

	waitOnUnit := replayFindWait(t, resp.Waits, waitCID)
	if waitOnUnit.StartedBy != "wait-service-c" || waitOnUnit.EndedBy != nil ||
		waitOnUnit.EndedHow == nil || *waitOnUnit.EndedHow != "service" ||
		!waitOnUnit.StartedAt.Equal(waitCAt) || waitOnUnit.EndedAt == nil ||
		waitOnUnit.Item == nil || waitOnUnit.Item.ID != unitC {
		t.Errorf("service-ended wait = %+v, want started by wait-service-c and ended by service", waitOnUnit)
	}
	waitOnA := replayFindWait(t, resp.Waits, waitAID)
	if waitOnA.StartedBy != "wait-start-a" || waitOnA.EndedBy == nil || *waitOnA.EndedBy != "wait-end-b" ||
		!waitOnA.StartedAt.Equal(waitAAt) || waitOnA.EndedAt == nil || !waitOnA.EndedAt.Equal(waitAEndAt) {
		t.Errorf("wait ended by session b = %+v", waitOnA)
	}
	waitOnFixture := replayFindWait(t, resp.Waits, fixtureWaitID)
	if waitOnFixture.EndedBy == nil || *waitOnFixture.EndedBy != "wait-itemless-end-g" {
		t.Errorf("wait ended by session g = %+v", waitOnFixture)
	}

	pending := replayFindPending(t, resp.Pendings, pendingID)
	if pending.By != "pending-raise-d" || pending.ResolvedBy == nil || *pending.ResolvedBy != "pending-resolve-e" ||
		pending.ResolvedAt == nil || !pending.ResolvedAt.Equal(pendingResolvedAt) {
		t.Errorf("pending = %+v, want raised by d and resolved by e", pending)
	}
	decision := replayFindDecision(t, resp.Decisions, decisionID)
	if decision.By != "decision-f" || decision.Question != "Timeline itemless decision?" || decision.Choice != "One" {
		t.Errorf("decision = %+v, want recorded by decision-f", decision)
	}
	if len(resp.Anomalies) != 1 {
		t.Fatalf("anomalies = %+v, want one anomaly for session h", resp.Anomalies)
	}
	anomaly := resp.Anomalies[0]
	if anomaly.RaisedAt.IsZero() || !anomaly.RaisedAt.Equal(anomalyRaisedAt) ||
		!reflect.DeepEqual(anomaly.Recipients, []string{"anomaly-recipient-h"}) || anomaly.Item != nil {
		t.Errorf("anomaly = %+v, want raised at %s with recipient anomaly-recipient-h", anomaly, anomalyRaisedAt)
	}
}

func replayTimelineRules(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("replay: cannot locate replay_timeline_test.go")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	shippedPath := filepath.Join(root, "skills", "devflow-workflow", "rules.yaml")
	raw, err := os.ReadFile(shippedPath)
	if err != nil {
		t.Fatalf("replay: reading shipped rules %s: %v", shippedPath, err)
	}
	const shippedRule = "- {after: dispatched, expect: [started], limit: 3x, at-least: 5m, tell: [owner, assignee]}"
	const relaxedRule = "- {after: dispatched, expect: [started], limit: 24h, tell: [owner, assignee]}"
	if count := strings.Count(string(raw), shippedRule); count != 1 {
		t.Fatalf("replay: shipped rules %s contain dispatched rule %d times, want 1", shippedPath, count)
	}
	relaxed := strings.Replace(string(raw), shippedRule, relaxedRule, 1)
	path := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(path, []byte(relaxed), 0o600); err != nil {
		t.Fatalf("replay: writing relaxed rules %s: %v", path, err)
	}
	return path
}

// TestReplayTimelineDataSide covers the data side of design-testing.md fixed case 240.
func TestReplayTimelineDataSide(t *testing.T) {
	h := testkit.NewHarness(t,
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = 2 * time.Minute
			c.Reconcile.Interval = 2 * time.Minute
			c.Reconcile.Grace = 0
		}),
		testkit.WithRules(replayTimelineRules(t)),
	)
	h.Start()
	h.Register(dataApp)
	h.Settle()

	architect := h.Session(dataApp, "architect-a")
	engineer1 := h.Session(dataApp, "engineer-1")
	_ = h.Session(dataApp, "engineer-2")
	h.Settle()

	repo := h.Repo(dataApp)
	baseCommit := repo.RemoteHeads()["main"]
	if baseCommit == "" {
		t.Fatal("replay: project has no main commit")
	}
	commit := repo.Commit(repo.Path(), map[string]string{"replay-occur.txt": "occurred earlier\n"})
	h.Settle()

	t0 := h.Clock().Now()
	task := replayCreateItem(t, architect, dataApp, "track replay timeline", map[string]any{"kind": "task", "title": "Timeline parent task"})
	taskRef := strconv.FormatInt(task, 10)
	unitEarly := replayCreateItem(t, architect, dataApp, "started before period", map[string]any{
		"kind": "unit", "title": "Started before period", "parent": taskRef,
	})
	unitWait := replayCreateItem(t, architect, dataApp, "answer wait unit", map[string]any{"kind": "unit", "title": "Answer wait unit"})
	unitOccur := replayCreateItem(t, architect, dataApp, "occurred earlier submitted", map[string]any{
		"kind": "unit", "title": "Submitted with earlier occurrence", "parent": taskRef,
	})
	unitBackfill := replayCreateItem(t, architect, dataApp, "backfilled started", map[string]any{
		"kind": "unit", "title": "Backfilled started unit", "parent": taskRef,
	})
	unitAnom := replayCreateItem(t, architect, dataApp, "", map[string]any{"kind": "unit", "title": "Content anomaly unit"})

	for _, id := range []int64{unitEarly, unitWait, unitOccur, unitBackfill} {
		replayCreateItem(t, architect, dataApp, "work item for timeline unit", map[string]any{
			"kind": "work-item", "title": fmt.Sprintf("Timeline work item of unit %d", id),
			"parent": strconv.FormatInt(id, 10),
		})
		replayRecordOne(t, architect, "dispatched", id, map[string]any{"assignee": "engineer-1", "metrics": replayPlanMetrics()})
	}
	replayCreateItem(t, architect, dataApp, "work item for anomaly unit", map[string]any{
		"kind": "work-item", "title": "Timeline work item of anomaly unit",
		"parent": strconv.FormatInt(unitAnom, 10),
	})
	replayRecordOne(t, architect, "dispatched", unitAnom, map[string]any{"assignee": "engineer-2"})
	earlyStarted := replayRecordOne(t, engineer1, "started", unitEarly, nil)
	replayRecordOne(t, engineer1, "started", unitOccur, nil)

	from := t0.Add(time.Minute)
	replayAdvanceTo(t, h, from)

	findAnomalies := func(resp replayResponseWire) []replayAnomalyWire {
		var out []replayAnomalyWire
		for _, anomaly := range resp.Anomalies {
			if anomaly.Item != nil && anomaly.Item.ID == unitAnom {
				out = append(out, anomaly)
			}
		}
		return out
	}
	var raised []replayAnomalyWire
	for attempt := 0; attempt < 8 && len(raised) < 2; attempt++ {
		replayAdvance(t, h, time.Minute)
		probe := replayGet(t, h.URL(), dataApp, from, from.Add(2*time.Hour))
		raised = findAnomalies(probe)
		if len(probe.Anomalies) != len(raised) {
			t.Fatalf("replay: unexpected anomalies while waiting for content anomalies: %+v", probe.Anomalies)
		}
	}
	if len(raised) != 2 {
		t.Fatalf("replay: content anomalies = %+v, want two for unit %d", raised, unitAnom)
	}
	raisedIDs := []int64{raised[0].ID, raised[1].ID}
	for _, anomaly := range raised {
		if anomaly.Kind != "content-incorrect" || anomaly.Text == "" || anomaly.RaisedAt.Before(from) {
			t.Fatalf("replay: raised anomaly = %+v, want content-incorrect inside period", anomaly)
		}
		if !reflect.DeepEqual(anomaly.Recipients, []string{"architect-a"}) {
			t.Errorf("replay: raised anomaly recipients = %v, want architect-a", anomaly.Recipients)
		}
		if anomaly.RaisedAt.IsZero() {
			t.Fatalf("replay: raised anomaly has zero raised_at: %+v", anomaly)
		}
	}
	raisedAt := raised[0].RaisedAt
	if !raised[1].RaisedAt.Equal(raisedAt) {
		t.Fatalf("replay: raised anomalies raised_at = %s and %s, want same reconcile time", raisedAt, raised[1].RaisedAt)
	}

	waitID, waitStartedAt := replayStartWait(t, engineer1, map[string]any{
		"item": strconv.FormatInt(unitWait, 10), "kind": "answer", "waited_session": "architect-a",
		"reason": "Which rollout order should we use?",
	})
	replayAdvance(t, h, time.Minute)
	waitEndedAt := replayEndWait(t, architect, waitID)

	pendingRaisedAt := h.Clock().Now().Add(time.Second)
	replayAdvanceTo(t, h, pendingRaisedAt)
	pendingID := dataRaise(t, architect, map[string]any{
		"item": strconv.FormatInt(unitWait, 10), "kind": "decision",
		"question": "Should the rollout wait for approval?", "context": "Timeline pending context",
		"options": []string{"Wait", "Proceed"}, "recommendation": "Wait",
	})
	pendingResolvedAt := h.Clock().Now().Add(time.Minute)
	replayAdvanceTo(t, h, pendingResolvedAt)
	dataResolve(t, engineer1, pendingID, "Wait for approval")

	decisionAt := h.Clock().Now().Add(time.Minute)
	replayAdvanceTo(t, h, decisionAt)
	decisionID := dataDecide(t, engineer1, map[string]any{
		"item": strconv.FormatInt(unitWait, 10), "question": "Timeline recorded decision?",
		"options": []string{"Alpha", "Beta"}, "choice": "Alpha",
		"reason": "Timeline decision reason", "undo": "Undo timeline decision",
	})

	dismissAt := h.Clock().Now().Add(time.Minute)
	replayAdvanceTo(t, h, dismissAt)
	dismissReason := "known behavior for timeline test"
	var dismissed struct {
		Dismissed []int64 `json:"dismissed"`
		Gone      []int64 `json:"gone"`
	}
	dataDoJSON(t, architect, "reconcile.dismiss", map[string]any{"ids": raisedIDs, "reason": dismissReason}, &dismissed)
	if !slices.Equal(dismissed.Dismissed, raisedIDs) || len(dismissed.Gone) != 0 {
		t.Fatalf("replay: reconcile.dismiss = %+v, want dismissed %v", dismissed, raisedIDs)
	}

	showAnom := replayShow(t, architect, unitAnom)
	var createdEventID, dispatchedEventID int64
	for _, event := range showAnom.Events {
		switch event.Event {
		case "created":
			createdEventID = event.ID
		case "dispatched":
			dispatchedEventID = event.ID
		}
	}
	if createdEventID == 0 || dispatchedEventID == 0 {
		t.Fatalf("replay: unit %d show events = %+v, want created and dispatched", unitAnom, showAnom.Events)
	}
	correctionAt := h.Clock().Now()
	dataDoJSON(t, architect, "ledger.correct", map[string]any{
		"event": createdEventID, "reason": "reported when creating the item", "why": "fill the required reason",
	}, nil)
	dataDoJSON(t, architect, "ledger.correct", map[string]any{
		"event": dispatchedEventID, "metrics": replayPlanMetrics(), "why": "report the plan metrics",
	}, nil)

	var cleared []replayAnomalyWire
	for attempt := 0; attempt < 8; attempt++ {
		replayAdvance(t, h, time.Minute)
		probe := replayGet(t, h.URL(), dataApp, from, from.Add(2*time.Hour))
		cleared = findAnomalies(probe)
		if len(cleared) == 2 && cleared[0].ClearedAt != nil && cleared[1].ClearedAt != nil {
			break
		}
	}
	if len(cleared) != 2 || cleared[0].ClearedAt == nil || cleared[1].ClearedAt == nil {
		t.Fatalf("replay: cleared anomalies = %+v, want both cleared", cleared)
	}
	clearAt := *cleared[0].ClearedAt
	if !cleared[1].ClearedAt.Equal(clearAt) {
		t.Fatalf("replay: cleared_at = %s and %s, want same reconcile time", clearAt, *cleared[1].ClearedAt)
	}
	if !clearAt.After(dismissAt) || clearAt.Before(correctionAt) {
		t.Errorf("replay: clear time %s, want after dismiss %s and correction %s", clearAt, dismissAt, correctionAt)
	}

	replannedAt := h.Clock().Now().Add(time.Second)
	replayAdvanceTo(t, h, replannedAt)
	replanned := replayRecordOne(t, architect, "replanned", unitBackfill, map[string]any{
		"note": "plan changed in timeline", "reason": "replan for timeline", "metrics": replayPlanMetrics(),
	})

	occurredAt := from.Add(30 * time.Second)
	submitted := replayRecordOne(t, engineer1, "submitted", unitOccur, map[string]any{
		"commit": commit, "base": baseCommit, "reason": "ready for review with earlier occurrence",
		"occurred_at": occurredAt.UTC().Format(time.RFC3339),
	})

	to := h.Clock().Now().Add(time.Second)
	replayAdvanceTo(t, h, to)
	recordedAfterTo := h.Clock().Now().Add(time.Minute)
	replayAdvanceTo(t, h, recordedAfterTo)
	backfillOccurredAt := replannedAt.Add(-30 * time.Second)
	backfilled := replayRecordOne(t, engineer1, "started", unitBackfill, map[string]any{
		"before": replanned.EventID, "occurred_at": backfillOccurredAt.UTC().Format(time.RFC3339),
	})

	resp := replayGet(t, h.URL(), dataApp, from, to)
	insidePeriod := func(at time.Time) bool {
		return !at.Before(from) && at.Before(to)
	}
	for _, check := range []struct {
		what string
		at   time.Time
	}{
		{"raised_at", raisedAt},
		{"dismissed_at", dismissAt},
		{"cleared_at", clearAt},
		{"wait started_at", waitStartedAt},
		{"wait ended_at", waitEndedAt},
		{"pending raised_at", pendingRaisedAt},
		{"pending resolved_at", pendingResolvedAt},
		{"decision at", decisionAt},
		{"submitted occurred_at", occurredAt},
		{"backfilled occurred_at", backfillOccurredAt},
	} {
		if !insidePeriod(check.at) {
			t.Errorf("replay: %s = %s, want inside [%s, %s)", check.what, check.at, from, to)
		}
	}
	if submitted.EventID <= replanned.EventID {
		t.Errorf("replay: submitted event ID %d, want recorded after replanned event ID %d", submitted.EventID, replanned.EventID)
	}
	if len(resp.Anomalies) != 2 {
		t.Fatalf("replay anomalies = %+v, want exactly the two content anomalies", resp.Anomalies)
	}
	if len(resp.Events) != 3 {
		t.Fatalf("replay events = %+v, want submitted, backfilled started and replanned", resp.Events)
	}
	wantEventOrder := []int64{submitted.EventID, backfilled.EventID, replanned.EventID}
	for i, want := range wantEventOrder {
		if resp.Events[i].ID != want {
			t.Errorf("replay events[%d].id = %d, want %d (display order)", i, resp.Events[i].ID, want)
		}
	}

	initialEarly := replayStateWire{}
	foundEarly := false
	for _, state := range resp.Initial {
		if state.Item.ID == unitEarly {
			initialEarly = state
			foundEarly = true
			break
		}
	}
	if !foundEarly {
		t.Fatalf("replay initial = %+v, want unit %d", resp.Initial, unitEarly)
	}
	if initialEarly.Status != "started" || initialEarly.Item.Status != "In progress" ||
		initialEarly.Rework || !initialEarly.Since.Equal(earlyStarted.At) {
		t.Errorf("unit %d initial = %+v, want event status started, current In progress, not rework since %s", unitEarly, initialEarly, earlyStarted.At)
	}

	taskEntry := replayFindItem(t, resp.Items, task)
	for _, id := range []int64{unitEarly, unitOccur, unitBackfill} {
		entry := replayFindItem(t, resp.Items, id)
		if entry.Parent == nil {
			t.Errorf("item %d parent = nil, want task %d", id, task)
			continue
		}
		want := replayItemViewWire{
			ID: taskEntry.ID, Kind: taskEntry.Kind, Title: taskEntry.Title,
			Issue: taskEntry.Issue, Status: taskEntry.Status,
		}
		if !reflect.DeepEqual(*entry.Parent, want) {
			t.Errorf("item %d parent = %+v, want %+v", id, *entry.Parent, want)
		}
	}

	submittedEvent := replayFindEvent(t, resp.Events, submitted.EventID)
	if submittedEvent.Event != "submitted" || !submittedEvent.At.Equal(submitted.At) ||
		submittedEvent.OccurredAt == nil || !submittedEvent.OccurredAt.Equal(occurredAt) ||
		!submittedEvent.DisplayAt.Equal(occurredAt) || submittedEvent.Backfilled {
		t.Errorf("submitted event = %+v, want at %s occurred and display %s backfilled false",
			submittedEvent, submitted.At, occurredAt)
	}
	if !submittedEvent.DisplayAt.Before(submittedEvent.At) {
		t.Errorf("submitted display_at = %s, want before at %s", submittedEvent.DisplayAt, submittedEvent.At)
	}
	backfilledEvent := replayFindEvent(t, resp.Events, backfilled.EventID)
	if backfilledEvent.Event != "started" || !backfilledEvent.Backfilled ||
		!backfilledEvent.At.Equal(recordedAfterTo) || backfilledEvent.At.Before(to) ||
		backfilledEvent.OccurredAt == nil || !backfilledEvent.OccurredAt.Equal(backfillOccurredAt) ||
		!backfilledEvent.DisplayAt.Equal(backfillOccurredAt) {
		t.Errorf("backfilled started event = %+v, want recorded %s occurred and display %s backfilled true",
			backfilledEvent, recordedAfterTo, backfillOccurredAt)
	}

	wait := replayFindWait(t, resp.Waits, waitID)
	if wait.Kind != "answer" || wait.StartedBy != "engineer-1" || wait.WaitedSession == nil ||
		*wait.WaitedSession != "architect-a" || wait.Reason != "Which rollout order should we use?" ||
		!wait.StartedAt.Equal(waitStartedAt) || wait.EndedAt == nil || !wait.EndedAt.Equal(waitEndedAt) ||
		wait.EndedBy == nil || *wait.EndedBy != "architect-a" || wait.EndedHow == nil || *wait.EndedHow != "other" ||
		wait.Item == nil || wait.Item.ID != unitWait {
		t.Errorf("answer wait = %+v", wait)
	}
	pending := replayFindPending(t, resp.Pendings, pendingID)
	if pending.Kind != "decision" || pending.By != "architect-a" || !pending.At.Equal(pendingRaisedAt) ||
		!reflect.DeepEqual(pending.Options, []string{"Wait", "Proceed"}) || pending.Recommendation != "Wait" ||
		pending.Resolution == nil || *pending.Resolution != "Wait for approval" ||
		pending.ResolvedBy == nil || *pending.ResolvedBy != "engineer-1" ||
		pending.ResolvedAt == nil || !pending.ResolvedAt.Equal(pendingResolvedAt) ||
		pending.Item == nil || pending.Item.ID != unitWait {
		t.Errorf("pending = %+v", pending)
	}
	decision := replayFindDecision(t, resp.Decisions, decisionID)
	if decision.Source != "session" || decision.Question != "Timeline recorded decision?" ||
		!reflect.DeepEqual(decision.Options, []string{"Alpha", "Beta"}) || decision.Choice != "Alpha" ||
		decision.Reason != "Timeline decision reason" || decision.Undo != "Undo timeline decision" ||
		decision.By != "engineer-1" || !decision.At.Equal(decisionAt) || len(decision.Corrections) != 0 {
		t.Errorf("decision = %+v", decision)
	}

	var sharedDecisionID int64
	var sharedAnomalies []replayAnomalyWire
	for _, anomaly := range resp.Anomalies {
		if anomaly.Kind != "content-incorrect" || anomaly.Item == nil || anomaly.Item.ID != unitAnom {
			t.Errorf("anomaly = %+v, want content-incorrect for unit %d", anomaly, unitAnom)
			continue
		}
		sharedAnomalies = append(sharedAnomalies, anomaly)
		if !anomaly.RaisedAt.Equal(raisedAt) || anomaly.DismissedAt == nil || !anomaly.DismissedAt.Equal(dismissAt) ||
			anomaly.DismissReason == nil || *anomaly.DismissReason != dismissReason ||
			anomaly.ClearedAt == nil || !anomaly.ClearedAt.Equal(clearAt) {
			t.Errorf("anomaly timeline = %+v, want raised %s dismissed %s cleared %s", anomaly, raisedAt, dismissAt, clearAt)
		}
		if anomaly.DismissDecision == nil || *anomaly.DismissDecision == 0 {
			t.Errorf("anomaly %d dismiss_decision = nil, want shared decision", anomaly.ID)
			continue
		}
		if sharedDecisionID == 0 {
			sharedDecisionID = *anomaly.DismissDecision
		} else if *anomaly.DismissDecision != sharedDecisionID {
			t.Errorf("anomaly %d dismiss_decision = %d, want shared %d", anomaly.ID, *anomaly.DismissDecision, sharedDecisionID)
		}
		if !reflect.DeepEqual(anomaly.Recipients, []string{"architect-a"}) {
			t.Errorf("anomaly %d recipients = %v, want architect-a", anomaly.ID, anomaly.Recipients)
		}
	}
	if len(sharedAnomalies) != 2 || sharedDecisionID == 0 {
		t.Fatalf("shared anomalies = %+v, shared decision id %d", sharedAnomalies, sharedDecisionID)
	}
	sharedCount := 0
	for _, entry := range resp.Decisions {
		if entry.ID == sharedDecisionID {
			sharedCount++
			var lines []string
			for _, anomaly := range sharedAnomalies {
				lines = append(lines, fmt.Sprintf("anomaly %d: %s", anomaly.ID, anomaly.Text))
			}
			if entry.Source != "session" || entry.By != "architect-a" || !entry.At.Equal(dismissAt) ||
				entry.Reason != dismissReason || entry.Choice != "Do not handle" ||
				!reflect.DeepEqual(entry.Options, []string{"Handle", "Do not handle"}) ||
				entry.Undo != "No undo is needed after correcting it" ||
				entry.Question != strings.Join(lines, "\n") {
				t.Errorf("shared dismiss decision = %+v, want grouped question %q", entry, strings.Join(lines, "\n"))
			}
		}
	}
	if sharedCount != 1 {
		t.Errorf("decisions contain shared decision %d %d times, want once: %+v", sharedDecisionID, sharedCount, resp.Decisions)
	}
	if len(resp.Decisions) != 2 {
		t.Errorf("decisions = %+v, want recorded decision and one shared dismiss decision", resp.Decisions)
	}

	showBackfill := replayShow(t, engineer1, unitBackfill)
	showEvents := map[int64]replayShowEventWire{}
	for _, event := range showBackfill.Events {
		showEvents[event.ID] = event
	}
	if got := showEvents[backfilled.EventID]; got.Event != "started" || !got.Backfilled ||
		got.OccurredAt == nil || !got.OccurredAt.Equal(backfillOccurredAt) {
		t.Errorf("ledger.show backfilled started = %+v, want backfilled at %s", got, backfillOccurredAt)
	}
}

// TestReplayTimelineDecisionCorrections checks replay decisions expose
// corrections recorded through ledger.correct matching ledger.show, while an
// uncorrected decision exposes an empty array.
func TestReplayTimelineDecisionCorrections(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()

	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Settle()

	from := h.Clock().Now()
	replayAdvance(t, h, time.Minute)
	correctedID := dataDecide(t, architect, map[string]any{
		"project": dataApp, "source": "user",
		"question": "Ship with corrections?", "choice": "yes",
	})
	replayAdvance(t, h, time.Minute)
	firstCorrectionAt := h.Clock().Now()
	dataDoJSON(t, architect, "ledger.correct", map[string]any{
		"decision": correctedID, "question": "Ship corrected?", "why": "user worded it differently",
	}, nil)
	replayAdvance(t, h, time.Minute)
	secondCorrectionAt := h.Clock().Now()
	dataDoJSON(t, engineer, "ledger.correct", map[string]any{
		"decision": correctedID, "choice": "yes, corrected", "why": "clarified the choice",
	}, nil)
	replayAdvance(t, h, time.Minute)
	uncorrectedID := dataDecide(t, engineer, map[string]any{
		"project": dataApp, "source": "user",
		"question": "Leave uncorrected?", "choice": "no",
	})
	to := h.Clock().Now().Add(time.Minute)
	replayAdvanceTo(t, h, to)

	resp := replayGet(t, h.URL(), dataApp, from, to)
	corrected := replayFindDecision(t, resp.Decisions, correctedID)
	if len(corrected.Corrections) != 2 {
		t.Fatalf("corrected decision corrections = %+v, want 2", corrected.Corrections)
	}
	first, second := corrected.Corrections[0], corrected.Corrections[1]
	if !first.At.Equal(firstCorrectionAt) || first.By != "architect-a" ||
		first.Why != "user worded it differently" || len(first.Before) != 1 ||
		string(first.Before["question"]) != `"Ship with corrections?"` {
		t.Errorf("first correction = %+v, want question correction by architect-a at %s", first, firstCorrectionAt)
	}
	if !second.At.Equal(secondCorrectionAt) || second.By != "engineer-1" ||
		second.Why != "clarified the choice" || len(second.Before) != 1 ||
		string(second.Before["choice"]) != `"yes"` {
		t.Errorf("second correction = %+v, want choice correction by engineer-1 at %s", second, secondCorrectionAt)
	}
	uncorrected := replayFindDecision(t, resp.Decisions, uncorrectedID)
	if uncorrected.Corrections == nil || len(uncorrected.Corrections) != 0 {
		t.Errorf("uncorrected decision corrections = %#v, want empty array", uncorrected.Corrections)
	}

	var show replayShowWire
	dataDoJSON(t, architect, "ledger.show", map[string]any{"project": dataApp}, &show)
	findShowDecision := func(id int64) replayShowDecisionWire {
		t.Helper()
		for _, decision := range show.Decisions {
			if decision.ID == id {
				return decision
			}
		}
		t.Fatalf("ledger.show decisions = %+v, want decision %d", show.Decisions, id)
		return replayShowDecisionWire{}
	}
	compareCorrections := func(what string, got, want []replayCorrectionWire) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s corrections = %+v, ledger.show = %+v", what, got, want)
		}
		for i := range got {
			if !got[i].At.Equal(want[i].At) || got[i].By != want[i].By ||
				got[i].Why != want[i].Why || len(got[i].Before) != len(want[i].Before) {
				t.Errorf("%s correction[%d] = %+v, ledger.show = %+v", what, i, got[i], want[i])
				continue
			}
			for field, raw := range want[i].Before {
				gotRaw, ok := got[i].Before[field]
				if !ok || string(gotRaw) != string(raw) {
					t.Errorf("%s correction[%d] before %s = %s, ledger.show = %s", what, i, field, gotRaw, raw)
				}
			}
		}
	}
	showCorrected := findShowDecision(correctedID)
	showUncorrected := findShowDecision(uncorrectedID)
	compareCorrections("corrected decision", corrected.Corrections, showCorrected.Corrections)
	compareCorrections("uncorrected decision", uncorrected.Corrections, showUncorrected.Corrections)
	if len(showCorrected.Corrections) != 2 {
		t.Errorf("ledger.show corrected corrections = %+v, want 2", showCorrected.Corrections)
	}
	if showUncorrected.Corrections == nil || len(showUncorrected.Corrections) != 0 {
		t.Errorf("ledger.show uncorrected corrections = %#v, want empty array", showUncorrected.Corrections)
	}
}

// TestReplayTimelineExplicitRange checks that an explicit [from, to) range
// drives StatusAt at from and that waits, pendings, decisions, anomalies, gaps
// and events outside the period are excluded from the replay response.
func TestReplayTimelineExplicitRange(t *testing.T) {
	h := testkit.NewHarness(t, testkit.WithConfig(func(c *host.Config) {
		c.External.PollInterval = 24 * time.Hour
		c.Reconcile.Interval = 24 * time.Hour
	}))
	h.Start()
	h.Register(dataApp)
	h.Settle()

	architect := h.Session(dataApp, "architect-a")
	engineer := h.Session(dataApp, "engineer-1")
	h.Settle()

	var projectID int64
	if err := h.DB().Raw(`SELECT id FROM projects WHERE name = ?`, dataApp).Scan(&projectID).Error; err != nil || projectID == 0 {
		t.Fatalf("reading project id = %d, err %v", projectID, err)
	}
	insertAnomaly := func(key string, raisedAt time.Time, clearedAt *time.Time) {
		t.Helper()
		var cleared any
		if clearedAt != nil {
			cleared = clearedAt.UTC()
		}
		if err := h.DB().Exec(
			`INSERT INTO anomalies (project_id, kind, "key", since, "text", tell, basis, raised_at, raised_to, cleared_at)
			 VALUES (?, 'issue-unrecorded', ?, ?, ?, '["owner"]', '{"basis":"","tips":[]}', ?, ?, ?)`,
			projectID, key, raisedAt.UTC(), "explicit range anomaly "+key, raisedAt.UTC(), "[]", cleared,
		).Error; err != nil {
			t.Fatalf("inserting anomaly %s: %v", key, err)
		}
	}
	insertGap := func(from, to time.Time) {
		t.Helper()
		if err := h.DB().Exec(`INSERT INTO reconcile_gaps ("from", "to") VALUES (?, ?)`, from.UTC(), to.UTC()).Error; err != nil {
			t.Fatalf("inserting gap %s..%s: %v", from, to, err)
		}
	}

	t0 := h.Clock().Now()
	unit := replayCreateItem(t, architect, dataApp, "explicit range unit", map[string]any{"kind": "unit", "title": "Explicit range unit"})
	replayRecordOne(t, architect, "dispatched", unit, map[string]any{"assignee": "engineer-1"})
	earlyStarted := replayRecordOne(t, engineer, "started", unit, nil)
	waitBeforeID, _ := replayStartWait(t, engineer, map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "answer", "waited_session": "architect-a",
		"reason": "wait before explicit range",
	})
	replayEndWait(t, architect, waitBeforeID)
	pendingBeforeID := dataRaise(t, architect, map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "decision",
		"question": "Pending before explicit range?", "context": "before", "options": []string{"Yes", "No"},
	})
	dataResolve(t, architect, pendingBeforeID, "Yes")
	decisionBeforeID := dataDecide(t, engineer, map[string]any{
		"item": strconv.FormatInt(unit, 10), "question": "Decision before explicit range?",
		"options": []string{"A", "B"}, "choice": "A", "reason": "before", "undo": "undo before",
	})
	beforeCleared := t0.Add(time.Second)
	beforeAnomalyKey := "replay-explicit-range/before"
	insertAnomaly(beforeAnomalyKey, t0, &beforeCleared)
	insertGap(t0.Add(-time.Hour), beforeCleared)

	from := t0.Add(5 * time.Minute)
	replayAdvanceTo(t, h, from)
	submitted := replayRecordOne(t, engineer, "submitted", unit, map[string]any{"note": "submitted inside explicit range"})
	waitInsideID, waitInsideAt := replayStartWait(t, engineer, map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "answer", "waited_session": "architect-a",
		"reason": "wait inside explicit range",
	})
	pendingInsideID := dataRaise(t, architect, map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "decision",
		"question": "Pending inside explicit range?", "context": "inside", "options": []string{"Yes", "No"},
	})
	decisionInsideID := dataDecide(t, engineer, map[string]any{
		"item": strconv.FormatInt(unit, 10), "question": "Decision inside explicit range?",
		"options": []string{"A", "B"}, "choice": "B", "reason": "inside", "undo": "undo inside",
	})
	replayAdvanceTo(t, h, from.Add(time.Minute))
	waitInsideEndAt := replayEndWait(t, architect, waitInsideID)
	pendingInsideResolvedAt := dataResolve(t, architect, pendingInsideID, "Yes")
	insideRaisedAt := h.Clock().Now()
	insideAnomalyKey := "replay-explicit-range/inside"
	insertAnomaly(insideAnomalyKey, insideRaisedAt, nil)
	insideGapFrom := from.Add(time.Minute)
	insideGapTo := from.Add(2 * time.Minute)
	insertGap(insideGapFrom, insideGapTo)

	to := from.Add(10 * time.Minute)
	replayAdvanceTo(t, h, to)
	afterAt := to.Add(time.Minute)
	replayAdvanceTo(t, h, afterAt)
	afterEvent := replayRecordOne(t, engineer, "replanned", unit, map[string]any{"note": "after explicit range"})
	waitAfterID, _ := replayStartWait(t, engineer, map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "answer", "waited_session": "architect-a",
		"reason": "wait after explicit range",
	})
	pendingAfterID := dataRaise(t, architect, map[string]any{
		"item": strconv.FormatInt(unit, 10), "kind": "decision",
		"question": "Pending after explicit range?", "context": "after", "options": []string{"Yes", "No"},
	})
	decisionAfterID := dataDecide(t, engineer, map[string]any{
		"item": strconv.FormatInt(unit, 10), "question": "Decision after explicit range?",
		"options": []string{"A", "B"}, "choice": "A", "reason": "after", "undo": "undo after",
	})
	afterAnomalyKey := "replay-explicit-range/after"
	insertAnomaly(afterAnomalyKey, afterAt, nil)
	insertGap(to.Add(time.Minute), to.Add(2*time.Minute))
	replayAdvanceTo(t, h, to.Add(2*time.Minute))

	resp := replayGet(t, h.URL(), dataApp, from, to)
	var initial replayStateWire
	foundInitial := false
	for _, state := range resp.Initial {
		if state.Item.ID == unit {
			initial = state
			foundInitial = true
			break
		}
	}
	if !foundInitial {
		t.Fatalf("initial = %+v, want unit %d", resp.Initial, unit)
	}
	if initial.Status != "started" || initial.Item.Status != "Submitted" ||
		!initial.Since.Equal(earlyStarted.At) || initial.Rework {
		t.Errorf("initial = %+v, want event status started at from, current Submitted, since %s", initial, earlyStarted.At)
	}
	if len(resp.Events) != 1 || resp.Events[0].ID != submitted.EventID {
		t.Errorf("events = %+v, want only submitted event %d inside [%s, %s)", resp.Events, submitted.EventID, from, to)
	}
	if len(resp.Waits) != 1 || resp.Waits[0].ID != waitInsideID ||
		!resp.Waits[0].StartedAt.Equal(waitInsideAt) || resp.Waits[0].EndedAt == nil || !resp.Waits[0].EndedAt.Equal(waitInsideEndAt) {
		t.Errorf("waits = %+v, want only wait %d inside [%s, %s)", resp.Waits, waitInsideID, from, to)
	}
	if len(resp.Pendings) != 1 || resp.Pendings[0].ID != pendingInsideID ||
		resp.Pendings[0].ResolvedAt == nil || !resp.Pendings[0].ResolvedAt.Equal(pendingInsideResolvedAt) {
		t.Errorf("pendings = %+v, want only pending %d inside [%s, %s)", resp.Pendings, pendingInsideID, from, to)
	}
	if len(resp.Decisions) != 1 || resp.Decisions[0].ID != decisionInsideID {
		t.Errorf("decisions = %+v, want only decision %d inside [%s, %s)", resp.Decisions, decisionInsideID, from, to)
	}
	if len(resp.Anomalies) != 1 || resp.Anomalies[0].Text != "explicit range anomaly "+insideAnomalyKey ||
		!resp.Anomalies[0].RaisedAt.Equal(insideRaisedAt) {
		t.Errorf("anomalies = %+v, want only inside anomaly %s raised %s", resp.Anomalies, insideAnomalyKey, insideRaisedAt)
	}
	if len(resp.Gaps) != 1 || !resp.Gaps[0].From.Equal(insideGapFrom) || !resp.Gaps[0].To.Equal(insideGapTo) {
		t.Errorf("gaps = %+v, want only inside gap %s..%s", resp.Gaps, insideGapFrom, insideGapTo)
	}
	for _, wait := range resp.Waits {
		if wait.ID == waitBeforeID || wait.ID == waitAfterID {
			t.Errorf("out-of-range wait %d returned in %+v", wait.ID, resp.Waits)
		}
	}
	for _, pending := range resp.Pendings {
		if pending.ID == pendingBeforeID || pending.ID == pendingAfterID {
			t.Errorf("out-of-range pending %d returned in %+v", pending.ID, resp.Pendings)
		}
	}
	for _, decision := range resp.Decisions {
		if decision.ID == decisionBeforeID || decision.ID == decisionAfterID {
			t.Errorf("out-of-range decision %d returned in %+v", decision.ID, resp.Decisions)
		}
	}
	for _, event := range resp.Events {
		if event.ID == afterEvent.EventID {
			t.Errorf("out-of-range event %d returned in %+v", event.ID, resp.Events)
		}
	}
	for _, key := range []string{beforeAnomalyKey, afterAnomalyKey} {
		for _, anomaly := range resp.Anomalies {
			if strings.Contains(anomaly.Text, key) {
				t.Errorf("out-of-range anomaly %s returned in %+v", key, resp.Anomalies)
			}
		}
	}
}

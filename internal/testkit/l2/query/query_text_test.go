package query

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
)

var forbiddenNextStepTerms = []string{
	"next step", "next", "please", "should", "suggest", "retry", "ought",
	"try", "consider", "recommend", "you can", "need to",
}

var forbiddenNextStepPattern = func() *regexp.Regexp {
	quoted := make([]string, len(forbiddenNextStepTerms))
	for i, term := range forbiddenNextStepTerms {
		quoted[i] = regexp.QuoteMeta(term)
	}
	return regexp.MustCompile(`(?i)\b(?:` + strings.Join(quoted, "|") + `)\b`)
}()

func forbiddenNextStepTerm(text string) string {
	return strings.ToLower(forbiddenNextStepPattern.FindString(text))
}

type responseBody struct {
	label string
	raw   json.RawMessage
}

func collectJSONStrings(value any, out *[]string) {
	switch typed := value.(type) {
	case string:
		*out = append(*out, typed)
	case []any:
		for _, elem := range typed {
			collectJSONStrings(elem, out)
		}
	case map[string]any:
		for _, elem := range typed {
			collectJSONStrings(elem, out)
		}
	}
}

func noNextStepText(raw []byte) error {
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return fmt.Errorf("decoding response text %s: %w", raw, err)
	}
	var texts []string
	collectJSONStrings(decoded, &texts)
	for _, text := range texts {
		if term := forbiddenNextStepTerm(text); term != "" {
			return fmt.Errorf("response text %q contains next-step wording %q", text, term)
		}
	}
	return nil
}

func requireNoNextStepText(t *testing.T, label string, raw []byte) {
	t.Helper()
	if err := noNextStepText(raw); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

// TestNextStepTextRejection checks the forbidden next-step wording matcher used for REQ-ledger-041.
func TestNextStepTextRejection(t *testing.T) {
	t.Run("rejects", func(t *testing.T) {
		cases := []struct {
			text     string
			wantTerm string
		}{
			{text: "Next, call ledger.record", wantTerm: "next"},
			{text: "Please register the unit first.", wantTerm: "please"},
			{text: "Try again after the fetch", wantTerm: "try"},
			{text: "Consider updating the item", wantTerm: "consider"},
			{text: "We recommend filing an issue", wantTerm: "recommend"},
			{text: "You can retry later", wantTerm: "you can"},
			{text: "You need to close the issue", wantTerm: "need to"},
			{text: "The unit should be dispatched", wantTerm: "should"},
			{text: "We suggest waiting", wantTerm: "suggest"},
			{text: "Retry the call", wantTerm: "retry"},
			{text: "You ought to update it", wantTerm: "ought"},
			{text: "next step: approve it", wantTerm: "next step"},
		}
		for _, tc := range cases {
			raw, err := json.Marshal(map[string]any{"text": tc.text})
			if err != nil {
				t.Fatalf("marshaling text %q: %v", tc.text, err)
			}
			checkErr := noNextStepText(raw)
			if checkErr == nil || !strings.Contains(checkErr.Error(), tc.wantTerm) {
				t.Fatalf("text %q: error = %v, want next-step term %q", tc.text, checkErr, tc.wantTerm)
			}
		}
	})

	t.Run("accepts", func(t *testing.T) {
		for _, text := range []string{
			"entry", "country", "shoulder", "pleased", "trying", "reconsider", "nextgen", "You need tomorrow",
		} {
			raw, err := json.Marshal(map[string]any{"text": text})
			if err != nil {
				t.Fatalf("marshaling text %q: %v", text, err)
			}
			if err := noNextStepText(raw); err != nil {
				t.Fatalf("text %q rejected: %v", text, err)
			}
		}
	})
}

func runQueryResponsesNoNextStep(t *testing.T, h *testkit.Harness) {
	architect := h.Session(statesProject, "architect-041")
	engineer := h.Session(statesProject, "engineer-041")
	h.Settle()
	repo := h.Repo(statesProject)
	base := repo.RemoteHeads()["main"]
	if base == "" {
		t.Fatalf("project %q has no main commit", statesProject)
	}
	commit := repo.Commit(repo.Path(), map[string]string{"041.txt": "041"})
	h.Settle()

	var bodies []responseBody
	call := func(s *testkit.FakeSession, tool string, args any, out any) {
		r := callOK(t, s, tool, args)
		if out != nil {
			decodeStrict(t, r.Body, out)
		}
		bodies = append(bodies, responseBody{label: tool, raw: r.Body})
	}
	statusSpecs := []struct {
		key    string
		title  string
		issue  int
		status string
	}{
		{"created", "Created unit 041", 1001, "Created"},
		{"dispatched", "Dispatched unit 041", 1002, "Dispatched"},
		{"in_progress", "In progress unit 041", 1003, "In progress"},
		{"submitted", "Submitted unit 041", 1004, "Submitted"},
		{"returned", "Returned unit 041", 1005, "Returned"},
		{"approved", "Approved unit 041", 1006, "Approved"},
		{"boarded", "Boarded unit 041", 1007, "Boarded"},
		{"unboarded", "Unboarded unit 041", 1008, "Unboarded"},
		{"landed", "Landed unit 041", 1009, "Landed"},
		{"completed", "Completed unit 041", 1010, "Completed"},
		{"withdrawn", "Withdrawn unit 041", 1011, "Withdrawn"},
		{"reopened", "Reopened unit 041", 1012, "Reopened"},
	}
	createItemsBatch := []map[string]any{
		{"kind": "task", "title": "Status overview task", "issue": 1000},
	}
	for _, spec := range statusSpecs {
		createItemsBatch = append(createItemsBatch, map[string]any{
			"kind": "unit", "title": spec.title, "issue": spec.issue, "parent": "#1000",
		})
	}
	createItemsBatch = append(createItemsBatch, map[string]any{
		"kind": "work-item", "title": "Work item 041", "parent": "#1003",
	})
	var created createResponse
	call(architect, "ledger.create", map[string]any{"items": createItemsBatch}, &created)
	if len(created.Items) != len(createItemsBatch) {
		t.Fatalf("ledger.create returned %d items, want %d", len(created.Items), len(createItemsBatch))
	}
	task := created.Items[0].ID
	units := make(map[string]int64, len(statusSpecs))
	for i, spec := range statusSpecs {
		units[spec.key] = created.Items[i+1].ID
	}
	work := created.Items[len(created.Items)-1].ID

	recordToolCall := func(s *testkit.FakeSession, event string, ids []int64, extra map[string]any) toolCall {
		refs := make([]string, len(ids))
		for i, id := range ids {
			refs[i] = strconv.FormatInt(id, 10)
		}
		args := map[string]any{"items": refs, "event": event}
		for key, value := range extra {
			args[key] = value
		}
		return toolCall{s, "ledger.record", args}
	}
	decodeRecord := func(r testkit.Result, wantLen int) recordResponse {
		var out recordResponse
		decodeResult(t, r, &out)
		requireLocalTimestamps(t, "ledger.record", out)
		bodies = append(bodies, responseBody{label: "ledger.record", raw: r.Body})
		if len(out.Records) != wantLen {
			t.Fatalf("ledger.record returned %d records, want %d", len(out.Records), wantLen)
		}
		return out
	}

	dispatchKeys := []string{"dispatched", "in_progress", "submitted", "returned", "approved", "boarded", "unboarded", "landed", "completed"}
	dispatchIDs := make([]int64, len(dispatchKeys))
	for i, key := range dispatchKeys {
		dispatchIDs[i] = units[key]
	}
	startKeys := []string{"in_progress", "submitted", "returned", "approved", "boarded", "unboarded", "landed", "completed"}
	startIDs := make([]int64, 0, len(startKeys)+1)
	for _, key := range startKeys {
		startIDs = append(startIDs, units[key])
	}
	startIDs = append(startIDs, work)
	submitKeys := []string{"submitted", "returned", "boarded", "unboarded", "landed", "completed"}
	submitIDs := make([]int64, len(submitKeys))
	for i, key := range submitKeys {
		submitIDs[i] = units[key]
	}
	approveKeys := []string{"approved", "boarded", "unboarded", "landed", "completed"}
	approveIDs := make([]int64, len(approveKeys))
	for i, key := range approveKeys {
		approveIDs[i] = units[key]
	}

	wave1 := callOKConcurrent(t,
		recordToolCall(architect, "dispatched", dispatchIDs, map[string]any{"assignee": "engineer-041"}),
		toolCall{architect, "ledger.update", map[string]any{
			"item": strconv.FormatInt(units["created"], 10), "title": "Renamed created unit 041",
		}},
		toolCall{architect, "ledger.decide", map[string]any{
			"item":     strconv.FormatInt(units["in_progress"], 10),
			"question": "Which storage format?", "options": []string{"json", "yaml"},
			"choice": "json", "reason": "Simpler parsing", "undo": "Switch back to yaml",
		}},
		toolCall{architect, "ledger.raise", map[string]any{
			"item": strconv.FormatInt(units["in_progress"], 10),
			"kind": "decision", "question": "Which deployment window?", "context": "Pick a slot for the rollout",
			"options": []string{"morning", "evening"}, "recommendation": "morning",
		}},
		toolCall{architect, "ledger.raise", map[string]any{
			"kind": "blocker", "question": "Which environment for the build?", "context": "Staging is unavailable",
			"options": []string{"staging", "production"}, "recommendation": "staging",
		}},
	)
	decodeRecord(wave1[0], len(dispatchIDs))
	var updated listItemWire
	decodeResult(t, wave1[1], &updated)
	requireLocalTimestamps(t, "ledger.update", updated)
	bodies = append(bodies, responseBody{label: "ledger.update", raw: wave1[1].Body})
	if updated.ID != units["created"] || updated.Title != "Renamed created unit 041" {
		t.Fatalf("ledger.update item = %+v, want renamed created unit %d", updated, units["created"])
	}
	var decisionOut, pendingOne, pendingTwo idResponse
	decodeResult(t, wave1[2], &decisionOut)
	decodeResult(t, wave1[3], &pendingOne)
	decodeResult(t, wave1[4], &pendingTwo)
	for i, label := range []string{"ledger.decide", "ledger.raise", "ledger.raise"} {
		bodies = append(bodies, responseBody{label: label, raw: wave1[2+i].Body})
	}
	if decisionOut.ID == 0 || pendingOne.ID == 0 || pendingTwo.ID == 0 {
		t.Fatalf("decision/pending IDs = %d/%d/%d, want positive", decisionOut.ID, pendingOne.ID, pendingTwo.ID)
	}

	wave2 := callOKConcurrent(t,
		recordToolCall(engineer, "started", startIDs, map[string]any{"branch": "work/041"}),
		toolCall{engineer, "ledger.resolve", map[string]any{
			"pending": pendingTwo.ID, "resolution": "Use the staging environment this week",
		}},
	)
	decodeRecord(wave2[0], len(startIDs))
	var resolved resolveResponse
	decodeResult(t, wave2[1], &resolved)
	requireLocalTimestamps(t, "ledger.resolve", resolved)
	bodies = append(bodies, responseBody{label: "ledger.resolve", raw: wave2[1].Body})
	if resolved.ID != pendingTwo.ID {
		t.Fatalf("ledger.resolve ID = %d, want %d", resolved.ID, pendingTwo.ID)
	}

	submittedResult := callOK(t, engineer, "ledger.record", recordToolCall(engineer, "submitted", submitIDs, map[string]any{"commit": commit}).args)
	decodeRecord(submittedResult, len(submitIDs))

	wave3 := callOKConcurrent(t,
		recordToolCall(architect, "returned", []int64{units["returned"]}, map[string]any{"note": "Revise the implementation"}),
		recordToolCall(architect, "approved", approveIDs, map[string]any{"commit": commit}),
		recordToolCall(architect, "withdrawn", []int64{units["withdrawn"], units["reopened"]}, map[string]any{"note": "Pause work"}),
		recordToolCall(engineer, "replanned", []int64{units["in_progress"]}, map[string]any{"note": "Temporary plan"}),
	)
	decodeRecord(wave3[0], 1)
	decodeRecord(wave3[1], len(approveIDs))
	decodeRecord(wave3[2], 2)
	temporary := decodeRecord(wave3[3], 1)

	var deleted deleteResponse
	call(engineer, "ledger.delete", map[string]any{
		"event": temporary.Records[0].EventID, "reason": "Correct the plan",
	}, &deleted)

	wave4 := callOKConcurrent(t,
		recordToolCall(architect, "boarded", []int64{units["boarded"], units["unboarded"], units["landed"]}, map[string]any{
			"branch": "work/041-board", "commit": commit, "base": base,
		}),
		recordToolCall(architect, "completed", []int64{units["completed"]}, nil),
	)
	decodeRecord(wave4[0], 3)
	decodeRecord(wave4[1], 1)

	wave5 := callOKConcurrent(t,
		recordToolCall(architect, "unboarded", []int64{units["unboarded"]}, map[string]any{"note": "Leave the train for rework"}),
		recordToolCall(architect, "landed", []int64{units["landed"]}, map[string]any{"commit": commit}),
		recordToolCall(architect, "reopened", []int64{units["reopened"]}, map[string]any{"note": "Continue work"}),
	)
	decodeRecord(wave5[0], 1)
	decodeRecord(wave5[1], 1)
	decodeRecord(wave5[2], 1)

	h.Settle()
	h.Clock().Advance(time.Minute)
	h.Settle()

	queries := []toolCall{
		{architect, "ledger.show", nil},
		{architect, "ledger.show", map[string]any{"item": strconv.FormatInt(units["landed"], 10)}},
		{architect, "ledger.show", map[string]any{"item": strconv.FormatInt(units["completed"], 10)}},
		{architect, "ledger.show", map[string]any{"item": strconv.FormatInt(units["withdrawn"], 10)}},
		{architect, "ledger.show", map[string]any{"item": strconv.FormatInt(units["in_progress"], 10)}},
		{architect, "ledger.show", map[string]any{"item": strconv.FormatInt(task, 10)}},
		{architect, "reconcile.list", nil},
	}
	queryResults := callOKConcurrent(t, queries...)
	var projectOut showProjectResponse
	decodeResult(t, queryResults[0], &projectOut)
	requireLocalTimestamps(t, "ledger.show project", projectOut)
	bodies = append(bodies, responseBody{label: "ledger.show", raw: queryResults[0].Body})

	itemQueries := []struct {
		key  int64
		want string
	}{
		{units["landed"], "Landed"},
		{units["completed"], "Completed"},
		{units["withdrawn"], "Withdrawn"},
		{units["in_progress"], "In progress"},
		{task, "Created"},
	}
	observed := make(map[string]bool)
	ourUnits := make(map[int64]bool, len(statusSpecs))
	for _, id := range units {
		ourUnits[id] = true
	}
	for _, item := range projectOut.Items {
		if ourUnits[item.ID] {
			observed[item.Status] = true
		}
	}
	wantChanges := map[int64]map[string]string{
		units["landed"]: {
			"created": "none", "dispatched": "none", "started": "none",
			"submitted": "no-commits", "approved": "no-commits", "boarded": "ready", "landed": "none",
		},
		units["completed"]: {
			"created": "none", "dispatched": "none", "started": "none",
			"submitted": "no-commits", "approved": "no-commits", "completed": "none",
		},
		units["withdrawn"]: {
			"created": "none", "withdrawn": "none",
		},
		units["in_progress"]: {
			"created": "none", "dispatched": "none", "started": "none", "replanned": "none",
		},
		task: {
			"created": "none",
		},
	}
	var taskItem showItemResponse
	for i, expectation := range itemQueries {
		var out showItemResponse
		decodeResult(t, queryResults[i+1], &out)
		requireLocalTimestamps(t, "ledger.show item", out)
		bodies = append(bodies, responseBody{label: "ledger.show item", raw: queryResults[i+1].Body})
		if out.Item.ID != expectation.key {
			t.Fatalf("ledger.show item %d returned item %d", expectation.key, out.Item.ID)
		}
		if out.Item.Status != expectation.want {
			t.Fatalf("item %d status = %q, want %q", expectation.key, out.Item.Status, expectation.want)
		}
		label := fmt.Sprintf("ledger.show item %d", expectation.key)
		rawEvents := rawEventObjects(t, label, queryResults[i+1].Body, len(out.Events))
		want := wantChanges[expectation.key]
		if len(out.Events) != len(want) {
			t.Fatalf("%s events = %d, want %d", label, len(out.Events), len(want))
		}
		seen := make(map[string]bool, len(want))
		for j, event := range out.Events {
			wantChange, ok := want[event.Event]
			if !ok || seen[event.Event] {
				t.Fatalf("%s unexpected event %q", label, event.Event)
			}
			seen[event.Event] = true
			eventLabel := label + " " + event.Event
			switch wantChange {
			case "none":
				assertNoEventChange(t, eventLabel, event, rawEvents[j])
			case "no-commits":
				assertEventChangeStateOnly(t, eventLabel, event, rawEvents[j], "no-commits")
			case "ready":
				assertEventReadyChange(t, eventLabel, event, rawEvents[j], base, commit, 1)
			default:
				t.Fatalf("%s unrecognized change expectation %q", eventLabel, wantChange)
			}
		}
		observed[out.Item.Status] = true
		if expectation.key == task {
			taskItem = out
		}
	}
	if taskItem.Summary != "12 units, 1 landed, 1 completed, 1 withdrawn" {
		t.Fatalf("task summary = %q, want 12 units, 1 landed, 1 completed, 1 withdrawn", taskItem.Summary)
	}
	if len(projectOut.Items) != 11 {
		t.Fatalf("project show returned %d items, want 9 open units, task and work item", len(projectOut.Items))
	}
	for _, spec := range statusSpecs {
		if !observed[spec.status] {
			t.Fatalf("status %q did not appear in query responses; observed %v", spec.status, observed)
		}
	}
	if len(observed) != len(statusSpecs) {
		t.Fatalf("observed %d statuses %v, want %d", len(observed), observed, len(statusSpecs))
	}

	var reconcileOut reconcileListResponse
	decodeResult(t, queryResults[6], &reconcileOut)
	requireLocalTimestamps(t, "reconcile.list", reconcileOut)
	bodies = append(bodies, responseBody{label: "reconcile.list", raw: queryResults[6].Body})
	foundApproved := false
	for _, anomaly := range reconcileOut.Anomalies {
		if anomaly.Item != nil && anomaly.Item.ID == units["approved"] && anomaly.Kind == "previous-mismatch" {
			foundApproved = true
		}
	}
	if !foundApproved {
		t.Fatalf("reconcile.list anomalies = %+v, want previous-mismatch for approved unit", reconcileOut.Anomalies)
	}

	if len(bodies) < 25 {
		t.Fatalf("captured %d responses, want responses from every registration and query", len(bodies))
	}
	for _, body := range bodies {
		requireNoNextStepText(t, body.label, body.raw)
	}
}

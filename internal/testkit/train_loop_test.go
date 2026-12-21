package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

// TestTrainHarnessClosedLoopLand runs the minimal real train closed loop:
// submit through MCP with an explicit project, poll a scripted required check
// on FakeGitHub, complete it, land through the sandbox remote bridge and verify
// status, events, report and credential isolation.
func TestTrainHarnessClosedLoopLand(t *testing.T) {
	const project = "acme/loop"
	loop := NewTrainLoop(t, project).Start()
	initialHead, ok := loop.Repo.RemoteHead(loop.Target)
	if !ok || initialHead == "" {
		t.Fatalf("initial remote %s head = %q, %v, want non-empty", loop.Target, initialHead, ok)
	}

	const branch = "train/main/seg-live"
	head, base := loop.CreateSegmentBranch(branch, map[string]string{"loop.txt": "landed\n"})
	if base != initialHead {
		t.Errorf("segment base = %q, want initial target head %q", base, initialHead)
	}
	if head == "" || head == base {
		t.Fatalf("segment head = %q, want a commit after base %q", head, base)
	}
	if got, ok := loop.Repo.RemoteHead(branch); !ok || got != head {
		t.Errorf("remote segment branch head = %q, %v, want %q", got, ok, head)
	}

	check := loop.ScriptRequiredCheck("ci/unit", head, branch)
	if check.CheckID <= 0 || check.RunID <= 0 || check.SuiteID <= 0 || check.JobID <= 0 {
		t.Fatalf("scripted check = %+v, want positive identifiers", check)
	}

	var responseBodies [][]byte
	submitResult := loop.Submit(TrainLoopSubmit{
		Project:     project,
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         "loop-happy",
		RequestedBy: loop.SessionName,
	})
	submitBody := requireTrainOK(t, submitResult, "train.submit")
	responseBodies = append(responseBodies, submitBody)
	submit := decodeLoopJSON[train.SubmitResponse](t, "train.submit", submitBody)
	if submit.SegmentID <= 0 || submit.State != "accepted" || submit.Position != 1 || submit.AcceptedAt.IsZero() || len(submit.VoidedSegments) != 0 || submit.Cursor <= 0 {
		t.Errorf("train.submit response = %+v, want accepted first segment", submit)
	}

	loop.Sync()
	status, statusBody := trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if status.Target != loop.Target || status.TargetHead != base || status.NextBase != head {
		t.Errorf("status heads target=%q target_head=%q next_base=%q, want %q %q %q", status.Target, status.TargetHead, status.NextBase, loop.Target, base, head)
	}
	if len(status.Segments) != 1 {
		t.Fatalf("open segments = %d, want 1", len(status.Segments))
	}
	segment := status.Segments[0]
	if segment.SegmentID != submit.SegmentID || segment.State != "checking" || segment.Kind != "segment" || segment.Branch != branch || segment.Base != base || segment.Head != head || segment.Tag != "loop-happy" || segment.RequestedBy != loop.SessionName {
		t.Errorf("segment status = %+v, want checking submitted segment", segment)
	}
	if segment.CheckPR == nil || *segment.CheckPR <= 0 {
		t.Fatalf("segment check_pr = %v, want positive pull request number", segment.CheckPR)
	}
	checkPR := *segment.CheckPR
	prs := loop.Harness.GitHub().PullRequests(project)
	if len(prs) != 1 {
		t.Fatalf("pull requests = %d, want 1", len(prs))
	}
	if pr := prs[0]; pr.Number != checkPR || pr.State != "open" || pr.Head != branch || pr.Base != loop.Target || pr.HeadSHA != head {
		t.Errorf("check pull request = %+v, want open #%d %s -> %s at %s", pr, checkPR, branch, loop.Target, head)
	}

	loop.Advance(20 * time.Second)
	loop.Sync()
	status, statusBody = trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if len(status.Segments) != 1 || status.Segments[0].State != "checking" {
		t.Fatalf("segments after first poll = %+v, want one checking segment", status.Segments)
	}
	events, eventsBody := trainLoopEvents(t, loop)
	responseBodies = append(responseBodies, eventsBody)
	assertTrainLoopEventTypes(t, events.Events, []string{"segment_accepted", "run_started"})
	assertTrainLoopEventEnvelope(t, loop.Target, events.Events)
	if ev := events.Events[0]; ev.SegmentID != submit.SegmentID || ev.Kind != "segment" || ev.Branch != branch || ev.Base != base || ev.Head != head || ev.Tag != "loop-happy" || ev.RequestedBy != loop.SessionName {
		t.Errorf("segment_accepted event = %+v, want submitted segment fields", ev)
	}
	if ev := events.Events[1]; ev.SegmentID != submit.SegmentID || ev.RunID != check.RunID || ev.RunURL == "" || ev.Trigger != "initial" || ev.StartedAt.IsZero() {
		t.Errorf("run_started event = %+v, want run %d with initial trigger", ev, check.RunID)
	}

	loop.CompleteCheck(check, "success")
	loop.Advance(20 * time.Second)
	loop.Sync()
	status, statusBody = trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if status.TargetHead != head || status.NextBase != head || len(status.Segments) != 0 || status.Broken != nil || status.Paused.Paused || status.ObservedAt.IsZero() {
		t.Errorf("final status = %+v, want landed head %q with no open segments", status, head)
	}
	if got, ok := loop.Repo.RemoteHead(loop.Target); !ok || got != head {
		t.Errorf("remote target head after landing = %q, %v, want %q", got, ok, head)
	}
	if _, ok := loop.Repo.RemoteHead(branch); ok {
		t.Errorf("remote segment branch %q still exists after landing cleanup", branch)
	}
	prs = loop.Harness.GitHub().PullRequests(project)
	if len(prs) != 1 || prs[0].Number != checkPR || prs[0].State != "closed" {
		t.Errorf("pull requests after landing = %+v, want closed #%d", prs, checkPR)
	}

	patches := loopRequests(loop.Harness.GitHub(), http.MethodPatch, fmt.Sprintf("/repos/%s/git/refs/heads/%s", project, loop.Target))
	if len(patches) != 1 {
		t.Fatalf("target ref PATCH requests = %d, want 1", len(patches))
	}
	if patch := patches[0]; !patch.Modelled || patch.Status != http.StatusOK {
		t.Errorf("target ref PATCH = %+v, want modelled 200", patch)
	} else {
		var update struct {
			SHA   string `json:"sha"`
			Force bool   `json:"force"`
		}
		if err := json.Unmarshal(patch.Body, &update); err != nil {
			t.Errorf("decode target ref PATCH body %s: %v", patch.Body, err)
		} else if update.SHA != head || update.Force {
			t.Errorf("target ref PATCH = %+v, want non-forced %s", update, head)
		}
	}

	events, eventsBody = trainLoopEvents(t, loop)
	responseBodies = append(responseBodies, eventsBody)
	assertTrainLoopEventEnvelope(t, loop.Target, events.Events)
	assertTrainLoopEventTypes(t, events.Events, []string{
		"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed",
	})
	if events.HasMore || events.NextCursor != events.Events[len(events.Events)-1].ID || status.Cursor != events.NextCursor {
		t.Errorf("event cursor has_more=%v next_cursor=%d last=%d status_cursor=%d", events.HasMore, events.NextCursor, events.Events[len(events.Events)-1].ID, status.Cursor)
	}
	if ev := events.Events[2]; ev.SegmentID != submit.SegmentID || ev.RunID != check.RunID || ev.RunURL == "" || ev.Verdict != "passed" || ev.Conclusion != "success" || ev.StartedAt.IsZero() || ev.EndedAt.IsZero() || len(ev.FailedJobs) != 0 {
		t.Errorf("run_finished event = %+v, want passed run %d", ev, check.RunID)
	}
	if ev := events.Events[3]; ev.SegmentID != submit.SegmentID || !slices.Contains(ev.RunIDs, check.RunID) || ev.AcceptedFailure {
		t.Errorf("segment_passed event = %+v, want run %d accepted_failure=false", ev, check.RunID)
	}
	if ev := events.Events[4]; ev.SegmentID != submit.SegmentID || ev.Base != base || ev.Head != head || ev.LandedAt.IsZero() || ev.DurationSeconds != 40 {
		t.Errorf("segment_landed event = %+v, want segment landed at +40s", ev)
	}

	report, reportBody := trainLoopReport(t, loop)
	responseBodies = append(responseBodies, reportBody)
	if report.Target != loop.Target || len(report.Landed) != 1 || len(report.Voided) != 0 {
		t.Fatalf("report = %+v, want one landed and no voided", report)
	}
	if landed := report.Landed[0]; landed.SegmentID != submit.SegmentID || landed.Tag != "loop-happy" || landed.Base != base || landed.Head != head || landed.LandedAt.IsZero() || landed.DurationSeconds != 40 {
		t.Errorf("report landed = %+v, want landed segment %d", landed, submit.SegmentID)
	}

	loop.AssertNoCredentialLeak(responseBodies...)
}

// TestTrainHarnessClosedLoopCancel uses the session-default project resolution,
// lands a first segment, then submits and cancels a second segment in flight to
// prove voiding, next_base rollback and cleanup actions.
func TestTrainHarnessClosedLoopCancel(t *testing.T) {
	const project = "acme/cancel"
	loop := NewTrainLoop(t, project).Start()
	var responseBodies [][]byte

	const branch1 = "train/main/seg-one"
	head1, base1 := loop.CreateSegmentBranch(branch1, map[string]string{"one.txt": "one\n"})
	check1 := loop.ScriptRequiredCheck("ci/unit", head1, branch1)
	submit1Result := loop.Submit(TrainLoopSubmit{
		Branch: branch1,
		Head:   head1,
		Base:   base1,
		Tag:    "loop-first",
	})
	submit1Body := requireTrainOK(t, submit1Result, "train.submit first")
	responseBodies = append(responseBodies, submit1Body)
	submit1 := decodeLoopJSON[train.SubmitResponse](t, "train.submit first", submit1Body)
	if submit1.SegmentID <= 0 || submit1.State != "accepted" || submit1.Position != 1 {
		t.Fatalf("first submit = %+v, want accepted segment", submit1)
	}
	loop.Sync()
	status, statusBody := trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if len(status.Segments) != 1 || status.Segments[0].RequestedBy != loop.SessionName {
		t.Fatalf("status after first submit = %+v, want checking segment with session default project", status)
	}
	if status.Segments[0].CheckPR == nil || *status.Segments[0].CheckPR <= 0 {
		t.Fatalf("first segment check_pr = %v, want positive", status.Segments[0].CheckPR)
	}
	pr1 := *status.Segments[0].CheckPR
	loop.Advance(20 * time.Second)
	loop.Sync()
	loop.CompleteCheck(check1, "success")
	loop.Advance(20 * time.Second)
	loop.Sync()
	status, statusBody = trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if status.TargetHead != head1 || status.NextBase != head1 || len(status.Segments) != 0 {
		t.Fatalf("status after first landing = %+v, want head %q and no open segments", status, head1)
	}
	if got, ok := loop.Repo.RemoteHead(loop.Target); !ok || got != head1 {
		t.Fatalf("remote target head after first landing = %q, %v, want %q", got, ok, head1)
	}

	const branch2 = "train/main/seg-two"
	head2, base2 := loop.CreateSegmentBranch(branch2, map[string]string{"two.txt": "two\n"})
	if base2 != head1 || head2 == "" || head2 == head1 {
		t.Fatalf("second segment base=%q head=%q, want base %q and a new head", base2, head2, head1)
	}
	check2 := loop.ScriptRequiredCheck("ci/unit", head2, branch2)
	submit2Result := loop.Submit(TrainLoopSubmit{
		Branch: branch2,
		Head:   head2,
		Base:   base2,
		Tag:    "loop-second",
	})
	submit2Body := requireTrainOK(t, submit2Result, "train.submit second")
	responseBodies = append(responseBodies, submit2Body)
	submit2 := decodeLoopJSON[train.SubmitResponse](t, "train.submit second", submit2Body)
	if submit2.SegmentID <= submit1.SegmentID || submit2.State != "accepted" || submit2.Position != 1 {
		t.Fatalf("second submit = %+v, want accepted segment after %d", submit2, submit1.SegmentID)
	}
	loop.Sync()
	status, statusBody = trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if len(status.Segments) != 1 || status.Segments[0].SegmentID != submit2.SegmentID || status.Segments[0].CheckPR == nil {
		t.Fatalf("status after second submit = %+v, want checking segment %d with PR", status, submit2.SegmentID)
	}
	pr2 := *status.Segments[0].CheckPR
	loop.Advance(20 * time.Second)
	loop.Sync()
	status, statusBody = trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if len(status.Segments) != 1 || status.Segments[0].State != "checking" {
		t.Fatalf("segments before cancel = %+v, want second segment still checking", status.Segments)
	}

	cancelResult := loop.Session.CallRaw("train.cancel", map[string]any{
		"id":   submit2.SegmentID,
		"body": map[string]any{"reason": "obsolete work", "requested_by": loop.SessionName},
	})
	cancelBody := requireTrainOK(t, cancelResult, "train.cancel")
	responseBodies = append(responseBodies, cancelBody)
	cancel := decodeLoopJSON[train.CancelResponse](t, "train.cancel", cancelBody)
	if !slices.Equal(cancel.VoidedSegments, []int64{submit2.SegmentID}) || cancel.NextBase != head1 || cancel.Cursor <= submit2.Cursor {
		t.Errorf("cancel response = %+v, want voided %d next_base %q cursor > %d", cancel, submit2.SegmentID, head1, submit2.Cursor)
	}
	loop.Sync()
	status, statusBody = trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if status.TargetHead != head1 || status.NextBase != head1 || len(status.Segments) != 0 {
		t.Errorf("status after cancel = %+v, want target_head and next_base %q with no open segments", status, head1)
	}
	if got, ok := loop.Repo.RemoteHead(loop.Target); !ok || got != head1 {
		t.Errorf("remote target head after cancel = %q, %v, want %q", got, ok, head1)
	}
	if got, ok := loop.Repo.RemoteHead(branch2); !ok || got != head2 {
		t.Errorf("remote cancelled branch %q = %q, %v, want retained head %q", branch2, got, ok, head2)
	}
	prs := loop.Harness.GitHub().PullRequests(project)
	if len(prs) != 2 || prs[0].Number != pr1 || prs[0].State != "closed" || prs[1].Number != pr2 || prs[1].State != "closed" {
		t.Errorf("pull requests after cancel = %+v, want closed #%d and #%d", prs, pr1, pr2)
	}
	cancels := loopRequests(loop.Harness.GitHub(), http.MethodPost, fmt.Sprintf("/repos/%s/actions/runs/%d/cancel", project, check2.RunID))
	if len(cancels) != 1 || !cancels[0].Modelled || cancels[0].Status != http.StatusAccepted {
		t.Errorf("workflow run cancel requests = %+v, want one modelled 202", cancels)
	}

	events, eventsBody := trainLoopEvents(t, loop)
	responseBodies = append(responseBodies, eventsBody)
	assertTrainLoopEventEnvelope(t, loop.Target, events.Events)
	assertTrainLoopEventTypes(t, events.Events, []string{
		"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed",
		"segment_accepted", "run_started", "segment_voided",
	})
	secondAccepted := events.Events[5]
	if secondAccepted.SegmentID != submit2.SegmentID || secondAccepted.Branch != branch2 || secondAccepted.Base != head1 || secondAccepted.Head != head2 || secondAccepted.Tag != "loop-second" || secondAccepted.RequestedBy != loop.SessionName {
		t.Errorf("second segment_accepted = %+v, want segment %d", secondAccepted, submit2.SegmentID)
	}
	if ev := events.Events[6]; ev.SegmentID != submit2.SegmentID || ev.RunID != check2.RunID || ev.Trigger != "initial" || ev.StartedAt.IsZero() {
		t.Errorf("second run_started = %+v, want run %d", ev, check2.RunID)
	}
	if ev := events.Events[7]; ev.SegmentID != submit2.SegmentID || ev.Branch != branch2 || ev.Head != head2 || ev.Reason != "cancelled" || ev.ReasonDetail != "obsolete work" || ev.By != loop.SessionName || ev.NextBase != head1 {
		t.Errorf("segment_voided = %+v, want cancelled segment %d rolled back to %q", ev, submit2.SegmentID, head1)
	}
	if events.HasMore || events.NextCursor != events.Events[len(events.Events)-1].ID || status.Cursor != events.NextCursor {
		t.Errorf("event cursor has_more=%v next_cursor=%d last=%d status_cursor=%d", events.HasMore, events.NextCursor, events.Events[len(events.Events)-1].ID, status.Cursor)
	}

	report, reportBody := trainLoopReport(t, loop)
	responseBodies = append(responseBodies, reportBody)
	if report.Target != loop.Target || len(report.Landed) != 1 || len(report.Voided) != 1 {
		t.Fatalf("report = %+v, want one landed and one voided", report)
	}
	if landed := report.Landed[0]; landed.SegmentID != submit1.SegmentID || landed.Tag != "loop-first" || landed.Base != base1 || landed.Head != head1 {
		t.Errorf("report landed = %+v, want first segment %d", landed, submit1.SegmentID)
	}
	if voided := report.Voided[0]; voided.SegmentID != submit2.SegmentID || voided.Tag != "loop-second" || voided.Reason != "cancelled" || voided.ReasonDetail != "obsolete work" || voided.VoidedAt.IsZero() {
		t.Errorf("report voided = %+v, want second segment %d cancelled", voided, submit2.SegmentID)
	}

	loop.AssertNoCredentialLeak(responseBodies...)
}

// TestTrainHarnessClosedLoopMCPSurface checks the closed-loop session's MCP
// names and display prefix, the absent legacy route and shared apperr project
// scope errors over HTTP and MCP.
func TestTrainHarnessClosedLoopMCPSurface(t *testing.T) {
	const project = "acme/surface"
	loop := NewTrainLoop(t, project).Start()
	var responseBodies [][]byte

	tools, err := loop.Session.Tools()
	if err != nil {
		t.Fatalf("list MCP tools: %v", err)
	}
	byName := make(map[string]Tool, len(tools))
	for _, tool := range tools {
		byName[tool.Name] = tool
		if strings.Contains(tool.Name, "merge-train") {
			t.Errorf("MCP tool %q exposes a legacy merge-train name", tool.Name)
		}
	}
	manifest := loadTrainToolsManifest(t)
	for _, entry := range manifest.Tools {
		tool, ok := byName[entry.Name]
		if !ok {
			t.Errorf("MCP server has no manifest tool %q", entry.Name)
			continue
		}
		validateToolProjectSchema(t, entry.Name, tool.InputSchema)
		display := trainToolDisplayName(entry.Name)
		if !strings.HasPrefix(display, "mcp__devflow__train_") {
			t.Errorf("display name for %q = %q, want mcp__devflow__train_ prefix", entry.Name, display)
		}
		if strings.Contains(display, "merge-train") {
			t.Errorf("display name for %q = %q exposes legacy prefix", entry.Name, display)
		}
	}
	for _, absent := range []string{"train.watch", "train.event"} {
		if _, ok := byName[absent]; ok {
			t.Errorf("non-tool %q is listed by tools/list", absent)
		}
	}

	status, body := trainLoopHTTPDo(t, http.MethodGet, loop.Harness.URL()+"/mcp/train", nil)
	if status != http.StatusNotFound {
		t.Errorf("GET /mcp/train = %d, want 404; body %s", status, body)
	}
	responseBodies = append(responseBodies, body)
	jsonRPC := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	status, body = trainLoopHTTPDo(t, http.MethodPost, loop.Harness.URL()+"/mcp/train", jsonRPC)
	if status != http.StatusNotFound {
		t.Errorf("POST /mcp/train = %d, want 404; body %s", status, body)
	}
	responseBodies = append(responseBodies, body)

	pauseBody := []byte(fmt.Sprintf(`{"reason":"scope probe","requested_by":%q}`, loop.SessionName))
	pauseURL := loop.Harness.URL() + "/api/v1/trains/" + loop.Target + "/pause"
	status, body = trainLoopHTTPDo(t, http.MethodPost, pauseURL, pauseBody)
	if status != http.StatusBadRequest {
		t.Errorf("POST pause without project or session = %d, want 400; body %s", status, body)
	}
	responseBodies = append(responseBodies, body)
	assertTrainLoopSharedProblem(t, "pause without project", status, body, http.StatusBadRequest, apperr.InvalidArgument)

	status, body = trainLoopHTTPDo(t, http.MethodPost, pauseURL+"?project="+url.QueryEscape("acme/unknown"), pauseBody)
	if status != http.StatusNotFound {
		t.Errorf("POST pause for unknown project = %d, want 404; body %s", status, body)
	}
	responseBodies = append(responseBodies, body)
	assertTrainLoopSharedProblem(t, "pause unknown project", status, body, http.StatusNotFound, apperr.NotFound)

	mcpPause := loop.Session.CallRaw("train.pause", map[string]any{
		"target":  loop.Target,
		"project": "acme/unknown",
		"body":    map[string]any{"reason": "scope probe", "requested_by": loop.SessionName},
	})
	if mcpPause.Err != nil {
		t.Fatalf("train.pause unknown project failed: %v", mcpPause.Err)
	}
	responseBodies = append(responseBodies, []byte(mcpPause.Body))
	if mcpPause.Status != http.StatusNotFound || mcpPause.Code != string(apperr.NotFound) {
		t.Errorf("train.pause unknown project status=%d code=%q, want 404 %q; body %s", mcpPause.Status, mcpPause.Code, apperr.NotFound, mcpPause.Body)
	}
	assertTrainLoopSharedProblem(t, "MCP pause unknown project", mcpPause.Status, []byte(mcpPause.Body), http.StatusNotFound, apperr.NotFound)

	loop.AssertNoCredentialLeak(responseBodies...)
}

// TestTrainHarnessClosedLoopEventStream checks events/list declares train.event
// with its explicit project schema and Guard semantics, then subscribes to
// train.event through FakeSession and observes the accepted-through-landed
// events of the closed-loop fixture until closing the stream.
func TestTrainHarnessClosedLoopEventStream(t *testing.T) {
	const project = "acme/stream"
	loop := NewTrainLoop(t, project).Start()
	var responseBodies [][]byte
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	listed, err := loop.Session.ListEvents(ctx)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if listed.ResultType != "complete" {
		t.Errorf("events/list resultType = %q, want complete", listed.ResultType)
	}
	var eventType *EventType
	for i := range listed.Events {
		if listed.Events[i].Name != "train.event" {
			continue
		}
		if eventType != nil {
			t.Fatal("events/list lists train.event more than once")
		}
		eventType = &listed.Events[i]
	}
	if eventType == nil {
		t.Fatalf("events/list does not include train.event: %+v", listed.Events)
	}
	if eventType.Title != "Train event" {
		t.Errorf("train.event title = %q, want Train event", eventType.Title)
	}
	if !strings.Contains(strings.ToLower(eventType.Description), "explicit project") {
		t.Errorf("train.event description = %q, want explicit project requirement", eventType.Description)
	}
	if !slices.Equal(eventType.Delivery, []string{"push"}) {
		t.Errorf("train.event delivery = %v, want [push]", eventType.Delivery)
	}
	var inputSchema struct {
		Type                 string   `json:"type"`
		Required             []string `json:"required"`
		AdditionalProperties *bool    `json:"additionalProperties"`
		Properties           map[string]struct {
			Type        string `json:"type"`
			MinLength   int    `json:"minLength"`
			Pattern     string `json:"pattern"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if inputErr := json.Unmarshal(eventType.InputSchema, &inputSchema); inputErr != nil {
		t.Fatalf("decode train.event inputSchema %s: %v", eventType.InputSchema, inputErr)
	}
	if inputSchema.Type != "object" || inputSchema.AdditionalProperties == nil || *inputSchema.AdditionalProperties {
		t.Errorf("train.event inputSchema = %s, want object with additionalProperties false", eventType.InputSchema)
	}
	for _, name := range []string{"project", "target"} {
		if !slices.Contains(inputSchema.Required, name) {
			t.Errorf("train.event inputSchema required = %v, want %q", inputSchema.Required, name)
		}
		if _, ok := inputSchema.Properties[name]; !ok {
			t.Errorf("train.event inputSchema lacks %q property", name)
		}
	}
	if prop := inputSchema.Properties["project"]; prop.Type != "string" || prop.MinLength != 1 || prop.Pattern == "" || !strings.Contains(strings.ToLower(prop.Description), "explicit") {
		t.Errorf("train.event project schema = %+v, want non-empty patterned string with explicit description", prop)
	}
	var payloadSchema struct {
		Type     string                     `json:"type"`
		Required []string                   `json:"required"`
		Defs     map[string]json.RawMessage `json:"$defs"`
	}
	if payloadErr := json.Unmarshal(eventType.PayloadSchema, &payloadSchema); payloadErr != nil {
		t.Fatalf("decode train.event payloadSchema %s: %v", eventType.PayloadSchema, payloadErr)
	}
	if payloadSchema.Type != "object" {
		t.Errorf("train.event payloadSchema type = %q, want object", payloadSchema.Type)
	}
	for _, name := range []string{"id", "type", "at", "target", "schema_version"} {
		if !slices.Contains(payloadSchema.Required, name) {
			t.Errorf("train.event payloadSchema required = %v, want %q", payloadSchema.Required, name)
		}
	}
	for _, name := range []string{"FailureCheck", "FailureEvidence", "FixedBy"} {
		if _, ok := payloadSchema.Defs[name]; !ok {
			t.Errorf("train.event payloadSchema $defs lacks %q", name)
		}
	}

	for _, tc := range []struct {
		name        string
		arguments   map[string]any
		wantStatus  int
		wantCode    int64
		wantMessage string
	}{
		{
			name:        "missing project",
			arguments:   map[string]any{"target": loop.Target},
			wantStatus:  http.StatusBadRequest,
			wantCode:    -32602,
			wantMessage: "schema",
		},
		{
			name:        "disallowed target",
			arguments:   map[string]any{"project": project, "target": "release"},
			wantStatus:  http.StatusBadRequest,
			wantCode:    -32602,
			wantMessage: "guard",
		},
		{
			name:        "unknown project",
			arguments:   map[string]any{"project": "acme/unknown", "target": loop.Target},
			wantStatus:  http.StatusOK,
			wantCode:    -32024,
			wantMessage: "guard",
		},
	} {
		t.Run("refusal/"+tc.name, func(t *testing.T) {
			stream, openErr := loop.Session.OpenEventStream(ctx, EventsStreamOptions{
				Name:      "train.event",
				Arguments: tc.arguments,
			})
			if stream != nil {
				_ = stream.Close()
				t.Fatalf("OpenEventStream returned stream %#v, want nil", stream)
			}
			requireEventStreamRefusal(t, tc.name, openErr, tc.wantStatus, tc.wantCode, tc.wantMessage)
		})
	}

	statusBefore, statusBody := trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	stream, err := loop.Session.OpenEventStream(ctx, EventsStreamOptions{
		Name:      "train.event",
		Arguments: map[string]any{"project": project, "target": loop.Target},
	})
	if err != nil {
		t.Fatalf("OpenEventStream: %v", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = stream.Close()
		}
	}()
	active, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("Next active frame: %v", err)
	}
	if active.Kind != EventFrameActive || active.Active == nil || active.SubscriptionID == "" {
		t.Fatalf("first event frame = %+v, want active with subscription id", active)
	}
	wantActiveCursor := strconv.FormatInt(statusBefore.Cursor, 10)
	if active.Active.Cursor != wantActiveCursor {
		t.Errorf("active cursor = %q, want status cursor %q", active.Active.Cursor, wantActiveCursor)
	}
	if active.Active.Truncated {
		t.Errorf("active frame truncated without a requested cursor")
	}
	if active.Active.HeartbeatMs <= 0 || active.Active.HeartbeatMs > 60000 {
		t.Errorf("active heartbeatMs = %d, want positive within 60000", active.Active.HeartbeatMs)
	}

	const branch = "train/main/seg-stream"
	head, base := loop.CreateSegmentBranch(branch, map[string]string{"stream.txt": "stream\n"})
	check := loop.ScriptRequiredCheck("ci/unit", head, branch)
	submitResult := loop.Submit(TrainLoopSubmit{
		Project:     project,
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         "stream-smoke",
		RequestedBy: loop.SessionName,
	})
	submitBody := requireTrainOK(t, submitResult, "train.submit")
	responseBodies = append(responseBodies, submitBody)
	submit := decodeLoopJSON[train.SubmitResponse](t, "train.submit", submitBody)
	if submit.SegmentID <= 0 || submit.State != "accepted" {
		t.Fatalf("train.submit = %+v, want accepted segment", submit)
	}
	loop.Sync()
	loop.Advance(20 * time.Second)
	loop.Sync()
	loop.CompleteCheck(check, "success")
	loop.Advance(20 * time.Second)
	loop.Sync()

	var wireEvents []train.Event
collect:
	for {
		frame, err := stream.Next(ctx)
		if err != nil {
			t.Fatalf("Next after %d streamed events: %v", len(wireEvents), err)
		}
		switch frame.Kind {
		case EventFrameHeartbeat:
			continue
		case EventFrameEvent:
			if frame.Event == nil {
				t.Fatal("event frame has nil Event")
			}
			if frame.SubscriptionID != active.SubscriptionID {
				t.Errorf("event subscription id = %q, want %q", frame.SubscriptionID, active.SubscriptionID)
			}
			if frame.Event.Name != "train.event" {
				t.Errorf("event name = %q, want train.event", frame.Event.Name)
			}
			var event train.Event
			if err := json.Unmarshal(frame.Event.Data, &event); err != nil {
				t.Fatalf("decode streamed event data %s: %v", frame.Event.Data, err)
			}
			idText := strconv.FormatInt(event.ID, 10)
			if frame.Event.EventID != idText || frame.Event.Cursor != idText {
				t.Errorf("streamed event id=%q cursor=%q, want both %q", frame.Event.EventID, frame.Event.Cursor, idText)
			}
			at, err := time.Parse(time.RFC3339Nano, frame.Event.Timestamp)
			if err != nil {
				t.Errorf("streamed event timestamp %q: %v", frame.Event.Timestamp, err)
			} else if !at.Equal(event.At) {
				t.Errorf("streamed event timestamp = %v, payload at = %v", at, event.At)
			}
			if event.Target != loop.Target || event.SchemaVersion != 1 || event.ID <= statusBefore.Cursor {
				t.Errorf("streamed event = %+v, want target %q schema 1 and id above cursor %d", event, loop.Target, statusBefore.Cursor)
			}
			wireEvents = append(wireEvents, event)
			if event.Type == "segment_landed" {
				break collect
			}
		case EventFrameActive:
			t.Fatalf("unexpected active frame before landing: %+v", frame)
		case EventFrameError, EventFrameTerminated, EventFrameResult:
			t.Fatalf("unexpected stream frame %+v", frame)
		default:
			t.Fatalf("unknown stream frame kind %q", frame.Kind)
		}
	}
	assertTrainLoopEventTypes(t, wireEvents, []string{
		"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed",
	})
	assertTrainLoopEventEnvelope(t, loop.Target, wireEvents)
	if event := wireEvents[0]; event.SegmentID != submit.SegmentID || event.Kind != "segment" || event.Branch != branch || event.Base != base || event.Head != head || event.Tag != "stream-smoke" || event.RequestedBy != loop.SessionName {
		t.Errorf("streamed segment_accepted = %+v, want submitted segment fields", event)
	}
	if event := wireEvents[4]; event.SegmentID != submit.SegmentID || event.Base != base || event.Head != head || event.LandedAt.IsZero() || event.DurationSeconds != 40 {
		t.Errorf("streamed segment_landed = %+v, want segment landed at +40s", event)
	}

	if err := stream.Close(); err != nil {
		t.Errorf("stream.Close: %v", err)
	}
	closed = true
	if _, err := stream.Next(ctx); !errors.Is(err, ErrEventStreamClosed) {
		t.Errorf("Next after Close = %v, want ErrEventStreamClosed", err)
	}

	statusAfter, statusAfterBody := trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusAfterBody)
	if statusAfter.TargetHead != head || statusAfter.Cursor != wireEvents[len(wireEvents)-1].ID {
		t.Errorf("status after streamed landing = head %q cursor %d, want %q %d", statusAfter.TargetHead, statusAfter.Cursor, head, wireEvents[len(wireEvents)-1].ID)
	}
	persisted, persistedBody := trainLoopEvents(t, loop)
	responseBodies = append(responseBodies, persistedBody)
	assertTrainLoopEventEnvelope(t, loop.Target, persisted.Events)
	assertTrainLoopEventTypes(t, persisted.Events, []string{
		"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed",
	})
	tail := make([]train.Event, 0, len(persisted.Events))
	for _, event := range persisted.Events {
		if event.ID > statusBefore.Cursor {
			tail = append(tail, event)
		}
	}
	if len(tail) != len(wireEvents) {
		t.Fatalf("persisted events after cursor = %d, streamed = %d", len(tail), len(wireEvents))
	}
	for i := range wireEvents {
		if tail[i].ID != wireEvents[i].ID || tail[i].Type != wireEvents[i].Type {
			t.Errorf("persisted event[%d] = (%d, %q), streamed = (%d, %q)", i, tail[i].ID, tail[i].Type, wireEvents[i].ID, wireEvents[i].Type)
		}
	}
	loop.AssertNoCredentialLeak(responseBodies...)
}

// TestTrainHarnessClosedLoopKillRestart kills the service after the target ref
// update is applied but before the landing response is recorded, restarts the
// fixture and checks recovery lands the segment once with consistent state.
func TestTrainHarnessClosedLoopKillRestart(t *testing.T) {
	const project = "acme/crash"
	loop := NewTrainLoop(t, project).Start()
	var responseBodies [][]byte

	const branch = "train/main/seg-crash"
	head, base := loop.CreateSegmentBranch(branch, map[string]string{"crash.txt": "crash\n"})
	check := loop.ScriptRequiredCheck("ci/unit", head, branch)
	submitResult := loop.Submit(TrainLoopSubmit{
		Project: project,
		Branch:  branch,
		Head:    head,
		Base:    base,
		Tag:     "crash-smoke",
	})
	submitBody := requireTrainOK(t, submitResult, "train.submit")
	responseBodies = append(responseBodies, submitBody)
	submit := decodeLoopJSON[train.SubmitResponse](t, "train.submit", submitBody)
	if submit.SegmentID <= 0 || submit.State != "accepted" {
		t.Fatalf("train.submit = %+v, want accepted segment", submit)
	}
	loop.Sync()
	loop.Advance(20 * time.Second)
	loop.Sync()
	loop.CompleteCheck(check, "success")

	statusBefore, statusBody := trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if len(statusBefore.Segments) != 1 || statusBefore.Segments[0].State != "checking" {
		t.Fatalf("segments before completion tick = %+v, want one checking segment", statusBefore.Segments)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	var killOnce atomic.Bool
	killed := make(chan struct{})
	loop.Harness.GitHub().AbortAt("PATCH /repos/{owner}/{repo}/git/refs/heads/{branch...}", fakegithub.HookAfter, func() bool {
		if !killOnce.CompareAndSwap(false, true) {
			return false
		}
		loop.Harness.Kill()
		close(killed)
		return true
	})

	syncDone := make(chan Result, 1)
	go func() {
		syncDone <- loop.Session.CallRaw("train.sync", map[string]any{
			"project": project,
			"target":  loop.Target,
		})
	}()
	select {
	case <-killed:
	case <-ctx.Done():
		t.Fatalf("train.sync did not reach the target ref update: %v", ctx.Err())
	}
	select {
	case result := <-syncDone:
		if result.Err == nil {
			t.Errorf("train.sync across a killed landing = %+v, want transport error", result)
		}
	case <-ctx.Done():
		t.Fatalf("train.sync did not return after the service was killed: %v", ctx.Err())
	}

	if got, ok := loop.Repo.RemoteHead(loop.Target); !ok || got != head {
		t.Fatalf("remote target head after killed landing = %q, %v, want %q", got, ok, head)
	}
	targetRefPath := fmt.Sprintf("/repos/%s/git/refs/heads/%s", project, loop.Target)
	if patches := loopRequests(loop.Harness.GitHub(), http.MethodPatch, targetRefPath); len(patches) != 1 {
		t.Fatalf("target ref PATCH requests after crash = %d, want 1", len(patches))
	}

	firstURL := loop.Harness.URL()
	loop.Harness.Restart()
	if got := loop.Harness.URL(); got != firstURL {
		t.Errorf("URL after Restart = %q, want %q", got, firstURL)
	}
	loop.Harness.WaitTrainIdle()
	loop.Sync()
	status, statusBody := trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, statusBody)
	if status.TargetHead != head || status.NextBase != head || len(status.Segments) != 0 || status.Broken != nil || status.Paused.Paused || status.ObservedAt.IsZero() {
		t.Errorf("status after restart recovery = %+v, want landed head %q with no open segments", status, head)
	}
	if got, ok := loop.Repo.RemoteHead(loop.Target); !ok || got != head {
		t.Errorf("remote target head after recovery = %q, %v, want %q", got, ok, head)
	}
	if _, ok := loop.Repo.RemoteHead(branch); ok {
		t.Errorf("remote segment branch %q still exists after restart recovery", branch)
	}
	prs := loop.Harness.GitHub().PullRequests(project)
	if len(prs) != 1 || prs[0].State != "closed" {
		t.Errorf("pull requests after restart recovery = %+v, want one closed", prs)
	}
	patches := loopRequests(loop.Harness.GitHub(), http.MethodPatch, targetRefPath)
	if len(patches) != 1 {
		t.Errorf("target ref PATCH requests after restart = %d, want 1 (no duplicate landing)", len(patches))
	}

	events, eventsBody := trainLoopEvents(t, loop)
	responseBodies = append(responseBodies, eventsBody)
	assertTrainLoopEventEnvelope(t, loop.Target, events.Events)
	assertTrainLoopEventTypes(t, events.Events, []string{
		"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed",
	})
	landedCount := 0
	for _, event := range events.Events {
		if event.Type != "segment_landed" {
			continue
		}
		landedCount++
		if event.SegmentID != submit.SegmentID || event.Base != base || event.Head != head || event.LandedAt.IsZero() {
			t.Errorf("recovered segment_landed = %+v, want segment %d %q->%q", event, submit.SegmentID, base, head)
		}
	}
	if landedCount != 1 {
		t.Errorf("segment_landed events after recovery = %d, want 1", landedCount)
	}
	if events.HasMore || events.NextCursor != events.Events[len(events.Events)-1].ID || status.Cursor != events.NextCursor {
		t.Errorf("event cursor has_more=%v next_cursor=%d last=%d status_cursor=%d", events.HasMore, events.NextCursor, events.Events[len(events.Events)-1].ID, status.Cursor)
	}
	report, reportBody := trainLoopReport(t, loop)
	responseBodies = append(responseBodies, reportBody)
	if report.Target != loop.Target || len(report.Landed) != 1 || len(report.Voided) != 0 {
		t.Errorf("report after restart recovery = %+v, want one landed and no voided", report)
	}
	loop.AssertNoCredentialLeak(responseBodies...)
}

// TestTrainHarnessClosedLoopTwoProjectIsolation checks the closed-loop fixture
// keeps a second registered project read-only, rejects its write as an
// unmodelled 501, leaves its remote head and events untouched by the train
// project's activity, and redacts credentials from responses and logs.
func TestTrainHarnessClosedLoopTwoProjectIsolation(t *testing.T) {
	const alpha = "acme/alpha-loop"
	const beta = "acme/beta-readonly"
	betaRefPath := fmt.Sprintf("/repos/%s/git/refs/heads/%s", beta, TrainLoopDefaultTarget)
	loop := NewTrainLoop(allowUnmodelledTB(t, "PATCH "+betaRefPath), alpha).Start()
	loop.Harness.Register(beta, loop.Target)
	gh := loop.Harness.GitHub()
	alphaRepo := loop.Repo
	betaRepo := loop.Harness.Repo(beta)
	betaHead, ok := betaRepo.RemoteHead(loop.Target)
	if !ok || betaHead == "" {
		t.Fatalf("beta remote %s head = %q, %v, want non-empty", loop.Target, betaHead, ok)
	}
	if gh.WritesEnabled(beta) {
		t.Errorf("second project %q is writable, want read-only", beta)
	}
	betaDetails, ok := gh.RepoDetails(beta)
	if !ok || betaDetails.WriteEnabled || betaDetails.Remote != nil {
		t.Errorf("beta RepoDetails = %+v, want read-only without remote bridge", betaDetails)
	}
	if !gh.WritesEnabled(alpha) {
		t.Errorf("train project %q is not writable", alpha)
	}

	var responseBodies [][]byte
	betaSession := loop.Harness.Session(beta, "architect-beta")
	t.Cleanup(betaSession.Exit)
	betaStatusBody := requireTrainOK(t, betaSession.Call("train.status", map[string]any{"target": loop.Target}), "train.status beta")
	responseBodies = append(responseBodies, betaStatusBody)
	betaStatus := decodeLoopJSON[train.StatusResponse](t, "train.status beta", betaStatusBody)
	if betaStatus.Target != loop.Target || betaStatus.TargetHead != betaHead || len(betaStatus.Segments) != 0 {
		t.Errorf("beta status = %+v, want target %q head %q with no segments", betaStatus, loop.Target, betaHead)
	}
	betaEventsBeforeBody := requireTrainOK(t, betaSession.Call("train.events", map[string]any{
		"target": loop.Target,
		"since":  "0",
		"limit":  "1000",
	}), "train.events beta")
	responseBodies = append(responseBodies, betaEventsBeforeBody)
	betaEventsBefore := decodeLoopJSON[train.EventsResponse](t, "train.events beta", betaEventsBeforeBody)
	if len(betaEventsBefore.Events) != 0 {
		t.Errorf("beta events before alpha landing = %+v, want none", betaEventsBefore.Events)
	}

	beforeRequests := len(gh.Requests())
	const branch = "train/main/seg-isolated"
	head, base := loop.CreateSegmentBranch(branch, map[string]string{"isolated.txt": "isolated\n"})
	check := loop.ScriptRequiredCheck("ci/unit", head, branch)
	submitResult := loop.Submit(TrainLoopSubmit{
		Project: alpha,
		Branch:  branch,
		Head:    head,
		Base:    base,
		Tag:     "isolation-smoke",
	})
	submitBody := requireTrainOK(t, submitResult, "train.submit")
	responseBodies = append(responseBodies, submitBody)
	submit := decodeLoopJSON[train.SubmitResponse](t, "train.submit", submitBody)
	if submit.SegmentID <= 0 || submit.State != "accepted" {
		t.Fatalf("train.submit = %+v, want accepted segment", submit)
	}
	loop.Sync()
	loop.Advance(20 * time.Second)
	loop.Sync()
	loop.CompleteCheck(check, "success")
	loop.Advance(20 * time.Second)
	loop.Sync()
	alphaStatus, alphaStatusBody := trainLoopStatus(t, loop)
	responseBodies = append(responseBodies, alphaStatusBody)
	if alphaStatus.TargetHead != head || alphaStatus.NextBase != head || len(alphaStatus.Segments) != 0 {
		t.Fatalf("alpha status after landing = %+v, want landed head %q", alphaStatus, head)
	}
	if got, headOK := alphaRepo.RemoteHead(loop.Target); !headOK || got != head {
		t.Errorf("alpha remote target head = %q, %v, want %q", got, headOK, head)
	}
	alphaEvents, alphaEventsBody := trainLoopEvents(t, loop)
	responseBodies = append(responseBodies, alphaEventsBody)
	assertTrainLoopEventTypes(t, alphaEvents.Events, []string{
		"segment_accepted", "run_started", "run_finished", "segment_passed", "segment_landed",
	})

	requests := gh.Requests()
	if len(requests) <= beforeRequests {
		t.Fatal("alpha landing made no GitHub requests")
	}
	alphaRequests, alphaWrites := 0, 0
	betaID := strconv.FormatInt(betaDetails.ID, 10)
	for _, request := range requests[beforeRequests:] {
		touchesBeta := strings.Contains(request.Path, beta) || strings.Contains(request.Query, beta) ||
			strings.Contains(request.Path, "/repositories/"+betaID)
		if touchesBeta {
			if request.Method != http.MethodGet {
				t.Errorf("alpha landing path issued a write to beta project: %s %s?%s", request.Method, request.Path, request.Query)
			}
			continue
		}
		if strings.Contains(request.Path, alpha) {
			alphaRequests++
			if request.Method != http.MethodGet {
				alphaWrites++
			}
		}
	}
	if alphaRequests == 0 || alphaWrites == 0 {
		t.Errorf("alpha landing made %d requests and %d writes under project %q, want both positive", alphaRequests, alphaWrites, alpha)
	}

	if got, headOK := betaRepo.RemoteHead(loop.Target); !headOK || got != betaHead {
		t.Errorf("beta remote head after alpha landing = %q, %v, want %q", got, headOK, betaHead)
	}
	betaStatusAfterBody := requireTrainOK(t, betaSession.Call("train.status", map[string]any{"target": loop.Target}), "train.status beta after")
	responseBodies = append(responseBodies, betaStatusAfterBody)
	betaStatusAfter := decodeLoopJSON[train.StatusResponse](t, "train.status beta after", betaStatusAfterBody)
	if betaStatusAfter.TargetHead != betaHead || len(betaStatusAfter.Segments) != 0 || betaStatusAfter.Paused.Paused {
		t.Errorf("beta status after alpha landing = %+v, want unchanged head %q and no segments", betaStatusAfter, betaHead)
	}
	betaEventsAfterBody := requireTrainOK(t, betaSession.Call("train.events", map[string]any{
		"target": loop.Target,
		"since":  "0",
		"limit":  "1000",
	}), "train.events beta after")
	responseBodies = append(responseBodies, betaEventsAfterBody)
	betaEventsAfter := decodeLoopJSON[train.EventsResponse](t, "train.events beta after", betaEventsAfterBody)
	if len(betaEventsAfter.Events) != 0 {
		t.Errorf("beta events after alpha landing = %+v, want none", betaEventsAfter.Events)
	}

	writeStatus, writeBody := trainLoopHTTPDo(t, http.MethodPatch, gh.URL()+betaRefPath, []byte(fmt.Sprintf(`{"sha":%q,"force":false}`, betaHead)))
	responseBodies = append(responseBodies, writeBody)
	if writeStatus != http.StatusNotImplemented {
		t.Errorf("PATCH beta target ref = %d, want 501; body %s", writeStatus, writeBody)
	}
	if !strings.Contains(string(writeBody), "Not Implemented") {
		t.Errorf("PATCH beta target ref body = %s, want Not Implemented", writeBody)
	}
	if got, headOK := betaRepo.RemoteHead(loop.Target); !headOK || got != betaHead {
		t.Errorf("beta remote head after rejected write = %q, %v, want %q", got, headOK, betaHead)
	}
	recorded := gh.Requests()
	last := recorded[len(recorded)-1]
	if last.Method != http.MethodPatch || last.Path != betaRefPath || last.Modelled || last.Route != "" || last.Status != http.StatusNotImplemented {
		t.Errorf("beta rejected write request = %+v, want unmodelled 501 PATCH %s", last, betaRefPath)
	}
	if gh.WritesEnabled(beta) {
		t.Error("beta writes enabled after rejected write")
	}
	detailsAfter, ok := gh.RepoDetails(beta)
	if !ok || detailsAfter.WriteEnabled || detailsAfter.Remote != nil {
		t.Errorf("beta RepoDetails after rejected write = %+v, want read-only without remote bridge", detailsAfter)
	}
	loop.AssertNoCredentialLeak(responseBodies...)
}

// allowUnmodelledTB suppresses only the FakeGitHub cleanup report for the
// single expected unmodelled request line; every other test failure is
// forwarded to the wrapped TB.
func allowUnmodelledTB(tb testing.TB, expectedLine string) testing.TB {
	return &allowedUnmodelledTB{TB: tb, expected: "fakegithub: received unmodelled requests:\n" + expectedLine}
}

type allowedUnmodelledTB struct {
	testing.TB
	expected string
}

func (b *allowedUnmodelledTB) Errorf(format string, args ...any) {
	if fmt.Sprintf(format, args...) == b.expected {
		return
	}
	b.TB.Errorf(format, args...)
}

func requireEventStreamRefusal(t *testing.T, label string, err error, wantStatus int, wantCode int64, wantMessage string) *EventsRefusalError {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: OpenEventStream succeeded, want refusal", label)
		return nil
	}
	var refusal *EventsRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("%s: OpenEventStream error = %T %v, want *EventsRefusalError", label, err, err)
		return nil
	}
	if refusal.HTTPStatus != wantStatus {
		t.Errorf("%s: refusal HTTPStatus = %d, want %d", label, refusal.HTTPStatus, wantStatus)
	}
	if refusal.JSONRPCError.Code != wantCode {
		t.Errorf("%s: refusal JSON-RPC code = %d, want %d (%s)", label, refusal.JSONRPCError.Code, wantCode, refusal.JSONRPCError.Message)
	}
	if wantMessage != "" && !strings.Contains(strings.ToLower(refusal.JSONRPCError.Message), strings.ToLower(wantMessage)) {
		t.Errorf("%s: refusal message = %q, want containing %q", label, refusal.JSONRPCError.Message, wantMessage)
	}
	return refusal
}

func decodeLoopJSON[T any](t testing.TB, label string, body []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("testkit: decoding %s body %s: %v", label, body, err)
	}
	return value
}

func trainLoopStatus(t *testing.T, loop *TrainLoop) (train.StatusResponse, []byte) {
	t.Helper()
	body := requireTrainOK(t, loop.Session.Call("train.status", map[string]any{"target": loop.Target}), "train.status")
	return decodeLoopJSON[train.StatusResponse](t, "train.status", body), body
}

func trainLoopEvents(t *testing.T, loop *TrainLoop) (train.EventsResponse, []byte) {
	t.Helper()
	body := requireTrainOK(t, loop.Session.Call("train.events", map[string]any{
		"target": loop.Target,
		"since":  "0",
		"limit":  "1000",
	}), "train.events")
	return decodeLoopJSON[train.EventsResponse](t, "train.events", body), body
}

func trainLoopReport(t *testing.T, loop *TrainLoop) (train.ReportResponse, []byte) {
	t.Helper()
	body := requireTrainOK(t, loop.Session.Call("train.report", map[string]any{
		"target": loop.Target,
		"limit":  "1000",
	}), "train.report")
	return decodeLoopJSON[train.ReportResponse](t, "train.report", body), body
}

func assertTrainLoopEventTypes(t *testing.T, events []train.Event, want []string) {
	t.Helper()
	got := make([]string, 0, len(events))
	for _, event := range events {
		got = append(got, event.Type)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("event types = %v, want %v", got, want)
	}
}

func assertTrainLoopEventEnvelope(t *testing.T, target string, events []train.Event) {
	t.Helper()
	var previous int64
	for index, event := range events {
		if event.ID <= previous {
			t.Errorf("event[%d] id = %d, want ascending above %d", index, event.ID, previous)
		}
		previous = event.ID
		if event.Target != target {
			t.Errorf("event[%d] target = %q, want %q", index, event.Target, target)
		}
		if event.SchemaVersion != 1 {
			t.Errorf("event[%d] schema_version = %d, want 1", index, event.SchemaVersion)
		}
		if event.At.IsZero() {
			t.Errorf("event[%d] at is zero", index)
		}
	}
}

func trainLoopHTTPDo(t *testing.T, method, rawURL string, body []byte) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, reader)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, rawURL, err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, rawURL, err)
	}
	return resp.StatusCode, responseBody
}

func assertTrainLoopSharedProblem(t *testing.T, label string, status int, body []byte, wantStatus int, wantCode apperr.Code) {
	t.Helper()
	if status != wantStatus {
		t.Errorf("%s status = %d, want %d; body %s", label, status, wantStatus, body)
	}
	var doc struct {
		Type   string `json:"type"`
		Title  string `json:"title"`
		Status int    `json:"status"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("%s problem body %s is not JSON: %v", label, body, err)
	}
	wantType := apperr.ProblemType(wantCode)
	if doc.Type != wantType {
		t.Errorf("%s problem type = %q, want %q", label, doc.Type, wantType)
	}
	if gotCode, ok := apperr.FromType(doc.Type); !ok || gotCode != wantCode {
		t.Errorf("%s FromType(%q) = %q, %v, want %q", label, doc.Type, gotCode, ok, wantCode)
	}
	if doc.Status != wantStatus || doc.Title == "" || doc.Detail == "" {
		t.Errorf("%s problem doc = %+v, want status %d, title and detail", label, doc, wantStatus)
	}
	if count := strings.Count(string(body), "urn:"); count != 1 {
		t.Errorf("%s problem body has %d urn: occurrences, want only the devflow type; body %s", label, count, body)
	}
}

func loopRequests(gh *FakeGitHub, method, path string) []fakegithub.Request {
	var matches []fakegithub.Request
	for _, request := range gh.Requests() {
		if request.Method == method && request.Path == path {
			matches = append(matches, request)
		}
	}
	return matches
}

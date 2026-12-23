package train

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	trainapi "github.com/wangzw/devflow/internal/train"
)

func targetRoutesCreateBranch(t *testing.T, h *testkit.Harness, project, branch string) {
	t.Helper()
	repo := h.Repo(project)
	head := repo.RemoteHeads()["main"]
	if head == "" {
		t.Fatalf("target routes: project %q has no main remote head", project)
	}
	if _, err := repo.Git(repo.Path(), "branch", branch, head); err != nil {
		t.Fatalf("target routes: creating branch %q in project %q: %v", branch, project, err)
	}
	repo.Push(repo.Path(), branch)
	if got, ok := repo.RemoteHead(branch); !ok || got != head {
		t.Fatalf("target routes: project %q remote branch %q = %q, %v, want %s", project, branch, got, ok, head)
	}
}

func targetRoutesDoForProject(t *testing.T, h *testkit.Harness, project, method, path, body string) l2TrainHTTPResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	res := l2TrainSend(ctx, method, h.URL()+trainL2ProjectPath(path, project), body)
	if res.err != nil {
		t.Fatalf("%s %s for project %s: %v", method, path, project, res.err)
	}
	return res
}

func targetRoutesFindStatusSegment(t *testing.T, status trainapi.StatusResponse, id int64) trainapi.SegmentStatus {
	t.Helper()
	for _, segment := range status.Segments {
		if segment.SegmentID == id {
			return segment
		}
	}
	t.Fatalf("target routes: segment %d not found in status %+v", id, status)
	return trainapi.SegmentStatus{}
}

func targetRoutesMCP(t *testing.T, session *testkit.FakeSession, tool string, arguments map[string]any) []byte {
	t.Helper()
	result := session.CallRaw(tool, arguments)
	trainL2ResultOK(t, result, "MCP "+tool)
	return result.Body
}

// TestTargetRoutesReservedNamesL2 checks a target named segments submits,
// answers all five target routes and matching MCP tools, is returned by
// observe.train and observe.changes, starts for another project, and keeps
// train.segment scoped to the selected project.
func TestTargetRoutesReservedNamesL2(t *testing.T) {
	const (
		reservedTarget = "segments"
		projectB       = "example/segments-target"
	)
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) {
			c.AllowedTargets = []string{"main", reservedTarget}
		}
		env.host = func(c *host.Config) {
			c.Observe.Enabled = true
		}
		env.beforeStart = func(h *testkit.Harness) {
			targetRoutesCreateBranch(t, h, l2TrainProject, reservedTarget)
			h.EnableWrites(projectB)
			targetRoutesCreateBranch(t, h, projectB, reservedTarget)
		}
	})

	h.Register(projectB, reservedTarget)
	h.WaitTrainIdle()
	if count := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_targets WHERE target = ?", reservedTarget); count != 1 {
		t.Fatalf("target rows for project B target %q after startup = %d, want 1", reservedTarget, count)
	}

	segBase := l2TrainPrepareTarget(t, h, reservedTarget)
	const branch = "train/segments/reserved-route"
	head := l2TrainCreateBranch(t, h, branch, segBase, map[string]string{"reserved/segments.txt": "segments\n"})
	id := l2TrainSubmitSegment(t, h, reservedTarget, branch, head, segBase, "reserved-segments")
	h.WaitTrainIdle()

	statusRes := l2TrainDo(t, h, http.MethodGet, l2TrainTargetPath(reservedTarget, "/status"), "")
	if statusRes.status != http.StatusOK {
		t.Fatalf("GET target status for %q = %d, body=%s", reservedTarget, statusRes.status, statusRes.body)
	}
	status := trainL2DecodeJSON[trainapi.StatusResponse](t, statusRes.body, "reserved status")
	if status.Target != reservedTarget || status.TargetHead != segBase {
		t.Fatalf("reserved status target/head = %q/%q, want %q/%q", status.Target, status.TargetHead, reservedTarget, segBase)
	}
	statusSegment := targetRoutesFindStatusSegment(t, status, id)
	if statusSegment.Branch != branch || statusSegment.Head != head {
		t.Fatalf("reserved status segment = %+v, want branch %q head %s", statusSegment, branch, head)
	}

	reportRes := l2TrainDo(t, h, http.MethodGet, l2TrainTargetPath(reservedTarget, "/report"), "")
	if reportRes.status != http.StatusOK {
		t.Fatalf("GET target report for %q = %d, body=%s", reservedTarget, reportRes.status, reportRes.body)
	}
	report := trainL2DecodeJSON[trainapi.ReportResponse](t, reportRes.body, "reserved report")
	if report.Target != reservedTarget {
		t.Fatalf("reserved report target = %q, want %q", report.Target, reservedTarget)
	}

	syncRes := l2TrainDo(t, h, http.MethodPost, l2TrainTargetPath(reservedTarget, "/sync"), "")
	if syncRes.status != http.StatusOK {
		t.Fatalf("POST target sync for %q = %d, body=%s", reservedTarget, syncRes.status, syncRes.body)
	}
	syncDoc := l2TrainDecodeMap(t, syncRes.body)
	if _, present := syncDoc["cursor"]; present {
		t.Fatalf("reserved sync response carries cursor: %s", syncRes.body)
	}
	if _, present := syncDoc["observed_at"]; !present {
		t.Fatalf("reserved sync response lacks observed_at: %s", syncRes.body)
	}
	h.WaitTrainIdle()

	pauseRes := l2TrainDo(t, h, http.MethodPost, l2TrainTargetPath(reservedTarget, "/pause"),
		`{"reason":"reserved route check","requested_by":"ops"}`)
	if pauseRes.status != http.StatusOK {
		t.Fatalf("POST target pause for %q = %d, body=%s", reservedTarget, pauseRes.status, pauseRes.body)
	}
	pause := trainL2DecodeJSON[trainapi.PauseResponse](t, pauseRes.body, "reserved pause")
	if pause.State != "paused" || pause.Reason != "reserved route check" {
		t.Fatalf("reserved pause = %+v, want paused with reason", pause)
	}

	resumeRes := l2TrainDo(t, h, http.MethodPost, l2TrainTargetPath(reservedTarget, "/resume"), `{"requested_by":"ops"}`)
	if resumeRes.status != http.StatusOK {
		t.Fatalf("POST target resume for %q = %d, body=%s", reservedTarget, resumeRes.status, resumeRes.body)
	}
	resume := trainL2DecodeJSON[trainapi.ResumeResponse](t, resumeRes.body, "reserved resume")
	if resume.State != "running" {
		t.Fatalf("reserved resume = %+v, want running", resume)
	}
	h.WaitTrainIdle()

	session := h.Session(l2TrainProject, "reserved-segments-agent")
	t.Cleanup(session.Exit)
	mcpStatus := trainL2DecodeJSON[trainapi.StatusResponse](t,
		targetRoutesMCP(t, session, "train.status", map[string]any{"target": reservedTarget}), "MCP train.status")
	if mcpStatus.Target != reservedTarget || mcpStatus.TargetHead != segBase {
		t.Fatalf("MCP train.status = %+v, want target %q head %s", mcpStatus, reservedTarget, segBase)
	}
	_ = targetRoutesFindStatusSegment(t, mcpStatus, id)

	mcpReport := trainL2DecodeJSON[trainapi.ReportResponse](t,
		targetRoutesMCP(t, session, "train.report", map[string]any{"target": reservedTarget}), "MCP train.report")
	if mcpReport.Target != reservedTarget {
		t.Fatalf("MCP train.report target = %q, want %q", mcpReport.Target, reservedTarget)
	}

	syncBody := targetRoutesMCP(t, session, "train.sync", map[string]any{"target": reservedTarget})
	mcpSyncDoc := l2TrainDecodeMap(t, syncBody)
	if _, present := mcpSyncDoc["cursor"]; present {
		t.Fatalf("MCP train.sync response carries cursor: %s", syncBody)
	}
	if _, present := mcpSyncDoc["observed_at"]; !present {
		t.Fatalf("MCP train.sync response lacks observed_at: %s", syncBody)
	}
	h.WaitTrainIdle()

	mcpPause := trainL2DecodeJSON[trainapi.PauseResponse](t,
		targetRoutesMCP(t, session, "train.pause", map[string]any{
			"target": reservedTarget,
			"body":   map[string]any{"reason": "reserved MCP check", "requested_by": "ops"},
		}), "MCP train.pause")
	if mcpPause.State != "paused" || mcpPause.Reason != "reserved MCP check" {
		t.Fatalf("MCP train.pause = %+v, want paused with reason", mcpPause)
	}
	mcpResume := trainL2DecodeJSON[trainapi.ResumeResponse](t,
		targetRoutesMCP(t, session, "train.resume", map[string]any{
			"target": reservedTarget,
			"body":   map[string]any{"requested_by": "ops"},
		}), "MCP train.resume")
	if mcpResume.State != "running" {
		t.Fatalf("MCP train.resume = %+v, want running", mcpResume)
	}
	h.WaitTrainIdle()

	mcpSegment := trainL2DecodeJSON[trainapi.SegmentResponse](t,
		targetRoutesMCP(t, session, "train.segment", map[string]any{"id": id}), "MCP train.segment")
	if mcpSegment.SegmentID != id || mcpSegment.Target != reservedTarget || mcpSegment.Branch != branch {
		t.Fatalf("MCP train.segment = %+v, want segment %d target %q branch %q", mcpSegment, id, reservedTarget, branch)
	}

	observeTrainRes := l2TrainDo(t, h, http.MethodGet, "/api/v1/observe/trains/"+reservedTarget, "")
	if observeTrainRes.status != http.StatusOK {
		t.Fatalf("observe.train %q status = %d, body=%s", reservedTarget, observeTrainRes.status, observeTrainRes.body)
	}
	if got := observeTrainRes.header.Get("X-Devflow-Observe-Schema"); got != "devflow.observe/v1" {
		t.Fatalf("observe.train schema header = %q, want devflow.observe/v1", got)
	}
	observeTrain := l2TrainDecodeMap(t, observeTrainRes.body)
	if observeTrain["schema"] != "devflow.observe.train/v1" || observeTrain["target"] != reservedTarget {
		t.Fatalf("observe.train = %#v, want schema devflow.observe.train/v1 target %q", observeTrain, reservedTarget)
	}
	observedSegments, ok := observeTrain["segments"].([]any)
	if !ok {
		t.Fatalf("observe.train segments = %#v, want array", observeTrain["segments"])
	}
	foundObserved := false
	for _, raw := range observedSegments {
		segment, segmentOK := raw.(map[string]any)
		if !segmentOK {
			t.Fatalf("observe.train segment = %#v, want object", raw)
		}
		if trainL2FieldInt(t, segment, "id") == id {
			foundObserved = true
			break
		}
	}
	if !foundObserved {
		t.Fatalf("observe.train segments lack segment %d: %#v", id, observedSegments)
	}

	changesRes := l2TrainDo(t, h, http.MethodGet, "/api/v1/observe/trains/"+reservedTarget+"/changes?cursor=0&wait=0", "")
	if changesRes.status != http.StatusOK {
		t.Fatalf("observe.changes %q status = %d, body=%s", reservedTarget, changesRes.status, changesRes.body)
	}
	if got := changesRes.header.Get("X-Devflow-Observe-Schema"); got != "devflow.observe/v1" {
		t.Fatalf("observe.changes schema header = %q, want devflow.observe/v1", got)
	}
	changes := l2TrainDecodeMap(t, changesRes.body)
	if changes["schema"] != "devflow.observe.changes/v1" {
		t.Fatalf("observe.changes schema = %#v, want devflow.observe.changes/v1", changes["schema"])
	}
	events, ok := changes["events"].([]any)
	if !ok || len(events) == 0 {
		t.Fatalf("observe.changes events = %#v, want at least one event for target %q", changes["events"], reservedTarget)
	}
	sawAccepted := false
	for _, raw := range events {
		event, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("observe.changes event = %#v, want object", raw)
		}
		if event["target"] != reservedTarget {
			t.Fatalf("observe.changes event target = %#v, want %q", event["target"], reservedTarget)
		}
		if event["type"] == "segment_accepted" && event["segment_id"] != nil {
			if sid := trainL2FieldInt(t, event, "segment_id"); sid == id {
				sawAccepted = true
			}
		}
	}
	if !sawAccepted {
		t.Fatalf("observe.changes lacks segment_accepted for segment %d: %#v", id, events)
	}

	ownRes := l2TrainDo(t, h, http.MethodGet, fmt.Sprintf("/api/v1/trains/segments/%d", id), "")
	if ownRes.status != http.StatusOK {
		t.Fatalf("train.segment own status = %d, body=%s", ownRes.status, ownRes.body)
	}
	own := trainL2DecodeJSON[trainapi.SegmentResponse](t, ownRes.body, "own train.segment")
	if own.SegmentID != id || own.Target != reservedTarget {
		t.Fatalf("own train.segment = %+v, want segment %d target %q", own, id, reservedTarget)
	}

	foreignRes := targetRoutesDoForProject(t, h, projectB, http.MethodGet, fmt.Sprintf("/api/v1/trains/segments/%d", id), "")
	l2TrainAssertProblem(t, foreignRes, http.StatusNotFound, apperr.ProblemType(apperr.NotFound))
	missingRes := l2TrainDo(t, h, http.MethodGet, "/api/v1/trains/segments/999999", "")
	l2TrainAssertProblem(t, missingRes, http.StatusNotFound, apperr.ProblemType(apperr.NotFound))
}

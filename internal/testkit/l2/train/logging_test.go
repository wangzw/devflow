package train

import (
	"testing"

	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainsvc "github.com/wangzw/devflow/internal/train"
)

func wi6DBState(t *testing.T, f *trainL2Fixture, id int64) string {
	t.Helper()
	var state string
	if err := f.H.DB().Raw("SELECT state FROM train_segments WHERE id = ?", id).Scan(&state).Error; err != nil {
		t.Fatalf("train l2: querying state of segment %d: %v", id, err)
	}
	return state
}

// TestNormalFlowNoWarnOrErrorLogs checks a normal start, submit, check
// ingestion and landing flow writes no WARN or ERROR service log records after
// startup.
func TestNormalFlowNoWarnOrErrorLogs(t *testing.T) {
	f := startTrainFixture(t)
	mark := f.MarkLogs()
	base := f.PrepareTarget(f.Project, f.Target)

	const branch = "train/main/normal-flow"
	head, segmentBase := f.CreateSegmentBranch(f.Project, f.Target, branch, map[string]string{"normal-flow.txt": "normal\n"})
	if segmentBase != base {
		t.Fatalf("train l2: segment base = %q, want %q", segmentBase, base)
	}
	response := f.Submit(f.Project, map[string]any{
		"target":       f.Target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          "normal-flow",
		"requested_by": "tester",
	})
	response.RequireOK(t)
	submit := trainL2DecodeJSON[trainsvc.SubmitResponse](t, response.Body, "train.submit")
	f.Sync()

	status := f.Status(f.Project, f.Target)
	segment := wi6FindSegment(t, status, submit.SegmentID)
	if segment.State != "checking" || segment.CheckPR == nil {
		t.Fatalf("train l2: segment = %+v, want checking with check request", segment)
	}

	pr := *segment.CheckPR
	f.H.GitHub().SetChecks(f.Project, head, fakegithub.CheckRun{
		ID:           9101,
		Name:         "unit",
		AppID:        1,
		Status:       "completed",
		Conclusion:   "success",
		CheckSuiteID: 9102,
		HeadSHA:      head,
		DetailsURL:   "https://example.test/checks/9101",
	})
	f.H.GitHub().SetWorkflowRuns(f.Project, fakegithub.WorkflowRun{
		ID:           9103,
		Name:         "ci",
		Event:        "pull_request",
		Status:       "completed",
		Conclusion:   "success",
		HeadSHA:      head,
		CheckSuiteID: 9102,
		RunAttempt:   1,
		URL:          "https://example.test/runs/9103",
		PullRequests: []int{pr},
	})

	f.Sync()
	if state := wi6DBState(t, f, submit.SegmentID); state != "landed" {
		t.Fatalf("train l2: segment %d state = %q, want landed", submit.SegmentID, state)
	}
	status = f.Status(f.Project, f.Target)
	if status.TargetHead != head {
		t.Fatalf("train l2: target head after landing = %q, want %q", status.TargetHead, head)
	}

	if records := f.LogRecordsSince(mark); len(records) == 0 {
		t.Fatalf("train l2: service log %s has no records after mark %d", trainL2ServiceLogPath(f.H), mark)
	}
	f.RequireNoWarnOrErrorLogs(mark)
}

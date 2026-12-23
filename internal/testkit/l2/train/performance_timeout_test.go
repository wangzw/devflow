package train

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainapi "github.com/wangzw/devflow/internal/train"
)

const perfLongWait = 30 * time.Second

type perfSubmitResponse struct {
	SegmentID      int64   `json:"segment_id"`
	State          string  `json:"state"`
	Cursor         int64   `json:"cursor"`
	Position       int     `json:"position"`
	VoidedSegments []int64 `json:"voided_segments"`
}

type l2TrainChangePage struct {
	Cursor     int64             `json:"cursor"`
	NextCursor int64             `json:"next_cursor"`
	HasMore    bool              `json:"has_more"`
	Events     []json.RawMessage `json:"events"`
}

func l2TrainStackHasBlockedFunc(stack []byte, needle string) bool {
	for _, block := range strings.Split(string(stack), "\n\n") {
		lines := strings.Split(block, "\n")
		if len(lines) < 2 || !strings.HasPrefix(lines[0], "goroutine ") || !strings.Contains(lines[0], "[select") {
			continue
		}
		for _, line := range lines[1:] {
			if strings.HasPrefix(line, "\t") {
				continue
			}
			if strings.Contains(line, needle) {
				return true
			}
			break
		}
	}
	return false
}

func l2TrainStackBlockedIn(t *testing.T, needle string) bool {
	t.Helper()
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return l2TrainStackHasBlockedFunc(buf[:n], needle)
		}
		buf = make([]byte, len(buf)*2)
	}
}

func l2TrainWaitSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	timer := time.NewTimer(l2TrainHangTimeout)
	defer timer.Stop()
	select {
	case <-signal:
	case <-timer.C:
		t.Fatalf("%s (timed out after %s)", what, l2TrainHangTimeout)
	}
}

func l2TrainAssertProblem(t *testing.T, res l2TrainHTTPResult, wantStatus int, wantType string) map[string]any {
	t.Helper()
	if res.status != wantStatus {
		t.Fatalf("problem status = %d, want %d; body=%s", res.status, wantStatus, res.body)
	}
	if contentType := res.header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/problem+json") {
		t.Fatalf("problem Content-Type = %q, want application/problem+json; body=%s", contentType, res.body)
	}
	document := l2TrainDecodeMap(t, res.body)
	if got := l2TrainRequireIntField(t, document, "status"); got != int64(wantStatus) {
		t.Fatalf("problem document status = %d, want %d; body=%s", got, wantStatus, res.body)
	}
	if wantType == "" {
		t.Fatalf("problem type assertion requires a non-empty wantType; body=%s", res.body)
	}
	if got, _ := document["type"].(string); got != wantType {
		t.Fatalf("problem type = %q, want %q; body=%s", got, wantType, res.body)
	}
	return document
}

func perfGetStatus(t *testing.T, h *testkit.Harness, target string) l2TrainStatusView {
	t.Helper()
	res := l2TrainDo(t, h, http.MethodGet, l2TrainTargetPath(target, "/status"), "")
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status(%s) status = %d, body=%s", target, res.status, res.body)
	}
	var status l2TrainStatusView
	if err := json.Unmarshal(res.body, &status); err != nil {
		t.Fatalf("decoding train.status response %s: %v", res.body, err)
	}
	if status.Target != target {
		t.Fatalf("train.status target = %q, want %q", status.Target, target)
	}
	return status
}

func perfSubmit(t *testing.T, h *testkit.Harness, target, branch, head, base string) perfSubmitResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"requested_by": "performance-test",
	})
	if err != nil {
		t.Fatalf("encoding submit request: %v", err)
	}
	res := l2TrainDo(t, h, http.MethodPost, "/api/v1/trains/submit", string(body))
	if res.status != http.StatusOK {
		t.Fatalf("POST train.submit status = %d, body=%s", res.status, res.body)
	}
	var submitted perfSubmitResponse
	if err := json.Unmarshal(res.body, &submitted); err != nil {
		t.Fatalf("decoding submit response %s: %v", res.body, err)
	}
	if submitted.State != "accepted" {
		t.Fatalf("submit state = %q, want accepted; body=%s", submitted.State, res.body)
	}
	return submitted
}

func perfCountRefHeadRequests(h *testkit.Harness, branch string) int {
	want := "/git/ref/heads/" + branch
	count := 0
	for _, req := range h.GitHub().Requests() {
		if req.Method == http.MethodGet && strings.HasSuffix(req.Path, want) {
			count++
		}
	}
	return count
}

func perfStartSync(t *testing.T, h *testkit.Harness, target string, timeout time.Duration) <-chan l2TrainHTTPResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	result := make(chan l2TrainHTTPResult, 1)
	go func() {
		result <- l2TrainSend(ctx, http.MethodPost, h.URL()+l2TrainPathWithProject(l2TrainTargetPath(target, "/sync")), "")
	}()
	return result
}

// TestEventsTimeout checks train.events and observe.changes zero wait,
// invalid wait rejection and the train.events fake-clock 30 second wait bound.
// The observe.changes long-poll pass-through case belongs to the observe
// contract suite owned by unit 3.10.
func TestEventsTimeout(t *testing.T) {
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.host = func(c *host.Config) { c.Observe.Enabled = true }
	})
	cursor := perfGetStatus(t, h, "main").Cursor

	t.Run("zero wait returns immediately", func(t *testing.T) {
		eventsRes := l2TrainDoWithin(t, h, http.MethodGet,
			fmt.Sprintf("/api/v1/trains/main/events?since=%d&wait=0", cursor), "", l2TrainOperationWait)
		if eventsRes.status != http.StatusOK {
			t.Fatalf("train.events wait=0 status = %d, body=%s", eventsRes.status, eventsRes.body)
		}
		var events l2TrainEventsResponse
		if err := json.Unmarshal(eventsRes.body, &events); err != nil {
			t.Fatalf("decoding train.events wait=0 response %s: %v", eventsRes.body, err)
		}
		if len(events.Events) != 0 || events.NextCursor != cursor || events.HasMore {
			t.Fatalf("train.events wait=0 = %+v, want empty at cursor %d", events, cursor)
		}

		changesRes := l2TrainDoWithin(t, h, http.MethodGet,
			fmt.Sprintf("/api/v1/observe/trains/main/changes?cursor=%d&wait=0", cursor), "", l2TrainOperationWait)
		if changesRes.status != http.StatusOK {
			t.Fatalf("observe.changes wait=0 status = %d, body=%s", changesRes.status, changesRes.body)
		}
		var page l2TrainChangePage
		if err := json.Unmarshal(changesRes.body, &page); err != nil {
			t.Fatalf("decoding observe.changes wait=0 response %s: %v", changesRes.body, err)
		}
		if len(page.Events) != 0 || page.Cursor != cursor || page.NextCursor != cursor || page.HasMore {
			t.Fatalf("observe.changes wait=0 = %+v, want empty at cursor %d", page, cursor)
		}
	})

	t.Run("out of range wait is invalid-argument", func(t *testing.T) {
		const wantType = "urn:devflow:invalid-argument"
		trainPath := fmt.Sprintf("/api/v1/trains/main/events?since=%d&wait=", cursor)
		changesPath := fmt.Sprintf("/api/v1/observe/trains/main/changes?cursor=%d&wait=", cursor)
		cases := []struct {
			name string
			path string
		}{
			{name: "train.events above maximum", path: trainPath + "31"},
			{name: "train.events negative", path: trainPath + "-1"},
			{name: "train.events non-integer", path: trainPath + "abc"},
			{name: "observe.changes above maximum", path: changesPath + "31"},
			{name: "observe.changes negative", path: changesPath + "-1"},
			{name: "observe.changes non-integer", path: changesPath + "abc"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res := l2TrainDo(t, h, http.MethodGet, tc.path, "")
				document := l2TrainAssertProblem(t, res, http.StatusBadRequest, wantType)
				detail, _ := document["detail"].(string)
				if !strings.Contains(strings.ToLower(detail), "wait") {
					t.Fatalf("%s detail = %q, want it to name wait", tc.name, detail)
				}
			})
		}
	})

	t.Run("train.events waits until 30 seconds then returns empty", func(t *testing.T) {
		result, _ := l2TrainStartRequest(t, h, http.MethodGet,
			fmt.Sprintf("/api/v1/trains/main/events?since=%d&wait=30", cursor), "")
		h.WaitFor("train.events long-poll handler waiting", func() bool {
			return l2TrainStackBlockedIn(t, "internal/train.(*Service).ReadEvents(")
		})
		l2TrainAssertNotReturned(t, result, "before fake clock advance")
		h.Clock().Advance(perfLongWait - time.Second)
		l2TrainAssertNotReturned(t, result, "before the 30 second wait cap")
		h.Clock().Advance(time.Second)
		res := l2TrainAwaitResult(t, result, "train.events long poll")
		if res.status != http.StatusOK {
			t.Fatalf("train.events long poll status = %d, body=%s", res.status, res.body)
		}
		var page l2TrainEventsResponse
		if err := json.Unmarshal(res.body, &page); err != nil {
			t.Fatalf("decoding train.events long poll response %s: %v", res.body, err)
		}
		if len(page.Events) != 0 || page.NextCursor != cursor || page.HasMore {
			t.Fatalf("train.events timeout page = %+v, want empty at cursor %d", page, cursor)
		}
	})
}

// TestPerformanceSubmitStartsCheck checks accepting a segment starts its check
// immediately without waiting for the next poll tick.
func TestPerformanceSubmitStartsCheck(t *testing.T) {
	h := l2TrainStart(t, nil)
	status := perfGetStatus(t, h, "main")

	branch := "train/main/perf-submit-check"
	head := l2TrainCreateBranch(t, h, branch, status.TargetHead, map[string]string{"perf-submit-check.txt": "check\n"})
	submitted := perfSubmit(t, h, "main", branch, head, status.TargetHead)
	l2TrainWaitCheckingWithPR(t, h, submitted.SegmentID)

	urgentBranch := "train/main/perf-submit-urgent"
	urgentHead := l2TrainCreateBranch(t, h, urgentBranch, status.TargetHead, map[string]string{"perf-submit-urgent.txt": "urgent\n"})
	body, err := json.Marshal(map[string]any{
		"target":       "main",
		"branch":       urgentBranch,
		"head":         urgentHead,
		"base":         status.TargetHead,
		"mode":         "urgent",
		"reason":       "urgent check start",
		"requested_by": "performance-test",
	})
	if err != nil {
		t.Fatalf("encoding urgent submit request: %v", err)
	}
	res := l2TrainDo(t, h, http.MethodPost, "/api/v1/trains/submit", string(body))
	if res.status != http.StatusOK {
		t.Fatalf("POST urgent train.submit status = %d, body=%s", res.status, res.body)
	}
	var urgent perfSubmitResponse
	if err := json.Unmarshal(res.body, &urgent); err != nil {
		t.Fatalf("decoding urgent submit response %s: %v", res.body, err)
	}
	if urgent.State != "accepted" {
		t.Fatalf("urgent submit state = %q, want accepted; body=%s", urgent.State, res.body)
	}
	l2TrainWaitCheckingWithPR(t, h, urgent.SegmentID)
	h.WaitTrainIdle()
}

// TestPerformancePollInterval checks advancing the fake clock by the configured
// poll interval triggers a tick without waiting on real time.
func TestPerformancePollInterval(t *testing.T) {
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) { c.PollInterval = 30 * time.Second }
	})
	h.GitHub().SetProtection(l2TrainProject, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	status := perfGetStatus(t, h, "main")

	branch := "train/main/perf-poll"
	head := l2TrainCreateBranch(t, h, branch, status.TargetHead, map[string]string{"perf-poll.txt": "poll\n"})
	submitted := perfSubmit(t, h, "main", branch, head, status.TargetHead)
	l2TrainWaitCheckingWithPR(t, h, submitted.SegmentID)
	h.GitHub().SetChecks(l2TrainProject, head, fakegithub.CheckRun{
		ID: 1, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1, HeadSHA: head,
	})
	h.WaitTrainIdle()

	before := perfCountRefHeadRequests(h, "main")
	h.Clock().Advance(29 * time.Second)
	l2TrainRequireSegmentState(t, h, submitted.SegmentID, "checking")
	if got := perfCountRefHeadRequests(h, "main"); got != before {
		t.Fatalf("tick ran before the poll interval elapsed: ref-head requests %d -> %d", before, got)
	}

	h.Clock().Advance(time.Second)
	l2TrainWaitSegmentState(t, h, submitted.SegmentID, "landed")
	after := perfCountRefHeadRequests(h, "main")
	if after <= before {
		t.Fatalf("advancing the poll interval did not trigger a tick: ref-head requests %d -> %d", before, after)
	}
	h.WaitTrainIdle()
}

// TestPerformanceMultiTargetConcurrency checks two targets triggered together
// through concurrent HTTP operations progress in one step without blocking each other.
func TestPerformanceMultiTargetConcurrency(t *testing.T) {
	h := l2TrainStart(t, func(env *l2TrainEnv) {
		env.train = func(c *trainapi.Config) {
			c.AllowedTargets = []string{"main", "release"}
		}
		env.beforeStart = func(h *testkit.Harness) {
			repo := h.Repo(l2TrainProject)
			head := repo.RemoteHeads()["main"]
			if head == "" {
				t.Fatal("main remote head is empty before multi-target setup")
			}
			if _, err := repo.Git(repo.Path(), "branch", "release", head); err != nil {
				t.Fatalf("creating release branch: %v", err)
			}
			repo.Push(repo.Path(), "release")
		}
	})
	mainStatus := perfGetStatus(t, h, "main")
	releaseStatus := perfGetStatus(t, h, "release")

	mainBranch := "train/main/perf"
	mainHead := l2TrainCreateBranch(t, h, mainBranch, mainStatus.TargetHead, map[string]string{"perf-main.txt": "main\n"})
	mainSubmitted := perfSubmit(t, h, "main", mainBranch, mainHead, mainStatus.TargetHead)

	releaseBranch := "train/release/perf"
	releaseHead := l2TrainCreateBranch(t, h, releaseBranch, releaseStatus.TargetHead, map[string]string{"perf-release.txt": "release\n"})
	releaseSubmitted := perfSubmit(t, h, "release", releaseBranch, releaseHead, releaseStatus.TargetHead)

	l2TrainWaitCheckingWithPR(t, h, mainSubmitted.SegmentID)
	l2TrainWaitCheckingWithPR(t, h, releaseSubmitted.SegmentID)
	h.GitHub().SetChecks(l2TrainProject, mainHead, fakegithub.CheckRun{
		ID: 1, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1, HeadSHA: mainHead,
	})
	h.GitHub().SetChecks(l2TrainProject, releaseHead, fakegithub.CheckRun{
		ID: 2, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 1, HeadSHA: releaseHead,
	})
	h.WaitTrainIdle()

	mainEntered := make(chan struct{})
	gate := make(chan struct{})
	var enterOnce sync.Once
	var gateOnce sync.Once
	releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
	t.Cleanup(releaseGate)
	h.GitHub().KillOn("GET /repos/example/project/git/ref/heads/main", func() {
		enterOnce.Do(func() { close(mainEntered) })
		<-gate
	})

	mainCh := perfStartSync(t, h, "main", l2TrainHangTimeout)
	releaseCh := perfStartSync(t, h, "release", l2TrainHangTimeout)

	l2TrainWaitSignal(t, mainEntered, "main target tick did not reach its gated GitHub request")
	releaseRes := l2TrainAwaitResult(t, releaseCh, "release train.sync")
	if releaseRes.status != http.StatusOK {
		t.Fatalf("release train.sync status = %d, body=%s", releaseRes.status, releaseRes.body)
	}
	l2TrainWaitSegmentState(t, h, releaseSubmitted.SegmentID, "landed")
	l2TrainAssertNotReturned(t, mainCh, "while the main target was gated at its GitHub request")

	releaseGate()
	mainRes := l2TrainAwaitResult(t, mainCh, "main train.sync")
	if mainRes.status != http.StatusOK {
		t.Fatalf("main train.sync status = %d, body=%s", mainRes.status, mainRes.body)
	}
	l2TrainWaitSegmentState(t, h, mainSubmitted.SegmentID, "landed")
	h.WaitTrainIdle()
}

package train

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func statusAvailabilityBranchRequests(h *testkit.Harness, path string) int {
	count := 0
	for _, request := range h.GitHub().Requests() {
		if request.Method == http.MethodGet && request.Path == path {
			count++
		}
	}
	return count
}

func TestStatusAvailabilityWhileGitHubRequestIsSlow(t *testing.T) {
	h := l2TrainStart(t, nil)
	l2TrainPrepareTarget(t, h, "main")
	before := l2TrainGetStatus(t, h, "main")

	const branchPath = "/repos/example/project/git/ref/heads/main"
	const statusBudget = 2 * time.Second
	entered, release := callerActionsBlockFirst(h, "GET "+branchPath, fakegithub.HookBefore)

	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	t.Cleanup(cancel)
	var syncResult l2TrainHTTPResult
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		syncResult = l2TrainSend(ctx, http.MethodPost, h.URL()+l2TrainPathWithProject(l2TrainTargetPath("main", "/sync")), "")
	}()
	t.Cleanup(func() {
		release()
		timer := time.NewTimer(l2TrainHangTimeout)
		defer timer.Stop()
		select {
		case <-syncDone:
			if syncResult.err != nil || syncResult.status != http.StatusOK {
				t.Errorf("slow train.sync error=%v status=%d body=%s", syncResult.err, syncResult.status, syncResult.body)
			}
		case <-timer.C:
			t.Errorf("slow train.sync did not finish within %s", l2TrainHangTimeout)
		}
	})

	l2TrainWaitSignal(t, entered, "slow target head read hook")
	statusCtx, cancelStatus := context.WithTimeout(context.Background(), statusBudget)
	defer cancelStatus()
	res := l2TrainSend(statusCtx, http.MethodGet, h.URL()+l2TrainPathWithProject(l2TrainTargetPath("main", "/status")), "")
	if res.err != nil {
		t.Fatalf("GET train.status while GitHub request is held open: %v after %s", res.err, res.elapsed)
	}
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status status = %d, body=%s", res.status, res.body)
	}
	var view l2TrainStatusView
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decoding train.status response %s: %v", res.body, err)
	}
	if view.Target != "main" {
		t.Errorf("train.status target = %q, want main", view.Target)
	}
	if view.TargetHead != before.TargetHead || view.NextBase != before.NextBase {
		t.Errorf("train.status head/next_base = %q/%q, want pre-block %q/%q", view.TargetHead, view.NextBase, before.TargetHead, before.NextBase)
	}

	release()
	l2TrainWaitSignal(t, syncDone, "slow train.sync")
	h.WaitTrainIdle()
}

type callerActionsFixture struct {
	h        *testkit.Harness
	base     string
	ids      [4]int64
	heads    [4]string
	branches [4]string
	prs      [4]int
}

func prepareCallerActions(t *testing.T, configure func(*l2TrainEnv)) *callerActionsFixture {
	t.Helper()
	h := l2TrainStart(t, configure)
	base := l2TrainPrepareTarget(t, h, "main")
	f := &callerActionsFixture{h: h, base: base}
	previous := base
	for i := 0; i < 4; i++ {
		branch := fmt.Sprintf("train/main/caller-actions-%d", i+1)
		head := l2TrainCreateBranch(t, h, branch, previous, map[string]string{
			fmt.Sprintf("caller-actions/%d.txt", i+1): fmt.Sprintf("segment %d\n", i+1),
		})
		id := l2TrainSubmitSegment(t, h, "main", branch, head, previous, fmt.Sprintf("caller-actions-%d", i+1))
		f.ids[i] = id
		f.heads[i] = head
		f.branches[i] = branch
		previous = head
	}
	l2TrainSync(t, h, "main")
	for _, id := range f.ids {
		l2TrainWaitCheckingWithPR(t, h, id)
	}
	view := l2TrainGetStatus(t, h, "main")
	for i := 0; i < 4; i++ {
		segment := l2TrainFindSegment(t, view, f.ids[i])
		if segment.State != "checking" || segment.CheckPR == nil {
			t.Fatalf("segment %d during preparation = %+v, want checking with check_pr", f.ids[i], segment)
		}
		f.prs[i] = *segment.CheckPR
	}
	for _, i := range []int{1, 2} {
		runID := int64(6100 + i*10)
		l2TrainScriptFailedRun(t, h, f.heads[i], f.prs[i], runID, runID+1, runID+2, runID+3,
			fmt.Sprintf("--- FAIL: TestCallerActions%d\n", i+1))
	}
	l2TrainSync(t, h, "main")
	for _, i := range []int{1, 2} {
		if state := l2TrainDBState(t, h, f.ids[i]); state != "failed" {
			t.Fatalf("segment %d state after failure script = %q, want failed", f.ids[i], state)
		}
	}
	for _, i := range []int{0, 3} {
		if state := l2TrainDBState(t, h, f.ids[i]); state != "checking" {
			t.Fatalf("segment %d state after preparation = %q, want checking", f.ids[i], state)
		}
	}
	return f
}

func callerActionsDecode(body []byte) map[string]any {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var document map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return nil
	}
	return document
}

func callerActionsCall(t *testing.T, h *testkit.Harness, method, path string, payload any, budget time.Duration) l2TrainHTTPResult {
	t.Helper()
	var body string
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encoding %s %s payload: %v", method, path, err)
		}
		body = string(encoded)
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	return l2TrainSend(ctx, method, h.URL()+l2TrainPathWithProject(path), body)
}

type callerActionsAsync struct {
	done chan struct{}
	res  l2TrainHTTPResult
}

func startCallerActionsAsync(t *testing.T, h *testkit.Harness, method, path string, payload any, budget time.Duration) *callerActionsAsync {
	t.Helper()
	var body string
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encoding %s %s payload: %v", method, path, err)
		}
		body = string(encoded)
	}
	call := &callerActionsAsync{done: make(chan struct{})}
	go func() {
		defer close(call.done)
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		call.res = l2TrainSend(ctx, method, h.URL()+l2TrainPathWithProject(path), body)
	}()
	return call
}

func (c *callerActionsAsync) wait(t *testing.T, what string) l2TrainHTTPResult {
	t.Helper()
	timer := time.NewTimer(l2TrainHangTimeout)
	defer timer.Stop()
	select {
	case <-c.done:
		return c.res
	case <-timer.C:
		t.Fatalf("%s did not finish within %s", what, l2TrainHangTimeout)
		return l2TrainHTTPResult{}
	}
}

func callerActionsBlockFirst(h *testkit.Harness, endpoint string, point fakegithub.HookPoint) (entered <-chan struct{}, release func()) {
	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release = func() { releaseOnce.Do(func() { close(releaseCh) }) }
	var blocked atomic.Bool
	h.GitHub().AbortAt(endpoint, point, func() bool {
		if !blocked.CompareAndSwap(false, true) {
			return false
		}
		close(enteredCh)
		timer := time.NewTimer(l2TrainHangTimeout)
		defer timer.Stop()
		select {
		case <-releaseCh:
		case <-timer.C:
		}
		return false
	})
	return enteredCh, release
}

func callerActionsStatus(t *testing.T, f *callerActionsFixture) (l2TrainStatusView, map[string]any) {
	t.Helper()
	res := callerActionsCall(t, f.h, http.MethodGet, l2TrainTargetPath("main", "/status"), nil, l2TrainOperationWait)
	if res.err != nil {
		t.Fatalf("GET train.status failed after %s: %v", res.elapsed, res.err)
	}
	if res.elapsed > l2TrainOperationWait {
		t.Fatalf("GET train.status took %s, want within %s", res.elapsed, l2TrainOperationWait)
	}
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status status = %d, want 200, body=%s", res.status, res.body)
	}
	var view l2TrainStatusView
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decoding train.status response %s: %v", res.body, err)
	}
	return view, callerActionsDecode(res.body)
}

func requireCallerActionOK(t *testing.T, name string, res l2TrainHTTPResult) map[string]any {
	t.Helper()
	if res.err != nil {
		t.Fatalf("%s failed after %s: %v", name, res.elapsed, res.err)
	}
	if res.elapsed > l2TrainOperationWait {
		t.Fatalf("%s took %s, want within %s", name, res.elapsed, l2TrainOperationWait)
	}
	if res.status != http.StatusOK {
		t.Fatalf("%s status = %d, want 200, body=%s", name, res.status, res.body)
	}
	return callerActionsDecode(res.body)
}

func callerActionsPerformFive(t *testing.T, f *callerActionsFixture) map[string]any {
	t.Helper()
	operations := []struct {
		name    string
		method  string
		path    string
		payload any
	}{
		{name: "pause", method: http.MethodPost, path: l2TrainTargetPath("main", "/pause"), payload: map[string]any{"reason": "maintenance", "requested_by": "ops"}},
		{name: "resume", method: http.MethodPost, path: l2TrainTargetPath("main", "/resume"), payload: map[string]any{"requested_by": "ops"}},
		{name: "accept", method: http.MethodPost, path: fmt.Sprintf("/api/v1/trains/segments/%d/accept", f.ids[1]), payload: map[string]any{"reason": "known failure", "requested_by": "ops"}},
		{name: "retry", method: http.MethodPost, path: fmt.Sprintf("/api/v1/trains/segments/%d/retry", f.ids[2]), payload: map[string]any{"requested_by": "ops"}},
		{name: "cancel", method: http.MethodPost, path: fmt.Sprintf("/api/v1/trains/segments/%d/cancel", f.ids[3]), payload: map[string]any{"reason": "drop", "requested_by": "ops"}},
	}
	var pauseDocument map[string]any
	for _, operation := range operations {
		res := callerActionsCall(t, f.h, operation.method, operation.path, operation.payload, l2TrainOperationWait)
		document := requireCallerActionOK(t, operation.name, res)
		if operation.name == "pause" {
			pauseDocument = document
		}
	}
	view, raw := callerActionsStatus(t, f)
	if paused, ok := raw["paused"]; !ok || paused != false {
		t.Fatalf("train.status paused = %#v, want false", paused)
	}
	second := l2TrainFindSegment(t, view, f.ids[1])
	if second.State != "passed" {
		t.Errorf("second segment state after actions = %q, want passed", second.State)
	}
	third := l2TrainFindSegment(t, view, f.ids[2])
	if third.State != "checking" {
		t.Errorf("third segment state after actions = %q, want checking", third.State)
	}
	for _, segment := range view.Segments {
		if segment.SegmentID == f.ids[3] {
			t.Errorf("fourth segment %d still in open segments after cancel: %+v", f.ids[3], segment)
		}
	}
	return pauseDocument
}

// TestCallerActionsWhileGitHubIsSlow checks pause, resume, accept, retry and cancel return within 2s while GitHub requests are blocked or rate limited.
func TestCallerActionsWhileGitHubIsSlow(t *testing.T) {
	t.Run("tick reads target head", func(t *testing.T) {
		f := prepareCallerActions(t, nil)
		entered, release := callerActionsBlockFirst(f.h, "GET /repos/example/project/git/ref/heads/main", fakegithub.HookBefore)
		t.Cleanup(release)
		background := startCallerActionsAsync(t, f.h, http.MethodPost, l2TrainTargetPath("main", "/sync"), nil, l2TrainHangTimeout)
		defer func() {
			release()
			_ = background.wait(t, "background train.sync")
		}()
		l2TrainWaitSignal(t, entered, "tick target head read hook")
		callerActionsPerformFive(t, f)
		release()
		res := background.wait(t, "background train.sync")
		if res.err != nil || res.status != http.StatusOK {
			t.Fatalf("background train.sync status=%d err=%v body=%s", res.status, res.err, res.body)
		}
		f.h.WaitTrainIdle()
	})

	t.Run("submit reads branch head", func(t *testing.T) {
		f := prepareCallerActions(t, nil)
		fifthBranch := "train/main/caller-actions-5"
		fifthHead := l2TrainCreateBranch(t, f.h, fifthBranch, f.heads[3], map[string]string{"caller-actions/5.txt": "segment 5\n"})
		endpoint := "GET /repos/example/project/git/ref/heads/" + fifthBranch
		entered, release := callerActionsBlockFirst(f.h, endpoint, fakegithub.HookBefore)
		t.Cleanup(release)
		payload := map[string]any{
			"target":       "main",
			"branch":       fifthBranch,
			"head":         fifthHead,
			"base":         f.heads[3],
			"tag":          "caller-actions-5",
			"requested_by": "session-a",
		}
		background := startCallerActionsAsync(t, f.h, http.MethodPost, "/api/v1/trains/submit", payload, l2TrainHangTimeout)
		defer func() {
			release()
			_ = background.wait(t, "background train.submit")
		}()
		l2TrainWaitSignal(t, entered, "submit branch head read hook")
		callerActionsPerformFive(t, f)
		release()
		res := background.wait(t, "background train.submit")
		if res.err != nil {
			t.Fatalf("background train.submit failed after %s: %v", res.elapsed, res.err)
		}
		if res.status != http.StatusConflict {
			t.Fatalf("background train.submit status = %d, want 409, body=%s", res.status, res.body)
		}
		if title, _ := callerActionsDecode(res.body)["title"].(string); title != "base is stale" {
			t.Fatalf("background train.submit title = %q, want base is stale, body=%s", title, res.body)
		}
		f.h.WaitTrainIdle()
	})

	t.Run("landing push", func(t *testing.T) {
		f := prepareCallerActions(t, nil)
		l2TrainScriptPassedRun(t, f.h, f.heads[0], f.prs[0], 6301, 6302, 6303)
		entered, release := callerActionsBlockFirst(f.h, "PATCH /repos/example/project/git/refs/heads/main", fakegithub.HookAfter)
		t.Cleanup(release)
		background := startCallerActionsAsync(t, f.h, http.MethodPost, l2TrainTargetPath("main", "/sync"), nil, l2TrainHangTimeout)
		defer func() {
			release()
			_ = background.wait(t, "background train.sync")
		}()
		l2TrainWaitSignal(t, entered, "landing push hook")
		pauseDocument := callerActionsPerformFive(t, f)
		if got := l2TrainRequireIntField(t, pauseDocument, "landing_segment_id"); got != f.ids[0] {
			t.Errorf("pause landing_segment_id = %d, want %d", got, f.ids[0])
		}
		cancelFirst := callerActionsCall(t, f.h, http.MethodPost,
			fmt.Sprintf("/api/v1/trains/segments/%d/cancel", f.ids[0]),
			map[string]any{"reason": "stop", "requested_by": "ops"}, l2TrainOperationWait)
		if cancelFirst.err != nil {
			t.Fatalf("cancel landing segment failed after %s: %v", cancelFirst.elapsed, cancelFirst.err)
		}
		if cancelFirst.elapsed > l2TrainOperationWait {
			t.Fatalf("cancel landing segment took %s, want within %s", cancelFirst.elapsed, l2TrainOperationWait)
		}
		if cancelFirst.status != http.StatusConflict {
			t.Fatalf("cancel landing segment status = %d, want 409, body=%s", cancelFirst.status, cancelFirst.body)
		}
		if got := l2TrainRequireIntField(t, callerActionsDecode(cancelFirst.body), "landing_segment_id"); got != f.ids[0] {
			t.Errorf("cancel landing_segment_id = %d, want %d", got, f.ids[0])
		}
		release()
		res := background.wait(t, "background train.sync")
		if res.err != nil || res.status != http.StatusOK {
			t.Fatalf("background train.sync status=%d err=%v body=%s", res.status, res.err, res.body)
		}
		status, events, problem := l2TrainGetEvents(t, f.h, "main", "0")
		if status != http.StatusOK {
			t.Fatalf("train.events status = %d, problem=%v", status, problem)
		}
		landedFirst := 0
		voidedFirst := 0
		external := 0
		for _, event := range events.Events {
			if event.Type == "target_changed_externally" {
				external++
			}
			if event.SegmentID != f.ids[0] {
				continue
			}
			switch event.Type {
			case "segment_landed":
				landedFirst++
			case "segment_voided":
				voidedFirst++
			}
		}
		if landedFirst != 1 {
			t.Errorf("first segment segment_landed events = %d, want 1; events = %+v", landedFirst, events.Events)
		}
		if voidedFirst != 0 {
			t.Errorf("first segment segment_voided events = %d, want 0; events = %+v", voidedFirst, events.Events)
		}
		if external != 0 {
			t.Errorf("target_changed_externally events = %d, want 0; events = %+v", external, events.Events)
		}
	})

	t.Run("rate limit exhausted", func(t *testing.T) {
		const targetHeadPath = "/repos/example/project/git/ref/heads/main"
		f := prepareCallerActions(t, nil)
		resetAt := time.Unix(f.h.Clock().Now().UTC().Add(time.Hour).Unix(), 0)
		f.h.GitHub().Inject(fakegithub.Fault{
			Endpoint: "GET " + targetHeadPath,
			Status:   http.StatusForbidden,
			Body:     `{"message":"API rate limit exceeded"}`,
			Headers: map[string]string{
				"X-RateLimit-Limit":     "5000",
				"X-RateLimit-Remaining": "0",
				"X-RateLimit-Reset":     strconv.FormatInt(resetAt.Unix(), 10),
			},
			Times: 1,
		})
		first := callerActionsCall(t, f.h, http.MethodPost, l2TrainTargetPath("main", "/sync"), nil, l2TrainHangTimeout)
		if first.err != nil {
			t.Fatalf("first train.sync failed after %s: %v", first.elapsed, first.err)
		}
		if first.status != http.StatusServiceUnavailable {
			t.Fatalf("first train.sync status = %d, want 503, body=%s", first.status, first.body)
		}
		beforeWaiters := f.h.Clock().Waiters()
		beforeResetWaiters := f.h.Clock().WaitersAt(resetAt)
		targetGetsBefore := statusAvailabilityBranchRequests(f.h, targetHeadPath)
		background := startCallerActionsAsync(t, f.h, http.MethodPost, l2TrainTargetPath("main", "/sync"), nil, l2TrainHangTimeout)
		released := false
		defer func() {
			if released {
				return
			}
			f.h.Clock().Advance(2 * time.Hour)
			_ = background.wait(t, "rate-limited background train.sync")
			f.h.Stop()
		}()
		f.h.WaitFor("background train.sync waiting in GitHub admission until rate limit reset", func() bool {
			return f.h.Clock().WaitersAt(resetAt) == beforeResetWaiters+1 &&
				l2TrainStackBlockedIn(t, "internal/external/github/rest.(*admission).waitFor(")
		})
		if got := f.h.Clock().WaitersAt(resetAt); got != beforeResetWaiters+1 {
			t.Fatalf("clock waiters at rate limit reset %s = %d, want %d", resetAt.Format(time.RFC3339Nano), got, beforeResetWaiters+1)
		}
		if got := f.h.Clock().Waiters(); got <= beforeWaiters {
			t.Fatalf("clock waiters after background sync = %d, want more than %d", got, beforeWaiters)
		}
		select {
		case <-background.done:
			t.Fatal("rate-limited background train.sync finished before rate limit reset advanced")
		default:
		}
		if got := statusAvailabilityBranchRequests(f.h, targetHeadPath); got != targetGetsBefore {
			t.Fatalf("target head GET requests before rate limit reset advanced = %d, want %d", got, targetGetsBefore)
		}
		callerActionsPerformFive(t, f)
		f.h.Clock().Advance(2 * time.Hour)
		_ = background.wait(t, "rate-limited background train.sync")
		f.h.Stop()
		released = true
	})
}

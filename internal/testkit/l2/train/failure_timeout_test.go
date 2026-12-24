package train

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/host"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	trainapi "github.com/wangzw/devflow/internal/train"
)

const (
	l2TrainProject       = "example/project"
	l2TrainHangTimeout   = 10 * time.Second
	l2TrainIdleInterval  = 24 * time.Hour
	l2TrainOperationWait = 2 * time.Second
)

var l2TrainHTTPClient = &http.Client{Transport: &http.Transport{Proxy: nil}}

type l2TrainEnv struct {
	timeout     time.Duration
	clockStart  time.Time
	train       func(*trainapi.Config)
	host        func(*host.Config)
	beforeStart func(*testkit.Harness)
}

func l2TrainStart(t *testing.T, configure func(*l2TrainEnv)) *testkit.Harness {
	t.Helper()
	env := l2TrainEnv{timeout: l2TrainHangTimeout}
	if configure != nil {
		configure(&env)
	}
	timeout := env.timeout
	if timeout <= 0 {
		timeout = l2TrainHangTimeout
	}
	opts := []testkit.Option{
		testkit.WithTimeout(timeout),
		testkit.WithTrain(),
		testkit.WithWritableProjects(l2TrainProject),
	}
	if !env.clockStart.IsZero() {
		opts = append(opts, testkit.WithClockStart(env.clockStart))
	}
	opts = append(opts,
		testkit.WithTrainConfig(func(c *trainapi.Config) {
			c.PollInterval = l2TrainIdleInterval
			c.CleanupInterval = l2TrainIdleInterval
			if env.train != nil {
				env.train(c)
			}
		}),
		testkit.WithConfig(func(c *host.Config) {
			c.External.PollInterval = l2TrainIdleInterval
			c.Reconcile.Interval = l2TrainIdleInterval
			c.Observe.Enabled = true
			c.Observe.Metrics = false
			if env.host != nil {
				env.host(c)
			}
		}),
	)
	h := testkit.NewHarness(t, opts...)
	if env.beforeStart != nil {
		env.beforeStart(h)
	}
	h.Start()
	h.Register(l2TrainProject, "main")
	return h
}

func l2TrainPathWithProject(path string) string {
	return l2TrainPathForProject(l2TrainProject, path)
}

func l2TrainPathForProject(project, path string) string {
	parsed, err := url.Parse(path)
	if err != nil {
		return path
	}
	query := parsed.Query()
	query.Set("project", project)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

type l2TrainHTTPResult struct {
	status  int
	header  http.Header
	body    []byte
	elapsed time.Duration
	err     error
}

func l2TrainSend(ctx context.Context, method, rawURL, body string) l2TrainHTTPResult {
	return l2TrainSendWithSession(ctx, method, rawURL, body, "")
}

func l2TrainSendWithSession(ctx context.Context, method, rawURL, body, sessionKey string) l2TrainHTTPResult {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return l2TrainHTTPResult{err: err}
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if sessionKey != "" {
		req.Header.Set("Devflow-Session", sessionKey)
	}
	started := time.Now()
	resp, err := l2TrainHTTPClient.Do(req)
	if err != nil {
		return l2TrainHTTPResult{elapsed: time.Since(started), err: err}
	}
	data, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	elapsed := time.Since(started)
	if readErr != nil {
		return l2TrainHTTPResult{status: resp.StatusCode, header: resp.Header.Clone(), elapsed: elapsed, err: readErr}
	}
	return l2TrainHTTPResult{status: resp.StatusCode, header: resp.Header.Clone(), body: data, elapsed: elapsed}
}

func l2TrainDoWithin(t *testing.T, h *testkit.Harness, method, path, body string, timeout time.Duration) l2TrainHTTPResult {
	t.Helper()
	return l2TrainDoWithinProject(t, h, l2TrainProject, method, path, body, timeout)
}

func l2TrainDoWithinProject(t *testing.T, h *testkit.Harness, project, method, path, body string, timeout time.Duration) l2TrainHTTPResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res := l2TrainSend(ctx, method, h.URL()+l2TrainPathForProject(project, path), body)
	if res.err != nil {
		t.Fatalf("%s %s: %v", method, path, res.err)
	}
	return res
}

func l2TrainDo(t *testing.T, h *testkit.Harness, method, path, body string) l2TrainHTTPResult {
	t.Helper()
	return l2TrainDoWithin(t, h, method, path, body, l2TrainHangTimeout)
}

func l2TrainStartRequest(t *testing.T, h *testkit.Harness, method, path, body string) (<-chan l2TrainHTTPResult, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	result := make(chan l2TrainHTTPResult, 1)
	go func() {
		result <- l2TrainSend(ctx, method, h.URL()+l2TrainPathWithProject(path), body)
	}()
	return result, cancel
}

func l2TrainWaitResult(t *testing.T, result <-chan l2TrainHTTPResult, what string) l2TrainHTTPResult {
	t.Helper()
	timer := time.NewTimer(l2TrainHangTimeout)
	defer timer.Stop()
	select {
	case res := <-result:
		return res
	case <-timer.C:
		t.Fatalf("%s did not finish within %s", what, l2TrainHangTimeout)
		return l2TrainHTTPResult{}
	}
}

func l2TrainAwaitResult(t *testing.T, result <-chan l2TrainHTTPResult, what string) l2TrainHTTPResult {
	t.Helper()
	res := l2TrainWaitResult(t, result, what)
	if res.err != nil {
		t.Fatalf("%s failed: %v", what, res.err)
	}
	return res
}

func l2TrainAssertNotReturned(t *testing.T, result <-chan l2TrainHTTPResult, when string) {
	t.Helper()
	select {
	case res := <-result:
		if res.err != nil {
			t.Fatalf("request returned an error %s: %v", when, res.err)
		}
		t.Fatalf("request returned %s: status=%d body=%s", when, res.status, res.body)
	default:
	}
}

func l2TrainDecodeMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decoding JSON %s: %v", body, err)
	}
	return document
}

func l2TrainDoJSONResult(t *testing.T, h *testkit.Harness, method, path string, payload any) (l2TrainHTTPResult, map[string]any, []byte) {
	t.Helper()
	return l2TrainDoJSONResultSession(t, h, method, path, payload, "")
}

func l2TrainDoJSONResultSession(t *testing.T, h *testkit.Harness, method, path string, payload any, sessionKey string) (l2TrainHTTPResult, map[string]any, []byte) {
	t.Helper()
	var body string
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encoding request %s %s: %v", method, path, err)
		}
		body = string(encoded)
	}
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	res := l2TrainSendWithSession(ctx, method, h.URL()+l2TrainPathWithProject(path), body, sessionKey)
	if res.err != nil {
		t.Fatalf("%s %s: %v", method, path, res.err)
	}
	var document map[string]any
	if len(bytes.TrimSpace(res.body)) > 0 {
		document = l2TrainDecodeMap(t, res.body)
	}
	return res, document, res.body
}

func l2TrainDoJSON(t *testing.T, h *testkit.Harness, method, path string, payload any) (int, map[string]any, []byte) {
	t.Helper()
	res, document, body := l2TrainDoJSONResult(t, h, method, path, payload)
	return res.status, document, body
}

func l2TrainDoJSONSession(t *testing.T, h *testkit.Harness, method, path string, payload any, sessionKey string) (int, map[string]any, []byte) {
	t.Helper()
	res, document, body := l2TrainDoJSONResultSession(t, h, method, path, payload, sessionKey)
	return res.status, document, body
}

func l2TrainRequireIntField(t *testing.T, document map[string]any, key string) int64 {
	t.Helper()
	value, ok := document[key]
	if !ok {
		t.Fatalf("response field %q is missing in %#v", key, document)
	}
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			t.Fatalf("response field %q = %v, want integer", key, typed)
		}
		return parsed
	case float64:
		return int64(typed)
	case int64:
		return typed
	case int:
		return int64(typed)
	default:
		t.Fatalf("response field %q = %#v, want integer", key, value)
		return 0
	}
}

func l2TrainStringField(t *testing.T, document map[string]any, key string) string {
	t.Helper()
	value, ok := document[key]
	if !ok {
		t.Fatalf("response field %q is missing in %#v", key, document)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("response field %q = %#v, want string", key, value)
	}
	return text
}

type l2TrainSegmentView struct {
	SegmentID     int64     `json:"segment_id"`
	Kind          string    `json:"kind"`
	Branch        string    `json:"branch"`
	Base          string    `json:"base"`
	Head          string    `json:"head"`
	State         string    `json:"state"`
	CheckPR       *int      `json:"check_pr"`
	BlockedBy     string    `json:"blocked_by"`
	BlockedDetail *string   `json:"blocked_detail"`
	AcceptedAt    time.Time `json:"accepted_at"`
}

type l2TrainStatusView struct {
	Target     string                    `json:"target"`
	TargetHead string                    `json:"target_head"`
	NextBase   string                    `json:"next_base"`
	Segments   []l2TrainSegmentView      `json:"segments"`
	Resources  map[string]map[string]any `json:"resources"`
	ObservedAt time.Time                 `json:"observed_at"`
}

type l2TrainEventsResponse struct {
	Events     []trainapi.Event `json:"events"`
	NextCursor int64            `json:"next_cursor"`
	HasMore    bool             `json:"has_more"`
}

func l2TrainEncodedTarget(target string) string {
	return strings.ReplaceAll(target, "/", "~")
}

func l2TrainTargetPath(target, suffix string) string {
	return "/api/v1/trains/targets/" + l2TrainEncodedTarget(target) + suffix
}

func l2TrainSync(t *testing.T, h *testkit.Harness, target string) {
	t.Helper()
	status, _, body := l2TrainDoJSON(t, h, http.MethodPost, l2TrainTargetPath(target, "/sync"), nil)
	if status != http.StatusOK {
		t.Fatalf("POST train.sync(%s) status = %d, body=%s", target, status, body)
	}
	h.WaitTrainIdle()
}

func l2TrainStatusCursor(t *testing.T, h *testkit.Harness, target string) int64 {
	t.Helper()
	manager := testkit.Resolve[trainapi.ManagerService](h)
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	svc, err := manager.Resolve(ctx, l2TrainProject)
	if err != nil {
		t.Fatalf("resolving project %q for status cursor: %v", l2TrainProject, err)
	}
	_, cursor, err := svc.StatusWithCursor(ctx, trainapi.StatusRequest{Target: target})
	if err != nil {
		t.Fatalf("reading status cursor of target %q: %v", target, err)
	}
	return cursor
}

func l2TrainGetStatus(t *testing.T, h *testkit.Harness, target string) l2TrainStatusView {
	t.Helper()
	return l2TrainGetStatusInProject(t, h, l2TrainProject, target)
}

func l2TrainGetStatusInProject(t *testing.T, h *testkit.Harness, project, target string) l2TrainStatusView {
	t.Helper()
	res := l2TrainDoWithinProject(t, h, project, http.MethodGet, l2TrainTargetPath(target, "/status"), "", l2TrainHangTimeout)
	if res.status != http.StatusOK {
		t.Fatalf("GET train.status(%s, %s) status = %d, body=%s", project, target, res.status, res.body)
	}
	var view l2TrainStatusView
	if err := json.Unmarshal(res.body, &view); err != nil {
		t.Fatalf("decoding train.status response %s: %v", res.body, err)
	}
	return view
}

func l2TrainFindSegment(t *testing.T, view l2TrainStatusView, id int64) l2TrainSegmentView {
	t.Helper()
	for _, segment := range view.Segments {
		if segment.SegmentID == id {
			return segment
		}
	}
	t.Fatalf("segment %d not found in status %+v", id, view)
	return l2TrainSegmentView{}
}

func l2TrainSubmitSegment(t *testing.T, h *testkit.Harness, target, branch, head, base, tag string) int64 {
	t.Helper()
	payload := map[string]any{
		"target":       target,
		"branch":       branch,
		"head":         head,
		"base":         base,
		"tag":          tag,
		"requested_by": "session-a",
	}
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	status, document, body := l2TrainDoJSONSession(t, h, http.MethodPost, "/api/v1/trains/submit", payload, observer.Session.Key())
	if status != http.StatusOK {
		t.Fatalf("POST train.submit(%s) status = %d, body=%s", branch, status, body)
	}
	return l2TrainRequireIntField(t, document, "segment_id")
}

func l2TrainPrepareTarget(t *testing.T, h *testkit.Harness, target string) string {
	t.Helper()
	view := l2TrainGetStatus(t, h, target)
	base := view.TargetHead
	if base == "" {
		t.Fatalf("target %s has an empty head after registration", target)
	}
	h.GitHub().SetProtection(l2TrainProject, target, fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	h.GitHub().SetChecks(l2TrainProject, base, fakegithub.CheckRun{
		ID: 900001, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 900002,
	})
	l2TrainSync(t, h, target)
	return base
}

func l2TrainSeedTargetSuccess(t *testing.T, h *testkit.Harness, head string, checkID, suiteID int64) {
	t.Helper()
	h.GitHub().SetChecks(l2TrainProject, head, fakegithub.CheckRun{
		ID: checkID, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: suiteID,
	})
}

func l2TrainScriptFailedRun(t *testing.T, h *testkit.Harness, head string, pr int, runID, checkID, jobID, suiteID int64, logText string) {
	t.Helper()
	h.GitHub().SetChecks(l2TrainProject, head, fakegithub.CheckRun{
		ID: checkID, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure",
		CheckSuiteID: suiteID, HeadSHA: head, DetailsURL: fmt.Sprintf("https://example.test/checks/%d", checkID),
	})
	h.GitHub().SetWorkflowRuns(l2TrainProject, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure",
		HeadSHA: head, CheckSuiteID: suiteID, RunAttempt: 1,
		URL: fmt.Sprintf("https://example.test/runs/%d", runID), PullRequests: []int{pr},
	})
	h.GitHub().SetJobs(l2TrainProject, runID, fakegithub.Job{
		ID: jobID, RunID: runID, Name: "unit", Status: "completed", Conclusion: "failure",
		URL: fmt.Sprintf("https://example.test/jobs/%d", jobID),
	})
	h.GitHub().SetJobLog(l2TrainProject, jobID, logText)
}

func l2TrainScriptPassedRun(t *testing.T, h *testkit.Harness, head string, pr int, runID, checkID, suiteID int64) {
	t.Helper()
	h.GitHub().SetChecks(l2TrainProject, head, fakegithub.CheckRun{
		ID: checkID, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success",
		CheckSuiteID: suiteID, HeadSHA: head, DetailsURL: fmt.Sprintf("https://example.test/checks/%d", checkID),
	})
	h.GitHub().SetWorkflowRuns(l2TrainProject, fakegithub.WorkflowRun{
		ID: runID, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success",
		HeadSHA: head, CheckSuiteID: suiteID, RunAttempt: 1,
		URL: fmt.Sprintf("https://example.test/runs/%d", runID), PullRequests: []int{pr},
	})
}

func l2TrainCreateBranch(t *testing.T, h *testkit.Harness, branch, base string, files map[string]string) string {
	t.Helper()
	h.WaitTrainIdle()
	repo := h.Repo(l2TrainProject)
	dir := repo.Path()
	if _, err := repo.Git(dir, "checkout", "-q", "-B", branch, base); err != nil {
		t.Fatalf("creating branch %s at %s: %v", branch, base, err)
	}
	head := repo.Commit(dir, files)
	repo.Push(dir, branch)
	if got := repo.RemoteHeads()[branch]; got != head {
		t.Fatalf("remote branch %s head = %q, want pushed head %s", branch, got, head)
	}
	return head
}

func l2TrainCreateCheckingSegment(t *testing.T, h *testkit.Harness, target, branch, base, tag string, files map[string]string) (int64, string, int) {
	t.Helper()
	if files == nil {
		name := strings.NewReplacer("/", "-", " ", "-").Replace(tag)
		files = map[string]string{"src/" + name + ".txt": tag + "\n"}
	}
	head := l2TrainCreateBranch(t, h, branch, base, files)
	id := l2TrainSubmitSegment(t, h, target, branch, head, base, tag)
	l2TrainSync(t, h, target)
	l2TrainWaitCheckingWithPR(t, h, target, id)
	view := l2TrainGetStatus(t, h, target)
	segment := l2TrainFindSegment(t, view, id)
	if segment.State != "checking" {
		t.Fatalf("segment %d state = %q, want checking", id, segment.State)
	}
	if segment.CheckPR == nil {
		t.Fatalf("segment %d has no check request after starting checks", id)
	}
	return id, head, *segment.CheckPR
}

func l2TrainFailSegment(t *testing.T, h *testkit.Harness, target string, id int64, head string, pr int, runID, checkID, jobID, suiteID int64, logText string) {
	t.Helper()
	l2TrainScriptFailedRun(t, h, head, pr, runID, checkID, jobID, suiteID, logText)
	l2TrainSync(t, h, target)
	l2TrainWaitSegmentState(t, h, id, "failed")
	observer := l2TrainObserverFor(t, h, l2TrainProject)
	l2TrainWaitNotification(t, h, observer, "segment-failed", l2TrainProject, target, &id)
}

func l2TrainReadDBState(h *testkit.Harness, id int64) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	var state string
	err := h.DB().WithContext(ctx).Raw("SELECT state FROM train_segments WHERE id = ?", id).Row().Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return state, err
}

func l2TrainDBState(t *testing.T, h *testkit.Harness, id int64) string {
	t.Helper()
	state, err := l2TrainReadDBState(h, id)
	if err != nil {
		t.Fatalf("querying state of segment %d: %v", id, err)
	}
	return state
}

func l2TrainDBInt(t *testing.T, h *testkit.Harness, query string, args ...any) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	var value int64
	if err := h.DB().WithContext(ctx).Raw(query, args...).Row().Scan(&value); err != nil {
		t.Fatalf("query %q args %v: %v", query, args, err)
	}
	return value
}

func l2TrainWaitSegmentState(t *testing.T, h *testkit.Harness, id int64, want string) {
	t.Helper()
	h.WaitFor(fmt.Sprintf("segment %d state %s", id, want), func() bool {
		return l2TrainGetSegment(t, h, id).State == want
	})
	if state := l2TrainGetSegment(t, h, id).State; state != want {
		t.Fatalf("segment %d state = %q, want %q", id, state, want)
	}
}

func l2TrainRequireSegmentState(t *testing.T, h *testkit.Harness, id int64, want string) {
	t.Helper()
	if state := l2TrainGetSegment(t, h, id).State; state != want {
		t.Fatalf("segment %d state = %q, want %q", id, state, want)
	}
}

func l2TrainReadCheckingWithPR(h *testkit.Harness, id int64) (string, sql.NullInt64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	var state string
	var pr sql.NullInt64
	err := h.DB().WithContext(ctx).Raw("SELECT state, check_pr FROM train_segments WHERE id = ?", id).Row().Scan(&state, &pr)
	return state, pr, err
}

func l2TrainWaitCheckingWithPR(t *testing.T, h *testkit.Harness, targetOrID any, ids ...int64) {
	t.Helper()
	var target string
	var id int64
	switch typed := targetOrID.(type) {
	case string:
		if len(ids) != 1 {
			t.Fatalf("l2TrainWaitCheckingWithPR target %q got %d ids, want 1", typed, len(ids))
		}
		target, id = typed, ids[0]
	case int64:
		if len(ids) != 0 {
			t.Fatalf("l2TrainWaitCheckingWithPR segment %d got extra ids %v", typed, ids)
		}
		target, id = "main", typed
	default:
		t.Fatalf("l2TrainWaitCheckingWithPR got %T, want target string or segment id", targetOrID)
	}
	l2TrainWaitCheckingWithPRProject(t, h, l2TrainProject, target, id)
}

func l2TrainWaitCheckingWithPRProject(t *testing.T, h *testkit.Harness, project, target string, id int64) {
	t.Helper()
	h.WaitFor(fmt.Sprintf("segment %d checking with check_pr on %s", id, target), func() bool {
		view := l2TrainGetStatusInProject(t, h, project, target)
		for _, segment := range view.Segments {
			if segment.SegmentID == id {
				return segment.State == "checking" && segment.CheckPR != nil && *segment.CheckPR > 0
			}
		}
		return false
	})
	state, pr, err := l2TrainReadCheckingWithPR(h, id)
	if err != nil {
		t.Fatalf("reading segment %d state and check_pr: %v", id, err)
	}
	if state != "checking" || !pr.Valid || pr.Int64 <= 0 {
		t.Fatalf("segment %d = state %q check_pr %v, want checking with a pull request", id, state, pr)
	}
}

func l2TrainPostOK(t *testing.T, h *testkit.Harness, method, path string, payload any) map[string]any {
	t.Helper()
	status, document, body := l2TrainDoJSON(t, h, method, path, payload)
	if status != http.StatusOK {
		t.Fatalf("%s %s status = %d, body=%s", method, path, status, body)
	}
	return document
}

func l2TrainPause(t *testing.T, h *testkit.Harness, target, reason string) {
	t.Helper()
	l2TrainPostOK(t, h, http.MethodPost, l2TrainTargetPath(target, "/pause"), map[string]any{
		"reason": reason, "requested_by": "ops",
	})
}

func l2TrainGetEvents(t *testing.T, h *testkit.Harness, target, since string) (int, l2TrainEventsResponse, map[string]any) {
	t.Helper()
	manager := testkit.Resolve[trainapi.ManagerService](h)
	ctx, cancel := context.WithTimeout(context.Background(), l2TrainHangTimeout)
	defer cancel()
	svc, err := manager.Resolve(ctx, l2TrainProject)
	if err != nil {
		t.Fatalf("resolving project %q for events: %v", l2TrainProject, err)
	}
	query := trainapi.EventsQuery{Target: target, Limit: 1000}
	if since != "" {
		parsed, parseErr := strconv.ParseInt(since, 10, 64)
		if parseErr != nil {
			t.Fatalf("reading events target %q since %s: %v", target, since, parseErr)
		}
		query.Since = &parsed
	}
	page, err := svc.ReadEvents(ctx, query)
	if err == nil {
		return http.StatusOK, l2TrainEventsResponse{
			Events:     page.Events,
			NextCursor: page.NextCursor,
			HasMore:    page.HasMore,
		}, nil
	}
	var perr *apperr.Error
	if !errors.As(err, &perr) {
		t.Fatalf("reading events target %q since %s: %v", target, since, err)
	}
	document := map[string]any{
		"type":   apperr.ProblemType(perr.Code),
		"status": apperr.Status(perr.Code),
		"detail": perr.Detail,
	}
	for name, value := range perr.Extensions {
		document[name] = value
	}
	return apperr.Status(perr.Code), l2TrainEventsResponse{}, document
}

// TestFailureTimeout checks failure timeout boundaries, voiding, next-base rollback, accept and pause behavior.
func TestFailureTimeout(t *testing.T) {
	timeout := 30 * time.Minute

	t.Run("boundary voiding reason and next base", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) { c.FailureTimeout = timeout }
		})
		base := l2TrainPrepareTarget(t, h, "main")
		headA := l2TrainCreateBranch(t, h, "train/main/ft-a", base, map[string]string{"ft/a.txt": "a\n"})
		idA := l2TrainSubmitSegment(t, h, "main", "train/main/ft-a", headA, base, "ft-a")
		headB := l2TrainCreateBranch(t, h, "train/main/ft-b", headA, map[string]string{"ft/b.txt": "b\n"})
		idB := l2TrainSubmitSegment(t, h, "main", "train/main/ft-b", headB, headA, "ft-b")
		headC := l2TrainCreateBranch(t, h, "train/main/ft-c", headB, map[string]string{"ft/c.txt": "c\n"})
		idC := l2TrainSubmitSegment(t, h, "main", "train/main/ft-c", headC, headB, "ft-c")
		l2TrainSync(t, h, "main")
		for _, id := range []int64{idA, idB, idC} {
			l2TrainWaitCheckingWithPR(t, h, "main", id)
		}
		view := l2TrainGetStatus(t, h, "main")
		segmentA := l2TrainFindSegment(t, view, idA)
		if segmentA.State != "checking" || segmentA.CheckPR == nil {
			t.Fatalf("segment A = %+v, want checking with check_pr", segmentA)
		}
		l2TrainFailSegment(t, h, "main", idA, headA, *segmentA.CheckPR, 1101, 1102, 1103, 1104, "--- FAIL: TestTimeout\n")

		h.Clock().Advance(timeout - time.Second)
		l2TrainSync(t, h, "main")
		view = l2TrainGetStatus(t, h, "main")
		if got := l2TrainFindSegment(t, view, idA).State; got != "failed" {
			t.Fatalf("segment A state at deadline-1s = %q, want failed", got)
		}
		if got := l2TrainFindSegment(t, view, idB).State; got != "checking" {
			t.Fatalf("segment B state at deadline-1s = %q, want checking", got)
		}
		if got := l2TrainFindSegment(t, view, idC).State; got != "checking" {
			t.Fatalf("segment C state at deadline-1s = %q, want checking", got)
		}
		for _, event := range l2TrainTargetEvents(t, h, "main") {
			if event.Type == "segment_voided" {
				t.Fatalf("unexpected segment_voided before deadline: %+v", event)
			}
		}

		h.Clock().Advance(2 * time.Second)
		triggerAt := h.Clock().Now().UTC()
		l2TrainSync(t, h, "main")
		view = l2TrainGetStatus(t, h, "main")
		if view.TargetHead != base || view.NextBase != base || len(view.Segments) != 0 {
			t.Fatalf("status after timeout = head %s next_base %s segments %+v, want head/base %s and no open segments",
				view.TargetHead, view.NextBase, view.Segments, base)
		}
		for _, id := range []int64{idA, idB, idC} {
			if state := l2TrainGetSegment(t, h, id).State; state != "voided" {
				t.Fatalf("segment %d state after timeout = %q, want voided", id, state)
			}
			if ended := l2TrainDBInt(t, h, "SELECT COUNT(*) FROM train_segments WHERE id = ? AND ended IS NOT NULL", id); ended != 1 {
				t.Fatalf("segment %d ended column count = %d, want 1", id, ended)
			}
		}
		voidedIDs := map[int64]bool{}
		for _, event := range l2TrainTargetEvents(t, h, "main") {
			if event.Type != "segment_voided" {
				continue
			}
			id := event.SegmentID
			if id != idA && id != idB && id != idC {
				t.Fatalf("unexpected segment_voided for segment %d", id)
			}
			voidedIDs[id] = true
			if event.Reason != "timeout" {
				t.Fatalf("segment_voided %d reason = %q, want timeout", id, event.Reason)
			}
			if event.ReasonDetail != "" {
				t.Fatalf("segment_voided %d reason_detail = %q, want empty", id, event.ReasonDetail)
			}
			if event.By != "system" {
				t.Fatalf("segment_voided %d by = %q, want system", id, event.By)
			}
			if event.NextBase != base {
				t.Fatalf("segment_voided %d next_base = %q, want %s", id, event.NextBase, base)
			}
			if !event.At.Equal(triggerAt) {
				t.Fatalf("segment_voided %d at = %s, want %s", id, event.At, triggerAt)
			}
		}
		if len(voidedIDs) != 3 || !voidedIDs[idA] || !voidedIDs[idB] || !voidedIDs[idC] {
			t.Fatalf("voided segments = %v, want %d,%d,%d", voidedIDs, idA, idB, idC)
		}
	})

	t.Run("accept prevents timeout", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) { c.FailureTimeout = timeout }
		})
		base := l2TrainPrepareTarget(t, h, "main")
		id, head, pr := l2TrainCreateCheckingSegment(t, h, "main", "train/main/ft-accept", base, "ft-accept", nil)
		l2TrainFailSegment(t, h, "main", id, head, pr, 1201, 1202, 1203, 1204, "--- FAIL: TestAccept\n")
		accepted := l2TrainPostOK(t, h, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/accept", id), map[string]any{
			"reason": "known failure", "requested_by": "ops",
		})
		if state := l2TrainStringField(t, accepted, "state"); state != "passed" {
			t.Fatalf("accept state = %q, want passed", state)
		}
		l2TrainSeedTargetSuccess(t, h, head, 1205, 1206)
		h.Clock().Advance(timeout + time.Minute)
		l2TrainSync(t, h, "main")
		if state := l2TrainGetSegment(t, h, id).State; state != "landed" {
			t.Fatalf("segment state after timeout with accepted failure = %q, want landed", state)
		}
		view := l2TrainGetStatus(t, h, "main")
		if view.TargetHead != head || view.NextBase != head || len(view.Segments) != 0 {
			t.Fatalf("status after accepted landing = %+v, want head/next_base %s", view, head)
		}
		for _, event := range l2TrainTargetEvents(t, h, "main") {
			if event.Type == "segment_voided" && event.SegmentID == id {
				t.Fatalf("accepted segment was voided after timeout: %+v", event)
			}
		}
	})

	t.Run("pause does not extend deadline", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) { c.FailureTimeout = timeout }
		})
		base := l2TrainPrepareTarget(t, h, "main")
		headA := l2TrainCreateBranch(t, h, "train/main/ft-pause-a", base, map[string]string{"ft/pause-a.txt": "a\n"})
		idA := l2TrainSubmitSegment(t, h, "main", "train/main/ft-pause-a", headA, base, "ft-pause-a")
		headB := l2TrainCreateBranch(t, h, "train/main/ft-pause-b", headA, map[string]string{"ft/pause-b.txt": "b\n"})
		idB := l2TrainSubmitSegment(t, h, "main", "train/main/ft-pause-b", headB, headA, "ft-pause-b")
		l2TrainSync(t, h, "main")
		l2TrainWaitCheckingWithPR(t, h, "main", idA)
		l2TrainWaitCheckingWithPR(t, h, "main", idB)
		view := l2TrainGetStatus(t, h, "main")
		segmentA := l2TrainFindSegment(t, view, idA)
		if segmentA.CheckPR == nil {
			t.Fatalf("segment A has no check_pr: %+v", segmentA)
		}
		l2TrainFailSegment(t, h, "main", idA, headA, *segmentA.CheckPR, 1301, 1302, 1303, 1304, "--- FAIL: TestPauseTimeout\n")
		failedAt := h.Clock().Now().UTC()
		h.Clock().Advance(5 * time.Minute)
		pauseAt := h.Clock().Now().UTC()
		l2TrainPause(t, h, "main", "maintenance")
		h.Clock().Advance(timeout - 5*time.Minute - time.Second)
		l2TrainSync(t, h, "main")
		view = l2TrainGetStatus(t, h, "main")
		if got := l2TrainFindSegment(t, view, idA).State; got != "failed" {
			t.Fatalf("segment A state at deadline-1s while paused = %q, want failed", got)
		}
		h.Clock().Advance(2 * time.Second)
		l2TrainSync(t, h, "main")
		view = l2TrainGetStatus(t, h, "main")
		if view.NextBase != base || len(view.Segments) != 0 {
			t.Fatalf("status after paused timeout = next_base %s segments %+v, want %s and empty", view.NextBase, view.Segments, base)
		}
		for _, id := range []int64{idA, idB} {
			if state := l2TrainGetSegment(t, h, id).State; state != "voided" {
				t.Fatalf("segment %d state = %q, want voided", id, state)
			}
		}
		sawPause := false
		timeouts := 0
		for _, event := range l2TrainTargetEvents(t, h, "main") {
			if event.Type == "target_paused" {
				sawPause = true
				if !event.At.Equal(pauseAt) {
					t.Fatalf("target_paused at = %s, want %s", event.At, pauseAt)
				}
			}
			if event.Type == "segment_voided" && event.Reason == "timeout" {
				timeouts++
				if event.NextBase != base {
					t.Fatalf("timeout event next_base = %q, want %s", event.NextBase, base)
				}
				if !event.At.Equal(failedAt.Add(timeout + time.Second)) {
					t.Fatalf("timeout event at = %s, want %s", event.At, failedAt.Add(timeout+time.Second))
				}
			}
		}
		if !sawPause {
			t.Fatal("target_paused event missing")
		}
		if timeouts != 2 {
			t.Fatalf("timeout voided events = %d, want 2", timeouts)
		}
	})

	t.Run("next base preserves previous open segment head", func(t *testing.T) {
		h := l2TrainStart(t, func(env *l2TrainEnv) {
			env.train = func(c *trainapi.Config) { c.FailureTimeout = timeout }
		})
		base := l2TrainPrepareTarget(t, h, "main")
		headP := l2TrainCreateBranch(t, h, "train/main/ft-p", base, map[string]string{"ft/p.txt": "p\n"})
		idP := l2TrainSubmitSegment(t, h, "main", "train/main/ft-p", headP, base, "ft-p")
		headA := l2TrainCreateBranch(t, h, "train/main/ft-prev-a", headP, map[string]string{"ft/prev-a.txt": "a\n"})
		idA := l2TrainSubmitSegment(t, h, "main", "train/main/ft-prev-a", headA, headP, "ft-prev-a")
		headB := l2TrainCreateBranch(t, h, "train/main/ft-prev-b", headA, map[string]string{"ft/prev-b.txt": "b\n"})
		idB := l2TrainSubmitSegment(t, h, "main", "train/main/ft-prev-b", headB, headA, "ft-prev-b")
		l2TrainSync(t, h, "main")
		for _, id := range []int64{idP, idA, idB} {
			l2TrainWaitCheckingWithPR(t, h, "main", id)
		}
		view := l2TrainGetStatus(t, h, "main")
		segP := l2TrainFindSegment(t, view, idP)
		segA := l2TrainFindSegment(t, view, idA)
		if segP.CheckPR == nil || segA.CheckPR == nil {
			t.Fatalf("segments P/A lack check_pr: %+v %+v", segP, segA)
		}
		l2TrainScriptPassedRun(t, h, headP, *segP.CheckPR, 1401, 1402, 1403)
		l2TrainScriptFailedRun(t, h, headA, *segA.CheckPR, 1411, 1412, 1413, 1414, "--- FAIL: TestPrev\n")
		l2TrainPause(t, h, "main", "freeze landing")
		l2TrainSync(t, h, "main")
		if state := l2TrainGetSegment(t, h, idP).State; state != "passed" {
			t.Fatalf("segment P state = %q, want passed", state)
		}
		if state := l2TrainGetSegment(t, h, idA).State; state != "failed" {
			t.Fatalf("segment A state = %q, want failed", state)
		}
		h.Clock().Advance(timeout + time.Second)
		l2TrainSync(t, h, "main")
		view = l2TrainGetStatus(t, h, "main")
		if view.NextBase != headP {
			t.Fatalf("next_base after timeout = %s, want previous open head %s", view.NextBase, headP)
		}
		if got := l2TrainFindSegment(t, view, idP).State; got != "passed" {
			t.Fatalf("segment P state after timeout = %q, want passed", got)
		}
		for _, id := range []int64{idA, idB} {
			if state := l2TrainGetSegment(t, h, id).State; state != "voided" {
				t.Fatalf("segment %d state = %q, want voided", id, state)
			}
		}
		timeoutEvents := 0
		for _, event := range l2TrainTargetEvents(t, h, "main") {
			if event.Type == "segment_voided" && event.Reason == "timeout" {
				timeoutEvents++
				if event.NextBase != headP {
					t.Fatalf("timeout event next_base = %q, want %s", event.NextBase, headP)
				}
				if event.SegmentID == idP {
					t.Fatalf("segment P was voided by timeout")
				}
			}
		}
		if timeoutEvents != 2 {
			t.Fatalf("timeout voided events = %d, want 2", timeoutEvents)
		}
	})
}

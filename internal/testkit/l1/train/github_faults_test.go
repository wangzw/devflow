package l1train

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/train"
)

var wi426ClockStart = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

type wi426ErrorInfo struct {
	Code    string
	Status  int
	Detail  string
	Headers map[string]string
}

// wi426RequireError requires an *apperr.Error with the wanted status and code,
// the urn:devflow: problem type for that code, and no problem extensions.
func wi426RequireError(t *testing.T, err error, wantStatus int, wantCode string) wi426ErrorInfo {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s/%d", wantCode, wantStatus)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr == nil {
		t.Fatalf("error = %T %v, want *apperr.Error %s/%d", err, err, wantCode, wantStatus)
	}
	status := appErr.StatusCode()
	if status != wantStatus || string(appErr.Code) != wantCode {
		t.Fatalf("error = %s/%d, want %s/%d (detail %q)", appErr.Code, status, wantCode, wantStatus, appErr.Detail)
	}
	problem := appErr.Problem()
	if wantType := apperr.ProblemType(apperr.Code(wantCode)); problem.Type != wantType {
		t.Fatalf("problem type = %q, want %q", problem.Type, wantType)
	}
	if problem.Status != wantStatus {
		t.Fatalf("problem status = %d, want %d", problem.Status, wantStatus)
	}
	if len(appErr.Extensions) != 0 || len(apperr.ExtensionsOf(problem)) != 0 {
		t.Fatalf("error %s has extensions %v, want none", wantCode, appErr.Extensions)
	}
	return wi426ErrorInfo{
		Code:    string(appErr.Code),
		Status:  status,
		Detail:  appErr.Detail,
		Headers: wi426CopyHeaders(appErr.Headers),
	}
}

func wi426CopyHeaders(headers map[string]string) map[string]string {
	if headers == nil {
		return nil
	}
	out := make(map[string]string, len(headers))
	for key, value := range headers {
		out[key] = value
	}
	return out
}

func wi426HeaderValue(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func wi426RequestsSince(f *testkit.FakeGitHub, from int) []fakegithub.Request {
	all := f.Requests()
	if from >= len(all) {
		return []fakegithub.Request{}
	}
	out := make([]fakegithub.Request, len(all)-from)
	copy(out, all[from:])
	return out
}

func wi426MatchingRequests(f *testkit.FakeGitHub, match func(fakegithub.Request) bool) []fakegithub.Request {
	out := []fakegithub.Request{}
	for _, request := range f.Requests() {
		if match(request) {
			out = append(out, request)
		}
	}
	return out
}

func wi426CountRequests(f *testkit.FakeGitHub, match func(fakegithub.Request) bool) int {
	return len(wi426MatchingRequests(f, match))
}

func wi426QueryValue(query, name string) string {
	values, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}
	return values.Get(name)
}

func wi426StartChecking(t *testing.T, f *Fixture, branch, content string) (Segment, Check) {
	t.Helper()
	f.MustSync()
	head, base := f.CreateSegmentBranch(branch, map[string]string{"src/app.txt": content})
	check := f.ScriptRequiredCheck("unit", head, branch)
	submit := f.MustSubmit(train.SubmitRequest{
		Branch: branch,
		Head:   head,
		Base:   base,
		Tag:    branch,
	})
	f.MustSync()
	seg := f.RequireOpenSegment(submit.SegmentID)
	if seg.State != "checking" || seg.CheckPR == nil || *seg.CheckPR <= 0 {
		t.Fatalf("segment %d after starting checks = %+v, want checking with check_pr", submit.SegmentID, seg)
	}
	return Segment{
		ID:      submit.SegmentID,
		Branch:  branch,
		Head:    head,
		Base:    base,
		CheckPR: *seg.CheckPR,
		State:   seg.State,
	}, check
}

func wi426StackedBranch(t *testing.T, f *Fixture, branch, base string, files map[string]string) string {
	t.Helper()
	f.WaitIdle()
	clone := f.Repo.Path()
	if _, err := f.Repo.Git(clone, "checkout", "-q", "-B", branch, base); err != nil {
		t.Fatalf("creating branch %q from %q: %v", branch, base, err)
	}
	head := f.Repo.Commit(clone, files)
	f.Repo.Push(clone, branch)
	if got, ok := f.Repo.RemoteHead(branch); !ok || got != head {
		t.Fatalf("remote branch %q = %q, %v, want %q", branch, got, ok, head)
	}
	return head
}

func wi426AdvanceUntilDone(t *testing.T, f *Fixture, done <-chan error, step time.Duration) error {
	t.Helper()
	var result error
	finished := false
	f.Harness.WaitFor("tick with retries to finish", func() bool {
		select {
		case result = <-done:
			finished = true
			return true
		default:
			f.Clock().Advance(step)
			return false
		}
	})
	if !finished {
		t.Fatal("operation did not finish")
	}
	return result
}

func wi426WaitSignal(t *testing.T, f *Fixture, signal <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(f.Timeout()):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func wi426EventCount(events train.EventsPage, typ string) int {
	count := 0
	for _, event := range events.Events {
		if event.Type == typ {
			count++
		}
	}
	return count
}

func wi426RowCount(t *testing.T, f *Fixture, table string) int {
	t.Helper()
	var count int
	if err := f.SQLDB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
		t.Fatalf("counting %s rows: %v", table, err)
	}
	return count
}

type wi426ActionRow struct {
	ID     int64
	Kind   string
	Status string
	Result string
}

func wi426ActionRows(t *testing.T, f *Fixture) []wi426ActionRow {
	t.Helper()
	rows, err := f.SQLDB().Query("SELECT id, kind, status, COALESCE(result, '') FROM train_actions ORDER BY id ASC")
	if err != nil {
		t.Fatalf("querying train actions: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []wi426ActionRow
	for rows.Next() {
		var row wi426ActionRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Status, &row.Result); err != nil {
			t.Fatalf("scanning train action: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating train actions: %v", err)
	}
	return out
}

func wi426ActionsByKind(rows []wi426ActionRow, kind string) []wi426ActionRow {
	out := []wi426ActionRow{}
	for _, row := range rows {
		if row.Kind == kind {
			out = append(out, row)
		}
	}
	return out
}

func wi426PendingActions(rows []wi426ActionRow) []wi426ActionRow {
	out := []wi426ActionRow{}
	for _, row := range rows {
		if row.Status == "pending" {
			out = append(out, row)
		}
	}
	return out
}

func wi426TableDump(t *testing.T, f *Fixture, query string) string {
	t.Helper()
	rows, err := f.SQLDB().Query(query)
	if err != nil {
		t.Fatalf("querying %q: %v", query, err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("reading columns of %q: %v", query, err)
	}
	var out strings.Builder
	out.WriteString(strings.Join(columns, "|"))
	out.WriteByte('\n')
	for rows.Next() {
		values := make([]any, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatalf("scanning %q: %v", query, err)
		}
		for i, value := range values {
			if i > 0 {
				out.WriteByte('|')
			}
			wi426WriteValue(&out, value)
		}
		out.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating %q: %v", query, err)
	}
	return out.String()
}

func wi426WriteValue(out *strings.Builder, value any) {
	switch typed := value.(type) {
	case nil:
		out.WriteString("<nil>")
	case []byte:
		out.WriteString(strconv.Quote(string(typed)))
	case time.Time:
		out.WriteString(typed.UTC().Format(time.RFC3339Nano))
	case string:
		out.WriteString(strconv.Quote(typed))
	default:
		fmt.Fprintf(out, "%v", typed)
	}
}

func wi426StateFingerprint(t *testing.T, f *Fixture) string {
	t.Helper()
	queries := []string{
		"SELECT * FROM train_segments ORDER BY id",
		"SELECT * FROM train_targets ORDER BY repo, target",
		"SELECT * FROM train_events ORDER BY id",
		"SELECT * FROM train_actions ORDER BY id",
		"SELECT * FROM train_runs ORDER BY id",
		"SELECT * FROM train_check_runs ORDER BY id",
		"SELECT * FROM train_failures ORDER BY id",
	}
	var out strings.Builder
	for _, query := range queries {
		out.WriteString(query)
		out.WriteByte('\n')
		out.WriteString(wi426TableDump(t, f, query))
		out.WriteByte('\n')
	}
	return out.String()
}

func wi426TargetNextBase(t *testing.T, f *Fixture, target string) string {
	t.Helper()
	var nextBase string
	if err := f.SQLDB().QueryRow(
		"SELECT t.next_base FROM train_targets t JOIN projects p ON t.repo = 'project:' || p.id WHERE p.name = ? AND t.target = ?",
		f.Name, target,
	).Scan(&nextBase); err != nil {
		t.Fatalf("reading target next_base: %v", err)
	}
	return nextBase
}

// TestGitHubFaults5xxRetainsAndResumes checks repeated 5xx responses keep a
// checking segment intact and a later tick lands it.
func TestGitHubFaults5xxRetainsAndResumes(t *testing.T) {
	f := NewFixture(t,
		WithProject("example/faults5xx"),
		WithClockStart(wi426ClockStart),
	).Start()
	seg, check := wi426StartChecking(t, f, "train/main/seg1", "fault\n")
	f.CompleteCheck(check, "success")

	checkRunsPath := "/repos/" + f.Name + "/commits/" + seg.Head + "/check-runs"
	isCheckRun := func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == checkRunsPath
	}
	before := wi426CountRequests(f.GitHub(), isCheckRun)
	f.GitHub().Inject(fakegithub.Fault{
		Endpoint: "GET " + checkRunsPath,
		Status:   http.StatusServiceUnavailable,
		Body:     `{"message":"service unavailable"}`,
		Times:    3,
	})

	svc := f.Service()
	ctx := f.Context()
	done := make(chan error, 1)
	go func() { done <- svc.TickNow(ctx, f.Target) }()
	if err := wi426AdvanceUntilDone(t, f, done, 250*time.Millisecond); err != nil {
		t.Fatalf("TickNow during transient 5xx = %v, want nil", err)
	}
	if state := f.State(seg.ID); state != "checking" {
		t.Fatalf("segment state during 5xx = %q, want checking", state)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head during 5xx = %q, want %q", got, seg.Base)
	}
	status := f.MustStatus()
	open := f.RequireOpenSegment(seg.ID)
	if open.State != "checking" || open.Failure != nil {
		t.Fatalf("segment during 5xx = %+v, want checking without failure", open)
	}
	if len(status.Segments) != 1 {
		t.Fatalf("open segments during 5xx = %d, want 1", len(status.Segments))
	}
	events := f.MustEvents("0")
	if got := wi426EventCount(events, "segment_passed"); got != 0 {
		t.Fatalf("segment_passed events during 5xx = %d, want 0", got)
	}
	if got := wi426EventCount(events, "segment_failed"); got != 0 {
		t.Fatalf("segment_failed events during 5xx = %d, want 0", got)
	}
	requests := wi426MatchingRequests(f.GitHub(), isCheckRun)
	failed := requests[before:]
	if len(failed) != 3 {
		t.Fatalf("check-runs requests during 5xx = %d, want 3", len(failed))
	}
	for i, request := range failed {
		if request.Status != http.StatusServiceUnavailable {
			t.Fatalf("check-runs request %d status = %d, want 503", i+1, request.Status)
		}
	}

	f.Clock().Advance(10 * time.Second)
	if err := svc.TickNow(ctx, f.Target); err != nil {
		t.Fatalf("recovery TickNow: %v", err)
	}
	f.WaitIdle()
	f.RequireState(seg.ID, "landed")
	status = f.MustStatus()
	if status.TargetHead != seg.Head || status.NextBase != seg.Head {
		t.Fatalf("status after recovery = target_head %q next_base %q, want %q", status.TargetHead, status.NextBase, seg.Head)
	}
	allCheckRuns := wi426MatchingRequests(f.GitHub(), isCheckRun)
	if len(allCheckRuns) < before+4 {
		t.Fatalf("total check-runs requests = %d, want at least %d", len(allCheckRuns), before+4)
	}
	for i := 0; i < 3; i++ {
		if allCheckRuns[before+i].Status != http.StatusServiceUnavailable {
			t.Fatalf("check-runs request %d status = %d, want 503", i+1, allCheckRuns[before+i].Status)
		}
	}
	if got := allCheckRuns[before+3].Status; got != http.StatusOK && got != http.StatusNotModified {
		t.Fatalf("recovered check-runs request status = %d, want 200 or 304", got)
	}
	for i, request := range allCheckRuns[before+4:] {
		if request.Status != http.StatusOK && request.Status != http.StatusNotModified {
			t.Fatalf("post-recovery check-runs request %d status = %d, want 200 or 304", i+5, request.Status)
		}
	}
	landUpdates := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodPatch && req.Path == "/repos/"+f.Name+"/git/refs/heads/"+f.Target
	})
	if len(landUpdates) != 1 || landUpdates[0].Status != http.StatusOK {
		t.Fatalf("landing PATCH requests = %+v, want one 200", landUpdates)
	}
	events = f.MustEvents("0")
	if got := wi426EventCount(events, "segment_passed"); got != 1 {
		t.Fatalf("segment_passed events after recovery = %d, want 1", got)
	}
	if got := wi426EventCount(events, "segment_landed"); got != 1 {
		t.Fatalf("segment_landed events after recovery = %d, want 1", got)
	}
}

// TestGitHubFaultsAuthErrorRetainsAndResumes checks an auth failure maps to
// 502 auth-error *apperr.Error, preserves checking state, and resumes landing
// after credentials recover.
func TestGitHubFaultsAuthErrorRetainsAndResumes(t *testing.T) {
	const project = "example/faults-auth"
	f := NewFixture(t, WithProject(project), WithClockStart(wi426ClockStart)).Start()
	seg, check := wi426StartChecking(t, f, "train/main/seg1", "auth\n")
	f.CompleteCheck(check, "success")

	before := len(f.GitHub().Requests())
	f.GitHub().Fail(fakegithub.Fault{Kind: "auth", Path: "/repos/" + project})
	svc := f.Service()
	ctx := f.Context()
	err := svc.TickNow(ctx, f.Target)
	problem := wi426RequireError(t, err, http.StatusBadGateway, "auth-error")
	if !strings.Contains(problem.Detail, "Bad credentials") {
		t.Fatalf("auth error detail = %q, want Bad credentials", problem.Detail)
	}
	if len(problem.Headers) != 0 {
		t.Fatalf("auth error headers = %v, want none", problem.Headers)
	}
	requests := wi426RequestsSince(f.GitHub(), before)
	if len(requests) != 1 || requests[0].Method != http.MethodGet || requests[0].Status != http.StatusUnauthorized {
		t.Fatalf("requests during auth fault = %+v, want one GET 401", requests)
	}
	if state := f.State(seg.ID); state != "checking" {
		t.Fatalf("segment state during auth fault = %q, want checking", state)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head during auth fault = %q, want %q", got, seg.Base)
	}
	open := f.RequireOpenSegment(seg.ID)
	if open.State != "checking" || open.Failure != nil {
		t.Fatalf("segment during auth fault = %+v, want checking without failure", open)
	}
	events := f.MustEvents("0")
	for _, typ := range []string{"segment_passed", "segment_failed"} {
		if got := wi426EventCount(events, typ); got != 0 {
			t.Fatalf("%s events during auth fault = %d, want 0", typ, got)
		}
	}

	f.GitHub().Fail(fakegithub.Fault{})
	f.Clock().Advance(time.Second)
	if _, err := f.Sync(); err != nil {
		t.Fatalf("Sync after auth recovery: %v", err)
	}
	f.RequireState(seg.ID, "landed")
}

// TestGitHubFaultsPageFailureBoundedAndResumes checks a pagination loop fails
// after the bounded page count as a transient github-error, preserves checking
// state, and resumes landing once pagination recovers.
func TestGitHubFaultsPageFailureBoundedAndResumes(t *testing.T) {
	const project = "example/faults-page"
	f := NewFixture(t, WithProject(project), WithClockStart(wi426ClockStart)).Start()
	seg, check := wi426StartChecking(t, f, "train/main/seg1", "page\n")
	f.CompleteCheck(check, "success")

	before := len(f.GitHub().Requests())
	f.GitHub().AbnormalPaginationAfter = 1
	svc := f.Service()
	ctx := f.Context()
	if err := svc.TickNow(ctx, f.Target); err != nil {
		t.Fatalf("TickNow during page failure = %v, want transient nil", err)
	}
	checkRunsPath := "/repos/" + project + "/commits/" + seg.Head + "/check-runs"
	requests := wi426RequestsSince(f.GitHub(), before)
	checkRuns := 0
	for _, req := range requests {
		if req.Method == http.MethodGet && req.Path == checkRunsPath {
			checkRuns++
		}
	}
	if checkRuns != 50 {
		t.Fatalf("check-runs page requests = %d, want bounded 50: %+v", checkRuns, requests)
	}
	if state := f.State(seg.ID); state != "checking" {
		t.Fatalf("segment state during page failure = %q, want checking", state)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head during page failure = %q, want %q", got, seg.Base)
	}
	open := f.RequireOpenSegment(seg.ID)
	if open.State != "checking" || open.Failure != nil {
		t.Fatalf("segment during page failure = %+v, want checking without failure", open)
	}
	events := f.MustEvents("0")
	for _, typ := range []string{"segment_passed", "segment_failed"} {
		if got := wi426EventCount(events, typ); got != 0 {
			t.Fatalf("%s events during page failure = %d, want 0", typ, got)
		}
	}

	f.GitHub().AbnormalPaginationAfter = 0
	if _, err := f.Sync(); err != nil {
		t.Fatalf("Sync after pagination recovery: %v", err)
	}
	f.RequireState(seg.ID, "landed")
}

// TestGitHubFaultsPageFailureRetainsAndResumes checks FakeGitHub.Fail
// page-failure: a full check-runs page arms a 502 for the next request on the
// same path, including when the full page is a cached 304, while the checking
// segment keeps its state and later lands after the fault clears.
func TestGitHubFaultsPageFailureRetainsAndResumes(t *testing.T) {
	const project = "example/faults-page-failure"
	f := NewFixture(t, WithProject(project), WithClockStart(wi426ClockStart)).Start()
	f.MustSync()
	head, base := f.CreateSegmentBranch("train/main/seg1", map[string]string{"src/app.txt": "page-failure\n"})
	f.GitHub().SetChecks(project, head, fakegithub.CheckRun{
		ID: 7000, Name: "check-000", Status: "in_progress", CheckSuiteID: 7600,
	})
	submit := f.MustSubmit(train.SubmitRequest{
		Branch: "train/main/seg1",
		Head:   head,
		Base:   base,
		Tag:    "l1",
	})
	f.MustSync()
	segID := submit.SegmentID
	seg := f.RequireOpenSegment(segID)
	if seg.State != "checking" {
		t.Fatalf("segment after starting checks = %+v, want checking", seg)
	}

	checks := make([]fakegithub.CheckRun, 101)
	for i := range checks {
		check := fakegithub.CheckRun{
			ID:           int64(7100 + i),
			Name:         fmt.Sprintf("check-%03d", i),
			Status:       "completed",
			Conclusion:   "success",
			CheckSuiteID: 7600,
		}
		if i == len(checks)-1 {
			check.Status = "in_progress"
			check.Conclusion = ""
		}
		checks[i] = check
	}
	f.GitHub().SetChecks(project, head, checks...)
	checkRunsPath := "/repos/" + project + "/commits/" + head + "/check-runs"
	isCheckRun := func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == checkRunsPath
	}
	f.GitHub().Fail(fakegithub.Fault{Kind: "page-failure", Path: checkRunsPath})
	svc := f.Service()
	ctx := f.Context()

	// A fresh full page is answered 200, arms the fault and the next page gets
	// 502; the client's retry recovers the same request and the tick retains
	// the checking segment without events or target movement.
	before := len(f.GitHub().Requests())
	done := make(chan error, 1)
	go func() { done <- svc.TickNow(ctx, f.Target) }()
	if err := wi426AdvanceUntilDone(t, f, done, 250*time.Millisecond); err != nil {
		t.Fatalf("TickNow during fresh full-page failure = %v, want nil", err)
	}
	requests := wi426RequestsSince(f.GitHub(), before)
	statuses := wi426CheckRunStatuses(requests, isCheckRun)
	if len(statuses) != 3 || statuses[0] != http.StatusOK || statuses[1] != http.StatusBadGateway || statuses[2] != http.StatusOK {
		t.Fatalf("fresh full-page check-runs statuses = %v, want [200 502 200]; requests = %+v", statuses, requests)
	}
	wi426RequirePageTwo(t, requests, isCheckRun)
	if state := f.State(segID); state != "checking" {
		t.Fatalf("segment state during fresh page failure = %q, want checking", state)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head during fresh page failure = %q, want %q", got, seg.Base)
	}
	open := f.RequireOpenSegment(segID)
	if open.State != "checking" || open.Failure != nil {
		t.Fatalf("segment during fresh page failure = %+v, want checking without failure", open)
	}
	events := f.MustEvents("0")
	for _, typ := range []string{"segment_passed", "segment_failed"} {
		if got := wi426EventCount(events, typ); got != 0 {
			t.Fatalf("%s events during fresh page failure = %d, want 0", typ, got)
		}
	}

	// The cached full page answers 304 and arms the fault again; the next page
	// gets 502 and recovers from cache without disturbing the segment.
	before = len(f.GitHub().Requests())
	done = make(chan error, 1)
	go func() { done <- svc.TickNow(ctx, f.Target) }()
	if err := wi426AdvanceUntilDone(t, f, done, 250*time.Millisecond); err != nil {
		t.Fatalf("TickNow during cached 304 full-page failure = %v, want nil", err)
	}
	requests = wi426RequestsSince(f.GitHub(), before)
	statuses = wi426CheckRunStatuses(requests, isCheckRun)
	if len(statuses) != 3 || statuses[0] != http.StatusNotModified || statuses[1] != http.StatusBadGateway || statuses[2] != http.StatusNotModified {
		t.Fatalf("cached full-page check-runs statuses = %v, want [304 502 304]; requests = %+v", statuses, requests)
	}
	if state := f.State(segID); state != "checking" {
		t.Fatalf("segment state during cached 304 page failure = %q, want checking", state)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head during cached 304 page failure = %q, want %q", got, seg.Base)
	}

	for i := range checks {
		checks[i].Status = "completed"
		checks[i].Conclusion = "success"
	}
	f.GitHub().SetChecks(project, head, checks...)
	f.GitHub().Fail(fakegithub.Fault{})
	if _, err := f.Sync(); err != nil {
		t.Fatalf("Sync after page-failure recovery: %v", err)
	}
	f.RequireState(segID, "landed")
	if status := f.MustStatus(); status.TargetHead != head {
		t.Fatalf("target head after recovery = %q, want %q", status.TargetHead, head)
	}
}

func wi426CheckRunStatuses(requests []fakegithub.Request, match func(fakegithub.Request) bool) []int {
	statuses := make([]int, 0, len(requests))
	for _, request := range requests {
		if match(request) {
			statuses = append(statuses, request.Status)
		}
	}
	return statuses
}

func wi426RequirePageTwo(t *testing.T, requests []fakegithub.Request, match func(fakegithub.Request) bool) {
	t.Helper()
	for _, request := range requests {
		if match(request) && wi426QueryValue(request.Query, "page") == "2" {
			return
		}
	}
	t.Fatalf("no page 2 request in %+v", requests)
}

// TestGitHubFaults429RateLimitRecoversToFailure checks a 429 with rate-limit
// headers maps to 503 rate-limited, preserves state and resumes to failure
// evidence after advancing the clock.
func TestGitHubFaults429RateLimitRecoversToFailure(t *testing.T) {
	f := NewFixture(t,
		WithProject("example/faults429"),
		WithClockStart(wi426ClockStart),
	).Start()
	seg, check := wi426StartChecking(t, f, "train/main/seg1", "rate-limit\n")
	f.CompleteCheck(check, "failure")
	f.GitHub().SetJobLog(f.Name, check.JobID, "    --- FAIL: TestWidget (0.00s)\n")

	branchPath := "/repos/" + f.Name + "/git/ref/heads/" + f.Target
	isBranch := func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == branchPath
	}
	before := len(f.GitHub().Requests())
	f.GitHub().Inject(fakegithub.Fault{
		Endpoint: "GET " + branchPath,
		Status:   http.StatusTooManyRequests,
		Body:     `{"message":"slow down"}`,
		Headers: map[string]string{
			"Retry-After":           "7",
			"X-RateLimit-Limit":     "5000",
			"X-RateLimit-Remaining": "4000",
			"X-RateLimit-Reset":     "1770000000",
		},
		Times: 1,
	})

	_, err := f.Sync()
	problem := wi426RequireError(t, err, http.StatusServiceUnavailable, "rate-limited")
	if got := wi426HeaderValue(problem.Headers, "Retry-After"); got != "7" {
		t.Fatalf("rate-limited Retry-After header = %q, want 7", got)
	}
	if state := f.State(seg.ID); state != "checking" {
		t.Fatalf("segment state after 429 = %q, want checking", state)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head after 429 = %q, want %q", got, seg.Base)
	}
	status := f.MustStatus()
	open := f.RequireOpenSegment(seg.ID)
	if open.State != "checking" || open.Failure != nil {
		t.Fatalf("segment after 429 = %+v, want checking without failure", open)
	}
	if len(status.Segments) != 1 {
		t.Fatalf("open segments after 429 = %d, want 1", len(status.Segments))
	}
	events := f.MustEvents("0")
	if got := wi426EventCount(events, "segment_failed"); got != 0 {
		t.Fatalf("segment_failed events after 429 = %d, want 0", got)
	}
	newRequests := wi426RequestsSince(f.GitHub(), before)
	if len(newRequests) != 1 || !isBranch(newRequests[0]) || newRequests[0].Status != http.StatusTooManyRequests {
		t.Fatalf("requests during 429 = %+v, want one 429 BranchHead", newRequests)
	}

	// A second Sync must wait for the Retry-After window: no GitHub request is
	// sent after 6s, and the window opens at 7s.
	svc := f.Service()
	ctx := f.Context()
	waitersBefore := f.Clock().Waiters()
	type syncOutcome struct {
		resp train.SyncResponse
		err  error
	}
	syncDone := make(chan syncOutcome, 1)
	go func() {
		resp, syncErr := svc.Sync(ctx, train.SyncRequest{Target: f.Target})
		syncDone <- syncOutcome{resp: resp, err: syncErr}
	}()
	f.Harness.WaitFor("rate-limit retry window waiter", func() bool {
		return f.Clock().Waiters() > waitersBefore
	})
	if got := len(wi426RequestsSince(f.GitHub(), before)); got != 1 {
		t.Fatalf("requests before retry window = %d, want 1", got)
	}
	f.Clock().Advance(6 * time.Second)
	if got := len(wi426RequestsSince(f.GitHub(), before)); got != 1 {
		t.Fatalf("requests 6s into Retry-After window = %d, want 1", got)
	}
	f.Clock().Advance(time.Second)
	var outcome syncOutcome
	select {
	case outcome = <-syncDone:
	case <-time.After(f.Timeout()):
		t.Fatal("Sync did not resume after the Retry-After window")
	}
	if outcome.err != nil {
		t.Fatalf("Sync after rate limit reset: %v", outcome.err)
	}
	_, cursor, statusErr := svc.StatusWithCursor(ctx, train.StatusRequest{Target: f.Target})
	if statusErr != nil {
		t.Fatalf("StatusWithCursor after rate limit reset: %v", statusErr)
	}
	if cursor == 0 {
		t.Fatal("StatusWithCursor after rate limit reset cursor = 0, want non-zero")
	}
	f.WaitIdle()
	f.RequireState(seg.ID, "failed")
	status = f.MustStatus()
	open = f.RequireOpenSegment(seg.ID)
	if open.State != "failed" || open.Failure == nil {
		t.Fatalf("segment after recovery = %+v, want failed with evidence", open)
	}
	if len(open.Failure.Checks) != 1 {
		t.Fatalf("failure checks = %+v, want one check", open.Failure.Checks)
	}
	fc := open.Failure.Checks[0]
	if fc.Check != "unit" || fc.Source != "check_run" || fc.Conclusion == nil || *fc.Conclusion != "failure" {
		t.Fatalf("failure check = %+v, want unit check_run failure", fc)
	}
	if fc.Job == nil || *fc.Job != "unit" {
		t.Fatalf("failure job = %v, want unit", fc.Job)
	}
	if len(fc.Tests) != 1 || fc.Tests[0] != "TestWidget" {
		t.Fatalf("failure tests = %+v, want [TestWidget]", fc.Tests)
	}
	events = f.MustEvents("0")
	if got := wi426EventCount(events, "segment_failed"); got != 1 {
		t.Fatalf("segment_failed events after recovery = %d, want 1", got)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head after recovery = %q, want %q", got, seg.Base)
	}
	checkRunRequests := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == "/repos/"+f.Name+"/commits/"+seg.Head+"/check-runs"
	})
	if len(checkRunRequests) == 0 || checkRunRequests[len(checkRunRequests)-1].Status != http.StatusOK {
		t.Fatalf("recovered check-runs requests = %+v, want a 200", checkRunRequests)
	}
}

// TestGitHubFaultsTimeoutRetainsAndResumes checks a delayed segment check poll
// makes Sync time out, preserves state and resumes failure handling once.
func TestGitHubFaultsTimeoutRetainsAndResumes(t *testing.T) {
	f := NewFixture(t,
		WithProject("example/faults-timeout"),
		WithClockStart(wi426ClockStart),
	).Start()
	seg, check := wi426StartChecking(t, f, "train/main/seg1", "timeout\n")
	f.MustSync()
	if got := wi426RowCount(t, f, "train_runs"); got != 1 {
		t.Fatalf("runs rows after in-progress poll = %d, want 1", got)
	}
	if got := wi426RowCount(t, f, "train_check_runs"); got != 1 {
		t.Fatalf("check_runs rows after in-progress poll = %d, want 1", got)
	}
	f.CompleteCheck(check, "failure")
	f.GitHub().SetJobLog(f.Name, check.JobID, "    --- FAIL: TestWidget (0.00s)\n")

	checkRunsPath := "/repos/" + f.Name + "/commits/" + seg.Head + "/check-runs"
	isCheckRun := func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == checkRunsPath
	}
	beforeCheckRuns := wi426CountRequests(f.GitHub(), isCheckRun)

	entered := make(chan struct{})
	gate := make(chan struct{})
	var enterOnce, gateOnce sync.Once
	releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
	t.Cleanup(releaseGate)
	f.GitHub().KillOn("GET "+checkRunsPath, func() {
		enterOnce.Do(func() { close(entered) })
		<-gate
	})

	svc := f.Service()
	ctx := f.Context()
	type syncOutcome struct {
		resp train.SyncResponse
		err  error
	}
	syncDone := make(chan syncOutcome, 1)
	go func() {
		resp, err := svc.Sync(ctx, train.SyncRequest{Target: f.Target})
		syncDone <- syncOutcome{resp: resp, err: err}
	}()
	wi426WaitSignal(t, f, entered, "segment check polling request")
	f.Clock().Advance(30 * time.Second)
	var outcome syncOutcome
	select {
	case outcome = <-syncDone:
	case <-time.After(f.Timeout()):
		t.Fatal("Sync did not return after the reconciliation timeout")
	}
	problem := wi426RequireError(t, outcome.err, http.StatusGatewayTimeout, "timeout")
	if !strings.Contains(problem.Detail, "did not finish") {
		t.Fatalf("timeout detail = %q, want unfinished reconciliation", problem.Detail)
	}

	releaseGate()
	f.WaitIdle()
	f.RequireState(seg.ID, "failed")
	open := f.RequireOpenSegment(seg.ID)
	if open.State != "failed" || open.Failure == nil || len(open.Failure.Checks) != 1 {
		t.Fatalf("segment after timed out tick completed = %+v, want failed with one failure check", open)
	}
	fc := open.Failure.Checks[0]
	if fc.Check != "unit" || fc.Source != "check_run" || fc.Conclusion == nil || *fc.Conclusion != "failure" {
		t.Fatalf("failure check after timed out tick completed = %+v, want unit check_run failure", fc)
	}
	if fc.Job == nil || *fc.Job != "unit" {
		t.Fatalf("failure job after timed out tick completed = %v, want unit", fc.Job)
	}
	if len(fc.Tests) != 1 || fc.Tests[0] != "TestWidget" {
		t.Fatalf("failure tests after timed out tick completed = %+v, want [TestWidget]", fc.Tests)
	}
	if got := f.TargetHead(); got != seg.Base {
		t.Fatalf("target head after timed out tick completed = %q, want %q", got, seg.Base)
	}
	events := f.MustEvents("0")
	if got := wi426EventCount(events, "segment_failed"); got != 1 {
		t.Fatalf("segment_failed events after timed out tick completed = %d, want 1", got)
	}
	if got := wi426RowCount(t, f, "train_runs"); got != 1 {
		t.Fatalf("runs rows after timed out tick completed = %d, want 1", got)
	}
	if got := wi426RowCount(t, f, "train_check_runs"); got != 1 {
		t.Fatalf("check_runs rows after timed out tick completed = %d, want 1", got)
	}
	checkRunsRequests := wi426MatchingRequests(f.GitHub(), isCheckRun)
	if len(checkRunsRequests) != beforeCheckRuns+1 {
		t.Fatalf("check-runs requests after timed out tick completed = %d, want %d", len(checkRunsRequests), beforeCheckRuns+1)
	}
	lastStatus := checkRunsRequests[len(checkRunsRequests)-1].Status
	if lastStatus != http.StatusOK && lastStatus != http.StatusNotModified {
		t.Fatalf("timed-out check-runs request status = %d, want 200 or 304", lastStatus)
	}
}

// TestGitHubFaultsRequiredChecksRunnersAndRerun checks fake required checks,
// runner capacity and rerun results are read and applied without resending an
// unknown rerun.
func TestGitHubFaultsRequiredChecksRunnersAndRerun(t *testing.T) {
	const project = "example/faults-required"
	f := NewFixture(t,
		WithProject(project),
		WithClockStart(wi426ClockStart),
		WithTrainConfig(func(c *train.Config) {
			c.SelfHostedLabels = []string{"linux"}
		}),
	)
	f.Harness.Repo(project)
	f.GitHub().SetRunners(project, fakegithub.Runner{
		ID:     1,
		Name:   "linux-1",
		Status: "online",
		Busy:   false,
		Labels: []string{"self-hosted", "linux"},
	})
	f.Start()
	f.MustSync()

	runnerRequests := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == "/repos/"+project+"/actions/runners"
	})
	if len(runnerRequests) == 0 || runnerRequests[0].Status != http.StatusOK {
		t.Fatalf("runner requests = %+v, want at least one 200", runnerRequests)
	}
	status := f.MustStatus()
	linux, ok := status.Resources["linux"]
	if !ok || linux.Online == nil || *linux.Online != 1 || linux.Busy == nil || *linux.Busy != 0 || linux.Available == nil || *linux.Available != 1 {
		t.Fatalf("linux resources = %+v (present %v), want online 1 busy 0 available 1", linux, ok)
	}

	seg, check := wi426StartChecking(t, f, "train/main/seg1", "rerun\n")
	f.CompleteCheck(check, "failure")
	f.GitHub().SetJobLog(project, check.JobID, "    --- FAIL: TestWidget (0.00s)\n")
	f.GitHub().SetJobs(project, check.RunID, fakegithub.Job{
		ID:         check.JobID,
		RunID:      check.RunID,
		Name:       check.Name,
		Status:     "completed",
		Conclusion: "failure",
		Labels:     []string{"linux"},
		URL:        "https://example.test/jobs/" + strconv.FormatInt(check.JobID, 10),
	})
	f.MustSync()
	f.RequireState(seg.ID, "failed")
	status = f.MustStatus()
	open := f.RequireOpenSegment(seg.ID)
	if open.Failure == nil || len(open.Failure.Checks) != 1 {
		t.Fatalf("failure evidence = %+v, want one failed check", open.Failure)
	}
	fc := open.Failure.Checks[0]
	if fc.Check != "unit" || fc.Job == nil || *fc.Job != "unit" || len(fc.Tests) != 1 || fc.Tests[0] != "TestWidget" {
		t.Fatalf("failure check = %+v, want unit/unit/[TestWidget]", fc)
	}

	protected := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == "/repos/"+project+"/branches/main/protection"
	})
	seenProtectedOK := false
	for _, request := range protected {
		if request.Status == http.StatusOK || request.Status == http.StatusNotModified {
			seenProtectedOK = true
		}
	}
	if !seenProtectedOK {
		t.Fatalf("protection requests = %+v, want a 200 or 304", protected)
	}
	ruleset := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == "/repos/"+project+"/rules/branches/main"
	})
	if len(ruleset) == 0 {
		t.Fatal("no ruleset request recorded")
	}
	jobs := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == "/repos/"+project+"/actions/runs/"+strconv.FormatInt(check.RunID, 10)+"/jobs"
	})
	if len(jobs) == 0 || jobs[0].Status != http.StatusOK {
		t.Fatalf("job requests = %+v, want a 200", jobs)
	}
	unfiltered := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet &&
			req.Path == "/repos/"+project+"/commits/"+seg.Head+"/check-runs" &&
			wi426QueryValue(req.Query, "check_name") == "" &&
			wi426QueryValue(req.Query, "app_id") == "" &&
			wi426QueryValue(req.Query, "filter") == ""
	})
	if len(unfiltered) == 0 {
		t.Fatal("no unfiltered segment check-run request")
	}

	rerunPath := "/repos/" + project + "/actions/runs/" + strconv.FormatInt(check.RunID, 10) + "/rerun-failed-jobs"
	f.GitHub().Inject(fakegithub.Fault{
		Endpoint:      "POST " + rerunPath,
		Status:        http.StatusInternalServerError,
		Body:          `{"message":"response lost"}`,
		ApplyThenFail: true,
		Times:         1,
	})
	ctx := f.Context()
	svc := f.Service()
	resp, err := svc.Retry(ctx, train.RetryRequest{ID: seg.ID, RequestedBy: "ops"})
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if resp.State != "checking" {
		t.Fatalf("Retry state = %q, want checking", resp.State)
	}
	f.Harness.WaitFor("rerun action to finish", func() bool {
		f.Clock().Advance(250 * time.Millisecond)
		rows := wi426ActionsByKind(wi426ActionRows(t, f), "rerun_failed_jobs")
		return len(rows) == 1 && rows[0].Status == "done"
	})
	f.WaitIdle()
	if state := f.State(seg.ID); state != "checking" {
		t.Fatalf("segment state after retry = %q, want checking", state)
	}
	rerunRows := wi426ActionsByKind(wi426ActionRows(t, f), "rerun_failed_jobs")
	if len(rerunRows) != 1 || rerunRows[0].Status != "done" {
		t.Fatalf("rerun actions = %+v, want one done", rerunRows)
	}
	var result struct {
		RunID   int64 `json:"run_id"`
		Attempt int   `json:"attempt"`
	}
	if err := json.Unmarshal([]byte(rerunRows[0].Result), &result); err != nil {
		t.Fatalf("decoding rerun action result %q: %v", rerunRows[0].Result, err)
	}
	if result.RunID != check.RunID || result.Attempt != 2 {
		t.Fatalf("rerun action result = %+v, want run %d attempt 2", result, check.RunID)
	}
	rerunRequests := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodPost && req.Path == rerunPath
	})
	if len(rerunRequests) != 1 || rerunRequests[0].Status != http.StatusInternalServerError {
		t.Fatalf("rerun requests = %+v, want one 500", rerunRequests)
	}
	runReads := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodGet && req.Path == "/repos/"+project+"/actions/runs/"+strconv.FormatInt(check.RunID, 10)
	})
	if len(runReads) == 0 || runReads[len(runReads)-1].Status != http.StatusOK {
		t.Fatalf("run reads = %+v, want a 200", runReads)
	}
	readAfterRerun := false
	for _, read := range runReads {
		if read.Seq > rerunRequests[0].Seq {
			readAfterRerun = true
		}
	}
	if !readAfterRerun {
		t.Fatalf("rerun reconciliation did not read attempt from fake workflow run after POST seq %d", rerunRequests[0].Seq)
	}

	f.Clock().Advance(2 * time.Second)
	f.WaitIdle()
	rerunRequests = wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
		return req.Method == http.MethodPost && req.Path == rerunPath
	})
	if len(rerunRequests) != 1 {
		t.Fatalf("rerun requests after idle cycles = %d, want 1 (no resend)", len(rerunRequests))
	}
	if faults := f.GitHub().UnconsumedFaults(); len(faults) != 0 {
		t.Fatalf("unconsumed faults = %+v, want none", faults)
	}
}

// TestGitHubFaultsActionRetryBackoffWindows checks a transient rerun failure
// stays pending and retries only after the 1s then 2s backoff windows, then
// finishes once the rerun succeeds.
func TestGitHubFaultsActionRetryBackoffWindows(t *testing.T) {
	const project = "example/faults-action-backoff"
	f := NewFixture(t, WithProject(project), WithClockStart(wi426ClockStart)).Start()
	seg, check := wi426StartChecking(t, f, "train/main/seg1", "action-backoff\n")
	f.CompleteCheck(check, "failure")
	f.GitHub().SetJobLog(project, check.JobID, "    --- FAIL: TestWidget (0.00s)\n")
	f.GitHub().SetJobs(project, check.RunID, fakegithub.Job{
		ID:         check.JobID,
		RunID:      check.RunID,
		Name:       check.Name,
		Status:     "completed",
		Conclusion: "failure",
		URL:        "https://example.test/jobs/" + strconv.FormatInt(check.JobID, 10),
	})
	f.MustSync()
	f.RequireState(seg.ID, "failed")

	rerunPath := "/repos/" + project + "/actions/runs/" + strconv.FormatInt(check.RunID, 10) + "/rerun-failed-jobs"
	runPath := "/repos/" + project + "/actions/runs/" + strconv.FormatInt(check.RunID, 10)
	rerunPosts := func() int {
		return wi426CountRequests(f.GitHub(), func(req fakegithub.Request) bool {
			return req.Method == http.MethodPost && req.Path == rerunPath
		})
	}
	runReads := func() int {
		return wi426CountRequests(f.GitHub(), func(req fakegithub.Request) bool {
			return req.Method == http.MethodGet && req.Path == runPath
		})
	}
	f.GitHub().Inject(fakegithub.Fault{
		Endpoint: "POST " + rerunPath,
		Status:   http.StatusUnprocessableEntity,
		Body:     `{"message":"temporary rerun failure"}`,
		Times:    2,
	})
	svc := f.Service()
	ctx := f.Context()
	resp, err := svc.Retry(ctx, train.RetryRequest{ID: seg.ID, RequestedBy: "ops"})
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if resp.State != "checking" {
		t.Fatalf("Retry state = %q, want checking", resp.State)
	}
	f.Harness.WaitFor("first rerun POST failure", func() bool {
		return rerunPosts() == 1
	})
	f.WaitIdle()
	if rows := wi426PendingActions(wi426ActionRows(t, f)); len(rows) != 1 {
		t.Fatalf("pending actions after transient rerun failure = %+v, want one", rows)
	}
	firstReads := runReads()

	f.Clock().Advance(500 * time.Millisecond)
	f.WaitIdle()
	if rerunPosts() != 1 || runReads() != firstReads {
		t.Fatalf("work before 1s backoff: posts %d reads %d (was %d), want no retry", rerunPosts(), runReads(), firstReads)
	}
	f.Clock().Advance(500 * time.Millisecond)
	f.Harness.WaitFor("second rerun POST after 1s backoff", func() bool {
		return rerunPosts() == 2
	})
	f.WaitIdle()
	if rows := wi426PendingActions(wi426ActionRows(t, f)); len(rows) != 1 {
		t.Fatalf("pending actions after 1s backoff failure = %+v, want one", rows)
	}
	secondReads := runReads()

	f.Clock().Advance(1500 * time.Millisecond)
	f.WaitIdle()
	if rerunPosts() != 2 || runReads() != secondReads {
		t.Fatalf("work before 2s backoff: posts %d reads %d (was %d), want no retry", rerunPosts(), runReads(), secondReads)
	}
	f.Clock().Advance(500 * time.Millisecond)
	f.Harness.WaitFor("third rerun POST after 2s backoff", func() bool {
		return rerunPosts() == 3
	})
	f.WaitIdle()
	rows := wi426ActionRows(t, f)
	if pending := wi426PendingActions(rows); len(pending) != 0 {
		t.Fatalf("pending actions after rerun success = %+v, want none", pending)
	}
	rerunRows := wi426ActionsByKind(rows, "rerun_failed_jobs")
	if len(rerunRows) != 1 || rerunRows[0].Status != "done" {
		t.Fatalf("rerun actions after backoff retries = %+v, want one done", rerunRows)
	}
	var result struct {
		RunID   int64 `json:"run_id"`
		Attempt int   `json:"attempt"`
	}
	if err := json.Unmarshal([]byte(rerunRows[0].Result), &result); err != nil {
		t.Fatalf("decoding rerun action result %q: %v", rerunRows[0].Result, err)
	}
	if result.RunID != check.RunID || result.Attempt != 2 {
		t.Fatalf("rerun action result = %+v, want run %d attempt 2", result, check.RunID)
	}
	if got := f.State(seg.ID); got != "checking" {
		t.Fatalf("segment state after backoff retries = %q, want checking", got)
	}
}

// TestGitHubUnreachableMatrix checks each operation's accept or reject outcome
// while GitHub faults every request and the recovery of pending actions.
func TestGitHubUnreachableMatrix(t *testing.T) {
	const project = "example/unreachable"
	f := NewFixture(t,
		WithProject(project),
		WithClockStart(wi426ClockStart),
		WithTrainConfig(func(c *train.Config) {
			c.AllowedTargets = []string{"main", "integ/*"}
		}),
	).Start()
	f.MustSync()
	base := f.TargetHead()
	branches := []string{"train/main/seg1", "train/main/seg2", "train/main/seg3"}
	heads := make([]string, len(branches))
	checks := make([]Check, len(branches))
	segIDs := make([]int64, len(branches))
	parentBase := base
	for i, branch := range branches {
		head := wi426StackedBranch(t, f, branch, parentBase, map[string]string{"src/seg.txt": branch + "\n"})
		heads[i] = head
		checks[i] = f.ScriptRequiredCheck("unit", head, branch)
		resp := f.MustSubmit(train.SubmitRequest{
			Target: "main",
			Branch: branch,
			Head:   head,
			Base:   parentBase,
			Tag:    branch,
		})
		segIDs[i] = resp.SegmentID
		parentBase = head
	}
	f.MustSync()
	started := f.MustStatus()
	if len(started.Segments) != len(branches) {
		t.Fatalf("open segments after starting checks = %d, want %d", len(started.Segments), len(branches))
	}
	prByID := map[int64]int{}
	for _, segment := range started.Segments {
		if segment.CheckPR == nil || *segment.CheckPR <= 0 {
			t.Fatalf("segment %d has no check_pr", segment.SegmentID)
		}
		prByID[segment.SegmentID] = *segment.CheckPR
	}
	for i := 0; i < 2; i++ {
		f.CompleteCheck(checks[i], "failure")
	}
	f.GitHub().SetJobLog(project, checks[0].JobID, "    --- FAIL: TestOne (0.00s)\n")
	f.GitHub().SetJobLog(project, checks[1].JobID, "    --- FAIL: TestTwo (0.00s)\n")
	f.MustSync()
	f.RequireState(segIDs[0], "failed")
	f.RequireState(segIDs[1], "failed")
	f.RequireState(segIDs[2], "checking")

	head4 := wi426StackedBranch(t, f, "train/main/seg4", heads[2], map[string]string{"src/seg.txt": "train/main/seg4\n"})

	ctx := f.Context()
	svc := f.Service()
	beforeStatus := f.MustStatus()
	beforeEvents, err := f.Events("0")
	if err != nil {
		t.Fatalf("Events before outage: %v", err)
	}
	beforeReport, err := svc.Report(ctx, train.ReportRequest{Target: "main", Limit: "10"})
	if err != nil {
		t.Fatalf("Report before outage: %v", err)
	}
	beforeConfig := f.MustConfig()
	outageStart := len(f.GitHub().Requests())
	f.GitHub().Inject(fakegithub.Fault{
		Status:        http.StatusUnprocessableEntity,
		Body:          `{"message":"GitHub is unreachable"}`,
		ApplyThenFail: true,
		Times:         6,
	})

	t.Run("train.status reads SQLite snapshot", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		got, err := svc.Status(ctx, train.StatusRequest{Target: "main"})
		if err != nil {
			t.Fatalf("Status during outage: %v", err)
		}
		if !reflect.DeepEqual(got, beforeStatus) {
			t.Fatalf("status during outage = %+v, want %+v", got, beforeStatus)
		}
		if len(f.GitHub().Requests()) != reqBefore {
			t.Fatal("Status during outage called GitHub")
		}
	})

	t.Run("train event read uses SQLite snapshot", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		since := int64(0)
		got, err := svc.ReadEvents(ctx, train.EventsQuery{Target: "main", Since: &since, Limit: 1000})
		if err != nil {
			t.Fatalf("ReadEvents during outage: %v", err)
		}
		if !reflect.DeepEqual(got, beforeEvents) {
			t.Fatalf("events during outage = %+v, want %+v", got, beforeEvents)
		}
		if len(f.GitHub().Requests()) != reqBefore {
			t.Fatal("ReadEvents during outage called GitHub")
		}
	})

	t.Run("train.report reads SQLite snapshot", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		got, err := svc.Report(ctx, train.ReportRequest{Target: "main", Limit: "10"})
		if err != nil {
			t.Fatalf("Report during outage: %v", err)
		}
		if !reflect.DeepEqual(got, beforeReport) {
			t.Fatalf("report during outage = %+v, want %+v", got, beforeReport)
		}
		if len(f.GitHub().Requests()) != reqBefore {
			t.Fatal("Report during outage called GitHub")
		}
	})

	t.Run("train.config reads SQLite snapshot", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		got, err := svc.Config(ctx)
		if err != nil {
			t.Fatalf("Config during outage: %v", err)
		}
		if !reflect.DeepEqual(got, beforeConfig) {
			t.Fatalf("config during outage = %+v, want %+v", got, beforeConfig)
		}
		if len(f.GitHub().Requests()) != reqBefore {
			t.Fatal("Config during outage called GitHub")
		}
	})

	t.Run("train.status for unregistered target rejected with github-error 502", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		fingerprint := wi426StateFingerprint(t, f)
		_, err := svc.Status(ctx, train.StatusRequest{Target: "integ/slow"})
		problem := wi426RequireError(t, err, http.StatusBadGateway, "github-error")
		if !strings.Contains(problem.Detail, "unreachable") {
			t.Fatalf("error detail = %q, want GitHub unreachable detail", problem.Detail)
		}
		reqs := wi426RequestsSince(f.GitHub(), reqBefore)
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Status != http.StatusUnprocessableEntity {
			t.Fatalf("requests for unregistered status = %+v, want one GET 422", reqs)
		}
		if got := wi426StateFingerprint(t, f); got != fingerprint {
			t.Fatalf("unregistered status changed state:\n%s\nwant:\n%s", got, fingerprint)
		}
		var ghostTargets int
		if err := f.SQLDB().QueryRow("SELECT COUNT(*) FROM train_targets WHERE repo = ? AND target = ?", project, "integ/slow").Scan(&ghostTargets); err != nil {
			t.Fatalf("counting integ/slow targets: %v", err)
		}
		if ghostTargets != 0 {
			t.Fatalf("ghost integ/slow target rows after rejected registration = %d, want 0", ghostTargets)
		}
	})

	t.Run("train.submit rejected with github-error 502 and no state change", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		fingerprint := wi426StateFingerprint(t, f)
		_, err := svc.Submit(ctx, train.SubmitRequest{
			Target:      "main",
			Branch:      "train/main/seg4",
			Head:        head4,
			Base:        heads[2],
			RequestedBy: "dev",
		})
		wi426RequireError(t, err, http.StatusBadGateway, "github-error")
		reqs := wi426RequestsSince(f.GitHub(), reqBefore)
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Status != http.StatusUnprocessableEntity {
			t.Fatalf("requests for submit = %+v, want one GET 422", reqs)
		}
		if got := wi426StateFingerprint(t, f); got != fingerprint {
			t.Fatalf("rejected submit changed state:\n%s\nwant:\n%s", got, fingerprint)
		}
	})

	t.Run("train.sync rejected with github-error 502 and no state change", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		fingerprint := wi426StateFingerprint(t, f)
		_, err := svc.Sync(ctx, train.SyncRequest{Target: "main"})
		wi426RequireError(t, err, http.StatusBadGateway, "github-error")
		reqs := wi426RequestsSince(f.GitHub(), reqBefore)
		if len(reqs) != 1 || reqs[0].Method != http.MethodGet || reqs[0].Status != http.StatusUnprocessableEntity {
			t.Fatalf("requests for sync = %+v, want one GET 422", reqs)
		}
		if got := wi426StateFingerprint(t, f); got != fingerprint {
			t.Fatalf("rejected sync changed state:\n%s\nwant:\n%s", got, fingerprint)
		}
	})

	t.Run("train.pause advances locally without GitHub", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		resp, err := svc.Pause(ctx, train.PauseRequest{Target: "main", Reason: "maintenance", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Pause during outage: %v", err)
		}
		if resp.State != "paused" || resp.Reason != "maintenance" {
			t.Fatalf("Pause response = %+v, want paused maintenance", resp)
		}
		if len(f.GitHub().Requests()) != reqBefore {
			t.Fatal("Pause during outage called GitHub")
		}
		got := f.MustStatus()
		if !got.Paused.Paused || got.Paused.Reason != "maintenance" {
			t.Fatalf("status paused = %+v, want maintenance", got.Paused)
		}
	})

	t.Run("train.resume advances locally without GitHub", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		resp, err := svc.Resume(ctx, train.ResumeRequest{Target: "main", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Resume during outage: %v", err)
		}
		if resp.State != "running" {
			t.Fatalf("Resume response state = %q, want running", resp.State)
		}
		if len(f.GitHub().Requests()) != reqBefore {
			t.Fatal("Resume during outage called GitHub")
		}
		got := f.MustStatus()
		if got.Paused.Paused {
			t.Fatalf("status paused = %+v, want not paused", got.Paused)
		}
	})

	t.Run("train.accept advances locally without GitHub", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		resp, err := svc.Accept(ctx, train.AcceptRequest{ID: segIDs[0], Reason: "known failure", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Accept during outage: %v", err)
		}
		if resp.State != "passed" {
			t.Fatalf("Accept response state = %q, want passed", resp.State)
		}
		if len(f.GitHub().Requests()) != reqBefore {
			t.Fatal("Accept during outage called GitHub")
		}
		if got := f.State(segIDs[0]); got != "passed" {
			t.Fatalf("segment state after accept = %q, want passed", got)
		}
	})

	t.Run("train.retry advances locally and leaves pending action", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		resp, err := svc.Retry(ctx, train.RetryRequest{ID: segIDs[1], RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Retry during outage: %v", err)
		}
		if resp.State != "checking" {
			t.Fatalf("Retry response state = %q, want checking", resp.State)
		}
		f.WaitIdle()
		reqs := wi426RequestsSince(f.GitHub(), reqBefore)
		if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].Status != http.StatusUnprocessableEntity {
			t.Fatalf("requests for retry = %+v, want one POST 422", reqs)
		}
		wantPath := "/repos/" + project + "/actions/runs/" + strconv.FormatInt(checks[1].RunID, 10) + "/rerun-failed-jobs"
		if reqs[0].Path != wantPath {
			t.Fatalf("retry request path = %q, want %q", reqs[0].Path, wantPath)
		}
		pending := wi426PendingActions(wi426ActionRows(t, f))
		if len(pending) != 1 || pending[0].Kind != "rerun_failed_jobs" {
			t.Fatalf("pending actions after retry = %+v, want one rerun_failed_jobs", pending)
		}
		if got := f.State(segIDs[1]); got != "checking" {
			t.Fatalf("segment state after retry = %q, want checking", got)
		}
	})

	t.Run("train.cancel advances locally and leaves pending actions", func(t *testing.T) {
		reqBefore := len(f.GitHub().Requests())
		resp, err := svc.Cancel(ctx, train.CancelRequest{ID: segIDs[2], Reason: "obsolete", RequestedBy: "ops"})
		if err != nil {
			t.Fatalf("Cancel during outage: %v", err)
		}
		if len(resp.VoidedSegments) != 1 || resp.VoidedSegments[0] != segIDs[2] {
			t.Fatalf("Cancel voided segments = %v, want [%d]", resp.VoidedSegments, segIDs[2])
		}
		if resp.NextBase != heads[1] {
			t.Fatalf("Cancel next_base = %q, want %q", resp.NextBase, heads[1])
		}
		f.WaitIdle()
		reqs := wi426RequestsSince(f.GitHub(), reqBefore)
		if len(reqs) != 2 {
			t.Fatalf("requests for cancel = %+v, want two", reqs)
		}
		wantPaths := map[string]string{
			http.MethodPatch: "/repos/" + project + "/pulls/" + strconv.Itoa(prByID[segIDs[2]]),
			http.MethodPost:  "/repos/" + project + "/actions/runs/" + strconv.FormatInt(checks[2].RunID, 10) + "/cancel",
		}
		for _, req := range reqs {
			if req.Status != http.StatusUnprocessableEntity {
				t.Fatalf("cancel request = %s %s status %d, want 422", req.Method, req.Path, req.Status)
			}
			if wantPaths[req.Method] != req.Path {
				t.Fatalf("cancel request = %s %s, want %s %s", req.Method, req.Path, req.Method, wantPaths[req.Method])
			}
		}
		pending := wi426PendingActions(wi426ActionRows(t, f))
		if len(pending) != 3 {
			t.Fatalf("pending actions after cancel = %+v, want three", pending)
		}
		counts := map[string]int{}
		for _, row := range pending {
			counts[row.Kind]++
		}
		for _, kind := range []string{"rerun_failed_jobs", "close_check_request", "cancel_run"} {
			if counts[kind] != 1 {
				t.Fatalf("pending action kinds = %v, want one %s", counts, kind)
			}
		}
		if got := f.State(segIDs[2]); got != "voided" {
			t.Fatalf("segment state after cancel = %q, want voided", got)
		}
		if got := wi426TargetNextBase(t, f, "main"); got != heads[1] {
			t.Fatalf("target next_base after cancel = %q, want %q", got, heads[1])
		}
	})

	outageRequests := wi426RequestsSince(f.GitHub(), outageStart)
	if len(outageRequests) != 6 {
		t.Fatalf("outage requests = %d, want 6: %+v", len(outageRequests), outageRequests)
	}
	for _, req := range outageRequests {
		if req.Status != http.StatusUnprocessableEntity {
			t.Fatalf("outage request %s %s status = %d, want 422", req.Method, req.Path, req.Status)
		}
	}
	if faults := f.GitHub().UnconsumedFaults(); len(faults) != 0 {
		t.Fatalf("unconsumed faults at recovery boundary = %+v, want none", faults)
	}

	t.Run("recovery reconciles pending actions without duplicate rerun", func(t *testing.T) {
		f.Clock().Advance(2 * time.Second)
		f.WaitIdle()
		rows := wi426ActionRows(t, f)
		if pending := wi426PendingActions(rows); len(pending) != 0 {
			t.Fatalf("pending actions after recovery = %+v, want none", pending)
		}
		for _, row := range rows {
			if row.Status != "done" {
				t.Fatalf("action %d kind %s status = %q, want done", row.ID, row.Kind, row.Status)
			}
		}
		rerunRows := wi426ActionsByKind(rows, "rerun_failed_jobs")
		if len(rerunRows) != 1 || rerunRows[0].Status != "done" {
			t.Fatalf("rerun actions = %+v, want one done", rerunRows)
		}
		var result struct {
			RunID   int64 `json:"run_id"`
			Attempt int   `json:"attempt"`
		}
		if err := json.Unmarshal([]byte(rerunRows[0].Result), &result); err != nil {
			t.Fatalf("decoding rerun action result %q: %v", rerunRows[0].Result, err)
		}
		if result.RunID != checks[1].RunID || result.Attempt != 2 {
			t.Fatalf("rerun action result = %+v, want run %d attempt 2", result, checks[1].RunID)
		}

		rerunPath := "/repos/" + project + "/actions/runs/" + strconv.FormatInt(checks[1].RunID, 10) + "/rerun-failed-jobs"
		rerunReqs := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
			return req.Method == http.MethodPost && req.Path == rerunPath
		})
		if len(rerunReqs) != 1 || rerunReqs[0].Status != http.StatusUnprocessableEntity {
			t.Fatalf("rerun requests = %+v, want one 422 with no resend", rerunReqs)
		}
		closePath := "/repos/" + project + "/pulls/" + strconv.Itoa(prByID[segIDs[2]])
		closeReqs := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
			return req.Method == http.MethodPatch && req.Path == closePath
		})
		if len(closeReqs) != 2 || closeReqs[0].Status != http.StatusUnprocessableEntity || closeReqs[1].Status != http.StatusOK {
			t.Fatalf("close check request calls = %+v, want [422 200]", closeReqs)
		}
		cancelPath := "/repos/" + project + "/actions/runs/" + strconv.FormatInt(checks[2].RunID, 10) + "/cancel"
		cancelReqs := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
			return req.Method == http.MethodPost && req.Path == cancelPath
		})
		if len(cancelReqs) != 2 || cancelReqs[0].Status != http.StatusUnprocessableEntity || cancelReqs[1].Status != http.StatusConflict {
			t.Fatalf("cancel run calls = %+v, want [422 409]", cancelReqs)
		}
		runReads := wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
			return req.Method == http.MethodGet && req.Path == "/repos/"+project+"/actions/runs/"+strconv.FormatInt(checks[1].RunID, 10)
		})
		if len(runReads) == 0 || runReads[len(runReads)-1].Status != http.StatusOK {
			t.Fatalf("rerun reconciliation run reads = %+v, want a 200", runReads)
		}

		f.Clock().Advance(2 * time.Second)
		f.WaitIdle()
		rerunReqs = wi426MatchingRequests(f.GitHub(), func(req fakegithub.Request) bool {
			return req.Method == http.MethodPost && req.Path == rerunPath
		})
		if len(rerunReqs) != 1 {
			t.Fatalf("rerun requests after extra idle cycle = %d, want 1", len(rerunReqs))
		}
		if got := f.State(segIDs[0]); got != "passed" {
			t.Fatalf("segment 1 state after recovery = %q, want passed", got)
		}
		if got := f.State(segIDs[1]); got != "checking" {
			t.Fatalf("segment 2 state after recovery = %q, want checking", got)
		}
		if got := f.State(segIDs[2]); got != "voided" {
			t.Fatalf("segment 3 state after recovery = %q, want voided", got)
		}
		if got := wi426TargetNextBase(t, f, "main"); got != heads[1] {
			t.Fatalf("target next_base after recovery = %q, want %q", got, heads[1])
		}
	})
}

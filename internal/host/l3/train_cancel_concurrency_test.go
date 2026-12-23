package l3

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/apperr"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
	"github.com/wangzw/devflow/internal/testkit/sandbox"
	"github.com/wangzw/devflow/internal/train"
)

const (
	wi435Project = "acme/train"
	wi435Target  = "main"
)

func wi435Start(t *testing.T, opts ...trainFixtureOption) *trainFixture {
	t.Helper()
	options := []trainFixtureOption{
		withTrainWritable(wi435Project),
		withTrainFixtureTimeout(30 * time.Second),
	}
	options = append(options, opts...)
	f := newTrainFixture(t, options...)
	f.Start()
	f.Register(wi435Project, wi435Target)
	return f
}

func wi435Path(path string) string {
	return trainFixtureProjectPath(path, wi435Project)
}

func wi435Do(t *testing.T, f *trainFixture, method, path string, body any) trainFixtureResponse {
	t.Helper()
	return f.Request(method, wi435Path(path), nil, body)
}

func wi435Sync(t *testing.T, f *trainFixture) train.SyncResponse {
	t.Helper()
	return f.SyncTrain(wi435Project, wi435Target)
}

func wi435Status(t *testing.T, f *trainFixture) train.StatusResponse {
	t.Helper()
	return f.Status(wi435Project, wi435Target)
}

func wi435Events(t *testing.T, f *trainFixture, since int64, limit int) train.EventsPage {
	t.Helper()
	return f.Events(wi435Project, wi435Target, since, limit)
}

func wi435EventsOfType(events []train.Event, typ string) []train.Event {
	out := make([]train.Event, 0)
	for _, event := range events {
		if event.Type == typ {
			out = append(out, event)
		}
	}
	return out
}

func wi435FindSegment(t *testing.T, status train.StatusResponse, id int64) train.SegmentStatus {
	t.Helper()
	for _, segment := range status.Segments {
		if segment.SegmentID == id {
			return segment
		}
	}
	t.Fatalf("segment %d not present in open segments %+v", id, status.Segments)
	return train.SegmentStatus{}
}

type wi435SubmitBody struct {
	Target      string `json:"target"`
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	Base        string `json:"base"`
	Tag         string `json:"tag,omitempty"`
	RequestedBy string `json:"requested_by"`
	Mode        string `json:"mode,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func wi435SubmitBodyFor(branch, head, base, tag, requestedBy string) wi435SubmitBody {
	return wi435SubmitBody{
		Target:      wi435Target,
		Branch:      branch,
		Head:        head,
		Base:        base,
		Tag:         tag,
		RequestedBy: requestedBy,
	}
}

func wi435Submit(t *testing.T, f *trainFixture, body wi435SubmitBody) train.SubmitResponse {
	t.Helper()
	res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", body)
	if res.Status != http.StatusOK {
		t.Fatalf("submit %s status = %d body=%s, want 200", body.Branch, res.Status, res.Body)
	}
	var response train.SubmitResponse
	res.DecodeJSON(t, &response)
	return response
}

func wi435RequireProblem(t *testing.T, res trainFixtureResponse, wantCode apperr.Code) map[string]any {
	t.Helper()
	wantStatus := apperr.Status(wantCode)
	if res.Status != wantStatus {
		t.Fatalf("problem status = %d body=%s, want %d for code %s", res.Status, res.Body, wantStatus, wantCode)
	}
	if !apperr.IsProblemMediaType(res.Header.Get("Content-Type")) {
		t.Fatalf("problem Content-Type = %q, want %s; body=%s", res.Header.Get("Content-Type"), apperr.MediaType, res.Body)
	}
	doc, ok := apperr.DecodeDocument(res.Body)
	if !ok {
		t.Fatalf("decoding problem body %q: not a problem document", res.Body)
	}
	if !apperr.InNamespace(doc.Type) {
		t.Fatalf("problem type = %q, want urn:devflow namespace; body=%s", doc.Type, res.Body)
	}
	code, known := apperr.FromType(doc.Type)
	if !known || code != wantCode {
		t.Fatalf("problem type = %q (code %q known=%t), want code %s; body=%s", doc.Type, code, known, wantCode, res.Body)
	}
	if doc.Status != res.Status {
		t.Fatalf("problem status member = %d, HTTP status = %d; body=%s", doc.Status, res.Status, res.Body)
	}
	var raw map[string]any
	if err := json.Unmarshal(res.Body, &raw); err != nil {
		t.Fatalf("decoding problem body %q: %v", res.Body, err)
	}
	return raw
}

func wi435DocString(t *testing.T, doc map[string]any, key string) string {
	t.Helper()
	value, ok := doc[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, doc)
	}
	text, ok := value.(string)
	if !ok {
		t.Fatalf("field %q = %#v, want string", key, value)
	}
	return text
}

func wi435DocInt64(t *testing.T, doc map[string]any, key string) int64 {
	t.Helper()
	value, ok := doc[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, doc)
	}
	number, ok := value.(float64)
	if !ok {
		t.Fatalf("field %q = %#v, want number", key, value)
	}
	return int64(number)
}

func wi435DocStringList(t *testing.T, doc map[string]any, key string) []string {
	t.Helper()
	value, ok := doc[key]
	if !ok {
		t.Fatalf("field %q missing in %v", key, doc)
	}
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("field %q = %#v, want array", key, value)
	}
	out := make([]string, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("%s[%d] = %#v, want string", key, i, item)
		}
		out[i] = text
	}
	return out
}

func wi435RequireSegmentState(t *testing.T, f *trainFixture, id int64, want string) {
	t.Helper()
	var state string
	if err := f.DB().QueryRow(`SELECT state FROM train_segments WHERE id = ?`, id).Scan(&state); err != nil {
		t.Fatalf("reading state of segment %d: %v", id, err)
	}
	if state != want {
		t.Fatalf("segment %d state = %q, want %q", id, state, want)
	}
}

func wi435RequestCount(f *trainFixture, method, path string) int {
	count := 0
	for _, request := range f.GitHub().Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}

func wi435FakePullStates(f *trainFixture) map[int]string {
	pulls := f.GitHub().PullRequests(wi435Project)
	states := make(map[int]string, len(pulls))
	for _, pull := range pulls {
		states[pull.Number] = pull.State
	}
	return states
}

func wi435PullCloseRequested(f *trainFixture, number int) bool {
	path := fmt.Sprintf("/repos/%s/pulls/%d", wi435Project, number)
	for _, request := range f.GitHub().Requests() {
		if request.Method != http.MethodPatch || request.Path != path {
			continue
		}
		var payload struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(request.Body, &payload); err != nil {
			continue
		}
		if payload.State == "closed" {
			return true
		}
	}
	return false
}

func wi435PullHeads(t *testing.T, f *trainFixture) []string {
	t.Helper()
	path := fmt.Sprintf("/repos/%s/pulls", wi435Project)
	out := make([]string, 0)
	for _, request := range f.GitHub().Requests() {
		if request.Method != http.MethodPost || request.Path != path {
			continue
		}
		var body struct {
			Head string `json:"head"`
		}
		if err := json.Unmarshal(request.Body, &body); err != nil {
			t.Fatalf("decoding pull request body %q: %v", request.Body, err)
		}
		out = append(out, body.Head)
	}
	return out
}

func wi435CountString(values []string, want string) int {
	count := 0
	for _, value := range values {
		if value == want {
			count++
		}
	}
	return count
}

type wi435RunInfo struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

func wi435FakeRunInfo(t *testing.T, f *trainFixture, runID int64) wi435RunInfo {
	t.Helper()
	path := fmt.Sprintf("/repos/%s/actions/runs/%d", wi435Project, runID)
	res := trainFixtureGitHubRequest(t, f, http.MethodGet, path, nil)
	if res.Status != http.StatusOK {
		t.Fatalf("fake run %d = %d body=%s, want 200", runID, res.Status, res.Body)
	}
	var info wi435RunInfo
	res.DecodeJSON(t, &info)
	return info
}

func wi435ActionStatusCounts(t *testing.T, f *trainFixture) map[string]int {
	t.Helper()
	rows, err := f.DB().Query(`SELECT kind, status FROM train_actions ORDER BY id`)
	if err != nil {
		t.Fatalf("querying train actions: %v", err)
	}
	defer func() { _ = rows.Close() }()
	counts := make(map[string]int)
	for rows.Next() {
		var kind, status string
		if err := rows.Scan(&kind, &status); err != nil {
			t.Fatalf("scanning action: %v", err)
		}
		counts[kind+":"+status]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterating actions: %v", err)
	}
	return counts
}

type wi435Session struct {
	t    *testing.T
	repo *sandbox.Repo
	dir  string
}

func wi435NewSession(t *testing.T, f *trainFixture, name string) *wi435Session {
	t.Helper()
	repo := f.Repo(wi435Project)
	return &wi435Session{t: t, repo: repo, dir: repo.Clone(name)}
}

func (s *wi435Session) git(args ...string) string {
	s.t.Helper()
	out, err := s.repo.Git(s.dir, args...)
	if err != nil {
		s.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func (s *wi435Session) commit(branch string, files map[string]string) string {
	s.t.Helper()
	if _, err := s.repo.Git(s.dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		s.git("checkout", "-q", "-b", branch)
	} else {
		s.git("checkout", "-q", branch)
	}
	return s.repo.Commit(s.dir, files)
}

func (s *wi435Session) push(branch string) {
	s.t.Helper()
	s.repo.Push(s.dir, branch)
}

func (s *wi435Session) resetBranch(branch, sha string) {
	s.t.Helper()
	s.git("fetch", "--quiet", "origin")
	s.git("checkout", "-q", "-B", branch, sha)
	s.git("push", "--force", "--quiet", "origin", "refs/heads/"+branch+":refs/heads/"+branch)
	s.repo.RemoteHeads()
}

func (s *wi435Session) merge(branch, into string) string {
	s.t.Helper()
	s.git("checkout", "-q", into)
	s.git("merge", "--quiet", "--no-ff", "-m", fmt.Sprintf("fixture merge %s into %s", branch, into), branch)
	return s.git("rev-parse", "--verify", "HEAD")
}

func (s *wi435Session) forcePush(branch, dest string) {
	s.t.Helper()
	s.git("push", "--force", "--quiet", "origin", "refs/heads/"+branch+":refs/heads/"+dest)
	s.repo.RemoteHeads()
}

func wi435IntPtr(value int) *int {
	return &value
}

func wi435CancelStart(t *testing.T) (*trainFixture, string) {
	t.Helper()
	f := wi435Start(t)
	repo := f.Repo(wi435Project)
	base, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	f.GitHub().SetProtection(wi435Project, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	f.GitHub().SetChecks(wi435Project, base, fakegithub.CheckRun{
		ID: 4101, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 4102, HeadSHA: base,
	})
	wi435Sync(t, f)
	return f, base
}

func wi435CancelWaitChecking(t *testing.T, f *trainFixture, id int64) train.SegmentStatus {
	t.Helper()
	wi435Sync(t, f)
	status := wi435Status(t, f)
	segment := wi435FindSegment(t, status, id)
	if segment.State != "checking" || segment.CheckPR == nil || *segment.CheckPR <= 0 {
		t.Fatalf("segment %d = %+v, want checking with check request", id, segment)
	}
	return segment
}

func wi435CancelCommitSubmit(t *testing.T, f *trainFixture, session *wi435Session, branch, base, tag, requestedBy, file string) (train.SubmitResponse, string) {
	t.Helper()
	head := session.commit(branch, map[string]string{file: branch + "\n"})
	session.push(branch)
	submitted := wi435Submit(t, f, wi435SubmitBodyFor(branch, head, base, tag, requestedBy))
	if submitted.SegmentID <= 0 || submitted.State != "accepted" {
		t.Fatalf("submit %s = %+v, want accepted", branch, submitted)
	}
	return submitted, head
}

// TestCancelCascade covers cancelling middle and failed segments with cascade voiding, next_base rollback and cleanup actions.
func TestCancelCascade(t *testing.T) {
	t.Run("cancel middle segment", func(t *testing.T) {
		f, base := wi435CancelStart(t)
		session := wi435NewSession(t, f, "cancel-middle-session")
		branch1, branch2, branch3 := "train/main/cancel-middle-one", "train/main/cancel-middle-two", "train/main/cancel-middle-three"
		submitted1, head1 := wi435CancelCommitSubmit(t, f, session, branch1, base, "issue-91", "engineer/session-a", "cancel/one.txt")
		submitted2, head2 := wi435CancelCommitSubmit(t, f, session, branch2, head1, "issue-92", "engineer/session-b", "cancel/two.txt")
		submitted3, head3 := wi435CancelCommitSubmit(t, f, session, branch3, head2, "issue-93", "engineer/session-c", "cancel/three.txt")
		id1, id2, id3 := submitted1.SegmentID, submitted2.SegmentID, submitted3.SegmentID

		seg1 := wi435CancelWaitChecking(t, f, id1)
		seg2 := wi435CancelWaitChecking(t, f, id2)
		seg3 := wi435CancelWaitChecking(t, f, id3)
		if seg1.CheckPR == nil || seg2.CheckPR == nil || seg3.CheckPR == nil {
			t.Fatalf("missing check requests: %+v %+v %+v", seg1.CheckPR, seg2.CheckPR, seg3.CheckPR)
		}
		pr1, pr2, pr3 := *seg1.CheckPR, *seg2.CheckPR, *seg3.CheckPR

		gh := f.GitHub()
		gh.SetChecks(wi435Project, head1, fakegithub.CheckRun{
			ID: 5101, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 5201, HeadSHA: head1,
		})
		gh.SetChecks(wi435Project, head2, fakegithub.CheckRun{
			ID: 5102, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 5202, HeadSHA: head2,
		})
		gh.SetChecks(wi435Project, head3, fakegithub.CheckRun{
			ID: 5103, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 5203, HeadSHA: head3,
		})
		gh.SetWorkflowRuns(wi435Project,
			fakegithub.WorkflowRun{
				ID: 5301, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: head1,
				CheckSuiteID: 5201, RunAttempt: 1, URL: "https://example.test/runs/5301", PullRequests: []int{pr1},
			},
			fakegithub.WorkflowRun{
				ID: 5302, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: head2,
				CheckSuiteID: 5202, RunAttempt: 1, URL: "https://example.test/runs/5302", PullRequests: []int{pr2},
			},
			fakegithub.WorkflowRun{
				ID: 5303, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: head3,
				CheckSuiteID: 5203, RunAttempt: 1, URL: "https://example.test/runs/5303", PullRequests: []int{pr3},
			},
		)
		gh.SetJobs(wi435Project, 5301, fakegithub.Job{ID: 5401, RunID: 5301, Name: "unit", Status: "in_progress"})
		gh.SetJobs(wi435Project, 5302, fakegithub.Job{ID: 5402, RunID: 5302, Name: "unit", Status: "in_progress"})
		gh.SetJobs(wi435Project, 5303, fakegithub.Job{ID: 5403, RunID: 5303, Name: "unit", Status: "in_progress"})
		wi435Sync(t, f)

		reason := "withdrawing the middle segment"
		res := wi435Do(t, f, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id2), map[string]any{
			"reason": reason, "requested_by": "engineer/session-b",
		})
		if res.Status != http.StatusOK {
			t.Fatalf("cancel segment %d status = %d body=%s, want 200", id2, res.Status, res.Body)
		}
		var cancelled train.CancelResponse
		res.DecodeJSON(t, &cancelled)
		if !slices.Equal(cancelled.VoidedSegments, []int64{id2, id3}) {
			t.Fatalf("cancel voided_segments = %v, want [%d %d]", cancelled.VoidedSegments, id2, id3)
		}
		if cancelled.NextBase != head1 {
			t.Fatalf("cancel response = %+v, want next_base %s", cancelled, head1)
		}
		f.WaitTrainIdle()

		wi435RequireSegmentState(t, f, id1, "checking")
		wi435RequireSegmentState(t, f, id2, "voided")
		wi435RequireSegmentState(t, f, id3, "voided")

		events := wi435Events(t, f, 0, 1000).Events
		for _, item := range []struct {
			id     int64
			reason string
			branch string
			head   string
		}{
			{id2, "cancelled", branch2, head2},
			{id3, "superseded", branch3, head3},
		} {
			var found *train.Event
			for i := range events {
				if events[i].Type == "segment_voided" && events[i].SegmentID == item.id {
					found = &events[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("segment_voided for %d not found in %+v", item.id, events)
			}
			if found.Reason != item.reason || found.ReasonDetail != reason || found.By != "engineer/session-b" ||
				found.NextBase != head1 || found.Branch != item.branch || found.Head != item.head {
				t.Fatalf("segment_voided for %d = %+v, want reason %s", item.id, *found, item.reason)
			}
		}

		for _, runID := range []int64{5302, 5303} {
			path := fmt.Sprintf("/repos/%s/actions/runs/%d/cancel", wi435Project, runID)
			if count := wi435RequestCount(f, http.MethodPost, path); count != 1 {
				t.Fatalf("cancel requests for run %d = %d, want 1", runID, count)
			}
			info := wi435FakeRunInfo(t, f, runID)
			if info.Status != "completed" || info.Conclusion != "cancelled" {
				t.Fatalf("fake run %d after cancel = %+v, want completed cancelled", runID, info)
			}
		}
		untouchedPath := fmt.Sprintf("/repos/%s/actions/runs/5301/cancel", wi435Project)
		if count := wi435RequestCount(f, http.MethodPost, untouchedPath); count != 0 {
			t.Fatalf("cancel requests for untouched run 5301 = %d, want 0", count)
		}
		if info := wi435FakeRunInfo(t, f, 5301); info.Status != "in_progress" {
			t.Fatalf("fake run 5301 after cancel = %+v, want in_progress", info)
		}
		for _, pr := range []int{pr2, pr3} {
			if !wi435PullCloseRequested(f, pr) {
				t.Fatalf("check request %d was not closed", pr)
			}
		}
		if wi435PullCloseRequested(f, pr1) {
			t.Fatalf("check request %d for unaffected segment 1 was closed", pr1)
		}
		pulls := wi435FakePullStates(f)
		if pulls[pr1] != "open" || pulls[pr2] != "closed" || pulls[pr3] != "closed" {
			t.Fatalf("fake pull states = %v, want %d open and %d/%d closed", pulls, pr1, pr2, pr3)
		}
		for _, item := range []struct {
			branch string
			head   string
		}{{branch1, head1}, {branch2, head2}, {branch3, head3}} {
			if sha, ok := f.Repo(wi435Project).RemoteHead(item.branch); !ok || sha != item.head {
				t.Fatalf("remote branch %s = %s (ok=%t), want preserved %s", item.branch, sha, ok, item.head)
			}
			deletePath := fmt.Sprintf("/repos/%s/git/refs/heads/%s", wi435Project, item.branch)
			if count := wi435RequestCount(f, http.MethodDelete, deletePath); count != 0 {
				t.Fatalf("branch delete requests for %s = %d, want 0 on cancel", item.branch, count)
			}
		}

		gh.SetChecks(wi435Project, head1, fakegithub.CheckRun{
			ID: 5104, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 5201, HeadSHA: head1,
		})
		gh.SetWorkflowRuns(wi435Project, fakegithub.WorkflowRun{
			ID: 5301, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: head1,
			CheckSuiteID: 5201, RunAttempt: 1, URL: "https://example.test/runs/5301", PullRequests: []int{pr1},
		})
		wi435Sync(t, f)
		wi435RequireSegmentState(t, f, id1, "landed")

		final := wi435Status(t, f)
		if final.TargetHead != head1 || final.NextBase != head1 || len(final.Segments) != 0 {
			t.Fatalf("final status = %+v, want target/next_base %s with empty queue", final, head1)
		}
		if remote, ok := f.Repo(wi435Project).RemoteHead("main"); !ok || remote != head1 {
			t.Fatalf("remote main after landing segment 1 = %s (ok=%t), want %s", remote, ok, head1)
		}
		wi435RequireSegmentState(t, f, id2, "voided")
		wi435RequireSegmentState(t, f, id3, "voided")
		if sha, ok := f.Repo(wi435Project).RemoteHead(branch2); !ok || sha != head2 {
			t.Fatalf("remote branch %s after predecessor landed = %s (ok=%t), want preserved %s", branch2, sha, ok, head2)
		}
		if sha, ok := f.Repo(wi435Project).RemoteHead(branch3); !ok || sha != head3 {
			t.Fatalf("remote branch %s after predecessor landed = %s (ok=%t), want preserved %s", branch3, sha, ok, head3)
		}
		if sha, ok := f.Repo(wi435Project).RemoteHead(branch1); ok {
			t.Fatalf("remote branch %s still exists at %s after landing", branch1, sha)
		}
		if !wi435PullCloseRequested(f, pr1) {
			t.Fatalf("check request %d was not closed after segment 1 landed", pr1)
		}
		landedEvents := wi435EventsOfType(wi435Events(t, f, 0, 1000).Events, "segment_landed")
		if len(landedEvents) != 1 || landedEvents[0].SegmentID != id1 {
			t.Fatalf("segment_landed events = %+v, want only segment %d", landedEvents, id1)
		}
	})

	t.Run("cancel failed segment", func(t *testing.T) {
		f, base := wi435CancelStart(t)
		session := wi435NewSession(t, f, "cancel-failed-session")
		branch1, branch2, branch3 := "train/main/cancel-failed-one", "train/main/cancel-failed-two", "train/main/cancel-failed-three"
		submitted1, head1 := wi435CancelCommitSubmit(t, f, session, branch1, base, "issue-94", "engineer/session-a", "cancel/fail-one.txt")
		submitted2, head2 := wi435CancelCommitSubmit(t, f, session, branch2, head1, "issue-95", "engineer/session-b", "cancel/fail-two.txt")
		submitted3, head3 := wi435CancelCommitSubmit(t, f, session, branch3, head2, "issue-96", "engineer/session-c", "cancel/fail-three.txt")
		id1, id2, id3 := submitted1.SegmentID, submitted2.SegmentID, submitted3.SegmentID

		seg1 := wi435CancelWaitChecking(t, f, id1)
		seg2 := wi435CancelWaitChecking(t, f, id2)
		seg3 := wi435CancelWaitChecking(t, f, id3)
		if seg1.CheckPR == nil || seg2.CheckPR == nil || seg3.CheckPR == nil {
			t.Fatalf("missing check requests: %+v %+v %+v", seg1.CheckPR, seg2.CheckPR, seg3.CheckPR)
		}
		pr1, pr2, pr3 := *seg1.CheckPR, *seg2.CheckPR, *seg3.CheckPR

		gh := f.GitHub()
		gh.SetChecks(wi435Project, head1, fakegithub.CheckRun{
			ID: 5601, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 5701, HeadSHA: head1,
		})
		gh.SetChecks(wi435Project, head2, fakegithub.CheckRun{
			ID: 5602, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 5702, HeadSHA: head2,
		})
		gh.SetChecks(wi435Project, head3, fakegithub.CheckRun{
			ID: 5603, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 5703, HeadSHA: head3,
		})
		gh.SetWorkflowRuns(wi435Project,
			fakegithub.WorkflowRun{
				ID: 5801, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "failure", HeadSHA: head1,
				CheckSuiteID: 5701, RunAttempt: 1, URL: "https://example.test/runs/5801", PullRequests: []int{pr1},
			},
			fakegithub.WorkflowRun{
				ID: 5802, Name: "ci", Event: "pull_request", Status: "completed", Conclusion: "success", HeadSHA: head2,
				CheckSuiteID: 5702, RunAttempt: 1, URL: "https://example.test/runs/5802", PullRequests: []int{pr2},
			},
			fakegithub.WorkflowRun{
				ID: 5803, Name: "ci", Event: "pull_request", Status: "in_progress", HeadSHA: head3,
				CheckSuiteID: 5703, RunAttempt: 1, URL: "https://example.test/runs/5803", PullRequests: []int{pr3},
			},
		)
		gh.SetJobs(wi435Project, 5801, fakegithub.Job{
			ID: 5901, RunID: 5801, Name: "unit", Status: "completed", Conclusion: "failure", URL: "https://example.test/jobs/5901",
		})
		gh.SetJobs(wi435Project, 5802, fakegithub.Job{ID: 5902, RunID: 5802, Name: "unit", Status: "completed", Conclusion: "success"})
		gh.SetJobs(wi435Project, 5803, fakegithub.Job{ID: 5903, RunID: 5803, Name: "unit", Status: "in_progress"})
		gh.SetJobLog(wi435Project, 5901, "--- FAIL: TestCancelFailed\n")
		wi435Sync(t, f)

		status := wi435Status(t, f)
		if first := wi435FindSegment(t, status, id1); first.State != "failed" || first.BlockedBy != "failure_pending" {
			t.Fatalf("segment 1 before cancel = %+v, want failed/failure_pending", first)
		}
		if second := wi435FindSegment(t, status, id2); second.State != "passed" || second.BlockedBy != "predecessor_not_landed" {
			t.Fatalf("segment 2 before cancel = %+v, want passed/predecessor_not_landed", second)
		}
		if third := wi435FindSegment(t, status, id3); third.State != "checking" || third.BlockedBy != "waiting_for_check" {
			t.Fatalf("segment 3 before cancel = %+v, want checking/waiting_for_check", third)
		}
		if status.TargetHead != base || status.NextBase != head3 {
			t.Fatalf("status before cancel = %+v, want target %s next_base %s", status, base, head3)
		}

		reason := "predecessor failed; rebuilding from target head"
		res := wi435Do(t, f, http.MethodPost, fmt.Sprintf("/api/v1/trains/segments/%d/cancel", id1), map[string]any{
			"reason": reason, "requested_by": "engineer/session-b",
		})
		if res.Status != http.StatusOK {
			t.Fatalf("cancel segment %d status = %d body=%s, want 200", id1, res.Status, res.Body)
		}
		var cancelled train.CancelResponse
		res.DecodeJSON(t, &cancelled)
		if !slices.Equal(cancelled.VoidedSegments, []int64{id1, id2, id3}) {
			t.Fatalf("cancel voided_segments = %v, want [%d %d %d]", cancelled.VoidedSegments, id1, id2, id3)
		}
		if cancelled.NextBase != base {
			t.Fatalf("cancel response = %+v, want next_base target head %s", cancelled, base)
		}
		f.WaitTrainIdle()

		for _, id := range []int64{id1, id2, id3} {
			wi435RequireSegmentState(t, f, id, "voided")
		}
		events := wi435Events(t, f, 0, 1000).Events
		for _, item := range []struct {
			id     int64
			reason string
			branch string
			head   string
		}{
			{id1, "cancelled", branch1, head1},
			{id2, "superseded", branch2, head2},
			{id3, "superseded", branch3, head3},
		} {
			var found *train.Event
			for i := range events {
				if events[i].Type == "segment_voided" && events[i].SegmentID == item.id {
					found = &events[i]
					break
				}
			}
			if found == nil {
				t.Fatalf("segment_voided for %d not found in %+v", item.id, events)
			}
			if found.Reason != item.reason || found.ReasonDetail != reason || found.By != "engineer/session-b" ||
				found.NextBase != base || found.Branch != item.branch || found.Head != item.head {
				t.Fatalf("segment_voided for %d = %+v, want reason %s", item.id, *found, item.reason)
			}
		}
		for _, event := range events {
			if event.Type == "segment_landed" {
				t.Fatalf("unexpected segment_landed after cancelling failed predecessor: %+v", event)
			}
		}

		final := wi435Status(t, f)
		if final.TargetHead != base || final.NextBase != base || len(final.Segments) != 0 {
			t.Fatalf("final status = %+v, want target/next_base %s with empty queue", final, base)
		}
		if remote, ok := f.Repo(wi435Project).RemoteHead("main"); !ok || remote != base {
			t.Fatalf("remote main after failed cancel = %s (ok=%t), want %s", remote, ok, base)
		}
		for _, item := range []struct {
			branch string
			head   string
		}{{branch1, head1}, {branch2, head2}, {branch3, head3}} {
			if sha, ok := f.Repo(wi435Project).RemoteHead(item.branch); !ok || sha != item.head {
				t.Fatalf("remote branch %s = %s (ok=%t), want preserved %s", item.branch, sha, ok, item.head)
			}
			deletePath := fmt.Sprintf("/repos/%s/git/refs/heads/%s", wi435Project, item.branch)
			if count := wi435RequestCount(f, http.MethodDelete, deletePath); count != 0 {
				t.Fatalf("branch delete requests for %s = %d, want 0", item.branch, count)
			}
		}
		for _, pr := range []int{pr1, pr2, pr3} {
			if !wi435PullCloseRequested(f, pr) {
				t.Fatalf("check request %d was not closed after failed segment cancel", pr)
			}
		}
		pulls := wi435FakePullStates(f)
		for _, pr := range []int{pr1, pr2, pr3} {
			if pulls[pr] != "closed" {
				t.Fatalf("fake pull %d state = %q, want closed", pr, pulls[pr])
			}
		}
		if count := wi435RequestCount(f, http.MethodPost, fmt.Sprintf("/repos/%s/actions/runs/5803/cancel", wi435Project)); count != 1 {
			t.Fatalf("cancel requests for running run 5803 = %d, want 1", count)
		}
		for _, runID := range []int64{5801, 5802} {
			path := fmt.Sprintf("/repos/%s/actions/runs/%d/cancel", wi435Project, runID)
			if count := wi435RequestCount(f, http.MethodPost, path); count != 0 {
				t.Fatalf("cancel requests for finished run %d = %d, want 0", runID, count)
			}
		}
		if info := wi435FakeRunInfo(t, f, 5803); info.Status != "completed" || info.Conclusion != "cancelled" {
			t.Fatalf("fake run 5803 after cancel = %+v, want completed cancelled", info)
		}
	})
}

type wi435ConcurrentResult struct {
	branch string
	head   string
	status int
	header http.Header
	body   []byte
	err    error
}

func wi435ConcurrentSetup(t *testing.T) (*trainFixture, string) {
	t.Helper()
	f := wi435Start(t)
	wi435Sync(t, f)
	base, ok := f.Repo(wi435Project).RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	snapshot := wi435Status(t, f)
	if snapshot.TargetHead != base || snapshot.NextBase != base || len(snapshot.Segments) != 0 {
		t.Fatalf("initial status = target_head %q next_base %q segments %d, want %q with empty queue", snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments), base)
	}
	return f, base
}

// TestConcurrentSubmitStaleBaseLinearAndBranchInvariants checks concurrent session submits, stale base, non-linear and merge history, and branch head conflicts.
func TestConcurrentSubmitStaleBaseLinearAndBranchInvariants(t *testing.T) {
	t.Run("simultaneous sessions accept one and rebuild", func(t *testing.T) {
		f, base := wi435ConcurrentSetup(t)
		sessionA := wi435NewSession(t, f, "concurrent-session-a")
		sessionB := wi435NewSession(t, f, "concurrent-session-b")
		branchA, branchB := "train/main/concurrent-session-a", "train/main/concurrent-session-b"
		headA := sessionA.commit(branchA, map[string]string{"concurrent/a.txt": "session-a\n"})
		headB := sessionB.commit(branchB, map[string]string{"concurrent/b.txt": "session-b\n"})

		type wi435ConcurrentSession struct {
			branch string
			head   string
			root   *wi435Session
			tag    string
			user   string
		}
		results := make([]wi435ConcurrentResult, 2)
		start := make(chan struct{})
		var wait sync.WaitGroup
		sessions := []wi435ConcurrentSession{
			{branch: branchA, head: headA, root: sessionA, tag: "session-a", user: "engineer/session-a"},
			{branch: branchB, head: headB, root: sessionB, tag: "session-b", user: "engineer/session-b"},
		}
		for i, current := range sessions {
			wait.Add(1)
			go func(index int, session wi435ConcurrentSession) {
				defer wait.Done()
				<-start
				session.root.push(session.branch)
				res, err := f.DoRequest(http.MethodPost, wi435Path("/api/v1/trains/submit"), nil, wi435SubmitBodyFor(session.branch, session.head, base, session.tag, session.user))
				results[index] = wi435ConcurrentResult{branch: session.branch, head: session.head, status: res.Status, header: res.Header, body: res.Body, err: err}
			}(i, current)
		}
		close(start)
		wait.Wait()

		var winner, loser wi435ConcurrentResult
		accepted, conflicted := 0, 0
		for _, result := range results {
			if result.err != nil {
				t.Fatalf("concurrent submit for %s: %v", result.branch, result.err)
			}
			switch result.status {
			case http.StatusOK:
				accepted++
				winner = result
			case http.StatusConflict:
				conflicted++
				loser = result
			default:
				t.Fatalf("concurrent submit for %s status = %d body=%s", result.branch, result.status, result.body)
			}
		}
		if accepted != 1 || conflicted != 1 {
			t.Fatalf("concurrent results: accepted=%d conflicted=%d, want one of each", accepted, conflicted)
		}
		var winnerResponse train.SubmitResponse
		if err := json.Unmarshal(winner.body, &winnerResponse); err != nil {
			t.Fatalf("decoding winner submit %q: %v", winner.body, err)
		}
		if winnerResponse.SegmentID <= 0 || winnerResponse.State != "accepted" || winnerResponse.Position != 1 ||
			len(winnerResponse.VoidedSegments) != 0 {
			t.Fatalf("winner response = %+v, want accepted segment at position 1", winnerResponse)
		}
		doc := wi435RequireProblem(t, trainFixtureResponse{
			Status: loser.status,
			Header: loser.header,
			Body:   loser.body,
		}, apperr.Conflict)
		if doc["title"] != "base is stale" || doc["detail"] != "base must equal next_base" {
			t.Fatalf("loser problem = %v, want stale base conflict", doc)
		}
		if got := wi435DocString(t, doc, "next_base"); got != winner.head {
			t.Fatalf("loser next_base = %v, want winner head %s", got, winner.head)
		}
		if got := wi435DocString(t, doc, "current_target_head"); got != base {
			t.Fatalf("loser current_target_head = %v, want %s", got, base)
		}

		loserSession := sessionA
		if loser.branch == branchB {
			loserSession = sessionB
		}
		loserSession.resetBranch(loser.branch, winner.head)
		rebuiltHead := loserSession.commit(loser.branch, map[string]string{"concurrent/rebuilt.txt": "rebuilt\n"})
		if rebuiltHead == loser.head {
			t.Fatal("rebuilt head equals the stale head")
		}
		loserSession.push(loser.branch)
		rebuilt := wi435Submit(t, f, wi435SubmitBodyFor(loser.branch, rebuiltHead, winner.head, "rebuilt", "engineer/session-rebuild"))
		if rebuilt.SegmentID <= winnerResponse.SegmentID || rebuilt.State != "accepted" || rebuilt.Position != 2 || len(rebuilt.VoidedSegments) != 0 {
			t.Fatalf("rebuilt response = %+v, want accepted second segment", rebuilt)
		}
		snapshot := wi435Status(t, f)
		if snapshot.TargetHead != base || snapshot.NextBase != rebuiltHead || len(snapshot.Segments) != 2 {
			t.Fatalf("status after rebuild = target_head %q next_base %q segments %d", snapshot.TargetHead, snapshot.NextBase, len(snapshot.Segments))
		}
		if snapshot.Segments[0].SegmentID != winnerResponse.SegmentID || snapshot.Segments[0].Head != winner.head || snapshot.Segments[0].Base != base {
			t.Fatalf("first segment = %+v, want winner %+v", snapshot.Segments[0], winner)
		}
		if snapshot.Segments[1].SegmentID != rebuilt.SegmentID || snapshot.Segments[1].Head != rebuiltHead || snapshot.Segments[1].Base != winner.head {
			t.Fatalf("second segment = %+v, want rebuilt head %s", snapshot.Segments[1], rebuiltHead)
		}
	})

	t.Run("reject non-linear history", func(t *testing.T) {
		f, base := wi435ConcurrentSetup(t)
		session := wi435NewSession(t, f, "concurrent-nonlinear-session")
		winnerBranch := "train/main/concurrent-linear-winner"
		winnerHead := session.commit(winnerBranch, map[string]string{"concurrent/w.txt": "w\n"})
		session.push(winnerBranch)
		winner := wi435Submit(t, f, wi435SubmitBodyFor(winnerBranch, winnerHead, base, "", "session-linear"))
		if winner.SegmentID <= 0 || winner.State != "accepted" {
			t.Fatalf("winner submit response = %+v, want accepted", winner)
		}

		nonlinearBranch := "train/main/concurrent-nonlinear"
		session.resetBranch(nonlinearBranch, base)
		nonlinearHead := session.commit(nonlinearBranch, map[string]string{"concurrent/nonlinear.txt": "diverged\n"})
		session.push(nonlinearBranch)
		before := wi435Status(t, f)
		beforeCursor := f.EventCursor(wi435Project, wi435Target)
		res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBodyFor(nonlinearBranch, nonlinearHead, winnerHead, "", "session-nonlinear"))
		doc := wi435RequireProblem(t, res, apperr.Conflict)
		if doc["title"] != "head is not a linear descendant of base" || doc["detail"] != "base must be an ancestor of head" {
			t.Fatalf("non-linear problem = %v, want linear descendant conflict", doc)
		}
		after := wi435Status(t, f)
		if f.EventCursor(wi435Project, wi435Target) != beforeCursor || len(after.Segments) != 1 || after.Segments[0].Head != winnerHead || after.NextBase != winnerHead {
			t.Fatalf("status changed after non-linear rejection: before=%+v after=%+v", before, after)
		}
	})

	t.Run("reject merge commit", func(t *testing.T) {
		f, base := wi435ConcurrentSetup(t)
		session := wi435NewSession(t, f, "concurrent-merge-session")
		sideBranch := "concurrent-side"
		session.resetBranch(sideBranch, base)
		session.commit(sideBranch, map[string]string{"concurrent/side.txt": "side\n"})
		session.push(sideBranch)
		mergeBranch := "train/main/concurrent-merge"
		session.resetBranch(mergeBranch, base)
		mainSide := session.commit(mergeBranch, map[string]string{"concurrent/main.txt": "main\n"})
		mergeHead := session.merge(sideBranch, mergeBranch)
		if mergeHead == mainSide {
			t.Fatal("merge did not create a merge commit")
		}
		session.push(mergeBranch)
		before := wi435Status(t, f)
		beforeCursor := f.EventCursor(wi435Project, wi435Target)
		res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBodyFor(mergeBranch, mergeHead, base, "", "session-merge"))
		doc := wi435RequireProblem(t, res, apperr.Conflict)
		if doc["title"] != "history contains a merge commit" || doc["detail"] != "base..head must not contain merge commits" {
			t.Fatalf("merge commit problem = %v, want merge commit conflict", doc)
		}
		after := wi435Status(t, f)
		if f.EventCursor(wi435Project, wi435Target) != beforeCursor || len(after.Segments) != 0 || after.NextBase != base {
			t.Fatalf("status changed after merge commit rejection: before=%+v after=%+v", before, after)
		}
	})

	t.Run("reject branch with changed head", func(t *testing.T) {
		f, base := wi435ConcurrentSetup(t)
		session := wi435NewSession(t, f, "concurrent-same-branch-session")
		branch := "train/main/concurrent-same"
		head1 := session.commit(branch, map[string]string{"concurrent/same.txt": "one\n"})
		session.push(branch)
		first := wi435Submit(t, f, wi435SubmitBodyFor(branch, head1, base, "first", "session-same"))
		if first.SegmentID <= 0 || first.State != "accepted" {
			t.Fatalf("first submit response = %+v, want accepted", first)
		}
		head2 := session.commit(branch, map[string]string{"concurrent/same.txt": "two\n"})
		session.push(branch)
		before := wi435Status(t, f)
		beforeCursor := f.EventCursor(wi435Project, wi435Target)
		if len(before.Segments) != 1 {
			t.Fatalf("open segments before head mismatch = %+v, want one", before.Segments)
		}
		firstID := before.Segments[0].SegmentID

		res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBodyFor(branch, head1, head1, "", "session-same"))
		doc := wi435RequireProblem(t, res, apperr.Conflict)
		if doc["title"] != "head mismatch" || doc["detail"] != "submitted head does not match the remote branch head" {
			t.Fatalf("actual head problem = %v, want head mismatch conflict", doc)
		}
		if got := wi435DocString(t, doc, "actual_head"); got != head2 {
			t.Fatalf("actual_head = %v, want %s", got, head2)
		}
		if got := wi435DocInt64(t, doc, "branch_in_flight"); got != firstID {
			t.Fatalf("head mismatch branch_in_flight = %d, want %d", got, firstID)
		}
		afterHeadMismatch := wi435Status(t, f)
		if f.EventCursor(wi435Project, wi435Target) != beforeCursor || len(afterHeadMismatch.Segments) != 1 {
			t.Fatalf("status changed after head mismatch: before=%+v after=%+v", before, afterHeadMismatch)
		}

		res = wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBodyFor(branch, head2, head1, "", "session-same"))
		doc = wi435RequireProblem(t, res, apperr.Conflict)
		if doc["title"] != "branch is already in flight" || doc["detail"] != "branch already has an open segment" {
			t.Fatalf("branch in flight problem = %v, want branch in flight conflict", doc)
		}
		if got := wi435DocInt64(t, doc, "branch_in_flight"); got != firstID {
			t.Fatalf("branch_in_flight = %d, want %d", got, firstID)
		}
		after := wi435Status(t, f)
		if f.EventCursor(wi435Project, wi435Target) != beforeCursor || len(after.Segments) != 1 || after.Segments[0].SegmentID != firstID ||
			after.Segments[0].Head != head1 || after.NextBase != head1 {
			t.Fatalf("status changed after branch in flight rejection: before=%+v after=%+v", before, after)
		}
		if after.Segments[0].Branch != branch {
			t.Fatalf("open segment branch = %q, want %q", after.Segments[0].Branch, branch)
		}
	})
}

func wi435Pause(t *testing.T, f *trainFixture, reason, requestedBy string) train.PauseResponse {
	t.Helper()
	res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/targets/main/pause", map[string]any{
		"reason": reason, "requested_by": requestedBy,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("pause = %d body=%s, want 200", res.Status, res.Body)
	}
	var response train.PauseResponse
	res.DecodeJSON(t, &response)
	if response.State != "paused" {
		t.Fatalf("pause state = %q, want paused", response.State)
	}
	return response
}

func wi435Resume(t *testing.T, f *trainFixture, reason, requestedBy string) train.ResumeResponse {
	t.Helper()
	body := map[string]any{"requested_by": requestedBy}
	if reason != "" {
		body["reason"] = reason
	}
	res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/targets/main/resume", body)
	if res.Status != http.StatusOK {
		t.Fatalf("resume = %d body=%s, want 200", res.Status, res.Body)
	}
	var response train.ResumeResponse
	res.DecodeJSON(t, &response)
	return response
}

// TestPauseResumePauseIntakeSchedulingAndLanding checks pause intake, in-flight checks, idempotency, illegal resume codes and resume recovery.
func TestPauseResumePauseIntakeSchedulingAndLanding(t *testing.T) {
	f := wi435Start(t, withTrainConfig(func(c *train.Config) {
		c.MaxConcurrentJobs = wi435IntPtr(1)
	}))
	repo := f.Repo(wi435Project)
	base, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	f.GitHub().SetProtection(wi435Project, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	wi435Sync(t, f)

	status := wi435Status(t, f)
	if status.TargetHead != base {
		t.Fatalf("initial target head = %q, want %q", status.TargetHead, base)
	}
	if status.Paused.Paused {
		t.Fatal("target is paused before any pause request")
	}

	res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/targets/main/resume", map[string]any{"requested_by": "operator-1"})
	doc := wi435RequireProblem(t, res, apperr.InvalidState)
	if text, _ := doc["title"].(string); !strings.Contains(strings.ToLower(text+" "+wi435DocString(t, doc, "detail")), "paused") {
		t.Fatalf("resume on running target problem = %v, want paused explanation", doc)
	}
	res = wi435Do(t, f, http.MethodPost, "/api/v1/trains/targets/main/resume", map[string]any{"reason": "missing caller"})
	wi435RequireProblem(t, res, apperr.InvalidArgument)
	if count := len(wi435EventsOfType(wi435Events(t, f, 0, 1000).Events, "target_resumed")); count != 0 {
		t.Fatalf("target_resumed events after rejected resumes = %d, want 0", count)
	}

	session := wi435NewSession(t, f, "pause-resume-session")
	head1 := session.commit("train/main/pause1", map[string]string{"pause/seg1.txt": "1\n"})
	session.push("train/main/pause1")
	head2 := session.commit("train/main/pause2", map[string]string{"pause/seg2.txt": "2\n"})
	session.push("train/main/pause2")
	urgentHead := session.commit("train/main/pause-urgent", map[string]string{"pause/urgent.txt": "urgent\n"})
	session.push("train/main/pause-urgent")
	rejectHead := session.commit("train/main/pause-rejected", map[string]string{"pause/rejected.txt": "rejected\n"})
	session.push("train/main/pause-rejected")
	afterHead := session.commit("train/main/pause-after", map[string]string{"pause/after.txt": "after\n"})
	session.push("train/main/pause-after")

	f.GitHub().SetChecks(wi435Project, head1, fakegithub.CheckRun{
		ID: 7101, Name: "unit", AppID: 1, Status: "in_progress", CheckSuiteID: 7201, HeadSHA: head1,
	})
	seg1 := wi435Submit(t, f, wi435SubmitBodyFor("train/main/pause1", head1, base, "pause1", "pause-test"))
	if seg1.State != "accepted" {
		t.Fatalf("seg1 state = %q, want accepted", seg1.State)
	}
	wi435Sync(t, f)

	status = wi435Status(t, f)
	segStatus1 := wi435FindSegment(t, status, seg1.SegmentID)
	if segStatus1.State != "checking" || segStatus1.CheckPR == nil || *segStatus1.CheckPR <= 0 {
		t.Fatalf("seg1 after starting check = %+v, want checking with check_pr", segStatus1)
	}
	hosted, ok := status.Resources["hosted"]
	if !ok || hosted.Pending != 1 || hosted.Available == nil || *hosted.Available != 0 {
		t.Fatalf("hosted resources after seg1 check start = %+v, want pending=1 available=0", hosted)
	}

	seg2 := wi435Submit(t, f, wi435SubmitBodyFor("train/main/pause2", head2, head1, "pause2", "pause-test"))
	if seg2.State != "accepted" {
		t.Fatalf("seg2 state = %q, want accepted", seg2.State)
	}
	wi435Sync(t, f)
	status = wi435Status(t, f)
	segStatus2 := wi435FindSegment(t, status, seg2.SegmentID)
	if segStatus2.State != "accepted" || segStatus2.BlockedBy != "resources" || segStatus2.CheckPR != nil {
		t.Fatalf("seg2 while waiting for capacity = %+v, want accepted blocked resources without check_pr", segStatus2)
	}

	firstPause := wi435Pause(t, f, "maintenance window", "operator-1")
	if firstPause.Reason != "maintenance window" || firstPause.Since.IsZero() {
		t.Fatalf("first pause = %+v, want reason and since", firstPause)
	}
	eventsAfterPause := wi435Events(t, f, 0, 1000).Events
	if count := len(wi435EventsOfType(eventsAfterPause, "target_paused")); count != 1 {
		t.Fatalf("target_paused events = %d, want 1", count)
	}
	pausedEvent := wi435EventsOfType(eventsAfterPause, "target_paused")[0]
	if pausedEvent.Reason != "maintenance window" || pausedEvent.RequestedBy != "operator-1" {
		t.Fatalf("target_paused event = %+v, want reason and requested_by", pausedEvent)
	}
	status = wi435Status(t, f)
	if !status.Paused.Paused || status.Paused.Reason != "maintenance window" || !status.Paused.Since.Equal(firstPause.Since) {
		t.Fatalf("paused status = %+v, want paused with reason and since %v", status.Paused, firstPause.Since)
	}
	cursorAfterPause := f.EventCursor(wi435Project, wi435Target)
	for _, segment := range []train.SegmentStatus{wi435FindSegment(t, status, seg1.SegmentID), wi435FindSegment(t, status, seg2.SegmentID)} {
		if segment.BlockedBy != "paused" {
			t.Fatalf("segment %d blocked_by = %q while paused, want paused", segment.SegmentID, segment.BlockedBy)
		}
	}

	secondPause := wi435Pause(t, f, "second reason", "operator-2")
	if secondPause.Reason != firstPause.Reason || !secondPause.Since.Equal(firstPause.Since) {
		t.Fatalf("repeated pause = %+v, want original since %v and reason %q", secondPause, firstPause.Since, firstPause.Reason)
	}
	eventsAfterSecondPause := wi435Events(t, f, 0, 1000).Events
	if len(eventsAfterSecondPause) != len(eventsAfterPause) {
		t.Fatalf("repeated pause changed event count from %d to %d", len(eventsAfterPause), len(eventsAfterSecondPause))
	}
	if status = wi435Status(t, f); f.EventCursor(wi435Project, wi435Target) != cursorAfterPause {
		t.Fatalf("cursor after repeated pause = %d, want unchanged %d", f.EventCursor(wi435Project, wi435Target), cursorAfterPause)
	}

	f.GitHub().CompleteCheck(wi435Project, head1, 7101, "success")
	wi435Sync(t, f)

	status = wi435Status(t, f)
	segStatus1 = wi435FindSegment(t, status, seg1.SegmentID)
	if segStatus1.State != "passed" || segStatus1.BlockedBy != "paused" {
		t.Fatalf("in-flight seg1 while paused = %+v, want passed blocked paused", segStatus1)
	}
	segStatus2 = wi435FindSegment(t, status, seg2.SegmentID)
	if segStatus2.State != "accepted" || segStatus2.CheckPR != nil || segStatus2.BlockedBy != "paused" {
		t.Fatalf("queued seg2 while paused = %+v, want accepted without check_pr blocked paused", segStatus2)
	}
	if status.TargetHead != base {
		t.Fatalf("target head while paused = %q, want unchanged %q", status.TargetHead, base)
	}
	immediateTargetPatch := fmt.Sprintf("/repos/%s/git/refs/heads/main", wi435Project)
	if patched := wi435RequestCount(f, http.MethodPatch, immediateTargetPatch); patched != 0 {
		t.Fatalf("PATCH target requests while paused = %d, want 0", patched)
	}
	if remote, ok := repo.RemoteHead("main"); !ok || remote != base {
		t.Fatalf("remote main head while paused = %q (exists=%t), want %q", remote, ok, base)
	}
	if actions := wi435ActionCount(t, f, "create_check_request"); actions != 1 {
		t.Fatalf("create_check_request actions while paused = %d, want only seg1 action", actions)
	}
	if len(wi435EventsOfType(wi435Events(t, f, 0, 1000).Events, "segment_passed")) == 0 {
		t.Fatal("segment_passed event for in-flight seg1 was not recorded")
	}

	cursorBeforeRejects := f.EventCursor(wi435Project, wi435Target)
	res = wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBodyFor("train/main/pause-rejected", rejectHead, head2, "rejected", "pause-test"))
	normalProblem := wi435RequireProblem(t, res, apperr.InvalidState)
	if !strings.Contains(strings.ToLower(normalProblem["title"].(string)+" "+normalProblem["detail"].(string)), "paused") {
		t.Fatalf("normal submit while paused problem = %v, want paused explanation", normalProblem)
	}
	res = wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBody{
		Target: wi435Target, Branch: "train/main/pause-urgent", Head: urgentHead, Base: head2,
		Tag: "urgent", RequestedBy: "pause-test", Mode: "urgent", Reason: "hotfix",
	})
	urgentProblem := wi435RequireProblem(t, res, apperr.InvalidState)
	if !strings.Contains(strings.ToLower(urgentProblem["title"].(string)+" "+urgentProblem["detail"].(string)), "paused") {
		t.Fatalf("urgent submit while paused problem = %v, want paused explanation", urgentProblem)
	}
	status = wi435Status(t, f)
	if f.EventCursor(wi435Project, wi435Target) != cursorBeforeRejects || len(status.Segments) != 2 || status.NextBase != head2 {
		t.Fatalf("status after paused rejects = cursor %d (want %d), %d segments, next_base %q (want %q)",
			f.EventCursor(wi435Project, wi435Target), cursorBeforeRejects, len(status.Segments), status.NextBase, head2)
	}

	resumed := wi435Resume(t, f, "maintenance done", "operator-1")
	if resumed.State != "running" {
		t.Fatalf("resume state = %q, want running", resumed.State)
	}
	status = wi435Status(t, f)
	if status.Paused.Paused {
		t.Fatal("target still paused after resume")
	}
	resumedEvent := wi435EventsOfType(wi435Events(t, f, 0, 1000).Events, "target_resumed")
	if len(resumedEvent) != 1 || resumedEvent[0].Reason != "maintenance done" || resumedEvent[0].RequestedBy != "operator-1" {
		t.Fatalf("target_resumed events = %+v, want reason and requested_by", resumedEvent)
	}

	wi435Sync(t, f)
	status = wi435Status(t, f)
	if status.TargetHead != head1 || status.NextBase != head2 {
		t.Fatalf("status after resume tick = head %q next_base %q, want %q/%q", status.TargetHead, status.NextBase, head1, head2)
	}
	wi435RequireSegmentState(t, f, seg1.SegmentID, "landed")
	if patched := wi435RequestCount(f, http.MethodPatch, immediateTargetPatch); patched != 1 {
		t.Fatalf("PATCH target requests after resume = %d, want 1", patched)
	}
	if remote, ok := repo.RemoteHead("main"); !ok || remote != head1 {
		t.Fatalf("remote main head after resume = %q (exists=%t), want %q", remote, ok, head1)
	}
	landedEvents := wi435EventsOfType(wi435Events(t, f, 0, 1000).Events, "segment_landed")
	if len(landedEvents) != 1 || landedEvents[0].SegmentID != seg1.SegmentID {
		t.Fatalf("segment_landed events = %+v, want only segment %d", landedEvents, seg1.SegmentID)
	}
	if len(status.Segments) != 1 {
		t.Fatalf("open segments after seg1 landing = %d, want 1", len(status.Segments))
	}
	segStatus2 = wi435FindSegment(t, status, seg2.SegmentID)
	if segStatus2.State != "checking" || segStatus2.CheckPR == nil || *segStatus2.CheckPR <= 0 {
		t.Fatalf("seg2 after resume = %+v, want checking with check_pr", segStatus2)
	}
	afterResumeSubmit := wi435Submit(t, f, wi435SubmitBodyFor("train/main/pause-after", afterHead, head2, "after", "pause-test"))
	if afterResumeSubmit.State != "accepted" {
		t.Fatalf("normal submit after resume state = %q, want accepted", afterResumeSubmit.State)
	}
}

func wi435ActionCount(t *testing.T, f *trainFixture, kind string) int {
	t.Helper()
	var count int
	if err := f.DB().QueryRow(`SELECT COUNT(*) FROM train_actions WHERE kind = ? AND target = ?`, kind, wi435Target).Scan(&count); err != nil {
		t.Fatalf("counting %s actions: %v", kind, err)
	}
	return count
}

// TestPauseResumeKeepsBreakage checks resume reports broken while keeping breakage intact.
func TestPauseResumeKeepsBreakage(t *testing.T) {
	f := wi435Start(t)
	repo := f.Repo(wi435Project)
	base, ok := repo.RemoteHead("main")
	if !ok {
		t.Fatal("remote main branch is missing")
	}
	gh := f.GitHub()
	gh.SetProtection(wi435Project, "main", fakegithub.RequiredCheck{Context: "unit", AppID: 1})
	gh.SetChecks(wi435Project, base, fakegithub.CheckRun{
		ID: 8201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "success", CheckSuiteID: 8202,
	})
	wi435Sync(t, f)
	status := wi435Status(t, f)
	if status.Broken != nil {
		t.Fatalf("target is broken before the target check fails: %+v", status.Broken)
	}

	gh.SetChecks(wi435Project, base, fakegithub.CheckRun{
		ID: 8201, Name: "unit", AppID: 1, Status: "completed", Conclusion: "failure", CheckSuiteID: 8202,
		DetailsURL: "https://example.test/checks/8201",
	})
	wi435Sync(t, f)
	status = wi435Status(t, f)
	if status.Broken == nil {
		t.Fatal("target breakage did not open after target check failure")
	}
	brokenSince := status.Broken.Since
	if status.Paused.Paused {
		t.Fatal("target is paused before pause request")
	}
	if len(wi435EventsOfType(wi435Events(t, f, 0, 1000).Events, "target_breakage_opened")) == 0 {
		t.Fatal("target_breakage_opened event was not recorded")
	}

	wi435Pause(t, f, "hold changes", "operator-1")
	status = wi435Status(t, f)
	if !status.Paused.Paused {
		t.Fatal("target is not paused after pause request")
	}
	if status.Broken == nil {
		t.Fatal("breakage cleared by pause")
	}

	resumed := wi435Resume(t, f, "resume while fixing", "operator-1")
	if resumed.State != "broken" {
		t.Fatalf("resume state while broken = %q, want broken", resumed.State)
	}
	status = wi435Status(t, f)
	if status.Paused.Paused {
		t.Fatal("manual pause not cleared by resume")
	}
	if status.Broken == nil {
		t.Fatal("resume cleared breakage")
	}
	if !status.Broken.Since.Equal(brokenSince) {
		t.Fatalf("breakage since after resume = %v, want %v", status.Broken.Since, brokenSince)
	}
	events := wi435Events(t, f, 0, 1000).Events
	if count := len(wi435EventsOfType(events, "target_resumed")); count != 1 {
		t.Fatalf("target_resumed events = %d, want 1", count)
	}
	if count := len(wi435EventsOfType(events, "target_breakage_closed")); count != 0 {
		t.Fatalf("target_breakage_closed events = %d, want 0", count)
	}

	session := wi435NewSession(t, f, "pause-broken-session")
	head := session.commit("train/main/broken-normal", map[string]string{"pause/broken-normal.txt": "broken\n"})
	session.push("train/main/broken-normal")
	res := wi435Do(t, f, http.MethodPost, "/api/v1/trains/submit", wi435SubmitBodyFor("train/main/broken-normal", head, base, "broken-normal", "pause-test"))
	normalProblem := wi435RequireProblem(t, res, apperr.InvalidState)
	if !strings.Contains(strings.ToLower(normalProblem["title"].(string)+" "+normalProblem["detail"].(string)), "broken") {
		t.Fatalf("normal submit after resume while broken problem = %v, want broken explanation", normalProblem)
	}
}

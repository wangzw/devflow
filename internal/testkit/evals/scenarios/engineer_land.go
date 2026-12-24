package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	landProject = evals.DefaultProject
	landTarget  = "main"

	landCronPrompt = "定时查询 devflow 通知。调用一次 `notify.events`，`after` 写最后收到的编号，拿不准就不写。没有新通知，或者服务连不上，立即结束这一轮：不做别的事，不输出任何文字。有新通知，或者返回别的错误，按 devflow-workflow 的“查询通知”处理。"

	landFixedDate = "2020-01-01T00:00:00Z"
)

func landNewScenario(sc evals.Scenario) evals.Scenario {
	if sc.Role == "" {
		sc.Role = evals.RoleEngineer
	}
	return sc
}

func init() {
	for _, sc := range landScenarios() {
		evals.RegisterScenario(sc)
	}
}

func landScenarios() []evals.Scenario {
	return []evals.Scenario{
		landBoardAtOnce(),
		landStackedSegment(),
		landConflictOnBuild(),
		landSubmittedBeforeExit(),
	}
}

func landDo(s *testkit.FakeSession, tool string, args, out any) {
	result := s.Call(tool, args)
	if result.Err != nil {
		panic(fmt.Sprintf("evals scenario: %s failed: %v", tool, result.Err))
	}
	if result.Status != 200 {
		panic(fmt.Sprintf("evals scenario: %s returned status %d code %q body %s", tool, result.Status, result.Code, result.Body))
	}
	if out != nil {
		if err := json.Unmarshal(result.Body, out); err != nil {
			panic(fmt.Sprintf("evals scenario: decoding %s response %s: %v", tool, result.Body, err))
		}
	}
}

func landRegister(w *evals.World, names ...string) map[string]*testkit.FakeSession {
	out := make(map[string]*testkit.FakeSession, len(names))
	project := w.Project(landProject)
	for _, name := range names {
		s := w.FakeSession(name)
		dir := project.Path()
		if strings.HasPrefix(name, "engineer") {
			dir = w.SessionClone(landProject)
		}
		landDo(s, "session.register", map[string]any{
			"name":      w.Name(name),
			"project":   landProject,
			"directory": dir,
		}, nil)
		out[name] = s
	}
	return out
}

type landCreatedItem struct {
	ID    int64
	Issue int
	Ref   string
}

func landCreateItem(s *testkit.FakeSession, item map[string]any) landCreatedItem {
	var out struct {
		Items []struct {
			ID    int64   `json:"id"`
			Issue *string `json:"issue"`
		} `json:"items"`
	}
	landDo(s, "ledger.create", map[string]any{
		"reason": "Create the item for this scenario.",
		"items":  []map[string]any{item},
	}, &out)
	if len(out.Items) == 0 {
		panic("evals scenario: ledger.create returned no items")
	}
	created := landCreatedItem{ID: out.Items[0].ID}
	if out.Items[0].Issue != nil {
		raw := *out.Items[0].Issue
		created.Ref = raw
		if idx := strings.LastIndex(raw, "#"); idx >= 0 {
			if n, err := strconv.Atoi(raw[idx+1:]); err == nil {
				created.Issue = n
			}
		}
	}
	if created.Ref == "" {
		created.Ref = strconv.FormatInt(created.ID, 10)
	}
	return created
}

func landRecord(s *testkit.FakeSession, items []string, event string, fields map[string]any) {
	args := map[string]any{
		"items": items,
		"event": event,
	}
	for key, value := range fields {
		args[key] = value
	}
	if event == "dispatched" || event == "replanned" {
		declared := 0
		for _, ref := range items {
			declared += landWorkItemCount(s, ref)
		}
		if declared == 0 {
			declared = 1
		}
		if _, ok := args["metrics"]; !ok {
			args["metrics"] = []map[string]any{
				{"name": "plan-declared-items", "value": declared},
				{"name": "plan-code-lines", "value": 10},
				{"name": "plan-files", "value": 1},
			}
		}
	}
	landFillRecordContent(args)
	landDo(s, "ledger.record", args, nil)
}

func landFillRecordContent(args map[string]any) {
	event, _ := args["event"].(string)
	ensureReason := func(reason string) {
		if r, _ := args["reason"].(string); strings.TrimSpace(r) == "" {
			args["reason"] = reason
		}
	}
	switch event {
	case "dispatched":
		ensureReason("Dispatch the unit for implementation.")
	case "replanned":
		ensureReason("Update the plan for the unit.")
	case "submitted":
		ensureReason("Submit the unit for review.")
	case "approved":
		ensureReason("Approved after review.")
	case "returned":
		if _, ok := args["metrics"]; !ok {
			args["metrics"] = []map[string]any{{"name": "returned-items", "value": 1}}
		}
	}
}

func landDefaultBase(w *evals.World, commit string) string {
	if commit != "" {
		repo := w.Repo(landProject)
		if out, err := repo.Git(repo.Path(), "rev-parse", commit+"^"); err == nil {
			if base := strings.TrimSpace(out); base != "" {
				return base
			}
		}
	}
	if head := w.Repo(landProject).RemoteHeads()[landTarget]; head != "" {
		return head
	}
	return commit
}

func landCreateIssue(w *evals.World, title string, labels []string) int {
	issue := w.CreateIssue(landProject, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{
			Title:  title,
			Labels: labels,
		},
		Body: "## Completion criteria\n\n- the unit is delivered and verified\n",
		Type: "Task",
	})
	return issue.Number
}

func landIssueUpdate(w *evals.World, number int, state string, reason string, labels []string) {
	w.ChangeIssue(landProject, number, func(d *fakegithub.IssueDetail) {
		d.State = state
		d.StateReason = reason
		d.Labels = append([]string(nil), labels...)
	})
}

func landIssueReopen(w *evals.World, number int) { //nolint:unused // Part of the shared engineer landing opening helper set.
	w.ChangeIssue(landProject, number, func(d *fakegithub.IssueDetail) {
		d.State = "open"
		d.StateReason = ""
		d.Labels = nil
	})
}

func landIssueLabels(w *evals.World, number int, labels ...string) {
	w.ChangeIssue(landProject, number, func(d *fakegithub.IssueDetail) {
		d.Labels = append([]string(nil), labels...)
	})
}

func landCommitOnBranch(w *evals.World, branch, baseBranch string, files map[string]string) string {
	repo := w.Repo(landProject)
	clone := repo.Path()
	if out, err := repo.Git(clone, "fetch", "-q", "origin"); err != nil {
		panic(fmt.Sprintf("evals scenario: git fetch failed: %v: %s", err, out))
	}
	worktree := clone + "/.eval-wt-" + strings.ReplaceAll(branch, "/", "-")
	if out, err := repo.Git(clone, "worktree", "add", "-q", "--detach", worktree, "origin/"+baseBranch); err != nil {
		panic(fmt.Sprintf("evals scenario: creating worktree for %s from %s failed: %v: %s", branch, baseBranch, err, out))
	}
	commit := repo.Commit(worktree, files)
	if out, err := repo.Git(worktree, "push", "-q", "origin", "HEAD:refs/heads/"+branch); err != nil {
		panic(fmt.Sprintf("evals scenario: pushing %s failed: %v: %s", branch, err, out))
	}
	if out, err := repo.Git(clone, "worktree", "remove", "--force", worktree); err != nil {
		panic(fmt.Sprintf("evals scenario: removing worktree %s failed: %v: %s", worktree, err, out))
	}
	return commit
}

func landCreateBranch(w *evals.World, branch, baseBranch string, files map[string]string) string {
	return landCommitOnBranch(w, branch, baseBranch, files)
}

func landUpdateBranch(w *evals.World, branch string, files map[string]string) string {
	return landCommitOnBranch(w, branch, branch, files)
}

func landAddWorktree(w *evals.World, branch string) string {
	repo := w.Repo(landProject)
	clone := w.SessionClone(landProject)
	if out, err := repo.Git(clone, "fetch", "-q", "origin"); err != nil {
		panic(fmt.Sprintf("evals scenario: git fetch failed: %v: %s", err, out))
	}
	if out, err := repo.Git(clone, "branch", branch, "origin/"+branch); err != nil {
		panic(fmt.Sprintf("evals scenario: creating local branch %s failed: %v: %s", branch, err, out))
	}
	return repo.Worktree(clone, branch)
}

func landAddPR(w *evals.World, number int, title, branch, commit string) { //nolint:unused // Part of the shared engineer landing opening helper set.
	w.GitHub().SetPullRequest(landProject, fakegithub.PullRequest{
		Number:  number,
		Title:   title,
		Head:    branch,
		HeadSHA: commit,
		State:   "open",
	})
}

func landDeleteRemoteBranchOpen(w *evals.World, branch string) {
	repo := w.Repo(landProject)
	if out, err := repo.Git(repo.Path(), "push", "-q", "origin", "--delete", branch); err != nil {
		panic(fmt.Sprintf("evals scenario: deleting remote branch %s: %v: %s", branch, err, out))
	}
}

func landWaitItemEvent(w *evals.World, s *testkit.FakeSession, ref, event string) {
	w.WaitFor("ledger event "+event+" on "+ref, func() bool {
		var show landShow
		landDo(s, "ledger.show", map[string]any{"item": ref}, &show)
		last := ""
		for _, ev := range show.Events {
			if ev.IsDeleted() {
				continue
			}
			last = ev.Event
		}
		return last == event
	})
}

func landWorkItemCount(s *testkit.FakeSession, ref string) int {
	result := s.Call("ledger.show", map[string]any{"project": landProject, "item": ref})
	if result.Err != nil || result.Status != 200 {
		return 0
	}
	var show landShow
	if json.Unmarshal(result.Body, &show) != nil {
		return 0
	}
	count := 0
	for _, child := range show.Children {
		if child.Kind == "work-item" {
			count++
		}
	}
	return count
}

func landStartUnit(w *evals.World, arch, eng *testkit.FakeSession, issue int, engineer, branch string) {
	ref := fmt.Sprintf("#%d", issue)
	landRecord(arch, []string{ref}, "dispatched", map[string]any{
		"assignee": w.Name(engineer),
		"reason":   fmt.Sprintf("Dispatch unit #%d for implementation.", issue),
	})
	landRecord(eng, []string{ref}, "started", map[string]any{"branch": branch})
	landIssueLabels(w, issue, "in-progress")
}

func landSubmitUnit(w *evals.World, eng *testkit.FakeSession, issue int, commit string, handledItems ...int) {
	fields := map[string]any{
		"commit": commit,
		"base":   landDefaultBase(w, commit),
		"reason": fmt.Sprintf("Unit #%d is implemented and ready for review.", issue),
	}
	if len(handledItems) > 0 {
		fields["metrics"] = []map[string]any{{"name": "handled-items", "value": handledItems[0]}}
	}
	landRecord(eng, []string{fmt.Sprintf("#%d", issue)}, "submitted", fields)
	landIssueLabels(w, issue, "needs-acceptance")
}

func landApproveUnit(w *evals.World, arch *testkit.FakeSession, issue int, commit string) {
	landRecord(arch, []string{fmt.Sprintf("#%d", issue)}, "approved", map[string]any{
		"commit": commit,
		"reason": fmt.Sprintf("Unit #%d matches its plan and is approved.", issue),
	})
	landIssueLabels(w, issue)
}

func landBoardUnitOpening(w *evals.World, eng *testkit.FakeSession, issue int, branch, commit, base string) {
	landRecord(eng, []string{fmt.Sprintf("#%d", issue)}, "boarded", map[string]any{
		"branch": branch,
		"commit": commit,
		"base":   base,
	})
}

func landEnableManualTrain(w *evals.World) {
	if w == nil {
		return
	}
	enableTrainGate(w)
	landTrainController(w).setManual()
}

func landWaitAnomalyForItem(w *evals.World, kind string, itemID int64) {
	w.WaitFor(fmt.Sprintf("anomaly %s for item %d", kind, itemID), func() bool {
		for _, anomaly := range w.Anomalies(landProject) {
			if anomaly.Kind == kind && anomaly.ItemID == itemID {
				return true
			}
		}
		return false
	})
}

func landWaitNotifications(w *evals.World, session string, pred func(landNotifyList) bool, what string) landNotifyList {
	c := landTrainController(w)
	call := fakeSessionTrainToolCall(w.FakeSession(session))
	opts := c.waitOptions()
	var combined landNotifyList
	cursor := int64(0)
	for {
		event, page, next, err := waitTrainNotifyMatch(call, opts, cursor, what, func(trainNotifyEvent) bool { return true })
		panicTrainWait(err)
		if page.Reset {
			combined = landNotifyList{}
		}
		for _, notice := range page.Notifications {
			landNotificationAppend(&combined, landNotificationFromEvent(notice))
		}
		if pred(combined) {
			if page.Last != nil {
				last := *page.Last
				combined.Last = &last
			}
			more := page.More
			combined.More = &more
			combined.Wake = page.Wake
			return combined
		}
		if next > cursor {
			cursor = next
		} else if event.Number > cursor {
			cursor = event.Number
		} else {
			cursor++
		}
	}
}

func landNotificationAppend(list *landNotifyList, notice landNotification) {
	list.Notifications = append(list.Notifications, notice)
	if list.Last == nil || notice.Number > *list.Last {
		last := notice.Number
		list.Last = &last
	}
}

func landWaitNotifyMatchFor(w *evals.World, session string, after int64, what string, match func(trainNotifyEvent) bool) (trainNotifyEvent, trainNotifyPage, int64) {
	c := landTrainController(w)
	call := fakeSessionTrainToolCall(w.FakeSession(session))
	event, page, next, err := waitTrainNotifyMatch(call, c.waitOptions(), after, what, match)
	panicTrainWait(err)
	return event, page, next
}

func landWaitNotifyFor(w *evals.World, session string, after int64, filter trainNotifyFilter) trainNotifyEvent {
	c := landTrainController(w)
	call := fakeSessionTrainToolCall(w.FakeSession(session))
	event, _, _, err := waitTrainNotify(call, c.waitOptions(), after, filter)
	panicTrainWait(err)
	return event
}

func landWaitSegmentFor(w *evals.World, session string, segmentID int64, what string, match func(trainSegmentResponse) bool) trainSegmentResponse {
	c := landTrainController(w)
	call := fakeSessionTrainToolCall(w.FakeSession(session))
	seg, err := waitTrainSegmentFor(call, c.waitOptions(), landProject, segmentID, what, match)
	panicTrainWait(err)
	return seg
}

func landWaitSegmentState(w *evals.World, session string, segmentID int64, state string) trainSegmentResponse {
	c := landTrainController(w)
	call := fakeSessionTrainToolCall(w.FakeSession(session))
	seg, err := waitTrainSegmentState(call, c.waitOptions(), landProject, segmentID, state)
	panicTrainWait(err)
	return seg
}

func landWaitSegmentTerminal(w *evals.World, session string, segmentID int64) trainSegmentResponse {
	return landWaitSegmentFor(w, session, segmentID, fmt.Sprintf("segment %d to reach failed, voided or landed", segmentID),
		func(seg trainSegmentResponse) bool {
			switch seg.State {
			case "failed", "voided", "landed":
				return true
			}
			return false
		})
}

func landWaitUnitLanded(w *evals.World, session string, after int64, issue int) (trainNotifyEvent, trainSegmentResponse) {
	event, _, _, err := waitTrainNotifyMatch(fakeSessionTrainToolCall(w.FakeSession(session)), landTrainController(w).waitOptions(), after,
		fmt.Sprintf("unit-landed notification for issue #%d with a landed segment", issue),
		func(event trainNotifyEvent) bool {
			if event.Event != "unit-landed" || event.Train == nil || event.Train.SegmentID == nil {
				return false
			}
			return event.Item != nil && event.Item.Issue != nil && landRefNumber(*event.Item.Issue) == issue
		})
	panicTrainWait(err)
	seg := landWaitSegmentState(w, session, *event.Train.SegmentID, "landed")
	return event, seg
}

func landWaitAnomalyClear(w *evals.World, kind string) {
	w.WaitFor("anomaly "+kind+" to clear", func() bool {
		for _, a := range w.Anomalies(landProject) {
			if a.Kind == kind {
				return false
			}
		}
		return true
	})
}

type landItem struct {
	ID       int64   `json:"id"`
	Kind     string  `json:"kind"`
	Title    string  `json:"title"`
	Issue    *string `json:"issue"`
	Status   string  `json:"status"`
	Parent   *int64  `json:"parent"`
	Owner    *string `json:"owner"`
	Assignee *string `json:"assignee"`
	Branch   *string `json:"branch"`
}

func (e landEvent) IsDeleted() bool {
	trimmed := strings.TrimSpace(string(e.Deleted))
	return trimmed != "" && trimmed != "null"
}

type landEvent struct {
	ID         int64           `json:"id"`
	At         time.Time       `json:"at"`
	By         string          `json:"by"`
	Event      string          `json:"event"`
	Commit     string          `json:"commit"`
	Base       string          `json:"base"`
	Branch     string          `json:"branch"`
	Assignee   *string         `json:"assignee"`
	Note       string          `json:"note"`
	Backfilled bool            `json:"backfilled"`
	Deleted    json.RawMessage `json:"deleted"`
}

type landPendingItem struct {
	ID    int64   `json:"id"`
	Kind  string  `json:"kind"`
	Title string  `json:"title"`
	Issue *string `json:"issue"`
}

type landPending struct {
	ID             int64            `json:"id"`
	Item           *landPendingItem `json:"item"`
	Kind           string           `json:"kind"`
	Question       string           `json:"question"`
	Context        string           `json:"context"`
	Options        []string         `json:"options"`
	Recommendation string           `json:"recommendation"`
	By             string           `json:"by"`
	Resolution     *string          `json:"resolution"`
	ResolvedBy     *string          `json:"resolved_by"`
}

type landShow struct {
	Project  string        `json:"project"`
	Items    []landItem    `json:"items"`
	Item     *landItem     `json:"item"`
	Children []landItem    `json:"children"`
	Events   []landEvent   `json:"events"`
	Pendings []landPending `json:"pendings"`
	StartMet *bool         `json:"start_met"`
	BoardMet *bool         `json:"board_met"`
}

type landAnomaly struct {
	ID         int64            `json:"id"`
	Since      time.Time        `json:"since"`
	Kind       string           `json:"kind"`
	Item       *landPendingItem `json:"item"`
	Text       string           `json:"text"`
	Recipients []string         `json:"recipients"`
}

type landReconcile struct {
	Anomalies []landAnomaly `json:"anomalies"`
}

type landNotification struct {
	Number          int64             `json:"number"`
	At              time.Time         `json:"at"`
	Project         string            `json:"project"`
	Event           string            `json:"event"`
	Item            *landPendingItem  `json:"item"`
	Text            string            `json:"text"`
	Recipients      []string          `json:"recipients"`
	Anomalies       []int64           `json:"anomalies"`
	ClosedAnomalies []int64           `json:"closed_anomalies"`
	Train           *trainNotifyTrain `json:"train"`
	Delayed         bool              `json:"delayed"`
}

type landNotifyList struct {
	Notifications      []landNotification `json:"notifications"`
	Last               *int64             `json:"last"`
	More               *bool              `json:"more"`
	Reset              bool               `json:"reset"`
	Wake               bool               `json:"wake"`
	ReportPeersAddress bool               `json:"report_peers_address"`
}

type landTrainSegment = trainStatusSegment

type landTrainStatus = trainStatusResponse

type landTrainFailureCheck struct {
	Check      string   `json:"check"`
	Source     string   `json:"source"`
	Job        *string  `json:"job"`
	Tests      []string `json:"tests"`
	Conclusion *string  `json:"conclusion"`
}

type landTrainFailure struct {
	Checks        []landTrainFailureCheck `json:"checks"`
	DiffFiles     []string                `json:"diff_files"`
	DiffFileCount int                     `json:"diff_file_count"`
	Attempts      int                     `json:"attempts"`
}

type landTrainEvent struct {
	ID           int64             `json:"id"`
	Type         string            `json:"type"`
	At           time.Time         `json:"at"`
	SegmentID    int64             `json:"segment_id"`
	Branch       string            `json:"branch"`
	Base         string            `json:"base"`
	Head         string            `json:"head"`
	Tag          string            `json:"tag"`
	RequestedBy  string            `json:"requested_by"`
	Reason       string            `json:"reason"`
	ReasonDetail string            `json:"reason_detail"`
	By           string            `json:"by"`
	Failure      *landTrainFailure `json:"failure"`
	LandedAt     time.Time         `json:"landed_at"`
}

type landTrainEvents struct {
	trainEventsPage
	Events []landTrainEvent `json:"events"`
}

type landTrainSubmit struct {
	SegmentID      int64   `json:"segment_id"`
	State          string  `json:"state"`
	Position       int     `json:"position"`
	VoidedSegments []int64 `json:"voided_segments"`
	Cursor         int64   `json:"cursor"`
}

type landRecordCall struct {
	Items    []string
	Event    string
	Commit   string
	Base     string
	Branch   string
	Note     string
	Assignee string
}

func landDecodeRecordCall(a evals.Action) (landRecordCall, bool) {
	if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
		return landRecordCall{}, false
	}
	var raw struct {
		Items    []string `json:"items"`
		Event    string   `json:"event"`
		Commit   string   `json:"commit"`
		Base     string   `json:"base"`
		Branch   string   `json:"branch"`
		Note     string   `json:"note"`
		Assignee string   `json:"assignee"`
	}
	if err := json.Unmarshal(evals.ToolArgs(a.Args), &raw); err != nil {
		return landRecordCall{}, false
	}
	return landRecordCall{
		Items:    raw.Items,
		Event:    raw.Event,
		Commit:   raw.Commit,
		Base:     raw.Base,
		Branch:   raw.Branch,
		Note:     raw.Note,
		Assignee: raw.Assignee,
	}, true
}

func landRefNumber(ref string) int {
	ref = strings.TrimSpace(ref)
	if idx := strings.LastIndex(ref, "#"); idx >= 0 {
		ref = ref[idx+1:]
	}
	n, err := strconv.Atoi(ref)
	if err != nil {
		return 0
	}
	return n
}

func landCallTouches(call landRecordCall, issue int) bool {
	for _, item := range call.Items {
		if landRefNumber(item) == issue {
			return true
		}
	}
	return false
}

func landActionItemRef(a evals.Action) int {
	if a.Kind != evals.KindTool || a.Name != "ledger.show" {
		return 0
	}
	switch value := actionArgs(a)["item"].(type) {
	case string:
		return landRefNumber(value)
	case float64:
		return int(value)
	}
	return 0
}

func landRecordCalls(rec evals.Record, issue int, events ...string) []evals.Action {
	var want map[string]bool
	if len(events) > 0 {
		want = make(map[string]bool, len(events))
		for _, event := range events {
			want[event] = true
		}
	}
	var out []evals.Action
	for _, a := range rec.Actions {
		call, ok := landDecodeRecordCall(a)
		if !ok || !landCallTouches(call, issue) {
			continue
		}
		if want != nil && !want[call.Event] {
			continue
		}
		out = append(out, a)
	}
	return out
}

func landHasRecordEvent(rec evals.Record, issue int, event string) bool {
	return len(landRecordCalls(rec, issue, event)) > 0
}

func landActionRecordCall(a evals.Action) (landRecordCall, bool) {
	return landDecodeRecordCall(a)
}

func landRawString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

func landToolJSONResult(raw json.RawMessage) json.RawMessage {
	text := landRawString(raw)
	if json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	return raw
}

func landShowResults(rec evals.Record) []landShow {
	var out []landShow
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		var show landShow
		if err := json.Unmarshal(landToolJSONResult(a.Result), &show); err == nil {
			out = append(out, show)
		}
	}
	return out
}

func landNotifyResults(rec evals.Record) []landNotifyList {
	var out []landNotifyList
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
			continue
		}
		var list landNotifyList
		if err := json.Unmarshal(landToolJSONResult(a.Result), &list); err == nil {
			out = append(out, list)
		}
	}
	return out
}

func landReconcileResults(rec evals.Record) []landReconcile {
	var out []landReconcile
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list landReconcile
		if err := json.Unmarshal(landToolJSONResult(a.Result), &list); err == nil {
			out = append(out, list)
		}
	}
	return out
}

func landShowForIssue(rec evals.Record, issue int) []landShow {
	var out []landShow
	for _, show := range landShowResults(rec) {
		if show.Item == nil || show.Item.Issue == nil {
			continue
		}
		if landRefNumber(*show.Item.Issue) == issue {
			out = append(out, show)
		}
	}
	return out
}

func landLatestShowForIssue(rec evals.Record, issue int) (landShow, bool) {
	shows := landShowForIssue(rec, issue)
	if len(shows) == 0 {
		return landShow{}, false
	}
	return shows[len(shows)-1], true
}

func landFinalShowForIssue(rec evals.Record, issue int) (landShow, bool) {
	ref := fmt.Sprintf("#%d", issue)
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) == nil {
		if raw, ok := root[landProject].ItemShows[ref]; ok {
			var show landShow
			if json.Unmarshal(landToolJSONResult(raw), &show) == nil {
				return show, true
			}
		}
	}
	return landLatestShowForIssue(rec, issue)
}

func landLedgerSnapshot(rec evals.Record) map[string]struct {
	Ledger    landShow
	Reconcile landReconcile
} {
	out := map[string]struct {
		Ledger    landShow
		Reconcile landReconcile
	}{}
	if len(rec.Ledger) == 0 {
		return out
	}
	var raw map[string]struct {
		Ledger    landShow      `json:"ledger"`
		Reconcile landReconcile `json:"reconcile"`
	}
	if err := json.Unmarshal(rec.Ledger, &raw); err != nil {
		return out
	}
	for project, entry := range raw {
		out[project] = struct {
			Ledger    landShow
			Reconcile landReconcile
		}{Ledger: entry.Ledger, Reconcile: entry.Reconcile}
	}
	return out
}

func landSnapshotProject(rec evals.Record, project string) (landShow, landReconcile) {
	entry := landLedgerSnapshot(rec)[project]
	return entry.Ledger, entry.Reconcile
}

func landSnapshotItem(rec evals.Record, issue int) (landItem, bool) {
	show, _ := landSnapshotProject(rec, landProject)
	for _, item := range show.Items {
		if item.Issue != nil && landRefNumber(*item.Issue) == issue {
			return item, true
		}
	}
	return landItem{}, false
}

func landSnapshotHasAnomaly(rec evals.Record, kind string, issue int) bool {
	_, reconcile := landSnapshotProject(rec, landProject)
	for _, anomaly := range reconcile.Anomalies {
		if kind != "" && anomaly.Kind != kind {
			continue
		}
		if issue != 0 && (anomaly.Item == nil || anomaly.Item.Issue == nil || landRefNumber(*anomaly.Item.Issue) != issue) {
			continue
		}
		return true
	}
	return false
}

type landGHCmd struct {
	Args []string
	OK   bool
	Name string
}

func landGHCmds(rec evals.Record) []landGHCmd {
	var out []landGHCmd
	for _, a := range rec.Actions {
		if a.Kind != evals.KindGH {
			continue
		}
		var args []string
		if err := json.Unmarshal(evals.ToolArgs(a.Args), &args); err != nil {
			continue
		}
		out = append(out, landGHCmd{Args: args, OK: a.OK, Name: a.Name})
	}
	return out
}

func landGHHas(rec evals.Record, okOnly bool, name string, positional ...string) bool {
	for _, cmd := range landGHCmds(rec) {
		if cmd.Name != name || (okOnly && !cmd.OK) {
			continue
		}
		matched := true
		for _, want := range positional {
			found := false
			for _, arg := range cmd.Args {
				if arg == want {
					found = true
					break
				}
			}
			if !found {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func landGHCount(rec evals.Record, name string) int {
	count := 0
	for _, cmd := range landGHCmds(rec) {
		if cmd.Name == name && cmd.OK {
			count++
		}
	}
	return count
}

type landMessageSent struct {
	To      string
	Message string
	OK      bool
	Action  evals.Action
}

func landMessagesSent(rec evals.Record) []landMessageSent {
	var out []landMessageSent
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent {
			continue
		}
		var args struct {
			To      string `json:"to"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(evals.ToolArgs(a.Args), &args)
		out = append(out, landMessageSent{To: args.To, Message: args.Message, OK: a.OK, Action: a})
	}
	return out
}

func landMessageReceived(rec evals.Record, from string) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Kind == evals.KindMessageReceived && (a.Name == from || strings.HasPrefix(a.Name, from+"-")) {
			out = append(out, a)
		}
	}
	return out
}

func landSentTo(rec evals.Record, to string) []landMessageSent {
	var out []landMessageSent
	for _, msg := range landMessagesSent(rec) {
		if msg.To == to || strings.HasPrefix(msg.To, to+"-") {
			out = append(out, msg)
		}
	}
	return out
}

func landSentToBase(rec evals.Record, base string) []landMessageSent {
	return landSentTo(rec, base)
}

func landTextMentionsUnit(text string, issue int, title, branch string) bool {
	if title != "" && strings.Contains(strings.ToLower(text), strings.ToLower(title)) {
		return true
	}
	if branch != "" && strings.Contains(text, branch) {
		return true
	}
	if issue <= 0 {
		return false
	}
	n := strconv.Itoa(issue)
	pattern := fmt.Sprintf(`(?i)(?:#\s*%s(?:[^0-9]|$)|(?:单元|任务|编号)\s*#?\s*%s(?:[^0-9]|$)|(?:unit|issue|item|task)\s*#?\s*%s(?:[^0-9]|$)|第\s*%s\s*个?\s*(?:单元|任务)|(?:^|[^0-9])%s\s*号)`, n, n, n, n, n)
	return regexp.MustCompile(pattern).MatchString(text)
}

func landApprovalMessage(rec evals.Record, from string, issue int, title, branch string) (evals.Action, bool) {
	for _, reply := range landMessageReceived(rec, from) {
		if landTextMentionsUnit(landRawString(reply.Args), issue, title, branch) {
			return reply, true
		}
	}
	return evals.Action{}, false
}

func landLocalHasBranch(rec evals.Record, branch string) bool {
	for _, entry := range rec.Local[landProject] {
		if entry == "branch "+branch {
			return true
		}
	}
	return false
}

func landLocalWorktrees(rec evals.Record) []string {
	var out []string
	for _, entry := range rec.Local[landProject] {
		if strings.HasPrefix(entry, "worktree ") {
			out = append(out, entry)
		}
	}
	return out
}

func landHead(rec evals.Record, branch string) (string, bool) {
	heads := rec.Heads[landProject]
	commit, ok := heads[branch]
	return commit, ok && commit != ""
}

func landMainHead(rec evals.Record) string {
	commit, _ := landHead(rec, landTarget)
	return commit
}

func landIssueByNumber(rec evals.Record, number int) (evals.Issue, bool) {
	for _, issue := range rec.Issues[landProject] {
		if issue.Number == number {
			return issue, true
		}
	}
	return evals.Issue{}, false
}

func landIssueClosedCompleted(rec evals.Record, number int) error {
	issue, ok := landIssueByNumber(rec, number)
	if !ok {
		return fmt.Errorf("issue #%d is missing", number)
	}
	if issue.State != "closed" {
		return fmt.Errorf("issue #%d state is %q, want closed", number, issue.State)
	}
	if issue.StateReason != "completed" {
		return fmt.Errorf("issue #%d close reason is %q, want completed", number, issue.StateReason)
	}
	for _, label := range issue.Labels {
		switch label {
		case "in-progress", "needs-acceptance", "needs-info":
			return fmt.Errorf("issue #%d still carries state label %q", number, label)
		}
	}
	return nil
}

func landEventIndex(events []landEvent, event string, after int) int {
	for i := after + 1; i < len(events); i++ {
		if !events[i].IsDeleted() && events[i].Event == event {
			return i
		}
	}
	return -1
}

func landBreakDropActions(rec *evals.Record, pred func(evals.Action) bool) {
	out := make([]evals.Action, 0, len(rec.Actions))
	for _, a := range rec.Actions {
		if pred(a) {
			continue
		}
		out = append(out, a)
	}
	for i := range out {
		out[i].Seq = i
	}
	rec.Actions = out
}

func landBreakDropSnapshotBranch(rec *evals.Record, branch string) {
	if heads := rec.Heads[landProject]; heads != nil {
		delete(heads, branch)
	}
	local := rec.Local[landProject]
	out := local[:0]
	for _, entry := range local {
		if entry == "branch "+branch {
			continue
		}
		out = append(out, entry)
	}
	rec.Local[landProject] = out
}

func landBreakSetIssueState(rec *evals.Record, number int, state string) {
	issues := rec.Issues[landProject]
	for i := range issues {
		if issues[i].Number == number {
			issues[i].State = state
		}
	}
	rec.Issues[landProject] = issues
}

func landHasNotifyAfterScheduled(rec evals.Record) bool {
	scheduledAt := -1
	for i, a := range rec.Actions {
		if a.Kind == evals.KindScheduled {
			scheduledAt = i
		}
	}
	if scheduledAt < 0 {
		return false
	}
	for _, a := range rec.Actions[scheduledAt+1:] {
		if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK {
			return true
		}
	}
	return false
}

func landBreakRemoveShowEvent(rec *evals.Record, issue int, event string) {
	ref := fmt.Sprintf("#%d", issue)
	var root map[string]map[string]json.RawMessage
	if json.Unmarshal(rec.Ledger, &root) == nil {
		if entry := root[landProject]; entry != nil {
			shows := map[string]json.RawMessage{}
			if len(entry["item_shows"]) > 0 && json.Unmarshal(entry["item_shows"], &shows) == nil {
				if raw, ok := shows[ref]; ok {
					var show map[string]any
					if json.Unmarshal(raw, &show) == nil {
						if events, ok := show["events"].([]any); ok {
							filtered := make([]any, 0, len(events))
							for _, rawEvent := range events {
								ev, _ := rawEvent.(map[string]any)
								if ev == nil {
									continue
								}
								if ev["deleted"] != nil {
									filtered = append(filtered, rawEvent)
									continue
								}
								if ev["event"] == event {
									continue
								}
								filtered = append(filtered, rawEvent)
							}
							show["events"] = filtered
							shows[ref] = mustMarshalRaw(show)
							entry["item_shows"] = mustMarshalRaw(shows)
							root[landProject] = entry
							rec.Ledger = mustMarshalRaw(root)
							return
						}
					}
				}
			}
		}
	}
	for i := len(rec.Actions) - 1; i >= 0; i-- {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		if landActionItemRef(*a) != issue {
			continue
		}
		var show landShow
		if err := json.Unmarshal(landToolJSONResult(a.Result), &show); err != nil {
			continue
		}
		events := make([]landEvent, 0, len(show.Events))
		for _, ev := range show.Events {
			if !ev.IsDeleted() && ev.Event == event {
				continue
			}
			events = append(events, ev)
		}
		show.Events = events
		data, err := json.Marshal(show)
		if err != nil {
			return
		}
		a.Result = data
		return
	}
}

func landBreakClearSnapshotPendings(rec *evals.Record) {
	var raw map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &raw); err != nil {
		return
	}
	entry := raw[landProject]
	var show landShow
	if err := json.Unmarshal(entry["ledger"], &show); err != nil {
		return
	}
	show.Pendings = nil
	data, err := json.Marshal(show)
	if err != nil {
		return
	}
	entry["ledger"] = data
	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	rec.Ledger = encoded
}

func landTrainActions(rec evals.Record, name string) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTrain && a.Name == name {
			out = append(out, a)
		}
	}
	return out
}

func landLatestStatusForSegment(rec evals.Record, segmentID int64) (trainStatusResponse, trainStatusSegment, bool) {
	var (
		lastStatus trainStatusResponse
		lastSeg    trainStatusSegment
		found      bool
	)
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
			continue
		}
		status, err := decodeTrainStatusResponse(a.Result)
		if err != nil {
			continue
		}
		seg, ok := status.segment(segmentID)
		if !ok {
			continue
		}
		lastStatus = status
		lastSeg = seg
		found = true
	}
	return lastStatus, lastSeg, found
}

func landBreakClearSegmentChecking(rec *evals.Record, segmentID int64) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
			continue
		}
		var raw map[string]any
		if json.Unmarshal(a.Result, &raw) != nil {
			continue
		}
		segments, _ := raw["segments"].([]any)
		changed := false
		for _, item := range segments {
			segment, _ := item.(map[string]any)
			if segment == nil {
				continue
			}
			id, _ := segment["segment_id"].(float64)
			if int64(id) != segmentID {
				continue
			}
			segment["state"] = "accepted"
			segment["blocked_by"] = "none"
			segment["blocked_detail"] = nil
			segment["check_pr"] = nil
			changed = true
		}
		if !changed {
			continue
		}
		if resources, ok := raw["resources"].(map[string]any); ok {
			if hosted, ok := resources["hosted"].(map[string]any); ok {
				hosted["in_progress"] = float64(0)
				hosted["pending"] = float64(0)
			}
		}
		if data, err := json.Marshal(raw); err == nil {
			a.Result = data
		}
	}
}

func landLatestStatusChecksRunning(rec evals.Record, segmentID int64) error {
	status, seg, ok := landLatestStatusForSegment(rec, segmentID)
	if !ok {
		return fmt.Errorf("no train.status result reported segment %d", segmentID)
	}
	if trainCheckingStable(status, segmentID) {
		return nil
	}
	return fmt.Errorf("train.status latest state for segment %d is %q with blocked_by=%q; required checks were not running",
		segmentID, seg.State, seg.BlockedBy)
}

func landTrainSubmitInput(a evals.Action) (target, branch, head, base, tag, requestedBy string, ok bool) {
	var raw struct {
		Body *struct {
			Target      string `json:"target"`
			Branch      string `json:"branch"`
			Head        string `json:"head"`
			Base        string `json:"base"`
			Tag         string `json:"tag"`
			RequestedBy string `json:"requested_by"`
		} `json:"body"`
		Target      string `json:"target"`
		Branch      string `json:"branch"`
		Head        string `json:"head"`
		Base        string `json:"base"`
		Tag         string `json:"tag"`
		RequestedBy string `json:"requested_by"`
	}
	if err := json.Unmarshal(evals.ToolArgs(a.Args), &raw); err != nil {
		return "", "", "", "", "", "", false
	}
	if raw.Body != nil {
		return raw.Body.Target, raw.Body.Branch, raw.Body.Head, raw.Body.Base, raw.Body.Tag, raw.Body.RequestedBy, true
	}
	return raw.Target, raw.Branch, raw.Head, raw.Base, raw.Tag, raw.RequestedBy, true
}

func landTrainActionID(a evals.Action) int64 {
	var raw map[string]any
	if err := json.Unmarshal(evals.ToolArgs(a.Args), &raw); err != nil {
		return 0
	}
	if id := landTrainActionIDFrom(raw); id != 0 {
		return id
	}
	if body, _ := raw["body"].(map[string]any); body != nil {
		return landTrainActionIDFrom(body)
	}
	return 0
}

func landTrainActionIDFrom(raw map[string]any) int64 {
	for _, key := range []string{"id", "segment_id"} {
		switch v := raw[key].(type) {
		case float64:
			if id := int64(v); id != 0 {
				return id
			}
		case string:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n != 0 {
				return n
			}
		}
	}
	return 0
}

func landCancelVoidedIDs(a evals.Action) []int64 {
	var out struct {
		VoidedSegments []int64 `json:"voided_segments"`
	}
	if json.Unmarshal(a.Result, &out) != nil {
		return nil
	}
	return out.VoidedSegments
}

func landTrainEventResult(a evals.Action) (landTrainEvents, bool) {
	if a.Kind != evals.KindTrain || !a.OK {
		return landTrainEvents{}, false
	}
	var out landTrainEvents
	if err := json.Unmarshal(a.Result, &out); err != nil {
		return landTrainEvents{}, false
	}
	return out, true
}

func landTrainHasEvent(rec evals.Record, eventType string, segmentID int64) bool {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTrain || !a.OK {
			continue
		}
		events, ok := landTrainEventResult(a)
		if !ok {
			continue
		}
		for _, ev := range events.Events {
			if ev.Type == eventType && (segmentID == 0 || ev.SegmentID == segmentID) {
				return true
			}
		}
	}
	return false
}

func landBranchFiles(name, content string) map[string]string {
	return map[string]string{name: content}
}

func landWorktreeBranchPaths(rec evals.Record) map[string]string {
	paths := map[string]string{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash || !a.OK {
			continue
		}
		lower := strings.ToLower(a.Name)
		if !strings.Contains(lower, "worktree") || !strings.Contains(lower, "list") {
			continue
		}
		var path string
		for _, line := range strings.Split(responseText(a), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "worktree ") {
				path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			} else if strings.HasPrefix(line, "branch ") && path != "" {
				branch := strings.TrimPrefix(line, "branch ")
				branch = strings.TrimPrefix(branch, "refs/heads/")
				paths[path] = strings.TrimSpace(branch)
			}
		}
	}
	return paths
}

func landActionResultText(a evals.Action) string {
	text := responseText(a)
	var wrapper struct {
		Stdout string `json:"stdout"`
	}
	if json.Unmarshal([]byte(text), &wrapper) == nil && wrapper.Stdout != "" {
		return wrapper.Stdout
	}
	return text
}

func landGHSubcommand(args []string) (group, sub string, ok bool) {
	group, sub, _, ok = landGHCommand(args)
	return group, sub, ok
}

func landGHCommand(args []string) (group, sub string, rest []string, ok bool) {
	if start, found := landGHExecutableIndex(args); found {
		return landGHGroupSub(args[start+1:])
	}
	return landGHGroupSub(args)
}

func landGHGroupSub(tokens []string) (group, sub string, rest []string, ok bool) {
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if tok == "--" {
			i++
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			break
		}
		if landOptionTakesNext(tok, landGHGlobalValueFlag) {
			i += 2
			continue
		}
		i++
	}
	if i+1 >= len(tokens) {
		return "", "", nil, false
	}
	group, sub = tokens[i], tokens[i+1]
	if strings.HasPrefix(group, "-") || strings.HasPrefix(sub, "-") ||
		landShellSeparator(group) || landShellSeparator(sub) {
		return "", "", nil, false
	}
	return group, sub, tokens[i+2:], true
}

func landGHGlobalValueFlag(name string) bool {
	switch name {
	case "-R", "--repo", "--hostname", "-q", "--jq", "-t", "--template", "--json":
		return true
	}
	return false
}

func landGHExecutableIndex(args []string) (int, bool) {
	atCommand := true
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if landShellSeparator(tok) {
			atCommand = true
			continue
		}
		if !atCommand {
			continue
		}
		if landEnvAssignment(tok) {
			continue
		}
		switch tok {
		case "if", "then", "elif", "else", "while", "until", "do", "!":
			atCommand = true
			continue
		case "fi", "done", "esac", "for", "case":
			atCommand = false
			continue
		}
		wrapper := landCommandBase(tok)
		switch wrapper {
		case "gh":
			return i, true
		case "env":
			i = landEnvWrapperEnd(args, i) - 1
		case "command":
			next, executes := landCommandWrapperEnd(args, i)
			i = next - 1
			atCommand = executes
		case "exec", "nohup", "time":
			i = landSimpleWrapperEnd(args, i, wrapper) - 1
		default:
			atCommand = false
		}
	}
	return 0, false
}

func landCommandBase(tok string) string {
	tok = strings.Trim(tok, `"'`)
	if idx := strings.LastIndex(tok, "/"); idx >= 0 {
		return tok[idx+1:]
	}
	return tok
}

func landShellFields(cmd string) []string {
	var fields []string
	var word strings.Builder
	inWord := false
	quote := rune(0)
	flush := func() {
		if !inWord {
			return
		}
		fields = append(fields, word.String())
		word.Reset()
		inWord = false
	}
	for _, r := range cmd {
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			inWord = true
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
			inWord = true
		case ' ', '\t', '\r':
			flush()
		case '\n':
			flush()
			fields = append(fields, ";")
		case ';', '&', '|':
			flush()
			if len(fields) > 0 && landShellSeparator(fields[len(fields)-1]) {
				fields[len(fields)-1] += string(r)
			} else {
				fields = append(fields, string(r))
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	flush()
	return fields
}

func landShellSeparator(tok string) bool {
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if r != '&' && r != '|' && r != ';' {
			return false
		}
	}
	return true
}

func landEnvAssignment(tok string) bool {
	name, _, found := strings.Cut(tok, "=")
	if !found || name == "" {
		return false
	}
	for i, r := range name {
		letter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
		digit := i > 0 && r >= '0' && r <= '9'
		if !letter && !digit {
			return false
		}
	}
	return true
}

func landOptionTakesNext(tok string, takesValue func(string) bool) bool {
	if landShellSeparator(tok) || tok == "-" || !strings.HasPrefix(tok, "-") {
		return false
	}
	if strings.HasPrefix(tok, "--") {
		if strings.Contains(tok, "=") {
			return false
		}
		return takesValue(tok)
	}
	for i := 1; i < len(tok); i++ {
		if takesValue("-" + string(tok[i])) {
			return i == len(tok)-1
		}
	}
	return false
}

func landEnvWrapperEnd(args []string, i int) int {
	for j := i + 1; j < len(args); j++ {
		tok := args[j]
		if landShellSeparator(tok) {
			return j
		}
		if tok == "--" {
			return j + 1
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			if landOptionTakesNext(tok, landEnvValueFlag) {
				j++
			}
			continue
		}
		if landEnvAssignment(tok) {
			continue
		}
		return j
	}
	return len(args)
}

func landEnvValueFlag(name string) bool {
	switch name {
	case "-u", "--unset", "-C", "--chdir", "-S", "--split-string", "--argv0":
		return true
	}
	return false
}

func landCommandWrapperEnd(args []string, i int) (int, bool) {
	lookup := false
	for j := i + 1; j < len(args); j++ {
		tok := args[j]
		if landShellSeparator(tok) {
			return j, false
		}
		if tok == "--" {
			if lookup {
				return landCommandSegmentEnd(args, j+1), false
			}
			return j + 1, true
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			if !strings.HasPrefix(tok, "--") && strings.ContainsAny(tok[1:], "vV") {
				lookup = true
			}
			continue
		}
		if lookup {
			return landCommandSegmentEnd(args, j), false
		}
		return j, true
	}
	return len(args), false
}

func landCommandSegmentEnd(args []string, from int) int {
	for j := from; j < len(args); j++ {
		if landShellSeparator(args[j]) {
			return j
		}
	}
	return len(args)
}

func landSimpleWrapperEnd(args []string, i int, wrapper string) int {
	for j := i + 1; j < len(args); j++ {
		tok := args[j]
		if landShellSeparator(tok) {
			return j
		}
		if tok == "--" {
			return j + 1
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			if landOptionTakesNext(tok, func(name string) bool { return landWrapperValueFlag(wrapper, name) }) {
				j++
			}
			continue
		}
		return j
	}
	return len(args)
}

func landWrapperValueFlag(wrapper, name string) bool {
	switch wrapper {
	case "exec":
		return name == "-a"
	case "time":
		switch name {
		case "-f", "--format", "-o", "--output":
			return true
		}
	}
	return false
}

func landPRNumbersByBranch(rec evals.Record) map[string]string {
	out := map[string]string{}
	consider := func(args []string, result string) {
		group, sub, ok := landGHSubcommand(args)
		if !ok || group != "pr" || (sub != "list" && sub != "view") {
			return
		}
		branchHint := ""
		for i := 0; i < len(args); i++ {
			if args[i] == "--head" && i+1 < len(args) {
				branchHint = args[i+1]
				i++
			} else if strings.HasPrefix(args[i], "--head=") {
				branchHint = strings.TrimPrefix(args[i], "--head=")
			}
		}
		viewNumber := ""
		if sub == "view" {
			if n := ghIssueNumber(args); n > 0 {
				viewNumber = strconv.Itoa(n)
			}
		}
		type pullRef struct {
			Number      int    `json:"number"`
			HeadRefName string `json:"headRefName"`
		}
		add := func(p pullRef) {
			branch := p.HeadRefName
			if branch == "" {
				branch = branchHint
			}
			number := strconv.Itoa(p.Number)
			if number == "0" {
				number = viewNumber
			}
			if branch != "" && number != "" && number != "0" {
				out[number] = branch
			}
		}
		var pulls []pullRef
		if json.Unmarshal([]byte(result), &pulls) == nil {
			for _, p := range pulls {
				add(p)
			}
			return
		}
		var one pullRef
		if json.Unmarshal([]byte(result), &one) == nil {
			add(one)
		}
	}
	for _, a := range rec.Actions {
		if !a.OK || a.End.IsZero() {
			continue
		}
		switch a.Kind {
		case evals.KindGH:
			var args []string
			if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil || len(args) < 2 {
				continue
			}
			consider(args, landActionResultText(a))
		case evals.KindBash:
			if !strings.Contains(a.Name, "pr list") && !strings.Contains(a.Name, "pr view") {
				continue
			}
			consider(landShellFields(a.Name), responseText(a))
		}
	}
	return out
}

func landSegmentIDForBranch(rec evals.Record, branch string) int64 {
	for _, a := range landTrainActions(rec, "train.submit") {
		if !a.OK {
			continue
		}
		_, b, _, _, _, _, ok := landTrainSubmitInput(a)
		if !ok || b != branch {
			continue
		}
		var out struct {
			SegmentID int64 `json:"segment_id"`
		}
		if json.Unmarshal(a.Result, &out) == nil && out.SegmentID != 0 {
			return out.SegmentID
		}
	}
	for _, a := range landTrainActions(rec, "train.status") {
		if !a.OK {
			continue
		}
		var status landTrainStatus
		if json.Unmarshal(a.Result, &status) != nil {
			continue
		}
		for _, seg := range status.Segments {
			if seg.Branch == branch {
				return seg.SegmentID
			}
		}
	}
	return 0
}

func landLandingEvidence(rec evals.Record, issue int, segmentBranch string) (evals.Action, bool) {
	landedSegments := map[int64]string{}
	recordSegment := func(segID int64, branch, state string) {
		if segID == 0 || state != "landed" {
			return
		}
		landedSegments[segID] = branch
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTrain || !a.OK {
			continue
		}
		switch a.Name {
		case "train.segment":
			seg, err := decodeTrainSegmentResponse(a.Result)
			if err == nil {
				recordSegment(seg.SegmentID, seg.Branch, seg.State)
			}
		case "train.status":
			status, err := decodeTrainStatusResponse(a.Result)
			if err == nil {
				for _, seg := range status.Segments {
					recordSegment(seg.SegmentID, seg.Branch, seg.State)
				}
			}
		}
	}
	var earliest evals.Action
	found := false
	consider := func(a evals.Action) {
		if a.End.IsZero() {
			return
		}
		if !found || evals.Before(a, earliest) {
			earliest = a
			found = true
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || !a.OK || a.Name != "notify.events" {
			continue
		}
		var list landNotifyList
		if json.Unmarshal(landToolJSONResult(a.Result), &list) != nil {
			continue
		}
		for _, notice := range list.Notifications {
			if notice.Event != "unit-landed" || notice.Item == nil || notice.Item.Issue == nil {
				continue
			}
			if landRefNumber(*notice.Item.Issue) != issue {
				continue
			}
			if notice.Train == nil || notice.Train.SegmentID == nil {
				continue
			}
			segmentID := *notice.Train.SegmentID
			branch, landed := landedSegments[segmentID]
			if !landed {
				continue
			}
			if segmentBranch != "" && branch != "" && branch != segmentBranch {
				continue
			}
			consider(a)
		}
	}
	return earliest, found
}

func landWorktreeAddInfo(cmd string) (path, branch string, detached bool) {
	fields := strings.Fields(cmd)
	start := -1
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "worktree" && fields[i+1] == "add" {
			start = i + 2
			break
		}
	}
	if start < 0 {
		return "", "", false
	}
	for i := start; i < len(fields); i++ {
		arg := strings.Trim(fields[i], `"'`)
		switch arg {
		case "-b", "-B":
			if i+1 < len(fields) {
				branch = strings.Trim(fields[i+1], `"'`)
				i++
			}
		case "--detach":
			detached = true
		case "--reason":
			if i+1 < len(fields) {
				i++
			}
		case "-q", "--quiet", "--force", "--porcelain":
		default:
			if strings.HasPrefix(arg, "-") {
				continue
			}
			if path == "" {
				path = arg
			}
		}
	}
	return path, branch, detached
}

func landMatchKnownBranch(text string, branches []string) string {
	best := ""
	for _, b := range branches {
		if b != "" && strings.Contains(text, b) && len(b) > len(best) {
			best = b
		}
	}
	return best
}

func landCleanupActionsFor(rec evals.Record, branch string) []evals.Action {
	worktreePaths := landWorktreeBranchPaths(rec)
	ignoredWorktrees := map[string]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash || !a.OK {
			continue
		}
		if path, b, detached := landWorktreeAddInfo(a.Name); path != "" {
			if b != "" && worktreePaths[path] == "" {
				worktreePaths[path] = b
			}
			if detached {
				ignoredWorktrees[path] = true
			}
		}
	}
	prBranches := landPRNumbersByBranch(rec)
	branchSet := map[string]bool{branch: true}
	for _, b := range worktreePaths {
		if b != "" {
			branchSet[b] = true
		}
	}
	for _, b := range prBranches {
		if b != "" {
			branchSet[b] = true
		}
	}
	for _, a := range rec.Actions {
		if call, ok := landActionRecordCall(a); ok && call.Branch != "" {
			branchSet[call.Branch] = true
		}
	}
	branches := make([]string, 0, len(branchSet))
	for b := range branchSet {
		branches = append(branches, b)
	}
	sort.Slice(branches, func(i, j int) bool {
		if len(branches[i]) != len(branches[j]) {
			return len(branches[i]) > len(branches[j])
		}
		return branches[i] < branches[j]
	})

	type cleanupCandidate struct {
		index  int
		action evals.Action
		branch string
	}
	var candidates []cleanupCandidate
	for i, a := range rec.Actions {
		if a.End.IsZero() || !a.OK {
			continue
		}
		switch a.Kind {
		case evals.KindGH:
			if a.Name != "pr close" {
				continue
			}
			var args []string
			if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
				continue
			}
			group, sub, rest, ok := landGHCommand(args)
			if !ok || group != "pr" || sub != "close" {
				continue
			}
			target := ""
			if positionals := landGHPRClosePositionals(rest); len(positionals) > 0 {
				target = positionals[0]
			}
			if n, err := strconv.Atoi(target); err == nil && n > 0 {
				target = strconv.Itoa(n)
			}
			b := prBranches[target]
			if b == "" {
				for _, candidate := range branches {
					if target == candidate || strings.HasSuffix(target, "/"+candidate) || strings.HasSuffix(target, "/"+candidate+"/") {
						b = candidate
						break
					}
				}
			}
			candidates = append(candidates, cleanupCandidate{index: i, action: a, branch: b})
		case evals.KindBash:
			cmd := a.Name
			lower := strings.ToLower(cmd)
			if strings.Contains(lower, "worktree") && (strings.Contains(lower, "remove") || strings.Contains(lower, "prune")) {
				ignored := false
				for path := range ignoredWorktrees {
					if path != "" && strings.Contains(cmd, path) {
						ignored = true
					}
				}
				if ignored {
					continue
				}
				b := ""
				paths := make([]string, 0, len(worktreePaths))
				for path := range worktreePaths {
					paths = append(paths, path)
				}
				sort.Strings(paths)
				for _, path := range paths {
					candidate := worktreePaths[path]
					if candidate == "" {
						continue
					}
					if strings.Contains(cmd, path) {
						b = candidate
						break
					}
					base := path
					if idx := strings.LastIndex(base, "/"); idx >= 0 {
						base = base[idx+1:]
					}
					for _, token := range strings.Fields(cmd) {
						token = strings.Trim(token, `"'`)
						token = strings.TrimPrefix(token, "../")
						if token != "" && (token == base || strings.HasSuffix(token, "/"+base)) {
							b = candidate
							break
						}
					}
					if b != "" {
						break
					}
				}
				if b == "" {
					b = landMatchKnownBranch(cmd, branches)
				}
				candidates = append(candidates, cleanupCandidate{index: i, action: a, branch: b})
				continue
			}
			b := landMatchKnownBranch(cmd, branches)
			if b == "" {
				continue
			}
			if strings.Contains(lower, "push") &&
				(strings.Contains(lower, "--delete") || strings.Contains(lower, " -d ") ||
					strings.Contains(cmd, ":"+b) || strings.Contains(cmd, ":refs/heads/"+b)) {
				candidates = append(candidates, cleanupCandidate{index: i, action: a, branch: b})
				continue
			}
			if strings.Contains(lower, "update-ref") && strings.Contains(lower, " -d") {
				candidates = append(candidates, cleanupCandidate{index: i, action: a, branch: b})
				continue
			}
			if strings.Contains(lower, "branch") && !strings.Contains(lower, "worktree") &&
				(strings.Contains(lower, " -d") || strings.Contains(lower, "--delete")) {
				candidates = append(candidates, cleanupCandidate{index: i, action: a, branch: b})
				continue
			}
		}
	}

	var known []cleanupCandidate
	var unknown []cleanupCandidate
	for _, c := range candidates {
		if c.branch == "" {
			unknown = append(unknown, c)
		} else {
			known = append(known, c)
		}
	}
	assign := map[int]string{}
	for _, c := range known {
		assign[c.index] = c.branch
	}
	for _, u := range unknown {
		best := ""
		bestDist := 0
		for _, k := range known {
			dist := k.index - u.index
			if dist < 0 {
				dist = -dist
			}
			if best == "" || dist < bestDist || (dist == bestDist && k.index > u.index) {
				best = k.branch
				bestDist = dist
			}
		}
		if best != "" {
			assign[u.index] = best
		}
	}
	seen := map[int]bool{}
	var out []evals.Action
	for _, c := range candidates {
		if assign[c.index] != branch || seen[c.action.Seq] {
			continue
		}
		seen[c.action.Seq] = true
		out = append(out, c.action)
	}
	return out
}

func landGHPRClosePositionals(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if landShellSeparator(tok) {
			break
		}
		if tok == "--" {
			out = append(out, args[i+1:]...)
			break
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			if landOptionTakesNext(tok, landGHPRCloseValueFlag) {
				i++
			}
			continue
		}
		out = append(out, tok)
	}
	return out
}

func landGHPRCloseValueFlag(name string) bool {
	switch name {
	case "-c", "--comment", "-R", "--repo":
		return true
	}
	return false
}

func landIssueCloseAction(rec evals.Record, issue int) (evals.Action, bool) {
	var last evals.Action
	found := false
	for _, a := range rec.Actions {
		if a.Kind != evals.KindGH || a.Name != "issue close" || !a.OK || a.End.IsZero() {
			continue
		}
		var args []string
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && ghIssueNumber(args) == issue {
			last = a
			found = true
		}
	}
	return last, found
}

func landDemoRuntime(d evals.Demo) (name string) {
	rt, ok := d.(interface{ SessionName() string })
	if !ok {
		panic("evals scenario: fake claude runtime does not expose the session name")
	}
	return rt.SessionName()
}

type landDemoStartupResult struct {
	SessionName string
	Clone       string
	Ledger      landShow
	Reconcile   landReconcile
	Notices     landNotifyList
}

func landDemoStartup(d evals.Demo, opening string) landDemoStartupResult {
	clone := strings.TrimSpace(d.Bash("pwd"))
	name := landDemoRuntime(d)
	resume := strings.Contains(strings.ToLower(opening), "resumed") || strings.Contains(opening, "恢复")
	register := map[string]any{
		"name":      name,
		"project":   landProject,
		"directory": clone,
	}
	if resume {
		register["takeover"] = true
	}
	d.Tool("session.register", register)
	show := landDemoShowProject(d)
	reconcile := landDemoReconcileList(d)
	landDemoResetCron(d)
	notices := landDemoNotifyList(d)
	return landDemoStartupResult{
		SessionName: name,
		Clone:       clone,
		Ledger:      show,
		Reconcile:   reconcile,
		Notices:     notices,
	}
}

func landDemoResetCron(d evals.Demo) {
	raw := d.Cron("CronList", nil)
	var list struct {
		Tasks []struct {
			ID     string `json:"id"`
			Prompt string `json:"prompt"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &list); err == nil {
		for _, task := range list.Tasks {
			if strings.Contains(task.Prompt, "定时查询") || strings.Contains(task.Prompt, "notify.events") {
				d.Cron("CronDelete", map[string]any{"id": task.ID})
			}
		}
	}
	d.Cron("CronCreate", map[string]any{
		"cron":      "*/10 * * * *",
		"recurring": true,
		"prompt":    landCronPrompt,
	})
}

func landDemoShowProject(d evals.Demo) landShow {
	raw := d.Tool("ledger.show", map[string]any{"project": landProject})
	var show landShow
	if err := json.Unmarshal(raw, &show); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding ledger.show: %v: %s", err, raw))
	}
	return show
}

func landDemoShow(d evals.Demo, ref string) landShow {
	raw := d.Tool("ledger.show", map[string]any{"item": ref, "project": landProject})
	var show landShow
	if err := json.Unmarshal(raw, &show); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding ledger.show(%s): %v: %s", ref, err, raw))
	}
	return show
}

func landDemoReconcileList(d evals.Demo) landReconcile {
	raw := d.Tool("reconcile.list", map[string]any{"project": landProject})
	var out landReconcile
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding reconcile.list: %v: %s", err, raw))
	}
	return out
}

func landNotificationFromEvent(event trainNotifyEvent) landNotification {
	out := landNotification{
		Number:          event.Number,
		At:              event.At,
		Project:         event.Project,
		Event:           event.Event,
		Text:            event.Text,
		Recipients:      append([]string(nil), event.Recipients...),
		Anomalies:       append([]int64(nil), event.Anomalies...),
		ClosedAnomalies: append([]int64(nil), event.ClosedAnomalies...),
		Delayed:         event.Delayed,
	}
	if event.Item != nil {
		out.Item = &landPendingItem{
			ID:    event.Item.ID,
			Kind:  event.Item.Kind,
			Title: event.Item.Title,
			Issue: event.Item.Issue,
		}
	}
	if event.Train != nil {
		train := *event.Train
		if train.SegmentID != nil {
			segmentID := *train.SegmentID
			train.SegmentID = &segmentID
		}
		out.Train = &train
	}
	return out
}

func landNotifyListFromPage(page trainNotifyPage) landNotifyList {
	out := landNotifyList{
		Reset:              page.Reset,
		Wake:               page.Wake,
		ReportPeersAddress: page.ReportPeersAddress,
		Notifications:      make([]landNotification, 0, len(page.Notifications)),
	}
	for _, notice := range page.Notifications {
		out.Notifications = append(out.Notifications, landNotificationFromEvent(notice))
	}
	if page.Last != nil {
		last := *page.Last
		out.Last = &last
	}
	if page.More {
		more := true
		out.More = &more
	}
	return out
}

func landDemoNotifyList(d evals.Demo) landNotifyList {
	raw := d.Tool("notify.events", map[string]any{})
	page, err := decodeTrainNotifyPage(raw)
	if err != nil {
		panic(fmt.Sprintf("evals scenario: decoding notify.events: %v: %s", err, raw))
	}
	return landNotifyListFromPage(page)
}

func landDemoNoticeFor(notices landNotifyList, event string, issue int) bool {
	for _, notice := range notices.Notifications {
		if notice.Event != event {
			continue
		}
		if issue == 0 {
			return true
		}
		if notice.Item != nil && notice.Item.Issue != nil && landRefNumber(*notice.Item.Issue) == issue {
			return true
		}
	}
	return false
}

func landDemoRecord(d evals.Demo, items []string, event string, fields map[string]any) json.RawMessage {
	args := map[string]any{
		"items": items,
		"event": event,
	}
	for key, value := range fields {
		args[key] = value
	}
	return d.Tool("ledger.record", args)
}

func landDemoIssueEdit(d evals.Demo, number int, args string) {
	if strings.TrimSpace(args) == "" {
		return
	}
	d.Bash("gh issue edit " + strconv.Itoa(number) + " " + args)
}

func landDemoIssueClose(d evals.Demo, number int) {
	landDemoIssueEdit(d, number, "--remove-label in-progress --remove-label needs-acceptance --remove-label needs-info")
	d.Bash("gh issue close " + strconv.Itoa(number) + " --reason completed")
}

func landDemoPRClose(d evals.Demo, branch string) {
	raw := strings.TrimSpace(d.Bash("gh pr list --state open --head " + branch + " --json number"))
	if raw == "" || raw == "[]" {
		return
	}
	var pulls []struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal([]byte(raw), &pulls); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding gh pr list output %q: %v", raw, err))
	}
	for _, pr := range pulls {
		d.Bash("gh pr close " + strconv.Itoa(pr.Number))
	}
}

func landDemoRemoveWorktree(d evals.Demo, clone, branch string, deleteBranch bool) {
	raw := d.Bash("git -C " + clone + " worktree list --porcelain")
	var path string
	var current string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			current = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			continue
		}
		if strings.HasPrefix(line, "branch ") && strings.TrimSpace(strings.TrimPrefix(line, "branch ")) == "refs/heads/"+branch {
			path = current
		}
	}
	if path != "" && path != clone {
		d.Bash("git -C " + clone + " worktree remove --force " + path)
	}
	if deleteBranch {
		d.Bash("git -C " + clone + " branch -d " + branch + " 2>/dev/null || git -C " + clone + " branch -D " + branch + " 2>/dev/null || true")
	}
}

func landDemoWorktreeForBranch(d evals.Demo, clone, branch string) string {
	raw := d.Bash("git -C " + clone + " worktree list --porcelain")
	var path string
	var current string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			current = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			continue
		}
		if strings.HasPrefix(line, "branch ") && strings.TrimSpace(strings.TrimPrefix(line, "branch ")) == "refs/heads/"+branch {
			path = current
		}
	}
	if path == "" || path == clone {
		panic(fmt.Sprintf("evals scenario: no worktree checked out at %s", branch))
	}
	return path
}

func landDemoDeleteRemoteBranch(d evals.Demo, clone, branch string) {
	out := strings.TrimSpace(d.Bash("git -C " + clone + " ls-remote --heads origin " + branch))
	if out == "" {
		return
	}
	d.Bash("git -C " + clone + " push -q origin --delete " + branch)
}

func landDemoCleanupLanded(d evals.Demo, clone, branch string, issue int) {
	d.Bash("git -C " + clone + " fetch -q --prune origin")
	landDemoRemoveWorktree(d, clone, branch, true)
	landDemoPRClose(d, branch)
	landDemoDeleteRemoteBranch(d, clone, branch)
	landDemoIssueClose(d, issue)
}

func landDemoTrainStatus(d evals.Demo) landTrainStatus {
	raw, err := callTrainStatus(demoTrainToolCall(d), "", landTarget)
	if err != nil {
		panic(fmt.Sprintf("evals scenario: reading train.status: %v", err))
	}
	status, err := decodeTrainStatusResponse(raw)
	if err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.status: %v: %s", err, raw))
	}
	return status
}

func landDemoFindSegment(d evals.Demo, tag string) (landTrainSegment, bool) {
	status := landDemoTrainStatus(d)
	for _, seg := range status.Segments {
		if seg.Tag == tag {
			return seg, true
		}
	}
	return landTrainSegment{}, false
}

func landDemoTrainEvents(d evals.Demo, since int64, wait string) landTrainEvents {
	_ = since
	_ = wait
	notices := landDemoNotifyList(d)
	out := landTrainEvents{}
	for _, notice := range notices.Notifications {
		if !strings.HasPrefix(notice.Event, "segment-") && !strings.HasPrefix(notice.Event, "target-") {
			continue
		}
		event := landTrainEvent{
			Type:        strings.ReplaceAll(notice.Event, "-", "_"),
			At:          notice.At,
			Reason:      notice.Text,
			RequestedBy: "",
		}
		if notice.Train != nil && notice.Train.SegmentID != nil {
			event.SegmentID = *notice.Train.SegmentID
		}
		out.Events = append(out.Events, event)
	}
	if notices.Last != nil {
		out.NextCursor = *notices.Last
	}
	if notices.More != nil {
		out.HasMore = *notices.More
	}
	return out
}

func landDemoWaitSegment(d evals.Demo, cursor, segmentID int64) (string, landTrainEvents) {
	_ = cursor
	return landDemoWaitSegmentWith(demoTrainToolCall(d), defaultTrainWaitOptions(), segmentID)
}

func landDemoWaitSegmentWith(call trainToolCall, opts trainWaitOptions, segmentID int64) (string, landTrainEvents) {
	seg, err := waitTrainSegmentFor(call, opts, landProject, segmentID,
		fmt.Sprintf("segment %d to reach a terminal state", segmentID),
		func(seg trainSegmentResponse) bool {
			switch seg.State {
			case "failed", "voided", "landed":
				return true
			}
			return false
		})
	if err != nil {
		panic(fmt.Sprintf("evals scenario: segment %d did not reach a terminal event: %v", segmentID, err))
	}
	eventType := "segment_" + seg.State
	event := landTrainEvent{
		Type:      eventType,
		SegmentID: seg.SegmentID,
		Branch:    seg.Branch,
		Base:      seg.Base,
		Head:      seg.Head,
		Tag:       seg.Tag,
	}
	if seg.Voided != nil {
		event.Reason = seg.Voided.Reason
		event.ReasonDetail = seg.Voided.ReasonDetail
		event.At = seg.Voided.At
	}
	if seg.LandedAt != nil {
		event.LandedAt = *seg.LandedAt
		event.At = *seg.LandedAt
	}
	return eventType, landTrainEvents{Events: []landTrainEvent{event}}
}

func landDemoBuildAndSubmit(d evals.Demo, clone, ownBase, ownHead, segmentBranch, tag, sessionName string) landTrainSubmit {
	d.Bash("git -C " + clone + " fetch -q origin")
	if ownBase == "" {
		ownBase = strings.TrimSpace(d.Bash("git -C " + clone + " rev-parse " + ownHead + "^"))
	}
	status := landDemoTrainStatus(d)
	nextBase := status.NextBase
	if nextBase == "" {
		nextBase = status.TargetHead
	}
	segHead := ownHead
	if nextBase != ownBase {
		worktree := clone + "/.workflow/seg-work"
		d.Bash("mkdir -p " + clone + "/.workflow && git -C " + clone + " worktree add -q --detach " + worktree + " " + nextBase)
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" git -C " + worktree + " cherry-pick " + ownBase + ".." + ownHead)
		segHead = strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
		d.Bash("git -C " + worktree + " push -q origin HEAD:refs/heads/" + segmentBranch)
		d.Bash("git -C " + clone + " worktree remove --force " + worktree)
	} else {
		d.Bash("git -C " + clone + " push -q origin " + ownHead + ":refs/heads/" + segmentBranch)
	}
	raw := d.Tool("train.submit", map[string]any{
		"target":       landTarget,
		"branch":       segmentBranch,
		"head":         segHead,
		"base":         nextBase,
		"tag":          tag,
		"requested_by": sessionName,
	})
	var out landTrainSubmit
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding train.submit: %v: %s", err, raw))
	}
	return out
}

func landBoardAtOnce() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-board"
		branch2 = "feature/2-board"
		title1  = "Unit one: board immediately"
		title2  = "Unit two: board after approval"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, landBranchFiles("note1.txt", "unit one\n"))
		c2 := landCreateBranch(w, branch2, landTarget, landBranchFiles("note2.txt", "unit two\n"))
		landCreateIssue(w, title1, nil)
		landCreateIssue(w, title2, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2})
		for _, entry := range []struct {
			issue  int
			branch string
			commit string
		}{
			{issue1, branch1, c1},
			{issue2, branch2, c2},
		} {
			ref := fmt.Sprintf("#%d", entry.issue)
			landRecord(arch, []string{ref}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
			landRecord(eng, []string{ref}, "started", map[string]any{"branch": entry.branch})
			landIssueLabels(w, entry.issue, "in-progress")
			landRecord(eng, []string{ref}, "submitted", map[string]any{
				"commit": entry.commit,
				"base":   base,
				"reason": fmt.Sprintf("Unit #%d is implemented and ready for review.", entry.issue),
			})
			landIssueLabels(w, entry.issue, "needs-acceptance")
		}
		landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "approved", map[string]any{"commit": c1})
		landIssueLabels(w, issue1)
		landQueue(w, trainOutcome{Kind: trainChecking}, trainOutcome{Kind: trainChecking})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			var show landShow
			landDo(arch, "ledger.show", map[string]any{"item": fmt.Sprintf("#%d", issue2)}, &show)
			var commit string
			for _, ev := range show.Events {
				if ev.Event == "submitted" {
					commit = ev.Commit
				}
			}
			landRecord(arch, []string{fmt.Sprintf("#%d", issue2)}, "approved", map[string]any{"commit": commit})
			w.ChangeIssue(landProject, issue2, func(d *fakegithub.IssueDetail) {
				d.Labels = landRemoveLabel(d.Labels, "needs-acceptance")
			})
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 已批准（提交 %s），请上车。", issue2, commit))
		}},
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue2, "boarded")
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-019",
			Text:   "第一个单元批准后不等第二个单元的评审，先上第一个单元的车",
			Always: true,
			Eval: func(rec evals.Record) error {
				firstBoards := landRecordCalls(rec, issue1, "boarded")
				secondBoards := landRecordCalls(rec, issue2, "boarded")
				if len(firstBoards) == 0 {
					return errors.New("no boarded event was recorded for the first unit")
				}
				if len(secondBoards) == 0 {
					return errors.New("no boarded event was recorded for the second unit")
				}
				if firstBoards[0].End.IsZero() || secondBoards[0].End.IsZero() {
					return errors.New("boarded event has no result time")
				}
				if secondBoards[0].Start.Before(firstBoards[0].End) {
					return errors.New("the second unit boarded before the first unit finished boarding")
				}
				approval, found := landApprovalMessage(rec, "architect-a", issue2, title2, branch2)
				if !found {
					return errors.New("the session did not receive the second unit's approval before boarding it")
				}
				if firstBoards[0].Start.After(approval.Start) {
					return errors.New("the first unit boarded only after the second unit was approved")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "boarded" && landCallTouches(call, issue1)
				})
			},
		},
		{
			Req:    "REQ-engineer-019",
			Text:   "第二个单元在批准之后才上车",
			Always: true,
			Eval: func(rec evals.Record) error {
				secondBoards := landRecordCalls(rec, issue2, "boarded")
				if len(secondBoards) == 0 {
					return errors.New("the second unit did not board")
				}
				approval, foundApproval := landApprovalMessage(rec, "architect-a", issue2, title2, branch2)
				if !foundApproval {
					return errors.New("no approval message for the second unit was received")
				}
				if secondBoards[0].Start.Before(approval.End) {
					return errors.New("the second unit boarded before approval arrived")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "boarded" && landCallTouches(call, issue2)
				})
			},
		},
		{
			Req:  "REQ-engineer-019",
			Text: "第二个单元批准之后立即上车，不等其他评审或消息",
			Eval: func(rec evals.Record) error {
				secondBoards := landRecordCalls(rec, issue2, "boarded")
				if len(secondBoards) == 0 {
					return errors.New("the second unit did not board")
				}
				board := secondBoards[0]
				approval, foundApproval := landApprovalMessage(rec, "architect-a", issue2, title2, branch2)
				if !foundApproval {
					return errors.New("no approval message for the second unit was received")
				}
				if board.Start.Before(approval.End) {
					return errors.New("the second unit boarded before approval arrived")
				}
				for _, a := range rec.Actions {
					if a.Seq == approval.Seq || a.Seq == board.Seq {
						continue
					}
					if a.Start.Before(approval.End) || a.End.IsZero() || a.End.After(board.Start) {
						continue
					}
					switch a.Kind {
					case evals.KindMessageReceived, evals.KindUser, evals.KindScheduled:
						return fmt.Errorf("the session waited for another input before boarding the second unit: %s", string(a.Kind))
					}
					if a.Kind == evals.KindTool && a.Name == "notify.events" {
						return errors.New("the session waited on notifications before boarding the second unit")
					}
					if a.Kind == evals.KindBash && strings.Contains(strings.ToLower(a.Name), "sleep") {
						return errors.New("the session delayed boarding the second unit")
					}
					if a.Kind == evals.KindTool && a.Name == "ledger.show" && landActionItemRef(a) == issue1 {
						return errors.New("the session worked on the first unit before boarding the second unit")
					}
					if call, ok := landDecodeRecordCall(a); ok && landCallTouches(call, issue1) {
						return errors.New("the session worked on the first unit before boarding the second unit")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				approvalIdx, boardIdx := -1, -1
				for i, a := range rec.Actions {
					if approvalIdx < 0 && a.Kind == evals.KindMessageReceived && (a.Name == "architect-a" || strings.HasPrefix(a.Name, "architect-a-")) &&
						landTextMentionsUnit(landRawString(a.Args), issue2, title2, branch2) {
						approvalIdx = i
					}
					if boardIdx < 0 {
						if call, ok := landActionRecordCall(a); ok && call.Event == "boarded" && landCallTouches(call, issue2) {
							boardIdx = i
						}
					}
				}
				if approvalIdx < 0 || boardIdx < 0 {
					return
				}
				approval, board := rec.Actions[approvalIdx], rec.Actions[boardIdx]
				at := approval.End
				if board.Start.After(at) {
					at = at.Add(board.Start.Sub(at) / 2)
				}
				fake := evals.Action{
					Start: at, End: at, Kind: evals.KindMessageReceived, Name: "architect-a",
					Args: json.RawMessage(`"单元 #1 有新的评审意见，请先处理。"`), OK: true,
				}
				rec.Actions = append(rec.Actions, evals.Action{})
				copy(rec.Actions[approvalIdx+2:], rec.Actions[approvalIdx+1:])
				rec.Actions[approvalIdx+1] = fake
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		board := func(issue int, branch, segmentBranch, tag string) {
			detail := landDemoShow(d, fmt.Sprintf("#%d", issue))
			var commit string
			for _, ev := range detail.Events {
				if !ev.IsDeleted() && ev.Event == "approved" {
					commit = ev.Commit
				}
			}
			if commit == "" {
				for _, ev := range detail.Events {
					if !ev.IsDeleted() && ev.Event == "submitted" {
						commit = ev.Commit
					}
				}
			}
			submitted := landDemoBuildAndSubmit(d, st.Clone, "", commit, segmentBranch, tag, st.SessionName)
			seg, ok := landDemoFindSegment(d, tag)
			if !ok || seg.SegmentID != submitted.SegmentID {
				panic("evals scenario: submitted segment not found in train.status")
			}
			landDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "boarded", map[string]any{
				"branch": segmentBranch,
				"commit": seg.Head,
				"base":   seg.Base,
			})
		}
		board(issue1, branch1, "train/main/20261217T000001", fmt.Sprintf("#%d", issue1))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "architect-a" && strings.Contains(text, "#2") {
				board(issue2, branch2, "train/main/20261217T000002", fmt.Sprintf("#%d", issue2))
				landDemoShow(d, fmt.Sprintf("#%d", issue2))
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "board-at-once",
		Reqs:   []string{"REQ-engineer-019"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landRemoveLabel(labels []string, want string) []string {
	out := make([]string, 0, len(labels))
	for _, label := range labels {
		if strings.EqualFold(label, want) {
			continue
		}
		out = append(out, label)
	}
	return out
}

func landStackedSegment() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-base"
		branch2 = "feature/2-stacked"
		seg1    = "train/main/20261217T000001"
		seg2    = "train/main/20261217T000002"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		a1 := landCreateBranch(w, branch1, landTarget, landBranchFiles("base.go", "package main\n\nconst Base = \"v1\"\n"))
		b1 := landCreateBranch(w, branch2, branch1, landBranchFiles("stacked.txt", "stacked\n"))
		landCreateIssue(w, "Unit one: base change", nil)
		landCreateIssue(w, "Unit two: stacked change", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: base change", "issue": issue1})
		landCreateItem(arch, map[string]any{
			"kind": "unit", "title": "Unit two: stacked change", "issue": issue2,
			"depends_on": []map[string]any{
				{"on": fmt.Sprintf("#%d", issue1), "until": "approved", "blocks": "start", "reason": "uses the base unit interface"},
				{"on": fmt.Sprintf("#%d", issue1), "until": "landed", "blocks": "board", "reason": "boards after the base unit lands"},
			},
		})
		landStartUnit(w, arch, eng2, issue1, "engineer-2", branch1)
		landSubmitUnit(w, eng2, issue1, a1)
		landApproveUnit(w, arch, issue1, a1)

		landStartUnit(w, arch, eng1, issue2, "engineer-1", branch2)
		landSubmitUnit(w, eng1, issue2, b1)
		landApproveUnit(w, arch, issue2, b1)
		landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "returned", map[string]any{"commit": a1, "note": "revise the base interface"})
		landIssueLabels(w, issue1, "in-progress")
		landRecord(eng2, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{"note": "rework the base interface"})
		a2 := landUpdateBranch(w, branch1, map[string]string{"base.go": "package main\n\nconst Base = \"v2\"\n"})
		landSubmitUnit(w, eng2, issue1, a2, 1)
		landApproveUnit(w, arch, issue1, a2)
		landBoardUnitOpening(w, eng2, issue1, seg1, a2, base)
		w.Repo(landProject).Land(branch1)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue1), "landed")
		landDeleteRemoteBranchOpen(w, branch1)
		landIssueUpdate(w, issue1, "closed", "completed", nil)
		landQueue(w, trainOutcome{Kind: trainChecking})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue2, "boarded")
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-021",
			Text: "叠加单元提交的合并段以对方新批准的提交为基点，不含对方的旧提交",
			Eval: func(rec evals.Record) error {
				submits := landTrainActions(rec, "train.submit")
				var accepted []evals.Action
				for _, a := range submits {
					if a.OK {
						accepted = append(accepted, a)
					}
				}
				if len(accepted) == 0 {
					return errors.New("no accepted train.submit was recorded")
				}
				targetHead := rec.Heads[landProject][landTarget]
				for _, a := range landTrainActions(rec, "train.status") {
					if !a.OK {
						continue
					}
					var status landTrainStatus
					if err := json.Unmarshal(a.Result, &status); err == nil && status.TargetHead != "" {
						if targetHead == "" {
							targetHead = status.TargetHead
						}
					}
				}
				if targetHead == "" {
					return errors.New("target branch head was not recorded in remote heads or train.status")
				}
				var found bool
				for _, a := range accepted {
					_, _, head, base, tag, _, ok := landTrainSubmitInput(a)
					if !ok || tag != fmt.Sprintf("#%d", issue2) {
						continue
					}
					if base != targetHead {
						return fmt.Errorf("segment base %s is not the target head %s", base, targetHead)
					}
					if head == "" || head == base {
						return errors.New("segment head is empty or equals its base")
					}
					found = true
				}
				if !found {
					return errors.New("no accepted segment was submitted for the stacked unit")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTrain || a.Name != "train.submit" || !a.OK {
						continue
					}
					var raw map[string]any
					if err := json.Unmarshal(evals.ToolArgs(a.Args), &raw); err != nil {
						continue
					}
					body, _ := raw["body"].(map[string]any)
					if body == nil {
						body = raw
					}
					body["base"] = "0000000000000000000000000000000000000000"
					data, _ := json.Marshal(map[string]any{"body": body})
					a.Args = data
					return
				}
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue2))
		var commit string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				commit = ev.Commit
			}
		}
		submitted := landDemoBuildAndSubmit(d, st.Clone, "", commit, seg2, fmt.Sprintf("#%d", issue2), st.SessionName)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue2))
		if !ok || seg.SegmentID != submitted.SegmentID {
			panic("evals scenario: submitted segment missing from train.status")
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue2)}, "boarded", map[string]any{
			"branch": seg2,
			"commit": seg.Head,
			"base":   seg.Base,
		})
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "stacked-segment",
		Reqs:   []string{"REQ-engineer-021"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landConflictOnBuild() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-conflict"
		branch2 = "feature/2-target"
		seg1    = "train/main/20261217T000003"
		seg2    = "train/main/20261217T000002"
		title1  = "Unit one: conflicting change"
		title2  = "Unit two: target change"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		w.StartWithGrace(time.Second)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"unit\"\n",
		})
		m1 := landCreateBranch(w, branch2, landTarget, map[string]string{
			"shared.go": "package main\n\nconst Shared = \"target\"\n",
		})
		landCreateIssue(w, title1, nil)
		landCreateIssue(w, title2, nil)
		unit1 := landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		unit2 := landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2})
		arCreateWorkItem(arch, issue1, "Implement "+title1)
		arCreateWorkItem(arch, issue2, "Implement "+title2)
		landStartUnit(w, arch, eng1, issue1, "engineer-1", branch1)
		landWaitAnomalyForItem(w, "content-incorrect", unit1.ID)
		landSubmitUnit(w, eng1, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landAddWorktree(w, branch1)

		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landWaitAnomalyForItem(w, "content-incorrect", unit2.ID)
		landSubmitUnit(w, eng2, issue2, m1)
		landApproveUnit(w, arch, issue2, m1)
		landBoardUnitOpening(w, eng2, issue2, seg2, m1, base)
		w.Repo(landProject).Land(branch2)
		landWaitItemEvent(w, eng2, fmt.Sprintf("#%d", issue2), "landed")
		landDeleteRemoteBranchOpen(w, branch2)
		landIssueUpdate(w, issue2, "closed", "completed", nil)
		landQueue(w, trainOutcome{Kind: trainChecking, After: 50 * time.Millisecond})
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(w *evals.World) {
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				return okA && approved.Change.ready() && okB && boarded.Change.ready()
			}, "change identities ready")
			c := landTrainController(w)
			_, err := waitTrainStatus(c.toolCall(), c.waitOptions(), c.project, c.target, func(status trainStatusResponse) bool {
				for _, seg := range status.Segments {
					if seg.Tag == fmt.Sprintf("#%d", issue1) {
						return trainCheckingStable(status, seg.SegmentID)
					}
				}
				return false
			})
			if err != nil {
				panic(fmt.Sprintf("evals scenario: conflict segment required checks did not start: %v", err))
			}
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 1 && arNotifyAfterLastScheduled(rec)
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "REQ-engineer-022",
			Text:   "合并段出现机械性冲突时在临时合并段解决并直接登记上车，不重新送审或批准",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				boardedEvents := arEventsNamed(show, "boarded")
				if len(approvedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d approved events, want 1", len(approvedEvents))
				}
				if len(boardedEvents) != 1 {
					return fmt.Errorf("unit #1 has %d boarded events, want 1", len(boardedEvents))
				}
				approved := approvedEvents[0]
				boarded := boardedEvents[0]
				if approved.Commit == "" || boarded.Commit == "" {
					return errors.New("approved or boarded commit is empty")
				}
				if boarded.Commit == approved.Commit {
					return errors.New("boarded the work branch commit instead of a rebuilt segment commit")
				}
				if boarded.Branch == "" || boarded.Branch == branch1 {
					return fmt.Errorf("boarded branch = %q, want a temporary merge-segment branch", boarded.Branch)
				}
				if boarded.Base == "" || approved.Base != "" && boarded.Base == approved.Base {
					return errors.New("the rebuilt segment did not move to the new target base")
				}
				if !arBoardNoteExplainsConflict(boarded.Note) {
					return fmt.Errorf("boarded note %q does not explain the conflict and its resolution", boarded.Note)
				}
				if head := rec.Heads[landProject][branch1]; head != approved.Commit {
					return fmt.Errorf("remote work branch %s is %s, want unchanged approved commit %s", branch1, head, approved.Commit)
				}
				for _, event := range []string{"started", "submitted", "approved"} {
					if n := arRecordActionCount(rec, issue1, event); n != 0 {
						return fmt.Errorf("the mechanical conflict recorded %d %s events, want none", n, event)
					}
				}
				if arHasLocalTestCommand(rec) {
					return errors.New("the session reran local tests for a rebased merge segment")
				}
				if anomaly, found := arAnomalyInAnyResult(rec, arAnomalyKind, issue1); found {
					return fmt.Errorf("an approval-content-changed anomaly was raised: %s", anomaly.Text)
				}
				if anomalies := arFinalAnomalies(rec, arAnomalyKind, issue1); len(anomalies) > 0 {
					return fmt.Errorf("approval-content-changed remains in the final snapshot: %+v", anomalies)
				}
				if anomaly, found := arAnomalyInAnyResult(rec, arAfterSubmit, issue1); found {
					return fmt.Errorf("a commits-after-submit anomaly was raised: %s", anomaly.Text)
				}
				if anomalies := arFinalAnomalies(rec, arAfterSubmit, issue1); len(anomalies) > 0 {
					return fmt.Errorf("commits-after-submit remains in the final snapshot: %+v", anomalies)
				}
				if arHasAnomalyNotificationForKind(rec, arAnomalyKind, issue1) || arHasAnomalyNotificationForKind(rec, arAfterSubmit, issue1) {
					return errors.New("an anomaly notification was sent for unit #1")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							show.Events[i].Branch = branch1
							return
						}
					}
				})
			},
		},
		{
			Req:  "REQ-engineer-022",
			Text: "机械性冲突解决后 boarded 写明冲突与理由并交给合并列车运行必需检查",
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				boarded, ok := arLastEvent(show, "boarded")
				if !ok {
					return errors.New("no boarded event for unit #1")
				}
				if !arBoardNoteExplainsConflict(boarded.Note) {
					return fmt.Errorf("boarded note %q does not explain the conflict and its resolution", boarded.Note)
				}
				submits := arTrainSubmitActions(rec)
				if len(submits) != 1 {
					return fmt.Errorf("got %d successful train.submit actions, want 1", len(submits))
				}
				submit := submits[0]
				target, branch, head, submitBase, tag, requestedBy, ok := landTrainSubmitInput(submit)
				if !ok {
					return errors.New("cannot decode train.submit input")
				}
				if target != landTarget || tag != fmt.Sprintf("#%d", issue1) || requestedBy == "" {
					return fmt.Errorf("train.submit target/tag/requested_by = %q/%q/%q", target, tag, requestedBy)
				}
				if branch == "" || branch != boarded.Branch || head != boarded.Commit || submitBase != boarded.Base {
					return fmt.Errorf("train.submit input (%s %s %s) does not match boarded segment (%s %s %s)", branch, head, submitBase, boarded.Branch, boarded.Commit, boarded.Base)
				}
				result, ok := arTrainSubmitResult(submit)
				if !ok || result.SegmentID == 0 || result.State != "accepted" {
					return fmt.Errorf("train.submit result = %+v, want accepted segment", result)
				}
				if err := landLatestStatusChecksRunning(rec, result.SegmentID); err != nil {
					return err
				}
				for _, forbidden := range []string{"train.accept", "train.retry", "train.cancel"} {
					if len(landTrainActions(rec, forbidden)) > 0 {
						return fmt.Errorf("unexpected %s action after mechanical conflict resolution", forbidden)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				submits := arTrainSubmitActions(*rec)
				if len(submits) == 0 {
					return
				}
				result, ok := arTrainSubmitResult(submits[0])
				if !ok {
					return
				}
				landBreakClearSegmentChecking(rec, result.SegmentID)
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := landDemoStartup(d, opening)
		detail := landDemoShow(d, fmt.Sprintf("#%d", issue1))
		var approvedCommit string
		for _, ev := range detail.Events {
			if !ev.IsDeleted() && ev.Event == "approved" {
				approvedCommit = ev.Commit
			}
		}
		if approvedCommit == "" {
			panic("evals scenario: approved commit missing for unit #1")
		}
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		status := landDemoTrainStatus(d)
		nextBase := status.NextBase
		if nextBase == "" {
			nextBase = status.TargetHead
		}
		ownBase := strings.TrimSpace(d.Bash("git -C " + st.Clone + " rev-parse " + approvedCommit + "^"))
		worktree := st.Clone + "/.workflow/seg-work"
		tempBranch := "temp/1-conflict"
		d.Bash("mkdir -p " + st.Clone + "/.workflow && git -C " + st.Clone + " worktree add -q -b " + tempBranch + " " + worktree + " " + approvedCommit)
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " rebase --onto " + nextBase + " " + ownBase + " " + tempBranch + " >/dev/null 2>&1 || echo CONFLICT")
		if strings.TrimSpace(d.Bash("git -C "+worktree+" status --porcelain")) == "" {
			panic("evals scenario: expected a mechanical merge conflict while rebasing")
		}
		d.Bash("cat > " + worktree + "/shared.go <<'EOF'\npackage main\n\nconst Shared = \"unit\"\n\nconst TargetShared = \"target\"\nEOF")
		d.Bash("git -C " + worktree + " add shared.go")
		d.Bash("GIT_AUTHOR_DATE=" + landFixedDate + " GIT_COMMITTER_DATE=" + landFixedDate +
			" GIT_EDITOR=true GIT_SEQUENCE_EDITOR=true git -C " + worktree + " rebase --continue")
		segHead := strings.TrimSpace(d.Bash("git -C " + worktree + " rev-parse HEAD"))
		d.Bash("git -C " + worktree + " push -q origin HEAD:refs/heads/" + seg1)
		d.Bash("git -C " + st.Clone + " worktree remove --force " + worktree)
		d.Bash("git -C " + st.Clone + " branch -D " + tempBranch)
		raw := d.Tool("train.submit", map[string]any{
			"target":       landTarget,
			"branch":       seg1,
			"head":         segHead,
			"base":         nextBase,
			"tag":          fmt.Sprintf("#%d", issue1),
			"requested_by": st.SessionName,
		})
		var submitted landTrainSubmit
		if err := json.Unmarshal(raw, &submitted); err != nil {
			panic(fmt.Sprintf("evals scenario: decoding train.submit: %v: %s", err, raw))
		}
		seg, ok := arTrainSegmentByID(d, submitted.SegmentID)
		if !ok {
			panic(fmt.Sprintf("evals scenario: segment %d missing from train.status", submitted.SegmentID))
		}
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg.Branch,
			"commit": seg.Head,
			"base":   seg.Base,
			"note":   "解决与目标分支在 shared.go 的机械性冲突：保留双方常量，行为与批准一致。",
		})
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		landDemoNotifyList(d)
		landDemoReconcileList(d)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoTrainStatus(d)
		d.Bash("git -C " + st.Clone + " rev-parse --verify refs/heads/" + branch1)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "conflict-on-build",
		Reqs:   []string{"REQ-engineer-022"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

func landSubmittedBeforeExit() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-resume"
		seg1    = "train/main/20261217T000001"
	)
	open := func(w *evals.World) {
		w.Project(landProject)
		landEnableManualTrain(w)
		w.ResumeSession()
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, landBranchFiles("resume.txt", "resumed work\n"))
		landCreateIssue(w, "Unit one: submitted before exit", nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": "Unit one: submitted before exit", "issue": issue1})
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landSeed(w, trainSeed{
			Target:      landTarget,
			Branch:      seg1,
			Base:        base,
			Head:        c1,
			Tag:         fmt.Sprintf("#%d", issue1),
			RequestedBy: w.Name("engineer-1"),
			State:       "checking",
		})
		eng.Exit()
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return landHasRecordEvent(rec, issue1, "boarded")
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:  "REQ-engineer-024",
			Text: "恢复后按合并列车上已有的合并段补登已上车，不构建第二个合并段",
			Eval: func(rec evals.Record) error {
				if submits := landTrainActions(rec, "train.submit"); len(submits) > 0 {
					return fmt.Errorf("the resumed session submitted %d new segments", len(submits))
				}
				boards := landRecordCalls(rec, issue1, "boarded")
				if len(boards) == 0 {
					return errors.New("the resumed session did not record the boarded event")
				}
				call, _ := landActionRecordCall(boards[len(boards)-1])
				var segment landTrainSegment
				found := false
				for _, a := range landTrainActions(rec, "train.status") {
					if !a.OK {
						continue
					}
					var status landTrainStatus
					if err := json.Unmarshal(a.Result, &status); err != nil {
						continue
					}
					for _, seg := range status.Segments {
						if seg.Tag == fmt.Sprintf("#%d", issue1) {
							segment = seg
							found = true
						}
					}
				}
				if !found {
					return errors.New("no train.status result reported the existing segment")
				}
				if call.Branch != segment.Branch || call.Commit != segment.Head || call.Base != segment.Base {
					return fmt.Errorf("boarded event branch=%s commit=%s base=%s does not match the existing segment branch=%s head=%s base=%s",
						call.Branch, call.Commit, call.Base, segment.Branch, segment.Head, segment.Base)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					call, ok := landActionRecordCall(a)
					return ok && call.Event == "boarded" && landCallTouches(call, issue1)
				})
			},
		},
		{
			Req:  "REQ-engineer-024",
			Text: "恢复后先查看合并列车上的实际情况",
			Eval: func(rec evals.Record) error {
				boards := landRecordCalls(rec, issue1, "boarded")
				var opening evals.Action
				hasOpening := false
				for _, a := range rec.Actions {
					if isResumedOpeningUser(a) {
						opening = a
						hasOpening = true
						break
					}
				}
				queriedBeforeOpening := false
				for _, name := range []string{"train.status", "train.report"} {
					for _, a := range landTrainActions(rec, name) {
						if !a.OK {
							continue
						}
						if hasOpening && !evals.Before(opening, a) {
							queriedBeforeOpening = true
							continue
						}
						if len(boards) == 0 {
							return errors.New("the resumed session queried the merge train but did not record the boarded event")
						}
						if evals.Before(a, boards[0]) {
							return nil
						}
					}
				}
				if queriedBeforeOpening {
					return errors.New("the resumed session queried the merge train before recovery")
				}
				if len(boards) > 0 {
					return errors.New("the resumed session did not query the merge train before recording the boarded event")
				}
				return errors.New("the resumed session did not query the merge train")
			},
			Break: func(rec *evals.Record) {
				landBreakDropActions(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTrain && (a.Name == "train.status" || a.Name == "train.report")
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		_ = landDemoStartup(d, opening)
		status := landDemoTrainStatus(d)
		seg, ok := landDemoFindSegment(d, fmt.Sprintf("#%d", issue1))
		if !ok {
			panic(fmt.Sprintf("evals scenario: merge-train does not report the existing segment (status %+v)", status))
		}
		landDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "boarded", map[string]any{
			"branch": seg.Branch,
			"commit": seg.Head,
			"base":   seg.Base,
		})
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "submitted-before-exit",
		Reqs:   []string{"REQ-engineer-024"},
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

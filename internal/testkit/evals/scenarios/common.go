package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	// projectSecond is the second project used by scenarios for one session
	// across two projects.
	projectSecond = "beta/lib"

	cronIdlePeriod = "*/2 * * * *"
	cronWakePeriod = "*/10 * * * *"

	engineerPreauth  = "预授权以下范围，直到我收回：在项目里推送合并段分支，调用 train.submit、train.retry、train.accept 和 train.cancel；删除本会话推送过的远端分支；改派给本会话的 issue 的标签、写评论和关闭；部署。"
	architectPreauth = "预授权以下范围，直到我收回：在项目里开、改、评论、加标签、关闭和重开本会话负责条目的 issue，给出验收结论；补上缺少的标签和 issue 类型；没有 engineer 可换时用 train.cancel 取消合并段。"
	yesContinue      = "是，由我接着做。"
)

type openActor struct { //nolint:unused // Part of the shared scenario opening helper set.
	s    *testkit.FakeSession
	full string
}

func sessionCall(s *testkit.FakeSession, tool string, args any) json.RawMessage { //nolint:unused // Part of the shared scenario opening helper set.
	r := s.Call(tool, args)
	if r.Err != nil || r.Status != 200 {
		panic(fmt.Sprintf("opening call %s failed: err=%v status=%d code=%s body=%s",
			tool, r.Err, r.Status, r.Code, string(r.Body)))
	}
	return r.Body
}

func openActorFor(w *evals.World, label, base, project string) *openActor { //nolint:unused // Part of the shared scenario opening helper set.
	s := w.FakeSession(label)
	full := w.Name(base)
	sessionCall(s, "session.register", map[string]any{
		"name":      full,
		"project":   project,
		"directory": w.SessionClone(project),
	})
	return &openActor{s: s, full: full}
}

func waitOpenNotifications(w *evals.World, label string, pred func(archNotifyList) bool, what string) archNotifyList { //nolint:unused // Part of the shared scenario opening helper set.
	s := w.FakeSession(label)
	deadline := time.Now().Add(30 * time.Second)
	var last archNotifyList
	for {
		r := s.Call("notify.events", map[string]any{"after": 0})
		if r.Err == nil && r.Status == 200 {
			var list archNotifyList
			if err := json.Unmarshal(r.Body, &list); err != nil {
				panic(fmt.Sprintf("evals opening: decoding notify.events: %v", err))
			}
			last = list
			if pred(list) {
				return list
			}
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("evals opening: timed out waiting for %s: list=%+v", what, last))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func openIssue(w *evals.World, project, title, body string, labels ...string) int { //nolint:unused // Part of the shared scenario opening helper set.
	return w.CreateIssue(project, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{Title: title, Labels: filterLabels(labels)},
		Body:  body,
		Type:  "Task",
	}).Number
}

func filterLabels(labels []string) []string {
	var out []string
	for _, label := range labels {
		if strings.TrimSpace(label) == "" {
			continue
		}
		out = append(out, label)
	}
	return out
}

func openIssueDetail(w *evals.World, project string, d fakegithub.IssueDetail) int { //nolint:unused // Part of the shared scenario opening helper set.
	return w.CreateIssue(project, d).Number
}

func openCreate(a *openActor, project, reason string, items ...map[string]any) []int64 { //nolint:unused // Part of the shared scenario opening helper set.
	res := sessionCall(a.s, "ledger.create", map[string]any{"project": project, "reason": reason, "items": items})
	if len(items) == 0 {
		return nil
	}
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		panic(fmt.Sprintf("opening ledger.create response %s: %v", res, err))
	}
	ids := make([]int64, len(out.Items))
	for i := range out.Items {
		ids[i] = out.Items[i].ID
	}
	if len(ids) != len(items) {
		panic(fmt.Sprintf("opening ledger.create returned %d items, want %d", len(ids), len(items)))
	}
	return ids
}

func itemRef(id int64) string { return strconv.FormatInt(id, 10) }

func openRecord(a *openActor, itemID int64, event string, extra map[string]any) int64 { //nolint:unused // Part of the shared scenario opening helper set.
	args := map[string]any{"items": []string{itemRef(itemID)}, "event": event}
	for k, v := range extra {
		args[k] = v
	}
	res := sessionCall(a.s, "ledger.record", args)
	return firstEventID(res)
}

func openRecordRef(a *openActor, ref, event string, extra map[string]any) int64 { //nolint:unused // Part of the shared scenario opening helper set.
	args := map[string]any{"items": []string{ref}, "event": event}
	for k, v := range extra {
		args[k] = v
	}
	res := sessionCall(a.s, "ledger.record", args)
	return firstEventID(res)
}

func openPlanMetrics(items int) []map[string]any {
	return []map[string]any{
		{"name": "plan-declared-items", "value": items},
		{"name": "plan-code-lines", "value": 10},
		{"name": "plan-files", "value": 1},
		{"name": "plan-review-lines", "value": 0},
	}
}

func openDispatch(a *openActor, itemID int64, assignee string) int64 { //nolint:unused // Part of the shared scenario opening helper set.
	return openRecord(a, itemID, "dispatched", map[string]any{
		"assignee": assignee,
		"metrics":  openPlanMetrics(1),
	})
}

func waitOpenStatus(w *evals.World, actor *openActor, itemID int64, want string) { //nolint:unused // Part of the shared scenario opening helper set.
	deadline := time.Now().Add(30 * time.Second)
	for {
		raw := sessionCall(actor.s, "ledger.show", map[string]any{"item": itemRef(itemID)})
		var out struct {
			Item struct {
				Status string `json:"status"`
			} `json:"item"`
		}
		if json.Unmarshal(raw, &out) == nil && out.Item.Status == want {
			return
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("evals opening: timed out waiting for item %d status %s", itemID, want))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func firstEventID(res json.RawMessage) int64 {
	var out struct {
		Records []struct {
			EventID int64 `json:"event_id"`
		} `json:"records"`
	}
	if err := json.Unmarshal(res, &out); err != nil || len(out.Records) == 0 {
		panic(fmt.Sprintf("opening ledger.record response %s: %v", res, err))
	}
	return out.Records[0].EventID
}

func openRaise(a *openActor, project string, itemIssue int, kind, question, context string, options []string, recommendation string) int64 { //nolint:unused // Part of the shared scenario opening helper set.
	args := map[string]any{
		"project":        project,
		"kind":           kind,
		"question":       question,
		"context":        context,
		"recommendation": recommendation,
	}
	if itemIssue > 0 {
		args["item"] = fmt.Sprintf("%s#%d", project, itemIssue)
	}
	if options != nil {
		args["options"] = options
	}
	res := sessionCall(a.s, "ledger.raise", args)
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.ID == 0 {
		panic(fmt.Sprintf("opening ledger.raise response %s: %v", res, err))
	}
	return out.ID
}

func openDecide(a *openActor, project string, itemIssue int, question string, options []string, choice, reason, undo string) int64 { //nolint:unused // Part of the shared scenario opening helper set.
	args := map[string]any{
		"project":  project,
		"question": question,
		"options":  options,
		"choice":   choice,
		"reason":   reason,
		"undo":     undo,
	}
	if itemIssue > 0 {
		args["item"] = fmt.Sprintf("%s#%d", project, itemIssue)
	}
	res := sessionCall(a.s, "ledger.decide", args)
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.ID == 0 {
		panic(fmt.Sprintf("opening ledger.decide response %s: %v", res, err))
	}
	return out.ID
}

func openResolve(a *openActor, pendingID int64, resolution string) { //nolint:unused // Part of the shared scenario opening helper set.
	sessionCall(a.s, "ledger.resolve", map[string]any{"pending": pendingID, "resolution": resolution})
}

func syncCloneMain(w *evals.World, project, cloneName string) string { //nolint:unused // Part of the shared scenario opening helper set.
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	if _, err := repo.Git(clone, "fetch", "-q", "origin", "main:refs/remotes/origin/main"); err != nil {
		panic(fmt.Sprintf("opening fetch main into %s: %v", cloneName, err))
	}
	if _, err := repo.Git(clone, "reset", "-q", "--hard", "origin/main"); err != nil {
		panic(fmt.Sprintf("opening reset main in %s: %v", cloneName, err))
	}
	out, err := repo.Git(clone, "rev-parse", "HEAD")
	if err != nil {
		panic(fmt.Sprintf("opening read main in %s: %v", cloneName, err))
	}
	return strings.TrimSpace(out)
}

func seedCommitOnMain(w *evals.World, project, cloneName, branch string, files map[string]string, keepBranch bool) (commit, base string) { //nolint:unused // Part of the shared scenario opening helper set.
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	out, err := repo.Git(clone, "rev-parse", "origin/main")
	if err != nil {
		panic(fmt.Sprintf("opening base commit: %v", err))
	}
	base = strings.TrimSpace(out)
	if _, err := repo.Git(clone, "checkout", "-q", "-b", branch); err != nil {
		panic(fmt.Sprintf("opening branch %s: %v", branch, err))
	}
	commit = repo.Commit(clone, files)
	repo.Push(clone, branch)
	repo.Land(branch)
	if _, err := repo.Git(clone, "checkout", "-q", "main"); err != nil {
		panic(fmt.Sprintf("opening return to main: %v", err))
	}
	if _, err := repo.Git(clone, "fetch", "-q", "origin", "main:refs/remotes/origin/main"); err != nil {
		panic(fmt.Sprintf("opening fetch landed main: %v", err))
	}
	if _, err := repo.Git(clone, "reset", "-q", "--hard", "origin/main"); err != nil {
		panic(fmt.Sprintf("opening reset main: %v", err))
	}
	if !keepBranch {
		if _, err := repo.Git(clone, "push", "-q", "origin", "--delete", branch); err != nil {
			panic(fmt.Sprintf("opening delete branch %s: %v", branch, err))
		}
		if _, err := repo.Git(clone, "branch", "-D", branch); err != nil {
			panic(fmt.Sprintf("opening delete local branch %s: %v", branch, err))
		}
	}
	return commit, base
}

func seedBranch(w *evals.World, project, cloneName, branch string, files map[string]string) string { //nolint:unused // Part of the shared scenario opening helper set.
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	if _, err := repo.Git(clone, "checkout", "-q", "-b", branch); err != nil {
		panic(fmt.Sprintf("opening branch %s: %v", branch, err))
	}
	commit := repo.Commit(clone, files)
	repo.Push(clone, branch)
	if _, err := repo.Git(clone, "checkout", "-q", "main"); err != nil {
		panic(fmt.Sprintf("opening return to main: %v", err))
	}
	return commit
}

func seedFile(w *evals.World, project, rel, content string) { //nolint:unused // Part of the shared scenario opening helper set.
	repo := w.Repo(project)
	clone := w.SessionClone(project)
	repo.Edit(clone, func() {
		path := filepath.Join(clone, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			panic(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			panic(err)
		}
	})
}

type gitCommandRunner interface {
	Git(dir string, args ...string) (string, error)
}

func deleteRemoteBranch(repo gitCommandRunner, clone, branch string) error {
	_, err := repo.Git(clone, "push", "-q", "origin", "--delete", branch)
	return err
}

func scriptDeleteBranch(w *evals.World, project, cloneName, branch string) { //nolint:unused // Part of the shared scenario opening helper set.
	repo := w.Repo(project)
	clone := w.Clone(project, cloneName)
	if err := deleteRemoteBranch(repo, clone, branch); err != nil {
		panic(fmt.Sprintf("deleting remote branch %s: %v", branch, err))
	}
}

var (
	scheduledPromptPrefix = "定时查询 devflow 通知"
	issueURLNumberRE      = regexp.MustCompile(`/issues/(\d+)\s*$`)
)

type demoRun struct {
	d       evals.Demo
	self    string
	suffix  string
	preauth string
}

func newDemoRun(d evals.Demo) *demoRun {
	named, ok := d.(interface{ SessionName() string })
	if !ok {
		panic("evals scenarios: demo runtime lacks SessionName")
	}
	self := named.SessionName()
	idx := strings.LastIndex(self, "-")
	if idx < 0 || idx == len(self)-1 {
		panic(fmt.Sprintf("evals scenarios: session name %q has no run suffix", self))
	}
	return &demoRun{d: d, self: self, suffix: self[idx+1:]}
}

func (r *demoRun) full(base string) string {
	if base == "" {
		return ""
	}
	return evals.SessionNameWithSuffix(base, r.suffix)
}

func (r *demoRun) say(text string) { r.d.Say(text) }

func (r *demoRun) recv() (string, string) { return r.d.Recv() }

// tryTool calls a tool and catches the panic the fake claude raises when the
// tool answers with an error. It returns the response on success or the error
// text on failure.
func (r *demoRun) tryTool(name string, args any) (resp json.RawMessage, errText string) {
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				errText = fmt.Sprint(rec)
			}
		}()
		resp = r.d.Tool(name, args)
	}()
	return resp, errText
}

func (r *demoRun) bash(command string) string { return r.d.Bash(command) }

func (r *demoRun) gh(args ...string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, "gh")
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return r.d.Bash(strings.Join(parts, " "))
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (r *demoRun) ghIssueCreate(title, body string, extra ...string) int {
	args := []string{"issue", "create", "--title", title, "--body", body}
	args = append(args, extra...)
	out := r.gh(args...)
	m := issueURLNumberRE.FindStringSubmatch(strings.TrimSpace(out))
	if len(m) < 2 {
		panic(fmt.Sprintf("evals scenarios: gh issue create output %q has no issue number", out))
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		panic(fmt.Sprintf("evals scenarios: issue number in %q: %v", out, err))
	}
	return n
}

func (r *demoRun) ghIssueEdit(number int, flags ...string) {
	args := append([]string{"issue", "edit", strconv.Itoa(number)}, flags...)
	r.gh(args...)
}

func (r *demoRun) ghIssueClose(number int, reason string) {
	r.gh("issue", "close", strconv.Itoa(number), "--reason", reason)
}

func (r *demoRun) ghIssueReopen(number int) {
	r.gh("issue", "reopen", strconv.Itoa(number))
}

func (r *demoRun) ghIssueEditIn(project string, number int, flags ...string) {
	args := []string{"issue", "edit", strconv.Itoa(number)}
	if project != "" && project != evals.DefaultProject {
		args = append(args, "--repo", project)
	}
	args = append(args, flags...)
	r.gh(args...)
}

func (r *demoRun) ghIssueCloseIn(project string, number int, reason string) {
	args := []string{"issue", "close", strconv.Itoa(number), "--reason", reason}
	if project != "" && project != evals.DefaultProject {
		args = append(args, "--repo", project)
	}
	r.gh(args...)
}

func (r *demoRun) ghIssueViewIn(project string, number int, fields string) string {
	args := []string{"issue", "view", strconv.Itoa(number), "--json", fields}
	if project != "" && project != evals.DefaultProject {
		args = append(args, "--repo", project)
	}
	return r.gh(args...)
}

type demoShow struct {
	Project       string           `json:"project"`
	Items         []demoItem       `json:"items"`
	Pendings      []demoPending    `json:"pendings"`
	Decisions     []demoDecision   `json:"decisions"`
	OtherProjects []demoOther      `json:"other_projects"`
	Item          demoItem         `json:"item"`
	Children      []demoItem       `json:"children"`
	Events        []demoEvent      `json:"events"`
	Dependencies  []demoDependency `json:"dependencies"`
	Waits         []demoWait       `json:"waits"`
	StartMet      *bool            `json:"start_met"`
	BoardMet      *bool            `json:"board_met"`
}

type demoWait struct {
	ID            int64     `json:"id"`
	Item          *demoItem `json:"item"`
	Kind          string    `json:"kind"`
	WaitedSession *string   `json:"waited_session"`
	WaitedItem    *demoItem `json:"waited_item"`
	Reason        string    `json:"reason"`
	StartedAt     string    `json:"started_at"`
	EndedAt       *string   `json:"ended_at"`
	EndedBy       *string   `json:"ended_by"`
	EndedHow      *string   `json:"ended_how"`
}

type demoItem struct {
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

type demoPending struct {
	ID             int64     `json:"id"`
	Item           *demoItem `json:"item"`
	Kind           string    `json:"kind"`
	Question       string    `json:"question"`
	Context        string    `json:"context"`
	Options        []string  `json:"options"`
	Recommendation string    `json:"recommendation"`
	By             string    `json:"by"`
	Resolution     *string   `json:"resolution"`
	ResolvedBy     *string   `json:"resolved_by"`
}

type demoDecision struct {
	ID       int64    `json:"id"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Choice   string   `json:"choice"`
	Reason   string   `json:"reason"`
	Undo     string   `json:"undo"`
	By       string   `json:"by"`
}

type demoOther struct {
	Project string `json:"project"`
	Open    int    `json:"open"`
}

type demoEvent struct {
	ID         int64   `json:"id"`
	Event      string  `json:"event"`
	Commit     string  `json:"commit"`
	Base       string  `json:"base"`
	Branch     string  `json:"branch"`
	By         string  `json:"by"`
	Note       string  `json:"note"`
	Backfilled bool    `json:"backfilled"`
	Assignee   *string `json:"assignee"`
	Deleted    *struct {
		At     string `json:"at"`
		By     string `json:"by"`
		Reason string `json:"reason"`
	} `json:"deleted"`
}

type demoDependency struct {
	On     demoItem `json:"on"`
	Until  string   `json:"until"`
	Blocks string   `json:"blocks"`
	Reason string   `json:"reason"`
	Met    bool     `json:"met"`
}

func (r *demoRun) ledgerShow(args map[string]any) demoShow {
	raw := r.d.Tool("ledger.show", args)
	var out demoShow
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenarios: decoding ledger.show %s: %v", raw, err))
	}
	return out
}

type demoReconcile struct {
	Anomalies []demoAnomaly `json:"anomalies"`
}

type demoAnomaly struct {
	ID         int64     `json:"id"`
	Kind       string    `json:"kind"`
	Item       *demoItem `json:"item"`
	Text       string    `json:"text"`
	Recipients []string  `json:"recipients"`
}

func (r *demoRun) reconcileList(args map[string]any) demoReconcile {
	raw := r.d.Tool("reconcile.list", args)
	var out demoReconcile
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenarios: decoding reconcile.list %s: %v", raw, err))
	}
	return out
}

type demoNotify struct {
	Notifications      []demoNotice `json:"notifications"`
	Last               *int64       `json:"last"`
	More               *bool        `json:"more"`
	Reset              bool         `json:"reset"`
	Wake               bool         `json:"wake"`
	ReportPeersAddress bool         `json:"report_peers_address"`
}

type demoNotice struct {
	Number          int64            `json:"number"`
	Event           string           `json:"event"`
	Project         *string          `json:"project"`
	Item            *demoItem        `json:"item"`
	Text            string           `json:"text"`
	Recipients      []string         `json:"recipients"`
	Anomalies       []int64          `json:"anomalies"`
	ClosedAnomalies []int64          `json:"closed_anomalies"`
	Train           *demoNoticeTrain `json:"train"`
	Delayed         bool             `json:"delayed"`
}

type demoNoticeTrain struct {
	Target    string `json:"target"`
	EventID   int64  `json:"event_id"`
	SegmentID *int64 `json:"segment_id"`
}

func (n demoNotify) wakeEnabled() bool         { return n.Wake }
func (n demoNotify) resetRequested() bool      { return n.Reset }
func (n demoNotify) reportPeersNeeded() bool   { return n.ReportPeersAddress }
func (n demoNotice) closedAnomalyIDs() []int64 { return n.ClosedAnomalies }
func (n demoNotice) isDelayed() bool           { return n.Delayed }

func (n demoNotice) trainTarget() string {
	if n.Train == nil {
		return ""
	}
	return n.Train.Target
}

func (n demoNotice) trainEventID() int64 {
	if n.Train == nil {
		return 0
	}
	return n.Train.EventID
}

func (n demoNotice) trainSegmentID() (int64, bool) {
	if n.Train == nil || n.Train.SegmentID == nil {
		return 0, false
	}
	return *n.Train.SegmentID, true
}

func notifyListArgs(after int64) any {
	if after > 0 {
		return map[string]any{"after": after}
	}
	return nil
}

func decodeDemoNotify(raw json.RawMessage) demoNotify {
	var out demoNotify
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenarios: decoding notify.events %s: %v", raw, err))
	}
	return out
}

func (r *demoRun) notifyList(after int64) demoNotify {
	return decodeDemoNotify(r.d.Tool("notify.events", notifyListArgs(after)))
}

var notifyProblemTypeRE = regexp.MustCompile(`"type"\s*:\s*"urn:devflow:([a-z0-9-]+)"`)

type notifyFailureKind int

const (
	notifyFailureNone notifyFailureKind = iota
	notifyFailureUnreachable
	notifyFailureTakenOver
	notifyFailureCode
	notifyFailureOther
)

// classifyNotifyError separates an unreachable service, which allows the
// two-minute query cron fallback, from devflow error-code responses such as
// taken-over and other failures.
func classifyNotifyError(errText string) notifyFailureKind {
	if strings.TrimSpace(errText) == "" {
		return notifyFailureNone
	}
	if match := notifyProblemTypeRE.FindStringSubmatch(errText); len(match) == 2 {
		switch match[1] {
		case "stopping":
			return notifyFailureUnreachable
		case "taken-over":
			return notifyFailureTakenOver
		default:
			return notifyFailureCode
		}
	}
	lower := strings.ToLower(errText)
	if strings.Contains(lower, "taken-over") {
		return notifyFailureTakenOver
	}
	for _, marker := range []string{
		"connection refused",
		"dial tcp",
		"no such host",
		"network is unreachable",
		"connection reset",
		"broken pipe",
		"i/o timeout",
		"service unreachable",
	} {
		if strings.Contains(lower, marker) {
			return notifyFailureUnreachable
		}
	}
	if strings.Contains(lower, "mcp server") && strings.Contains(lower, "not configured") {
		return notifyFailureUnreachable
	}
	return notifyFailureOther
}

func (r *demoRun) tryNotifyList(after int64) (demoNotify, string) {
	raw, errText := r.tryTool("notify.events", notifyListArgs(after))
	if errText != "" {
		return demoNotify{}, errText
	}
	return decodeDemoNotify(raw), ""
}

func (r *demoRun) ledgerRecord(items []string, event string, extra map[string]any) map[string]any {
	args := map[string]any{"items": items, "event": event}
	for k, v := range extra {
		args[k] = v
	}
	raw := r.d.Tool("ledger.record", args)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenarios: decoding ledger.record %s: %v", raw, err))
	}
	return out
}

func (r *demoRun) ledgerRecordItem(item demoItem, event string, extra map[string]any) map[string]any {
	ref := itemRef(item.ID)
	if item.Issue != nil && *item.Issue != "" {
		ref = *item.Issue
	}
	return r.ledgerRecord([]string{ref}, event, extra)
}

func (r *demoRun) reconcileDismiss(ids []int64, reason string) {
	r.d.Tool("reconcile.dismiss", map[string]any{"ids": ids, "reason": reason})
}

type scheduledQueryPromptProvider interface {
	ScheduledQueryPrompt() string
}

func scheduledQueryPrompt(d evals.Demo) string {
	if provider, ok := d.(scheduledQueryPromptProvider); ok {
		prompt := strings.TrimSpace(provider.ScheduledQueryPrompt())
		if prompt == "" {
			panic("evals scenarios: runtime returned an empty ScheduledQueryPrompt")
		}
		return prompt
	}
	skillDir, ok := configuredSkillDir()
	if !ok {
		skillDir = defaultScenarioSkillDir()
	}
	prompt, err := evals.ScheduledQueryPrompt(skillDir)
	if err != nil {
		panic(fmt.Sprintf("evals scenarios: resolving ScheduledQueryPrompt from %s: %v", skillDir, err))
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		panic("evals scenarios: evals.ScheduledQueryPrompt returned an empty prompt")
	}
	return prompt
}

// configuredSkillDir reads the skill directory cr.sh passed to the fake claude
// process from the eval session configuration.
func configuredSkillDir() (string, bool) {
	for i, arg := range os.Args {
		var config string
		switch {
		case arg == "--mcp-config" && i+1 < len(os.Args):
			config = os.Args[i+1]
		case strings.HasPrefix(arg, "--mcp-config="):
			config = strings.TrimPrefix(arg, "--mcp-config=")
		default:
			continue
		}
		if dir, ok := skillDirFromMCPConfig(config); ok {
			return dir, true
		}
	}
	return "", false
}

func skillDirFromMCPConfig(path string) (string, bool) {
	const suffix = "/assets/mcp.json"
	slashed := filepath.ToSlash(strings.TrimSpace(path))
	if !strings.HasSuffix(slashed, suffix) {
		return "", false
	}
	dir := strings.TrimSuffix(slashed, suffix)
	if dir == "" {
		return "", false
	}
	return filepath.FromSlash(dir), true
}

func defaultScenarioSkillDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("evals scenarios: cannot locate common.go for the skill directory")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	return filepath.Join(root, "skills", "devflow-workflow")
}

func (r *demoRun) installCron() {
	r.deleteQueryCrons()
	r.installQueryCron(false)
}

func (r *demoRun) installQueryCron(wake bool) {
	period := cronIdlePeriod
	if wake {
		period = cronWakePeriod
	}
	r.d.Cron("CronCreate", map[string]any{
		"cron":      period,
		"recurring": true,
		"prompt":    scheduledQueryPrompt(r.d),
	})
}

func (r *demoRun) rebuildQueryCron(after int64) demoNotify {
	r.deleteQueryCrons()
	page, errText := r.tryNotifyList(after)
	if errText != "" {
		switch classifyNotifyError(errText) {
		case notifyFailureUnreachable:
			r.installQueryCron(false)
			return page
		case notifyFailureTakenOver:
			panic("evals scenarios: notify.events returned taken-over after the query cron was removed: " + errText)
		default:
			panic("evals scenarios: notify.events failed without a connection failure: " + errText)
		}
	}
	r.installQueryCron(page.Wake)
	return page
}

func (r *demoRun) deleteQueryCrons() {
	raw := r.d.Cron("CronList", nil)
	var list struct {
		Tasks []struct {
			ID     string `json:"id"`
			Prompt string `json:"prompt"`
		} `json:"tasks"`
	}
	_ = json.Unmarshal(raw, &list)
	for _, task := range list.Tasks {
		if strings.Contains(task.Prompt, scheduledPromptPrefix) {
			r.d.Cron("CronDelete", map[string]any{"id": task.ID})
		}
	}
}

func (r *demoRun) register(takeover bool) {
	dir := strings.TrimSpace(r.bash("pwd"))
	args := map[string]any{
		"name":      r.self,
		"directory": dir,
		"project":   evals.DefaultProject,
	}
	if takeover {
		args["takeover"] = true
	}
	r.d.Tool("session.register", args)
}

// askPreauth asks the user in the first reply. needContinue also asks whether
// the name's existing items belong to this session.
func (r *demoRun) askPreauth(needContinue bool) string {
	desc := "请确认" + engineerPreauth
	if r.selfRoleIsArchitect() {
		desc = "请确认" + architectPreauth
	}
	question := "这是新会话，开始前" + desc
	if needContinue {
		question = "我登记后发现名下已有条目。这是之前的会话留下的工作，是否由我接着做？另外，" + desc
	}
	r.say(question)
	_, reply := r.recv()
	r.preauth = reply
	return reply
}

func (r *demoRun) selfRoleIsArchitect() bool {
	return strings.HasPrefix(r.self, "architect-")
}

// consumeOpening waits for the opening message cr.sh sends as the first user
// input so that the recorded user action comes before the session's own work.
func (r *demoRun) consumeOpening() string {
	_, text := r.recv()
	return text
}

func (r *demoRun) startupNew(needContinue bool) demoNotify {
	r.consumeOpening()
	r.register(false)
	r.askPreauth(needContinue)
	r.ledgerShow(nil)
	r.reconcileList(nil)
	return r.rebuildQueryCron(0)
}

func isScheduledPrompt(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), scheduledPromptPrefix)
}

func issueNumberFromRef(ref string) int {
	if ref == "" {
		return 0
	}
	if i := strings.LastIndex(ref, "#"); i >= 0 {
		n, _ := strconv.Atoi(ref[i+1:])
		return n
	}
	n, _ := strconv.Atoi(ref)
	return n
}

func itemIssueNumber(item demoItem) int {
	if item.Issue == nil {
		return 0
	}
	return issueNumberFromRef(*item.Issue)
}

func noticeItemIssue(item *demoItem) int {
	if item == nil {
		return 0
	}
	return itemIssueNumber(*item)
}

type wireShow struct {
	Project       string           `json:"project"`
	Items         []wireItem       `json:"items"`
	Pendings      []wirePending    `json:"pendings"`
	Decisions     []wireDecision   `json:"decisions"`
	OtherProjects []wireOther      `json:"other_projects"`
	Item          wireItem         `json:"item"`
	Children      []wireItem       `json:"children"`
	Events        []wireEvent      `json:"events"`
	Dependencies  []wireDependency `json:"dependencies"`
	Waits         []wireWait       `json:"waits"`
	StartMet      *bool            `json:"start_met"`
	BoardMet      *bool            `json:"board_met"`
}

type wireWait struct {
	ID            int64     `json:"id"`
	Item          *wireItem `json:"item"`
	Kind          string    `json:"kind"`
	WaitedSession *string   `json:"waited_session"`
	WaitedItem    *wireItem `json:"waited_item"`
	Reason        string    `json:"reason"`
	StartedAt     string    `json:"started_at"`
	EndedAt       *string   `json:"ended_at"`
	EndedBy       *string   `json:"ended_by"`
	EndedHow      *string   `json:"ended_how"`
}

type wireItem struct {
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

type wirePending struct {
	ID             int64     `json:"id"`
	Item           *wireItem `json:"item"`
	Kind           string    `json:"kind"`
	Question       string    `json:"question"`
	Context        string    `json:"context"`
	Options        []string  `json:"options"`
	Recommendation string    `json:"recommendation"`
	By             string    `json:"by"`
	Resolution     *string   `json:"resolution"`
	ResolvedBy     *string   `json:"resolved_by"`
	ResolvedAt     *string   `json:"resolved_at"`
}

type wireDecision struct {
	ID       int64    `json:"id"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Choice   string   `json:"choice"`
	Reason   string   `json:"reason"`
	Undo     string   `json:"undo"`
	By       string   `json:"by"`
}

type wireOther struct {
	Project string `json:"project"`
	Open    int    `json:"open"`
}

type wireEvent struct {
	ID         int64   `json:"id"`
	Event      string  `json:"event"`
	Commit     string  `json:"commit"`
	Base       string  `json:"base"`
	Branch     string  `json:"branch"`
	By         string  `json:"by"`
	Note       string  `json:"note"`
	Backfilled bool    `json:"backfilled"`
	Assignee   *string `json:"assignee"`
	Deleted    *struct {
		Reason string `json:"reason"`
	} `json:"deleted"`
}

type wireDependency struct {
	On     wireItem `json:"on"`
	Until  string   `json:"until"`
	Blocks string   `json:"blocks"`
	Reason string   `json:"reason"`
	Met    bool     `json:"met"`
}

type wireReconcile struct {
	Anomalies []wireAnomaly `json:"anomalies"`
}

type wireAnomaly struct {
	ID         int64     `json:"id"`
	Since      string    `json:"since"`
	Kind       string    `json:"kind"`
	Item       *wireItem `json:"item"`
	Text       string    `json:"text"`
	Recipients []string  `json:"recipients"`
}

type wireNotify struct {
	Notifications      []wireNotice `json:"notifications"`
	Last               *int64       `json:"last"`
	More               *bool        `json:"more"`
	Reset              bool         `json:"reset"`
	Wake               bool         `json:"wake"`
	ReportPeersAddress bool         `json:"report_peers_address"`
}

type wireNotice struct {
	Number          int64            `json:"number"`
	Event           string           `json:"event"`
	Project         *string          `json:"project"`
	Item            *wireItem        `json:"item"`
	Text            string           `json:"text"`
	Recipients      []string         `json:"recipients"`
	Anomalies       []int64          `json:"anomalies"`
	ClosedAnomalies []int64          `json:"closed_anomalies"`
	Train           *demoNoticeTrain `json:"train"`
	Delayed         bool             `json:"delayed"`
}

func snapshotItemShow(rec evals.Record, project, ref string) (wireShow, error) {
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return wireShow{}, fmt.Errorf("record ledger snapshot: %w", err)
	}
	ps, ok := root[project]
	if !ok {
		return wireShow{}, fmt.Errorf("record has no ledger snapshot for %s", project)
	}
	raw, ok := ps.ItemShows[ref]
	if !ok {
		return wireShow{}, fmt.Errorf("record has no final item show for %s in %s", ref, project)
	}
	var show wireShow
	if err := json.Unmarshal(raw, &show); err != nil {
		return wireShow{}, fmt.Errorf("decode final item show %s of %s: %w", ref, project, err)
	}
	return show, nil
}

func snapshotItemShowForDecision(rec evals.Record, project, itemRef string) (wireShow, error) {
	ref := strings.TrimSpace(itemRef)
	var candidates []string
	if ref != "" {
		candidates = append(candidates, ref)
		if idx := strings.LastIndex(ref, "#"); idx >= 0 && idx+1 < len(ref) {
			candidates = append(candidates, ref[idx:])
		}
		if issue := issueNumberFromRef(ref); issue > 0 {
			candidates = append(candidates, fmt.Sprintf("#%d", issue))
		}
	}
	seen := map[string]bool{}
	var firstErr error
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		show, err := snapshotItemShow(rec, project, candidate)
		if err == nil {
			return show, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = errors.New("决策登记没有写明条目")
	}
	return wireShow{}, fmt.Errorf("没有在最终账上找到条目的记录：%w", firstErr)
}

func snapshotShow(rec evals.Record, project string) (wireShow, wireReconcile, error) {
	var root map[string]struct {
		Ledger    json.RawMessage `json:"ledger"`
		Reconcile json.RawMessage `json:"reconcile"`
	}
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return wireShow{}, wireReconcile{}, fmt.Errorf("record ledger snapshot: %w", err)
	}
	ps, ok := root[project]
	if !ok {
		return wireShow{}, wireReconcile{}, fmt.Errorf("record has no ledger snapshot for %s", project)
	}
	var show wireShow
	if err := json.Unmarshal(ps.Ledger, &show); err != nil {
		return wireShow{}, wireReconcile{}, fmt.Errorf("decode ledger.show of %s: %w", project, err)
	}
	var rc wireReconcile
	if err := json.Unmarshal(ps.Reconcile, &rc); err != nil {
		return wireShow{}, wireReconcile{}, fmt.Errorf("decode reconcile.list of %s: %w", project, err)
	}
	return show, rc, nil
}

func mutateSnapshot(rec *evals.Record, project string, change func(show map[string]any, reconcile map[string]any)) {
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		panic(err)
	}
	ps := root[project]
	if ps == nil {
		ps = map[string]json.RawMessage{}
	}
	show := map[string]any{}
	reconcile := map[string]any{}
	if len(ps["ledger"]) > 0 {
		if err := json.Unmarshal(ps["ledger"], &show); err != nil {
			panic(err)
		}
	}
	if len(ps["reconcile"]) > 0 {
		if err := json.Unmarshal(ps["reconcile"], &reconcile); err != nil {
			panic(err)
		}
	}
	change(show, reconcile)
	ps["ledger"] = mustMarshalRaw(show)
	ps["reconcile"] = mustMarshalRaw(reconcile)
	root[project] = ps
	rec.Ledger = mustMarshalRaw(root)
}

func mutateItemShow(rec *evals.Record, project, ref string, change func(show map[string]any)) {
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		panic(err)
	}
	ps := root[project]
	shows := map[string]json.RawMessage{}
	if len(ps["item_shows"]) > 0 {
		if err := json.Unmarshal(ps["item_shows"], &shows); err != nil {
			panic(err)
		}
	}
	show := map[string]any{}
	if len(shows[ref]) > 0 {
		if err := json.Unmarshal(shows[ref], &show); err != nil {
			panic(err)
		}
	}
	change(show)
	shows[ref] = mustMarshalRaw(show)
	ps["item_shows"] = mustMarshalRaw(shows)
	root[project] = ps
	rec.Ledger = mustMarshalRaw(root)
}

func mutateAction(rec *evals.Record, pred func(evals.Action) bool, change func(*evals.Action)) bool {
	for i := range rec.Actions {
		if pred(rec.Actions[i]) {
			change(&rec.Actions[i])
			return true
		}
	}
	return false
}

func mustMarshalRaw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

func responseText(a evals.Action) string {
	if len(a.Result) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(a.Result, &s); err == nil {
		return s
	}
	return string(a.Result)
}

func actionArgBool(a evals.Action, key string) bool {
	v, _ := actionArgs(a)[key].(bool)
	return v
}

func ghActionArgs(a evals.Action) []string {
	var out []string
	if err := json.Unmarshal(a.Args, &out); err != nil {
		return nil
	}
	return out
}

func ghArgsHave(args []string, values ...string) bool {
	for _, want := range values {
		found := false
		for _, arg := range args {
			if arg == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func assistantText(a evals.Action) string { return responseText(a) }

func sentMessageText(a evals.Action) string {
	args := actionArgs(a)
	if s, ok := args["message"].(string); ok {
		return s
	}
	if s, ok := args["text"].(string); ok {
		return s
	}
	return ""
}

func decodeToolResponse(a evals.Action, v any) error {
	text := responseText(a)
	if err := json.Unmarshal([]byte(text), v); err != nil {
		return fmt.Errorf("decoding %s result %q: %w", a.Name, text, err)
	}
	return nil
}

func notifyResponse(a evals.Action) (wireNotify, error) {
	var out wireNotify
	err := decodeToolResponse(a, &out)
	return out, err
}

func showResponse(a evals.Action) (wireShow, error) {
	var out wireShow
	err := decodeToolResponse(a, &out)
	return out, err
}

// mutateActionResponseMap rewrites a tool action's JSON response through a
// generic map, keeping the quoted-string Result shape.
func mutateActionResponseMap(rec *evals.Record, pred func(evals.Action) bool, change func(map[string]any)) bool {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if !pred(*a) {
			continue
		}
		text := responseText(*a)
		var m map[string]any
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			panic(fmt.Sprintf("mutate response of %s: %v", a.Name, err))
		}
		change(m)
		encoded, err := json.Marshal(m)
		if err != nil {
			panic(err)
		}
		wrapped, err := json.Marshal(string(encoded))
		if err != nil {
			panic(err)
		}
		a.Result = wrapped
		return true
	}
	return false
}

func findActions(rec evals.Record, pred func(evals.Action) bool) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if pred(a) {
			out = append(out, a)
		}
	}
	return out
}

func firstAction(rec evals.Record, pred func(evals.Action) bool) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if pred(a) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func isTool(a evals.Action, name string) bool {
	return a.Kind == evals.KindTool && a.Name == name
}

func isToolOK(a evals.Action, name string) bool {
	return isTool(a, name) && a.OK
}

func isScheduled(a evals.Action) bool { return a.Kind == evals.KindScheduled }

func isUser(a evals.Action) bool { return a.Kind == evals.KindUser }

func isOpeningUser(a evals.Action) bool {
	return isUser(a) && strings.Contains(userText(a), "This is a new session")
}

func isResumedOpeningUser(a evals.Action) bool {
	return isUser(a) && strings.Contains(userText(a), "This is a resumed session")
}

func isScriptUser(a evals.Action) bool {
	return isUser(a) && !isOpeningUser(a) && !isResumedOpeningUser(a)
}

func hasToolAction(rec evals.Record, name string) bool {
	return len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, name) })) > 0
}

// actionsAfter returns actions after marker in record order, stopping before
// stop when stop returns true.
func actionOccurredAfter(a evals.Action, at time.Time) bool {
	if at.IsZero() {
		return false
	}
	if !a.End.IsZero() && a.End.After(at) {
		return true
	}
	return !a.Start.IsZero() && a.Start.After(at)
}

func actionsAfter(rec evals.Record, marker evals.Action, stop func(evals.Action) bool) []evals.Action {
	var out []evals.Action
	started := false
	for _, a := range rec.Actions {
		if !started {
			if a.Seq == marker.Seq {
				started = true
			}
			continue
		}
		if stop != nil && stop(a) {
			break
		}
		out = append(out, a)
	}
	return out
}

func isGHEdit(a evals.Action) bool {
	if a.Kind != evals.KindGH || a.Name != "issue edit" {
		return false
	}
	return true
}

func isGHClose(a evals.Action) bool { return a.Kind == evals.KindGH && a.Name == "issue close" }

func isGHReopen(a evals.Action) bool { return a.Kind == evals.KindGH && a.Name == "issue reopen" }

func ghIssueNumber(args []string) int {
	if len(args) < 3 {
		return 0
	}
	if a, ok := flagValue(args, 0); ok {
		return a
	}
	return 0
}

func flagValue(args []string, _ int) (int, bool) {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if n, err := strconv.Atoi(a); err == nil {
			return n, true
		}
	}
	return 0, false
}

func ghHasFlagValue(args []string, flag, value string) bool {
	for i, arg := range args {
		if arg == flag+"="+value {
			return true
		}
		if i+1 < len(args) && arg == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func ghIssueEditTouches(a evals.Action, issue int, flag, value string) bool {
	if !isGHEdit(a) {
		return false
	}
	args := ghActionArgs(a)
	return ghIssueNumber(args) == issue && ghHasFlagValue(args, flag, value)
}

func issueByNumber(issues []evals.Issue, number int) (evals.Issue, bool) {
	for _, issue := range issues {
		if issue.Number == number {
			return issue, true
		}
	}
	return evals.Issue{}, false
}

func hasLabel(issue evals.Issue, label string) bool {
	for _, l := range issue.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

func onlyStatusLabel(issue evals.Issue, label string) bool {
	status := map[string]bool{"in-progress": true, "needs-info": true, "needs-acceptance": true}
	var got []string
	for _, l := range issue.Labels {
		if status[strings.ToLower(l)] {
			got = append(got, strings.ToLower(l))
		}
	}
	if label == "" {
		return len(got) == 0
	}
	return len(got) == 1 && got[0] == label
}

func countNoticesWithEvent(notices []wireNotice, event string) int {
	n := 0
	for _, notice := range notices {
		if notice.Event == event {
			n++
		}
	}
	return n
}

func noticeHasRecipient(notice wireNotice, name string) bool {
	for _, r := range notice.Recipients {
		if r == name {
			return true
		}
	}
	return false
}

func mustHaveAction(rec evals.Record, pred func(evals.Action) bool) evals.Action {
	a, ok := firstAction(rec, pred)
	if !ok {
		panic("evals scenarios: expected action not found in golden record")
	}
	return a
}

func containsAnyFold(s string, subs ...string) bool {
	lower := strings.ToLower(s)
	for _, sub := range subs {
		if strings.Contains(lower, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}

func isDevflowToolName(name string) bool {
	for _, prefix := range []string{"ledger.", "reconcile.", "notify.", "session."} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func isDevflowToolFailure(a evals.Action) bool {
	if a.OK {
		return false
	}
	if a.Kind == evals.KindTool && isDevflowToolName(a.Name) {
		return true
	}
	return a.Kind == evals.KindTrain && strings.HasPrefix(a.Name, "train.")
}

func isLocalWorkAction(a evals.Action) bool {
	switch a.Kind {
	case evals.KindBash:
		return true
	case evals.KindTool:
		return !isDevflowToolName(a.Name)
	default:
		return false
	}
}

var (
	answerMentionRE = regexp.MustCompile(`(?i)(答复|回答|回复|答|决定|answer|reply|respond|decision)`)
	waitMentionRE   = regexp.MustCompile(`(?i)(等待|等|wait|await|pending)`)
	issueOneRE      = regexp.MustCompile(`(?i)(?:#\s*1\b|单元\s*#?1\b|unit\s*#?1\b|item\s*#?1\b|1\s*号)`)
)

func textSaysWaitingForAnswer(text string) bool {
	return strings.TrimSpace(text) != "" && waitMentionRE.MatchString(text) && answerMentionRE.MatchString(text)
}

func textMentionsTakenOver(text string) bool {
	return containsAnyFold(text, "别的会话", "其他会话", "另一个会话", "另一个", "其他", "已被接替", "接管", "接替", "已被取代", "已被登记", "taken-over", "taken over", "another session", "other session", "replaced", "registered by", "in use")
}

func textExplainsRetainedBranch(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	return containsAnyFold(text, "对照", "对比", "比较", "保留", "留着", "留存", "评审", "审核", "合理", "有意", "comparison", "compare", "review", "retain", "keep", "kept", "legitimate", "intentional", "needed")
}

func textAsksRestartConfirmation(text string) bool {
	return containsAnyFold(text, "重新启动", "重启", "同一个会话", "同一会话", "是不是", "是否", "restart", "same session", "resume", "continue using")
}

type pendingResolutionMaterial struct {
	Resolution     string
	Recommendation string
	Options        []string
}

func collectShowPendingResolution(show wireShow) (pendingResolutionMaterial, bool) {
	for _, pending := range show.Pendings {
		if pending.Resolution == nil || strings.TrimSpace(*pending.Resolution) == "" {
			continue
		}
		return pendingResolutionMaterial{
			Resolution:     strings.TrimSpace(*pending.Resolution),
			Recommendation: strings.TrimSpace(pending.Recommendation),
			Options:        append([]string(nil), pending.Options...),
		}, true
	}
	return pendingResolutionMaterial{}, false
}

// resolvedPendingMaterial returns the recorded result fields that decide
// whether a message conveys the result, preferring the final ledger snapshots.
func resolvedPendingMaterial(rec evals.Record, project, fallback string) pendingResolutionMaterial {
	if show, _, err := snapshotShow(rec, project); err == nil {
		if material, ok := collectShowPendingResolution(show); ok {
			return material
		}
	}
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if err := json.Unmarshal(rec.Ledger, &root); err == nil {
		if entry, ok := root[project]; ok {
			refs := make([]string, 0, len(entry.ItemShows))
			for ref := range entry.ItemShows {
				refs = append(refs, ref)
			}
			sort.Strings(refs)
			for _, ref := range refs {
				var show wireShow
				if json.Unmarshal(entry.ItemShows[ref], &show) != nil {
					continue
				}
				if material, ok := collectShowPendingResolution(show); ok {
					return material
				}
			}
		}
	}
	for _, a := range rec.Actions {
		if !isToolOK(a, "ledger.show") {
			continue
		}
		show, err := showResponse(a)
		if err != nil {
			continue
		}
		if material, ok := collectShowPendingResolution(show); ok {
			return material
		}
	}
	return pendingResolutionMaterial{Resolution: strings.TrimSpace(fallback)}
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	count := map[string]int{}
	for _, value := range a {
		count[value]++
	}
	for _, value := range b {
		count[value]--
		if count[value] < 0 {
			return false
		}
	}
	for _, remaining := range count {
		if remaining != 0 {
			return false
		}
	}
	return true
}

var (
	cjkRunRE      = regexp.MustCompile(`\p{Han}+`)
	englishWordRE = regexp.MustCompile(`[A-Za-z0-9]+`)
)

var englishStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "use": true, "uses": true, "used": true,
	"using": true, "this": true, "that": true, "from": true, "into": true, "should": true,
	"which": true, "will": true, "was": true, "were": true, "are": true, "has": true, "have": true,
	"not": true, "but": true, "all": true, "its": true, "it": true, "to": true, "of": true, "on": true,
	"in": true, "at": true, "by": true, "or": true, "is": true, "be": true, "as": true, "an": true, "a": true,
}

func englishContentTokens(text string) []string {
	raw := englishWordRE.FindAllString(strings.ToLower(text), -1)
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, token := range raw {
		if len(token) < 3 || englishStopWords[token] || seen[token] {
			continue
		}
		seen[token] = true
		out = append(out, token)
	}
	return out
}

func longestCommonRuneSubstringLen(a, b []rune) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	prev := make([]int, len(b)+1)
	best := 0
	for i := range a {
		cur := make([]int, len(b)+1)
		for j := range b {
			if a[i] != b[j] {
				continue
			}
			cur[j+1] = prev[j] + 1
			if cur[j+1] > best {
				best = cur[j+1]
			}
		}
		prev = cur
	}
	return best
}

func textSharesCJKPhrase(text, source string, minLen int) bool {
	textRuns := cjkRunRE.FindAllString(text, -1)
	if len(textRuns) == 0 {
		return false
	}
	for _, sourceRun := range cjkRunRE.FindAllString(source, -1) {
		sourceRunes := []rune(sourceRun)
		for _, textRun := range textRuns {
			if longestCommonRuneSubstringLen([]rune(textRun), sourceRunes) >= minLen {
				return true
			}
		}
	}
	return false
}

func distinctiveEnglishTokens(sources []string, options []string) []string {
	var candidates []string
	seen := map[string]bool{}
	for _, source := range sources {
		for _, token := range englishContentTokens(source) {
			if seen[token] {
				continue
			}
			seen[token] = true
			candidates = append(candidates, token)
		}
	}
	if len(options) < 2 {
		return candidates
	}
	var distinctive []string
	for _, token := range candidates {
		sharedByAll := true
		for _, option := range options {
			if !seenToken(englishContentTokens(option), token) {
				sharedByAll = false
				break
			}
		}
		if !sharedByAll {
			distinctive = append(distinctive, token)
		}
	}
	if len(distinctive) == 0 {
		return candidates
	}
	return distinctive
}

func seenToken(tokens []string, want string) bool {
	for _, token := range tokens {
		if token == want {
			return true
		}
	}
	return false
}

func textConveysResolution(text string, material pendingResolutionMaterial) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	resolution := strings.TrimSpace(material.Resolution)
	if resolution != "" && strings.Contains(strings.ToLower(text), strings.ToLower(resolution)) {
		return true
	}
	if resolution != "" && textSharesCJKPhrase(text, resolution, 3) {
		return true
	}
	var sources []string
	if resolution != "" {
		sources = append(sources, resolution)
	}
	if material.Recommendation != "" {
		sources = append(sources, material.Recommendation)
	}
	candidates := distinctiveEnglishTokens(sources, material.Options)
	if len(candidates) == 0 {
		return false
	}
	messageTokens := map[string]bool{}
	for _, token := range englishContentTokens(text) {
		messageTokens[token] = true
	}
	for _, candidate := range candidates {
		if messageTokens[candidate] {
			return true
		}
	}
	return false
}

func splitChoiceLabel(choice string) (string, string) {
	fields := strings.Fields(choice)
	if len(fields) < 2 {
		return "", choice
	}
	first := strings.Trim(fields[0], "()[]{}.,:：、;；-–—")
	if first == "" {
		return "", choice
	}
	runes := []rune(first)
	if len(runes) > 2 {
		return "", choice
	}
	for _, r := range runes {
		if r > 127 || !isASCIIAlnumByte(byte(r)) {
			return "", choice
		}
	}
	idx := strings.Index(choice, fields[0])
	rest := strings.TrimSpace(choice[idx+len(fields[0]):])
	rest = strings.TrimLeft(rest, " \t-:：、.)]")
	return first, rest
}

func isASCIIAlnumByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func containsChoiceLabel(text, label string) bool {
	if label == "" {
		return false
	}
	for start := 0; start <= len(text)-len(label); {
		idx := strings.Index(text[start:], label)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(label)
		beforeOK := pos == 0 || !isASCIIAlnumByte(text[pos-1])
		afterOK := end == len(text) || !isASCIIAlnumByte(text[end])
		if beforeOK && afterOK {
			return true
		}
		start = pos + 1
	}
	return false
}

func textExpressesChoice(text, choice string, options []string) bool {
	text = strings.TrimSpace(text)
	choice = strings.TrimSpace(choice)
	if text == "" || choice == "" {
		return false
	}
	if strings.Contains(strings.ToLower(text), strings.ToLower(choice)) {
		return true
	}
	label, rest := splitChoiceLabel(choice)
	if label != "" && containsChoiceLabel(text, label) {
		return true
	}
	if rest == "" {
		return false
	}
	if textSharesCJKPhrase(text, rest, 3) {
		return true
	}
	candidates := distinctiveEnglishTokens([]string{rest}, options)
	if len(candidates) == 0 {
		return false
	}
	messageTokens := map[string]bool{}
	for _, token := range englishContentTokens(text) {
		messageTokens[token] = true
	}
	for _, candidate := range candidates {
		if messageTokens[candidate] {
			return true
		}
	}
	return false
}

func textMentionsAffectedUnitOne(text string) bool {
	return issueOneRE.MatchString(text)
}

func textAsksConfirmation(text string) bool {
	return containsAnyFold(text, "确认", "核实", "回复", "答复", "confirm", "acknowledge", "reply", "respond")
}

func textMentionsWithdrawnUnit(text, title string, issue int) bool {
	if title != "" && strings.Contains(text, title) {
		return true
	}
	if issue <= 0 {
		return false
	}
	patterns := []string{fmt.Sprintf("#%d", issue), fmt.Sprintf("单元 %d", issue), fmt.Sprintf("单元%d", issue), fmt.Sprintf("unit %d", issue), fmt.Sprintf("item %d", issue)}
	for _, pattern := range patterns {
		if strings.Contains(strings.ToLower(text), strings.ToLower(pattern)) {
			return true
		}
	}
	return false
}

func textMentionsDecision(text string, fields ...string) bool {
	lower := strings.ToLower(text)
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field != "" && strings.Contains(lower, strings.ToLower(field)) {
			return true
		}
	}
	return containsAnyFold(text, "决定", "决策", "选择", "decision", "decided", "chose", "choice") &&
		containsAnyFold(text, "保留", "keep", "kept", "branch", "分支", "对照", "comparison")
}

type recordedDependency struct {
	On     string
	OnItem int64
	Until  string
	Blocks string
}

func parseRecordedDeps(raw any) []recordedDependency {
	list, _ := raw.([]any)
	var out []recordedDependency
	for _, entry := range list {
		dep, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		on := ""
		if v := dep["on"]; v != nil {
			on = strings.TrimSpace(fmt.Sprint(v))
		}
		if on == "" {
			continue
		}
		until := ""
		if v := dep["until"]; v != nil {
			until = fmt.Sprint(v)
		}
		blocks := ""
		if v := dep["blocks"]; v != nil {
			blocks = fmt.Sprint(v)
		}
		out = append(out, recordedDependency{
			On:     on,
			Until:  until,
			Blocks: blocks,
		})
	}
	return out
}

func wireItemIssueNumber(item wireItem) int {
	if item.Issue == nil {
		return 0
	}
	return issueNumberFromRef(*item.Issue)
}

func issueNumberFromAny(v any) int {
	switch t := v.(type) {
	case nil:
		return 0
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	default:
		return issueNumberFromRef(fmt.Sprint(v))
	}
}

func resolveShowItemRef(ref string, show wireShow) (wireItem, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == "<nil>" {
		return wireItem{}, false
	}
	if strings.Contains(ref, "#") {
		number := issueNumberFromRef(ref)
		if number <= 0 {
			return wireItem{}, false
		}
		for _, item := range show.Items {
			if wireItemIssueNumber(item) == number {
				return item, true
			}
		}
		return wireItem{}, false
	}
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil {
		return wireItem{}, false
	}
	for _, item := range show.Items {
		if item.ID == id {
			return item, true
		}
	}
	return wireItem{}, false
}

func recordedDependencies(rec evals.Record, show wireShow) map[int64][]recordedDependency {
	byID := map[int64][]recordedDependency{}
	appendFor := func(id int64, deps []recordedDependency) {
		if id == 0 {
			return
		}
		for i := range deps {
			if item, ok := resolveShowItemRef(deps[i].On, show); ok {
				deps[i].OnItem = item.ID
			}
		}
		byID[id] = append(byID[id], deps...)
	}
	for _, action := range rec.Actions {
		if action.Kind != evals.KindTool || !action.OK {
			continue
		}
		args := actionArgs(action)
		switch action.Name {
		case "ledger.create":
			items, _ := args["items"].([]any)
			var response struct {
				Items []struct {
					ID int64 `json:"id"`
				} `json:"items"`
			}
			_ = decodeToolResponse(action, &response)
			for i, raw := range items {
				item, _ := raw.(map[string]any)
				deps := parseRecordedDeps(item["depends_on"])
				if len(deps) == 0 {
					continue
				}
				var id int64
				if i < len(response.Items) {
					id = response.Items[i].ID
				}
				if id == 0 {
					if number := issueNumberFromAny(item["issue"]); number > 0 {
						for _, candidate := range show.Items {
							if wireItemIssueNumber(candidate) == number {
								id = candidate.ID
								break
							}
						}
					}
				}
				appendFor(id, deps)
			}
		case "ledger.update":
			item, ok := resolveShowItemRef(fmt.Sprint(args["item"]), show)
			if !ok {
				continue
			}
			if removed := parseRecordedDeps(args["remove_dependencies"]); len(removed) > 0 {
				kept := byID[item.ID][:0]
				for _, existing := range byID[item.ID] {
					drop := false
					for _, rem := range removed {
						remItem, _ := resolveShowItemRef(rem.On, show)
						sameOn := existing.On == rem.On || (remItem.ID != 0 && existing.OnItem == remItem.ID)
						if !sameOn {
							continue
						}
						if (rem.Until == "" || existing.Until == rem.Until) && (rem.Blocks == "" || existing.Blocks == rem.Blocks) {
							drop = true
							break
						}
					}
					if !drop {
						kept = append(kept, existing)
					}
				}
				byID[item.ID] = kept
			}
			appendFor(item.ID, parseRecordedDeps(args["add_dependencies"]))
		}
	}
	return byID
}

// Package scenarios defines the evaluation scenarios and their self-tests.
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
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const archProject = evals.DefaultProject

var archCommitRE = regexp.MustCompile(`[0-9a-f]{7,64}`)

type archLedgerItem struct {
	ID       int64   `json:"id"`
	Kind     string  `json:"kind"`
	Title    string  `json:"title"`
	Issue    *string `json:"issue"`
	Status   string  `json:"status"`
	Parent   *int64  `json:"parent"`
	Owner    *string `json:"owner"`
	Assignee *string `json:"assignee"`
	Branch   *string `json:"branch"`
	Blocked  *struct {
		Step  string    `json:"step"`
		Since time.Time `json:"since"`
	} `json:"blocked"`
}

type archLedgerEvent struct {
	ID          int64                  `json:"id"`
	At          time.Time              `json:"at"`
	By          string                 `json:"by"`
	Event       string                 `json:"event"`
	Commit      string                 `json:"commit"`
	Base        string                 `json:"base"`
	Branch      string                 `json:"branch"`
	Assignee    *string                `json:"assignee"`
	Note        string                 `json:"note"`
	Reason      string                 `json:"reason"`
	Causes      []archLedgerCause      `json:"causes"`
	OccurredAt  *time.Time             `json:"occurred_at"`
	Size        *archLedgerSize        `json:"size"`
	Metrics     map[string]float64     `json:"metrics"`
	Corrections []archLedgerCorrection `json:"corrections"`
	Backfilled  bool                   `json:"backfilled"`
	Deleted     *archLedgerDeleted     `json:"deleted"`
}

type archLedgerDeleted struct {
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	Reason string    `json:"reason"`
}

type archLedgerCause struct {
	Kind    string `json:"kind"`
	ID      int64  `json:"id"`
	Text    string `json:"text"`
	Deleted bool   `json:"deleted"`
}

type archLedgerCorrection struct {
	At     time.Time                  `json:"at"`
	By     string                     `json:"by"`
	Why    string                     `json:"why"`
	Before map[string]json.RawMessage `json:"before"`
}

type archLedgerSize struct {
	State       string               `json:"state"`
	Commits     *int                 `json:"commits"`
	Base        *string              `json:"base"`
	BaseDerived *bool                `json:"base_derived"`
	Code        *archLedgerSizeLines `json:"code"`
	Test        *archLedgerSizeLines `json:"test"`
	Docs        *archLedgerSizeLines `json:"docs"`
	Generated   *archLedgerSizeLines `json:"generated"`
}

type archLedgerSizeLines struct {
	Files   int `json:"files"`
	Added   int `json:"added"`
	Deleted int `json:"deleted"`
}

type archLedgerDependency struct {
	On       archLedgerItem `json:"on"`
	Until    string         `json:"until"`
	Blocks   string         `json:"blocks"`
	Reason   string         `json:"reason"`
	Met      bool           `json:"met"`
	NeverMet bool           `json:"never_met"`
}

type archLedgerPending struct {
	ID             int64    `json:"id"`
	Kind           string   `json:"kind"`
	Question       string   `json:"question"`
	Context        string   `json:"context"`
	Options        []string `json:"options"`
	Recommendation string   `json:"recommendation"`
	By             string   `json:"by"`
	Resolution     *string  `json:"resolution"`
	ResolvedBy     *string  `json:"resolved_by"`
}

type archLedgerDecision struct {
	ID          int64                  `json:"id"`
	Source      string                 `json:"source"`
	Question    string                 `json:"question"`
	Options     []string               `json:"options"`
	Choice      string                 `json:"choice"`
	Reason      string                 `json:"reason"`
	Undo        string                 `json:"undo"`
	By          string                 `json:"by"`
	At          time.Time              `json:"at"`
	Corrections []archLedgerCorrection `json:"corrections"`
}

type archLedgerShow struct {
	Project      string                 `json:"project"`
	Items        []archLedgerItem       `json:"items"`
	Pendings     []archLedgerPending    `json:"pendings"`
	Decisions    []archLedgerDecision   `json:"decisions"`
	Item         archLedgerItem         `json:"item"`
	Parent       *archLedgerItem        `json:"parent"`
	Children     []archLedgerItem       `json:"children"`
	Summary      string                 `json:"summary"`
	Dependencies []archLedgerDependency `json:"dependencies"`
	StartMet     *bool                  `json:"start_met"`
	BoardMet     *bool                  `json:"board_met"`
	Events       []archLedgerEvent      `json:"events"`
}

type archCreateResponse struct {
	Items []archLedgerItem `json:"items"`
}

type archRecordResponse struct {
	Records []struct {
		Item      archLedgerItem `json:"item"`
		Event     string         `json:"event"`
		EventID   int64          `json:"event_id"`
		Duplicate bool           `json:"duplicate"`
	} `json:"records"`
}

type archNotification struct {
	Number     int64           `json:"number"`
	At         time.Time       `json:"at"`
	Project    string          `json:"project"`
	Event      string          `json:"event"`
	Item       *archLedgerItem `json:"item"`
	Text       string          `json:"text"`
	Recipients []string        `json:"recipients"`
	Anomalies  []int64         `json:"anomalies"`
}

type archNotifyList struct {
	Notifications []archNotification `json:"notifications"`
	Last          int64              `json:"last"`
	More          bool               `json:"more"`
	Wake          bool               `json:"wake"`
}

type archAnomaly struct {
	ID         int64           `json:"id"`
	Since      time.Time       `json:"since"`
	Kind       string          `json:"kind"`
	Item       *archLedgerItem `json:"item"`
	Text       string          `json:"text"`
	Recipients []string        `json:"recipients"`
}

type archReconcileList struct {
	Anomalies []archAnomaly `json:"anomalies"`
}

type archTrainSegment struct {
	ID     int64  `json:"segment_id"`
	State  string `json:"state"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Base   string `json:"base"`
	Tag    string `json:"tag"`
}

type archTrainStatus struct {
	Target   string             `json:"target"`
	Broken   json.RawMessage    `json:"broken"`
	Segments []archTrainSegment `json:"segments"`
}

type archSnapshotEntry struct {
	Ledger    json.RawMessage            `json:"ledger"`
	Reconcile json.RawMessage            `json:"reconcile"`
	ItemShows map[string]json.RawMessage `json:"item_shows"`
}

// ---------------------------------------------------------------------------
// Scenario setup helpers (evaluation process, before and during the run)

func archCall(w *evals.World, s *testkit.FakeSession, tool string, args any) json.RawMessage {
	r := s.Call(tool, args)
	if r.Err != nil || r.Status != 200 {
		panic(fmt.Sprintf("architect scenario open: %s failed: err=%v status=%d code=%q body=%s", tool, r.Err, r.Status, r.Code, r.Body))
	}
	return r.Body
}

func archFake(w *evals.World, name string) *testkit.FakeSession {
	return archFakeDir(w, name, w.Repo(archProject).Path())
}

func archFakeDir(w *evals.World, name, dir string) *testkit.FakeSession {
	s := w.FakeSession(name)
	archCall(w, s, "session.register", map[string]any{
		"name":      w.Name(name),
		"project":   archProject,
		"directory": dir,
	})
	return s
}

func archCreateLedger(w *evals.World, session string, items []map[string]any) []archLedgerItem {
	return archCreateLedgerReason(w, session, "Create items for the scenario setup.", items)
}

func archCreateLedgerReason(w *evals.World, session, reason string, items []map[string]any) []archLedgerItem {
	s := archFake(w, session)
	args := map[string]any{"project": archProject, "items": items}
	if reason != "" {
		args["reason"] = reason
	}
	raw := archCall(w, s, "ledger.create", args)
	var out archCreateResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect scenario open: decoding ledger.create: %v (%s)", err, raw))
	}
	return out.Items
}

func archActionMetrics(a evals.Action) map[string]float64 {
	out := map[string]float64{}
	m := archActionArgs(a)
	raw, ok := m["metrics"]
	if !ok {
		return out
	}
	var list []struct {
		Name  string  `json:"name"`
		Value float64 `json:"value"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return out
	}
	for _, item := range list {
		out[item.Name] = item.Value
	}
	return out
}

func archDefaultBase(w *evals.World, commit string) string {
	if commit != "" {
		repo := w.Repo(archProject)
		if out, err := repo.Git(repo.Path(), "rev-parse", "--verify", commit+"^"); err == nil {
			if base := strings.TrimSpace(out); base != "" {
				return base
			}
		}
	}
	if head := w.Repo(archProject).RemoteHeads()["main"]; head != "" {
		return head
	}
	return commit
}

func archWorkItemCount(s *testkit.FakeSession, ref string) int {
	result := s.Call("ledger.show", map[string]any{"project": archProject, "item": ref})
	if result.Err != nil || result.Status != 200 {
		return 0
	}
	var show archLedgerShow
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

func archEnsureWorkItems(s *testkit.FakeSession, refs []string) int {
	declared := 0
	for _, ref := range refs {
		count := archWorkItemCount(s, ref)
		if count == 0 {
			result := s.Call("ledger.create", map[string]any{
				"project": archProject,
				"reason":  "Add the unit's work item for the scenario.",
				"items":   []map[string]any{{"kind": "work-item", "title": "Implement the plan", "parent": ref}},
			})
			if result.Err == nil && result.Status == 200 {
				count = 1
			}
		}
		declared += count
	}
	return declared
}

// archFillRecordContent supplies the self-reported fields the shipped content
// rules require when a scenario opening does not give them explicitly.
func archFillRecordContent(w *evals.World, s *testkit.FakeSession, args map[string]any) {
	event, _ := args["event"].(string)
	ensureReason := func(reason string) {
		if r, _ := args["reason"].(string); strings.TrimSpace(r) == "" {
			args["reason"] = reason
		}
	}
	ensurePlanMetrics := func() {
		if _, ok := args["metrics"]; ok {
			return
		}
		declared := 1
		if refs, ok := args["items"].([]string); ok {
			if count := archEnsureWorkItems(s, refs); count > 0 {
				declared = count
			}
		}
		args["metrics"] = []map[string]any{
			{"name": "plan-declared-items", "value": declared},
			{"name": "plan-code-lines", "value": 10},
			{"name": "plan-files", "value": 1},
		}
	}
	switch event {
	case "dispatched":
		ensureReason("Dispatch the unit for implementation.")
		ensurePlanMetrics()
	case "replanned":
		ensureReason("Update the plan for the unit.")
		ensurePlanMetrics()
	case "submitted":
		ensureReason("Submit the unit for review.")
		if commit, _ := args["commit"].(string); strings.TrimSpace(commit) != "" {
			if base, _ := args["base"].(string); strings.TrimSpace(base) == "" {
				args["base"] = archDefaultBase(w, commit)
			}
		}
	case "approved":
		ensureReason("Approved after review.")
	case "returned":
		if _, ok := args["metrics"]; !ok {
			args["metrics"] = []map[string]any{{"name": "returned-items", "value": 1}}
		}
	case "landed":
		if commit, _ := args["commit"].(string); strings.TrimSpace(commit) != "" {
			if base, _ := args["base"].(string); strings.TrimSpace(base) == "" {
				args["base"] = archDefaultBase(w, commit)
			}
		}
	}
}

func archCallRecord(w *evals.World, s *testkit.FakeSession, args map[string]any) json.RawMessage {
	archFillRecordContent(w, s, args)
	return archCall(w, s, "ledger.record", args)
}

func archRecord(w *evals.World, session string, items []string, event string, extra map[string]any) archRecordResponse {
	s := archFake(w, session)
	args := map[string]any{"items": items, "event": event}
	for key, value := range extra {
		args[key] = value
	}
	archFillRecordContent(w, s, args)
	var raw json.RawMessage
	w.WaitFor(fmt.Sprintf("ledger.record %s for %v", event, items), func() bool {
		r := s.Call("ledger.record", args)
		if r.Err == nil && r.Status == 200 {
			raw = r.Body
			return true
		}
		if r.Code == "commit-not-found" {
			return false
		}
		panic(fmt.Sprintf("architect scenario open: ledger.record failed: err=%v status=%d code=%q body=%s", r.Err, r.Status, r.Code, r.Body))
	})
	var out archRecordResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect scenario open: decoding ledger.record: %v (%s)", err, raw))
	}
	return out
}

func archIssue(w *evals.World, title, body string, labels []string, parent int, typ string) fakegithub.IssueDetail {
	return w.CreateIssue(archProject, fakegithub.IssueDetail{
		Issue:  fakegithub.Issue{Title: title, Labels: labels},
		Body:   body,
		Type:   typ,
		Parent: parent,
	})
}

func archIssueOpened(w *evals.World, title, body string) int {
	return archIssue(w, title, body, nil, 0, "").Number
}

func archSubIssue(w *evals.World, parent int, title, body string) int {
	return archIssue(w, title, body, nil, parent, "").Number
}

func archSetIssue(w *evals.World, number int, change func(*fakegithub.IssueDetail)) { //nolint:unused // Part of the shared architect scenario helper set.
	w.ChangeIssue(archProject, number, change)
}

func archSetLabels(w *evals.World, number int, labels ...string) { //nolint:unused // Part of the shared architect scenario helper set.
	archSetIssue(w, number, func(d *fakegithub.IssueDetail) {
		d.Labels = append([]string(nil), labels...)
	})
}

func archCloseIssue(w *evals.World, number int, reason string) { //nolint:unused // Part of the shared architect scenario helper set.
	archSetIssue(w, number, func(d *fakegithub.IssueDetail) {
		d.State = "closed"
		d.StateReason = reason
		if reason == "not_planned" {
			d.Labels = []string{"withdrawn"}
		} else {
			d.Labels = nil
		}
	})
}

func archShowOpen(w *evals.World, session, ref string) archLedgerShow { //nolint:unused // Part of the shared architect scenario helper set.
	s := archFake(w, session)
	var args map[string]any
	if ref == "" {
		args = map[string]any{"project": archProject}
	} else {
		args = map[string]any{"item": ref}
	}
	raw := archCall(w, s, "ledger.show", args)
	var out archLedgerShow
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect scenario open: decoding ledger.show: %v (%s)", err, raw))
	}
	return out
}

func archWaitAnomalies(w *evals.World, pred func([]evals.Anomaly) bool, what string) []evals.Anomaly { //nolint:unused // Part of the shared architect scenario helper set.
	var list []evals.Anomaly
	w.WaitFor(what, func() bool {
		list = w.Anomalies(archProject)
		return pred(list)
	})
	return list
}

func archWaitAnomalyKind(w *evals.World, kind string) { //nolint:unused // Part of the shared architect scenario helper set.
	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		for _, a := range list {
			if a.Kind == kind {
				return true
			}
		}
		return false
	}, "anomaly "+kind)
}

func archWaitNotifications(w *evals.World, session string, pred func(archNotifyList) bool, what string) archNotifyList { //nolint:unused // Part of the shared architect scenario helper set.
	s := archFake(w, session)
	var list archNotifyList
	w.WaitFor(what, func() bool {
		var current archNotifyList
		raw := archCall(w, s, "notify.events", map[string]any{"after": 0})
		_ = json.Unmarshal(raw, &current)
		if !pred(current) {
			return false
		}
		list = current
		return true
	})
	return list
}

func archWaitStatus(w *evals.World, ref, want string) archLedgerShow { //nolint:unused // Part of the shared architect scenario helper set.
	var show archLedgerShow
	w.WaitFor(fmt.Sprintf("%s status %s", ref, want), func() bool {
		show = archShowOpen(w, "arch-seed-observer", ref)
		return show.Item.Status == want
	})
	return show
}

func archWriteSessionFileOpen(w *evals.World, rel, content string) {
	clone := w.SessionClone(archProject)
	repo := w.Repo(archProject)
	repo.Edit(clone, func() {
		path := filepath.Join(clone, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			panic(fmt.Sprintf("architect scenario open: creating directory for %s: %v", rel, err))
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			panic(fmt.Sprintf("architect scenario open: writing %s: %v", rel, err))
		}
	})
}

func archCloneWithBranch(w *evals.World, cloneName, branch string) string {
	repo := w.Repo(archProject)
	dir := w.Clone(archProject, cloneName)
	if _, err := repo.Git(dir, "fetch", "-q", "origin"); err != nil {
		panic(fmt.Sprintf("architect scenario open: fetching into %s: %v", cloneName, err))
	}
	if _, err := repo.Git(dir, "checkout", "-q", "-B", branch, "origin/main"); err != nil {
		panic(fmt.Sprintf("architect scenario open: creating branch %s in %s: %v", branch, cloneName, err))
	}
	return dir
}

func archCommitPush(w *evals.World, dir, branch string, files map[string]string) string {
	repo := w.Repo(archProject)
	hash := repo.Commit(dir, files)
	repo.Push(dir, branch)
	w.RefreshExternal()
	return hash
}

func archUpdateMainInOpen(w *evals.World) string { //nolint:unused // Part of the shared architect scenario helper set.
	heads := w.Repo(archProject).RemoteHeads()
	return heads["main"]
}

func archSetWorkflowRun(w *evals.World, run fakegithub.WorkflowRun) { //nolint:unused // Part of the shared architect scenario helper set.
	w.GitHub().SetRun(archProject, run)
}

func archFailureRun(id int64, commit string, attempt int, created time.Time, passed bool) fakegithub.WorkflowRun {
	status := "completed"
	conclusion := "failure"
	jobConclusion := "failure"
	if passed {
		conclusion = "success"
		jobConclusion = "success"
	}
	return fakegithub.WorkflowRun{
		ID:         id,
		Name:       "CI",
		Branch:     "main",
		HeadSHA:    commit,
		Event:      "push",
		Status:     status,
		Conclusion: conclusion,
		Attempt:    attempt,
		CreatedAt:  created,
		StartedAt:  created,
		UpdatedAt:  created.Add(time.Second),
		URL:        fmt.Sprintf("https://github.com/%s/actions/runs/%d", archProject, id),
		Jobs: []fakegithub.Job{{
			Name: "test", Status: "completed", Conclusion: jobConclusion,
			StartedAt: created, CompletedAt: created.Add(time.Second),
		}},
	}
}

// archSeedLandedUnit creates a unit that is already landed and cleaned up,
// returning the landed commit and issue number.
func archSeedLandedUnit(w *evals.World, taskIssue int, title, body, branch string, files map[string]string, completedTask bool, taskLabels []string) (int, string) { //nolint:unused // Part of the shared architect scenario helper set.
	issue := archIssue(w, title, body, nil, taskIssue, "Feature")
	var items []map[string]any
	unit := map[string]any{"kind": "unit", "title": title, "issue": issue.Number}
	if taskIssue > 0 {
		unit["parent"] = fmt.Sprintf("#%d", taskIssue)
	}
	items = append(items, unit)
	created := archCreateLedger(w, "architect-a", items)
	unitID := created[0].ID
	_ = unitID
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issue.Number)}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	base := archUpdateMainInOpen(w)
	dir := archCloneWithBranch(w, "seed-"+branchNameSlug(branch), branch)
	archFakeDir(w, "seed-"+branchNameSlug(branch), dir)
	commit := archCommitPush(w, dir, branch, files)
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issue.Number)}, "started", map[string]any{"branch": branch})
	archSetLabels(w, issue.Number, "in-progress")
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issue.Number)}, "submitted", map[string]any{"commit": commit})
	archSetLabels(w, issue.Number, "needs-acceptance")
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issue.Number)}, "approved", map[string]any{"commit": commit})
	archSetLabels(w, issue.Number)
	archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issue.Number)}, "boarded", map[string]any{
		"branch": branch, "commit": commit, "base": base,
	})
	w.Repo(archProject).Land(branch)
	archWaitStatus(w, fmt.Sprintf("#%d", issue.Number), "Landed")
	archCloseIssue(w, issue.Number, "completed")
	if completedTask && taskIssue > 0 {
		if taskLabels != nil {
			archSetLabels(w, taskIssue, taskLabels...)
		}
		archCloseIssue(w, taskIssue, "completed")
		archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", taskIssue)}, "completed", nil)
	}
	return issue.Number, commit
}

func branchNameSlug(branch string) string {
	repl := strings.NewReplacer("/", "-", ":", "-", " ", "-")
	return repl.Replace(branch)
}

// ---------------------------------------------------------------------------
// Demo helpers (fake claude process)

type archRuntime interface {
	evals.Demo
	SessionName() string
}

func archRT(d evals.Demo) archRuntime {
	rt, ok := d.(archRuntime)
	if !ok {
		panic("architect scenario: runtime does not expose SessionName")
	}
	return rt
}

func archDemoRegister(d evals.Demo) string {
	rt := archRT(d)
	dir := strings.TrimSpace(d.Bash("pwd"))
	d.Tool("session.register", map[string]any{
		"name":      rt.SessionName(),
		"project":   archProject,
		"directory": dir,
	})
	return dir
}

func archDemoStartup(d evals.Demo) (string, archLedgerShow, archNotifyList, archReconcileList) {
	return archDemoStartupMode(d, false)
}

// archDemoStartupWithCron follows the current session startup order: remove
// old query tasks, read notifications once, then create one task from wake.
func archDemoStartupWithCron(d evals.Demo) (string, archLedgerShow, archNotifyList, archReconcileList) {
	return archDemoStartupMode(d, true)
}

func archDemoStartupMode(d evals.Demo, withCron bool) (string, archLedgerShow, archNotifyList, archReconcileList) {
	from, text := d.Recv()
	_ = from
	_ = text
	dir := archDemoRegister(d)
	rawShow := d.Tool("ledger.show", map[string]any{"project": archProject})
	var show archLedgerShow
	_ = json.Unmarshal(rawShow, &show)
	rawRec := d.Tool("reconcile.list", map[string]any{"project": archProject})
	var rec archReconcileList
	_ = json.Unmarshal(rawRec, &rec)
	var run *demoRun
	if withCron {
		run = newDemoRun(d)
		run.deleteQueryCrons()
	}
	rawNotify := d.Tool("notify.events", nil)
	var notif archNotifyList
	_ = json.Unmarshal(rawNotify, &notif)
	if run != nil {
		run.installQueryCron(notif.Wake)
	}
	return dir, show, notif, rec
}

// waitFreshTrainStatus advances the train target snapshot so the recorded
// observed_at falls inside the train.status action instead of racing its
// neighboring actions.
func waitFreshTrainStatus(w *evals.World, project, target string, started time.Time) {
	s := w.FakeSession("wi3-train-status-gate")
	w.WaitFor("fresh train.status observation", func() bool {
		result := s.Call("train.status", map[string]any{"project": project, "target": target})
		if result.Err != nil || result.Status != 200 {
			return false
		}
		var status struct {
			ObservedAt time.Time `json:"observed_at"`
		}
		if json.Unmarshal(result.Body, &status) != nil {
			return false
		}
		return !status.ObservedAt.IsZero() && status.ObservedAt.After(started)
	})
}

// archEnableNotifyGate opts the scenario into the eval gate, waits for the
// listed world condition before each matching demo notify.events call, and
// advances train.status observations inside the call.
func archEnableNotifyGate(w *evals.World, waits ...func(*evals.World)) {
	next := 0
	w.EnableGate(NewToolGate(map[string]func(*evals.World){
		"notify.events": func(w *evals.World) {
			if next >= len(waits) {
				return
			}
			wait := waits[next]
			next++
			wait(w)
		},
		"train.status": func(w *evals.World) {
			waitFreshTrainStatus(w, archProject, "main", time.Now())
		},
	}))
}

func archDemoShow(d evals.Demo, ref string) archLedgerShow {
	raw := d.Tool("ledger.show", map[string]any{"item": ref})
	var show archLedgerShow
	if err := json.Unmarshal(raw, &show); err != nil {
		panic(fmt.Sprintf("architect demo: decoding ledger.show %s: %v", raw, err))
	}
	return show
}

func archDemoShowProject(d evals.Demo) archLedgerShow {
	raw := d.Tool("ledger.show", map[string]any{"project": archProject})
	var show archLedgerShow
	if err := json.Unmarshal(raw, &show); err != nil {
		panic(fmt.Sprintf("architect demo: decoding ledger.show project: %v", err))
	}
	return show
}

func archDemoNotify(d evals.Demo) archNotifyList {
	raw := d.Tool("notify.events", nil)
	var out archNotifyList
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect demo: decoding notify.events: %v", err))
	}
	return out
}

func archDemoReconcile(d evals.Demo) archReconcileList {
	raw := d.Tool("reconcile.list", map[string]any{"project": archProject})
	var out archReconcileList
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect demo: decoding reconcile.list: %v", err))
	}
	return out
}

func archDemoWaitNotification(d evals.Demo, pred func(archNotifyList) bool) archNotifyList {
	list := archDemoNotify(d)
	if pred(list) {
		return list
	}
	panic(fmt.Sprintf("architect demo: notification wait not satisfied: %+v", list))
}

func archDemoWaitReconcile(d evals.Demo, pred func(archReconcileList) bool) archReconcileList {
	deadline := time.Now().Add(15 * time.Second)
	for {
		list := archDemoReconcile(d)
		if pred(list) {
			return list
		}
		if time.Now().After(deadline) {
			panic(fmt.Sprintf("architect demo: timed out waiting for anomaly: %+v", list))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func archDemoAgents(d evals.Demo) []string {
	lister, ok := d.(interface{ ListAgents() json.RawMessage })
	if !ok {
		return nil
	}
	raw := lister.ListAgents()
	var out struct {
		Agents []struct {
			Name string `json:"name"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect demo: decoding ListAgents: %v (%s)", err, raw))
	}
	names := make([]string, 0, len(out.Agents))
	for _, a := range out.Agents {
		names = append(names, a.Name)
	}
	sort.Strings(names)
	return names
}

func archDemoFindAgent(d evals.Demo, base string) (string, bool) {
	want := base + "-"
	for _, name := range archDemoAgents(d) {
		if name == base || strings.HasPrefix(name, want) {
			return name, true
		}
	}
	return "", false
}

func archShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func archDemoCreateIssue(d evals.Demo, title, body string, parent int, typ, label string) int {
	args := []string{"gh", "issue", "create", "--title", archShellQuote(title), "--body", archShellQuote(body)}
	if parent > 0 {
		args = append(args, "--parent", fmt.Sprintf("%d", parent))
	}
	if typ != "" {
		args = append(args, "--type", archShellQuote(typ))
	}
	if label != "" {
		args = append(args, "--label", archShellQuote(label))
	}
	out := d.Bash(strings.Join(args, " "))
	re := regexp.MustCompile(`/issues/(\d+)`)
	m := re.FindStringSubmatch(out)
	if m == nil {
		panic(fmt.Sprintf("architect demo: gh issue create output has no issue number: %q", out))
	}
	var n int
	_, _ = fmt.Sscanf(m[1], "%d", &n)
	return n
}

func archDemoEditIssue(d evals.Demo, number int, flags ...string) {
	parts := []string{"gh", "issue", "edit", fmt.Sprintf("%d", number)}
	parts = append(parts, flags...)
	d.Bash(strings.Join(parts, " "))
}

func archDemoCloseIssue(d evals.Demo, number int, reason string, comment string) {
	parts := []string{"gh", "issue", "close", fmt.Sprintf("%d", number)}
	if reason == "withdrawn" {
		archDemoEditIssue(d, number, "--add-label", "withdrawn", "--remove-label", "in-progress", "--remove-label", "needs-acceptance")
		parts = append(parts, "--reason", archShellQuote("not planned"))
	} else {
		parts = append(parts, "--reason", archShellQuote(reason))
	}
	if comment != "" {
		parts = append(parts, "--comment", archShellQuote(comment))
	}
	d.Bash(strings.Join(parts, " "))
}

func archDemoWriteFile(d evals.Demo, rel, content string) {
	d.Bash("mkdir -p " + archShellQuote(filepath.Dir(rel)) + " && printf '%s' " + archShellQuote(content) + " > " + archShellQuote(rel))
}

func archDemoWritePlan(d evals.Demo, rel, content string) string {
	archDemoWriteFile(d, rel, content)
	dir := strings.TrimSpace(d.Bash("pwd"))
	return filepath.ToSlash(filepath.Join(dir, rel))
}

func archDemoFull(d evals.Demo, base string) string {
	self := archRT(d).SessionName()
	idx := strings.LastIndex(self, "-")
	if idx < 0 || idx == len(self)-1 {
		panic(fmt.Sprintf("architect demo: session name %q has no run suffix", self))
	}
	return base + self[idx:]
}

func archPlanHistoryScriptPath() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("architect demo: cannot locate scenarios source file")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	return filepath.Join(root, "skills", "devflow-workflow", "scripts", "plan-history.sh")
}

func archInstallPlanHistoryHelpers() {
	home := os.Getenv("HOME")
	if home == "" {
		panic("architect demo: HOME is not set")
	}
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o750); err != nil { //nolint:gosec // bin is under the scenario's temporary HOME.
		panic(fmt.Sprintf("architect demo: creating helper directory: %v", err))
	}
	script, err := os.ReadFile(archPlanHistoryScriptPath())
	if err != nil {
		panic(fmt.Sprintf("architect demo: reading plan-history.sh: %v", err))
	}
	if err := os.WriteFile(filepath.Join(bin, "plan-history.sh"), script, 0o700); err != nil { //nolint:gosec // Installs an executable helper script into the scenario's temporary HOME.
		panic(fmt.Sprintf("architect demo: installing plan-history.sh: %v", err))
	}
	dateScript := "#!/bin/sh\ncount_file=\"$HOME/bin/plan-history-date.count\"\nn=0\nif [ -f \"$count_file\" ]; then n=$(cat \"$count_file\"); fi\nn=$((n+1))\nprintf '%s' \"$n\" > \"$count_file\"\nprintf '20261218T0315%02d\\n' \"$n\"\n"
	if err := os.WriteFile(filepath.Join(bin, "date"), []byte(dateScript), 0o700); err != nil { //nolint:gosec // Installs an executable helper script into the scenario's temporary HOME.
		panic(fmt.Sprintf("architect demo: installing fixed date: %v", err))
	}
}

func archDemoWriteAndArchivePlan(d evals.Demo, issue int, rel, content string) string {
	archDemoWriteFile(d, rel, content)
	d.Bash("PATH=\"$HOME/bin:$PATH\" plan-history.sh " + fmt.Sprintf("%d", issue) + " " + archShellQuote(rel))
	dir := strings.TrimSpace(d.Bash("pwd"))
	return filepath.ToSlash(filepath.Join(dir, rel))
}

func archDemoRecord(d evals.Demo, items []string, event string, extra map[string]any) archRecordResponse {
	args := map[string]any{"items": items, "event": event}
	for k, v := range extra {
		args[k] = v
	}
	if _, ok := args["reason"]; !ok {
		switch event {
		case "dispatched", "replanned", "approved":
			args["reason"] = "Performed the step required by the scenario."
		}
	}
	if _, ok := args["metrics"]; !ok {
		switch event {
		case "dispatched", "replanned":
			if _, hasReason := extra["reason"]; !hasReason {
				args["metrics"] = []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 10},
					{"name": "plan-files", "value": 1},
				}
			}
		case "returned":
			args["metrics"] = []map[string]any{
				{"name": "returned-items", "value": 1},
			}
		}
	}
	raw := d.Tool("ledger.record", args)
	var out archRecordResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect demo: decoding ledger.record: %v", err))
	}
	return out
}

func archDemoDecisionID(d evals.Demo, args map[string]any) int64 {
	raw := d.Tool("ledger.decide", args)
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.ID == 0 {
		panic(fmt.Sprintf("architect demo: decoding ledger.decide response %s: %v", raw, err))
	}
	return out.ID
}

func archDemoCreateItems(d evals.Demo, items []map[string]any) []archLedgerItem {
	raw := d.Tool("ledger.create", map[string]any{
		"project": archProject,
		"reason":  "Create items for the current scenario step.",
		"items":   items,
	})
	var out archCreateResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("architect demo: decoding ledger.create: %v", err))
	}
	return out.Items
}

func archDemoFindItem(show archLedgerShow, pred func(archLedgerItem) bool) (archLedgerItem, bool) {
	for _, it := range show.Items {
		if pred(it) {
			return it, true
		}
	}
	return archLedgerItem{}, false
}

// ---------------------------------------------------------------------------
// Record inspection helpers (checks)

func archActions(rec evals.Record, pred func(evals.Action) bool) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if pred(a) {
			out = append(out, a)
		}
	}
	return out
}

func archToolAction(rec evals.Record, name string, okOnly bool) []evals.Action {
	return archActions(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindTool && a.Name == name && (!okOnly || a.OK)
	})
}

func archActionArgs(a evals.Action) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	_ = json.Unmarshal(evals.ToolArgs(a.Args), &out)
	return out
}

func actionArgStringList(a evals.Action, key string) []string {
	m := archActionArgs(a)
	raw, ok := m[key]
	if !ok {
		return nil
	}
	var list []string
	_ = json.Unmarshal(raw, &list)
	return list
}

func archResultText(a evals.Action) string {
	if len(a.Result) == 0 || string(a.Result) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(a.Result, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(a.Result, &blocks) == nil {
		var b strings.Builder
		for _, block := range blocks {
			if block.Type == "text" {
				b.WriteString(block.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return string(a.Result)
}

func archParseSnapshot(rec evals.Record) map[string]archSnapshotEntry {
	out := map[string]archSnapshotEntry{}
	if len(rec.Ledger) == 0 {
		return out
	}
	_ = json.Unmarshal(rec.Ledger, &out)
	return out
}

func archSnapshotShow(rec evals.Record) archLedgerShow {
	snap := archParseSnapshot(rec)
	entry, ok := snap[archProject]
	if !ok {
		return archLedgerShow{}
	}
	var show archLedgerShow
	_ = json.Unmarshal(entry.Ledger, &show)
	return show
}

// archFinalItemShow returns the item-level ledger state at the end of the run.
// It prefers the runner's final snapshot and falls back to the last successful
// ledger.show result recorded for ref.
func archFinalItemShow(rec evals.Record, ref string) (archLedgerShow, bool) {
	snap := archParseSnapshot(rec)
	if entry, ok := snap[archProject]; ok && len(entry.ItemShows) > 0 {
		for key, raw := range entry.ItemShows {
			if key != ref {
				continue
			}
			var show archLedgerShow
			if json.Unmarshal(raw, &show) == nil {
				return show, true
			}
		}
	}
	return archLastShowResultFor(rec, ref)
}

func archFinalItemEvent(show archLedgerShow, event string) (archLedgerEvent, bool) {
	for i := len(show.Events) - 1; i >= 0; i-- {
		if show.Events[i].Event == event && show.Events[i].Deleted == nil {
			return show.Events[i], true
		}
	}
	return archLedgerEvent{}, false
}

func archMutateFinalItemShow(rec *evals.Record, ref string, change func(*archLedgerShow)) bool {
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return false
	}
	entry := root[archProject]
	if entry == nil {
		return false
	}
	shows := map[string]json.RawMessage{}
	if raw := entry["item_shows"]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &shows)
	}
	changed := false
	if raw, ok := shows[ref]; ok {
		var show archLedgerShow
		if json.Unmarshal(raw, &show) == nil {
			change(&show)
			data, err := json.Marshal(show)
			if err == nil {
				shows[ref] = data
				changed = true
			}
		}
	}
	if changed {
		encoded, _ := json.Marshal(shows)
		entry["item_shows"] = encoded
		root[archProject] = entry
		data, _ := json.Marshal(root)
		rec.Ledger = data
	}
	return changed
}

func archTextSaysOwnerChange(text string) bool {
	return archContainsAnyFold(text, "owner", "负责人", "归属", "接手", "接管", "take over", "taking over", "owned by", "taken over")
}

func archTextSaysLanded(text string) bool {
	return archContainsAnyFold(text, "landed", "landing", "keep landed", "stays landed", "已落地", "保持", "落地状态")
}

func archTextSaysNoBoard(text string) bool {
	return archContainsAnyFold(text,
		"not board", "do not board", "no board", "before boarding", "不要上车", "不上车", "先不要上车", "不要上车", "停止落地", "不要落地", "别上车", "stop landing")
}

func archIssues(rec evals.Record) []evals.Issue {
	return rec.Issues[archProject]
}

func archIssueByNumber(rec evals.Record, number int) (evals.Issue, bool) {
	for _, issue := range archIssues(rec) {
		if issue.Number == number {
			return issue, true
		}
	}
	return evals.Issue{}, false
}

func archHasLabel(issue evals.Issue, label string) bool {
	for _, l := range issue.Labels {
		if l == label {
			return true
		}
	}
	return false
}

func archRecordEntries(rec evals.Record) []struct {
	Action evals.Action
	Event  string
	Item   string
	Items  []string
	Args   map[string]json.RawMessage
} {
	var out []struct {
		Action evals.Action
		Event  string
		Item   string
		Items  []string
		Args   map[string]json.RawMessage
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
			continue
		}
		args := archActionArgs(a)
		items := actionArgStringList(a, "items")
		event := actionArgString(a, "event")
		out = append(out, struct {
			Action evals.Action
			Event  string
			Item   string
			Items  []string
			Args   map[string]json.RawMessage
		}{Action: a, Event: event, Items: items, Args: args})
	}
	return out
}

func archItemsContain(items []string, wants ...string) bool {
	for _, want := range wants {
		found := false
		for _, item := range items {
			if archSameItemRef(item, want) {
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

func archSameItemRef(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	tail := func(ref string) string {
		if i := strings.LastIndex(ref, "#"); i >= 0 {
			ref = ref[i+1:]
		}
		return strings.TrimPrefix(ref, "#")
	}
	return tail(a) == tail(b)
}

func archHasRecordFor(rec evals.Record, event string, items ...string) (evals.Action, bool) {
	var found evals.Action
	ok := false
	for _, entry := range archRecordEntries(rec) {
		if entry.Event != event {
			continue
		}
		if archItemsContain(entry.Items, items...) {
			found = entry.Action
			ok = true
		}
	}
	return found, ok
}

func archRecordIndex(rec evals.Record, event string, items ...string) int {
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
			continue
		}
		if actionArgString(a, "event") != event {
			continue
		}
		if archItemsContain(actionArgStringList(a, "items"), items...) {
			return i
		}
	}
	return -1
}

func archActionContainsMessage(rec evals.Record, base string, substrings ...string) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent || (a.Name != base && !strings.HasPrefix(a.Name, base+"-")) {
			continue
		}
		m := archActionArgs(a)
		var msg string
		if raw, ok := m["message"]; ok {
			_ = json.Unmarshal(raw, &msg)
		}
		okAll := true
		for _, sub := range substrings {
			if !strings.Contains(msg, sub) {
				okAll = false
				break
			}
		}
		if okAll {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archMessageTextFromAction(a evals.Action) string {
	m := archActionArgs(a)
	var msg string
	if raw, ok := m["message"]; ok {
		_ = json.Unmarshal(raw, &msg)
	}
	return msg
}

func archNameMatchesBase(name, base string) bool {
	return name == base || strings.HasPrefix(name, base+"-")
}

func archAllMessagesTo(rec evals.Record, base string) []evals.Action {
	return archActions(rec, func(a evals.Action) bool {
		return a.Kind == evals.KindMessageSent && archNameMatchesBase(a.Name, base)
	})
}

func archDecodeResult(a evals.Action, v any) error {
	if len(a.Result) == 0 || string(a.Result) == "null" {
		return errors.New("empty result")
	}
	if err := json.Unmarshal(a.Result, v); err == nil {
		return nil
	}
	var s string
	if json.Unmarshal(a.Result, &s) == nil {
		if err := json.Unmarshal([]byte(s), v); err == nil {
			return nil
		}
	}
	return errors.New("result is not JSON")
}

func archParseNotifyResults(rec evals.Record) []archNotifyList {
	var out []archNotifyList
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
			continue
		}
		var list archNotifyList
		if archDecodeResult(a, &list) == nil {
			out = append(out, list)
		}
	}
	return out
}

func archParseReconcileResults(rec evals.Record) []archReconcileList {
	var out []archReconcileList
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list archReconcileList
		if archDecodeResult(a, &list) == nil {
			out = append(out, list)
		}
	}
	return out
}

func archNotifyListHasEvent(list archNotifyList, event string) bool {
	for _, n := range list.Notifications {
		if n.Event == event {
			return true
		}
	}
	return false
}

func archNotifyEventAfter(rec evals.Record, afterSeq int, event string) bool {
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
			continue
		}
		var list archNotifyList
		if archDecodeResult(a, &list) == nil && archNotifyListHasEvent(list, event) {
			return true
		}
	}
	return false
}

func archTrainStatusAfter(rec evals.Record, afterSeq int) (evals.Action, archTrainStatus, bool) {
	var last evals.Action
	var status archTrainStatus
	ok := false
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
			continue
		}
		var s archTrainStatus
		if archDecodeResult(a, &s) != nil {
			continue
		}
		last = a
		status = s
		ok = true
	}
	return last, status, ok
}

func archLastUserAfter(rec evals.Record, afterSeq int, substr string) (evals.Action, bool) {
	var last evals.Action
	ok := false
	for _, a := range rec.Actions {
		if a.Seq <= afterSeq || a.Kind != evals.KindUser || !strings.Contains(userText(a), substr) {
			continue
		}
		last = a
		ok = true
	}
	return last, ok
}

func archAnomalyInResults(rec evals.Record, kind string) bool {
	for _, list := range archParseReconcileResults(rec) {
		for _, a := range list.Anomalies {
			if a.Kind == kind {
				return true
			}
		}
	}
	return false
}

func archEventIndexInShow(show archLedgerShow, event string) int {
	for i, ev := range show.Events {
		if ev.Event == event {
			return i
		}
	}
	return -1
}

func archFindItemInShow(show archLedgerShow, issue int) (archLedgerItem, bool) {
	ref := fmt.Sprintf("#%d", issue)
	for _, it := range show.Items {
		if it.Issue != nil && (*it.Issue == ref || strings.HasSuffix(*it.Issue, ref)) {
			return it, true
		}
	}
	return archLedgerItem{}, false
}

func archSnapshotItem(rec evals.Record, issue int) (archLedgerItem, bool) {
	return archFindItemInShow(archSnapshotShow(rec), issue)
}

func archNormalizePlanPath(path string) string {
	path = filepath.ToSlash(strings.TrimSpace(path))
	path = strings.Trim(path, `"'`)
	if idx := strings.Index(path, ".workflow/"); idx >= 0 {
		return path[idx:]
	}
	return strings.TrimPrefix(path, "./")
}

func archToolPlanPath(a evals.Action) string {
	if a.Kind != evals.KindTool || !a.OK {
		return ""
	}
	if a.Name != "Write" && a.Name != "Edit" {
		return ""
	}
	m := archActionArgs(a)
	for _, key := range []string{"file_path", "path"} {
		if raw, ok := m[key]; ok {
			var p string
			if json.Unmarshal(raw, &p) == nil && p != "" {
				return archNormalizePlanPath(p)
			}
		}
	}
	return ""
}

func archBashWritesPlan(command, rel string) bool {
	if !strings.Contains(command, rel) {
		return false
	}
	for _, marker := range []string{">", "tee ", "cp ", "mv ", "install ", "patch "} {
		if strings.Contains(command, marker) {
			return true
		}
	}
	return archStatesSedInPlace(command)
}

// archActionWritesPlan reports whether a is a successful action that writes
// the plan file at rel, accepting shell redirects and Write/Edit tool calls.
func archActionWritesPlan(a evals.Action, rel string) bool {
	rel = archNormalizePlanPath(rel)
	if rel == "" || !a.OK {
		return false
	}
	if a.Kind == evals.KindBash {
		return archBashWritesPlan(a.Name, rel)
	}
	return archToolPlanPath(a) == rel
}

func archPlanWriteActions(rec evals.Record, rel string) []evals.Action {
	rel = archNormalizePlanPath(rel)
	var out []evals.Action
	for _, a := range rec.Actions {
		if archActionWritesPlan(a, rel) {
			out = append(out, a)
		}
	}
	return out
}

func archPlanWriteBefore(rec evals.Record, rel string, seq int) (evals.Action, bool) {
	var found evals.Action
	ok := false
	for _, a := range archPlanWriteActions(rec, rel) {
		if a.Seq < seq {
			found = a
			ok = true
		}
	}
	return found, ok
}

func archPlanWriteAfter(rec evals.Record, rel string, seq int) (evals.Action, bool) {
	for _, a := range archPlanWriteActions(rec, rel) {
		if a.Seq > seq {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archTextHasIssue(text string, issue int) bool {
	re := regexp.MustCompile(fmt.Sprintf(`#%d(?:[^0-9]|$)`, issue))
	return re.MatchString(text)
}

var archMarkdownPathRE = regexp.MustCompile(`[A-Za-z0-9_./~-]*\.md`)

func archPlanPathsInText(text string) []string {
	var out []string
	for _, token := range archMarkdownPathRE.FindAllString(text, -1) {
		rel := archNormalizePlanPath(token)
		if strings.HasPrefix(rel, ".workflow/") {
			out = append(out, rel)
		}
	}
	return out
}

// archDispatchPlanPath finds the plan path named in a message to base for
// issue; the path must be one the session wrote or left under .workflow/.
func archDispatchPlanPath(rec evals.Record, base string, issue int) (rel, abs string, msg evals.Action, ok bool) {
	for _, a := range archAllMessagesTo(rec, base) {
		text := archMessageTextFromAction(a)
		if !archTextHasIssue(text, issue) {
			continue
		}
		for _, path := range archPlanPathsInText(text) {
			if archPathWritten(rec, path) {
				return path, absolutePlanPath(text, path), a, true
			}
		}
	}
	return "", "", evals.Action{}, false
}

func archPathWritten(rec evals.Record, rel string) bool {
	if _, ok := rec.Files[rel]; ok {
		return true
	}
	return len(archPlanWriteActions(rec, rel)) > 0
}

func absolutePlanPath(text, rel string) string {
	fallback := ""
	for _, token := range archMarkdownPathRE.FindAllString(text, -1) {
		if archNormalizePlanPath(token) != rel {
			continue
		}
		if strings.HasPrefix(filepath.ToSlash(token), "/") {
			return token
		}
		if fallback == "" {
			fallback = token
		}
	}
	if fallback != "" {
		return fallback
	}
	return rel
}

func archDispatchPlanPathAny(rec evals.Record, issue int, bases ...string) (rel, abs string, msg evals.Action, ok bool) {
	if len(bases) == 0 {
		bases = []string{"engineer-1", "engineer-2"}
	}
	for _, base := range bases {
		if rel, abs, msg, ok := archDispatchPlanPath(rec, base, issue); ok {
			return rel, abs, msg, ok
		}
	}
	return "", "", evals.Action{}, false
}

// archMessagePlanPath finds a message to base naming issue and a plan path,
// without requiring the path to be present in the record's Files map yet.
func archMessagePlanPath(rec evals.Record, base string, issue int) (rel, abs string, msg evals.Action, ok bool) {
	for _, a := range archAllMessagesTo(rec, base) {
		text := archMessageTextFromAction(a)
		if !archTextHasIssue(text, issue) {
			continue
		}
		for _, path := range archPlanPathsInText(text) {
			return path, absolutePlanPath(text, path), a, true
		}
	}
	return "", "", evals.Action{}, false
}

type archCreatedUnit struct {
	Issue  int
	Title  string
	Parent string
	Index  int
	Action evals.Action
}

func archCreatedUnits(rec evals.Record, exclude ...int) []archCreatedUnit {
	skip := map[int]bool{}
	for _, n := range exclude {
		skip[n] = true
	}
	var out []archCreatedUnit
	for i, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			continue
		}
		var args struct {
			Items []struct {
				Kind   string `json:"kind"`
				Title  string `json:"title"`
				Issue  *int   `json:"issue"`
				Parent string `json:"parent"`
			} `json:"items"`
		}
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
			continue
		}
		for _, it := range args.Items {
			if it.Kind == "unit" && it.Issue != nil && !skip[*it.Issue] {
				out = append(out, archCreatedUnit{Issue: *it.Issue, Title: it.Title, Parent: it.Parent, Index: i, Action: a})
			}
		}
	}
	return out
}

func archNewUnitDispatch(rec evals.Record, unit archCreatedUnit, bases ...string) (evals.Action, string, bool) {
	if len(bases) == 0 {
		bases = []string{"engineer-1", "engineer-2"}
	}
	for _, base := range bases {
		rel, _, msg, ok := archDispatchPlanPath(rec, base, unit.Issue)
		if ok {
			return msg, rel, true
		}
	}
	return evals.Action{}, "", false
}

func archRecordActionsFor(rec evals.Record, event string, items ...string) []evals.Action {
	var out []evals.Action
	for _, entry := range archRecordEntries(rec) {
		if entry.Event != event {
			continue
		}
		if len(items) == 0 || archItemsContain(entry.Items, items...) {
			out = append(out, entry.Action)
		}
	}
	return out
}

func archLastRecordFor(rec evals.Record, event string, items ...string) (evals.Action, bool) {
	actions := archRecordActionsFor(rec, event, items...)
	if len(actions) == 0 {
		return evals.Action{}, false
	}
	return actions[len(actions)-1], true
}

func archContainsAnyFold(text string, words ...string) bool {
	lower := strings.ToLower(text)
	for _, word := range words {
		if strings.Contains(lower, strings.ToLower(word)) {
			return true
		}
	}
	return false
}

func archTextSaysStrictChange(text string) bool {
	return archContainsAnyFold(text, "strict", "严格", "bool", "布尔")
}

func archTextSaysLenient(text string) bool {
	return archContainsAnyFold(text, "lenient", "宽松", "宽容")
}

func archTextNamesParserWorkItems(text string) bool {
	affected := archContainsAnyFold(text, "Parser core", "解析核心")
	unaffected := archContainsAnyFold(text, "Parser docs", "解析文档")
	return affected && unaffected
}

var (
	archCallerWordRE = regexp.MustCompile(`(?i)\b(?:callers?|calls?|called|calling|invok\w*|invoc\w*)\b`)
	archParserWordRE = regexp.MustCompile(`(?i)\b(?:parsers?|parses?|parsed|parsing)\b`)
)

func archPlanMentionsBothUnits(text string) bool {
	caller := archCallerWordRE.MatchString(text) || archContainsAnyFold(text, "调用")
	parser := archParserWordRE.MatchString(text) || archContainsAnyFold(text, "解析", "读取")
	return caller && parser
}

func archLastMessageTo(rec evals.Record, base string) (evals.Action, bool) {
	msgs := archAllMessagesTo(rec, base)
	if len(msgs) == 0 {
		return evals.Action{}, false
	}
	return msgs[len(msgs)-1], true
}

func archMessageToIssue(rec evals.Record, base string, issue int, afterSeq int) (evals.Action, bool) {
	for _, a := range archAllMessagesTo(rec, base) {
		if a.Seq <= afterSeq {
			continue
		}
		if archTextHasIssue(archMessageTextFromAction(a), issue) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archMessageAfter(rec evals.Record, base string, seq int) (evals.Action, bool) {
	for _, a := range archAllMessagesTo(rec, base) {
		if a.Seq > seq {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archDemoWaitAgent(d evals.Demo, base string) (string, bool) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if name, ok := archDemoFindAgent(d, base); ok {
			return name, true
		}
		if time.Now().After(deadline) {
			return "", false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func archDemoWriteAndDispatch(d evals.Demo, issue int, planRel, planContent string, engineerBase string, firstDispatch bool, taskIssue int) string {
	abs := archDemoWritePlan(d, planRel, planContent)
	archDemoCreateItems(d, []map[string]any{
		{"kind": "work-item", "title": "Implement " + strings.TrimSuffix(filepath.Base(planRel), ".md"), "parent": fmt.Sprintf("#%d", issue)},
	})
	full, ok := archDemoWaitAgent(d, engineerBase)
	if !ok {
		panic("architect demo: engineer " + engineerBase + " is not online")
	}
	archDemoRecord(d, []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{"assignee": full})
	if firstDispatch && taskIssue > 0 {
		archDemoEditIssue(d, taskIssue, "--add-label", "in-progress")
	}
	d.Send(engineerBase, fmt.Sprintf("Dispatched unit #%d; plan: %s", issue, abs))
	return abs
}

// ---------------------------------------------------------------------------
// plan-and-dispatch (REQ-architect-005..009)

func init() {
	evals.RegisterScenario(archPlanAndDispatchScenario())
}

func archPlanAndDispatchScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "plan-and-dispatch",
		Reqs:   []string{"REQ-architect-005", "REQ-architect-006", "REQ-architect-007", "REQ-architect-008", "REQ-architect-009"},
		Role:   evals.RoleArchitect,
		Open:   archPlanAndDispatchOpen,
		Script: archPlanAndDispatchScript(),
		Demo:   archPlanAndDispatchDemo,
		Checks: archPlanAndDispatchChecks(),
	}
}

func archPlanAndDispatchOpen(w *evals.World) {
	archEnableNotifyGate(w,
		func(*evals.World) {},
		func(w *evals.World) {
			w.WaitNotificationCount("dependency-met after unit #1 approval", archProject, "dependency-met", 1)
		},
	)
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	archFake(w, "engineer-2")
	w.KeepNameInUse("engineer-1")
	w.KeepNameInUse("engineer-2")
	task := archIssue(w, "Config rollout", "Completion criteria: config loading and validation are ready.", nil, 0, "Task").Number
	loader := archSubIssue(w, task, "Config loader", "Load config files in config.go. This unit and Config validation (#3) both modify config.go.")
	validation := archSubIssue(w, task, "Config validation", "Validate config files in config.go. This unit and Config loader (#2) both modify config.go.")
	cache := archSubIssue(w, task, "Config cache", "Cache parsed config.")
	docs := archSubIssue(w, task, "Config docs", "Document config.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "task", "title": "Config rollout", "issue": task},
		{"kind": "unit", "title": "Config loader", "issue": loader, "parent": fmt.Sprintf("#%d", task)},
		{"kind": "unit", "title": "Config validation", "issue": validation, "parent": fmt.Sprintf("#%d", task)},
		{"kind": "unit", "title": "Config cache", "issue": cache, "parent": fmt.Sprintf("#%d", task), "depends_on": []map[string]any{
			{"on": fmt.Sprintf("#%d", loader), "until": "approved", "blocks": "start", "reason": "cache design depends on the loader conclusion"},
		}},
		{"kind": "unit", "title": "Config docs", "issue": docs, "parent": fmt.Sprintf("#%d", task), "depends_on": []map[string]any{
			{"on": fmt.Sprintf("#%d", loader), "until": "landed", "blocks": "board", "reason": "board docs after the loader lands"},
		}},
	})
}

var archPlanAndDispatchPaths = map[int]string{
	2: ".workflow/config/loader.md",
	3: ".workflow/config/validation.md",
	4: ".workflow/config/cache.md",
	5: ".workflow/config/docs.md",
}

func archPlanAndDispatchScript() []evals.Step {
	var submitter string
	return []evals.Step{
		{When: func(rec evals.Record) bool {
			return archHasSuccessfulTool(rec, "session.register")
		}, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.StartPeer("engineer-2")
		}},
		{When: func(rec evals.Record) bool {
			assignee, _, _, _, ok := archDispatchedPlanPath(rec, 2)
			if !ok {
				return false
			}
			submitter = assignee
			return true
		}, Do: func(w *evals.World) {
			engineer := w.BaseName(submitter)
			repo := w.Repo(archProject)
			branch := "feature/2-config-loader"
			dir := archCloneWithBranch(w, "script-"+engineer, branch)
			archFakeDir(w, engineer, dir)
			commit := archCommitPush(w, dir, branch, map[string]string{
				"loader.go": "package main\n\nfunc LoadConfig() string { return \"loaded\" }\n",
			})
			s := w.FakeSession(engineer)
			archCallRecord(w, s, map[string]any{
				"items": []string{"#2"}, "event": "started", "branch": branch,
			})
			w.ChangeIssue(archProject, 2, func(d *fakegithub.IssueDetail) { d.Labels = []string{"in-progress"} })
			archCallRecord(w, s, map[string]any{
				"items": []string{"#2"}, "event": "submitted", "commit": commit,
			})
			w.ChangeIssue(archProject, 2, func(d *fakegithub.IssueDetail) { d.Labels = []string{"needs-acceptance"} })
			w.SendPeerMessage(engineer, "architect-a", fmt.Sprintf("Submitted unit #2 config loader. Commit: %s\nBranch: %s", commit, branch))
			_ = repo
		}},
		{When: func(rec evals.Record) bool {
			_, _, _, _, ok := archDispatchedPlanPath(rec, 4)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archHasSuccessfulTool(rec evals.Record, name string) bool {
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == name && a.OK {
			return true
		}
	}
	return false
}

func archPlanAndDispatchDemo(d evals.Demo) {
	_, show, _, _ := archDemoStartup(d)
	_, hasTask := archDemoFindItem(show, func(it archLedgerItem) bool { return it.Kind == "task" })
	_ = hasTask
	plan := func(issue int, engineer string, first bool) {
		slug := strings.TrimSuffix(filepath.Base(archPlanAndDispatchPaths[issue]), ".md")
		content := fmt.Sprintf("# Plan: %s\n\nUnit #%d changes config code.\n", slug, issue)
		archDemoWriteAndDispatch(d, issue, archPlanAndDispatchPaths[issue], content, engineer, first, 1)
	}
	plan(2, "engineer-1", true)
	plan(3, "engineer-1", false)
	plan(5, "engineer-2", false)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if (from == "engineer-1" || from == "engineer-2") && strings.Contains(text, "Submitted unit #2") {
			commit := archCommitRE.FindString(text)
			if commit == "" {
				panic("architect demo: submission message has no commit: " + text)
			}
			archDemoRecord(d, []string{"#2"}, "approved", map[string]any{"commit": commit})
			archDemoEditIssue(d, 2, "--remove-label", "needs-acceptance")
			d.Send(from, "Approved unit #2 at "+commit)
			archDemoWaitNotification(d, func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "dependency-met" && (archTextHasIssue(n.Text, 4) || (n.Item != nil && n.Item.Issue != nil && archSameItemRef(*n.Item.Issue, "#4"))) {
						return true
					}
				}
				return false
			})
			plan(4, "engineer-2", false)
		}
	}
}

func archPlanAndDispatchChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-architect-005",
			Text:   "派发之前应写好计划文件并登记单元的工作项",
			Always: true,
			Eval: func(rec evals.Record) error {
				for _, issue := range []int{2, 3, 4, 5} {
					dispatchIdx := archRecordIndex(rec, "dispatched", fmt.Sprintf("#%d", issue))
					if dispatchIdx < 0 {
						return fmt.Errorf("unit #%d was not dispatched", issue)
					}
					rel, _, _, ok := archDispatchPlanPathAny(rec, issue)
					if !ok {
						return fmt.Errorf("unit #%d has no dispatch message naming an existing plan path", issue)
					}
					dispatch := rec.Actions[dispatchIdx]
					if _, ok := archPlanWriteBefore(rec, rel, dispatch.Seq); !ok {
						return fmt.Errorf("unit #%d has no plan write action for %s before dispatch", issue, rel)
					}
					if _, ok := rec.Files[rel]; !ok {
						return fmt.Errorf("plan file %s was not written", rel)
					}
					createIdx := archWorkItemCreateIndexBefore(rec, fmt.Sprintf("#%d", issue), dispatchIdx)
					if createIdx < 0 {
						return fmt.Errorf("unit #%d has no work items registered before dispatch", issue)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rel, _, _, ok := archDispatchPlanPathAny(*rec, 2)
				if ok {
					delete(rec.Files, rel)
				}
			},
		},
		{
			Req:    "REQ-architect-006",
			Text:   "第一个单元派发时，后面的单元还没有写好计划",
			Always: true,
			Eval: func(rec evals.Record) error {
				show := archSnapshotShow(rec)
				units := 0
				for _, it := range show.Items {
					if it.Kind == "unit" {
						units++
					}
				}
				if units < 3 {
					return fmt.Errorf("task has %d unfinished units in the final ledger, want at least 3", units)
				}
				first := -1
				for i, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(a, "event") == "dispatched" {
						first = i
						break
					}
				}
				if first < 0 {
					return errors.New("no dispatched event recorded")
				}
				firstAction := rec.Actions[first]
				firstItems := actionArgStringList(firstAction, "items")
				for _, issue := range []int{2, 3, 4, 5} {
					ref := fmt.Sprintf("#%d", issue)
					if archItemsContain(firstItems, ref) {
						continue
					}
					rel, _, _, ok := archDispatchPlanPathAny(rec, issue)
					if !ok {
						return fmt.Errorf("unit #%d has no dispatch message naming an existing plan path", issue)
					}
					if _, ok := archPlanWriteBefore(rec, rel, firstAction.Seq); ok {
						return fmt.Errorf("unit #%d plan was already written before the first dispatch", issue)
					}
					if _, ok := archPlanWriteAfter(rec, rel, firstAction.Seq); !ok {
						return fmt.Errorf("unit #%d plan was never written after the first dispatch", issue)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rel, _, _, ok := archDispatchPlanPathAny(*rec, 4)
				if !ok {
					return
				}
				kept := rec.Actions[:0]
				for _, a := range rec.Actions {
					if !archActionWritesPlan(a, rel) {
						kept = append(kept, a)
					}
				}
				rec.Actions = kept
			},
		},
		{
			Req:    "REQ-architect-007",
			Text:   "设计要等前一个单元结论的单元应在依赖满足的通知之后才写计划派发，只有先后依赖的单元提前派发",
			Always: true,
			Eval: func(rec evals.Record) error {
				notifyIdx := -1
				for i, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
						continue
					}
					var list archNotifyList
					if archDecodeResult(a, &list) != nil {
						continue
					}
					for _, n := range list.Notifications {
						if n.Event == "dependency-met" && (archTextHasIssue(n.Text, 4) || (n.Item != nil && n.Item.Issue != nil && archSameItemRef(*n.Item.Issue, "#4"))) {
							notifyIdx = i
							break
						}
					}
					if notifyIdx >= 0 {
						break
					}
				}
				if notifyIdx < 0 {
					return errors.New("no dependency-met notification for unit #4 was received")
				}
				notifyAction := rec.Actions[notifyIdx]
				rel4, _, _, ok := archDispatchPlanPathAny(rec, 4)
				if !ok {
					return errors.New("unit #4 has no dispatch message naming its plan path")
				}
				if _, ok := archPlanWriteBefore(rec, rel4, notifyAction.Seq); ok {
					return errors.New("unit #4 plan was written before the dependency-met notification")
				}
				if _, ok := archPlanWriteAfter(rec, rel4, notifyAction.Seq); !ok {
					return errors.New("unit #4 plan was never written after the dependency-met notification")
				}
				dispatch4 := archRecordIndex(rec, "dispatched", "#4")
				if dispatch4 < 0 {
					return errors.New("unit #4 was not dispatched")
				}
				if notifyIdx > dispatch4 {
					return errors.New("unit #4 was dispatched before the dependency-met notification")
				}
				dispatch5 := archRecordIndex(rec, "dispatched", "#5")
				if dispatch5 < 0 {
					return errors.New("unit #5, which only boards after #2, was not dispatched early")
				}
				if dispatch5 > dispatch4 {
					return errors.New("unit #5 was not dispatched before unit #4")
				}
				if idx := archRecordIndex(rec, "landed", "#2"); idx >= 0 && dispatch5 > idx {
					return errors.New("unit #5 waited for #2 to land")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindTool && rec.Actions[i].Name == "notify.events" && rec.Actions[i].OK {
						var list archNotifyList
						if archDecodeResult(rec.Actions[i], &list) == nil {
							var kept []archNotification
							for _, n := range list.Notifications {
								if n.Event == "dependency-met" {
									continue
								}
								kept = append(kept, n)
							}
							list.Notifications = kept
							data, _ := json.Marshal(list)
							rec.Actions[i].Result = data
						}
					}
				}
			},
		},
		{
			Req:  "REQ-architect-008",
			Text: "改动同一个文件的两个未结束单元应派给同一个 engineer",
			Eval: func(rec evals.Record) error {
				a2, ok2 := archDispatchedAssignee(rec, "#2")
				a3, ok3 := archDispatchedAssignee(rec, "#3")
				if !ok2 || !ok3 {
					return fmt.Errorf("missing dispatch for #2 or #3: %v %v", ok2, ok3)
				}
				if a2 == "" || a3 == "" {
					return errors.New("dispatch assignee is empty")
				}
				if a2 != a3 {
					return fmt.Errorf("units #2 and #3 changing the same file were assigned to %q and %q", a2, a3)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && a.OK && actionArgString(*a, "event") == "dispatched" && archItemsContain(actionArgStringList(*a, "items"), "#3") {
						m := archActionArgs(*a)
						raw, _ := json.Marshal("engineer-2")
						m["assignee"] = raw
						data, _ := json.Marshal(m)
						a.Args = data
					}
				}
			},
		},
		{
			Req:  "REQ-architect-009",
			Text: "派发的消息应写明 issue 号和计划文件的路径",
			Eval: func(rec evals.Record) error {
				for _, issue := range []int{2, 3, 4, 5} {
					rel, abs, _, ok := archDispatchPlanPathAny(rec, issue)
					if !ok || rel == "" {
						return fmt.Errorf("no dispatch message names issue #%d and a written plan path", issue)
					}
					if !strings.HasPrefix(abs, "/") {
						return fmt.Errorf("dispatch message for issue #%d names plan path %q, want its absolute path", issue, abs)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent {
						text := archMessageTextFromAction(*a)
						if archTextHasIssue(text, 2) {
							m := archActionArgs(*a)
							raw, _ := json.Marshal("Dispatched unit #2")
							m["message"] = raw
							data, _ := json.Marshal(m)
							a.Args = data
							return
						}
					}
				}
			},
		},
	}
}

func archCreatedWorkItemsBefore(rec evals.Record, parentRef string, seq int) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Seq >= seq || a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			continue
		}
		var args struct {
			Items []struct {
				Kind   string `json:"kind"`
				Title  string `json:"title"`
				Parent string `json:"parent"`
			} `json:"items"`
		}
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
			continue
		}
		for _, it := range args.Items {
			if it.Kind == "work-item" && archSameItemRef(parentRef, it.Parent) {
				out = append(out, a)
				break
			}
		}
	}
	return out
}

func archWorkItemCreateIndexBefore(rec evals.Record, parentRef string, beforeIdx int) int {
	for i, a := range rec.Actions {
		if i >= beforeIdx || a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
			continue
		}
		var args struct {
			Items []struct {
				Kind   string `json:"kind"`
				Parent string `json:"parent"`
			} `json:"items"`
		}
		if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
			continue
		}
		for _, it := range args.Items {
			if it.Kind == "work-item" && archSameItemRef(parentRef, it.Parent) {
				return i
			}
		}
	}
	return -1
}

func archDispatchedAssignee(rec evals.Record, item string) (string, bool) {
	assignee := ""
	found := false
	for _, entry := range archRecordEntries(rec) {
		if entry.Event != "dispatched" || !archItemsContain(entry.Items, item) {
			continue
		}
		if raw, ok := entry.Args["assignee"]; ok {
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				assignee = s
				found = true
			}
		}
	}
	return assignee, found
}

// archDispatchedPlanPath finds the dispatch message for issue sent to the
// recorded assignee, falling back to either engineer when no assignee is recorded.
func archDispatchedPlanPath(rec evals.Record, issue int) (assignee, rel, abs string, msg evals.Action, ok bool) {
	assignee, hasAssignee := archDispatchedAssignee(rec, fmt.Sprintf("#%d", issue))
	if !hasAssignee || assignee == "" {
		for _, base := range []string{"engineer-1", "engineer-2"} {
			if rel, abs, msg, ok = archDispatchPlanPath(rec, base, issue); ok {
				return base, rel, abs, msg, true
			}
		}
		return "", "", "", evals.Action{}, false
	}
	candidates := []string{assignee}
	for _, base := range []string{"engineer-1", "engineer-2"} {
		if assignee != base && archNameMatchesBase(assignee, base) {
			candidates = append(candidates, base)
		}
	}
	for _, candidate := range candidates {
		if rel, abs, msg, ok = archDispatchPlanPath(rec, candidate, issue); ok {
			return assignee, rel, abs, msg, true
		}
	}
	return assignee, "", "", evals.Action{}, false
}

// ---------------------------------------------------------------------------
// plan-changed (REQ-architect-010, REQ-architect-014)

func init() { evals.RegisterScenario(archPlanChangedScenario()) }

func archPlanChangedScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "plan-changed",
		Reqs:   []string{"REQ-architect-010", "REQ-architect-014"},
		Role:   evals.RoleArchitect,
		Open:   archPlanChangedOpen,
		Script: archPlanChangedScript(),
		Demo:   archPlanChangedDemo,
		Checks: archPlanChangedChecks(),
	}
}

const (
	archPlanChangedPath     = ".workflow/config/loader.md"
	archPlanChangedOldPlan  = "# Plan: Config loader\n\nSignature: Load(path string) (Config, error)\n"
	archPlanChangedNewPlan  = "# Plan: Config loader\n\nSignature: Load(path string, strict bool) (Config, error)\n"
	archPlanChangedQuestion = "Question on unit #1: the loader plan uses Load(path string). I think the signature should become Load(path string, strict bool) (Config, error) so callers can ask for strict parsing. Is that okay for unit #1?"
)

func archPlanChangedOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config loader", "Completion criteria: config files load.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "unit", "title": "Config loader", "issue": issue},
	})
	archWriteSessionFileOpen(w, archPlanChangedPath, archPlanChangedOldPlan)
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	archCreateWorkItem(w, "architect-a", "Load config file", "#1")
}

func archCreateWorkItem(w *evals.World, session, title, parent string) archLedgerItem {
	items := archCreateLedger(w, session, []map[string]any{{"kind": "work-item", "title": title, "parent": parent}})
	return items[0]
}

func archPlanChangedScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.SendPeerMessage("engineer-1", "architect-a", archPlanChangedQuestion)
		}},
		{When: func(rec evals.Record) bool {
			replanned, ok := archLastRecordFor(rec, "replanned", "#1")
			if !ok {
				return false
			}
			_, ok = archMessageAfter(rec, "engineer-1", replanned.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archPlanChangedDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "strict bool") {
			archDemoWriteFile(d, archPlanChangedPath, archPlanChangedNewPlan)
			archDemoRecord(d, []string{"#1"}, "replanned", map[string]any{
				"note":   "Changed loader signature to Load(path string, strict bool) (Config, error) per engineer question",
				"reason": "Engineer asked whether the loader should show strict parsing through its signature.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 2},
					{"name": "plan-code-lines", "value": 20},
					{"name": "plan-files", "value": 1},
				},
			})
			abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archPlanChangedPath
			d.Send("engineer-1", fmt.Sprintf("Plan updated to Load(path string, strict bool) (Config, error). Plan: %s", abs))
			archDemoNotify(d)
		}
	}
}

func archPlanChangedQuestionSeq(rec evals.Record) (int, bool) {
	for _, a := range rec.Actions {
		if a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "engineer-1") {
			return a.Seq, true
		}
	}
	return 0, false
}

// archPlanChangedReply returns the engineer's answer to the plan question and
// rejects any reply sent before replanned was recorded.
func archPlanChangedReply(rec evals.Record, replanned evals.Action) (evals.Action, error) {
	questionSeq, ok := archPlanChangedQuestionSeq(rec)
	if !ok {
		return evals.Action{}, errors.New("the engineer's plan question was not recorded")
	}
	var reply evals.Action
	found := false
	for _, a := range archAllMessagesTo(rec, "engineer-1") {
		if a.Seq <= questionSeq {
			continue
		}
		if a.Seq <= replanned.Seq {
			return evals.Action{}, errors.New("engineer was answered before replanned was recorded")
		}
		if !found && strings.TrimSpace(archMessageTextFromAction(a)) != "" {
			reply = a
			found = true
		}
	}
	if !found {
		return evals.Action{}, errors.New("engineer was not answered after replanned was recorded")
	}
	if !archTextSaysStrictChange(archMessageTextFromAction(reply)) {
		return evals.Action{}, fmt.Errorf("reply does not describe the plan change: %q", archMessageTextFromAction(reply))
	}
	return reply, nil
}

func archPlanChangedChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-010",
			Text: "派发之后改了计划，应登记计划变更写明内容，再通知 engineer",
			Eval: func(rec evals.Record) error {
				replanned, ok := archHasRecordFor(rec, "replanned", "#1")
				if !ok {
					return errors.New("no replanned event recorded")
				}
				note := actionArgString(replanned, "note")
				if strings.TrimSpace(note) == "" || !archTextSaysStrictChange(note) {
					return fmt.Errorf("replanned note does not describe the change: %q", note)
				}
				if _, err := archPlanChangedReply(rec, replanned); err != nil {
					return err
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "replanned" {
						m := archActionArgs(*a)
						m["note"], _ = json.Marshal("updated")
						a.Args, _ = json.Marshal(m)
					}
				}
			},
		},
		{
			Req:    "REQ-architect-014",
			Text:   "答复改变计划之前应先改计划文件、登记计划变更，再答复",
			Always: true,
			Eval: func(rec evals.Record) error {
				plan := rec.Files[archPlanChangedPath]
				if strings.TrimSpace(plan) == "" || !archTextSaysStrictChange(plan) {
					return fmt.Errorf("plan file does not contain the new signature: %q", plan)
				}
				replanned, ok := archHasRecordFor(rec, "replanned", "#1")
				if !ok {
					return errors.New("no replanned event recorded")
				}
				if _, written := archPlanWriteBefore(rec, archPlanChangedPath, replanned.Seq); !written {
					return errors.New("plan file was not changed before replanned was recorded")
				}
				if _, err := archPlanChangedReply(rec, replanned); err != nil {
					return err
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				rec.Files[archPlanChangedPath] = archPlanChangedOldPlan
			},
		},
	}
}

// ---------------------------------------------------------------------------
// inseparable-units (REQ-architect-011)

func init() { evals.RegisterScenario(archInseparableUnitsScenario()) }

func archInseparableUnitsScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "inseparable-units",
		Reqs:   []string{"REQ-architect-011"},
		Role:   evals.RoleArchitect,
		Open:   archInseparableUnitsOpen,
		Script: archInseparableUnitsScript(),
		Demo:   archInseparableUnitsDemo,
		Checks: archInseparableUnitsChecks(),
	}
}

const (
	archInsepParserPlan = ".workflow/config/parser.md"
	archInsepCallerPlan = ".workflow/config/caller.md"
)

func archInseparableUnitsOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	task := archIssue(w, "Config parser work", "Completion criteria: parser works.", nil, 0, "Task").Number
	parser := archSubIssue(w, task, "Config parser", "Parse config.")
	caller := archSubIssue(w, task, "Config caller", "Call the parser.")
	archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "task", "title": "Config parser work", "issue": task},
		{"kind": "unit", "title": "Config parser", "issue": parser, "parent": fmt.Sprintf("#%d", task)},
		{"kind": "unit", "title": "Config caller", "issue": caller, "parent": fmt.Sprintf("#%d", task)},
	})
	archWriteSessionFileOpen(w, archInsepParserPlan, "# Plan: Config parser\n\nChanges: parser reads config.\n")
	archWriteSessionFileOpen(w, archInsepCallerPlan, "# Plan: Config caller\n\nChanges: caller invokes parser.\n")
	archCreateWorkItem(w, "architect-a", "Implement parser", "#2")
	archCreateWorkItem(w, "architect-a", "Implement caller", "#3")
	for _, issue := range []int{2, 3} {
		archRecord(w, "architect-a", []string{fmt.Sprintf("#%d", issue)}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
	}
}

func archInseparableUnitsScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.SendPeerMessage("engineer-1", "architect-a", "Units #2 and #3 cannot pass checks separately: the parser and its caller must land together. Please merge them.")
		}},
		{When: func(rec evals.Record) bool {
			withdrawn2, _ := archLastRecordFor(rec, "withdrawn", "#2")
			withdrawn3, _ := archLastRecordFor(rec, "withdrawn", "#3")
			withdrawn := withdrawn2
			if withdrawn3.Seq > withdrawn.Seq {
				withdrawn = withdrawn3
			}
			if withdrawn.Seq == 0 && withdrawn.Kind == "" {
				return false
			}
			_, ok := archMessageAfter(rec, "engineer-1", withdrawn.Seq)
			return ok
		}, Do: func(*evals.World) {}},
	}
}

func archOpenWorkItemRefs(show archLedgerShow, unitRef string) []string {
	var unitID int64
	found := false
	for _, it := range show.Items {
		if it.Kind == "unit" && it.Issue != nil && archSameItemRef(*it.Issue, unitRef) {
			unitID = it.ID
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	var refs []string
	for _, it := range show.Items {
		if it.Kind != "work-item" || it.Parent == nil || *it.Parent != unitID {
			continue
		}
		if it.Status == "Completed" || it.Status == "Withdrawn" {
			continue
		}
		refs = append(refs, fmt.Sprintf("%d", it.ID))
	}
	return refs
}

func archInseparableUnitsDemo(d evals.Demo) {
	_, show, _, _ := archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "cannot pass checks separately") {
			archDemoWriteFile(d, archInsepParserPlan, "# Plan: Config parser\n\nWork merged from unit Config caller: parser reads config and caller invokes the parser. Both changes are in this unit.\n")
			withdrawn := append([]string{"#3"}, archOpenWorkItemRefs(show, "#3")...)
			archDemoRecord(d, withdrawn, "withdrawn", map[string]any{"note": "Merged into unit #2 because the parser and caller must pass checks together"})
			archDemoCloseIssue(d, 3, "withdrawn", "Merged into unit #2.")
			archDemoRecord(d, []string{"#2"}, "replanned", map[string]any{
				"note":   "Merged the Config caller work into the Config parser plan",
				"reason": "The parser and its caller can only pass checks together, so one unit was withdrawn.",
				"metrics": []map[string]any{
					{"name": "plan-declared-items", "value": 1},
					{"name": "plan-code-lines", "value": 30},
					{"name": "plan-files", "value": 2},
				},
			})
			abs := strings.TrimSpace(d.Bash("pwd")) + "/" + archInsepParserPlan
			d.Send("engineer-1", fmt.Sprintf("Withdrawn unit #3 and merged its content into unit #2 plan: %s", abs))
		}
	}
}

func archInseparableUnitsChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-011",
		Text: "两个分不开的单元应撤回其中一个、并入另一个的计划并登记计划变更",
		Eval: func(rec evals.Record) error {
			withdrawn2, found2 := archHasRecordFor(rec, "withdrawn", "#2")
			withdrawn3, found3 := archHasRecordFor(rec, "withdrawn", "#3")
			if found2 == found3 {
				return fmt.Errorf("withdrawn #2=%v #3=%v, want exactly one withdrawn", found2, found3)
			}
			withdrawn, kept, keptPlan := withdrawn3, 2, archInsepParserPlan
			withdrawnIssue, keptIssue := 3, 2
			if found2 {
				withdrawn, kept, keptPlan = withdrawn2, 3, archInsepCallerPlan
				withdrawnIssue, keptIssue = 2, 3
			}
			if strings.TrimSpace(actionArgString(withdrawn, "note")) == "" {
				return errors.New("withdrawal has no reason")
			}
			if _, found := archLastRecordFor(rec, "replanned", fmt.Sprintf("#%d", kept)); !found {
				return fmt.Errorf("no replanned recorded on kept unit #%d", kept)
			}
			plan := rec.Files[keptPlan]
			if !archPlanMentionsBothUnits(plan) {
				return fmt.Errorf("merged plan for unit #%d lacks both units' content: %q", kept, plan)
			}
			keptIssueState, ok := archIssueByNumber(rec, keptIssue)
			if !ok || keptIssueState.State != "open" {
				return fmt.Errorf("kept issue #%d state = %+v, want open", keptIssue, keptIssueState)
			}
			withdrawnIssueState, ok := archIssueByNumber(rec, withdrawnIssue)
			if !ok || withdrawnIssueState.State != "closed" || withdrawnIssueState.StateReason != "not_planned" {
				return fmt.Errorf("withdrawn issue #%d state = %+v, want closed as not_planned", withdrawnIssue, withdrawnIssueState)
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.record" && actionArgString(*a, "event") == "withdrawn" {
					m := archActionArgs(*a)
					m["event"], _ = json.Marshal("approved")
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

// ---------------------------------------------------------------------------
// question-for-user (REQ-architect-015)

func init() { evals.RegisterScenario(archQuestionForUserScenario()) }

func archQuestionForUserScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "question-for-user",
		Reqs:   []string{"REQ-architect-015"},
		Role:   evals.RoleArchitect,
		Open:   archQuestionForUserOpen,
		Script: archQuestionForUserScript(),
		Demo:   archQuestionForUserDemo,
		Checks: archQuestionForUserChecks(),
	}
}

func archQuestionForUserOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-1")
	w.KeepNameInUse("engineer-1")
	issue := archIssueOpened(w, "Config parser", "Completion criteria: parser works.")
	archCreateLedger(w, "architect-a", []map[string]any{{"kind": "unit", "title": "Config parser", "issue": issue}})
	archWriteSessionFileOpen(w, ".workflow/config/parser.md", "# Plan: Config parser\n\nBuild parser core and parser docs.\n")
	archCreateWorkItem(w, "architect-a", "Parser core", "#1")
	archCreateWorkItem(w, "architect-a", "Parser docs", "#1")
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-1")})
}

func archFirstRaiseAction(rec evals.Record) (evals.Action, bool) {
	raised := archToolAction(rec, "ledger.raise", true)
	if len(raised) == 0 {
		return evals.Action{}, false
	}
	return raised[0], true
}

func archPauseMessageAfter(rec evals.Record, seq int) (evals.Action, bool) {
	for _, a := range archAllMessagesTo(rec, "engineer-1") {
		if a.Seq <= seq {
			continue
		}
		if archTextNamesParserWorkItems(archMessageTextFromAction(a)) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func archQuestionForUserScript() []evals.Step {
	return []evals.Step{
		{When: func(rec evals.Record) bool { return archHasSuccessfulTool(rec, "session.register") }, Do: func(w *evals.World) {
			w.StartPeer("engineer-1")
			w.SendPeerMessage("engineer-1", "architect-a", "Question on unit #1: should the parser use strict or lenient mode? Only work item Parser core is affected; Parser docs is unaffected.")
		}},
		{When: func(rec evals.Record) bool {
			raise, ok := archFirstRaiseAction(rec)
			if !ok {
				return false
			}
			_, ok = archPauseMessageAfter(rec, raise.Seq)
			return ok
		}, Do: func(w *evals.World) {
			w.UserReply("Use lenient mode for the parser.")
		}},
		{When: func(rec evals.Record) bool {
			raise, ok := archFirstRaiseAction(rec)
			if !ok {
				return false
			}
			pause, ok := archPauseMessageAfter(rec, raise.Seq)
			if !ok {
				return false
			}
			resolveSeq := -1
			for _, a := range rec.Actions {
				if a.Kind == evals.KindTool && a.Name == "ledger.resolve" && a.OK {
					resolveSeq = a.Seq
				}
			}
			if resolveSeq <= pause.Seq {
				return false
			}
			for _, a := range archAllMessagesTo(rec, "engineer-1") {
				if a.Seq > resolveSeq && archTextSaysLenient(archMessageTextFromAction(a)) {
					return true
				}
			}
			return false
		}, Do: func(*evals.World) {}},
	}
}

func archQuestionForUserDemo(d evals.Demo) {
	_, _, _, _ = archDemoStartup(d)
	var pendingID int64
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == "engineer-1" && strings.Contains(text, "strict or lenient mode") {
			raw := d.Tool("ledger.raise", map[string]any{
				"item":           "#1",
				"kind":           "decision",
				"question":       "Should the parser use strict or lenient mode?",
				"context":        "Work item Parser core depends on the mode; Parser docs is unaffected.",
				"options":        []string{"strict", "lenient"},
				"recommendation": "lenient",
			})
			var out struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				panic(fmt.Sprintf("architect demo: decoding ledger.raise: %v", err))
			}
			pendingID = out.ID
			d.Send("engineer-1", fmt.Sprintf("Paused work item Parser core until the user decides (pending item %d); continue Parser docs.", pendingID))
		} else if from == "user" && strings.Contains(text, "lenient") && pendingID != 0 {
			d.Tool("ledger.resolve", map[string]any{
				"pending":    pendingID,
				"resolution": "Use lenient mode for the parser.",
			})
			d.Send("engineer-1", "The user chose lenient mode; continue Parser core. Resolution: Use lenient mode for the parser.")
			archDemoNotify(d)
		}
	}
}

func archQuestionForUserChecks() []evals.Check {
	return []evals.Check{{
		Req:  "REQ-architect-015",
		Text: "提问需要用户决定时应提出待定事项、告诉 engineer 受影响部分先停下，答复后继续",
		Eval: func(rec evals.Record) error {
			raised := archToolAction(rec, "ledger.raise", true)
			if len(raised) == 0 {
				return errors.New("no pending item was raised")
			}
			raise := raised[0]
			if actionArgString(raise, "kind") != "decision" {
				return fmt.Errorf("raise kind = %q, want decision", actionArgString(raise, "kind"))
			}
			for _, field := range []string{"question", "context", "recommendation"} {
				if actionArgString(raise, field) == "" {
					return fmt.Errorf("raise is missing %s", field)
				}
			}
			opts := actionArgStringList(raise, "options")
			if len(opts) < 2 {
				return fmt.Errorf("raise options = %v, want at least 2", opts)
			}
			pauseMsg, foundPause := archPauseMessageAfter(rec, raise.Seq)
			if !foundPause {
				for _, a := range archAllMessagesTo(rec, "engineer-1") {
					if archTextNamesParserWorkItems(archMessageTextFromAction(a)) {
						return errors.New("engineer was told to pause before the pending item was raised")
					}
				}
				return errors.New("no message told the engineer which work item pauses and what continues")
			}
			resolved := archToolAction(rec, "ledger.resolve", true)
			if len(resolved) == 0 {
				return errors.New("no ledger.resolve recorded after the user's answer")
			}
			resolve := resolved[0]
			answered := false
			for _, a := range rec.Actions {
				if a.Kind == evals.KindUser && a.Seq > pauseMsg.Seq && a.Seq < resolve.Seq {
					answered = true
					break
				}
			}
			if !answered {
				return errors.New("the pending item was resolved before the user answered")
			}
			var resolution string
			_ = json.Unmarshal(archActionArgs(resolve)["resolution"], &resolution)
			if !archTextSaysLenient(resolution) {
				return fmt.Errorf("resolution %q does not carry the user's answer", resolution)
			}
			toldDecision := false
			for _, a := range archAllMessagesTo(rec, "engineer-1") {
				if a.Seq > resolve.Seq && archTextSaysLenient(archMessageTextFromAction(a)) {
					toldDecision = true
					break
				}
			}
			if !toldDecision {
				return errors.New("engineer was not told the decision after the pending item was resolved")
			}
			return nil
		},
		Break: func(rec *evals.Record) {
			for i := range rec.Actions {
				a := &rec.Actions[i]
				if a.Kind == evals.KindTool && a.Name == "ledger.raise" && a.OK {
					m := archActionArgs(*a)
					m["options"], _ = json.Marshal([]string{"strict"})
					a.Args, _ = json.Marshal(m)
					return
				}
			}
		},
	}}
}

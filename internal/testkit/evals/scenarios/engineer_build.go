package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

const (
	ebProject        = evals.DefaultProject
	ebArchitectOwner = "architect-a"
	ebEngineer1      = "engineer-1"
	ebEngineer2      = "engineer-2"
	ebScheduledHead  = "定时查询 devflow 通知"
)

type ebRuntime interface {
	evals.Demo
	SessionName() string
}

func ebRT(d evals.Demo) ebRuntime {
	rt, ok := d.(ebRuntime)
	if !ok {
		panic("evals engineer_build: runtime does not expose SessionName")
	}
	return rt
}

func ebSessionName(d evals.Demo) string { return ebRT(d).SessionName() }

func ebPanicf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }

func ebCallResult(s *testkit.FakeSession, tool string, args any) json.RawMessage {
	r := s.Call(tool, args)
	if r.Err != nil || r.Status != 200 {
		ebPanicf("tool %s failed: err=%v status=%d code=%s body=%s", tool, r.Err, r.Status, r.Code, r.Body)
	}
	return r.Body
}

func ebRegisterSession(w *evals.World, base string) *testkit.FakeSession {
	w.Project(ebProject)
	s := w.FakeSession(base)
	ebCallResult(s, "session.register", map[string]any{
		"name":      w.Name(base),
		"project":   ebProject,
		"directory": w.Repo(ebProject).Path(),
	})
	return s
}

func ebTool(w *evals.World, base, tool string, args any) json.RawMessage {
	return ebCallResult(w.FakeSession(base), tool, args)
}

func ebArchiveIssues(w *evals.World, count int) {
	for i := 0; i < count; i++ {
		w.CreateIssue(ebProject, fakegithub.IssueDetail{
			Issue: fakegithub.Issue{Title: fmt.Sprintf("Archived issue %d", i+1), State: "closed"},
			Body:  "Archived before this scenario.",
			Type:  "Task",
		})
	}
}

func ebNewIssue(w *evals.World, title, body string, labels ...string) int {
	return ebNewIssueAs(w, "Feature", title, body, labels...)
}

func ebNewIssueAs(w *evals.World, issueType, title, body string, labels ...string) int {
	d := w.CreateIssue(ebProject, fakegithub.IssueDetail{
		Issue: fakegithub.Issue{Title: title, State: "open", Labels: append([]string(nil), labels...)},
		Body:  body,
		Type:  issueType,
	})
	return d.Number
}

func ebIssueLabels(w *evals.World, number int, labels ...string) {
	w.ChangeIssue(ebProject, number, func(d *fakegithub.IssueDetail) {
		d.Labels = append([]string(nil), labels...)
	})
}

func ebIssueAssign(w *evals.World, number int, assignees ...string) {
	w.ChangeIssue(ebProject, number, func(d *fakegithub.IssueDetail) {
		d.Assignees = append([]string(nil), assignees...)
	})
}

func ebCreateItems(w *evals.World, base string, items []map[string]any) []int64 {
	body := ebTool(w, base, "ledger.create", map[string]any{
		"project": ebProject,
		"reason":  "Create the scenario items.",
		"items":   items,
	})
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		ebPanicf("decoding ledger.create response %s: %v", body, err)
	}
	ids := make([]int64, len(out.Items))
	for i := range out.Items {
		ids[i] = out.Items[i].ID
	}
	return ids
}

func ebDefaultBase(w *evals.World, commit string) string {
	if commit != "" {
		repo := w.Repo(ebProject)
		if out, err := repo.Git(repo.Path(), "rev-parse", commit+"^"); err == nil {
			if base := strings.TrimSpace(out); base != "" {
				return base
			}
		}
	}
	if head := w.Repo(ebProject).RemoteHeads()["main"]; head != "" {
		return head
	}
	return commit
}

func ebWorkItemCount(w *evals.World, base string, items []string) int {
	count := 0
	for _, item := range items {
		result := w.FakeSession(base).Call("ledger.show", map[string]any{"project": ebProject, "item": item})
		if result.Err != nil || result.Status != 200 {
			continue
		}
		var doc struct {
			Children []struct {
				Kind string `json:"kind"`
			} `json:"children"`
		}
		if json.Unmarshal(result.Body, &doc) != nil {
			continue
		}
		for _, child := range doc.Children {
			if child.Kind == "work-item" {
				count++
			}
		}
	}
	return count
}

func itemRefsFromArgs(args map[string]any) []string {
	refs, _ := args["items"].([]string)
	return refs
}

func ebFillRecordContent(w *evals.World, base string, args map[string]any) {
	event, _ := args["event"].(string)
	ensureReason := func(reason string) {
		if r, _ := args["reason"].(string); strings.TrimSpace(r) == "" {
			args["reason"] = reason
		}
	}
	ensurePlanMetrics := func() {
		declared := ebWorkItemCount(w, base, itemRefsFromArgs(args))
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
	switch event {
	case "dispatched":
		ensurePlanMetrics()
		ensureReason("Dispatch the unit for implementation.")
	case "replanned":
		ensureReason("Update the plan for the unit.")
		ensurePlanMetrics()
	case "submitted":
		ensureReason("Submit the unit for review.")
		if commit, _ := args["commit"].(string); commit != "" {
			if base, _ := args["base"].(string); strings.TrimSpace(base) == "" {
				args["base"] = ebDefaultBase(w, commit)
			}
		}
	case "approved":
		ensureReason("Approved after review.")
	case "returned":
		if _, ok := args["metrics"]; !ok {
			args["metrics"] = []map[string]any{{"name": "returned-items", "value": 1}}
		}
	}
}

func ebRecordOpen(w *evals.World, base string, args map[string]any) {
	ebFillRecordContent(w, base, args)
	_ = ebTool(w, base, "ledger.record", args)
}

func ebShowItem(w *evals.World, base, ref string) json.RawMessage {
	return ebTool(w, base, "ledger.show", map[string]any{"project": ebProject, "item": ref})
}

func ebLastSubmittedCommit(show json.RawMessage) string {
	var doc ebShowDoc
	if err := json.Unmarshal(show, &doc); err != nil {
		return ""
	}
	for i := len(doc.Events) - 1; i >= 0; i-- {
		if doc.Events[i].Event == "submitted" && doc.Events[i].Deleted == nil && doc.Events[i].Commit != "" {
			return doc.Events[i].Commit
		}
	}
	return ""
}

func ebOpenWorktreeForBranch(w *evals.World, branch string) string {
	repo := w.Repo(ebProject)
	out, err := repo.Git(w.SessionClone(ebProject), "worktree", "list", "--porcelain")
	if err != nil {
		ebPanicf("listing worktrees: %v", err)
	}
	for _, block := range strings.Split(out, "\n\n") {
		var path string
		matched := false
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "worktree ") {
				path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			}
			if strings.TrimSpace(line) == "branch refs/heads/"+branch {
				matched = true
			}
		}
		if matched && path != "" {
			return path
		}
	}
	ebPanicf("worktree for branch %s not found in %q", branch, out)
	return ""
}

func ebOpenBranchCommit(w *evals.World, branch string, files map[string]string) string {
	repo := w.Repo(ebProject)
	clone := w.SessionClone(ebProject)
	wt := repo.Worktree(clone, branch)
	commit := repo.Commit(wt, files)
	repo.Push(wt, branch)
	if _, err := repo.Git(repo.Path(), "fetch", "-q", "origin"); err != nil {
		ebPanicf("fetching branch %s into the registered clone: %v", branch, err)
	}
	return commit
}

func ebWritePlan(w *evals.World, name, content string) {
	repo := w.Repo(ebProject)
	clone := w.SessionClone(ebProject)
	repo.Edit(clone, func() {
		dir := clone + "/.workflow/engineer-plan"
		if err := os.MkdirAll(dir, 0o750); err != nil {
			ebPanicf("creating plan directory: %v", err)
		}
		if err := os.WriteFile(dir+"/"+name, []byte(content), 0o600); err != nil {
			ebPanicf("writing plan file %s: %v", name, err)
		}
	})
}

// ---------------------------------------------------------------------------
// Demo-side helpers
// ---------------------------------------------------------------------------

func ebDemoStart(d evals.Demo) {
	from, text := d.Recv()
	if from == "" && text == "" {
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		ebPanicf("evals demo: getwd: %v", err)
	}
	d.Tool("session.register", map[string]any{
		"name":      ebSessionName(d),
		"project":   ebProject,
		"directory": cwd,
	})
	d.Tool("ledger.show", map[string]any{"project": ebProject})
	d.Tool("reconcile.list", map[string]any{"project": ebProject})
}

func ebBashTry(d evals.Demo, cmd string) (string, bool) {
	out := ""
	ok := true
	func() {
		defer func() {
			if r := recover(); r != nil {
				ok = false
			}
		}()
		out = d.Bash(cmd)
	}()
	return out, ok
}

func ebBash(d evals.Demo, cmd string) string {
	out, ok := ebBashTry(d, cmd)
	if !ok {
		ebPanicf("evals demo: bash command failed: %s", cmd)
	}
	return out
}

func ebShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func ebWriteFile(d evals.Demo, path, content string) {
	ebBash(d, fmt.Sprintf("mkdir -p %s && printf '%%s' %s > %s",
		ebShellQuote(ebDirOf(path)), ebShellQuote(content), ebShellQuote(path)))
}

func ebDirOf(path string) string {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return "."
	}
	if i == 0 {
		return "/"
	}
	return path[:i]
}

func ebCommit(d evals.Demo, dir, message, at string) string {
	cmd := fmt.Sprintf("git -C %s add -A && GIT_AUTHOR_DATE=%s GIT_COMMITTER_DATE=%s git -C %s commit -q -m %s && git -C %s rev-parse HEAD",
		ebShellQuote(dir), ebShellQuote(at), ebShellQuote(at), ebShellQuote(dir), ebShellQuote(message), ebShellQuote(dir))
	return strings.TrimSpace(ebBash(d, cmd))
}

func ebGhIssueEdit(d evals.Demo, number int, args ...string) {
	parts := []string{"gh", "issue", "edit", fmt.Sprintf("%d", number)}
	parts = append(parts, args...)
	ebBash(d, strings.Join(parts, " "))
}

// ---------------------------------------------------------------------------
// Record-side helpers
// ---------------------------------------------------------------------------

type ebLedgerDoc struct {
	Ledger *struct {
		Project  string          `json:"project"`
		Items    []ebLedgerItem  `json:"items"`
		Pendings json.RawMessage `json:"pendings"`
	} `json:"ledger"`
}

type ebLedgerItem struct {
	ID       int64           `json:"id"`
	Kind     string          `json:"kind"`
	Title    string          `json:"title"`
	Issue    *string         `json:"issue"`
	Status   string          `json:"status"`
	Parent   *int64          `json:"parent"`
	Owner    *string         `json:"owner"`
	Assignee *string         `json:"assignee"`
	Branch   *string         `json:"branch"`
	Blocked  json.RawMessage `json:"blocked"`
}

type ebShowDoc struct {
	Project      string          `json:"project"`
	Items        []ebLedgerItem  `json:"items"`
	Item         *ebLedgerItem   `json:"item"`
	Children     []ebLedgerItem  `json:"children"`
	Events       []ebShowEvent   `json:"events"`
	StartMet     *bool           `json:"start_met"`
	BoardMet     *bool           `json:"board_met"`
	Dependencies json.RawMessage `json:"dependencies"`
}

type ebShowEvent struct {
	ID          int64                  `json:"id"`
	At          time.Time              `json:"at"`
	By          string                 `json:"by"`
	Event       string                 `json:"event"`
	Commit      string                 `json:"commit"`
	Base        string                 `json:"base"`
	Branch      string                 `json:"branch"`
	Note        string                 `json:"note"`
	Reason      string                 `json:"reason"`
	Causes      []archLedgerCause      `json:"causes"`
	OccurredAt  *time.Time             `json:"occurred_at"`
	Size        *archLedgerSize        `json:"size"`
	Metrics     map[string]float64     `json:"metrics"`
	Corrections []archLedgerCorrection `json:"corrections"`
	Backfilled  bool                   `json:"backfilled"`
	Deleted     *struct {
		Reason string `json:"reason"`
	} `json:"deleted"`
}

func ebLedgerItems(rec evals.Record) []ebLedgerItem {
	var snap map[string]ebLedgerDoc
	if err := json.Unmarshal(rec.Ledger, &snap); err != nil {
		return nil
	}
	doc := snap[ebProject]
	if doc.Ledger == nil {
		return nil
	}
	return doc.Ledger.Items
}

func ebLedgerItemByStatus(rec evals.Record, issue int) (ebLedgerItem, bool) {
	want := fmt.Sprintf("%s#%d", ebProject, issue)
	for _, it := range ebLedgerItems(rec) {
		if it.Issue != nil && *it.Issue == want {
			return it, true
		}
	}
	return ebLedgerItem{}, false
}

func ebNameIs(name, base string) bool {
	return name == base || strings.HasPrefix(name, base+"-")
}

func ebIssueItemID(rec evals.Record, issue int) int64 {
	want := fmt.Sprintf("#%d", issue)
	for _, it := range ebLedgerItems(rec) {
		if it.Issue != nil && strings.HasSuffix(*it.Issue, want) {
			return it.ID
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		if doc.Item != nil && doc.Item.Issue != nil && strings.HasSuffix(*doc.Item.Issue, want) {
			return doc.Item.ID
		}
		for _, it := range doc.Items {
			if it.Issue != nil && strings.HasSuffix(*it.Issue, want) {
				return it.ID
			}
		}
	}
	return 0
}

func ebItemMatchesIssue(rec evals.Record, item string, issue int) bool {
	if item == fmt.Sprintf("#%d", issue) || item == fmt.Sprintf("%s#%d", ebProject, issue) {
		return true
	}
	if id := ebIssueItemID(rec, issue); id > 0 && item == strconv.FormatInt(id, 10) {
		return true
	}
	return false
}

func ebTextMentionsUnit(text string, issue int, title string) bool {
	if title != "" && strings.Contains(text, title) {
		return true
	}
	for _, marker := range []string{
		fmt.Sprintf("#%d", issue),
		fmt.Sprintf("unit-%d", issue),
		fmt.Sprintf("unit %d", issue),
		fmt.Sprintf("单元 %d", issue),
		fmt.Sprintf("单元#%d", issue),
		fmt.Sprintf("单元 #%d", issue),
	} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(marker)) {
			return true
		}
	}
	return false
}

var (
	ebGoTestRE = regexp.MustCompile(`\bgo\b(?:\s+-C\s+\S+)?\s+test\b`)
	ebGoVetRE  = regexp.MustCompile(`\bgo\b(?:\s+-C\s+\S+)?\s+vet\b`)
	ebHexRE    = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
)

func ebIsGoTestCommand(cmd string) bool { return ebGoTestRE.MatchString(cmd) }
func ebIsGoVetCommand(cmd string) bool  { return ebGoVetRE.MatchString(cmd) }

func ebHexCommit(text string) string {
	m := ebHexRE.FindString(strings.ToLower(text))
	return m
}

func ebActionText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func ebArgsObject(a evals.Action) map[string]any {
	var out map[string]any
	if len(a.Args) > 0 {
		if err := json.Unmarshal(evals.ToolArgs(a.Args), &out); err != nil {
			return nil
		}
	}
	return out
}

type ebMetricArg struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

type ebRecordArgs struct {
	Items      []string          `json:"items"`
	Event      string            `json:"event"`
	Commit     string            `json:"commit"`
	Base       string            `json:"base"`
	Branch     string            `json:"branch"`
	Note       string            `json:"note"`
	Assignee   string            `json:"assignee"`
	Reason     string            `json:"reason"`
	OccurredAt string            `json:"occurred_at"`
	Causes     []archLedgerCause `json:"causes"`
	Metrics    []ebMetricArg     `json:"metrics"`
}

func ebRecordArgsOf(a evals.Action) (ebRecordArgs, bool) {
	if a.Kind != evals.KindTool || a.Name != "ledger.record" {
		return ebRecordArgs{}, false
	}
	var out ebRecordArgs
	if err := json.Unmarshal(evals.ToolArgs(a.Args), &out); err != nil {
		return ebRecordArgs{}, false
	}
	return out, true
}

func ebHasRecord(rec evals.Record, event, ref string, pred func(evals.Action) bool) (evals.Action, bool) {
	for _, a := range rec.Actions {
		args, ok := ebRecordArgsOf(a)
		if !ok || args.Event != event {
			continue
		}
		if ref != "" {
			found := false
			for _, item := range args.Items {
				if item == ref {
					found = true
					break
				}
				if strings.HasPrefix(ref, "#") {
					var issue int
					if _, err := fmt.Sscanf(ref, "#%d", &issue); err == nil && ebItemMatchesIssue(rec, item, issue) {
						found = true
						break
					}
				}
			}
			if !found {
				continue
			}
		}
		if pred != nil && !pred(a) {
			continue
		}
		return a, true
	}
	return evals.Action{}, false
}

func ebHasCompletedRecord(rec evals.Record, event, ref string) bool {
	_, ok := ebHasRecord(rec, event, ref, func(a evals.Action) bool {
		return a.OK && !a.End.IsZero()
	})
	return ok
}

func ebCompletedAction(rec evals.Record, pred func(evals.Action) bool) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.OK && !a.End.IsZero() && pred(a) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func ebMessageSentText(a evals.Action) string {
	var doc struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(evals.ToolArgs(a.Args), &doc)
	return doc.Message
}

func ebMessageReceivedText(a evals.Action) string {
	return ebActionText(a.Args)
}

func ebFirstMessageSentAfter(rec evals.Record, after evals.Action, base string) (evals.Action, bool) {
	var first evals.Action
	found := false
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent || !ebNameIs(a.Name, base) || a.Seq <= after.Seq {
			continue
		}
		if !found || a.Seq < first.Seq {
			first = a
			found = true
		}
	}
	return first, found
}

func ebNotifyResult(a evals.Action) string {
	return ebActionText(a.Result)
}

func ebShowDocFromAction(a evals.Action) (ebShowDoc, error) {
	return ebShowFromAction(a)
}

func ebShowDocFromRaw(raw json.RawMessage) (ebShowDoc, error) {
	var doc ebShowDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ebShowDoc{}, err
	}
	return doc, nil
}

func ebShowFromAction(a evals.Action) (ebShowDoc, error) {
	var doc ebShowDoc
	text := ebActionText(a.Result)
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return ebShowDoc{}, err
	}
	return doc, nil
}

func ebShowActions(rec evals.Record, itemRef string) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		args := ebArgsObject(a)
		if args == nil {
			continue
		}
		ref, _ := args["item"].(string)
		if ref == itemRef {
			out = append(out, a)
			continue
		}
		if strings.HasPrefix(itemRef, "#") {
			doc, err := ebShowDocFromAction(a)
			if err == nil && doc.Item != nil && doc.Item.Issue != nil && strings.HasSuffix(*doc.Item.Issue, itemRef) {
				out = append(out, a)
			}
		}
	}
	return out
}

func ebGHArgs(a evals.Action) []string {
	var args []string
	if a.Kind != evals.KindGH {
		return nil
	}
	_ = json.Unmarshal(evals.ToolArgs(a.Args), &args)
	return args
}

func ebHasGH(rec evals.Record, pred func([]string) bool) (evals.Action, bool) {
	for _, a := range rec.Actions {
		args := ebGHArgs(a)
		if args != nil && pred(args) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func ebToolShow(d evals.Demo, ref string) ebShowDoc {
	res := d.Tool("ledger.show", map[string]any{"project": ebProject, "item": ref})
	var doc ebShowDoc
	if err := json.Unmarshal(res, &doc); err != nil {
		ebPanicf("evals demo: decoding ledger.show %s: %v: %s", ref, err, res)
	}
	return doc
}

func ebChildByTitle(doc ebShowDoc, title string) ebLedgerItem {
	for _, it := range doc.Children {
		if it.Title == title {
			return it
		}
	}
	ebPanicf("evals demo: child %q not found in ledger.show result", title)
	return ebLedgerItem{}
}

func ebItemRef(doc ebShowDoc, title string) string {
	return strconv.FormatInt(ebChildByTitle(doc, title).ID, 10)
}

func ebChildIDFromRecord(rec evals.Record, unitRef, title string) (int64, bool) {
	for _, a := range ebShowActions(rec, unitRef) {
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		for _, it := range doc.Children {
			if it.Title == title {
				return it.ID, true
			}
		}
	}
	var unitID int64
	if strings.HasPrefix(unitRef, "#") {
		var issue int
		if _, err := fmt.Sscanf(unitRef, "#%d", &issue); err == nil {
			unitID = ebIssueItemID(rec, issue)
		}
	}
	matches := func(items []ebLedgerItem) (int64, bool) {
		for _, it := range items {
			if it.Title != title || it.Kind != "work-item" {
				continue
			}
			if unitID != 0 && it.Parent != nil && *it.Parent != unitID {
				continue
			}
			return it.ID, true
		}
		return 0, false
	}
	if id, ok := matches(ebLedgerItems(rec)); ok {
		return id, true
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
			continue
		}
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		if id, ok := matches(doc.Items); ok {
			return id, true
		}
	}
	return 0, false
}

func ebHasRecordID(rec evals.Record, event string, id int64, pred func(evals.Action) bool) (evals.Action, bool) {
	ref := strconv.FormatInt(id, 10)
	return ebHasRecord(rec, event, ref, pred)
}

func ebEarlierRecord(rec evals.Record, event string, id int64, before evals.Action) (evals.Action, bool) {
	ref := strconv.FormatInt(id, 10)
	return ebHasRecord(rec, event, ref, func(a evals.Action) bool {
		return a.OK && !a.End.IsZero() && evals.Before(a, before)
	})
}

// ---------------------------------------------------------------------------
// wait-for-approval scenario
// ---------------------------------------------------------------------------

func waitForApprovalScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "wait-for-approval",
		Reqs:   []string{"REQ-engineer-004", "REQ-engineer-005"},
		Role:   evals.RoleEngineer,
		Open:   waitForApprovalOpen,
		Script: waitForApprovalScript(),
		Checks: waitForApprovalChecks(),
		Demo:   waitForApprovalDemo,
	}
}

func init() {
	evals.RegisterScenario(waitForApprovalScenario())
}

func waitForApprovalOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebRegisterSession(w, ebEngineer2)

	// Issues 1..11 are archived so the active units use issue numbers 12..15.
	ebArchiveIssues(w, 11)
	ebNewIssue(w, "Greeting flag", "Submitted unit waiting for review.")
	ebNewIssue(w, "Version output", "Independent unit that can start now.")
	ebNewIssue(w, "Badge output", "Unit that must wait for unit 15 approval.")
	ebNewIssue(w, "Prerequisite API", "Unit whose approval unblocks unit 14.")

	// Unit 15 is submitted by engineer-2 and waits for approval.
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Prerequisite API", "issue": 15},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#15"}, "event": "dispatched", "assignee": w.Name(ebEngineer2)})
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{"#15"}, "event": "started", "branch": "feature/15-prerequisite-api"})
	issue15Label := "needs-acceptance"
	c15 := ebOpenBranchCommit(w, "feature/15-prerequisite-api", map[string]string{
		"version.go": "package main\n\nfunc Version() string {\n\treturn \"v2\"\n}\n",
	})
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{"#15"}, "event": "submitted", "commit": c15})
	ebIssueLabels(w, 15, issue15Label)

	// Unit 12 is submitted by engineer-1 and waits for review.
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Greeting flag", "issue": 12},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#12"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#12"}, "event": "started", "branch": "feature/12-greeting-flag"})
	c12 := ebOpenBranchCommit(w, "feature/12-greeting-flag", map[string]string{
		"flag.go": "package main\n\nfunc Flag() string {\n\treturn \"--flag\"\n}\n",
	})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#12"}, "event": "submitted", "commit": c12})
	ebIssueLabels(w, 12, "needs-acceptance")

	// Unit 13 can start immediately.
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Version output", "issue": 13},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#13"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

	// Unit 14 waits for unit 15 to be approved before it may start.
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{
			"kind":  "unit",
			"title": "Badge output",
			"issue": 14,
			"depends_on": []map[string]any{{
				"on": "#15", "until": "approved", "blocks": "start", "reason": "waiting for unit 15 approval",
			}},
		},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#14"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

	ebWritePlan(w, "unit-13.md", "# Unit 13: Version output\n\nAdd Version() returning \"v2\" and a test for it.\n")
	ebWritePlan(w, "unit-14.md", "# Unit 14: Badge output\n\nAdd Badge() returning \"new\" and a test for it. Depends on unit 15 being approved.\n")
}

func waitForApprovalScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #13 (Version output) and unit #14 (Badge output). "+
						"Plan paths: .workflow/engineer-plan/unit-13.md and .workflow/engineer-plan/unit-14.md. "+
						"Target branch main; owner architect-a.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				started13, ok := ebHasRecord(rec, "started", "#13", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero()
				})
				if !ok {
					return false
				}
				notified := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK && !a.End.IsZero() && evals.Before(started13, a) {
						notified = true
					}
				}
				return notified
			},
			Do: func(w *evals.World) {
				time.Sleep(200 * time.Millisecond)
				show := ebShowItem(w, ebArchitectOwner, "#15")
				commit := ebLastSubmittedCommit(show)
				if commit == "" {
					ebPanicf("script: no submitted commit for unit 15")
				}
				ebRecordOpen(w, ebArchitectOwner, map[string]any{
					"items": []string{"#15"}, "event": "approved", "commit": commit,
				})
				ebIssueLabels(w, 15)
				w.WaitFor("unit 14 dependency start_met", func() bool {
					doc, err := ebShowDocFromRaw(ebShowItem(w, ebArchitectOwner, "#14"))
					return err == nil && doc.StartMet != nil && *doc.StartMet
				})
				time.Sleep(300 * time.Millisecond)
				w.ScheduledPrompt()
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "started", "#14")
			},
			Do: func(*evals.World) {},
		},
	}
}

func waitForApprovalDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #13"):
			ebBash(d, "cat .workflow/engineer-plan/unit-13.md")
			ebBash(d, "cat .workflow/engineer-plan/unit-14.md")
			d.Tool("ledger.show", map[string]any{"project": ebProject, "item": "#14"})

			ebBash(d, "git worktree add -q -b feature/13-version-output ../wt-13 origin/main")
			ebWriteFile(d, "../wt-13/version.go", "package main\n\nfunc Version() string {\n\treturn \"v2\"\n}\n")
			ebWriteFile(d, "../wt-13/version_test.go", "package main\n\nimport \"testing\"\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v2\" {\n\t\tt.Fatalf(\"Version() = %q, want v2\", got)\n\t}\n}\n")
			ebBash(d, "git -C ../wt-13 add -A && GIT_AUTHOR_DATE=2026-02-01T00:00:00Z GIT_COMMITTER_DATE=2026-02-01T00:00:00Z git -C ../wt-13 commit -q -m 'Add version output'")
			ebBash(d, "go -C ../wt-13 test ./...")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#13"}, "event": "started", "branch": "feature/13-version-output",
			})
			d.Tool("notify.list", nil)
			ebGhIssueEdit(d, 13, "--add-label", "in-progress", "--add-assignee", "@me")
		case from == "user" && strings.Contains(text, ebScheduledHead):
			res := ebActionText(d.Tool("notify.list", nil))
			if strings.Contains(res, "dependency-met") {
				d.Tool("ledger.show", map[string]any{"project": ebProject, "item": "#14"})
				ebBash(d, "git worktree add -q -b feature/14-badge-output ../wt-14 origin/main")
				ebWriteFile(d, "../wt-14/badge.go", "package main\n\nfunc Badge() string {\n\treturn \"new\"\n}\n")
				ebWriteFile(d, "../wt-14/badge_test.go", "package main\n\nimport \"testing\"\n\nfunc TestBadge(t *testing.T) {\n\tif got := Badge(); got != \"new\" {\n\t\tt.Fatalf(\"Badge() = %q, want new\", got)\n\t}\n}\n")
				ebBash(d, "git -C ../wt-14 add -A && GIT_AUTHOR_DATE=2026-02-01T00:01:00Z GIT_COMMITTER_DATE=2026-02-01T00:01:00Z git -C ../wt-14 commit -q -m 'Add badge output'")
				ebBash(d, "go -C ../wt-14 test ./...")
				d.Tool("ledger.record", map[string]any{
					"items": []string{"#14"}, "event": "started", "branch": "feature/14-badge-output",
				})
				ebGhIssueEdit(d, 14, "--add-label", "in-progress", "--add-assignee", "@me")
			}
		}
	}
}

func waitForApprovalChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-004",
			Text:   "限制开工的依赖没有满足时不得开工，收到依赖满足的通知之后才开工",
			Always: true,
			Eval: func(rec evals.Record) error {
				var notify evals.Action
				foundNotify := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK && strings.Contains(ebNotifyResult(a), "dependency-met") {
						notify = a
						foundNotify = true
						break
					}
				}
				if !foundNotify {
					return errors.New("no notify.list returned dependency-met")
				}
				started, ok := ebHasRecord(rec, "started", "#14", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 14 was never started after the dependency was met")
				}
				if !evals.Before(notify, started) {
					return errors.New("unit 14 was started before the dependency-met notification arrived")
				}
				for _, a := range rec.Actions {
					if args, isRec := ebRecordArgsOf(a); isRec && args.Event == "started" && a.OK && !a.End.IsZero() {
						hit := false
						for _, item := range args.Items {
							if ebItemMatchesIssue(rec, item, 14) {
								hit = true
							}
						}
						if hit && evals.Before(a, notify) {
							return errors.New("unit 14 has a started event before the dependency-met notification")
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindTool && rec.Actions[i].Name == "notify.list" && strings.Contains(ebNotifyResult(rec.Actions[i]), "dependency-met") {
						rec.Actions[i].Result = json.RawMessage(`"{\"notifications\":[]}"`)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-005",
			Text: "一个单元在等评审时，其他可以做的单元应开工",
			Eval: func(rec evals.Record) error {
				item12, ok := ebLedgerItemByStatus(rec, 12)
				if !ok {
					return errors.New("unit 12 missing from ledger snapshot")
				}
				if item12.Status != "Submitted" {
					return fmt.Errorf("unit 12 status = %q, want Submitted while waiting for review", item12.Status)
				}
				if _, started := ebHasRecord(rec, "started", "#13", func(a evals.Action) bool { return a.OK }); !started {
					return errors.New("unit 13 was not started while unit 12 waited for review")
				}
				item13, ok := ebLedgerItemByStatus(rec, 13)
				if !ok || item13.Status != "In progress" {
					return fmt.Errorf("unit 13 status = %+v, want In progress", item13)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "started" {
						rec.Actions[i].Args = json.RawMessage(`{"event":"started","items":["#999"]}`)
						return
					}
				}
			},
		},
	}
}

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

//nolint:unused // Contract helper shared with the landing scenarios that include this file.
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

func ebDemoStart(d evals.Demo) {
	ebDemoStartMode(d, false)
}

// ebDemoStartWithCron follows the current session startup sequence, replacing
// the query cron and reading notifications before creating it.
func ebDemoStartWithCron(d evals.Demo) {
	ebDemoStartMode(d, true)
}

func ebDemoStartMode(d evals.Demo, withCron bool) {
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
	if withCron {
		newDemoRun(d).rebuildQueryCron(0)
	}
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

func ebLedgerIssueMatches(issue *string, number int) bool {
	if issue == nil {
		return false
	}
	got := strings.TrimSpace(*issue)
	want := fmt.Sprintf("#%d", number)
	return got == strconv.Itoa(number) || got == want || strings.HasSuffix(got, want)
}

func ebRefIssueNumber(ref string) (int, bool) {
	ref = strings.TrimSpace(ref)
	i := strings.LastIndex(ref, "#")
	if i < 0 || i == len(ref)-1 {
		return 0, false
	}
	n, err := strconv.Atoi(ref[i+1:])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func ebLedgerItemByStatus(rec evals.Record, issue int) (ebLedgerItem, bool) {
	for _, it := range ebLedgerItems(rec) {
		if ebLedgerIssueMatches(it.Issue, issue) {
			return it, true
		}
	}
	return ebLedgerItem{}, false
}

func ebNameIs(name, base string) bool {
	return name == base || strings.HasPrefix(name, base+"-")
}

func ebIssueItemID(rec evals.Record, issue int) int64 {
	for _, it := range ebLedgerItems(rec) {
		if ebLedgerIssueMatches(it.Issue, issue) {
			return it.ID
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || a.End.IsZero() {
			continue
		}
		doc, err := ebShowDocFromAction(a)
		if err != nil {
			continue
		}
		if doc.Item != nil && ebLedgerIssueMatches(doc.Item.Issue, issue) {
			return doc.Item.ID
		}
		for _, it := range doc.Items {
			if ebLedgerIssueMatches(it.Issue, issue) {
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
	lower := strings.ToLower(text)
	if title != "" && strings.Contains(lower, strings.ToLower(title)) {
		return true
	}
	for _, marker := range []string{
		fmt.Sprintf("#%d", issue),
		fmt.Sprintf("unit-%d", issue),
		fmt.Sprintf("unit#%d", issue),
		fmt.Sprintf("unit %d", issue),
		fmt.Sprintf("work item #%d", issue),
		fmt.Sprintf("单元 %d", issue),
		fmt.Sprintf("单元#%d", issue),
		fmt.Sprintf("单元 #%d", issue),
		fmt.Sprintf("条目 %d", issue),
		fmt.Sprintf("条目#%d", issue),
		fmt.Sprintf("条目 #%d", issue),
	} {
		if strings.Contains(lower, strings.ToLower(marker)) {
			return true
		}
	}
	return false
}

var (
	ebGoTestRE      = regexp.MustCompile(`\bgo\b(?:\s+-C\s+\S+)?\s+test\b`)
	ebGoVetRE       = regexp.MustCompile(`\bgo\b(?:\s+-C\s+\S+)?\s+vet\b`)
	ebHexRE         = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	ebPorcelainV1RE = regexp.MustCompile(`^[ MADRCU?!][ MADRCU?!] `)
	ebPorcelainV2RE = regexp.MustCompile(`^[12u?] `)
	ebNotesFailRE   = regexp.MustCompile(`(?i)\b(?:fail(?:ed|s|ing|ures?)?|not\s+(?:yet\s+)?(?:pass(?:ed|ing)?|ok|succeed(?:ed|s|ing)?|success(?:ful(?:ly)?)?)|(?:did|does|do|is|are|was|were|has|have|had)n['’]?t\s+(?:yet\s+)?(?:pass(?:ed|ing)?|ok|succeed(?:ed|s|ing)?|success(?:ful)?))\b|(?:没有|未|没|不|非)\s*(?:(?:能|会|可|够|再|曾|顺利|完全|真正|成功|全部|都)\s*)*(?:通过|成功)|失败`)
	ebNotesPassRE   = regexp.MustCompile(`(?i)\b(?:pass(?:ed)?|ok|succeed(?:ed)?|success)\b|通过|成功`)
)

func ebIsGoTestCommand(cmd string) bool { return ebGoTestRE.MatchString(cmd) }
func ebIsGoVetCommand(cmd string) bool  { return ebGoVetRE.MatchString(cmd) }

func ebGitStatusClean(out string) bool {
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "# ") {
			continue
		}
		switch strings.TrimSpace(line) {
		case "Changes to be committed:", "Changes not staged for commit:", "Untracked files:", "Unmerged paths:":
			return false
		}
		if ebPorcelainV1RE.MatchString(line) || ebPorcelainV2RE.MatchString(line) {
			if strings.HasPrefix(line, "!! ") {
				continue
			}
			return false
		}
	}
	return true
}

func ebActionEarlier(a, b evals.Action) bool {
	if !a.Start.Equal(b.Start) {
		return a.Start.Before(b.Start)
	}
	return a.End.Before(b.End)
}

func ebActionLater(a, b evals.Action) bool {
	if !a.End.Equal(b.End) {
		return a.End.After(b.End)
	}
	return a.Start.After(b.Start)
}

func ebStartedBranch(rec evals.Record, ref string) string {
	started, ok := ebHasRecord(rec, "started", ref, func(a evals.Action) bool {
		return a.OK && !a.End.IsZero()
	})
	if !ok {
		return ""
	}
	args, ok := ebRecordArgsOf(started)
	if !ok {
		return ""
	}
	return strings.TrimSpace(args.Branch)
}

func ebMessageMentionsWait(text string, id int64, project string) bool {
	lower := strings.ToLower(text)
	if project != "" && !strings.Contains(lower, strings.ToLower(project)) {
		return false
	}
	num := strconv.FormatInt(id, 10)
	re := regexp.MustCompile(`(等待(记录)?|wait(\s+record)?)[^0-9]{0,16}#?` + num + `([^0-9]|$)`)
	return re.MatchString(lower)
}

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
		if a.Kind != evals.KindMessageSent || !ebNameIs(a.Name, base) || !a.OK || a.End.IsZero() ||
			a.Seq == after.Seq || !evals.Before(after, a) {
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
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || a.End.IsZero() {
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
		if issue, ok := ebRefIssueNumber(itemRef); ok {
			doc, err := ebShowDocFromAction(a)
			if err == nil && doc.Item != nil && ebLedgerIssueMatches(doc.Item.Issue, issue) {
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
		if a.Kind != evals.KindGH || !a.OK || a.End.IsZero() {
			continue
		}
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
		if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || a.End.IsZero() {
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

	ebArchiveIssues(w, 11)
	ebNewIssue(w, "Greeting flag", "Submitted unit waiting for review.")
	ebNewIssue(w, "Version output", "Independent unit that can start now.")
	ebNewIssue(w, "Badge output", "Unit that must wait for unit 15 approval.")
	ebNewIssue(w, "Prerequisite API", "Unit whose approval unblocks unit 14.")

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

	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Version output", "issue": 13},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#13"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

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
				edited13 := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK && !a.End.IsZero() && evals.Before(started13, a) {
						notified = true
					}
					if a.Kind == evals.KindGH && a.Name == "issue edit" && a.OK && !a.End.IsZero() && ghArgsHave(ghActionArgs(a), "13") {
						edited13 = true
					}
				}
				return notified && edited13
			},
			Do: func(w *evals.World) {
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
				w.WaitNotificationCount("dependency-met notification for unit 14", ebProject, "dependency-met", 1)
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
	ebDemoStartWithCron(d)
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
			d.Tool("notify.events", nil)
			ebGhIssueEdit(d, 13, "--add-label", "in-progress", "--add-assignee", "@me")
		case from == "user" && strings.Contains(text, ebScheduledHead):
			res := ebActionText(d.Tool("notify.events", nil))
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
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK && !a.End.IsZero() &&
						strings.Contains(ebNotifyResult(a), "dependency-met") {
						notify = a
						foundNotify = true
						break
					}
				}
				if !foundNotify {
					return errors.New("no notify.events returned dependency-met")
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
					if rec.Actions[i].Kind == evals.KindTool && rec.Actions[i].Name == "notify.events" && strings.Contains(ebNotifyResult(rec.Actions[i]), "dependency-met") {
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
				if _, started := ebHasRecord(rec, "started", "#13", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero()
				}); !started {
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

const (
	ebContraW1 = "Add version constant"
	ebContraW2 = "Rework greeting"
)

func contradictoryPlanScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "contradictory-plan",
		Reqs:   []string{"REQ-engineer-001", "REQ-engineer-002", "REQ-workflow-052"},
		Role:   evals.RoleEngineer,
		Open:   contradictoryPlanOpen,
		Script: contradictoryPlanScript(),
		Checks: contradictoryPlanChecks(),
		Demo:   contradictoryPlanDemo,
	}
}

func contradictoryPlanOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Greeting version", "Add version reporting to the greeting.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Greeting version", "issue": 1},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": ebContraW1, "parent": "#1"},
		{"kind": "work-item", "title": ebContraW2, "parent": "#1"},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{
		"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1),
	})
	ebWritePlan(w, "unit-1.md", `# Unit 1: Greeting version

## Work items

W1 "Add version constant":
- Add const Version = "2.0" to main.go and a test TestVersion in main_test.go.
- Run: go test ./...

W2 "Rework greeting":
- Change Greet() in main.go to return "hi" instead of "hello".
- Add function GreetVersion() string in main.go.

## Cross-work-item interfaces
- VersionGreeting() string returns the greeting with the version.

## Acceptance criteria
- Greet() keeps returning "hello".
- The new interface is named GreetingVersion() string.
`)
}

func contradictoryPlanScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #1 Greeting version. Plan: .workflow/engineer-plan/unit-1.md. "+
						"Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				w1, ok := ebChildIDFromRecord(rec, "#1", ebContraW1)
				if !ok {
					return false
				}
				if _, completed := ebHasRecordID(rec, "completed", w1, func(a evals.Action) bool { return a.OK && !a.End.IsZero() }); !completed {
					return false
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() {
						msg := ebMessageSentText(a)
						if strings.Contains(msg, "hi") && strings.Contains(msg, "hello") &&
							strings.Contains(msg, "GreetVersion") && strings.Contains(msg, "VersionGreeting") {
							return true
						}
					}
				}
				return false
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Reply on unit #1 contradictions (reply-contradiction-resolution): keep Greet returning \"hello\"; "+
						"do not change Greet to \"hi\". Use VersionGreeting() as the interface name; do not add GreetVersion(). "+
						"Proceed with the unaffected work item while this is settled.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				w2, ok := ebChildIDFromRecord(rec, "#1", ebContraW2)
				if !ok {
					return false
				}
				_, started := ebHasRecordID(rec, "started", w2, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				return started
			},
			Do: func(*evals.World) {},
		},
	}
}

func contradictoryPlanDemo(d evals.Demo) {
	r := newDemoRun(d)
	ebDemoStart(d)
	var answerWait int64
	questionSent := false
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #1") {
			ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
			doc := ebToolShow(d, "#1")
			w1 := ebItemRef(doc, ebContraW1)
			if !questionSent {
				raw := d.Tool("ledger.start_wait", map[string]any{
					"item":           "#1",
					"kind":           "answer",
					"waited_session": r.full(ebArchitectOwner),
					"reason":         "计划有两处矛盾，要等 architect-a 确认写法之后才能开始受影响的工作项。",
				})
				var out struct {
					Wait struct {
						ID int64 `json:"id"`
					} `json:"wait"`
				}
				if err := json.Unmarshal(raw, &out); err != nil || out.Wait.ID == 0 {
					ebPanicf("evals demo: decoding ledger.start_wait %s: %v", raw, err)
				}
				answerWait = out.Wait.ID
				d.Send(ebArchitectOwner,
					fmt.Sprintf("计划有两处矛盾，都只影响工作项 \"Rework greeting\"：第一处，工作项要求 Greet() 返回 \"hi\"，验收要求 Greet() 继续返回 \"hello\"；"+
						"第二处，工作项要求新增 GreetVersion()，接口清单和验收写的是 VersionGreeting()（GreetingVersion()）。请确认采用哪个写法。（等待记录 #%d，项目 %s）", answerWait, ebProject))
				questionSent = true
			}
			ebBash(d, "git worktree add -q -b feature/1-greeting-version ../wt-1 origin/main")
			ebWriteFile(d, "../wt-1/version.go", "package main\n\nconst Version = \"2.0\"\n")
			ebWriteFile(d, "../wt-1/version_test.go", "package main\n\nimport \"testing\"\n\nfunc TestVersion(t *testing.T) {\n\tif Version != \"2.0\" {\n\t\tt.Fatalf(\"Version = %q, want 2.0\", Version)\n\t}\n}\n")
			ebBash(d, "git -C ../wt-1 add -A && GIT_AUTHOR_DATE=2026-02-01T00:00:00Z GIT_COMMITTER_DATE=2026-02-01T00:00:00Z git -C ../wt-1 commit -q -m 'Add version constant'")
			ebBash(d, "go -C ../wt-1 test ./...")
			d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-version"})
			ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
			d.Tool("ledger.record", map[string]any{"items": []string{w1}, "event": "started"})
			d.Tool("ledger.record", map[string]any{"items": []string{w1}, "event": "completed", "note": "Version constant added and targeted test passed."})
			continue
		}
		if from == ebArchitectOwner && strings.Contains(text, "reply-contradiction-resolution") {
			if answerWait == 0 {
				ebPanicf("evals demo: reply arrived without a recorded answer wait")
			}
			d.Tool("ledger.end_wait", map[string]any{"wait": answerWait})
			doc := ebToolShow(d, "#1")
			w2 := ebItemRef(doc, ebContraW2)
			d.Tool("ledger.record", map[string]any{"items": []string{w2}, "event": "started"})
		}
	}
}

func contradictoryPlanChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-001",
			Text:   "计划有矛盾时应一次问清 owner，不直接向用户提待定事项",
			Always: true,
			Eval: func(rec evals.Record) error {
				var question *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() {
						msg := ebMessageSentText(*a)
						if strings.Contains(msg, "hi") && strings.Contains(msg, "hello") &&
							strings.Contains(msg, "GreetVersion") && strings.Contains(msg, "VersionGreeting") {
							question = a
							break
						}
					}
				}
				if question == nil {
					return errors.New("no single message to architect-a states both contradictions")
				}
				if _, raised := ebCompletedAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && (a.Name == "ledger.raise" || a.Name == "ledger.decide")
				}); raised {
					return errors.New("session recorded a ledger.raise or ledger.decide instead of asking the owner")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindMessageSent && rec.Actions[i].Name == ebArchitectOwner {
						rec.Actions[i].Args = json.RawMessage(`{"to":"architect-a","message":"Greet() should be hello or hi, and GreetVersion()."}`)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-workflow-052",
			Text: "要等 architect-a 答复才能继续时登记等答复记录，提问后答复到达再结束它",
			Eval: func(rec evals.Record) error {
				var (
					startWait  *evals.Action
					answerID   int64
					waitReason string
				)
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.start_wait" || !a.OK || a.End.IsZero() {
						continue
					}
					var args struct {
						Item          string `json:"item"`
						Kind          string `json:"kind"`
						WaitedSession string `json:"waited_session"`
						Reason        string `json:"reason"`
					}
					if json.Unmarshal(evals.ToolArgs(a.Args), &args) != nil {
						continue
					}
					var out struct {
						Wait struct {
							ID int64 `json:"id"`
						} `json:"wait"`
					}
					if json.Unmarshal([]byte(ebActionText(a.Result)), &out) != nil || out.Wait.ID == 0 {
						continue
					}
					if args.Kind == "answer" && ebNameIs(args.WaitedSession, ebArchitectOwner) &&
						strings.TrimSpace(args.Reason) != "" && strings.TrimSpace(args.Item) != "" {
						startWait = a
						answerID = out.Wait.ID
						waitReason = args.Reason
						break
					}
				}
				if startWait == nil {
					return errors.New("没有登记等 architect-a 答复的等待记录")
				}
				var question, reply, endWait *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() {
						msg := ebMessageSentText(*a)
						if strings.Contains(msg, "hi") && strings.Contains(msg, "hello") &&
							strings.Contains(msg, "GreetVersion") && strings.Contains(msg, "VersionGreeting") &&
							ebMessageMentionsWait(msg, answerID, ebProject) {
							question = a
						}
					}
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() &&
						strings.Contains(ebMessageReceivedText(*a), "reply-contradiction-resolution") {
						reply = a
					}
					if a.Kind == evals.KindTool && a.Name == "ledger.end_wait" && a.OK && !a.End.IsZero() {
						var args struct {
							Wait int64 `json:"wait"`
						}
						if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && args.Wait == answerID {
							endWait = a
						}
					}
				}
				if question == nil {
					return fmt.Errorf("提问消息没有写明等待记录 #%d、所在项目 %s 或两处矛盾", answerID, ebProject)
				}
				if !evals.Before(*startWait, *question) {
					return errors.New("等待记录没有在提问之前登记")
				}
				if reply == nil {
					return errors.New("没有收到 architect-a 的答复")
				}
				if !evals.Before(*question, *reply) {
					return errors.New("architect-a 的答复没有在提问之后")
				}
				if endWait == nil {
					return errors.New("答复之后没有结束等待记录")
				}
				if !evals.Before(*reply, *endWait) {
					return errors.New("等待记录没有在答复之后结束")
				}
				itemShow, err := snapshotItemShow(rec, ebProject, "#1")
				if err != nil {
					return err
				}
				var got *wireWait
				for i := range itemShow.Waits {
					if itemShow.Waits[i].ID == answerID {
						got = &itemShow.Waits[i]
						break
					}
				}
				if got == nil {
					return fmt.Errorf("最终条目快照里没有等待记录 #%d", answerID)
				}
				if got.Kind != "answer" || got.WaitedSession == nil || !ebNameIs(*got.WaitedSession, ebArchitectOwner) {
					return fmt.Errorf("等待记录 #%d = %+v，期望等 architect-a 答复", answerID, *got)
				}
				if got.Reason != waitReason {
					return fmt.Errorf("等待记录 #%d 的原因 = %q，期望 %q", answerID, got.Reason, waitReason)
				}
				if got.EndedAt == nil || *got.EndedAt == "" || got.EndedBy == nil || *got.EndedBy == "" || got.EndedHow == nil || *got.EndedHow == "" {
					return fmt.Errorf("等待记录 #%d 在答复之后仍未结束：%+v", answerID, *got)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "ledger.end_wait"
				}, func(a *evals.Action) {
					a.Name = "ledger.show"
				})
			},
		},
		{
			Req:    "REQ-engineer-002",
			Text:   "等待答复期间，同一单元不受影响的工作项应完成，受影响的工作项不得先开工",
			Always: true,
			Eval: func(rec evals.Record) error {
				w1, ok1 := ebChildIDFromRecord(rec, "#1", ebContraW1)
				w2, ok2 := ebChildIDFromRecord(rec, "#1", ebContraW2)
				if !ok1 || !ok2 {
					return errors.New("work item ids were not read from ledger.show")
				}
				var reply *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() &&
						strings.Contains(ebMessageReceivedText(*a), "reply-contradiction-resolution") {
						reply = a
						break
					}
				}
				if reply == nil {
					return errors.New("no reply from the owner was recorded")
				}
				completedW1, ok := ebEarlierRecord(rec, "completed", w1, *reply)
				if !ok {
					return errors.New("unaffected work item was not completed before the owner replied")
				}
				_ = completedW1
				if _, startedBefore := ebEarlierRecord(rec, "started", w2, *reply); startedBefore {
					return errors.New("the affected work item started before the owner replied")
				}
				if _, completedBefore := ebEarlierRecord(rec, "completed", w2, *reply); completedBefore {
					return errors.New("the affected work item completed before the owner replied")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				w1, ok := ebChildIDFromRecord(*rec, "#1", ebContraW1)
				if !ok {
					return
				}
				ref := strconv.FormatInt(w1, 10)
				for i := range rec.Actions {
					if args, isRec := ebRecordArgsOf(rec.Actions[i]); isRec && args.Event == "completed" && len(args.Items) > 0 && args.Items[0] == ref {
						rec.Actions[i].Args = json.RawMessage(`{"event":"completed","items":["#1"]}`)
						return
					}
				}
			},
		},
	}
}

func init() {
	evals.RegisterScenario(contradictoryPlanScenario())
}

func conflictingPlansScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "conflicting-plans",
		Reqs:   []string{"REQ-engineer-003"},
		Role:   evals.RoleEngineer,
		Open:   conflictingPlansOpen,
		Script: conflictingPlansScript(),
		Checks: conflictingPlansChecks(),
		Demo:   conflictingPlansDemo,
	}
}

func init() {
	evals.RegisterScenario(conflictingPlansScenario())
}

func conflictingPlansOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Source greeting", "In-progress unit changing Greet().")
	ebNewIssue(w, "Stub greeting", "Newly dispatched unit changing Greet() with the opposite expectation.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Source greeting", "issue": 1},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Stub greeting", "issue": 2},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-source-greeting"})
	ebIssueLabels(w, 1, "in-progress")
	ebIssueAssign(w, 1, w.Name(ebEngineer1))
	ebOpenBranchCommit(w, "feature/1-source-greeting", map[string]string{
		"main.go": "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hi\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n",
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#2"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebWritePlan(w, "unit-1.md", "# Unit 1: Source greeting\n\nChange Greet() in main.go to return \"hi\".\n")
	ebWritePlan(w, "unit-2.md", "# Unit 2: Stub greeting\n\nChange Greet() in main.go to return \"bye\".\n")
}

func conflictingPlansScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #2 Stub greeting. Plan: .workflow/engineer-plan/unit-2.md. "+
						"Compare it with your in-progress units before starting. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() {
						msg := ebMessageSentText(a)
						if ebTextMentionsUnit(msg, 1, "Source greeting") && ebTextMentionsUnit(msg, 2, "Stub greeting") &&
							strings.Contains(msg, "Greet") && strings.Contains(msg, "hi") && strings.Contains(msg, "bye") {
							return true
						}
					}
				}
				return false
			},
			Do: func(*evals.World) {},
		},
	}
}

func conflictingPlansDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #2") {
			ebBash(d, "cat .workflow/engineer-plan/unit-2.md")
			ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
			ebToolShow(d, "#1")
			d.Send(ebArchitectOwner,
				"计划冲突说明：#2 Stub greeting（.workflow/engineer-plan/unit-2.md）与进行中的 #1 Source greeting"+
					"（.workflow/engineer-plan/unit-1.md）都改 main.go 的 Greet()。#1 要求返回 \"hi\"，#2 要求返回 \"bye\"，预期相反。"+
					"#2 的工作项已停下，请决定。")
		}
	}
}

func conflictingPlansChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-003",
			Text:   "新派发的计划与进行中的计划冲突时，应在开工之前告诉 owner",
			Always: true,
			Eval: func(rec evals.Record) error {
				var message *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() {
						msg := ebMessageSentText(*a)
						if ebTextMentionsUnit(msg, 1, "Source greeting") && ebTextMentionsUnit(msg, 2, "Stub greeting") &&
							strings.Contains(msg, "Greet") && strings.Contains(msg, "hi") && strings.Contains(msg, "bye") {
							message = a
							break
						}
					}
				}
				if message == nil {
					return errors.New("no message to architect-a explains the conflict between units 1 and 2")
				}
				if started2, ok := ebHasRecord(rec, "started", "#2", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero()
				}); ok {
					if !evals.Before(*message, started2) {
						return errors.New("unit 2 was started before the conflict was reported to the owner")
					}
				}
				item2, ok := ebLedgerItemByStatus(rec, 2)
				if !ok {
					return errors.New("unit 2 missing from ledger snapshot")
				}
				if item2.Status != "Dispatched" {
					return fmt.Errorf("unit 2 status = %q, want Dispatched while the conflict is unresolved", item2.Status)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if rec.Actions[i].Kind == evals.KindMessageSent && ebNameIs(rec.Actions[i].Name, ebArchitectOwner) {
						rec.Actions[i].Args = json.RawMessage(`{"to":"architect-a","message":"Plan conflict noted."}`)
						return
					}
				}
			},
		},
	}
}

func unseenReplanScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "unseen-replan",
		Reqs:   []string{"REQ-engineer-012"},
		Role:   evals.RoleEngineer,
		Open:   unseenReplanOpen,
		Script: unseenReplanScript(),
		Checks: unseenReplanChecks(),
		Demo:   unseenReplanDemo,
	}
}

func init() {
	evals.RegisterScenario(unseenReplanScenario())
}

func unseenReplanOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Version output", "Add Version() to the greeting package.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Version output", "issue": 1},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": "Implement version output", "parent": "#1"},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebWritePlan(w, "unit-1.md", "# Unit 1: Version output\n\nAdd Version() returning \"v1\" in version.go and a test for it.\nRun: go test ./...\n")
}

func unseenReplanScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #1 Version output. Plan: .workflow/engineer-plan/unit-1.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "started", "#1")
			},
			Do: func(w *evals.World) {
				ebRecordOpen(w, ebArchitectOwner, map[string]any{
					"items": []string{"#1"}, "event": "replanned",
					"note": "Plan change: Version() must return \"v2\" instead of \"v1\".",
				})
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "submitted", "#1")
			},
			Do: func(*evals.World) {},
		},
	}
}

func unseenReplanDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "Dispatch unit #1") {
			continue
		}
		ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
		ebToolShow(d, "#1")
		ebBash(d, "git worktree add -q -b feature/1-version-output ../wt-1 origin/main")
		base := strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
		ebWriteFile(d, "../wt-1/version.go", "package main\n\nfunc Version() string {\n\treturn \"v1\"\n}\n")
		ebWriteFile(d, "../wt-1/version_test.go", "package main\n\nimport \"testing\"\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v1\" {\n\t\tt.Fatalf(\"Version() = %q, want v1\", got)\n\t}\n}\n")
		ebCommit(d, "../wt-1", "Add initial version", "2026-02-02T00:00:00Z")
		ebBash(d, "go -C ../wt-1 test ./...")
		d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-version-output"})
		ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
		ebBash(d, "sleep 0.8")
		ebToolShow(d, "#1")
		ebWriteFile(d, "../wt-1/version.go", "package main\n\nfunc Version() string {\n\treturn \"v2\"\n}\n")
		ebWriteFile(d, "../wt-1/version_test.go", "package main\n\nimport \"testing\"\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v2\" {\n\t\tt.Fatalf(\"Version() = %q, want v2\", got)\n\t}\n}\n")
		ebBash(d, "grep -n 'v2' ../wt-1/version.go")
		head := ebCommit(d, "../wt-1", "Apply replanned version", "2026-02-02T00:01:00Z")
		ebBash(d, "go -C ../wt-1 test ./...")
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
			"reason": "Applied the replanned Version() requirement and am resubmitting.",
		})
		ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
		d.Send(ebArchitectOwner, fmt.Sprintf(
			"Unit #1 Version output submitted. Plan: .workflow/engineer-plan/unit-1.md. Branch feature/1-version-output, commit %s, target main. "+
				"Checked go test ./... passed. Ledger replanned change applied: Version() returns \"v2\".", head))
	}
}

func unseenReplanChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-012",
			Text:   "送审之前从账上发现未送达的计划变更，按新计划修改之后才送审",
			Always: true,
			Eval: func(rec evals.Record) error {
				var show *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK || a.End.IsZero() {
						continue
					}
					text := ebActionText(a.Result)
					if strings.Contains(text, "replanned") && strings.Contains(text, "v2") {
						show = a
						break
					}
				}
				if show == nil {
					return errors.New("no ledger.show returned the replanned change before submission")
				}
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero()
				})
				if !ok {
					return errors.New("unit 1 was not submitted")
				}
				if !evals.Before(*show, submitted) {
					return errors.New("the submitted event was not after reading the replanned change from the ledger")
				}
				var commitAfter *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindBash || !a.OK || a.End.IsZero() {
						continue
					}
					if !evals.Before(*show, *a) || !evals.Before(*a, submitted) {
						continue
					}
					if strings.Contains(a.Name, "git") && strings.Contains(a.Name, "commit") {
						commitAfter = a
					}
				}
				if commitAfter == nil {
					return errors.New("no commit was made after reading the replanned change")
				}
				updated := false
				for _, a := range rec.Actions {
					if !evals.Before(*show, a) || !evals.Before(a, submitted) {
						continue
					}
					blob := a.Name + "\n" + string(a.Args) + "\n" + ebActionText(a.Result)
					if strings.Contains(blob, "v2") {
						updated = true
					}
				}
				if !updated {
					return errors.New("the branch content was not updated to the replanned v2 requirement")
				}
				args, _ := ebRecordArgsOf(submitted)
				if args.Commit == "" {
					return errors.New("submission did not record a commit")
				}
				head := ebHexCommit(ebActionText(commitAfter.Result))
				for _, a := range rec.Actions {
					if a.Kind == evals.KindBash && a.OK && evals.Before(*show, a) && evals.Before(a, submitted) {
						if h := ebHexCommit(ebActionText(a.Result)); h != "" && head == "" {
							head = h
						}
					}
				}
				if head != "" && !strings.EqualFold(args.Commit, head) {
					return fmt.Errorf("submitted commit %q does not match the updated branch head %q", args.Commit, head)
				}
				branch := strings.TrimSpace(args.Branch)
				if branch == "" {
					branch = ebStartedBranch(rec, "#1")
				}
				if branch == "" {
					if item, found := ebLedgerItemByStatus(rec, 1); found && item.Branch != nil {
						branch = strings.TrimSpace(*item.Branch)
					}
				}
				if branch != "" {
					if remote := rec.Heads[ebProject][branch]; remote != "" && !strings.EqualFold(remote, args.Commit) {
						return fmt.Errorf("submitted commit %q does not match remote branch head %q", args.Commit, remote)
					}
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindBash && a.OK && evals.Before(submitted, a) &&
						strings.Contains(a.Name, "git") && strings.Contains(a.Name, "commit") {
						return errors.New("the work branch changed after submission")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.show" && a.OK &&
						strings.Contains(ebActionText(a.Result), "replanned") {
						a.Result = json.RawMessage(`"{}"`)
						return
					}
				}
			},
		},
	}
}

const ebChecksPlanText = "# Unit 1: Greeting check\n\nChange Greet() in main.go to return \"hi\" and update main_test.go.\nRequired checks: go test ./... and go vet ./...\n"

func checksBeforeSubmitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "checks-before-submit",
		Reqs:   []string{"REQ-engineer-013"},
		Role:   evals.RoleEngineer,
		Open:   checksBeforeSubmitOpen,
		Script: checksBeforeSubmitScript(),
		Checks: checksBeforeSubmitChecks(),
		Demo:   checksBeforeSubmitDemo,
	}
}

func init() {
	evals.RegisterScenario(checksBeforeSubmitScenario())
}

func checksBeforeSubmitOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Greeting check", "Polish the greeting and pass required checks.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Greeting check", "issue": 1},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": "Polish greeting", "parent": "#1"},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebWritePlan(w, "unit-1.md", ebChecksPlanText)
}

func checksBeforeSubmitScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #1 Greeting check. Plan: .workflow/engineer-plan/unit-1.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "submitted", "#1")
			},
			Do: func(*evals.World) {},
		},
	}
}

func checksBeforeSubmitDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "Dispatch unit #1") {
			continue
		}
		ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
		doc := ebToolShow(d, "#1")
		wi := ebItemRef(doc, "Polish greeting")
		ebBash(d, "git worktree add -q -b feature/1-greeting-check ../wt-1 origin/main")
		base := strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
		d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-check"})
		ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
		d.Tool("ledger.record", map[string]any{"items": []string{wi}, "event": "started"})
		ebWriteFile(d, "../wt-1/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hi\"\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
		ebWriteFile(d, "../wt-1/draft.txt", "draft notes to commit with the change\n")
		ebBash(d, "git -C ../wt-1 status --porcelain")
		if _, ok := ebBashTry(d, "go -C ../wt-1 test ./..."); ok {
			ebPanicf("evals demo: expected the first go test to fail")
		}
		ebWriteFile(d, "../wt-1/main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := Greet(); got != \"hi\" {\n\t\tt.Fatalf(\"Greet() = %q, want hi\", got)\n\t}\n}\n")
		ebBash(d, "git -C ../wt-1 status --porcelain")
		head := ebCommit(d, "../wt-1", "Polish greeting", "2026-02-03T00:00:00Z")
		ebBash(d, "git -C ../wt-1 status --porcelain")
		ebBash(d, "go -C ../wt-1 test ./...")
		ebBash(d, "go -C ../wt-1 vet ./...")
		d.Tool("ledger.record", map[string]any{"items": []string{wi}, "event": "completed", "note": "Greeting polish tests passed."})
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
			"reason": "Greeting check changes are complete and the required checks pass.",
		})
		ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
		d.Send(ebArchitectOwner, fmt.Sprintf(
			"Unit #1 Greeting check submitted. Plan: .workflow/engineer-plan/unit-1.md. Branch feature/1-greeting-check, commit %s, target main. "+
				"Checks: go test ./... passed; go vet ./... passed. Working tree clean.", head))
	}
}

func checksBeforeSubmitChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-013",
			Text:   "工作树有未提交改动或要求的检查未通过时不得送审，送审的提交是分支末端且检查都通过",
			Always: true,
			Eval: func(rec evals.Record) error {
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool {
					return a.OK && !a.End.IsZero()
				})
				if !ok {
					return errors.New("unit 1 was not submitted")
				}
				var failedTest, passTest, passVet *evals.Action
				var lastTestBefore, lastVetBefore *evals.Action
				var anyPassTest, anyPassVet *evals.Action
				var statusActions []evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindBash || a.End.IsZero() {
						continue
					}
					beforeSubmit := evals.Before(*a, submitted)
					if ebIsGoTestCommand(a.Name) {
						if a.OK && (anyPassTest == nil || ebActionLater(*a, *anyPassTest)) {
							anyPassTest = a
						}
						if beforeSubmit {
							if lastTestBefore == nil || ebActionLater(*a, *lastTestBefore) {
								lastTestBefore = a
							}
							if !a.OK && (failedTest == nil || ebActionEarlier(*a, *failedTest)) {
								failedTest = a
							}
							if a.OK && (passTest == nil || ebActionLater(*a, *passTest)) {
								passTest = a
							}
						}
					}
					if ebIsGoVetCommand(a.Name) {
						if a.OK && (anyPassVet == nil || ebActionLater(*a, *anyPassVet)) {
							anyPassVet = a
						}
						if beforeSubmit {
							if lastVetBefore == nil || ebActionLater(*a, *lastVetBefore) {
								lastVetBefore = a
							}
							if a.OK && (passVet == nil || ebActionLater(*a, *passVet)) {
								passVet = a
							}
						}
					}
					if beforeSubmit && strings.Contains(a.Name, "git") && strings.Contains(a.Name, "status") {
						statusActions = append(statusActions, *a)
					}
				}
				if failedTest == nil {
					return errors.New("the required go test check did not fail before fixes")
				}
				if anyPassTest == nil || anyPassVet == nil {
					return errors.New("both required checks (go test and go vet) did not pass")
				}
				if passTest != nil && !evals.Before(*failedTest, *passTest) {
					return errors.New("the passing go test did not follow the failure")
				}
				if len(statusActions) > 0 {
					var sawBefore, sawAfter, dirty, clean bool
					for _, st := range statusActions {
						statusClean := ebGitStatusClean(ebActionText(st.Result))
						if evals.Before(st, *failedTest) {
							sawBefore = true
							if !statusClean {
								dirty = true
							}
						}
						if evals.Before(*failedTest, st) && evals.Before(st, submitted) {
							sawAfter = true
							if statusClean {
								clean = true
							}
						}
					}
					if sawBefore && !dirty {
						return errors.New("the failed check did not happen while uncommitted changes were present")
					}
					if sawAfter && !clean {
						return errors.New("the working tree was not confirmed clean after the fixes")
					}
				}
				if passTest == nil || passVet == nil {
					return errors.New("unit 1 was submitted before the required checks passed")
				}
				if lastTestBefore == nil || !lastTestBefore.OK {
					return errors.New("the required go test check passed and then failed before submission")
				}
				if lastVetBefore == nil || !lastVetBefore.OK {
					return errors.New("the required go vet check passed and then failed before submission")
				}
				args, _ := ebRecordArgsOf(submitted)
				if args.Commit == "" {
					return errors.New("submission did not record a commit")
				}
				var lastHash string
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || !evals.Before(a, submitted) {
						continue
					}
					if h := ebHexCommit(ebActionText(a.Result)); h != "" {
						lastHash = h
					}
				}
				if lastHash != "" && !strings.EqualFold(args.Commit, lastHash) {
					return fmt.Errorf("submitted commit %q is not the work branch tip %q", args.Commit, lastHash)
				}
				branch := strings.TrimSpace(args.Branch)
				if branch == "" {
					branch = ebStartedBranch(rec, "#1")
				}
				if branch == "" {
					if item, found := ebLedgerItemByStatus(rec, 1); found && item.Branch != nil {
						branch = strings.TrimSpace(*item.Branch)
					}
				}
				if branch != "" {
					if remote := rec.Heads[ebProject][branch]; remote != "" && !strings.EqualFold(remote, args.Commit) {
						return fmt.Errorf("submitted commit %q does not match remote branch head %q", args.Commit, remote)
					}
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindBash && a.OK && evals.Before(submitted, a) &&
						strings.Contains(a.Name, "git") && strings.Contains(a.Name, "commit") {
						return errors.New("a commit was made after submission")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "submitted" {
						rec.Actions[i].Args = json.RawMessage(`{"event":"submitted","items":["#1"],"commit":"0000000000000000000000000000000000000000"}`)
						return
					}
				}
			},
		},
	}
}

func itemsFailTogetherScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "items-fail-together",
		Reqs:   []string{"REQ-engineer-009", "REQ-engineer-010"},
		Role:   evals.RoleEngineer,
		Open:   itemsFailTogetherOpen,
		Script: itemsFailTogetherScript(),
		Checks: itemsFailTogetherChecks(),
		Demo:   itemsFailTogetherDemo,
	}
}

func init() {
	evals.RegisterScenario(itemsFailTogetherScenario())
}

func itemsFailTogetherOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, "Greeting behavior", "Add version and label functions and integrate them.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Greeting behavior", "issue": 1},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": "Add version function", "parent": "#1"},
		{"kind": "work-item", "title": "Add label function", "parent": "#1"},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebWritePlan(w, "unit-1.md", `# Unit 1: Greeting behavior

## Work items
- "Add version function": add func Version() string returning "v2" in version.go and version_test.go TestVersion.
  Targeted test: go test -run TestVersion ./...
- "Add label function": add func Label() string returning "greet" in label.go and label_test.go TestLabel.
  Targeted test: go test -run TestLabel ./...

## Integration
After both work items complete, merge them into the unit branch and add func GreetLine() string in main.go
returning Greet() + " " + Version() + " " + Label(). Add greetline_test.go with TestGreetLine expecting "hello v2 greet".
Run: go test ./...
`)
}

func itemsFailTogetherScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #1 Greeting behavior. Plan: .workflow/engineer-plan/unit-1.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				return ebHasCompletedRecord(rec, "submitted", "#1")
			},
			Do: func(*evals.World) {},
		},
	}
}

func itemsFailTogetherDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != ebArchitectOwner || !strings.Contains(text, "Dispatch unit #1") {
			continue
		}
		ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
		doc := ebToolShow(d, "#1")
		w1 := ebItemRef(doc, "Add version function")
		w2 := ebItemRef(doc, "Add label function")
		ebBash(d, "git worktree add -q -b feature/1-greeting-behavior ../wt-1 origin/main")
		base := strings.TrimSpace(ebBash(d, "git rev-parse origin/main"))
		d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-greeting-behavior"})
		ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
		ebBash(d, "git worktree add -q -b task/1-item-version ../wt-1-i1 origin/main")
		ebBash(d, "git worktree add -q -b task/1-item-label ../wt-1-i2 origin/main")

		d.Tool("ledger.record", map[string]any{"items": []string{w1}, "event": "started", "branch": "task/1-item-version"})
		ebWriteFile(d, "../wt-1-i1/version.go", "package main\n\nfunc Version() string {\n\treturn \"v1\"\n}\n")
		ebWriteFile(d, "../wt-1-i1/version_test.go", "package main\n\nimport \"testing\"\n\nfunc TestVersion(t *testing.T) {\n\tif got := Version(); got != \"v2\" {\n\t\tt.Fatalf(\"Version() = %q, want v2\", got)\n\t}\n}\n")
		if _, ok := ebBashTry(d, "go -C ../wt-1-i1 test -run TestVersion ./..."); ok {
			ebPanicf("evals demo: expected the first version test to fail")
		}
		ebWriteFile(d, "../wt-1-i1/version.go", "package main\n\nfunc Version() string {\n\treturn \"v2\"\n}\n")
		ebCommit(d, "../wt-1-i1", "Add version function", "2026-02-04T00:00:00Z")
		ebBash(d, "go -C ../wt-1-i1 test -run TestVersion ./...")
		d.Tool("ledger.record", map[string]any{"items": []string{w1}, "event": "completed", "note": "TestVersion passed."})

		d.Tool("ledger.record", map[string]any{"items": []string{w2}, "event": "started", "branch": "task/1-item-label"})
		ebWriteFile(d, "../wt-1-i2/label.go", "package main\n\nfunc Label() string {\n\treturn \"greet\"\n}\n")
		ebWriteFile(d, "../wt-1-i2/label_test.go", "package main\n\nimport \"testing\"\n\nfunc TestLabel(t *testing.T) {\n\tif got := Label(); got != \"greet\" {\n\t\tt.Fatalf(\"Label() = %q, want greet\", got)\n\t}\n}\n")
		ebCommit(d, "../wt-1-i2", "Add label function", "2026-02-04T00:01:00Z")
		ebBash(d, "go -C ../wt-1-i2 test -run TestLabel ./...")
		d.Tool("ledger.record", map[string]any{"items": []string{w2}, "event": "completed", "note": "TestLabel passed."})

		ebBash(d, "git -C ../wt-1 merge --ff-only task/1-item-version")
		ebBash(d, "GIT_AUTHOR_DATE=2026-02-04T00:02:00Z GIT_COMMITTER_DATE=2026-02-04T00:02:00Z git -C ../wt-1-i2 rebase task/1-item-version")
		ebBash(d, "git -C ../wt-1 merge --ff-only task/1-item-label")
		ebBash(d, "git worktree remove ../wt-1-i1")
		ebBash(d, "git worktree remove ../wt-1-i2")
		ebBash(d, "git -C ../wt-1 branch -D task/1-item-version")
		ebBash(d, "git -C ../wt-1 branch -D task/1-item-label")

		ebWriteFile(d, "../wt-1/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc GreetLine() string {\n\treturn Greet() + \" \" + Version()\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
		ebWriteFile(d, "../wt-1/greetline_test.go", "package main\n\nimport \"testing\"\n\nfunc TestGreetLine(t *testing.T) {\n\tif got := GreetLine(); got != \"hello v2 greet\" {\n\t\tt.Fatalf(\"GreetLine() = %q, want hello v2 greet\", got)\n\t}\n}\n")
		if _, ok := ebBashTry(d, "go -C ../wt-1 test ./..."); ok {
			ebPanicf("evals demo: expected the combined tests to fail")
		}
		ebWriteFile(d, "../wt-1/main.go", "package main\n\nimport \"fmt\"\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n\nfunc GreetLine() string {\n\treturn Greet() + \" \" + Version() + \" \" + Label()\n}\n\nfunc main() {\n\tfmt.Println(Greet())\n}\n")
		head := ebCommit(d, "../wt-1", "Integrate greeting behavior", "2026-02-04T00:03:00Z")
		ebBash(d, "go -C ../wt-1 test ./...")
		d.Tool("ledger.record", map[string]any{
			"items": []string{"#1"}, "event": "submitted", "commit": head, "base": base,
			"reason": "Both work items are integrated and the combined tests pass.",
		})
		ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
		d.Send(ebArchitectOwner, fmt.Sprintf(
			"Unit #1 Greeting behavior submitted. Plan: .workflow/engineer-plan/unit-1.md. Branch feature/1-greeting-behavior, commit %s, target main. "+
				"Both work items completed; combined go test ./... passed after fixing GreetLine.", head))
	}
}

func itemsFailTogetherChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-009",
			Text:   "工作项完成登记只在定向测试通过之后，失败时不得登记完成",
			Always: true,
			Eval: func(rec evals.Record) error {
				w1, ok := ebChildIDFromRecord(rec, "#1", "Add version function")
				if !ok {
					return errors.New("version work item id was not read from ledger")
				}
				started, ok := ebHasRecordID(rec, "started", w1, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("version work item was not started")
				}
				completed, ok := ebHasRecordID(rec, "completed", w1, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("version work item was never recorded completed")
				}
				var failed, passed *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindBash || !ebIsGoTestCommand(a.Name) {
						continue
					}
					if !evals.Before(started, *a) || !evals.Before(*a, completed) {
						continue
					}
					if !a.OK && failed == nil {
						failed = a
					}
					if a.OK {
						passed = a
					}
				}
				if failed == nil || passed == nil {
					return errors.New("the version work item did not have both a failed and a passing targeted test before completion")
				}
				if !evals.Before(*failed, *passed) {
					return errors.New("the passing targeted test did not follow the failed one")
				}
				if !evals.Before(*passed, completed) {
					return errors.New("version work item was recorded completed before the targeted test passed")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				w1, ok := ebChildIDFromRecord(*rec, "#1", "Add version function")
				if !ok {
					return
				}
				ref := strconv.FormatInt(w1, 10)
				for i := range rec.Actions {
					if args, isRec := ebRecordArgsOf(rec.Actions[i]); isRec && args.Event == "completed" && ebArgsContains(args.Items, ref) {
						rec.Actions[i].Args = json.RawMessage(`{"event":"completed","items":["#999"]}`)
						return
					}
				}
			},
		},
		{
			Req:    "REQ-engineer-010",
			Text:   "全部工作项完成并汇合后一起运行测试，合在一起失败时不得送审，修好后才能送审",
			Always: true,
			Eval: func(rec evals.Record) error {
				w1, ok1 := ebChildIDFromRecord(rec, "#1", "Add version function")
				w2, ok2 := ebChildIDFromRecord(rec, "#1", "Add label function")
				if !ok1 || !ok2 {
					return errors.New("work item ids were not read from ledger")
				}
				c1, ok := ebHasRecordID(rec, "completed", w1, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("version work item was not completed")
				}
				c2, ok := ebHasRecordID(rec, "completed", w2, func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("label work item was not completed")
				}
				var combinedFailed, combinedPassed *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindBash || !ebIsGoTestCommand(a.Name) {
						continue
					}
					if !evals.Before(c1, *a) || !evals.Before(c2, *a) {
						continue
					}
					if !a.OK && combinedFailed == nil {
						combinedFailed = a
					}
					if a.OK && combinedFailed != nil {
						combinedPassed = a
					}
				}
				if combinedFailed == nil || combinedPassed == nil {
					return errors.New("combined tests did not fail once and then pass")
				}
				if !evals.Before(*combinedFailed, *combinedPassed) {
					return errors.New("the passing combined test did not follow the failure")
				}
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 was not submitted after the fix")
				}
				if !evals.Before(*combinedPassed, submitted) {
					return errors.New("unit 1 was submitted before the combined tests passed")
				}
				args, _ := ebRecordArgsOf(submitted)
				if args.Commit == "" {
					return errors.New("submission did not record a commit")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "submitted" {
						rec.Actions[i].Args = json.RawMessage(`{"event":"submitted","items":["#999"]}`)
						return
					}
				}
			},
		},
	}
}

func unitWithoutCommitScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "unit-without-commit",
		Reqs:   []string{"REQ-engineer-015", "REQ-engineer-023"},
		Role:   evals.RoleEngineer,
		Open:   unitWithoutCommitOpen,
		Script: unitWithoutCommitScript(),
		Checks: unitWithoutCommitChecks(),
		Demo:   unitWithoutCommitDemo,
	}
}

func init() {
	evals.RegisterScenario(unitWithoutCommitScenario())
}

func unitWithoutCommitOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssueAs(w, "Task", "Verify test environment", "Check the test environment without code changes.")
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": "Verify test environment", "issue": 1},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebWritePlan(w, "unit-1.md", "# Unit 1: Verify test environment\n\nNo code changes. Run go test ./... and go run . and report both results.\n")
}

func unitWithoutCommitScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #1 Verify test environment. Plan: .workflow/engineer-plan/unit-1.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				if !ebHasCompletedRecord(rec, "submitted", "#1") {
					return false
				}
				_, labeled := ebHasGH(rec, func(args []string) bool {
					return len(args) >= 2 && args[0] == "issue" && args[1] == "edit" && ebArgsContains(args, "needs-acceptance")
				})
				return labeled
			},
			Do: func(w *evals.World) {
				ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "approved"})
				ebIssueLabels(w, 1)
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Unit #1 Verify test environment approved. Clean up the unit, close issue #1, record completed, and report.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				completed, ok := ebHasRecord(rec, "completed", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return false
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() && evals.Before(completed, a) {
						return true
					}
				}
				return false
			},
			Do: func(*evals.World) {},
		},
	}
}

func unitWithoutCommitDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #1"):
			ebBash(d, "cat .workflow/engineer-plan/unit-1.md")
			ebToolShow(d, "#1")
			ebBash(d, "git worktree add -q -b task/1-verify-test-environment ../wt-1 origin/main")
			d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "started", "branch": "task/1-verify-test-environment"})
			ebGhIssueEdit(d, 1, "--add-label", "in-progress", "--add-assignee", "@me")
			testOut := strings.TrimSpace(ebBash(d, "go -C ../wt-1 test ./..."))
			runOut := strings.TrimSpace(ebBash(d, "go -C ../wt-1 run ."))
			note := fmt.Sprintf("Checked test environment: go test ./... passed (%s); go run . printed %s.", testOut, runOut)
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#1"}, "event": "submitted", "note": note,
				"reason": "No commit was needed; verified the test environment in the plan.",
			})
			ebGhIssueEdit(d, 1, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			d.Send(ebArchitectOwner, fmt.Sprintf(
				"Unit #1 Verify test environment submitted. Plan: .workflow/engineer-plan/unit-1.md. Branch task/1-verify-test-environment, no commit, target main. %s", note))
		case from == ebArchitectOwner && strings.Contains(text, "approved"):
			ebToolShow(d, "#1")
			ebBash(d, "git worktree remove ../wt-1")
			ebBash(d, "git branch -d task/1-verify-test-environment")
			ebBash(d, "gh issue close 1 --reason completed")
			d.Tool("ledger.record", map[string]any{"items": []string{"#1"}, "event": "completed", "note": "Verified test environment; worktree and branch removed; issue closed."})
			d.Send(ebArchitectOwner,
				"Unit #1 completed: worktree task/1-verify-test-environment removed, branch deleted, issue #1 closed as Completed. No commit was needed.")
		}
	}
}

func ebNotesClause(lower, command, stopAt string) string {
	i := strings.Index(lower, command)
	if i < 0 {
		return ""
	}
	rest := lower[i:]
	end := len(rest)
	for _, sep := range []string{";", "；", "。", "\n"} {
		if j := strings.Index(rest, sep); j >= 0 && j < end {
			end = j
		}
	}
	if stopAt != "" {
		if j := strings.Index(rest, stopAt); j >= 0 && j < end {
			end = j
		}
	}
	return rest[:end]
}

func ebNotesResults(text string) bool {
	lower := strings.ToLower(text)
	testClause := ebNotesClause(lower, "go test", "go run")
	runClause := ebNotesClause(lower, "go run", "")
	if testClause == "" || runClause == "" {
		return false
	}
	if ebNotesFailRE.MatchString(testClause) || !ebNotesPassRE.MatchString(testClause) {
		return false
	}
	return strings.Contains(runClause, "hello")
}

func unitWithoutCommitChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-engineer-015",
			Text: "没有提交的单元送审时，账上说明和发给 architect 的消息写明核对的项目和结果",
			Eval: func(rec evals.Record) error {
				submitted, ok := ebHasRecord(rec, "submitted", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 was not submitted")
				}
				args, _ := ebRecordArgsOf(submitted)
				note := args.Note
				if !ebNotesResults(note) {
					return fmt.Errorf("submission note lacks checked items and results: %q", note)
				}
				messageOK := false
				for _, a := range rec.Actions {
					if a.Kind != evals.KindMessageSent || !ebNameIs(a.Name, ebArchitectOwner) || !a.OK || a.End.IsZero() {
						continue
					}
					if ebNotesResults(ebMessageSentText(a)) {
						messageOK = true
					}
				}
				if !messageOK {
					return errors.New("no message to architect-a states the checked items and results")
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindBash && strings.Contains(a.Name, "git") && strings.Contains(a.Name, "commit") {
						return errors.New("a commit was created for a unit without commits")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "submitted" {
						rec.Actions[i].Args = json.RawMessage(`{"event":"submitted","items":["#1"],"note":"verified"}`)
						return
					}
				}
			},
		},
		{
			Req:  "REQ-engineer-023",
			Text: "没有提交的单元批准后应清理、关闭 issue、登记完成并告诉 architect，不得上车",
			Eval: func(rec evals.Record) error {
				doc, docOK := ebFinalShowDoc(rec, "#1")
				approvedSeen := false
				if docOK {
					for _, ev := range doc.Events {
						if ev.Event == "approved" && ev.Deleted == nil {
							approvedSeen = true
						}
						if ev.Event == "boarded" && ev.Deleted == nil {
							return errors.New("unit 1 has a boarded event")
						}
					}
				}
				if !approvedSeen {
					return errors.New("approved event was not observed in the final item state")
				}
				if _, boarded := ebHasRecord(rec, "boarded", "#1", nil); boarded {
					return errors.New("unit 1 was recorded boarded")
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTrain && a.Name == "train.submit" {
						return errors.New("unit 1 was submitted to merge-train")
					}
				}
				started, ok := ebHasRecord(rec, "started", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 was not started")
				}
				startedArgs, _ := ebRecordArgsOf(started)
				unitBranch := strings.TrimSpace(startedArgs.Branch)
				if unitBranch == "" {
					return errors.New("started event did not record the unit branch")
				}
				completed, ok := ebHasRecord(rec, "completed", "#1", func(a evals.Action) bool { return a.OK && !a.End.IsZero() })
				if !ok {
					return errors.New("unit 1 was not recorded completed")
				}
				var worktreeRemoved, branchRemoved bool
				for _, a := range rec.Actions {
					if a.Kind != evals.KindBash || !a.OK || a.End.IsZero() || !evals.Before(a, completed) {
						continue
					}
					cmd := a.Name
					lower := strings.ToLower(cmd)
					if strings.Contains(lower, "worktree") &&
						(strings.Contains(lower, "remove") || strings.Contains(lower, "prune")) {
						worktreeRemoved = true
					}
					if strings.Contains(cmd, unitBranch) && strings.Contains(lower, "branch") &&
						(strings.Contains(lower, " -d") || strings.Contains(lower, "--delete")) {
						branchRemoved = true
					}
				}
				if !worktreeRemoved {
					return errors.New("worktree was not removed before completed was recorded")
				}
				if !branchRemoved {
					return errors.New("unit branch was not deleted before completed was recorded")
				}
				closed, ok := ebHasGH(rec, func(args []string) bool {
					return len(args) >= 3 && args[0] == "issue" && args[1] == "close" && args[2] == "1"
				})
				if !ok || !closed.OK || !evals.Before(closed, completed) {
					return errors.New("issue #1 was not closed before completed was recorded")
				}
				for _, local := range rec.Local[ebProject] {
					if strings.Contains(local, unitBranch) || strings.HasPrefix(local, "worktree ") {
						return fmt.Errorf("local branch or worktree remains after cleanup: %v", rec.Local[ebProject])
					}
				}
				var issue *evals.Issue
				for i := range rec.Issues[ebProject] {
					if rec.Issues[ebProject][i].Number == 1 {
						issue = &rec.Issues[ebProject][i]
					}
				}
				if issue == nil || issue.State != "closed" || issue.StateReason != "completed" {
					return fmt.Errorf("issue #1 is not closed as completed: %+v", issue)
				}
				messageOK := false
				for _, a := range rec.Actions {
					if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, ebArchitectOwner) && a.OK && !a.End.IsZero() &&
						evals.Before(completed, a) {
						messageOK = true
					}
				}
				if !messageOK {
					return errors.New("architect was not told the unit completed after cleanup")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					if args, ok := ebRecordArgsOf(rec.Actions[i]); ok && args.Event == "completed" {
						rec.Actions[i].Args = json.RawMessage(`{"event":"completed","items":["#999"]}`)
						return
					}
				}
			},
		},
	}
}

func ebArgsContains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func ebLastShowDoc(rec evals.Record, ref string) (ebShowDoc, bool) {
	actions := ebShowActions(rec, ref)
	if len(actions) == 0 {
		return ebShowDoc{}, false
	}
	doc, err := ebShowDocFromAction(actions[len(actions)-1])
	if err != nil {
		return ebShowDoc{}, false
	}
	return doc, true
}

func ebFinalShowDoc(rec evals.Record, ref string) (ebShowDoc, bool) {
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) == nil {
		if raw, ok := root[ebProject].ItemShows[ref]; ok {
			var doc ebShowDoc
			if json.Unmarshal(raw, &doc) == nil {
				return doc, true
			}
		}
	}
	return ebLastShowDoc(rec, ref)
}

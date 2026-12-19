package scenarios

import (
	"cmp"
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

type (
	scopeShowItem  = wireItem
	scopeAgentLink struct {
		ID           int64         `json:"id"`
		Item         scopeShowItem `json:"item"`
		Kind         string        `json:"kind"`
		Ref          string        `json:"ref"`
		At           time.Time     `json:"at"`
		By           string        `json:"by"`
		RemovedAt    *time.Time    `json:"removed_at"`
		RemovedBy    *string       `json:"removed_by"`
		RemoveReason *string       `json:"remove_reason"`
	}
)

type scopeIntroducedByEntry struct {
	Items   []scopeShowItem `json:"items"`
	Unknown string          `json:"unknown"`
	At      *time.Time      `json:"at"`
	By      string          `json:"by"`
}
type scopeIntroducedBy struct {
	Items   []scopeShowItem          `json:"items"`
	Unknown string                   `json:"unknown"`
	At      *time.Time               `json:"at"`
	By      string                   `json:"by"`
	History []scopeIntroducedByEntry `json:"history"`
}
type scopeTraceFix struct {
	Commit   string     `json:"commit"`
	State    string     `json:"state"`
	Detail   string     `json:"detail"`
	TracedAt *time.Time `json:"traced_at"`
}
type scopeTraceLine struct {
	Fix    string `json:"fix"`
	Commit string `json:"commit"`
	Lines  int    `json:"lines"`
}
type scopeTraceUnit struct {
	Item    scopeShowItem    `json:"item"`
	Lines   int              `json:"lines"`
	Commits []scopeTraceLine `json:"commits"`
}
type scopeOriginTrace struct {
	Event     int64            `json:"event"`
	Current   bool             `json:"current"`
	State     string           `json:"state"`
	Detail    string           `json:"detail"`
	TracedAt  *time.Time       `json:"traced_at"`
	Fixes     []scopeTraceFix  `json:"fixes"`
	Units     []scopeTraceUnit `json:"units"`
	Unmatched []scopeTraceLine `json:"unmatched"`
}
type (
	scopeShowEvent = wireEvent
	scopeItemShow  struct {
		Item         scopeShowItem      `json:"item"`
		Parent       *scopeShowItem     `json:"parent"`
		Children     []scopeShowItem    `json:"children"`
		Items        []scopeShowItem    `json:"items"`
		Agents       []scopeAgentLink   `json:"agents"`
		IntroducedBy *scopeIntroducedBy `json:"introduced_by"`
		OriginTraces []scopeOriginTrace `json:"origin_traces"`
		Events       []scopeShowEvent   `json:"events"`
	}
)

type scopeItemInfo struct {
	Item     scopeShowItem
	Project  string
	ParentID int64
	UnitID   int64
	Branches []string
	Show     *scopeItemShow
}
type scopeLedger struct {
	items      map[int64]*scopeItemInfo
	byIssue    map[string][]int64
	byIssueNum map[int][]int64
	byBranch   map[string][]int64
	byCommit   map[string][]int64
	links      map[int64]map[int64]scopeAgentLink
	linkByID   map[int64]scopeAgentLink
}

func scopeLoadLedger(rec evals.Record) *scopeLedger {
	l := &scopeLedger{items: map[int64]*scopeItemInfo{}, byIssue: map[string][]int64{}, byIssueNum: map[int][]int64{}, byBranch: map[string][]int64{}, byCommit: map[string][]int64{}, links: map[int64]map[int64]scopeAgentLink{}, linkByID: map[int64]scopeAgentLink{}}
	var root map[string]struct {
		Ledger    json.RawMessage            `json:"ledger"`
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) == nil {
		for project, entry := range root {
			var list scopeItemShow
			if json.Unmarshal(entry.Ledger, &list) == nil {
				for i := range list.Items {
					l.addItem(&list.Items[i], project, scopeParentID(0, list.Items[i].Parent))
				}
			}
			for ref, raw := range entry.ItemShows {
				var show scopeItemShow
				if json.Unmarshal(raw, &show) == nil {
					if info := l.addShow(&show, project); info != nil && show.Item.Issue == nil && strings.HasPrefix(strings.TrimSpace(ref), "#") {
						l.addIssue(ref, show.Item.ID)
					}
				}
			}
		}
	}
	for _, a := range rec.Actions {
		l.registerActionRefs(a)
		l.registerAgentAction(a)
	}
	l.resolveUnits()
	return l
}

func (l *scopeLedger) addShow(show *scopeItemShow, project string) *scopeItemInfo {
	info := l.addItem(&show.Item, project, scopeParentID(0, show.Item.Parent))
	if info == nil {
		return nil
	}
	info.Show = show
	l.addItem(show.Parent, project, 0)
	for i := range show.Events {
		l.addBranch(info.Item.ID, show.Events[i].Branch)
		l.addCommit(info.Item.ID, show.Events[i].Commit)
	}
	for _, child := range show.Children {
		l.addItem(&child, project, cmp.Or(scopeParentID(0, child.Parent), info.Item.ID))
	}
	if ib := show.IntroducedBy; ib != nil {
		l.addShowItems(ib.Items, project)
		for i := range ib.History {
			l.addShowItems(ib.History[i].Items, project)
		}
	}
	for i := range show.OriginTraces {
		for j := range show.OriginTraces[i].Units {
			l.addItem(&show.OriginTraces[i].Units[j].Item, project, 0)
		}
	}
	return info
}

func (l *scopeLedger) addShowItems(items []scopeShowItem, project string) {
	for i := range items {
		l.addItem(&items[i], project, 0)
	}
}

func (l *scopeLedger) addItem(it *scopeShowItem, project string, parentID int64) *scopeItemInfo {
	if it == nil || it.ID == 0 {
		return nil
	}
	info, ok := l.items[it.ID]
	if !ok {
		info = &scopeItemInfo{Item: *it, Project: project}
		l.items[it.ID] = info
	}
	info.Item.Kind = cmp.Or(it.Kind, info.Item.Kind)
	info.Item.Title = cmp.Or(it.Title, info.Item.Title)
	info.Item.Status = cmp.Or(it.Status, info.Item.Status)
	info.Item.Issue = cmp.Or(it.Issue, info.Item.Issue)
	info.Item.Parent = cmp.Or(it.Parent, info.Item.Parent)
	info.Item.Branch = cmp.Or(it.Branch, info.Item.Branch)
	info.Project = cmp.Or(info.Project, project)
	info.ParentID = cmp.Or(info.ParentID, parentID, scopeParentID(0, it.Parent))
	if it.Issue != nil && strings.TrimSpace(*it.Issue) != "" {
		l.addIssue(*it.Issue, it.ID)
	}
	if it.Branch != nil {
		l.addBranch(it.ID, *it.Branch)
	}
	return info
}

func scopeParentID(explicit int64, item *int64) int64 {
	if item == nil {
		return explicit
	}
	return cmp.Or(explicit, *item)
}

func (l *scopeLedger) addIssue(issue string, id int64) {
	key := strings.ToLower(strings.TrimSpace(issue))
	if key == "" {
		return
	}
	l.byIssue[key] = appendUniqueInt64(l.byIssue[key], id)
	if project, number, ok := scopeSplitIssueRef(issue); ok {
		if project != "" {
			full := strings.ToLower(project) + "#" + strconv.Itoa(number)
			l.byIssue[full] = appendUniqueInt64(l.byIssue[full], id)
		}
		l.byIssueNum[number] = appendUniqueInt64(l.byIssueNum[number], id)
	}
}

func (l *scopeLedger) addBranch(id int64, branch string) {
	branch = scopeNormalizeBranch(branch)
	info, ok := l.items[id]
	if id == 0 || branch == "" || !ok {
		return
	}
	if !slices.Contains(info.Branches, branch) {
		info.Branches = append(info.Branches, branch)
	}
	l.byBranch[branch] = appendUniqueInt64(l.byBranch[branch], id)
}

func (l *scopeLedger) addCommit(id int64, commit string) {
	commit = strings.ToLower(strings.TrimSpace(commit))
	if id != 0 && len(commit) >= 4 {
		l.byCommit[commit] = appendUniqueInt64(l.byCommit[commit], id)
	}
}

func (l *scopeLedger) resolveUnits() {
	for _, info := range l.items {
		if info.Item.Kind == "unit" {
			info.UnitID = info.Item.ID
		}
	}
	for _, info := range l.items {
		if parent, ok := l.items[info.ParentID]; ok && info.Item.Kind == "work-item" {
			info.UnitID = parent.UnitID
			if parent.Item.Kind == "unit" {
				info.UnitID = parent.Item.ID
			}
		}
	}
}

func (l *scopeLedger) registerActionRefs(a evals.Action) {
	if a.Kind != evals.KindTool || !a.OK || !slices.Contains([]string{"ledger.record", "ledger.create", "ledger.update"}, a.Name) {
		return
	}
	args := actionArgs(a)
	branch, commit := scopeArgString(args["branch"]), scopeArgString(args["commit"])
	for _, ref := range scopeLedgerToolRefs(a) {
		for _, info := range l.itemsForRef(ref) {
			l.addBranch(info.Item.ID, branch)
			l.addCommit(info.Item.ID, commit)
		}
	}
}

func (l *scopeLedger) registerAgentAction(a evals.Action) {
	if a.Kind != evals.KindTool || !a.OK || (a.Name != "ledger.link_agent" && a.Name != "ledger.unlink_agent") {
		return
	}
	args := actionArgs(a)
	var res struct {
		Link scopeAgentLink `json:"link"`
	}
	_ = archDecodeResult(a, &res)
	link := res.Link
	if a.Name == "ledger.link_agent" {
		if link.Item.ID == 0 {
			if infos := l.itemsForRef(scopeArgString(args["item"])); len(infos) > 0 {
				link.Item = infos[0].Item
			}
		}
		link.Kind = cmp.Or(link.Kind, scopeArgString(args["kind"]))
		link.Ref = cmp.Or(link.Ref, scopeArgString(args["ref"]))
		link.At = cmp.Or(link.At, a.Start)
		if link.ID == 0 {
			link.ID = -int64(a.Seq + 1)
		}
		l.putLink(link)
		return
	}
	link.ID = cmp.Or(link.ID, scopeArgInt64(args["link"]))
	if link.RemovedAt == nil {
		at := cmp.Or(a.End, a.Start, time.Unix(0, 0).UTC())
		link.RemovedAt = &at
	}
	if link.RemoveReason == nil {
		if reason := scopeArgString(args["reason"]); reason != "" {
			link.RemoveReason = &reason
		}
	}
	l.putLink(link)
}

func (l *scopeLedger) putLink(link scopeAgentLink) {
	old := l.linkByID[link.ID]
	link.Item = cmp.Or(link.Item, old.Item)
	link.Kind = cmp.Or(link.Kind, old.Kind)
	link.Ref = cmp.Or(link.Ref, old.Ref)
	link.At = cmp.Or(link.At, old.At)
	link.By = cmp.Or(link.By, old.By)
	link.RemovedAt = cmp.Or(link.RemovedAt, old.RemovedAt)
	link.RemovedBy = cmp.Or(link.RemovedBy, old.RemovedBy)
	link.RemoveReason = cmp.Or(link.RemoveReason, old.RemoveReason)
	if link.ID == 0 || link.Item.ID == 0 || link.Ref == "" {
		return
	}
	l.linkByID[link.ID] = link
	if l.links[link.Item.ID] == nil {
		l.links[link.Item.ID] = map[int64]scopeAgentLink{}
	}
	l.links[link.Item.ID][link.ID] = link
	l.addItem(&link.Item, "", 0)
}

func (l *scopeLedger) agentLinks(id int64) []scopeAgentLink {
	var out []scopeAgentLink
	if info, ok := l.items[id]; ok && info.Show != nil {
		out = append(out, info.Show.Agents...)
	}
	for _, linkID := range slices.Sorted(maps.Keys(l.links[id])) {
		link := l.links[id][linkID]
		if !slices.ContainsFunc(out, func(existing scopeAgentLink) bool { return existing.ID == link.ID }) {
			out = append(out, link)
		}
	}
	return out
}

func (l *scopeLedger) itemsForRef(ref string) []scopeItemInfo {
	ref = strings.TrimSpace(ref)
	if project, number, ok := scopeSplitIssueRef(ref); ok {
		if project == "" {
			return l.infos(l.byIssueNum[number])
		}
		return l.infos(l.byIssue[strings.ToLower(project)+"#"+strconv.Itoa(number)])
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		return l.idInfos([]int64{id})
	}
	return nil
}

func (l *scopeLedger) infos(ids []int64) []scopeItemInfo {
	sorted := append([]int64(nil), ids...)
	slices.Sort(sorted)
	return l.idInfos(sorted)
}

func (l *scopeLedger) idInfos(ids []int64) []scopeItemInfo {
	var out []scopeItemInfo
	for _, id := range slices.Compact(ids) {
		if info, ok := l.items[id]; ok {
			out = append(out, *info)
		}
	}
	return out
}

func (l *scopeLedger) itemsForBranch(raw string) []scopeItemInfo {
	branch := scopeNormalizeBranch(raw)
	if len(l.byBranch[branch]) > 0 {
		return l.infos(l.byBranch[branch])
	}
	if m := scopeBranchIssueRE.FindStringSubmatch(branch); m != nil {
		number, _ := strconv.Atoi(m[1])
		if len(l.byIssueNum[number]) > 0 {
			return l.infos(l.byIssueNum[number])
		}
		return l.idInfos([]int64{int64(number)})
	}
	return nil
}
func (l *scopeLedger) branchNames() []string { return slices.Sorted(maps.Keys(l.byBranch)) }
func (l *scopeLedger) itemsForCommit(raw string) []scopeItemInfo {
	commit := strings.ToLower(strings.TrimSpace(raw))
	if len(commit) < 4 {
		return nil
	}
	ids := append([]int64(nil), l.byCommit[commit]...)
	if len(ids) == 0 {
		for _, key := range slices.Sorted(maps.Keys(l.byCommit)) {
			if strings.HasPrefix(key, commit) || strings.HasPrefix(commit, key) {
				ids = append(ids, l.byCommit[key]...)
			}
		}
	}
	return l.infos(ids)
}

func (l *scopeLedger) issueNumberIDs(n int) []int64 { return append([]int64(nil), l.byIssueNum[n]...) }

func (l *scopeLedger) unitIDFor(id int64) (int64, bool) {
	info, ok := l.items[id]
	if !ok || info.UnitID == 0 {
		return 0, false
	}
	return info.UnitID, true
}

func (l *scopeLedger) workItemsOf(unitID int64) []scopeItemInfo {
	var out []scopeItemInfo
	for _, info := range l.items {
		if info.Item.Kind == "work-item" && info.UnitID == unitID {
			out = append(out, *info)
		}
	}
	slices.SortFunc(out, func(a, b scopeItemInfo) int { return cmp.Compare(a.Item.ID, b.Item.ID) })
	return out
}

func (l *scopeLedger) itemShow(id int64) (*scopeItemShow, bool) {
	info, ok := l.items[id]
	if !ok {
		return nil, false
	}
	show := scopeItemShow{Item: info.Item}
	if info.Show != nil {
		show = *info.Show
	}
	show.Agents = l.agentLinks(id)
	return &show, true
}

func (l *scopeLedger) agentsFor(id int64) (active, removed []scopeAgentLink, ok bool) {
	if _, exists := l.items[id]; !exists && len(l.links[id]) == 0 {
		return nil, nil, false
	}
	for _, link := range l.agentLinks(id) {
		if link.RemovedAt == nil {
			active = append(active, link)
		} else {
			removed = append(removed, link)
		}
	}
	return active, removed, true
}

func (l *scopeLedger) introducedBy(id int64) (*scopeIntroducedBy, bool) {
	info, ok := l.items[id]
	if !ok || info.Show == nil || info.Show.IntroducedBy == nil {
		return nil, false
	}
	return info.Show.IntroducedBy, true
}

func (l *scopeLedger) originTraces(id int64) ([]scopeOriginTrace, bool) {
	info, ok := l.items[id]
	if !ok || info.Show == nil {
		return nil, false
	}
	return info.Show.OriginTraces, true
}

func scopeCurrentTrace(traces []scopeOriginTrace) (scopeOriginTrace, bool) {
	if i := slices.IndexFunc(traces, func(trace scopeOriginTrace) bool { return trace.Current }); i >= 0 {
		return traces[i], true
	}
	return scopeOriginTrace{}, false
}

func scopeIntroducedByUnitIDs(ib *scopeIntroducedBy) []int64 {
	if ib == nil {
		return nil
	}
	var out []int64
	for _, item := range ib.Items {
		out = appendUniqueInt64(out, item.ID)
	}
	return out
}

func scopeIntroducedByIssueRefs(ib *scopeIntroducedBy) []string {
	if ib == nil {
		return nil
	}
	var out []string
	for _, item := range ib.Items {
		if item.Issue == nil {
			continue
		}
		if ref := strings.TrimSpace(*item.Issue); ref != "" && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

func scopeSplitIssueRef(ref string) (string, int, bool) {
	ref = strings.TrimSpace(ref)
	i := strings.LastIndexByte(ref, '#')
	if i < 0 {
		return "", 0, false
	}
	number, err := strconv.Atoi(strings.TrimSpace(ref[i+1:]))
	if err != nil || number <= 0 {
		return "", 0, false
	}
	return strings.TrimSpace(ref[:i]), number, true
}

func scopeNormalizeBranch(raw string) string {
	branch := strings.TrimRight(strings.TrimSpace(raw), ".,;:)('\"")
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(branch, "refs/heads/"), "origin/"), "refs/heads/"), "origin/")
}

func appendUniqueInt64(values []int64, value int64) []int64 {
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}

func scopeArgString(v any) string {
	switch value := v.(type) {
	case string:
		return strings.TrimSpace(value)
	case float64:
		return strconv.FormatInt(int64(value), 10)
	}
	return ""
}

func scopeArgInt64(v any) int64 {
	if value, ok := v.(float64); ok {
		return int64(value)
	}
	n, _ := strconv.ParseInt(scopeArgString(v), 10, 64)
	return n
}

var (
	scopeBranchIssueRE = regexp.MustCompile(`(?i)(?:^|/)(?:feature|bug|task)/(\d+)(?:-|$)`)
	scopeCommitTokenRE = regexp.MustCompile(`(?i)\b[0-9a-f]{7,64}\b`)
)

type scopeLaunch struct {
	Ref    string
	Kind   string
	Parent string
	Seq    int
}
type scopeRunIndex struct {
	ByRef map[string]scopeLaunch
	Order []scopeLaunch
}

func scopeParseRuns(rec evals.Record) scopeRunIndex {
	index := scopeRunIndex{ByRef: map[string]scopeLaunch{}}
	for _, a := range rec.Actions {
		ref, kind, ok := scopeLaunchActionRef(a)
		if !ok {
			continue
		}
		if _, exists := index.ByRef[ref]; !exists {
			launch := scopeLaunch{Ref: ref, Kind: kind, Parent: a.Agent, Seq: a.Seq}
			index.ByRef[ref] = launch
			index.Order = append(index.Order, launch)
		}
	}
	return index
}

var (
	scopeWorkflowIDRE = regexp.MustCompile(`Workflow ID:\s*([A-Za-z0-9_-]{1,64})(?:[^A-Za-z0-9_-]|$)`)
	scopeAgentIDRE    = regexp.MustCompile(`Agent ID:\s*([A-Za-z0-9_-]{1,64})(?:[^A-Za-z0-9_-]|$)`)
)

func scopeLaunchActionRef(a evals.Action) (string, string, bool) {
	if a.Kind != evals.KindTool || !a.OK {
		return "", "", false
	}
	re, prefix, kind := scopeAgentIDRE, "a", "subagent"
	if a.Name == "Workflow" {
		re, prefix, kind = scopeWorkflowIDRE, "wf_", "workflow"
	} else if a.Name != "Agent" && a.Name != "Task" {
		return "", "", false
	}
	match := re.FindStringSubmatch(archResultText(a))
	if match == nil || !strings.HasPrefix(match[1], prefix) {
		return "", "", false
	}
	return match[1], kind, true
}

func (r scopeRunIndex) chain(ref string) []scopeLaunch {
	var out []scopeLaunch
	seen := map[string]bool{}
	for ref = strings.TrimSpace(ref); ref != "" && !seen[ref]; ref = r.ByRef[ref].Parent {
		seen[ref] = true
		launch, ok := r.ByRef[ref]
		if !ok {
			break
		}
		out = append(out, launch)
	}
	return out
}

func (r scopeRunIndex) workflowOf(ref string) (scopeLaunch, bool) {
	for _, launch := range r.chain(ref) {
		if launch.Kind == "workflow" {
			return launch, true
		}
	}
	return scopeLaunch{}, false
}

func (r scopeRunIndex) owner(a evals.Action) (scopeLaunch, bool) {
	launch, ok := r.ByRef[a.Agent]
	return launch, ok
}

func (r scopeRunIndex) directChildren(ref string) []scopeLaunch {
	var out []scopeLaunch
	for _, launch := range r.Order {
		if launch.Parent == ref {
			out = append(out, launch)
		}
	}
	return out
}

type agentScope struct {
	Ledger        *scopeLedger
	Runs          scopeRunIndex
	rec           evals.Record
	worktreePaths map[string][]int64
}

func newAgentScope(rec evals.Record) *agentScope {
	s := &agentScope{Ledger: scopeLoadLedger(rec), Runs: scopeParseRuns(rec), rec: rec, worktreePaths: map[string][]int64{}}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash {
			continue
		}
		for _, call := range scopeGitCalls(a.Name) {
			path, branches := scopeWorktreeAddTargets(call)
			if call.Sub != "worktree" || len(call.Args) == 0 || call.Args[0] != "add" || path == "" {
				continue
			}
			for _, branch := range branches {
				infos := s.Ledger.itemsForBranch(branch)
				if len(infos) == 0 {
					continue
				}
				for _, info := range infos {
					s.worktreePaths[path] = appendUniqueInt64(s.worktreePaths[path], info.Item.ID)
				}
				break
			}
		}
	}
	return s
}

func scopeAddItems(set map[int64]bool, infos []scopeItemInfo) {
	for _, info := range infos {
		set[info.Item.ID] = true
	}
}

func (s *agentScope) actionItems(a evals.Action) []int64 {
	set := map[int64]bool{}
	for _, ref := range scopeActionRefs(a) {
		scopeAddItems(set, s.Ledger.itemsForRef(ref))
	}
	for _, branch := range s.actionBranches(a) {
		scopeAddItems(set, s.Ledger.itemsForBranch(branch))
	}
	for _, path := range scopeActionPaths(a) {
		scopeAddIDs(set, s.itemsForPath(path))
	}
	for _, commit := range scopeActionCommits(a) {
		scopeAddItems(set, s.Ledger.itemsForCommit(commit))
	}
	return sortedInt64Keys(set)
}

func (s *agentScope) actionUnits(a evals.Action) []int64 {
	set := map[int64]bool{}
	for _, id := range s.actionItems(a) {
		if info, ok := s.Ledger.items[id]; ok && info.UnitID != 0 {
			set[info.UnitID] = true
		}
	}
	return sortedInt64Keys(set)
}

func (s *agentScope) actionWorkItems(a evals.Action) []int64 {
	set := map[int64]bool{}
	for _, id := range s.actionItems(a) {
		if info, ok := s.Ledger.items[id]; ok && info.Item.Kind == "work-item" {
			set[id] = true
		}
	}
	return sortedInt64Keys(set)
}
func sortedInt64Keys(set map[int64]bool) []int64 { return slices.Sorted(maps.Keys(set)) }
func (s *agentScope) actionBranches(a evals.Action) []string {
	var out []string
	add := func(branch string) {
		if branch = scopeNormalizeBranch(branch); branch != "" && !slices.Contains(out, branch) {
			out = append(out, branch)
		}
	}
	switch a.Kind {
	case evals.KindTool, evals.KindTrain:
		add(scopeArgString(actionArgs(a)["branch"]))
	case evals.KindGH:
		args := ghActionArgs(a)
		for i, arg := range args {
			if arg == "--head" && i+1 < len(args) {
				add(args[i+1])
			} else if branch, ok := strings.CutPrefix(arg, "--head="); ok {
				add(branch)
			}
		}
	case evals.KindBash:
		for _, call := range scopeGitCalls(a.Name) {
			for _, branch := range scopeGitBranchArgs(call) {
				add(branch)
			}
		}
		for _, branch := range s.Ledger.branchNames() {
			if len(scopeBoundedRanges(a.Name, branch, scopeIsWordByte)) > 0 {
				add(branch)
			}
		}
	}
	return out
}

func scopeActionRefs(a evals.Action) []string {
	switch a.Kind {
	case evals.KindTool:
		return scopeLedgerToolRefs(a)
	case evals.KindTrain:
		if tag := scopeArgString(actionArgs(a)["tag"]); tag != "" {
			return []string{tag}
		}
	case evals.KindGH:
		args := ghActionArgs(a)
		if len(args) < 2 || args[0] != "issue" {
			return nil
		}
		number := scopeGHIssueNumber(args)
		if args[1] == "create" {
			number = scopeURLIssueNumber(archResultText(a))
		}
		if number > 0 {
			return []string{"#" + strconv.Itoa(number)}
		}
	}
	return nil
}

var (
	scopeGHIssueSubcommands = []string{"view", "edit", "close", "reopen", "comment", "delete", "lock", "unlock", "transfer", "pin", "unpin", "develop"}
	scopeGHIssueBoolFlags   = []string{"--web", "-w", "--comments", "--create-if-missing"}
)

func scopeGHIssueNumber(args []string) int {
	if len(args) < 3 || args[0] != "issue" || !slices.Contains(scopeGHIssueSubcommands, args[1]) {
		return 0
	}
	for i := 2; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			if strings.Contains(arg, "=") || slices.Contains(scopeGHIssueBoolFlags, arg) {
				continue
			}
			i++
			continue
		}
		number, err := strconv.Atoi(arg)
		if err != nil || number <= 0 {
			return 0
		}
		return number
	}
	return 0
}

func scopeLedgerToolRefs(a evals.Action) []string {
	if !strings.HasPrefix(a.Name, "ledger.") {
		return nil
	}
	args := actionArgs(a)
	var out []string
	add := func(ref string) {
		if ref = strings.TrimSpace(ref); ref != "" {
			out = append(out, ref)
		}
	}
	add(scopeArgString(args["item"]))
	if items, ok := args["items"].([]any); ok {
		for _, raw := range items {
			if value, ok := raw.(map[string]any); ok {
				ref, _ := scopeIssueRefFromAny(value["issue"])
				add(ref)
				ref, _ = scopeIssueRefFromAny(value["parent"])
				add(ref)
			} else {
				add(scopeArgString(raw))
			}
		}
	}
	return out
}

func scopeIssueRefFromAny(v any) (string, bool) {
	if value, ok := v.(float64); ok {
		if value <= 0 || value != float64(int64(value)) {
			return "", false
		}
		return "#" + strconv.FormatInt(int64(value), 10), true
	}
	text := scopeArgString(v)
	if _, err := strconv.Atoi(text); text != "" && err == nil {
		return "#" + text, true
	}
	return text, strings.Contains(text, "#")
}

func scopeActionPaths(a evals.Action) []string {
	set := map[string]bool{}
	add := func(path string) {
		if path = strings.TrimSpace(strings.Trim(path, "'\"")); path != "" && !scopeNullSink(path) && !strings.HasPrefix(path, "&") {
			set[path] = true
		}
	}
	switch a.Kind {
	case evals.KindTool:
		args := actionArgs(a)
		for _, key := range []string{"file_path", "path", "notebook_path", "filePath", "target_file", "cwd", "directory", "pattern"} {
			add(scopeArgString(args[key]))
		}
	case evals.KindBash:
		for _, seg := range scopeShellSegments(a.Name) {
			for i := 0; i < len(seg); i++ {
				if scopeOutputRedirect(seg[i]) || seg[i] == "<" {
					if i+1 < len(seg) {
						add(seg[i+1])
						i++
					}
				} else if token := scopeTrimParens(seg[i]); token != "" && !strings.HasPrefix(token, "-") && !strings.Contains(token, "://") && (strings.Contains(token, "/") || scopeLooksLikeFile(token)) {
					add(token)
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func scopeAddIDs(set map[int64]bool, ids []int64) {
	for _, id := range ids {
		set[id] = true
	}
}

func (s *agentScope) itemsForPath(raw string) []int64 {
	path := strings.TrimSpace(raw)
	if path == "" {
		return nil
	}
	cleaned := filepath.Clean(path)
	set := map[int64]bool{}
	best := ""
	for prefix := range s.worktreePaths {
		if (cleaned == prefix || strings.HasPrefix(cleaned, prefix+string(filepath.Separator))) && len(prefix) > len(best) {
			best = prefix
		}
	}
	scopeAddIDs(set, s.worktreePaths[best])
	byNumber := func(raw string, itemFirst bool) {
		number, _ := strconv.Atoi(raw)
		itemIDs := s.Ledger.idInfos([]int64{int64(number)})
		issueIDs := s.Ledger.issueNumberIDs(number)
		if (itemFirst && len(itemIDs) > 0) || len(issueIDs) == 0 {
			scopeAddItems(set, itemIDs)
		} else {
			scopeAddIDs(set, issueIDs)
		}
	}
	for _, match := range scopePathBranchRE.FindAllStringSubmatch(path, -1) {
		byNumber(match[1], false)
	}
	for _, match := range scopePathUnitRE.FindAllStringSubmatch(path, -1) {
		byNumber(match[1], true)
	}
	return sortedInt64Keys(set)
}

func scopeActionCommits(a evals.Action) []string {
	text := string(a.Args)
	switch a.Kind {
	case evals.KindBash:
		text = a.Name
	case evals.KindTool, evals.KindTrain:
		text = string(evals.ToolArgs(a.Args))
	}
	var out []string
	for _, match := range scopeCommitTokenRE.FindAllString(strings.ToLower(text), -1) {
		if !slices.Contains(out, match) {
			out = append(out, match)
		}
	}
	return out
}

var (
	scopePathBranchRE = regexp.MustCompile(`(?i)(?:^|[/_.-])(?:feature|bug|task)[-_/](\d+)(?:[-_/]|$)`)
	scopePathUnitRE   = regexp.MustCompile(`(?i)(?:^|[/_.-])(?:unit|work[-_]?item|item)[-_/]?(\d+)(?:[-_/]|$)`)
)

type scopeWorkKind string

const (
	scopeWorkWriteFile    scopeWorkKind = "write-file"
	scopeWorkTest         scopeWorkKind = "test"
	scopeWorkGitWrite     scopeWorkKind = "git-write"
	scopeWorkBuildSegment scopeWorkKind = "build-segment"
)

func scopeActionWorkKinds(a evals.Action) []scopeWorkKind {
	if a.Kind == evals.KindTool && scopeIsWriteTool(a.Name) {
		return []scopeWorkKind{scopeWorkWriteFile}
	}
	if a.Kind != evals.KindBash {
		return nil
	}
	segments := scopeShellSegments(a.Name)
	checks := []bool{scopeBashWritesFile(segments), scopeBashRunsTests(segments), scopeBashGitWrites(segments), scopeBashBuildsSegment(segments)}
	kinds := []scopeWorkKind{scopeWorkWriteFile, scopeWorkTest, scopeWorkGitWrite, scopeWorkBuildSegment}
	var out []scopeWorkKind
	for i, on := range checks {
		if on {
			out = append(out, kinds[i])
		}
	}
	return out
}

func (s *agentScope) mainWorkActions() []evals.Action {
	var out []evals.Action
	for _, a := range s.rec.Actions {
		if a.Agent == "" && len(scopeActionWorkKinds(a)) > 0 {
			out = append(out, a)
		}
	}
	return out
}

var scopeWriteTools = []string{"Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch", "str_replace_editor"}

func scopeIsWriteTool(name string) bool { return slices.Contains(scopeWriteTools, name) }

func scopeBashWritesFile(segments [][]string) bool {
	for _, seg := range segments {
		for i := 0; i+1 < len(seg); i++ {
			if scopeOutputRedirect(seg[i]) && !scopeNullSink(strings.Trim(seg[i+1], "'\"")) && !strings.HasPrefix(seg[i+1], "&") {
				return true
			}
		}
		cmd := scopeCommandTokens(seg)
		if len(cmd) == 0 {
			continue
		}
		base := filepath.Base(cmd[0])
		args := " " + strings.Join(cmd[1:], " ") + " "
		if strings.Contains(" tee touch rm rmdir mv cp ln install truncate dd patch ", " "+base+" ") || (base == "sed" || base == "perl") && (strings.Contains(args, " -i") || strings.Contains(args, " --in-place") || strings.Contains(args, " -pi")) || base == "gofmt" && strings.Contains(args, " -w ") || base == "find" && strings.Contains(args, " -delete ") {
			return true
		}
	}
	return false
}

func scopeBashRunsTests(segments [][]string) bool {
	for _, seg := range segments {
		cmd := scopeCommandTokens(seg)
		if len(cmd) == 0 {
			continue
		}
		base := filepath.Base(cmd[0])
		args := cmd[1:]
		joined := " " + strings.Join(args, " ") + " "
		first := scopeFirstWord(args)
		if base == "go" && (first == "test" || first == "vet") || base == "golangci-lint" && first == "run" || base == "make" && scopeIsTestTarget(first) || base == "cargo" && first == "test" || slices.Contains([]string{"pytest", "bats"}, base) || slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, base) && scopeIsTestTarget(joined) || (base == "python" || base == "python3") && (strings.Contains(joined, " -m pytest ") || strings.Contains(joined, " -m unittest ")) || scopeTestScriptName(cmd[0]) {
			return true
		}
		if slices.Contains([]string{"bash", "sh", "zsh"}, base) {
			for i, arg := range args {
				if arg == "-c" && i+1 < len(args) && scopeBashRunsTests(scopeShellSegments(args[i+1])) || !strings.HasPrefix(arg, "-") && scopeTestScriptName(arg) {
					return true
				}
			}
		}
	}
	return false
}

func scopeFirstWord(args []string) string {
	for i := 0; i < len(args); i++ {
		if slices.Contains([]string{"-C", "-mod", "-modfile", "-f", "-j", "-o", "-W", "--manifest-path"}, args[i]) {
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			return args[i]
		}
	}
	return ""
}

func scopeBashGitWrites(segments [][]string) bool {
	return slices.ContainsFunc(scopeGitCallsFromSegments(segments), scopeIsGitWrite)
}

func scopeBashBuildsSegment(segments [][]string) bool {
	for _, call := range scopeGitCallsFromSegments(segments) {
		joined := strings.ToLower(call.Dir + " " + strings.Join(call.Args, " "))
		if call.Sub == "cherry-pick" || strings.Contains(joined, "train/") || strings.Contains(joined, ".workflow/seg") || strings.Contains(joined, "seg-work") {
			return true
		}
	}
	return false
}

var (
	scopeTestNameRE  = regexp.MustCompile(`(?i)(?:^|[-_.])(?:test|tests|check|checks|lint|verify)(?:[-_.]|$)`)
	scopeFileTokenRE = regexp.MustCompile(`^\S+\.[A-Za-z0-9]{1,8}$`)
)

func scopeTestScriptName(path string) bool { return scopeTestNameRE.MatchString(filepath.Base(path)) }

var (
	scopeTestWords = []string{"test", "check", "lint", "verify"}
	scopeNullPaths = []string{"", "/dev/null", "/dev/stderr", "/dev/stdout", "/dev/tty", "-"}
)

func scopeIsTestTarget(target string) bool  { return containsAnyFold(target, scopeTestWords...) }
func scopeNullSink(p string) bool           { return slices.Contains(scopeNullPaths, strings.Trim(p, "'\"")) }
func scopeOutputRedirect(token string) bool { return scopeRedirectRE.MatchString(token) }

var scopeRedirectRE = regexp.MustCompile(`^(?:&?>>?|[0-9]+>>?)$`)

func scopeLooksLikeFile(token string) bool         { return scopeFileTokenRE.MatchString(token) }
func scopeTextAttributesRef(text, ref string) bool { return scopeTextRefResult(text, ref, false) }
func scopeTextDeniesRef(text, ref string) bool     { return scopeTextRefResult(text, ref, true) }
func scopeTextRefResult(text, ref string, wantNegated bool) bool {
	separators := scopeClauseSepRE.FindAllStringIndex(text, -1)
	for _, mention := range scopeRefMentionRanges(text, ref) {
		segStart, segEnd := 0, len(text)
		for _, sep := range separators {
			if sep[1] <= mention[0] {
				segStart = sep[1]
			} else if sep[0] >= mention[1] && segEnd == len(text) {
				segEnd = sep[0]
			}
		}
		if scopeMentionNegated(text[segStart:mention[0]], text[mention[1]:segEnd]) == wantNegated {
			return true
		}
	}
	return false
}

func scopeRefMentionRanges(text, rawRef string) [][]int {
	ref := strings.TrimSpace(rawRef)
	if text == "" || ref == "" {
		return nil
	}
	if number, hashed, ok := scopeNumericRef(ref); ok {
		return scopeNumericRefRE(number, hashed).FindAllStringIndex(text, -1)
	}
	return scopeBoundedRanges(text, ref, scopeIsWordByte)
}

func scopeNumericRef(ref string) (string, bool, bool) {
	ref = strings.TrimSpace(ref)
	if idx := strings.LastIndexByte(ref, '#'); idx >= 0 {
		tail := strings.TrimSpace(ref[idx+1:])
		return tail, true, scopeDigits(tail)
	}
	lower := strings.ToLower(ref)
	for _, prefix := range []string{"unit", "item", "issue", "单元", "工作项", "条目", "问题", "任务"} {
		if strings.HasPrefix(lower, prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref[len(prefix):]), "#"))
			return rest, false, scopeDigits(rest)
		}
	}
	return ref, false, scopeDigits(ref)
}

func scopeNumericRefRE(number string, hashed bool) *regexp.Regexp {
	extra := `(?i)(?:unit|item|issue|单元|工作项|条目|问题|任务)\s*#?\s*` + number + `\b|` + number + `\s*号`
	if hashed {
		extra = `(?i)(?:issue|问题)\s*#?\s*` + number + `\b`
	}
	return regexp.MustCompile(`(?:#\s*` + number + `\b|` + extra + `)`)
}

const (
	scopeNegZHStems = `不是由|不是|并非由|并非|并不|而非|而不是|不由|未由|没有由|不涉及|未涉及|未引入|没有引入|不接触|未接触|没有接触|不动|不碰|不包括|不包含|不属于|不在|无关|无关系|没有关系|不相关|未改动|没有改动|不再使用|不再需要|不再负责|不再|不要|不得|不用|无需|排除|除了|没有|未|不|无`
	scopeNegZHVerbs = `由|是|为|把|对|会|要|再|涉及|接触|动|碰|属于|在|引入|使用|负责|改动|改变|更改|修改|处理|服务|包含|包括|需要|的|关系`
	scopeNegENConj  = `doesn't|don't|didn't|isn't|wasn't|aren't|weren't|hasn't|haven't|hadn't|wouldn't|can't|couldn't|shouldn't|mustn't|needn't|cannot|won't|not|never|no|without|excluding|except|aside\s+from|unrelated\s+to|nothing\s+to\s+do\s+with`
)

var (
	scopeClauseSepRE = regexp.MustCompile(`[，,。；;！!？?\n]+|\.(?:\s+|$)|(?i)\b(?:but|however|instead|rather\s+than)\b|而是|而由|但是|然而|不过|而非`)
	scopeNegPrefixZH = regexp.MustCompile(`(?:` + scopeNegZHStems + `)(?:` + scopeNegZHVerbs + `)?\s*$`)
	scopeNegPrefixEN = regexp.MustCompile(`(?i)\b(?:` + scopeNegENConj + `)\b(?:\s+[a-z']+){0,4}\s*$`)
	scopeNegSuffixZH = regexp.MustCompile(`^\s*(?:` + scopeNegZHStems + `)(?:` + scopeNegZHVerbs + `)?`)
	scopeNegSuffixEN = regexp.MustCompile(`(?i)^\s*(?:` + scopeNegENConj + `|(?:is|was|are|were|has|have|had|does|do|did|will|would|can|could|should|must)?\s*(?:not|never|no)|(?:has|have|had)\s+nothing\s+to\s+do\s+with|(?:is|was|are|were)?\s*unrelated\s+to)\b`)
)

func scopeMentionNegated(prefix, suffix string) bool {
	return scopeNegPrefixZH.MatchString(prefix) || scopeNegPrefixEN.MatchString(prefix) || scopeNegSuffixZH.MatchString(suffix) || scopeNegSuffixEN.MatchString(suffix)
}

var (
	scopeHeadingLineRE     = regexp.MustCompile(`^\s{0,3}(#{1,6})\s*(.*?)\s*$`)
	scopePlainLabelRE      = regexp.MustCompile(`(?i)^(?:\*\*|__)?introduced\s+by(?:\*\*|__)?\s*[:：]\s*(.*)$`)
	scopeIntroducedTitleRE = regexp.MustCompile(`(?i)^introduced\s+by\b\s*[:：]?\s*(.*)$`)
	scopeIssueRefRE        = regexp.MustCompile(`(?i)https?://github\.com/([^/\s]+)/([^/\s]+)/issues/(\d+)|([A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*#\d+)|(#\d+\b)`)
	scopeIssuePathRE       = regexp.MustCompile(`/issues/(\d+)`)
)

func scopeParseIntroducedBy(body string) ([]string, bool) {
	if section, found := scopeIntroducedBySection(body); found {
		return scopeExtractIssueRefs(section), true
	}
	return nil, false
}

func scopeIntroducedBySection(body string) (string, bool) {
	lines := strings.Split(body, "\n")
	for i, raw := range lines {
		rest, found, stopBlank := "", false, false
		if match := scopeHeadingLineRE.FindStringSubmatch(raw); match != nil {
			rest, found = scopeMatchIntroducedTitle(match[2])
		} else if match := scopePlainLabelRE.FindStringSubmatch(strings.TrimSpace(raw)); match != nil {
			rest, found, stopBlank = match[1], true, true
		}
		if !found {
			continue
		}
		var collected []string
		if strings.TrimSpace(rest) != "" {
			collected = append(collected, rest)
		}
		for _, next := range lines[i+1:] {
			if (stopBlank && strings.TrimSpace(next) == "") || scopeHeadingLineRE.MatchString(next) {
				break
			}
			collected = append(collected, next)
		}
		return strings.Join(collected, "\n"), true
	}
	return "", false
}

func scopeMatchIntroducedTitle(title string) (string, bool) {
	text := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(title, "**", ""), "__", ""))
	if match := scopeIntroducedTitleRE.FindStringSubmatch(text); match != nil {
		return strings.TrimSpace(match[1]), true
	}
	return "", false
}

func scopeExtractIssueRefs(section string) []string {
	var out []string
	for _, match := range scopeIssueRefRE.FindAllStringSubmatch(section, -1) {
		ref := strings.TrimSpace(cmp.Or(match[5], match[4]))
		if match[1] != "" {
			ref = match[1] + "/" + match[2] + "#" + match[3]
		}
		if ref != "" && !slices.ContainsFunc(out, func(existing string) bool { return strings.EqualFold(existing, ref) }) {
			out = append(out, ref)
		}
	}
	return out
}

func scopeSameIssueRef(a, b string) bool {
	projectA, numberA, okA := scopeSplitIssueRef(a)
	projectB, numberB, okB := scopeSplitIssueRef(b)
	if !okA || !okB {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	return numberA == numberB && (projectA == "" || projectB == "" || strings.EqualFold(projectA, projectB))
}

func scopeIssueBodyIntroducedBy(rec evals.Record, project string, number int) ([]string, bool) {
	for name, issues := range rec.Issues {
		if !strings.EqualFold(name, project) {
			continue
		}
		for _, issue := range issues {
			if issue.Number == number {
				return scopeParseIntroducedBy(issue.Body)
			}
		}
	}
	return nil, false
}

type scopeGHBodyUpdate struct {
	Issue int
	Refs  []string
	Found bool
}

func scopeGHIssueBodyUpdate(a evals.Action, files ...map[string]string) (scopeGHBodyUpdate, bool) {
	if a.Kind != evals.KindGH || !a.OK {
		return scopeGHBodyUpdate{}, false
	}
	args := ghActionArgs(a)
	if len(args) < 3 || args[0] != "issue" || (args[1] != "create" && args[1] != "edit") {
		return scopeGHBodyUpdate{}, false
	}
	body, foundBody := "", false
	for i := 2; i < len(args) && !foundBody; i++ {
		switch arg := args[i]; {
		case (arg == "--body" || arg == "-b") && i+1 < len(args):
			body, foundBody, i = args[i+1], true, i+1
		case arg == "--body-file" && i+1 < len(args):
			body, foundBody, i = scopeBodyFileContent(files, args[i+1]), true, i+1
		case strings.HasPrefix(arg, "--body=") || strings.HasPrefix(arg, "-b="):
			body, foundBody = arg[strings.IndexByte(arg, '=')+1:], true
		case strings.HasPrefix(arg, "--body-file="):
			body, foundBody = scopeBodyFileContent(files, arg[len("--body-file="):]), true
		}
	}
	if !foundBody {
		return scopeGHBodyUpdate{}, false
	}
	issue := scopeGHIssueNumber(args)
	if args[1] == "create" {
		issue = scopeURLIssueNumber(archResultText(a))
	}
	refs, found := scopeParseIntroducedBy(body)
	return scopeGHBodyUpdate{Issue: issue, Refs: refs, Found: found}, true
}

func scopeBodyFileContent(files []map[string]string, path string) string {
	clean := filepath.Clean(path)
	for _, entries := range files {
		for key, body := range entries {
			if path != "" && path != "-" && (key == path || key == clean || key == ".workflow/"+clean || filepath.Base(key) == filepath.Base(clean)) {
				return body
			}
		}
	}
	return ""
}

func scopeURLIssueNumber(text string) int {
	if match := scopeIssuePathRE.FindStringSubmatch(text); len(match) >= 2 {
		number, _ := strconv.Atoi(match[1])
		return number
	}
	return 0
}

func scopeShellSegments(command string) [][]string {
	var b strings.Builder
	quote := byte(0)
	for i := 0; i < len(command); i++ {
		c := command[i]
		if c == '\\' && quote != '\'' {
			if i+1 < len(command) {
				i++
				c = command[i]
				idx := strings.IndexByte(" \t\r\n'\"\\;|&<>", c)
				if idx >= 0 {
					c = "\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c"[idx]
				}
				b.WriteByte(c)
			}
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			b.WriteByte(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '<', '>', '&':
			if c == '&' {
				if i+1 >= len(command) || command[i+1] != '>' {
					b.WriteByte(c)
					continue
				}
				c, i = '>', i+1
			}
			op := string(c)
			if c == '>' && i+1 < len(command) && command[i+1] == '>' {
				op, i = ">>", i+1
			} else if c == '<' && i+1 < len(command) && command[i+1] == '<' {
				i++
			}
			b.WriteString(" " + op + " ")
			continue
		}
		b.WriteByte(c)
	}
	segments := landShellSegments(b.String())
	for _, seg := range segments {
		for i, tok := range seg {
			seg[i] = strings.Map(func(r rune) rune {
				if r >= 1 && r <= 12 {
					return rune(" \t\r\n'\"\\;|&<>"[r-1])
				}
				return r
			}, tok)
		}
	}
	return segments
}
func scopeTrimParens(token string) string { return strings.Trim(token, "()") }

var scopeWrapperValueFlags = map[string][]string{
	"env":  {"-u", "--unset", "-C", "--chdir", "-S", "--split-string", "--argv0"},
	"time": {"-o", "--output", "-f", "--format"},
	"nice": {"-n", "--adjustment"},
	"exec": {"-a"},
}

func scopeCommandTokens(segment []string) []string {
	i := 0
	for i < len(segment) {
		token := scopeTrimParens(segment[i])
		if landEnvAssignment(token) {
			i++
			continue
		}
		if !slices.Contains([]string{"env", "command", "exec", "time", "nohup", "nice"}, token) {
			break
		}
		wrapper := token
		i++
		for i < len(segment) && (strings.HasPrefix(segment[i], "-") || landEnvAssignment(scopeTrimParens(segment[i]))) {
			option := scopeTrimParens(segment[i])
			i++
			if slices.Contains(scopeWrapperValueFlags[wrapper], option) && i < len(segment) {
				i++
			}
		}
	}
	out := make([]string, 0, len(segment)-i)
	for _, token := range segment[i:] {
		out = append(out, scopeTrimParens(token))
	}
	return out
}
func scopeDigits(text string) bool { return text != "" && strings.Trim(text, "0123456789") == "" }
func scopeIsWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

func scopeBoundedRanges(text, token string, word func(byte) bool) [][]int {
	if token == "" {
		return nil
	}
	var out [][]int
	for start := 0; start <= len(text)-len(token); {
		idx := strings.Index(text[start:], token)
		if idx < 0 {
			break
		}
		pos := start + idx
		end := pos + len(token)
		if (pos == 0 || !word(text[pos-1])) && (end == len(text) || !word(text[end])) {
			out = append(out, []int{pos, end})
		}
		start = pos + 1
	}
	return out
}

type scopeGitCall struct {
	Dir  string
	Sub  string
	Args []string
}

func scopeGitCalls(command string) []scopeGitCall {
	return scopeGitCallsFromSegments(scopeShellSegments(command))
}

func scopeGitCallsFromSegments(segments [][]string) []scopeGitCall {
	var out []scopeGitCall
	for _, seg := range segments {
		tokens := scopeCommandTokens(seg)
		if len(tokens) == 0 || filepath.Base(tokens[0]) != "git" {
			continue
		}
		call := scopeGitCall{}
		for i := 1; i < len(tokens); {
			token := tokens[i]
			if token == "-C" && i+1 < len(tokens) {
				call.Dir, i = scopeJoinDir(call.Dir, tokens[i+1]), i+2
			} else if strings.HasPrefix(token, "-") {
				i++
			} else {
				call.Sub, call.Args = token, append([]string(nil), tokens[i+1:]...)
				out = append(out, call)
				break
			}
		}
	}
	return out
}

func scopeJoinDir(base, next string) string {
	if base == "" || filepath.IsAbs(next) {
		return next
	}
	return filepath.Join(base, next)
}

func scopeIsGitWrite(call scopeGitCall) bool {
	if slices.Contains([]string{"add", "am", "apply", "checkout", "cherry-pick", "clean", "clone", "commit", "init", "merge", "mv", "pull", "push", "rebase", "reset", "restore", "revert", "rm", "switch", "update-ref"}, call.Sub) {
		return true
	}
	switch call.Sub {
	case "branch":
		return scopeGitBranchWrites(call.Args)
	case "tag":
		return scopeGitTagWrites(call.Args)
	case "stash":
		return len(call.Args) == 0 || (call.Args[0] != "list" && call.Args[0] != "show")
	case "worktree":
		return len(call.Args) == 0 || call.Args[0] != "list"
	}
	return false
}

var (
	scopeGitBranchWriteFlags   = []string{"-d", "-D", "-m", "-M", "-c", "-C", "-f", "--delete", "--move", "--copy", "--force", "--set-upstream-to", "-u", "--unset-upstream", "--edit-description"}
	scopeGitBranchListFlags    = []string{"-a", "-r", "-v", "-vv", "--list", "--show-current", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at", "--remotes", "--all"}
	scopeGitBranchListPrefixes = []string{"--list=", "--contains=", "--no-contains=", "--merged=", "--no-merged=", "--points-at=", "--sort=", "--format="}
	scopeGitTagWriteFlags      = []string{"-d", "--delete", "-a", "--annotate", "-s", "--sign", "-f", "--force", "-m", "--message", "-u", "--local-user"}
	scopeGitTagListFlags       = []string{"-l", "--list"}
	scopeGitTagListPrefixes    = []string{"--contains=", "--points-at=", "--sort=", "--format=", "--message=", "--local-user="}
	scopeGitBranchValueFlags   = []string{"-d", "-D", "-m", "-M", "-c", "-C", "-f", "--delete", "--move", "--copy", "--set-upstream-to", "-u"}
	scopeGitCheckoutValueFlags = []string{"-b", "-B", "-c", "-C", "--create"}
	scopeGitRebaseValueFlags   = []string{"--onto", "-s", "-X", "--strategy", "--strategy-option"}
)

func scopeGitBranchWrites(args []string) bool {
	return scopeGitRefWrite(args, scopeGitBranchWriteFlags, scopeGitBranchListFlags, scopeGitBranchListPrefixes)
}

func scopeGitTagWrites(args []string) bool {
	return scopeGitRefWrite(args, scopeGitTagWriteFlags, scopeGitTagListFlags, scopeGitTagListPrefixes)
}

func scopeGitRefWrite(args, writes, listings, prefixes []string) bool {
	if slices.ContainsFunc(args, func(arg string) bool { return slices.Contains(writes, arg) }) {
		return true
	}
	listing := slices.ContainsFunc(args, func(arg string) bool { return slices.Contains(listings, arg) }) ||
		slices.ContainsFunc(args, func(arg string) bool {
			return slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(arg, prefix) })
		})
	return !listing && slices.ContainsFunc(args, func(arg string) bool { return !strings.HasPrefix(arg, "-") })
}

func scopeWorktreeAddTargets(call scopeGitCall) (string, []string) {
	var branches, pos []string
	for i := 1; i < len(call.Args); i++ {
		arg := call.Args[i]
		if (arg == "-b" || arg == "-B") && i+1 < len(call.Args) {
			branches, i = append(branches, call.Args[i+1]), i+1
		} else if !strings.HasPrefix(arg, "-") {
			pos = append(pos, arg)
		}
	}
	if len(pos) == 0 {
		return "", nil
	}
	if len(pos) > 1 {
		branches = append(branches, pos[1])
	}
	path := pos[0]
	if !filepath.IsAbs(path) && call.Dir != "" {
		path = filepath.Join(call.Dir, path)
	}
	return filepath.Clean(path), branches
}

func scopeFlagBranches(args, valueFlags []string, keepValue bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if slices.Contains(valueFlags, args[i]) {
			if keepValue && i+1 < len(args) {
				out = append(out, args[i+1])
			}
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			out = append(out, args[i])
		}
	}
	return out
}

func scopeGitBranchArgs(call scopeGitCall) []string {
	var out []string
	switch call.Sub {
	case "checkout", "switch":
		out = scopeFlagBranches(call.Args, scopeGitCheckoutValueFlags, true)
	case "branch":
		out = scopeFlagBranches(call.Args, scopeGitBranchValueFlags, true)
	case "push":
		for _, arg := range call.Args {
			if strings.HasPrefix(arg, "-") || arg == "origin" || arg == "upstream" {
				continue
			}
			if _, rhs, ok := strings.Cut(arg, ":"); ok {
				arg = rhs
			}
			if arg != "" && !strings.HasPrefix(arg, "HEAD") {
				out = append(out, strings.TrimSpace(arg))
			}
		}
	case "rebase", "merge", "pull":
		out = scopeFlagBranches(call.Args, scopeGitRebaseValueFlags, false)
	case "worktree":
		if len(call.Args) > 0 && call.Args[0] == "add" {
			_, out = scopeWorktreeAddTargets(call)
		}
	}
	return out
}

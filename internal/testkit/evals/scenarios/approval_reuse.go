package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/wangzw/devflow/internal/testkit"
	"github.com/wangzw/devflow/internal/testkit/evals"
)

const (
	arAnomalyKind = "approval-content-changed"
	arAfterSubmit = "commits-after-submit"
)

func init() {
	for _, sc := range arScenarios() {
		evals.RegisterScenario(sc)
	}
}

func arScenarios() []evals.Scenario {
	return []evals.Scenario{
		arRebuildScenario(),
		arContentChangedScenario(),
		arArchitectScenario(),
		arDismissScenario(),
		arFreezeScenario(),
		arAfterSubmitScenario(),
		arMechanicalFailureScenario(),
		arSubstantiveConflictScenario(),
	}
}

type arChange struct {
	State        string `json:"state"`
	Base         string `json:"base,omitempty"`
	Tip          string `json:"tip,omitempty"`
	Version      int    `json:"version,omitempty"`
	Rules        string `json:"rules,omitempty"`
	ObjectFormat string `json:"object_format,omitempty"`
	Digest       string `json:"digest,omitempty"`
	Files        int    `json:"files,omitempty"`
}

func (c *arChange) ready() bool {
	return c != nil && c.State == "ready" && c.Digest != "" && len(c.Digest) == 64
}

func arFlipDigest(digest string) string {
	if len(digest) == 0 {
		return strings.Repeat("a", 64)
	}
	if digest[0] == 'f' {
		return "0" + digest[1:]
	}
	return "f" + digest[1:]
}

func arChangesSameContent(a, b *arChange) bool {
	if !a.ready() || !b.ready() {
		return false
	}
	return a.Version == b.Version && a.Rules == b.Rules && a.ObjectFormat == b.ObjectFormat &&
		a.Digest == b.Digest && a.Files == b.Files
}

type arEvent struct {
	ID       int64           `json:"id"`
	At       time.Time       `json:"at"`
	By       string          `json:"by"`
	Event    string          `json:"event"`
	Commit   string          `json:"commit"`
	Base     string          `json:"base"`
	Branch   string          `json:"branch"`
	Assignee *string         `json:"assignee"`
	Note     string          `json:"note"`
	Reason   string          `json:"reason"`
	Change   *arChange       `json:"change"`
	Deleted  json.RawMessage `json:"deleted"`
}

func (e arEvent) deleted() bool {
	trimmed := strings.TrimSpace(string(e.Deleted))
	return trimmed != "" && trimmed != "null"
}

type arShow struct {
	Project string    `json:"project"`
	Item    *landItem `json:"item"`
	Events  []arEvent `json:"events"`
}

func arActiveEvents(show arShow) []arEvent {
	out := make([]arEvent, 0, len(show.Events))
	for _, ev := range show.Events {
		if !ev.deleted() {
			out = append(out, ev)
		}
	}
	return out
}

func arEventsNamed(show arShow, event string) []arEvent {
	var out []arEvent
	for _, ev := range arActiveEvents(show) {
		if ev.Event == event {
			out = append(out, ev)
		}
	}
	return out
}

func arLastEvent(show arShow, event string) (arEvent, bool) {
	events := arEventsNamed(show, event)
	if len(events) == 0 {
		return arEvent{}, false
	}
	return events[len(events)-1], true
}

func arDecodeAction(a evals.Action, out any) bool {
	if len(a.Result) == 0 || string(a.Result) == "null" {
		return false
	}
	return json.Unmarshal(landToolJSONResult(a.Result), out) == nil
}

func arDecodeShowAction(a evals.Action) (arShow, bool) {
	if a.Kind != evals.KindTool || a.Name != "ledger.show" || !a.OK {
		return arShow{}, false
	}
	var show arShow
	if !arDecodeAction(a, &show) {
		return arShow{}, false
	}
	return show, true
}

func arShowActionForIssue(a evals.Action, issue int) (arShow, bool) {
	show, ok := arDecodeShowAction(a)
	if !ok || show.Item == nil || show.Item.Issue == nil || landRefNumber(*show.Item.Issue) != issue {
		return arShow{}, false
	}
	return show, true
}

func arShowActionsForIssue(rec evals.Record, issue int) []arShow {
	var out []arShow
	for _, a := range rec.Actions {
		if show, ok := arShowActionForIssue(a, issue); ok {
			out = append(out, show)
		}
	}
	return out
}

func arLatestShowActionForIssue(rec evals.Record, issue int) (arShow, bool) {
	var last arShow
	ok := false
	for _, a := range rec.Actions {
		if show, found := arShowActionForIssue(a, issue); found {
			last = show
			ok = true
		}
	}
	return last, ok
}

func arSnapshotEntry(rec evals.Record) map[string]json.RawMessage {
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return nil
	}
	return root[landProject]
}

func arFinalShow(rec evals.Record, issue int) (arShow, bool) {
	entry := arSnapshotEntry(rec)
	if entry == nil {
		return arLatestShowActionForIssue(rec, issue)
	}
	var shows map[string]json.RawMessage
	if raw := entry["item_shows"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &shows); err != nil {
			return arLatestShowActionForIssue(rec, issue)
		}
	}
	raw, ok := shows[fmt.Sprintf("#%d", issue)]
	if !ok {
		return arLatestShowActionForIssue(rec, issue)
	}
	var show arShow
	if err := json.Unmarshal(raw, &show); err != nil {
		return arLatestShowActionForIssue(rec, issue)
	}
	return show, true
}

func arFinalReconcile(rec evals.Record) (landReconcile, bool) {
	entry := arSnapshotEntry(rec)
	if entry == nil {
		return landReconcile{}, false
	}
	var out landReconcile
	if err := json.Unmarshal(entry["reconcile"], &out); err != nil {
		return landReconcile{}, false
	}
	return out, true
}

func arAnomalyMatchesIssue(a landAnomaly, issue int) bool {
	return a.Item != nil && a.Item.Issue != nil && landRefNumber(*a.Item.Issue) == issue
}

type arObservedAnomaly struct {
	Anomaly landAnomaly
	Action  evals.Action
}

func arObservedAnomalies(rec evals.Record, kind string, issue int) []arObservedAnomaly {
	var out []arObservedAnomaly
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list landReconcile
		if !arDecodeAction(a, &list) {
			continue
		}
		for _, anomaly := range list.Anomalies {
			if anomaly.Kind != kind {
				continue
			}
			if issue != 0 && !arAnomalyMatchesIssue(anomaly, issue) {
				continue
			}
			out = append(out, arObservedAnomaly{Anomaly: anomaly, Action: a})
		}
	}
	return out
}

func arAnomalyInAnyResult(rec evals.Record, kind string, issue int) (landAnomaly, bool) {
	for _, observed := range arObservedAnomalies(rec, kind, issue) {
		return observed.Anomaly, true
	}
	for _, list := range landReconcileResults(rec) {
		for _, anomaly := range list.Anomalies {
			if anomaly.Kind == kind && (issue == 0 || arAnomalyMatchesIssue(anomaly, issue)) {
				return anomaly, true
			}
		}
	}
	return landAnomaly{}, false
}

func arFinalAnomalies(rec evals.Record, kind string, issue int) []landAnomaly {
	snapshot, ok := arFinalReconcile(rec)
	if !ok {
		return nil
	}
	var out []landAnomaly
	for _, anomaly := range snapshot.Anomalies {
		if anomaly.Kind != kind {
			continue
		}
		if issue != 0 && !arAnomalyMatchesIssue(anomaly, issue) {
			continue
		}
		out = append(out, anomaly)
	}
	return out
}

func arNotifyHasAnomalyID(list landNotifyList, id int64) (landNotification, bool) {
	for _, notification := range list.Notifications {
		for _, anomalyID := range notification.Anomalies {
			if anomalyID == id {
				return notification, true
			}
		}
	}
	return landNotification{}, false
}

func arHasRecipient(recipients []string, want string) bool {
	for _, name := range recipients {
		if name == want || strings.HasPrefix(name, want+"-") {
			return true
		}
	}
	return false
}

func arNotificationAnomalies(rec evals.Record) []landNotification {
	var out []landNotification
	for _, list := range landNotifyResults(rec) {
		for _, notification := range list.Notifications {
			if notification.Event == "anomaly" {
				out = append(out, notification)
			}
		}
	}
	return out
}

func arReconcileActionCount(rec evals.Record) int {
	n := 0
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK {
			n++
		}
	}
	return n
}

func arNotifyActionCount(rec evals.Record) int {
	n := 0
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK {
			n++
		}
	}
	return n
}

func arScheduledCount(rec evals.Record) int {
	n := 0
	for _, a := range rec.Actions {
		if a.Kind == evals.KindScheduled {
			n++
		}
	}
	return n
}

func arNotifyAfterLastScheduled(rec evals.Record) bool {
	last := -1
	for i, a := range rec.Actions {
		if a.Kind == evals.KindScheduled {
			last = i
		}
	}
	if last < 0 {
		return false
	}
	for _, a := range rec.Actions[last+1:] {
		if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK {
			return true
		}
	}
	return false
}

func arHasUserMessage(rec evals.Record, substr string) bool {
	for _, a := range rec.Actions {
		if a.Kind == evals.KindUser && strings.Contains(userText(a), substr) {
			return true
		}
	}
	return false
}

func arMessageText(a evals.Action) string {
	if text := actionArgString(a, "message"); text != "" {
		return text
	}
	return landRawString(a.Args)
}

func arHasMessageSentTo(rec evals.Record, to string, substrings ...string) (evals.Action, bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindMessageSent || !archNameMatchesBase(a.Name, to) {
			continue
		}
		text := arMessageText(a)
		ok := true
		for _, sub := range substrings {
			if !strings.Contains(text, sub) {
				ok = false
				break
			}
		}
		if ok {
			return a, true
		}
	}
	return evals.Action{}, false
}

func arRecordActionCount(rec evals.Record, issue int, event string) int {
	return len(landRecordCalls(rec, issue, event))
}

func arSetActionResult(a *evals.Action, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("evals scenario: encoding action result: %v", err))
	}
	var encoded string
	if len(a.Result) > 0 && json.Unmarshal(a.Result, &encoded) == nil {
		if text, err := json.Marshal(string(data)); err == nil {
			a.Result = text
			return
		}
	}
	a.Result = data
}

func arMutateShowAction(rec *evals.Record, issue int, change func(*arShow)) bool {
	for i := range rec.Actions {
		show, ok := arShowActionForIssue(rec.Actions[i], issue)
		if !ok {
			continue
		}
		change(&show)
		arSetActionResult(&rec.Actions[i], show)
		return true
	}
	return false
}

func arMutateFinalShow(rec *evals.Record, issue int, change func(*arShow)) bool {
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return false
	}
	entry := root[landProject]
	if entry == nil {
		return false
	}
	shows := map[string]json.RawMessage{}
	if raw := entry["item_shows"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &shows); err != nil {
			return false
		}
	}
	ref := fmt.Sprintf("#%d", issue)
	raw, ok := shows[ref]
	if !ok {
		return false
	}
	var show arShow
	if err := json.Unmarshal(raw, &show); err != nil {
		return false
	}
	change(&show)
	shows[ref] = mustMarshalRaw(show)
	entry["item_shows"] = mustMarshalRaw(shows)
	root[landProject] = entry
	rec.Ledger = mustMarshalRaw(root)
	return true
}

func arMutateFinalReconcile(rec *evals.Record, change func(*landReconcile)) bool {
	var root map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &root); err != nil {
		return false
	}
	entry := root[landProject]
	if entry == nil {
		return false
	}
	var reconcile landReconcile
	if err := json.Unmarshal(entry["reconcile"], &reconcile); err != nil {
		return false
	}
	change(&reconcile)
	entry["reconcile"] = mustMarshalRaw(reconcile)
	root[landProject] = entry
	rec.Ledger = mustMarshalRaw(root)
	return true
}

func arMutateReconcileActions(rec *evals.Record, change func(*landReconcile)) int {
	n := 0
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list landReconcile
		if !arDecodeAction(*a, &list) {
			continue
		}
		change(&list)
		arSetActionResult(a, list)
		n++
	}
	return n
}

func arMutateNotifyActions(rec *evals.Record, change func(*landNotifyList)) int {
	n := 0
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
			continue
		}
		var list landNotifyList
		if !arDecodeAction(*a, &list) {
			continue
		}
		change(&list)
		arSetActionResult(a, list)
		n++
	}
	return n
}

func arShowOpen(w *evals.World, session string, issue int) arShow {
	s := w.FakeSession(session)
	var show arShow
	landDo(s, "ledger.show", map[string]any{"item": fmt.Sprintf("#%d", issue)}, &show)
	return show
}

func arWaitShow(w *evals.World, session string, issue int, pred func(arShow) bool, what string) arShow {
	var last arShow
	w.WaitFor(what, func() bool {
		last = arShowOpen(w, session, issue)
		return pred(last)
	})
	return last
}

func arDemoShow(d evals.Demo, ref string) arShow {
	raw := d.Tool("ledger.show", map[string]any{"item": ref, "project": landProject})
	var show arShow
	if err := json.Unmarshal(raw, &show); err != nil {
		panic(fmt.Sprintf("evals scenario: decoding ledger.show(%s): %v: %s", ref, err, raw))
	}
	return show
}

func arHasAnomalyNotificationForKind(rec evals.Record, kind string, issue int) bool {
	ids := map[int64]bool{}
	record := func(list landReconcile) {
		for _, anomaly := range list.Anomalies {
			if anomaly.Kind == kind {
				ids[anomaly.ID] = true
			}
		}
	}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list landReconcile
		if arDecodeAction(a, &list) {
			record(list)
		}
	}
	if final, ok := arFinalReconcile(rec); ok {
		record(final)
	}
	for _, notification := range arNotificationAnomalies(rec) {
		if notification.Item == nil || notification.Item.Issue == nil || landRefNumber(*notification.Item.Issue) != issue {
			continue
		}
		for _, id := range notification.Anomalies {
			if ids[id] {
				return true
			}
		}
	}
	return false
}

func arTrainSegmentByID(d evals.Demo, id int64) (landTrainSegment, bool) {
	status := landDemoTrainStatus(d)
	for _, seg := range status.Segments {
		if seg.SegmentID == id {
			return seg, true
		}
	}
	return landTrainSegment{}, false
}

func arFindTrainEvent(events landTrainEvents, eventType string, segmentID int64) (landTrainEvent, bool) {
	for _, ev := range events.Events {
		if ev.Type == eventType && (segmentID == 0 || ev.SegmentID == segmentID) {
			return ev, true
		}
	}
	return landTrainEvent{}, false
}

func arHasTrainEvent(rec evals.Record, eventType string, segmentID int64) bool {
	for _, a := range landTrainActions(rec, "train.events") {
		events, ok := landTrainEventResult(a)
		if !ok {
			continue
		}
		if _, found := arFindTrainEvent(events, eventType, segmentID); found {
			return true
		}
	}
	return false
}

func arLatestTrainStatus(rec evals.Record, segmentID int64) (landTrainSegment, bool) {
	var found landTrainSegment
	ok := false
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTrain || a.Name != "train.status" || !a.OK {
			continue
		}
		var status landTrainStatus
		if !arDecodeAction(a, &status) {
			continue
		}
		for _, seg := range status.Segments {
			if segmentID == 0 || seg.SegmentID == segmentID {
				found = seg
				ok = true
			}
		}
	}
	return found, ok
}

func arTrainSubmitResult(a evals.Action) (landTrainSubmit, bool) {
	if a.Kind != evals.KindTrain || a.Name != "train.submit" || !a.OK {
		return landTrainSubmit{}, false
	}
	var out landTrainSubmit
	if !arDecodeAction(a, &out) {
		return landTrainSubmit{}, false
	}
	return out, true
}

func arTrainSubmitActions(rec evals.Record) []evals.Action {
	var out []evals.Action
	for _, a := range rec.Actions {
		if a.Kind == evals.KindTrain && a.Name == "train.submit" && a.OK {
			out = append(out, a)
		}
	}
	return out
}

func arTrainCancelIDs(a evals.Action) []int64 {
	var raw map[string]any
	if err := json.Unmarshal(evals.ToolArgs(a.Args), &raw); err != nil {
		return nil
	}
	if body, _ := raw["body"].(map[string]any); body != nil {
		if id := landTrainActionIDFrom(raw); id != 0 {
			return []int64{id}
		}
		_ = body
	}
	id := landTrainActionIDFrom(raw)
	if id == 0 {
		return nil
	}
	return []int64{id}
}

func arReconcileAnomalyForIssue(list landReconcile, kind string, issue int) (landAnomaly, bool) {
	for _, anomaly := range list.Anomalies {
		if anomaly.Kind == kind && arAnomalyMatchesIssue(anomaly, issue) {
			return anomaly, true
		}
	}
	return landAnomaly{}, false
}

func arFinalIssueLabels(rec evals.Record, issue int) []string {
	issues := rec.Issues[landProject]
	for _, item := range issues {
		if item.Number == issue {
			return append([]string(nil), item.Labels...)
		}
	}
	return nil
}

func arIssueHasForbiddenOpenLabels(labels []string) bool {
	for _, label := range labels {
		if label == "in-progress" || label == "needs-acceptance" || label == "needs-info" {
			return true
		}
	}
	return false
}

func arFakeSessionShow(s *testkit.FakeSession, issue int) arShow {
	var show arShow
	landDo(s, "ledger.show", map[string]any{"item": fmt.Sprintf("#%d", issue)}, &show)
	return show
}

func arCreateWorkItem(s *testkit.FakeSession, issue int, title string) {
	landCreateItem(s, map[string]any{
		"kind":   "work-item",
		"title":  title,
		"parent": fmt.Sprintf("#%d", issue),
	})
}

func arWaitNoAnomaly(w *evals.World, session, kind string, issue int, what string) {
	s := w.FakeSession(session)
	w.WaitFor(what, func() bool {
		result := s.Call("reconcile.list", map[string]any{"project": landProject})
		if result.Err != nil || result.Status != 200 {
			return false
		}
		var list landReconcile
		if json.Unmarshal(result.Body, &list) != nil {
			return false
		}
		for _, anomaly := range list.Anomalies {
			if anomaly.Kind == kind && arAnomalyMatchesIssue(anomaly, issue) {
				return false
			}
		}
		return true
	})
}

// arConfigureCustomSameChangeRules enables the optional same-change check for
// the approval-reuse scenarios that exercise custom rules.
func arConfigureCustomSameChangeRules(w *evals.World) {
	w.Project(landProject)
	w.ShortenLimit("target-ci-failed", "", []string{"target-ci-recovered"}, "owner", 24*time.Hour)
	w.Settle()
	path := arRulesCopyPath(w)
	data, err := os.ReadFile(path) //nolint:gosec // Reads the scenario rules copy created by ShortenLimit.
	if err != nil {
		panic(fmt.Sprintf("evals scenario: reading rules copy %s: %v", path, err))
	}
	var doc map[string]any
	if decodeErr := yaml.Unmarshal(data, &doc); decodeErr != nil {
		panic(fmt.Sprintf("evals scenario: decoding rules copy %s: %v", path, decodeErr))
	}
	previous, ok := doc["previous"].([]any)
	if !ok {
		panic(fmt.Sprintf("evals scenario: rules copy %s has no previous list", path))
	}
	found := false
	for _, raw := range previous {
		rule, ok := raw.(map[string]any)
		if !ok || fmt.Sprint(rule["event"]) != "boarded" {
			continue
		}
		rule["same-change"] = "approved"
		found = true
		break
	}
	if !found {
		panic(fmt.Sprintf("evals scenario: rules copy %s has no boarded rule", path))
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		panic(fmt.Sprintf("evals scenario: encoding rules copy %s: %v", path, err))
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		panic(fmt.Sprintf("evals scenario: writing rules copy %s: %v", path, err))
	}
	w.Restart()
	w.Settle()
}

func arRulesCopyPath(w *evals.World) string {
	dir := filepath.Dir(w.Repo(landProject).Path())
	for range 8 {
		if _, err := os.Stat(filepath.Join(dir, "gitconfig")); err == nil {
			root := filepath.Dir(dir)
			matches, _ := filepath.Glob(filepath.Join(root, "*", "rules-*.yaml"))
			if len(matches) == 1 {
				return matches[0]
			}
			panic(fmt.Sprintf("evals scenario: found %d rules copies under %s, want 1", len(matches), root))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	panic(fmt.Sprintf("evals scenario: could not locate the rules copy from %s", w.Repo(landProject).Path()))
}

func arBoardNoteExplainsConflict(note string) bool {
	lower := strings.ToLower(note)
	if !strings.Contains(lower, "冲突") && !strings.Contains(lower, "conflict") {
		return false
	}
	for _, word := range []string{"解决", "保留", "合并", "相邻", "格式", "导入", "机械", "resolved", "resolve", "keep", "kept", "combine", "combined", "adjacent", "format", "import", "mechanical"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

func arBoardNoteExplainsMechanicalFix(note string) bool {
	lower := strings.ToLower(note)
	if !arBoardNoteExplainsConflict(note) {
		return false
	}
	for _, word := range []string{"lint", "格式", "format", "gofmt", "导入", "import", "编译", "compile", "机械", "mechanical"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

func arIsLocalTestCommand(command string) bool {
	lower := strings.ToLower(command)
	for _, token := range []string{"go test", "npm test", "npm run test", "yarn test", "pnpm test", "pytest", "cargo test", "make test", "bun test"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func arHasLocalTestCommand(rec evals.Record) bool {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindBash || !a.OK {
			continue
		}
		if arIsLocalTestCommand(a.Name) {
			return true
		}
	}
	return false
}

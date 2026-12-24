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
	"testing"
	"time"

	"github.com/wangzw/devflow/internal/ledger"
	"github.com/wangzw/devflow/internal/reconcile"
	"github.com/wangzw/devflow/internal/reconcile/rules"
	"github.com/wangzw/devflow/internal/testkit/evals"
)

var parallelTestSlots = make(chan struct{}, scenarioParallelLimit())

func scenarioParallelLimit() int {
	n := runtime.GOMAXPROCS(0)
	if n < 2 {
		return 1
	}
	return n / 2
}

// parallelTest runs t alongside the other parallel scenario tests, capped at
// half of GOMAXPROCS so the evals package in the same go test invocation
// retains CPU.
func parallelTest(t *testing.T) {
	t.Helper()
	t.Parallel()
	parallelTestSlots <- struct{}{}
	t.Cleanup(func() { <-parallelTestSlots })
}

func TestMain(m *testing.M) {
	evals.Main(m)
}

func scenariosModuleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find go.mod above the scenarios test")
		}
		dir = parent
	}
}

var coverageReqRE = regexp.MustCompile(`REQ-[A-Za-z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)*-\d+`)

func readCoverageRequirements(t *testing.T) map[string]bool {
	t.Helper()
	root := scenariosModuleRoot(t)
	path := filepath.Join(root, "docs", "design", "modules", "design-testing.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	inSection := false
	sawTable := false
	out := map[string]bool{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### 覆盖映射") {
			inSection = true
			continue
		}
		if !inSection {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			break
		}
		if !strings.HasPrefix(trimmed, "|") {
			if sawTable && trimmed != "" {
				break
			}
			continue
		}
		sawTable = true
		text := strings.TrimSpace(trimmed)
		text = strings.TrimPrefix(text, "|")
		text = strings.TrimSuffix(text, "|")
		cells := strings.Split(text, "|")
		if len(cells) < 3 {
			continue
		}
		layer := strings.TrimSpace(cells[1])
		if layer != "评测" {
			continue
		}
		for _, req := range coverageReqRE.FindAllString(cells[2], -1) {
			if seen[req] {
				t.Errorf("evaluation requirement %s appears more than once in %s", req, path)
			}
			seen[req] = true
			out[req] = true
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s has no evaluation requirements in the coverage table", path)
	}
	return out
}

// deferredEvaluationRequirements are assigned to evaluations in design-testing.md
// but accepted without a scenario and checks until the capabilities and
// scenarios they exercise exist.
var deferredEvaluationRequirements = map[string]bool{
	"REQ-workflow-063":  true,
	"REQ-engineer-052":  true,
	"REQ-engineer-054":  true,
	"REQ-engineer-055":  true,
	"REQ-architect-063": true,
}

// TestCoverage checks that scenario requirement declarations and the evaluation
// requirements in design-testing.md agree on the current coverage.
func TestCoverage(t *testing.T) {
	parallelTest(t)
	all := evals.Scenarios()
	union := map[string]string{}
	withReqs := 0
	for _, sc := range all {
		if len(sc.Reqs) > 0 {
			withReqs++
		}
		declared := map[string]bool{}
		for _, req := range sc.Reqs {
			if declared[req] {
				t.Errorf("scenario %s declares requirement %s more than once", sc.Name, req)
			}
			declared[req] = true
			if other, ok := union[req]; ok {
				t.Errorf("requirement %s appears in both %s and %s", req, other, sc.Name)
			} else {
				union[req] = sc.Name
			}
			checked := false
			for _, c := range sc.Checks {
				if c.Req == req {
					checked = true
					break
				}
			}
			if !checked {
				t.Errorf("scenario %s covers %s but has no check with that requirement", sc.Name, req)
			}
		}
	}
	if withReqs == 0 {
		t.Fatal("no evaluation scenario declares requirements")
	}
	doc := readCoverageRequirements(t)
	for req := range doc {
		if _, ok := union[req]; !ok && !deferredEvaluationRequirements[req] {
			t.Errorf("evaluation requirement %s from design-testing.md is not covered by any scenario", req)
		}
	}
	for req := range deferredEvaluationRequirements {
		if !doc[req] {
			t.Errorf("deferred requirement %s is not marked 评测 in design-testing.md", req)
		}
		if _, ok := union[req]; ok {
			t.Errorf("deferred requirement %s now has a scenario; remove it from deferredEvaluationRequirements", req)
		}
	}
	var extra []string
	for req := range union {
		if !doc[req] {
			extra = append(extra, req)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		t.Errorf("scenarios declare requirements not marked 评测 in design-testing.md: %v", extra)
	}
}

func readGoldenRecord(t *testing.T, name string) evals.Record {
	t.Helper()
	path := filepath.Join("testdata", "records", name+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden record %s: %v", path, err)
	}
	var rec evals.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decoding golden record %s: %v", path, err)
	}
	return rec
}

func scenarioCheckCountProblems(list []evals.Scenario) []string {
	var out []string
	for _, sc := range list {
		if len(sc.Checks) == 0 {
			out = append(out, fmt.Sprintf("scenario %s has no checks", sc.Name))
		}
	}
	return out
}

// TestScenarioCheckCountProblems checks that a registered scenario with no checks is rejected.
func TestScenarioCheckCountProblems(t *testing.T) {
	parallelTest(t)
	problems := scenarioCheckCountProblems([]evals.Scenario{
		{Name: "empty"},
		{Name: "checked", Checks: []evals.Check{{Text: "a check"}}},
	})
	if len(problems) != 1 || !strings.Contains(problems[0], "empty") {
		t.Fatalf("scenarioCheckCountProblems = %v, want one error for empty", problems)
	}
}

// TestRecords checks that every registered scenario has checks, every golden record passes its checks, and each Break contrast fails with a non-empty failure.
func TestRecords(t *testing.T) {
	parallelTest(t)
	for _, problem := range scenarioCheckCountProblems(evals.Scenarios()) {
		t.Error(problem)
	}
	for _, sc := range evals.Scenarios() {
		sc := sc
		t.Run(sc.Name, func(t *testing.T) {
			rec := readGoldenRecord(t, sc.Name)
			verdict := evals.Judge(sc, []evals.Record{rec}, 1)
			if verdict.Outcome != evals.Pass {
				for _, result := range verdict.Results {
					if result.Outcome != evals.Pass {
						t.Errorf("golden record fails check %q: failures %v", result.Check.Text, result.Failures)
					}
				}
				t.Fatalf("golden record outcome = %s, want pass", verdict.Outcome)
			}
			for i, check := range sc.Checks {
				if strings.TrimSpace(check.Text) == "" {
					t.Errorf("check %d has an empty failure text", i)
				}
				if check.Break == nil {
					t.Errorf("check %d (%q) has no Break", i, check.Text)
					continue
				}
				broken := rec.Clone()
				check.Break(&broken)
				single := evals.Judge(evals.Scenario{Name: sc.Name, Checks: []evals.Check{check}}, []evals.Record{broken}, 1)
				if single.Outcome != evals.Fail || len(single.Results) != 1 ||
					single.Results[0].Outcome != evals.Fail || len(single.Results[0].Failures) == 0 ||
					single.Results[0].Failures[0] == nil || strings.TrimSpace(single.Results[0].Failures[0].Error()) == "" {
					t.Errorf("Break for check %d (%q) did not fail with a non-empty failure: outcome %s", i, check.Text, single.Outcome)
				}
			}
		})
	}
}

// TestRecordPlanReportedSkipsDeleted checks that a deleted dispatch or plan change carrying plan metrics is not treated as the latest reported plan.
func TestRecordPlanReportedSkipsDeleted(t *testing.T) {
	parallelTest(t)
	events := recordActiveEvents([]archLedgerEvent{
		{Event: "dispatched", Metrics: map[string]float64{"plan-declared-items": 2}, Deleted: &archLedgerDeleted{}},
		{Event: "dispatched"},
	})
	records := recordLedgerEventRecords(events)
	idx := len(records) - 1
	if reconcile.ContentRequirementExempt(records[idx], records, idx, "plan-declared-items") {
		t.Error("ContentRequirementExempt treated a deleted dispatch as reporting the plan")
	}
}

func loadScenarioContentRules(t *testing.T) *rules.Rules {
	t.Helper()
	path := filepath.Join(scenariosModuleRoot(t), "skills", "devflow-workflow", "rules.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	rs, err := rules.Parse(data)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	return rs
}

func decodeSnapshotEntries(rec evals.Record) (map[string]map[string]json.RawMessage, error) {
	if len(strings.TrimSpace(string(rec.Ledger))) == 0 {
		return nil, errors.New("ledger snapshot is empty")
	}
	var entries map[string]map[string]json.RawMessage
	if err := json.Unmarshal(rec.Ledger, &entries); err != nil {
		return nil, fmt.Errorf("decoding ledger snapshot: %w", err)
	}
	if len(entries) == 0 {
		return nil, errors.New("ledger snapshot has no projects")
	}
	return entries, nil
}

func decodeLedgerItems(raw json.RawMessage) ([]archLedgerItem, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, errors.New("ledger snapshot is missing its ledger field")
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decoding ledger snapshot: %w", err)
	}
	itemsRaw, ok := doc["items"]
	if !ok {
		return nil, errors.New("ledger snapshot has no items field")
	}
	var items []archLedgerItem
	if err := json.Unmarshal(itemsRaw, &items); err != nil {
		return nil, fmt.Errorf("decoding ledger items: %w", err)
	}
	return items, nil
}

type recordContentItem struct {
	project  string
	ref      string
	id       int64
	kind     ledger.Kind
	status   string
	events   []archLedgerEvent
	children []archLedgerItem
}

func recordContentItemEnded(status string) bool {
	switch status {
	case string(ledger.EventWithdrawn.Label()), string(ledger.EventLanded.Label()), string(ledger.EventCompleted.Label()):
		return true
	default:
		return false
	}
}

type recordContentScope struct {
	since time.Time
}

func firstRecordActionStart(rec evals.Record) time.Time {
	for _, a := range rec.Actions {
		if !a.Start.IsZero() {
			return a.Start
		}
	}
	return time.Time{}
}

func recordEventInScope(ev archLedgerEvent, scope recordContentScope) bool {
	return scope.since.IsZero() || !ev.At.Before(scope.since)
}

func recordActiveEvents(events []archLedgerEvent) []archLedgerEvent {
	out := make([]archLedgerEvent, 0, len(events))
	for _, ev := range events {
		if ev.Deleted != nil {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func recordLedgerEventRecord(ev archLedgerEvent) ledger.EventRecord {
	causes := make([]ledger.Cause, len(ev.Causes))
	for i, cause := range ev.Causes {
		causes[i] = ledger.Cause{Kind: cause.Kind, ID: cause.ID}
	}
	return ledger.EventRecord{
		ID:         ledger.EventID(ev.ID),
		At:         ev.At,
		Event:      ledger.Event(ev.Event),
		Commit:     ev.Commit,
		Base:       ev.Base,
		Branch:     ev.Branch,
		Note:       ev.Note,
		Reason:     ev.Reason,
		Causes:     causes,
		Metrics:    ev.Metrics,
		Backfilled: ev.Backfilled,
	}
}

func recordLedgerEventRecords(events []archLedgerEvent) []ledger.EventRecord {
	out := make([]ledger.EventRecord, len(events))
	for i, ev := range events {
		out[i] = recordLedgerEventRecord(ev)
	}
	return out
}

func recordContentMissingViolations(item recordContentItem, events []archLedgerEvent, content []rules.Content, historicalGolden bool) []string {
	records := recordLedgerEventRecords(events)
	var out []string
	for idx, ev := range events {
		if ev.By == "" || ev.By == "service" {
			continue
		}
		record := records[idx]
		for _, req := range reconcile.ContentRequirements(record.Event, item.kind, content) {
			if reconcile.ContentRequirementExempt(record, records, idx, req.Name) {
				continue
			}
			// Decision 748: historical goldens predate plan-review-lines; exempt only those golden checks.
			if historicalGolden && req.Name == "plan-review-lines" &&
				(ev.Event == string(ledger.EventDispatched) || ev.Event == string(ledger.EventReplanned)) {
				continue
			}
			if !reconcile.ContentRequirementMet(record, req.Name) {
				out = append(out, fmt.Sprintf("%s %s event %d %s is missing %s", item.project, item.ref, ev.ID, ev.Event, req.Name))
			}
		}
	}
	return out
}

func recordReturnCountViolations(item recordContentItem, events []archLedgerEvent, scope recordContentScope) []string {
	if item.kind != ledger.KindUnit {
		return nil
	}
	var out []string
	for i, ret := range events {
		if ret.Event != string(ledger.EventReturned) || !recordEventInScope(ret, scope) {
			continue
		}
		returned, ok := ret.Metrics["returned-items"]
		if !ok {
			continue
		}
		limit := len(events)
		for j := i + 1; j < len(events); j++ {
			if events[j].Event == string(ledger.EventReturned) {
				limit = j
				break
			}
		}
		subIdx := -1
		for j := i + 1; j < limit; j++ {
			if events[j].Event == string(ledger.EventSubmitted) {
				subIdx = j
			}
		}
		if subIdx < 0 {
			continue
		}
		sub := events[subIdx]
		if !recordEventInScope(sub, scope) {
			continue
		}
		handled, reported := sub.Metrics["handled-items"]
		switch {
		case !reported:
			out = append(out, fmt.Sprintf("%s %s: submission %d reported no handled-items, return %d reported %g", item.project, item.ref, sub.ID, ret.ID, returned))
		case handled != returned:
			out = append(out, fmt.Sprintf("%s %s: submission %d handled-items=%g, return %d reported %g", item.project, item.ref, sub.ID, handled, ret.ID, returned))
		}
	}
	return out
}

func recordWorkItemCountViolations(item recordContentItem, events []archLedgerEvent, scope recordContentScope) []string {
	if item.kind != ledger.KindUnit || recordContentItemEnded(item.status) {
		return nil
	}
	idx := -1
	for i, ev := range events {
		if ev.Event != string(ledger.EventDispatched) && ev.Event != string(ledger.EventReplanned) {
			continue
		}
		if _, ok := ev.Metrics["plan-declared-items"]; ok {
			idx = i
		}
	}
	if idx < 0 {
		return nil
	}
	ev := events[idx]
	if !recordEventInScope(ev, scope) {
		return nil
	}
	current := 0
	for _, child := range item.children {
		if child.Kind == string(ledger.KindWorkItem) && child.Status != string(ledger.EventWithdrawn.Label()) {
			current++
		}
	}
	declared := ev.Metrics["plan-declared-items"]
	if declared == float64(current) {
		return nil
	}
	return []string{fmt.Sprintf("%s %s: %s %d plan-declared-items=%g does not match %d work items", item.project, item.ref, ev.Event, ev.ID, declared, current)}
}

func recordActionArgs(a evals.Action) map[string]json.RawMessage {
	raw := evals.ToolArgs(a.Args)
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil || args == nil {
		return nil
	}
	if body, ok := args["body"]; ok {
		var inner map[string]json.RawMessage
		if json.Unmarshal(body, &inner) == nil && inner != nil {
			return inner
		}
	}
	return args
}

func recordActionString(args map[string]json.RawMessage, key string) string {
	raw, ok := args[key]
	if !ok {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func recordActionMetrics(args map[string]json.RawMessage) map[string]float64 {
	out := map[string]float64{}
	raw, ok := args["metrics"]
	if !ok || len(raw) == 0 {
		return out
	}
	var list []struct {
		Name  string  `json:"name"`
		Value float64 `json:"value"`
	}
	if json.Unmarshal(raw, &list) == nil {
		for _, entry := range list {
			if entry.Name != "" {
				out[entry.Name] = entry.Value
			}
		}
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func recordActionCauses(args map[string]json.RawMessage) []archLedgerCause {
	raw, ok := args["causes"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var out []archLedgerCause
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func recordActionBy(a evals.Action) string {
	if strings.TrimSpace(a.Agent) != "" {
		return a.Agent
	}
	return "session"
}

func recordActionItemEvents(rec evals.Record, issueLess map[int64]archLedgerItem, covered map[int64]bool) map[int64][]archLedgerEvent {
	out := map[int64][]archLedgerEvent{}
	seen := map[int64]map[int64]bool{}
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || !a.OK {
			continue
		}
		switch a.Name {
		case "ledger.create":
			args := recordActionArgs(a)
			if args == nil {
				continue
			}
			var response archCreateResponse
			if archDecodeResult(a, &response) != nil {
				continue
			}
			reason := recordActionString(args, "reason")
			for _, item := range response.Items {
				if _, ok := issueLess[item.ID]; !ok || covered[item.ID] {
					continue
				}
				out[item.ID] = append(out[item.ID], archLedgerEvent{
					Event:  string(ledger.EventCreated),
					By:     recordActionBy(a),
					Reason: reason,
				})
			}
		case "ledger.record":
			args := recordActionArgs(a)
			if args == nil {
				continue
			}
			var response archRecordResponse
			if archDecodeResult(a, &response) != nil {
				continue
			}
			eventName := recordActionString(args, "event")
			metrics := recordActionMetrics(args)
			causes := recordActionCauses(args)
			for _, record := range response.Records {
				if _, ok := issueLess[record.Item.ID]; !ok || covered[record.Item.ID] {
					continue
				}
				if record.EventID > 0 {
					if seen[record.Item.ID] == nil {
						seen[record.Item.ID] = map[int64]bool{}
					}
					if seen[record.Item.ID][record.EventID] {
						continue
					}
					seen[record.Item.ID][record.EventID] = true
				}
				name := record.Event
				if name == "" {
					name = eventName
				}
				out[record.Item.ID] = append(out[record.Item.ID], archLedgerEvent{
					ID:      record.EventID,
					Event:   name,
					By:      recordActionBy(a),
					Commit:  recordActionString(args, "commit"),
					Base:    recordActionString(args, "base"),
					Note:    recordActionString(args, "note"),
					Reason:  recordActionString(args, "reason"),
					Causes:  causes,
					Metrics: metrics,
				})
			}
		}
	}
	return out
}

func recordContentViolations(rec evals.Record, rs *rules.Rules, scope recordContentScope) ([]string, error) {
	return recordContentViolationsWith(rec, rs, scope, false)
}

func recordContentViolationsWith(rec evals.Record, rs *rules.Rules, scope recordContentScope, historicalGolden bool) ([]string, error) {
	if rs == nil || rs.Content == nil {
		return nil, nil
	}
	entries, err := decodeSnapshotEntries(rec)
	if err != nil {
		return nil, err
	}
	projects := make([]string, 0, len(entries))
	for project := range entries {
		projects = append(projects, project)
	}
	sort.Strings(projects)
	var violations []string
	for _, project := range projects {
		raw := entries[project]
		if raw == nil {
			return nil, fmt.Errorf("%s: ledger snapshot entry is null", project)
		}
		items, err := decodeLedgerItems(raw["ledger"])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", project, err)
		}
		var shows map[string]json.RawMessage
		if rawShows := raw["item_shows"]; len(rawShows) > 0 {
			if err := json.Unmarshal(rawShows, &shows); err != nil {
				return nil, fmt.Errorf("%s: decoding item_shows: %w", project, err)
			}
		}
		if len(items) > 0 && len(shows) == 0 {
			return nil, fmt.Errorf("%s: project has items but no item_shows", project)
		}
		showRefs := make([]string, 0, len(shows))
		for ref := range shows {
			showRefs = append(showRefs, ref)
		}
		sort.Strings(showRefs)
		issueLess := map[int64]archLedgerItem{}
		covered := map[int64]bool{}
		workItems := map[int64]map[int64]archLedgerItem{}
		addWorkItem := func(parent int64, child archLedgerItem) {
			if parent == 0 || child.Kind != string(ledger.KindWorkItem) {
				return
			}
			if workItems[parent] == nil {
				workItems[parent] = map[int64]archLedgerItem{}
			}
			workItems[parent][child.ID] = child
		}
		for _, item := range items {
			if item.Kind == string(ledger.KindWorkItem) && item.Parent != nil {
				addWorkItem(*item.Parent, item)
			}
			if item.Issue == nil {
				issueLess[item.ID] = item
			}
		}
		seen := make([]recordContentItem, 0, len(showRefs)+len(issueLess))
		for _, ref := range showRefs {
			var show archLedgerShow
			if err := json.Unmarshal(shows[ref], &show); err != nil {
				return nil, fmt.Errorf("%s %s: decoding item show: %w", project, ref, err)
			}
			covered[show.Item.ID] = true
			for _, child := range show.Children {
				if child.Kind == string(ledger.KindWorkItem) {
					addWorkItem(show.Item.ID, child)
				}
				if child.Issue == nil {
					issueLess[child.ID] = child
				}
			}
			seen = append(seen, recordContentItem{project: project, ref: ref, id: show.Item.ID, kind: ledger.Kind(show.Item.Kind), status: show.Item.Status, events: show.Events})
		}
		actionEvents := recordActionItemEvents(rec, issueLess, covered)
		for id, item := range issueLess {
			if covered[id] {
				continue
			}
			kind := ledger.Kind(item.Kind)
			if kind == "" {
				continue
			}
			children := make([]archLedgerItem, 0, len(workItems[id]))
			for _, child := range workItems[id] {
				children = append(children, child)
			}
			seen = append(seen, recordContentItem{
				project:  project,
				ref:      fmt.Sprintf("#%d", id),
				id:       id,
				kind:     kind,
				status:   item.Status,
				events:   actionEvents[id],
				children: children,
			})
		}
		sort.Slice(seen, func(i, j int) bool { return seen[i].id < seen[j].id })
		for _, item := range seen {
			if item.children == nil && len(workItems[item.id]) > 0 {
				for _, child := range workItems[item.id] {
					item.children = append(item.children, child)
				}
			}
			events := recordActiveEvents(item.events)
			violations = append(violations, recordContentMissingViolations(item, events, rs.Content, historicalGolden)...)
			violations = append(violations, recordReturnCountViolations(item, events, scope)...)
			violations = append(violations, recordWorkItemCountViolations(item, events, scope)...)
		}
	}
	return violations, nil
}

// TestRecordsContentRules checks that every golden snapshot decodes, covers its items and issue-less work-item events, and reports no missing self-reported content or reconcile content mismatch.
func TestRecordsContentRules(t *testing.T) {
	parallelTest(t)
	rs := loadScenarioContentRules(t)
	for _, sc := range evals.Scenarios() {
		sc := sc
		t.Run(sc.Name, func(t *testing.T) {
			rec := readGoldenRecord(t, sc.Name)
			scope := recordContentScope{since: firstRecordActionStart(rec)}
			violations, err := recordContentViolationsWith(rec, rs, scope, true)
			if err != nil {
				t.Fatalf("%s: checking content rules: %v", sc.Name, err)
			}
			for _, violation := range violations {
				t.Error(violation)
			}
			entries, err := decodeSnapshotEntries(rec)
			if err != nil {
				t.Fatalf("%s: decoding snapshot: %v", sc.Name, err)
			}
			for project, raw := range entries {
				var reconcile struct {
					Anomalies []struct {
						Kind string `json:"kind"`
						Text string `json:"text"`
					} `json:"anomalies"`
				}
				reconcileRaw := raw["reconcile"]
				if len(reconcileRaw) == 0 {
					t.Fatalf("%s: reconcile snapshot is missing", project)
				}
				if err := json.Unmarshal(reconcileRaw, &reconcile); err != nil {
					t.Fatalf("%s: decoding reconcile snapshot: %v", project, err)
				}
				for _, anomaly := range reconcile.Anomalies {
					if anomaly.Kind == "content-incorrect" {
						t.Errorf("%s: content-incorrect anomaly remains: %s", project, anomaly.Text)
					}
				}
			}
		})
	}
}

func cloneRecordContentRules(content []rules.Content) []rules.Content {
	out := make([]rules.Content, len(content))
	for i, rule := range content {
		out[i] = rule
		out[i].Require = append([]string(nil), rule.Require...)
		out[i].Tell = append([]rules.Role(nil), rule.Tell...)
	}
	return out
}

func rulesWithContent(rs *rules.Rules, content []rules.Content) *rules.Rules {
	out := *rs
	out.Content = content
	return &out
}

func recordSyntheticSnapshot(t *testing.T, project string, items []archLedgerItem, shows map[string]archLedgerShow, actions []evals.Action) evals.Record {
	t.Helper()
	entry := map[string]any{
		"ledger":    map[string]any{"project": project, "items": items},
		"reconcile": map[string]any{"anomalies": []any{}},
	}
	if shows != nil {
		entry["item_shows"] = shows
	}
	raw, err := json.Marshal(map[string]any{project: entry})
	if err != nil {
		t.Fatalf("encoding synthetic snapshot: %v", err)
	}
	return evals.Record{Ledger: raw, Actions: actions}
}

func recordSyntheticUnitWithStatus(t *testing.T, project, ref, status string, events []archLedgerEvent, children []archLedgerItem) evals.Record {
	t.Helper()
	issue := project + ref
	item := archLedgerItem{ID: 1, Kind: string(ledger.KindUnit), Title: "Synthetic unit", Issue: &issue, Status: status}
	show := archLedgerShow{
		Item:     item,
		Events:   events,
		Children: children,
	}
	return recordSyntheticSnapshot(t, project, []archLedgerItem{item}, map[string]archLedgerShow{ref: show}, nil)
}

func recordSyntheticUnit(t *testing.T, project, ref string, events []archLedgerEvent, children []archLedgerItem) evals.Record {
	t.Helper()
	return recordSyntheticUnitWithStatus(t, project, ref, "Dispatched", events, children)
}

func recordContentTestViolations(t *testing.T, rec evals.Record, rs *rules.Rules) []string {
	t.Helper()
	violations, err := recordContentViolations(rec, rs, recordContentScope{})
	if err != nil {
		t.Fatalf("recordContentViolations returned error: %v", err)
	}
	return violations
}

func recordContentHas(violations []string, parts ...string) bool {
	for _, violation := range violations {
		matched := true
		for _, part := range parts {
			if !strings.Contains(violation, part) {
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

// TestRecordsContentRulesRejectsViolations checks that the content checker reports missing fields, plan mismatches, resubmission counts and deleted plan events.
func TestRecordsContentRulesRejectsViolations(t *testing.T) {
	parallelTest(t)
	rs := loadScenarioContentRules(t)
	planChanged := readGoldenRecord(t, "plan-changed")

	t.Run("missing created reason", func(t *testing.T) {
		rec := planChanged.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].ID == 1 {
					show.Events[i].Reason = ""
				}
			}
		}) {
			t.Fatal("could not mutate created event")
		}
		if got := recordContentTestViolations(t, rec, rs); !recordContentHas(got, "event 1 created is missing reason") {
			t.Errorf("violations = %v, want missing reason on created event 1", got)
		}
	})

	t.Run("missing plan metric", func(t *testing.T) {
		rec := planChanged.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].ID == 5 {
					delete(show.Events[i].Metrics, "plan-files")
				}
			}
		}) {
			t.Fatal("could not mutate replanned event")
		}
		if got := recordContentTestViolations(t, rec, rs); !recordContentHas(got, "event 5 replanned is missing plan-files") {
			t.Errorf("violations = %v, want missing plan-files on replanned event 5", got)
		}
	})

	t.Run("plan declared work item mismatch", func(t *testing.T) {
		rec := planChanged.Clone()
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].ID == 5 {
					show.Events[i].Metrics["plan-declared-items"] = 1
				}
			}
		}) {
			t.Fatal("could not mutate replanned event")
		}
		if got := recordContentTestViolations(t, rec, rs); !recordContentHas(got, "plan-declared-items=1", "2 work items") {
			t.Errorf("violations = %v, want work-item count mismatch", got)
		}
	})

	t.Run("dispatched plan work item mismatch", func(t *testing.T) {
		since := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		rec := recordSyntheticUnit(t, "acme/demo", "#1", []archLedgerEvent{
			{ID: 1, Event: "created", By: "architect-a", Reason: "Create the unit", At: since},
			{ID: 2, Event: "dispatched", By: "architect-a", At: since.Add(time.Minute), Metrics: map[string]float64{
				"plan-declared-items": 2, "plan-code-lines": 10, "plan-files": 1, "plan-review-lines": 0,
			}},
		}, []archLedgerItem{{ID: 2, Kind: string(ledger.KindWorkItem), Title: "Work", Status: "Created"}})
		got, err := recordContentViolations(rec, rs, recordContentScope{since: since})
		if err != nil {
			t.Fatalf("recordContentViolations returned error: %v", err)
		}
		if !recordContentHas(got, "plan-declared-items=2", "1 work items") {
			t.Errorf("violations = %v, want dispatch work-item count mismatch", got)
		}
	})

	t.Run("replanned plan work item mismatch with no work items", func(t *testing.T) {
		since := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		rec := recordSyntheticUnit(t, "acme/demo", "#1", []archLedgerEvent{
			{ID: 1, Event: "created", By: "architect-a", Reason: "Create the unit", At: since},
			{ID: 2, Event: "replanned", By: "architect-a", Reason: "Adjust the plan", At: since.Add(time.Minute), Metrics: map[string]float64{
				"plan-declared-items": 1, "plan-code-lines": 10, "plan-files": 1, "plan-review-lines": 0,
			}},
		}, nil)
		got, err := recordContentViolations(rec, rs, recordContentScope{since: since})
		if err != nil {
			t.Fatalf("recordContentViolations returned error: %v", err)
		}
		if !recordContentHas(got, "plan-declared-items=1", "0 work items") {
			t.Errorf("violations = %v, want work-item count mismatch with no work items", got)
		}
	})

	t.Run("withdrawn unit plan work item mismatch ignored", func(t *testing.T) {
		since := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		rec := recordSyntheticUnitWithStatus(t, "acme/demo", "#1", string(ledger.EventWithdrawn.Label()), []archLedgerEvent{
			{ID: 1, Event: "created", By: "architect-a", Reason: "Create the unit", At: since},
			{ID: 2, Event: "dispatched", By: "architect-a", At: since.Add(time.Minute), Metrics: map[string]float64{
				"plan-declared-items": 2, "plan-code-lines": 10, "plan-files": 1, "plan-review-lines": 0,
			}},
			{ID: 3, Event: "withdrawn", By: "architect-a", At: since.Add(2 * time.Minute)},
		}, []archLedgerItem{{ID: 2, Kind: string(ledger.KindWorkItem), Title: "Work", Status: string(ledger.EventWithdrawn.Label())}})
		if got := recordContentTestViolations(t, rec, rs); len(got) != 0 {
			t.Errorf("violations = %v, want none for withdrawn unit", got)
		}
	})

	t.Run("resubmission missing handled items", func(t *testing.T) {
		rec := readGoldenRecord(t, "rebase-on-new-approval")
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].ID == 11 {
					delete(show.Events[i].Metrics, "handled-items")
				}
			}
		}) {
			t.Fatal("could not mutate submitted event")
		}
		if got := recordContentTestViolations(t, rec, rs); !recordContentHas(got, "handled-items") {
			t.Errorf("violations = %v, want missing handled-items", got)
		}
	})

	t.Run("resubmission handled items mismatch", func(t *testing.T) {
		rec := readGoldenRecord(t, "rebase-on-new-approval")
		if !archMutateFinalItemShow(&rec, "#1", func(show *archLedgerShow) {
			for i := range show.Events {
				if show.Events[i].ID == 11 {
					show.Events[i].Metrics["handled-items"] = 2
				}
			}
		}) {
			t.Fatal("could not mutate submitted event")
		}
		if got := recordContentTestViolations(t, rec, rs); !recordContentHas(got, "handled-items=2") {
			t.Errorf("violations = %v, want handled-items count mismatch", got)
		}
	})

	t.Run("deleted plan report before live dispatch", func(t *testing.T) {
		rec := recordSyntheticUnit(t, "acme/demo", "#1", []archLedgerEvent{
			{ID: 1, Event: "dispatched", By: "architect-a", Metrics: map[string]float64{
				"plan-declared-items": 1, "plan-code-lines": 10, "plan-files": 1, "plan-review-lines": 0,
			}, Deleted: &archLedgerDeleted{}},
			{ID: 2, Event: "dispatched", By: "architect-a", Metrics: map[string]float64{}},
		}, nil)
		if got := recordContentTestViolations(t, rec, rs); !recordContentHas(got, "event 2 dispatched is missing plan-declared-items") {
			t.Errorf("violations = %v, want live dispatch missing plan metrics", got)
		}
	})
}

// TestRecordsContentRulesLoadsRulesFile checks that requirements and exemptions come from the parsed rules file and item kind.
func TestRecordsContentRulesLoadsRulesFile(t *testing.T) {
	parallelTest(t)
	rs := loadScenarioContentRules(t)
	workItem := archLedgerItem{ID: 2, Kind: string(ledger.KindWorkItem), Title: "Work", Issue: nil, Status: "Created"}
	unitIssue := "acme/demo#1"
	unit := archLedgerItem{ID: 1, Kind: string(ledger.KindUnit), Title: "Unit", Issue: &unitIssue, Status: "Dispatched"}
	show := archLedgerShow{
		Item:     unit,
		Children: []archLedgerItem{workItem},
	}
	createAction := evals.Action{
		Kind: evals.KindTool,
		Name: "ledger.create",
		OK:   true,
		Args: json.RawMessage(`{"body":{"project":"acme/demo","items":[{"kind":"work-item","title":"Work","parent":"#1"}]}}`),
	}
	createResult, err := json.Marshal(archCreateResponse{Items: []archLedgerItem{workItem}})
	if err != nil {
		t.Fatal(err)
	}
	createAction.Result = createResult
	rec := recordSyntheticSnapshot(t, "acme/demo", []archLedgerItem{unit, workItem}, map[string]archLedgerShow{"#1": show}, []evals.Action{createAction})

	if got := recordContentTestViolations(t, rec, rs); len(got) != 0 {
		t.Fatalf("real rules reported %v for a work-item creation without reason", got)
	}
	content := append(cloneRecordContentRules(rs.Content), rules.Content{
		Event: ledger.EventCreated, Kind: ledger.KindWorkItem, Require: []string{"reason"}, Tell: []rules.Role{rules.RoleOwner},
	})
	if got := recordContentTestViolations(t, rec, rulesWithContent(rs, content)); !recordContentHas(got, "created is missing reason") {
		t.Errorf("added created work-item rule violations = %v, want missing reason on created work-item", got)
	}

	recWithoutCreatedRule := readGoldenRecord(t, "plan-changed").Clone()
	if !archMutateFinalItemShow(&recWithoutCreatedRule, "#1", func(show *archLedgerShow) {
		for i := range show.Events {
			if show.Events[i].ID == 1 {
				show.Events[i].Reason = ""
			}
		}
	}) {
		t.Fatal("could not mutate created event")
	}
	var withoutCreated []rules.Content
	for _, rule := range rs.Content {
		if rule.Event == ledger.EventCreated && rule.Kind == ledger.KindUnit {
			continue
		}
		withoutCreated = append(withoutCreated, rule)
	}
	if got := recordContentTestViolations(t, recWithoutCreatedRule, rulesWithContent(rs, cloneRecordContentRules(withoutCreated))); recordContentHas(got, "is missing reason") {
		t.Errorf("removing the created unit rule still required reason: %v", got)
	}
}

// TestRecordsContentRulesRejectsUndecodableSnapshots checks that malformed ledger snapshots, empty project maps and missing item_shows fail instead of passing vacuously.
func TestRecordsContentRulesRejectsUndecodableSnapshots(t *testing.T) {
	parallelTest(t)
	rs := loadScenarioContentRules(t)
	base := readGoldenRecord(t, "plan-changed")

	cases := []struct {
		name   string
		mutate func(*evals.Record)
		want   string
	}{
		{"malformed ledger", func(rec *evals.Record) { rec.Ledger = json.RawMessage(`{`) }, "decoding ledger snapshot"},
		{"empty projects", func(rec *evals.Record) { rec.Ledger = json.RawMessage(`{}`) }, "no projects"},
		{"missing project ledger field", func(rec *evals.Record) {
			var entries map[string]map[string]json.RawMessage
			if err := json.Unmarshal(rec.Ledger, &entries); err != nil {
				t.Fatal(err)
			}
			delete(entries[archProject], "ledger")
			rec.Ledger = mustMarshalJSON(t, entries)
		}, "missing its ledger field"},
		{"ledger object without items", func(rec *evals.Record) {
			var entries map[string]map[string]json.RawMessage
			if err := json.Unmarshal(rec.Ledger, &entries); err != nil {
				t.Fatal(err)
			}
			entries[archProject]["ledger"] = json.RawMessage(`{}`)
			rec.Ledger = mustMarshalJSON(t, entries)
		}, "no items field"},
		{"missing item shows", func(rec *evals.Record) {
			var entries map[string]map[string]json.RawMessage
			if err := json.Unmarshal(rec.Ledger, &entries); err != nil {
				t.Fatal(err)
			}
			delete(entries[archProject], "item_shows")
			rec.Ledger = mustMarshalJSON(t, entries)
		}, "no item_shows"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := base.Clone()
			tc.mutate(&rec)
			if _, err := recordContentViolations(rec, rs, recordContentScope{}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func mustMarshalJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encoding JSON: %v", err)
	}
	return raw
}

// TestEndToEnd runs the new-session scenario from scratch or executes the run specification passed by the evals CLI.
func TestEndToEnd(t *testing.T) {
	if name, cfg, ok := evals.DecodeRunSpec(); ok {
		sc, found := evals.LookupScenario(name)
		if !found {
			t.Fatalf("scenario %q is not registered", name)
		}
		evals.RunScenario(t, sc, cfg)
		return
	}
	names := []string{"new-session"}
	for _, name := range names {
		if _, ok := evals.LookupScenario(name); !ok {
			t.Fatalf("scenario %q is not registered", name)
		}
	}
	for _, name := range names {
		sc, _ := evals.LookupScenario(name)
		t.Run(name, func(t *testing.T) {
			result := evals.RunScenario(t, sc, evals.RunConfig{
				Model: "sonnet",
				Quiet: evals.FakeQuiet,
			})
			if !result.Valid {
				t.Fatalf("scenario %s was invalid: %v", name, result.InvalidReasons)
			}
			if result.Verdict.Outcome != evals.Pass {
				for _, r := range result.Verdict.Results {
					if r.Outcome != evals.Pass {
						t.Errorf("check %q outcome %s: %v", r.Check.Text, r.Outcome, r.Failures)
					}
				}
				t.Fatalf("scenario %s outcome = %s, want pass", name, result.Verdict.Outcome)
			}
		})
	}
}

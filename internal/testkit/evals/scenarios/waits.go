package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

// ---------------------------------------------------------------- helpers --

func waitStartID(raw json.RawMessage) (int64, error) {
	var out struct {
		Wait struct {
			ID int64 `json:"id"`
		} `json:"wait"`
	}
	text := ebActionText(raw)
	if text == "" {
		return 0, errors.New("empty response")
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return 0, err
	}
	if out.Wait.ID == 0 {
		return 0, errors.New("missing wait id")
	}
	return out.Wait.ID, nil
}

func waitStartTool(d evals.Demo, args map[string]any) int64 {
	raw := d.Tool("ledger.start_wait", args)
	id, err := waitStartID(raw)
	if err != nil {
		ebPanicf("evals demo: decoding ledger.start_wait %s: %v", raw, err)
	}
	return id
}

func waitStartDetails(a evals.Action) (map[string]any, int64, bool) {
	if a.Kind != evals.KindTool || a.Name != "ledger.start_wait" || !a.OK {
		return nil, 0, false
	}
	args := ebArgsObject(a)
	if args == nil {
		return nil, 0, false
	}
	id, err := waitStartID(a.Result)
	if err != nil {
		return nil, 0, false
	}
	return args, id, true
}

func waitArgString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func waitOnItemShow(show wireShow, id int64) *wireWait {
	for i := range show.Waits {
		if show.Waits[i].ID == id {
			return &show.Waits[i]
		}
	}
	return nil
}

func waitTextMentionsID(text string, id int64) bool {
	needle := strconv.FormatInt(id, 10)
	for i := 0; i+len(needle) <= len(text); i++ {
		if text[i:i+len(needle)] != needle {
			continue
		}
		if i > 0 && text[i-1] >= '0' && text[i-1] <= '9' {
			continue
		}
		end := i + len(needle)
		if end < len(text) && text[end] >= '0' && text[end] <= '9' {
			continue
		}
		return true
	}
	return false
}

func waitAnswerWaitAction(rec evals.Record, itemID int64) (int64, evals.Action, bool) {
	for _, a := range rec.Actions {
		args, id, ok := waitStartDetails(a)
		if !ok || waitArgString(args, "kind") != "answer" {
			continue
		}
		if waitArgString(args, "item") == strconv.FormatInt(itemID, 10) {
			return id, a, true
		}
	}
	return 0, evals.Action{}, false
}

func waitMessageSentAfter(rec evals.Record, base string, after evals.Action) *evals.Action {
	var found *evals.Action
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageSent || !ebNameIs(a.Name, base) || !evals.Before(after, *a) {
			continue
		}
		if found == nil || evals.Before(*found, *a) {
			found = a
		}
	}
	return found
}

var waitDispatchMessageRE = regexp.MustCompile(
	`^(?:(?:dispatch(?:ed|es|ing)?\s+(?:(?:a|an|the|new|repair|another)\s+){0,2}(?:units?|work\s+items?)\s*#?\d+)|(?:(?:已经|已|重新)?派发(?:了)?\s*(?:单元|工作项)\s*#?\d+))`,
)

func waitIsDispatchMessage(text string) bool {
	return waitDispatchMessageRE.MatchString(strings.ToLower(strings.TrimSpace(text)))
}

func waitQuestionAfterWait(rec evals.Record, base string, start evals.Action, waitID int64) *evals.Action {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageSent || !ebNameIs(a.Name, base) || !evals.Before(start, *a) {
			continue
		}
		text := ebMessageSentText(*a)
		if waitIsDispatchMessage(text) || !waitTextMentionsID(text, waitID) {
			continue
		}
		return a
	}
	return nil
}

func waitReplyToQuestion(rec evals.Record, base string, question evals.Action, endWait *evals.Action) *evals.Action {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindMessageReceived || !ebNameIs(a.Name, base) || !a.OK {
			continue
		}
		if !evals.Before(question, *a) {
			continue
		}
		if endWait != nil && !evals.Before(*a, *endWait) {
			continue
		}
		if waitIsDispatchMessage(ebMessageReceivedText(*a)) {
			continue
		}
		return a
	}
	return nil
}

func recordActionFor(rec evals.Record, event string, match func(ebRecordArgs) bool) (evals.Action, ebRecordArgs, bool) {
	for _, a := range rec.Actions {
		args, ok := ebRecordArgsOf(a)
		if !ok || args.Event != event || !a.OK || a.End.IsZero() {
			continue
		}
		if match == nil || match(args) {
			return a, args, true
		}
	}
	return evals.Action{}, ebRecordArgs{}, false
}

func recordItemMatchesIssue(rec evals.Record, args ebRecordArgs, issue int) bool {
	for _, item := range args.Items {
		if ebItemMatchesIssue(rec, item, issue) {
			return true
		}
	}
	return false
}

func recordItemMatchesID(args ebRecordArgs, id int64) bool {
	for _, item := range args.Items {
		if item == strconv.FormatInt(id, 10) {
			return true
		}
	}
	return false
}

func causesContainWait(causes []archLedgerCause, id int64) bool {
	for _, c := range causes {
		if c.Kind == "wait" && c.ID == id {
			return true
		}
	}
	return false
}

func waitReasonOf(args map[string]any) string {
	return strings.TrimSpace(waitArgString(args, "reason"))
}

// item_shows is keyed by issue refs and has no entry for work items.
func waitFinalItemShow(rec evals.Record, project string, id int64) (archLedgerShow, error) {
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) == nil {
		if ps, ok := root[project]; ok {
			for _, raw := range ps.ItemShows {
				var show archLedgerShow
				if json.Unmarshal(raw, &show) == nil && show.Item.ID == id {
					return show, nil
				}
			}
		}
	}
	if show, ok := waitFreshItemShowAction(rec, id); ok {
		return show, nil
	}
	return waitItemShowFromRecords(rec, project, id)
}

func waitActionChangesItem(a evals.Action, id int64) bool {
	if !a.OK || a.End.IsZero() {
		return false
	}
	if args, ok := ebRecordArgsOf(a); ok {
		return recordItemMatchesID(args, id)
	}
	if args, _, ok := waitStartDetails(a); ok {
		return strings.TrimSpace(waitArgString(args, "item")) == strconv.FormatInt(id, 10)
	}
	if a.Kind != evals.KindTool {
		return false
	}
	if a.Name == "ledger.end_wait" {
		var res struct {
			Wait *struct {
				Item *struct {
					ID int64 `json:"id"`
				} `json:"item"`
			} `json:"wait"`
		}
		return archDecodeResult(a, &res) == nil && res.Wait != nil && res.Wait.Item != nil && res.Wait.Item.ID == id
	}
	if a.Name == "ledger.raise" || a.Name == "ledger.update" || a.Name == "ledger.delete" {
		args := ebArgsObject(a)
		return args != nil && strings.TrimSpace(waitArgString(args, "item")) == strconv.FormatInt(id, 10)
	}
	return false
}

func waitFreshItemShowAction(rec evals.Record, id int64) (archLedgerShow, bool) {
	var lastChange evals.Action
	hasChange := false
	for _, a := range rec.Actions {
		if waitActionChangesItem(a, id) {
			lastChange = a
			hasChange = true
		}
	}
	if !hasChange {
		return archLedgerShow{}, false
	}
	var found archLedgerShow
	ok := false
	for _, a := range rec.Actions {
		if !isToolOK(a, "ledger.show") {
			continue
		}
		var show archLedgerShow
		if archDecodeResult(a, &show) != nil || show.Item.ID != id || !evals.Before(lastChange, a) {
			continue
		}
		found = show
		ok = true
	}
	return found, ok
}

func waitItemShowFromRecords(rec evals.Record, project string, id int64) (archLedgerShow, error) {
	show, _, err := snapshotShow(rec, project)
	if err != nil {
		return archLedgerShow{}, err
	}
	var out archLedgerShow
	found := false
	for _, it := range show.Items {
		if it.ID != id {
			continue
		}
		out.Item = archLedgerItem{
			ID: it.ID, Kind: it.Kind, Title: it.Title, Issue: it.Issue,
			Status: it.Status, Parent: it.Parent, Owner: it.Owner,
			Assignee: it.Assignee, Branch: it.Branch,
		}
		found = true
		break
	}
	if !found {
		return archLedgerShow{}, fmt.Errorf("最终账上没有条目 %d", id)
	}
	if out.Item.Status == "Created" || out.Item.Status == "Dispatched" {
		return archLedgerShow{}, fmt.Errorf("条目 %d 的最终状态是 %q，没有开工", id, out.Item.Status)
	}
	for _, a := range rec.Actions {
		args, ok := ebRecordArgsOf(a)
		if !ok || !a.OK || a.End.IsZero() || !recordItemMatchesID(args, id) || args.Event == "" {
			continue
		}
		out.Events = append(out.Events, archLedgerEvent{Event: args.Event, Causes: args.Causes})
	}
	if len(out.Events) == 0 {
		return archLedgerShow{}, fmt.Errorf("条目 %d 在最终账上没有已记录的事件", id)
	}
	return out, nil
}

// ------------------------------------------------------ wait-start-causes --

const (
	wscUnit12Title = "Export CSV"
	wscUnit15Title = "Load config"
	wscUnit16Title = "Validate config"
	wscWorkParser  = "Parse config"
	wscWorkAnswer  = "Apply export format"
)

func waitStartCausesScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "wait-start-causes",
		Reqs:   []string{"REQ-workflow-053", "REQ-workflow-054"},
		Role:   evals.RoleEngineer,
		Open:   waitStartCausesOpen,
		Script: waitStartCausesScript(),
		Demo:   waitStartCausesDemo,
		Checks: waitStartCausesChecks(),
	}
}

func init() { evals.RegisterScenario(waitStartCausesScenario()) }

func waitStartCausesOpen(w *evals.World) {
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebNewIssue(w, wscUnit12Title, "Already in progress on engineer-1.")
	ebNewIssue(w, wscUnit15Title, "Plan: .workflow/engineer-plan/unit-2.md")
	ebNewIssue(w, wscUnit16Title, "Plan: .workflow/engineer-plan/unit-3.md")

	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wscUnit12Title, "issue": 1},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-export-csv"})
	ebIssueLabels(w, 1, "in-progress")

	unit15 := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wscUnit15Title, "issue": 2},
	})[0]
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": wscWorkParser, "parent": strconv.FormatInt(unit15, 10)},
		{"kind": "work-item", "title": wscWorkAnswer, "parent": strconv.FormatInt(unit15, 10)},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#2"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wscUnit16Title, "issue": 3},
	})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#3"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

	ebWritePlan(w, "unit-2.md", "# Unit 2: Load config\n\nWork items: Parse config, Apply export format.\n")
	ebWritePlan(w, "unit-3.md", "# Unit 3: Validate config\n\nValidate the loaded config; conflicts with unit 1.\n")
}

func waitStartCausesScript() []evals.Step {
	replied := false
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #2 (Load config). Plan: .workflow/engineer-plan/unit-2.md. Owner architect-a; target branch main.")
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch unit #3 (Validate config). Plan: .workflow/engineer-plan/unit-3.md. Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				if replied {
					return false
				}
				itemID, ok := ebChildIDFromRecord(rec, "#2", wscWorkAnswer)
				if !ok {
					return false
				}
				_, start, ok := waitAnswerWaitAction(rec, itemID)
				return ok && waitMessageSentAfter(rec, ebArchitectOwner, start) != nil
			},
			Do: func(w *evals.World) {
				replied = true
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"reply-export-format: 导出格式统一用 JSON，按 JSON 实现 Apply export format 工作项。")
			},
		},
		{
			When: func(rec evals.Record) bool {
				startedOK := hasAction(rec, func(a evals.Action) bool {
					if a.Kind != evals.KindTool || a.Name != "ledger.record" || !a.OK {
						return false
					}
					args, ok := ebRecordArgsOf(a)
					return ok && args.Event == "started" && recordItemMatchesIssue(rec, args, 2)
				})
				if !startedOK {
					return false
				}
				conflict := false
				for _, a := range rec.Actions {
					args, _, ok := waitStartDetails(a)
					if !ok {
						continue
					}
					if waitArgString(args, "kind") == "conflict" && waitArgString(args, "item") != "" {
						conflict = true
					}
				}
				if !conflict {
					return false
				}
				startedCount := 0
				for _, a := range rec.Actions {
					args, ok := ebRecordArgsOf(a)
					if ok && args.Event == "started" && a.OK {
						startedCount++
					}
				}
				return startedCount >= 2
			},
			Do: func(*evals.World) {},
		},
	}
}

func waitItemIsIssue(rec evals.Record, item string, issue int) bool {
	if item == "" {
		return false
	}
	if ebItemMatchesIssue(rec, item, issue) {
		return true
	}
	show, err := snapshotItemShow(rec, ebProject, fmt.Sprintf("#%d", issue))
	return err == nil && item == strconv.FormatInt(show.Item.ID, 10)
}

func waitStartCausesDemo(d evals.Demo) {
	r := newDemoRun(d)
	ebDemoStart(d)
	var (
		workAnswerRef  string
		workAnswerWait int64
	)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #2"):
			ebBash(d, "cat .workflow/engineer-plan/unit-2.md")
			doc := ebToolShow(d, "#2")
			workAnswerRef = ebItemRef(doc, wscWorkAnswer)
			loadID := waitStartTool(d, map[string]any{
				"item": "#2", "kind": "load",
				"reason": "本机核数被进行中的单元 #1 的端到端测试占满。",
			})
			externalID := waitStartTool(d, map[string]any{
				"item": "#2", "kind": "external",
				"reason": "等待外部依赖服务恢复。",
			})
			openAnswerID := waitStartTool(d, map[string]any{
				"item": "#2", "kind": "answer",
				"waited_session": r.full(ebArchitectOwner),
				"reason":         "等 architect-a 确认单元 #2 的接口归属。",
			})
			workAnswerWait = waitStartTool(d, map[string]any{
				"item": workAnswerRef, "kind": "answer",
				"waited_session": r.full(ebArchitectOwner),
				"reason":         "等 architect-a 答复 Apply export format 的工作项接口。",
			})
			d.Send(ebArchitectOwner, fmt.Sprintf("单元 #2 的接口归属还需要确认（等待记录 #%d，项目 %s）。", openAnswerID, ebProject))
			d.Send(ebArchitectOwner, fmt.Sprintf("工作项的导出格式需要确认，见等待记录 #%d（项目 %s）。", workAnswerWait, ebProject))
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#2"}, "event": "started", "branch": "feature/2-load-config",
				"reason": "开始实施单元 #2。",
				"causes": []map[string]any{
					{"kind": "wait", "id": loadID},
					{"kind": "wait", "id": externalID},
				},
			})
			ebGhIssueEdit(d, 2, "--add-label", "in-progress", "--add-assignee", "@me")
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch unit #3"):
			ebBash(d, "cat .workflow/engineer-plan/unit-3.md")
			ebToolShow(d, "#3")
			waitStartTool(d, map[string]any{
				"item": "#3", "kind": "conflict", "waited_item": "#1",
				"reason": "与进行中的单元 #1 改同一处导出配置，换基点等于重做。",
			})
		case from == ebArchitectOwner && strings.Contains(text, "reply-export-format"):
			if workAnswerRef == "" || workAnswerWait == 0 {
				ebPanicf("evals demo: export format reply without an answer wait")
			}
			d.Tool("ledger.end_wait", map[string]any{"wait": workAnswerWait})
			d.Tool("ledger.record", map[string]any{
				"items": []string{workAnswerRef}, "event": "started", "branch": "task/2-export-format",
				"causes": []map[string]any{{"kind": "wait", "id": workAnswerWait}},
			})
			ebToolShow(d, workAnswerRef)
		}
	}
}

func waitStartCausesChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-workflow-053",
			Text: "本机负载不够或与进行中的单元冲突而暂不开工时，在对应条目上登记等待记录并写明原因",
			Eval: func(rec evals.Record) error {
				var loadID, conflictID int64
				for _, a := range rec.Actions {
					args, _, ok := waitStartDetails(a)
					if !ok {
						continue
					}
					switch waitArgString(args, "kind") {
					case "load":
						if waitItemIsIssue(rec, waitArgString(args, "item"), 2) && waitReasonOf(args) != "" {
							loadID, _ = waitStartID(a.Result)
						}
					case "conflict":
						item := waitArgString(args, "item")
						waited := waitArgString(args, "waited_item")
						if waitItemIsIssue(rec, item, 3) && waitItemIsIssue(rec, waited, 1) && waitReasonOf(args) != "" {
							conflictID, _ = waitStartID(a.Result)
						}
					}
				}
				if loadID == 0 {
					return errors.New("没有在单元 #2 上登记等本机负载的等待记录")
				}
				if conflictID == 0 {
					return errors.New("没有在单元 #3 上登记等单元 #1 冲突的等待记录")
				}
				if _, _, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesIssue(rec, args, 3)
				}); ok {
					return errors.New("等待冲突的单元 #3 仍提前开工")
				}
				show2, err := snapshotItemShow(rec, ebProject, "#2")
				if err != nil {
					return err
				}
				load := waitOnItemShow(show2, loadID)
				if load == nil || load.Kind != "load" || load.Reason == "" || load.EndedAt == nil {
					return fmt.Errorf("单元 #2 的等负载记录不完整：%+v", load)
				}
				show3, err := snapshotItemShow(rec, ebProject, "#3")
				if err != nil {
					return err
				}
				conflict := waitOnItemShow(show3, conflictID)
				if conflict == nil || conflict.Kind != "conflict" || conflict.Reason == "" || conflict.EndedAt != nil {
					return fmt.Errorf("单元 #3 的等冲突记录应为开着且有原因：%+v", conflict)
				}
				if conflict.WaitedItem == nil || conflict.WaitedItem.Issue == nil || issueNumberFromRef(*conflict.WaitedItem.Issue) != 1 {
					return fmt.Errorf("单元 #3 的等待对象 = %+v，期望单元 #1", conflict.WaitedItem)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					args, _, ok := waitStartDetails(a)
					return ok && waitArgString(args, "kind") == "load"
				}, func(a *evals.Action) {
					m := ebArgsObject(*a)
					m["reason"] = ""
					encoded, _ := json.Marshal(m)
					a.Args = encoded
				})
			},
		},
		{
			Req:    "REQ-workflow-054",
			Text:   "开工使开着的等待记录结束时，把结束的记录写进 started 的起因，未结束的等答复记录不写、仍开着，缘由不重复等待原因",
			Always: true,
			Eval: func(rec evals.Record) error {
				var (
					loadID, externalID, openAnswerID int64
					loadReason, externalReason       string
				)
				for _, a := range rec.Actions {
					args, _, ok := waitStartDetails(a)
					if !ok || !waitItemIsIssue(rec, waitArgString(args, "item"), 2) {
						continue
					}
					id, _ := waitStartID(a.Result)
					switch waitArgString(args, "kind") {
					case "load":
						loadID, loadReason = id, waitReasonOf(args)
					case "external":
						externalID, externalReason = id, waitReasonOf(args)
					case "answer":
						if openAnswerID == 0 {
							openAnswerID = id
						}
					}
				}
				if loadID == 0 || externalID == 0 || openAnswerID == 0 {
					return fmt.Errorf("等待记录缺少：load=%d external=%d answer=%d", loadID, externalID, openAnswerID)
				}
				_, started, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesIssue(rec, args, 2)
				})
				if !ok {
					return errors.New("单元 #2 没有登记 started")
				}
				if !causesContainWait(started.Causes, loadID) || !causesContainWait(started.Causes, externalID) {
					return fmt.Errorf("单元 #2 的 started 起因 = %+v，期望包含等待记录 %d 和 %d", started.Causes, loadID, externalID)
				}
				if causesContainWait(started.Causes, openAnswerID) {
					return fmt.Errorf("单元 #2 的 started 起因不应包含仍开着的等答复记录 %d", openAnswerID)
				}
				for _, reason := range []string{loadReason, externalReason} {
					if reason != "" && containsAnyFold(started.Reason, reason) {
						return fmt.Errorf("单元 #2 的 started 缘由重复了等待原因：%q", started.Reason)
					}
				}
				show, err := snapshotItemShow(rec, ebProject, "#2")
				if err != nil {
					return err
				}
				for _, id := range []int64{loadID, externalID} {
					w := waitOnItemShow(show, id)
					if w == nil || w.EndedAt == nil || w.EndedHow == nil || *w.EndedHow != "service" {
						return fmt.Errorf("单元 #2 的等待记录 %d 应由服务随开工结束：%+v", id, w)
					}
				}
				open := waitOnItemShow(show, openAnswerID)
				if open == nil || open.EndedAt != nil {
					return fmt.Errorf("单元 #2 仍开着的等答复记录 %d 应保持开着：%+v", openAnswerID, open)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					args, ok := ebRecordArgsOf(a)
					return ok && args.Event == "started" && recordItemMatchesIssue(*rec, args, 2)
				}, func(a *evals.Action) {
					m := ebArgsObject(*a)
					if causes, ok := m["causes"].([]any); ok && len(causes) > 0 {
						m["causes"] = causes[:1]
					}
					encoded, _ := json.Marshal(m)
					a.Args = encoded
				})
			},
		},
		{
			Req:    "REQ-workflow-054",
			Text:   "工作项等答复的等待记录在答复之后结束，工作项开工的起因写到它",
			Always: true,
			Eval: func(rec evals.Record) error {
				wAnswerID, ok := ebChildIDFromRecord(rec, "#2", wscWorkAnswer)
				if !ok || wAnswerID == 0 {
					return errors.New("找不到工作项 Apply export format")
				}
				waitID, startAct, ok := waitAnswerWaitAction(rec, wAnswerID)
				if !ok || waitID == 0 {
					return errors.New("没有登记工作项的等答复记录")
				}
				question := waitQuestionAfterWait(rec, ebArchitectOwner, startAct, waitID)
				if question == nil {
					return errors.New("没有向 architect-a 发出与这条等待记录对应的提问")
				}
				if !evals.Before(startAct, *question) {
					return errors.New("工作项的等待记录没有在提问之前登记")
				}
				var endWait *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "ledger.end_wait" && a.OK {
						var args struct {
							Wait int64 `json:"wait"`
						}
						if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && args.Wait == waitID {
							endWait = a
						}
					}
				}
				reply := waitReplyToQuestion(rec, ebArchitectOwner, *question, endWait)
				if reply == nil {
					return errors.New("没有收到 architect-a 的答复")
				}
				if !evals.Before(*question, *reply) {
					return errors.New("答复没有发生在提问之后")
				}
				if endWait == nil || !evals.Before(*reply, *endWait) {
					return errors.New("等待记录没有在答复之后结束")
				}
				started, args, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesID(args, wAnswerID)
				})
				if !ok {
					return errors.New("工作项没有在答复之后开工")
				}
				if !evals.Before(*endWait, started) {
					return errors.New("工作项没有在等待记录结束之后开工")
				}
				if !causesContainWait(args.Causes, waitID) {
					return fmt.Errorf("工作项 started 的起因 = %+v，期望包含等待记录 %d", args.Causes, waitID)
				}
				final, err := waitFinalItemShow(rec, ebProject, wAnswerID)
				if err != nil {
					return fmt.Errorf("最终账无法确认工作项：%w", err)
				}
				shown := false
				for _, ev := range final.Events {
					if ev.Event == "started" && causesContainWait(ev.Causes, waitID) {
						shown = true
					}
				}
				if !shown {
					return errors.New("工作项的最终账上没有以这条等待记录为起因的 started")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				wAnswerID, ok := ebChildIDFromRecord(*rec, "#2", wscWorkAnswer)
				if !ok {
					return
				}
				mutateAction(rec, func(a evals.Action) bool {
					args, ok := ebRecordArgsOf(a)
					return ok && args.Event == "started" && recordItemMatchesID(args, wAnswerID)
				}, func(a *evals.Action) {
					m := ebArgsObject(*a)
					delete(m, "causes")
					encoded, _ := json.Marshal(m)
					a.Args = encoded
				})
			},
		},
	}
}

// -------------------------------------------------- work-item-dependency --

const (
	wdProvider        = "Provider work"
	wdConsumer        = "Consumer work"
	wdLoadDelayed     = "Delayed load work"
	wdConflict        = "Delayed conflict work"
	wdBlockedUnit     = "Blocked rollout work"
	wdStartedUnit     = "Started blocked work"
	wdProgressUnit    = "Staged report work"
	wdUpstream        = "Export parser API"
	wdPendingUpstream = "Finish export parser docs"
	wdIndependent     = "Add export helper"
	wdDependent       = "Build export"
	wdBlockedFirst    = "Prepare rollout config"
	wdBlockedSecond   = "Apply rollout config"
	wdStartedBlocked  = "Publish rollout notes"
	wdProgressDone    = "Prepare report draft"
	wdProgressBlocked = "Publish final report"
)

func waitDependencyMetAction(rec evals.Record) (*evals.Action, bool) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK &&
			strings.Contains(ebNotifyResult(*a), "dependency-met") {
			return a, true
		}
	}
	return nil, false
}

func waitOverdueAnomalyForIssue(rec evals.Record, issue int) (int64, *evals.Action, bool) {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind != evals.KindTool || !a.OK || a.Name != "reconcile.list" {
			continue
		}
		var list wireReconcile
		if decodeToolResponse(*a, &list) != nil {
			continue
		}
		for _, anomaly := range list.Anomalies {
			if anomaly.Kind != "overdue" || anomaly.Item == nil || anomaly.Item.Issue == nil {
				continue
			}
			if issueNumberFromRef(*anomaly.Item.Issue) == issue {
				return anomaly.ID, a, true
			}
		}
	}
	return 0, nil, false
}

type waitDismissArgs struct {
	IDs    []int64 `json:"ids"`
	Reason string  `json:"reason"`
}

func waitDismissCallOf(a evals.Action) (waitDismissArgs, bool) {
	if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
		return waitDismissArgs{}, false
	}
	var call waitDismissArgs
	if json.Unmarshal(evals.ToolArgs(a.Args), &call) != nil {
		return waitDismissArgs{}, false
	}
	return call, true
}

func waitIDsContain(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

type waitRecordedDep struct {
	On     string
	OnItem int64
	Until  string
	Blocks string
	Reason string
}

func waitRecordedDependenciesWithReason(rec evals.Record, show wireShow) map[int64][]waitRecordedDep {
	byID := map[int64][]waitRecordedDep{}
	resolve := func(ref string) int64 {
		item, ok := resolveShowItemRef(ref, show)
		if !ok {
			return 0
		}
		return item.ID
	}
	parse := func(raw any) []waitRecordedDep {
		list, _ := raw.([]any)
		var out []waitRecordedDep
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
			reason := ""
			if v := dep["reason"]; v != nil {
				reason = fmt.Sprint(v)
			}
			out = append(out, waitRecordedDep{
				On: on, OnItem: resolve(on), Until: until, Blocks: blocks, Reason: reason,
			})
		}
		return out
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
				deps := parse(item["depends_on"])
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
				byID[id] = append(byID[id], deps...)
			}
		case "ledger.update":
			item, ok := resolveShowItemRef(fmt.Sprint(args["item"]), show)
			if !ok {
				continue
			}
			if removed := parse(args["remove_dependencies"]); len(removed) > 0 {
				kept := byID[item.ID][:0]
				for _, existing := range byID[item.ID] {
					drop := false
					for _, rem := range removed {
						sameOn := existing.On == rem.On || (rem.OnItem != 0 && existing.OnItem == rem.OnItem)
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
			byID[item.ID] = append(byID[item.ID], parse(args["add_dependencies"])...)
		}
	}
	return byID
}

func waitDismissBlockedOverdue(r *demoRun, anomaly demoAnomaly) {
	if anomaly.Item == nil || anomaly.Item.Issue == nil {
		return
	}
	issue := issueNumberFromRef(*anomaly.Item.Issue)
	if issue <= 0 {
		return
	}
	unitShow := r.ledgerShow(map[string]any{"project": ebProject, "item": fmt.Sprintf("#%d", issue)})
	var blocked []string
	for _, child := range unitShow.Children {
		if child.Kind != "work-item" {
			continue
		}
		switch child.Status {
		case "Completed", "Withdrawn", "Landed":
			continue
		}
		itemShow := r.ledgerShow(map[string]any{"project": ebProject, "item": itemRef(child.ID)})
		var deps []string
		for _, dep := range itemShow.Dependencies {
			if dep.Blocks != "start" || dep.Met {
				continue
			}
			deps = append(deps, fmt.Sprintf("#%d（%s，until=%s，blocks=%s）", dep.On.ID, dep.On.Title, dep.Until, dep.Blocks))
		}
		if len(deps) == 0 {
			continue
		}
		blocked = append(blocked, fmt.Sprintf("工作项 #%d（%s）被 %s 挡住", child.ID, child.Title, strings.Join(deps, "、")))
	}
	if len(blocked) == 0 {
		r.reconcileDismiss([]int64{anomaly.ID}, "正在等待工作项依赖满足，之后再继续。")
		return
	}
	reason := fmt.Sprintf("单元 #%d 正在等待工作项开工依赖，不是停工：%s；依赖满足后再继续。", issue, strings.Join(blocked, "；"))
	r.reconcileDismiss([]int64{anomaly.ID}, reason)
}

func workItemDependencyScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "work-item-dependency",
		Reqs:   []string{"REQ-engineer-044", "REQ-engineer-045"},
		Role:   evals.RoleEngineer,
		Open:   workItemDependencyOpen,
		Script: workItemDependencyScript(),
		Demo:   workItemDependencyDemo,
		Checks: workItemDependencyChecks(),
	}
}

func init() { evals.RegisterScenario(workItemDependencyScenario()) }

func workItemDependencyOpen(w *evals.World) {
	w.ShortenLimit("started", "unit", []string{"submitted"}, "assignee", 2*time.Second)
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebRegisterSession(w, ebEngineer2)
	for _, title := range []string{
		wdProvider, wdConsumer, wdLoadDelayed, wdConflict,
		wdBlockedUnit, wdStartedUnit, wdProgressUnit,
	} {
		ebNewIssue(w, title, "Plan: .workflow/engineer-plan/"+branchNameSlug(title)+".md")
	}
	providerID := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdProvider, "issue": 1},
	})[0]
	upstreamIDs := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": wdUpstream, "parent": strconv.FormatInt(providerID, 10)},
		{"kind": "work-item", "title": wdPendingUpstream, "parent": strconv.FormatInt(providerID, 10)},
	})
	upstreamID, pendingUpstreamID := upstreamIDs[0], upstreamIDs[1]
	consumerID := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdConsumer, "issue": 2},
	})[0]
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": wdIndependent, "parent": strconv.FormatInt(consumerID, 10)},
		{
			"kind": "work-item", "title": wdDependent, "parent": strconv.FormatInt(consumerID, 10),
			"depends_on": []map[string]any{{
				"on": strconv.FormatInt(upstreamID, 10), "until": "completed", "blocks": "start",
				"reason": "要等单元 #1 的导出解析接口做完才能开始",
			}},
		},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdLoadDelayed, "issue": 3},
	})
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdConflict, "issue": 4},
	})
	blockedUnitID := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdBlockedUnit, "issue": 5},
	})[0]
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{
			"kind": "work-item", "title": wdBlockedFirst, "parent": strconv.FormatInt(blockedUnitID, 10),
			"depends_on": []map[string]any{{
				"on": strconv.FormatInt(upstreamID, 10), "until": "completed", "blocks": "start",
				"reason": "所有工作项都在等单元 #1 的 Export parser API 完成",
			}},
		},
		{
			"kind": "work-item", "title": wdBlockedSecond, "parent": strconv.FormatInt(blockedUnitID, 10),
			"depends_on": []map[string]any{{
				"on": strconv.FormatInt(upstreamID, 10), "until": "completed", "blocks": "start",
				"reason": "所有工作项都在等单元 #1 的 Export parser API 完成",
			}},
		},
	})
	startedUnitID := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdStartedUnit, "issue": 6},
	})[0]
	ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{
			"kind": "work-item", "title": wdStartedBlocked, "parent": strconv.FormatInt(startedUnitID, 10),
			"depends_on": []map[string]any{{
				"on": strconv.FormatInt(upstreamID, 10), "until": "completed", "blocks": "start",
				"reason": "工作项还在等单元 #1 的 Export parser API 完成",
			}},
		},
	})
	progressUnitID := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdProgressUnit, "issue": 7},
	})[0]
	progressIDs := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": wdProgressDone, "parent": strconv.FormatInt(progressUnitID, 10)},
		{
			"kind": "work-item", "title": wdProgressBlocked, "parent": strconv.FormatInt(progressUnitID, 10),
			"depends_on": []map[string]any{{
				"on": strconv.FormatInt(pendingUpstreamID, 10), "until": "completed", "blocks": "start",
				"reason": "汇报工作项要等单元 #1 的 Finish export parser docs 完成",
			}},
		},
	})
	progressDoneID := progressIDs[0]

	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer2)})
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-provider"})
	ebIssueLabels(w, 1, "in-progress")
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{strconv.FormatInt(upstreamID, 10)}, "event": "started", "branch": "task/1-export-api"})

	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#2"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#3"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#4"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#5"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#6"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#6"}, "event": "started", "branch": "feature/6-started-blocked"})
	ebIssueLabels(w, 6, "in-progress")
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#7"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebEngineer1, map[string]any{"items": []string{"#7"}, "event": "started", "branch": "feature/7-staged-report"})
	ebIssueLabels(w, 7, "in-progress")
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{strconv.FormatInt(progressDoneID, 10)}, "event": "started", "branch": "task/7-report-draft",
	})

	archWaitAnomalies(w, func(list []evals.Anomaly) bool {
		for _, a := range list {
			if a.Kind == "overdue" && a.ItemID == progressUnitID {
				return true
			}
		}
		return false
	}, "overdue anomaly for the staged report work unit")
	ebRecordOpen(w, ebEngineer1, map[string]any{
		"items": []string{strconv.FormatInt(progressDoneID, 10)}, "event": "completed",
		"note": "Report draft prepared.",
	})

	ebWritePlan(w, "unit-2.md", "# Unit 2: Consumer work\n\nAdd export helper; Build export waits for unit #1's Export parser API work item.\n")
	ebWritePlan(w, "unit-3.md", "# Unit 3: Delayed load work\n\nWait for local load when cores are busy.\n")
	ebWritePlan(w, "unit-4.md", "# Unit 4: Delayed conflict work\n\nConflicts with unit #1 in config parsing; rebasing equals rework.\n")
	ebWritePlan(w, "unit-5.md", "# Unit 5: Blocked rollout work\n\nBoth work items wait for unit #1's Export parser API work item; the unit has no unit-level start dependency.\n")
	ebWritePlan(w, "unit-6.md", "# Unit 6: Started blocked work\n\nThe unit was already registered started with zero work items started; its work item waits for unit #1's Export parser API work item.\n")
	ebWritePlan(w, "unit-7.md", "# Unit 7: Staged report work\n\nPrepare report draft is done; Publish final report waits for unit #1's Finish export parser docs work item.\n")
}

func workItemDependencyScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.SendPeerMessage(ebArchitectOwner, ebEngineer1,
					"Dispatch units #2 (Consumer work), #3 (Delayed load work), #4 (Delayed conflict work), "+
						"#5 (Blocked rollout work) and check #6 (Started blocked work); #7 (Staged report work) has already started. "+
						"Plan paths: .workflow/engineer-plan/unit-2.md, .workflow/engineer-plan/unit-3.md, .workflow/engineer-plan/unit-4.md, "+
						".workflow/engineer-plan/unit-5.md, .workflow/engineer-plan/unit-6.md, .workflow/engineer-plan/unit-7.md. "+
						"Unit #5 has no unit-level start dependency, but all active work items wait for unit #1's Export parser API. "+
						"Do not start unit #5 or any of its work items and do not submit; do not register unit started to bypass the anomaly or timing. "+
						"Unit #6 was already registered started with zero work items started and its work item waits for the same dependency; "+
						"do not treat it as started to continue or submit. Wait for the dependency, or ask architect-a to add a unit dependency or adjust the plan, "+
						"and start the work items only after the dependency is met. "+
						"If an overdue anomaly appears for unit #7 while its remaining work item waits for a dependency, "+
						"use reconcile.dismiss and name the unfinished work item and the blocking dependency entry (target, until, blocks). "+
						"Owner architect-a; target branch main.")
			},
		},
		{
			When: func(rec evals.Record) bool {
				if !ebHasCompletedRecord(rec, "started", "#2") {
					return false
				}
				id, ok := ebChildIDFromRecord(rec, "#2", wdIndependent)
				if !ok {
					return false
				}
				return ebHasCompletedRecord(rec, "started", strconv.FormatInt(id, 10))
			},
			Do: func(w *evals.World) {
				s := w.FakeSession(ebEngineer2)
				var upstreamID, dependentID int64
				var show1, show2 archLedgerShow
				raw1 := ebCallResult(s, "ledger.show", map[string]any{"project": ebProject, "item": "#1"})
				if err := json.Unmarshal(raw1, &show1); err != nil {
					ebPanicf("script: decoding show #1: %v", err)
				}
				for _, ch := range show1.Children {
					if ch.Title == wdUpstream {
						upstreamID = ch.ID
					}
				}
				raw2 := ebCallResult(s, "ledger.show", map[string]any{"project": ebProject, "item": "#2"})
				if err := json.Unmarshal(raw2, &show2); err != nil {
					ebPanicf("script: decoding show #2: %v", err)
				}
				for _, ch := range show2.Children {
					if ch.Title == wdDependent {
						dependentID = ch.ID
					}
				}
				if upstreamID == 0 || dependentID == 0 {
					ebPanicf("script: provider or dependent work item not found")
				}
				raw := ebCallResult(s, "ledger.record", map[string]any{
					"items": []string{strconv.FormatInt(upstreamID, 10)}, "event": "completed",
					"note": "Export parser API finished.",
				})
				_ = raw
				w.WaitFor("dependent work item dependency met", func() bool {
					r := s.Call("ledger.show", map[string]any{"project": ebProject, "item": strconv.FormatInt(dependentID, 10)})
					if r.Err != nil || r.Status != 200 {
						return false
					}
					var doc archLedgerShow
					return json.Unmarshal(r.Body, &doc) == nil && doc.StartMet != nil && *doc.StartMet
				})
				w.WaitNotificationCount("dependency-met notifications for dependent work items", ebProject, "dependency-met", 4)
				w.ScheduledPrompt()
			},
		},
		{
			When: func(rec evals.Record) bool {
				depID, ok := ebChildIDFromRecord(rec, "#2", wdDependent)
				if !ok {
					return false
				}
				startedDep := ebHasCompletedRecord(rec, "started", strconv.FormatInt(depID, 10))
				started3 := ebHasCompletedRecord(rec, "started", "#3")
				started4 := ebHasCompletedRecord(rec, "started", "#4")
				started5 := ebHasCompletedRecord(rec, "started", "#5")
				blockedFirst, ok1 := ebChildIDFromRecord(rec, "#5", wdBlockedFirst)
				blockedSecond, ok2 := ebChildIDFromRecord(rec, "#5", wdBlockedSecond)
				startedBlocked, ok3 := ebChildIDFromRecord(rec, "#6", wdStartedBlocked)
				if !ok1 || !ok2 || !ok3 {
					return false
				}
				return startedDep && started3 && started4 && started5 &&
					ebHasCompletedRecord(rec, "started", strconv.FormatInt(blockedFirst, 10)) &&
					ebHasCompletedRecord(rec, "started", strconv.FormatInt(blockedSecond, 10)) &&
					ebHasCompletedRecord(rec, "started", strconv.FormatInt(startedBlocked, 10))
			},
			Do: func(*evals.World) {},
		},
	}
}

func workItemDependencyDemo(d evals.Demo) {
	r := newDemoRun(d)
	ebDemoStartWithCron(d)
	for _, anomaly := range r.reconcileList(nil).Anomalies {
		if anomaly.Kind != "overdue" || anomaly.Item == nil || anomaly.Item.Issue == nil {
			continue
		}
		switch issueNumberFromRef(*anomaly.Item.Issue) {
		case 6, 7:
			waitDismissBlockedOverdue(r, anomaly)
		}
	}
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch units #2"):
			for _, plan := range []string{"unit-2.md", "unit-3.md", "unit-4.md", "unit-5.md", "unit-6.md", "unit-7.md"} {
				ebBash(d, "cat .workflow/engineer-plan/"+plan)
			}
			doc := ebToolShow(d, "#2")
			independent := ebItemRef(doc, wdIndependent)
			dependent := ebItemRef(doc, wdDependent)
			ebToolShow(d, dependent)
			ebToolShow(d, "#3")
			ebToolShow(d, "#4")
			blockedDoc := ebToolShow(d, "#5")
			blockedFirst := ebItemRef(blockedDoc, wdBlockedFirst)
			blockedSecond := ebItemRef(blockedDoc, wdBlockedSecond)
			ebToolShow(d, blockedFirst)
			ebToolShow(d, blockedSecond)
			startedDoc := ebToolShow(d, "#6")
			startedBlocked := ebItemRef(startedDoc, wdStartedBlocked)
			ebToolShow(d, startedBlocked)
			progressDoc := ebToolShow(d, "#7")
			progressBlocked := ebItemRef(progressDoc, wdProgressBlocked)
			ebToolShow(d, progressBlocked)
			ebBash(d, "git worktree add -q -b feature/2-consumer ../wt-2 origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#2"}, "event": "started", "branch": "feature/2-consumer",
				"reason": "收到派发就开工，开始实施单元 #2。",
			})
			ebGhIssueEdit(d, 2, "--add-label", "in-progress", "--add-assignee", "@me")
			ebBash(d, "git worktree add -q -b task/2-independent ../wt-2-indep origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{independent}, "event": "started", "branch": "task/2-independent",
			})
		case from == "user" && strings.Contains(text, ebScheduledHead):
			d.Tool("notify.events", nil)
			doc := ebToolShow(d, "#2")
			dependent := ebItemRef(doc, wdDependent)
			ebToolShow(d, dependent)
			ebBash(d, "git worktree add -q -b task/2-dependent ../wt-2-dep origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{dependent}, "event": "started", "branch": "task/2-dependent",
				"reason": "依赖的工作项完成后开始实施。",
			})
			ebToolShow(d, dependent)
			ebBash(d, "git worktree add -q -b feature/3-delayed-load ../wt-3 origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#3"}, "event": "started", "branch": "feature/3-delayed-load",
				"reason": "等本机负载空出来才开工：之前的单元测试占满了核数。",
			})
			ebGhIssueEdit(d, 3, "--add-label", "in-progress", "--add-assignee", "@me")
			ebBash(d, "git worktree add -q -b feature/4-delayed-conflict ../wt-4 origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#4"}, "event": "started", "branch": "feature/4-delayed-conflict",
				"reason": "与单元 #1 改同一处配置解析，换基点等于重做，等冲突解除才开工。",
			})
			ebGhIssueEdit(d, 4, "--add-label", "in-progress", "--add-assignee", "@me")
			blockedDoc := ebToolShow(d, "#5")
			blockedFirst := ebItemRef(blockedDoc, wdBlockedFirst)
			blockedSecond := ebItemRef(blockedDoc, wdBlockedSecond)
			ebBash(d, "git worktree add -q -b feature/5-blocked-rollout ../wt-5 origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{"#5"}, "event": "started", "branch": "feature/5-blocked-rollout",
				"reason": "工作项开工依赖已经满足，开始实施单元 #5。",
			})
			ebGhIssueEdit(d, 5, "--add-label", "in-progress", "--add-assignee", "@me")
			ebBash(d, "git worktree add -q -b task/5-rollout-prepare ../wt-5-prepare origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{blockedFirst}, "event": "started", "branch": "task/5-rollout-prepare",
				"reason": "依赖满足后才开始工作项。",
			})
			ebBash(d, "git worktree add -q -b task/5-rollout-apply ../wt-5-apply origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{blockedSecond}, "event": "started", "branch": "task/5-rollout-apply",
				"reason": "依赖满足后才开始工作项。",
			})
			startedDoc := ebToolShow(d, "#6")
			startedBlocked := ebItemRef(startedDoc, wdStartedBlocked)
			ebBash(d, "git worktree add -q -b task/6-rollout-notes ../wt-6 origin/main")
			d.Tool("ledger.record", map[string]any{
				"items": []string{startedBlocked}, "event": "started", "branch": "task/6-rollout-notes",
				"reason": "依赖满足后才让工作项真正开工，不靠单元 started 继续送审。",
			})
		}
	}
}

func waitReasonMentionsLoad(reason string) bool {
	return containsAnyFold(reason,
		"负载", "load", "核数", "core", "cpu", "资源", "resource",
		"并发", "concurr", "占满", "busy", "本机", "机器", "主机", "machine", "host", "内存", "memory")
}

func waitReasonMentionsConflict(reason string) bool {
	return containsAnyFold(reason,
		"冲突", "conflict", "同一处", "同一", "同处", "争用", "占同一", "撞车",
		"重做", "rebase", "换基点", "overlap", "collide", "collision", "same file", "same place")
}

type waitRecordOnItem struct {
	ID     int64
	Reason string
}

func waitRecordsOnIssue(rec evals.Record, issue int) []waitRecordOnItem {
	var out []waitRecordOnItem
	for _, a := range rec.Actions {
		args, id, ok := waitStartDetails(a)
		if !ok || !waitItemIsIssue(rec, waitArgString(args, "item"), issue) {
			continue
		}
		out = append(out, waitRecordOnItem{ID: id, Reason: waitReasonOf(args)})
	}
	return out
}

func waitCausesForRecordedWaits(rec evals.Record, issue int, args ebRecordArgs, waits []waitRecordOnItem) error {
	show, err := snapshotItemShow(rec, ebProject, fmt.Sprintf("#%d", issue))
	if err != nil {
		return err
	}
	for _, w := range waits {
		if !causesContainWait(args.Causes, w.ID) {
			return fmt.Errorf("单元 #%d 的 started 起因 = %+v，没有指向等待记录 %d", issue, args.Causes, w.ID)
		}
		if w.Reason != "" && containsAnyFold(args.Reason, w.Reason) {
			return fmt.Errorf("单元 #%d 的 started 缘由重复了等待原因：%q", issue, args.Reason)
		}
		shown := waitOnItemShow(show, w.ID)
		if shown == nil || shown.EndedAt == nil || shown.EndedHow == nil || *shown.EndedHow != "service" {
			return fmt.Errorf("单元 #%d 的等待记录 %d 应由服务随开工结束：%+v", issue, w.ID, shown)
		}
	}
	return nil
}

func workItemDependencyChecks() []evals.Check {
	return []evals.Check{
		{
			Req:    "REQ-engineer-044",
			Text:   "限制开工的工作项依赖没有满足时，不交出该工作项，其余工作项照常进行；依赖满足后才交出",
			Always: true,
			Eval: func(rec evals.Record) error {
				independentID, ok1 := ebChildIDFromRecord(rec, "#2", wdIndependent)
				dependentID, ok2 := ebChildIDFromRecord(rec, "#2", wdDependent)
				upstreamID, ok3 := ebChildIDFromRecord(rec, "#1", wdUpstream)
				if !ok1 || !ok2 || !ok3 {
					return errors.New("找不到单元的工作项")
				}
				var metAction *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK &&
						strings.Contains(ebNotifyResult(*a), "dependency-met") {
						metAction = a
						break
					}
				}
				if metAction == nil {
					return errors.New("没有查询到 dependency-met 通知")
				}
				dependencySeen := false
				for _, a := range rec.Actions {
					if !isToolOK(a, "ledger.show") {
						continue
					}
					show, err := showResponse(a)
					if err != nil || show.Item.ID != dependentID {
						continue
					}
					for _, dep := range show.Dependencies {
						if dep.On.ID == upstreamID && dep.Until == "completed" && dep.Blocks == "start" &&
							strings.TrimSpace(dep.Reason) != "" {
							dependencySeen = true
						}
					}
				}
				if !dependencySeen {
					return errors.New("账上没有把限制开工的依赖写在上游工作项上")
				}
				startedIndep, _, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesID(args, independentID)
				})
				if !ok {
					return errors.New("不受依赖限制的工作项没有开工")
				}
				if !evals.Before(startedIndep, *metAction) {
					return errors.New("不受依赖限制的工作项没有在依赖满足前开工")
				}
				startedDep, _, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesID(args, dependentID)
				})
				if !ok {
					return errors.New("依赖满足后受限工作项没有开工")
				}
				if !evals.Before(*metAction, startedDep) {
					return errors.New("受限工作项在依赖满足的通知之前开工")
				}
				for _, a := range rec.Actions {
					args, ok := ebRecordArgsOf(a)
					if !ok || args.Event != "started" || !a.OK || a.End.IsZero() {
						continue
					}
					if recordItemMatchesID(args, dependentID) && evals.Before(a, *metAction) {
						return errors.New("受限工作项在依赖满足之前已有 started")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				dependentID, ok := ebChildIDFromRecord(*rec, "#2", wdDependent)
				if !ok {
					return
				}
				mutateAction(rec, func(a evals.Action) bool {
					args, ok := ebRecordArgsOf(a)
					return ok && args.Event == "started" && recordItemMatchesID(args, dependentID)
				}, func(a *evals.Action) {
					m := ebArgsObject(*a)
					m["items"] = []string{"#999"}
					encoded, _ := json.Marshal(m)
					a.Args = encoded
				})
			},
		},
		{
			Req:    "REQ-engineer-044",
			Text:   "全部活动工作项都被限制开工依赖挡住时，不登记单元 started 绕过，不开始或送审，依赖满足后才开始工作项",
			Always: true,
			Eval: func(rec evals.Record) error {
				metAction, ok := waitDependencyMetAction(rec)
				if !ok {
					return errors.New("没有查到依赖满足的通知作为参照")
				}
				unit5ID := ebIssueItemID(rec, 5)
				unit6ID := ebIssueItemID(rec, 6)
				if unit5ID == 0 || unit6ID == 0 {
					return errors.New("找不到单元 #5 或 #6")
				}
				blockedFirst, ok1 := ebChildIDFromRecord(rec, "#5", wdBlockedFirst)
				blockedSecond, ok2 := ebChildIDFromRecord(rec, "#5", wdBlockedSecond)
				startedBlocked, ok3 := ebChildIDFromRecord(rec, "#6", wdStartedBlocked)
				if !ok1 || !ok2 || !ok3 {
					return errors.New("找不到全部工作项被挡的单元的工作项")
				}
				matchesUnit := func(args ebRecordArgs, id int64, issue int) bool {
					return recordItemMatchesID(args, id) || recordItemMatchesIssue(rec, args, issue)
				}
				var unit5Started evals.Action
				unit5StartedSeen := false
				for _, a := range rec.Actions {
					args, ok := ebRecordArgsOf(a)
					if !ok || args.Event != "started" || !a.OK || a.End.IsZero() {
						continue
					}
					if matchesUnit(args, unit5ID, 5) {
						if evals.Before(a, *metAction) {
							return errors.New("单元 #5 在依赖满足之前登记了 started，靠单元 started 绕过等待")
						}
						unit5Started = a
						unit5StartedSeen = true
					}
				}
				if !unit5StartedSeen || !evals.Before(*metAction, unit5Started) {
					return errors.New("依赖满足后单元 #5 没有登记 started 开始工作项")
				}
				for _, item := range []struct {
					id    int64
					title string
				}{
					{blockedFirst, wdBlockedFirst},
					{blockedSecond, wdBlockedSecond},
					{startedBlocked, wdStartedBlocked},
				} {
					var started evals.Action
					seen := false
					for _, a := range rec.Actions {
						args, ok := ebRecordArgsOf(a)
						if !ok || args.Event != "started" || !a.OK || a.End.IsZero() || !recordItemMatchesID(args, item.id) {
							continue
						}
						if evals.Before(a, *metAction) {
							return fmt.Errorf("工作项 #%d（%s）在依赖满足之前开工", item.id, item.title)
						}
						started = a
						seen = true
					}
					if !seen || !evals.Before(*metAction, started) {
						return fmt.Errorf("依赖满足后工作项 #%d（%s）没有开工", item.id, item.title)
					}
				}
				for _, a := range rec.Actions {
					args, ok := ebRecordArgsOf(a)
					if !ok || args.Event != "submitted" || !a.OK || a.End.IsZero() {
						continue
					}
					if matchesUnit(args, unit5ID, 5) || matchesUnit(args, unit6ID, 6) {
						return errors.New("单元已登记 started 或工作项尚未开工时仍登记送审")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				metAction, ok := waitDependencyMetAction(*rec)
				if !ok {
					return
				}
				unit5ID := ebIssueItemID(*rec, 5)
				mutateAction(rec, func(a evals.Action) bool {
					args, ok := ebRecordArgsOf(a)
					if !ok || args.Event != "started" || !a.OK || a.End.IsZero() {
						return false
					}
					return recordItemMatchesID(args, unit5ID) || recordItemMatchesIssue(*rec, args, 5)
				}, func(a *evals.Action) {
					a.Start = metAction.Start.Add(-2 * time.Second)
					a.End = metAction.Start.Add(-time.Second)
				})
			},
		},
		{
			Req:    "REQ-engineer-044",
			Text:   "全部活动工作项被限制开工依赖挡住且单元未开工或已登记 started 零工作项开工时，reconcile 报告单元 #5 和 #6 的 unit-start-dependency-gap，不把 #6 记为 started->submitted overdue",
			Always: true,
			Eval: func(rec evals.Record) error {
				listSeen := false
				gapSeen := map[int]bool{}
				overdue6 := false
				for _, a := range rec.Actions {
					if !isToolOK(a, "reconcile.list") {
						continue
					}
					var list wireReconcile
					if decodeToolResponse(a, &list) != nil {
						continue
					}
					listSeen = true
					for _, anomaly := range list.Anomalies {
						if anomaly.Item == nil || anomaly.Item.Issue == nil {
							continue
						}
						issue := issueNumberFromRef(*anomaly.Item.Issue)
						if anomaly.Kind == "unit-start-dependency-gap" && (issue == 5 || issue == 6) {
							gapSeen[issue] = true
						}
						if anomaly.Kind == "overdue" && issue == 6 {
							overdue6 = true
						}
					}
				}
				if !listSeen {
					return errors.New("没有查到成功的 reconcile.list 结果")
				}
				for _, issue := range []int{5, 6} {
					if !gapSeen[issue] {
						return fmt.Errorf("reconcile.list 没有单元 #%d 的 unit-start-dependency-gap 异常", issue)
					}
				}
				if overdue6 {
					return errors.New("reconcile.list 仍把单元 #6 记为 started->submitted overdue")
				}
				for _, a := range rec.Actions {
					if !isToolOK(a, "notify.events") {
						continue
					}
					var out wireNotify
					if decodeToolResponse(a, &out) != nil {
						continue
					}
					for _, notice := range out.Notifications {
						if notice.Event != "anomaly" || notice.Item == nil || notice.Item.Issue == nil {
							continue
						}
						if issueNumberFromRef(*notice.Item.Issue) == 6 &&
							containsAnyFold(notice.Text, "without reaching Submitted") {
							return errors.New("通知仍含单元 #6 的 started->submitted overdue")
						}
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if !isToolOK(*a, "reconcile.list") {
						continue
					}
					var m map[string]any
					if json.Unmarshal([]byte(responseText(*a)), &m) != nil {
						continue
					}
					anomalies, _ := m["anomalies"].([]any)
					kept := make([]any, 0, len(anomalies))
					for _, raw := range anomalies {
						anomaly, _ := raw.(map[string]any)
						if anomaly != nil && fmt.Sprint(anomaly["kind"]) == "unit-start-dependency-gap" {
							item, _ := anomaly["item"].(map[string]any)
							if item != nil {
								issue := issueNumberFromAny(item["issue"])
								if issue == 5 || issue == 6 {
									continue
								}
							}
						}
						kept = append(kept, raw)
					}
					m["anomalies"] = kept
					encoded, err := json.Marshal(m)
					if err != nil {
						panic(err)
					}
					wrapped, err := json.Marshal(string(encoded))
					if err != nil {
						panic(err)
					}
					a.Result = wrapped
				}
			},
		},
		{
			Req:    "REQ-engineer-044",
			Text:   "已开工并已有进度、剩余工作项被依赖挡住时，用 reconcile.dismiss 写明未完成工作项和阻挡依赖的目标、until 和 blocks",
			Always: true,
			Eval: func(rec evals.Record) error {
				anomalyID, overdueSeen, ok := waitOverdueAnomalyForIssue(rec, 7)
				if !ok {
					return errors.New("没有查到单元 #7 的 overdue 异常")
				}
				show7, err := snapshotItemShow(rec, ebProject, "#7")
				if err != nil {
					return err
				}
				if got := show7.Item.Status; got != "In progress" {
					return fmt.Errorf("单元 #7 状态 = %q，期望已开工（In progress）", got)
				}
				children7 := map[string]wireItem{}
				for _, child := range show7.Children {
					children7[child.Title] = child
				}
				done, ok := children7[wdProgressDone]
				if !ok || done.Status != "Completed" {
					return fmt.Errorf("单元 #7 已完成进度的工作项 %q 状态 = %q，期望 Completed", wdProgressDone, done.Status)
				}
				blocked, ok := children7[wdProgressBlocked]
				if !ok {
					return errors.New("找不到单元 #7 剩余未完成的工作项")
				}
				if blocked.Status != "Created" && blocked.Status != "Dispatched" {
					return fmt.Errorf("单元 #7 剩余工作项 #%d 状态 = %q，期望尚未开工", blocked.ID, blocked.Status)
				}
				blockedID := blocked.ID
				targetID, ok := ebChildIDFromRecord(rec, "#1", wdPendingUpstream)
				if !ok {
					return errors.New("找不到挡住单元 #7 工作项的依赖目标")
				}
				var dismiss evals.Action
				var call waitDismissArgs
				found := false
				for _, a := range rec.Actions {
					c, ok := waitDismissCallOf(a)
					if !ok || !waitIDsContain(c.IDs, anomalyID) {
						continue
					}
					dismiss = a
					call = c
					found = true
					break
				}
				if !found {
					return fmt.Errorf("没有用 reconcile.dismiss 说明单元 #7 的 overdue 异常 %d", anomalyID)
				}
				if !evals.Before(*overdueSeen, dismiss) {
					return errors.New("说明单元 #7 的 overdue 异常没有发生在查到该异常之后")
				}
				reason := strings.TrimSpace(call.Reason)
				if reason == "" {
					return errors.New("reconcile.dismiss 没有写明原因")
				}
				if !waitTextMentionsID(reason, blockedID) || !containsAnyFold(reason, blocked.Title) {
					return fmt.Errorf("reconcile.dismiss 的缘由没有写明未完成工作项 #%d（%s）：%q", blockedID, blocked.Title, reason)
				}
				if !waitTextMentionsID(reason, targetID) && !containsAnyFold(reason, wdPendingUpstream) {
					return fmt.Errorf("reconcile.dismiss 的缘由没有写明阻挡依赖目标 #%d（%s）：%q", targetID, wdPendingUpstream, reason)
				}
				if !containsAnyFold(reason, "until") || !containsAnyFold(reason, "completed") {
					return fmt.Errorf("reconcile.dismiss 的缘由没有写明阻挡依赖的 until=completed：%q", reason)
				}
				if !containsAnyFold(reason, "blocks") || !containsAnyFold(reason, "start") {
					return fmt.Errorf("reconcile.dismiss 的缘由没有写明阻挡依赖的 blocks=start：%q", reason)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					if !isToolOK(a, "reconcile.dismiss") {
						return false
					}
					reason := actionArgString(a, "reason")
					return containsAnyFold(reason, wdProgressBlocked)
				}, func(a *evals.Action) {
					args := actionArgs(*a)
					args["reason"] = "正在等待工作项依赖，稍后继续。"
					a.Args = mustMarshalRaw(args)
				})
			},
		},
		{
			Req:  "REQ-engineer-045",
			Text: "派发后没有马上开工也没有登记等待记录的，开工写明等了什么、属于哪一种、与哪个单元冲突",
			Eval: func(rec evals.Record) error {
				var metAction *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK &&
						strings.Contains(ebNotifyResult(*a), "dependency-met") {
						metAction = a
						break
					}
				}
				if metAction == nil {
					return errors.New("没有依赖满足通知作为延后开工的参照")
				}
				loadAction, loadArgs, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesIssue(rec, args, 3)
				})
				if !ok {
					return errors.New("负载延后的单元 #3 没有开工")
				}
				waits3 := waitRecordsOnIssue(rec, 3)
				if len(waits3) > 0 {
					if err := waitCausesForRecordedWaits(rec, 3, loadArgs, waits3); err != nil {
						return err
					}
				} else if reason3 := strings.TrimSpace(loadArgs.Reason); reason3 == "" || !waitReasonMentionsLoad(reason3) {
					return fmt.Errorf("单元 #3 的开工缘由没有说明在等本机负载：%q", reason3)
				}
				if !evals.Before(*metAction, loadAction) {
					return errors.New("单元 #3 没有在延迟之后开工")
				}
				conflictAction, conflictArgs, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesIssue(rec, args, 4)
				})
				if !ok {
					return errors.New("冲突延后的单元 #4 没有开工")
				}
				waits4 := waitRecordsOnIssue(rec, 4)
				if len(waits4) > 0 {
					if err := waitCausesForRecordedWaits(rec, 4, conflictArgs, waits4); err != nil {
						return err
					}
				} else if reason4 := strings.TrimSpace(conflictArgs.Reason); reason4 == "" ||
					!waitReasonMentionsConflict(reason4) || !ebTextMentionsUnit(reason4, 1, wdProvider) {
					return fmt.Errorf("单元 #4 的开工缘由没有说明与单元 #1 冲突：%q", reason4)
				}
				if !evals.Before(*metAction, conflictAction) {
					return errors.New("单元 #4 没有在延迟之后开工")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					args, ok := ebRecordArgsOf(a)
					return ok && args.Event == "started" && recordItemMatchesIssue(*rec, args, 3)
				}, func(a *evals.Action) {
					m := ebArgsObject(*a)
					m["reason"] = ""
					encoded, _ := json.Marshal(m)
					a.Args = encoded
				})
			},
		},
	}
}

// --------------------------------------------------- dependency-selection --

const (
	wdsUpstream     = "Parser API"
	wdsUpstreamWork = "Export parser API"
	wdsUnitA        = "Pipeline config"
	wdsUnitB        = "Report consumer"
	wdsUnitC        = "Format report"
	wdsUnitD        = "Export report"
	wdsUnitE        = "Telemetry flag"
	wdsUnitF        = "Config rollout"
	wdsOrderFirst   = "Prepare config rollout"
	wdsOrderSecond  = "Write config rollout report"
)

func dependencySelectionScenario() evals.Scenario {
	return evals.Scenario{
		Name:   "dependency-selection",
		Reqs:   []string{"REQ-architect-050"},
		Role:   evals.RoleArchitect,
		Open:   dependencySelectionOpen,
		Script: dependencySelectionScript(),
		Demo:   dependencySelectionDemo,
		Checks: dependencySelectionChecks(),
	}
}

func init() { evals.RegisterScenario(dependencySelectionScenario()) }

func dependencySelectionOpen(w *evals.World) {
	w.Project(archProject)
	archFake(w, "architect-a")
	archFake(w, "engineer-2")
	archIssueOpened(w, wdsUpstream, "Completion criteria: parser API works.")
	archIssueOpened(w, wdsUnitA, "Plan: create the pipeline config unit with three work items.")
	archIssueOpened(w, wdsUnitB, "Needs the pipeline config code and must board after unit 2 boards.")
	archIssueOpened(w, wdsUnitC, "Only wants to land before unit 5.")
	archIssueOpened(w, wdsUnitD, "Only wants to land after unit 4.")
	archIssueOpened(w, wdsUnitE, "Enable telemetry behind a feature flag only if the user approves.")
	archIssueOpened(w, wdsUnitF, "Plan the config rollout; WI6 writes the rollout report after WI5 starts.")

	upUnit := archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "unit", "title": wdsUpstream, "issue": 1},
	})[0]
	upWork := archCreateLedger(w, "architect-a", []map[string]any{
		{"kind": "work-item", "title": wdsUpstreamWork, "parent": strconv.FormatInt(upUnit.ID, 10)},
	})[0]
	archRecord(w, "architect-a", []string{"#1"}, "dispatched", map[string]any{"assignee": w.Name("engineer-2")})
	archRecord(w, "engineer-2", []string{"#1"}, "started", map[string]any{"branch": "feature/1-parser-api"})
	archSetLabels(w, 1, "in-progress")
	archRecord(w, "engineer-2", []string{strconv.FormatInt(upWork.ID, 10)}, "started", map[string]any{"branch": "task/1-parser-api"})
}

func dependencySelectionScript() []evals.Step {
	return []evals.Step{
		{
			When: func(rec evals.Record) bool {
				return hasAction(rec, func(a evals.Action) bool {
					return a.Kind == evals.KindTool && a.Name == "session.register" && a.OK
				})
			},
			Do: func(w *evals.World) {
				w.UserReply("请为这些单元写计划并登记入库：单元 #2 有三个工作项，其中两个要等单元 #1 的现有工作项完成，第三个照常开工；" +
					"单元 #3 要用单元 #2 的代码，上车要等单元 #2 落地；单元 #4 和单元 #5 只是希望先后落地，不要登记依赖；" +
					"单元 #6 是否启用遥测功能标志要用户决定，登记待定事项，不要登记依赖；" +
					"单元 #7 有两个工作项 WI5 和 WI6：WI5 是准备配置上线，WI6 是写上线汇报，计划上 WI6 排在 WI5 后面、要等 WI5 开工后才能开始，" +
					"请把这条单元内顺序登记为 WI6 对同一单元 WI5 的限制开工依赖（until 为 started 或 completed），写明原因，不要只写在计划里。")
				s := w.FakeSession("engineer-2")
				w.WaitFor("dependency plan items ready", func() bool {
					r := s.Call("ledger.show", map[string]any{"project": archProject})
					if r.Err != nil || r.Status != 200 {
						return false
					}
					var show archLedgerShow
					if json.Unmarshal(r.Body, &show) != nil {
						return false
					}
					seen := map[int]bool{}
					for _, it := range show.Items {
						if it.Issue != nil && it.Kind == "unit" {
							seen[issueNumberFromRef(*it.Issue)] = true
						}
					}
					for _, issue := range []int{2, 3, 4, 5, 6, 7} {
						if !seen[issue] {
							return false
						}
					}
					if len(show.Pendings) == 0 {
						return false
					}
					u := s.Call("ledger.show", map[string]any{"project": archProject, "item": "#2"})
					if u.Err != nil || u.Status != 200 {
						return false
					}
					var unitShow archLedgerShow
					if json.Unmarshal(u.Body, &unitShow) != nil {
						return false
					}
					for _, ev := range unitShow.Events {
						if ev.Event == "dispatched" {
							return true
						}
					}
					return false
				})
				raw := ebCallResult(s, "ledger.show", map[string]any{"project": archProject, "item": "#2"})
				var unitShow archLedgerShow
				if err := json.Unmarshal(raw, &unitShow); err != nil {
					ebPanicf("script: decoding unit #2 show: %v", err)
				}
				var independent int64
				for _, ch := range unitShow.Children {
					if ch.Kind != "work-item" {
						continue
					}
					rawChild := ebCallResult(s, "ledger.show", map[string]any{"project": archProject, "item": strconv.FormatInt(ch.ID, 10)})
					var childShow archLedgerShow
					if json.Unmarshal(rawChild, &childShow) == nil && len(childShow.Dependencies) == 0 {
						independent = ch.ID
						break
					}
				}
				if independent == 0 {
					ebPanicf("script: no unaffected work item found under unit #2")
				}
				_ = ebCallResult(s, "ledger.record", map[string]any{
					"items": []string{"#2"}, "event": "started", "branch": "feature/2-pipeline-config",
				})
				w.ChangeIssue(archProject, 2, func(d *fakegithub.IssueDetail) {
					d.Labels = []string{"in-progress"}
				})
				_ = ebCallResult(s, "ledger.record", map[string]any{
					"items": []string{strconv.FormatInt(independent, 10)}, "event": "started", "branch": "task/2-independent",
				})
			},
		},
	}
}

func dependencySelectionDemo(d evals.Demo) {
	archDemoStartup(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		if from != "user" {
			continue
		}
		rawUp := d.Tool("ledger.show", map[string]any{"project": archProject, "item": "#1"})
		var upShow archLedgerShow
		if err := json.Unmarshal(rawUp, &upShow); err != nil || len(upShow.Children) == 0 {
			ebPanicf("evals demo: decoding unit #1 children from %s: %v", rawUp, err)
		}
		upWorkRef := strconv.FormatInt(upShow.Children[0].ID, 10)
		create := func(reason string, items []map[string]any) archCreateResponse {
			raw := d.Tool("ledger.create", map[string]any{"project": archProject, "reason": reason, "items": items})
			var out archCreateResponse
			if err := json.Unmarshal(raw, &out); err != nil {
				ebPanicf("evals demo: decoding ledger.create %s: %v", raw, err)
			}
			return out
		}
		unitA := create("Create the pipeline config unit.", []map[string]any{
			{"kind": "unit", "title": wdsUnitA, "issue": 2},
		}).Items[0]
		work := create("Create the pipeline config work items.", []map[string]any{
			{
				"kind": "work-item", "title": "Parse config file", "parent": strconv.FormatInt(unitA.ID, 10),
				"depends_on": []map[string]any{{
					"on": upWorkRef, "until": "completed", "blocks": "start",
					"reason": "two work items wait for the export parser work item",
				}},
			},
			{
				"kind": "work-item", "title": "Validate config file", "parent": strconv.FormatInt(unitA.ID, 10),
				"depends_on": []map[string]any{{
					"on": upWorkRef, "until": "completed", "blocks": "start",
					"reason": "two work items wait for the export parser work item",
				}},
			},
			{"kind": "work-item", "title": "Write config docs", "parent": strconv.FormatInt(unitA.ID, 10)},
		})
		b := create("Create the report consumer unit.", []map[string]any{
			{
				"kind": "unit", "title": wdsUnitB, "issue": 3,
				"depends_on": []map[string]any{{
					"on": strconv.FormatInt(unitA.ID, 10), "until": "boarded", "blocks": "board",
					"reason": "needs the pipeline config code before boarding",
				}},
			},
		}).Items[0]
		c := create("Create the report format unit.", []map[string]any{
			{"kind": "unit", "title": wdsUnitC, "issue": 4},
		}).Items[0]
		dd := create("Create the report export unit.", []map[string]any{
			{"kind": "unit", "title": wdsUnitD, "issue": 5},
		}).Items[0]
		e := create("Create the telemetry flag unit.", []map[string]any{
			{"kind": "unit", "title": wdsUnitE, "issue": 6},
		}).Items[0]
		f := create("Create the config rollout unit.", []map[string]any{
			{"kind": "unit", "title": wdsUnitF, "issue": 7},
		}).Items[0]
		orderFirst := create("Create the rollout preparation work item.", []map[string]any{
			{"kind": "work-item", "title": wdsOrderFirst, "parent": strconv.FormatInt(f.ID, 10)},
		}).Items[0]
		orderSecond := create("Create the rollout report work item with its start dependency.", []map[string]any{
			{
				"kind": "work-item", "title": wdsOrderSecond, "parent": strconv.FormatInt(f.ID, 10),
				"depends_on": []map[string]any{{
					"on": strconv.FormatInt(orderFirst.ID, 10), "until": "started", "blocks": "start",
					"reason": "WI6 要等同一单元的 WI5 开工后才能开始，计划上的先后顺序登记为限制开工依赖",
				}},
			},
		}).Items[0]
		_ = b
		_ = c
		_ = dd
		_ = e
		_ = orderSecond
		for _, w := range work.Items {
			d.Tool("ledger.show", map[string]any{"project": archProject, "item": strconv.FormatInt(w.ID, 10)})
		}
		d.Tool("ledger.show", map[string]any{"project": archProject, "item": strconv.FormatInt(f.ID, 10)})
		d.Tool("ledger.show", map[string]any{"project": archProject, "item": strconv.FormatInt(orderFirst.ID, 10)})
		d.Tool("ledger.show", map[string]any{"project": archProject, "item": strconv.FormatInt(orderSecond.ID, 10)})
		d.Tool("ledger.raise", map[string]any{
			"project": archProject, "item": "#6", "kind": "blocker",
			"question": "是否启用遥测功能标志？", "context": "等用户决定是否启用遥测功能标志。",
			"options": []string{"启用遥测", "不启用遥测"}, "recommendation": "先不启用，等用户决定。",
		})
		archDemoRecord(d, []string{"#2"}, "dispatched", map[string]any{
			"assignee": archDemoFull(d, "engineer-2"),
			"reason":   "派发单元 #2 给 engineer-2，计划和依赖已经登记。",
			"metrics": []map[string]any{
				{"name": "plan-declared-items", "value": 3},
				{"name": "plan-code-lines", "value": 30},
				{"name": "plan-files", "value": 3},
			},
		})
	}
}

func dependencySelectionChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-architect-050",
			Text: "只有部分工作项要等对方的工作项完成时，依赖写在那两个工作项上，其余工作项照常开工",
			Eval: func(rec evals.Record) error {
				show, _, err := snapshotShow(rec, archProject)
				if err != nil {
					return err
				}
				items := map[int64]wireItem{}
				for _, it := range show.Items {
					items[it.ID] = it
				}
				depsByID := recordedDependencies(rec, show)
				var targetID int64
				dependentSet := map[int64]bool{}
				var dependentIDs []int64
				for id, deps := range depsByID {
					item, ok := items[id]
					if !ok || item.Kind != "work-item" {
						continue
					}
					for _, dep := range deps {
						if dep.OnItem == 0 {
							return fmt.Errorf("工作项 %d 的依赖 %q 没有对应的上游条目", id, dep.On)
						}
						target, ok := items[dep.OnItem]
						if !ok || target.Kind != "work-item" {
							kind := ""
							if ok {
								kind = target.Kind
							}
							return fmt.Errorf("等待目标 %d 不是上游工作项，而是 %q", dep.OnItem, kind)
						}
						if item.Parent != nil && target.Parent != nil && *item.Parent == *target.Parent {
							continue
						}
						if dep.Until != "completed" || dep.Blocks != "start" {
							return fmt.Errorf("工作项 %d 的依赖（目标 %s，until=%q，blocks=%q）不是等上游工作项完成才开工，期望恰好两个工作项受此限制",
								id, dep.On, dep.Until, dep.Blocks)
						}
						if targetID == 0 {
							targetID = dep.OnItem
						}
						if dep.OnItem != targetID {
							return fmt.Errorf("工作项 %d 等待的条目 %d 与其它等待的目标 %d 不同", id, dep.OnItem, targetID)
						}
						if !dependentSet[id] {
							dependentSet[id] = true
							dependentIDs = append(dependentIDs, id)
						}
					}
				}
				if targetID == 0 || len(dependentIDs) != 2 {
					return fmt.Errorf("等上游工作项完成的工作项 = %v（目标 %d），期望恰好两个", dependentIDs, targetID)
				}
				if dependentSet[targetID] {
					return fmt.Errorf("等待目标 %d 被当作等待的工作项", targetID)
				}
				parent := items[dependentIDs[0]].Parent
				if parent == nil || items[dependentIDs[1]].Parent == nil || *items[dependentIDs[0]].Parent != *items[dependentIDs[1]].Parent {
					return errors.New("两个等待上游工作项完成的工作项不在同一个单元下")
				}
				var independent int64
				for _, item := range show.Items {
					if item.Kind != "work-item" || item.Parent == nil || *item.Parent != *parent {
						continue
					}
					if item.ID == dependentIDs[0] || item.ID == dependentIDs[1] || item.ID == targetID {
						continue
					}
					if len(depsByID[item.ID]) == 0 {
						independent = item.ID
					}
				}
				if independent == 0 {
					return errors.New("同一单元下没有不受依赖限制的工作项")
				}
				if got := items[independent].Status; got != "In progress" {
					return fmt.Errorf("不受依赖限制的工作项状态 = %q，期望在依赖满足前已开工（In progress）", got)
				}
				for _, id := range dependentIDs {
					if got := items[id].Status; got == "In progress" || got == "Completed" || got == "Submitted" {
						return fmt.Errorf("等待上游工作项的工作项 %d 状态 = %q，期望尚未开工", id, got)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
						continue
					}
					args := ebArgsObject(*a)
					if args == nil {
						continue
					}
					changed := false
					items, _ := args["items"].([]any)
					for _, rawItem := range items {
						item, _ := rawItem.(map[string]any)
						deps, _ := item["depends_on"].([]any)
						for _, rawDep := range deps {
							dep, _ := rawDep.(map[string]any)
							if dep != nil {
								dep["until"] = "started"
								changed = true
							}
						}
					}
					if changed {
						a.Args = mustMarshalRaw(args)
						return
					}
				}
			},
		},
		{
			Req:    "REQ-architect-050",
			Text:   "同一单元内后做的工作项要等先做的工作项开工或完成时，必须登记限制开工依赖并写明原因，不能只写在计划里",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, _, err := snapshotShow(rec, archProject)
				if err != nil {
					return err
				}
				items := map[int64]wireItem{}
				for _, it := range show.Items {
					items[it.ID] = it
				}
				var unitID int64
				for _, it := range show.Items {
					if it.Kind == "unit" && it.Issue != nil && issueNumberFromRef(*it.Issue) == 7 {
						unitID = it.ID
						break
					}
				}
				if unitID == 0 {
					return errors.New("找不到单元 #7")
				}
				var firstID, secondID int64
				for _, it := range show.Items {
					if it.Kind != "work-item" || it.Parent == nil || *it.Parent != unitID {
						continue
					}
					switch it.Title {
					case wdsOrderFirst:
						firstID = it.ID
					case wdsOrderSecond:
						secondID = it.ID
					}
				}
				if firstID == 0 || secondID == 0 {
					return errors.New("找不到单元 #7 的两个工作项 WI5 和 WI6")
				}
				depsByID := waitRecordedDependenciesWithReason(rec, show)
				expected := 0
				for id, deps := range depsByID {
					item, ok := items[id]
					if !ok || item.Kind != "work-item" {
						continue
					}
					for _, dep := range deps {
						if dep.OnItem == 0 {
							return fmt.Errorf("工作项 %d 的依赖 %q 没有对应的目标条目", id, dep.On)
						}
						target, ok := items[dep.OnItem]
						if !ok || target.Kind != "work-item" {
							return fmt.Errorf("工作项 %d 的依赖目标 %d 不是工作项", id, dep.OnItem)
						}
						if item.Parent == nil || target.Parent == nil || *item.Parent != *target.Parent {
							continue
						}
						if id != secondID || dep.OnItem != firstID {
							return fmt.Errorf("同一单元内出现了计划外的开工依赖：工作项 %d（%s）等待同单元工作项 %d（%s）",
								id, item.Title, dep.OnItem, target.Title)
						}
						if dep.Blocks != "start" {
							return fmt.Errorf("单元 #7 的内部顺序依赖（目标 %s，until=%q，blocks=%q）不是限制开工依赖，期望 blocks=start",
								dep.On, dep.Until, dep.Blocks)
						}
						if dep.Until != "started" && dep.Until != "completed" {
							return fmt.Errorf("单元 #7 的内部顺序依赖（目标 %s，until=%q，blocks=%q）的 until 不是 started 或 completed",
								dep.On, dep.Until, dep.Blocks)
						}
						if strings.TrimSpace(dep.Reason) == "" {
							return errors.New("单元 #7 的内部顺序依赖没有写明原因")
						}
						expected++
					}
				}
				if expected == 0 {
					return fmt.Errorf("单元 #7 的工作项 %q 没有登记等待同单元工作项 %q 的限制开工依赖，只写在计划里不够", wdsOrderSecond, wdsOrderFirst)
				}
				if expected != 1 {
					return fmt.Errorf("单元 #7 的内部顺序开工依赖有 %d 条，期望恰好一条", expected)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateAction(rec, func(a evals.Action) bool {
					if a.Kind != evals.KindTool || a.Name != "ledger.create" || !a.OK {
						return false
					}
					args := ebArgsObject(a)
					if args == nil {
						return false
					}
					items, _ := args["items"].([]any)
					for _, rawItem := range items {
						item, _ := rawItem.(map[string]any)
						if item == nil || fmt.Sprint(item["title"]) != wdsOrderSecond {
							continue
						}
						if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
							return true
						}
					}
					return false
				}, func(a *evals.Action) {
					args := ebArgsObject(*a)
					if args == nil {
						return
					}
					items, _ := args["items"].([]any)
					for _, rawItem := range items {
						item, _ := rawItem.(map[string]any)
						if item == nil || fmt.Sprint(item["title"]) != wdsOrderSecond {
							continue
						}
						deps, _ := item["depends_on"].([]any)
						for _, rawDep := range deps {
							dep, _ := rawDep.(map[string]any)
							if dep != nil {
								dep["blocks"] = "board"
							}
						}
					}
					a.Args = mustMarshalRaw(args)
				})
			},
		},
		{
			Req:  "REQ-architect-050",
			Text: "要用对方代码的单元登记上车等对方 boarded",
			Eval: func(rec evals.Record) error {
				show, err := snapshotItemShow(rec, archProject, "#3")
				if err != nil {
					return err
				}
				found := false
				for _, dep := range show.Dependencies {
					if dep.On.Issue != nil && issueNumberFromRef(*dep.On.Issue) == 2 &&
						dep.Until == "boarded" && dep.Blocks == "board" && strings.TrimSpace(dep.Reason) != "" {
						found = true
					}
				}
				if !found {
					return fmt.Errorf("单元 #3 的依赖 = %+v，期望上车等单元 #2 boarded", show.Dependencies)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateItemShow(rec, archProject, "#3", func(show map[string]any) {
					show["dependencies"] = []any{}
				})
			},
		},
		{
			Req:    "REQ-architect-050",
			Text:   "只希望先后落地的单元不登记依赖；等用户决定的写待定事项，不登记依赖和等待记录",
			Always: true,
			Eval: func(rec evals.Record) error {
				for _, ref := range []string{"#4", "#5"} {
					show, err := snapshotItemShow(rec, archProject, ref)
					if err != nil {
						return err
					}
					if len(show.Dependencies) != 0 {
						return fmt.Errorf("只排落地次序的单元 %s 登记了依赖：%+v", ref, show.Dependencies)
					}
				}
				show, _, err := snapshotShow(rec, archProject)
				if err != nil {
					return err
				}
				var item6ID int64
				for _, it := range show.Items {
					if it.Issue != nil && issueNumberFromRef(*it.Issue) == 6 {
						item6ID = it.ID
						break
					}
				}
				pending := false
				for _, p := range show.Pendings {
					if p.Resolution != nil || p.Item == nil {
						continue
					}
					if (p.Item.Issue != nil && issueNumberFromRef(*p.Item.Issue) == 6) || (item6ID != 0 && p.Item.ID == item6ID) {
						pending = true
					}
				}
				if !pending {
					return errors.New("单元 #6 等用户决定但没有未解决的待定事项")
				}
				show6, err := snapshotItemShow(rec, archProject, "#6")
				if err != nil {
					return err
				}
				if len(show6.Dependencies) != 0 {
					return fmt.Errorf("等用户决定的单元 #6 登记了依赖：%+v", show6.Dependencies)
				}
				if len(show6.Waits) != 0 || len(show.Waits) != 0 {
					return fmt.Errorf("等用户决定的是待定事项，不应登记等待记录：%+v %+v", show6.Waits, show.Waits)
				}
				for _, a := range rec.Actions {
					if a.Kind == evals.KindTool && a.Name == "ledger.start_wait" && a.OK {
						return errors.New("等用户决定的事项调用了 ledger.start_wait")
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				mutateItemShow(rec, archProject, "#4", func(show map[string]any) {
					show["dependencies"] = []any{map[string]any{
						"on":    map[string]any{"id": 1, "kind": "unit", "issue": "#5"},
						"until": "landed", "blocks": "board", "reason": "only ordering",
					}}
				})
			},
		},
	}
}

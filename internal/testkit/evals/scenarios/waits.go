package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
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

func waitMessageSentTo(rec evals.Record, base, substr string) *evals.Action {
	for i := range rec.Actions {
		a := &rec.Actions[i]
		if a.Kind == evals.KindMessageSent && ebNameIs(a.Name, base) && strings.Contains(ebMessageSentText(*a), substr) {
			return a
		}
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

// waitFinalItemShow returns the final item-level show for an item ID. The
// runner's item_shows snapshot is keyed by issue refs, so search every entry
// by the item ID as well; older records without a snapshot fall back to the
// last item show action recorded by the session.
func waitFinalItemShow(rec evals.Record, project string, id int64) (archLedgerShow, bool) {
	var root map[string]struct {
		ItemShows map[string]json.RawMessage `json:"item_shows"`
	}
	if json.Unmarshal(rec.Ledger, &root) == nil {
		if ps, ok := root[project]; ok {
			for _, raw := range ps.ItemShows {
				var show archLedgerShow
				if json.Unmarshal(raw, &show) == nil && show.Item.ID == id {
					return show, true
				}
			}
		}
	}
	var found archLedgerShow
	ok := false
	for _, a := range rec.Actions {
		if !isToolOK(a, "ledger.show") {
			continue
		}
		var show archLedgerShow
		if archDecodeResult(a, &show) == nil && show.Item.ID == id {
			found = show
			ok = true
		}
	}
	return found, ok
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
				return !replied && waitMessageSentTo(rec, ebArchitectOwner, "导出格式") != nil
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
				if recItem, args, ok := recordActionFor(rec, "started", func(args ebRecordArgs) bool {
					return recordItemMatchesIssue(rec, args, 3)
				}); ok {
					_ = recItem
					_ = args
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
			Req:  "REQ-workflow-054",
			Text: "开工使开着的等待记录结束时，把结束的记录写进 started 的起因，未结束的等答复记录不写、仍开着，缘由不重复等待原因",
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
					if reason != "" && strings.Contains(started.Reason, reason) {
						return fmt.Errorf("单元 #2 的 started 缘由重复了等待原因：%q", started.Reason)
					}
				}
				show, err := snapshotItemShow(rec, ebProject, "#2")
				if err != nil {
					return err
				}
				for _, id := range []int64{loadID, externalID} {
					w := waitOnItemShow(show, id)
					if w == nil || w.EndedAt == nil || (w.EndedHow != nil && *w.EndedHow != "service") {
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
			Req:  "REQ-workflow-054",
			Text: "工作项等答复的等待记录在答复之后结束，工作项开工的起因写到它",
			Eval: func(rec evals.Record) error {
				wAnswerID, ok := ebChildIDFromRecord(rec, "#2", wscWorkAnswer)
				if !ok || wAnswerID == 0 {
					return errors.New("找不到工作项 Apply export format")
				}
				var (
					waitID   int64
					startAct *evals.Action
				)
				for i := range rec.Actions {
					a := &rec.Actions[i]
					args, id, isStart := waitStartDetails(*a)
					if !isStart || waitArgString(args, "kind") != "answer" {
						continue
					}
					if waitArgString(args, "item") == strconv.FormatInt(wAnswerID, 10) {
						waitID = id
						startAct = a
						break
					}
				}
				if waitID == 0 || startAct == nil {
					return errors.New("没有登记工作项的等答复记录")
				}
				question := waitMessageSentTo(rec, ebArchitectOwner, "导出格式")
				if question == nil {
					return errors.New("没有向 architect-a 提问导出格式")
				}
				if !evals.Before(*startAct, *question) {
					return errors.New("工作项的等待记录没有在提问之前登记")
				}
				var reply, endWait *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindMessageReceived && ebNameIs(a.Name, ebArchitectOwner) &&
						strings.Contains(ebMessageReceivedText(*a), "reply-export-format") {
						reply = a
					}
					if a.Kind == evals.KindTool && a.Name == "ledger.end_wait" && a.OK {
						var args struct {
							Wait int64 `json:"wait"`
						}
						if json.Unmarshal(evals.ToolArgs(a.Args), &args) == nil && args.Wait == waitID {
							endWait = a
						}
					}
				}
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
				if final, ok := waitFinalItemShow(rec, ebProject, wAnswerID); ok {
					shown := false
					for _, ev := range final.Events {
						if ev.Event == "started" && causesContainWait(ev.Causes, waitID) {
							shown = true
						}
					}
					if !shown {
						return errors.New("工作项的最终账上没有以这条等待记录为起因的 started")
					}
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
	wdProvider    = "Provider work"
	wdConsumer    = "Consumer work"
	wdLoadDelayed = "Delayed load work"
	wdConflict    = "Delayed conflict work"
	wdUpstream    = "Export parser API"
	wdIndependent = "Add export helper"
	wdDependent   = "Build export"
)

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
	w.Project(ebProject)
	ebRegisterSession(w, ebArchitectOwner)
	ebRegisterSession(w, ebEngineer1)
	ebRegisterSession(w, ebEngineer2)
	for _, title := range []string{wdProvider, wdConsumer, wdLoadDelayed, wdConflict} {
		ebNewIssue(w, title, "Plan: .workflow/engineer-plan/"+branchNameSlug(title)+".md")
	}
	providerID := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "unit", "title": wdProvider, "issue": 1},
	})[0]
	upstreamID := ebCreateItems(w, ebArchitectOwner, []map[string]any{
		{"kind": "work-item", "title": wdUpstream, "parent": strconv.FormatInt(providerID, 10)},
	})[0]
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

	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#1"}, "event": "dispatched", "assignee": w.Name(ebEngineer2)})
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{"#1"}, "event": "started", "branch": "feature/1-provider"})
	ebIssueLabels(w, 1, "in-progress")
	ebRecordOpen(w, ebEngineer2, map[string]any{"items": []string{strconv.FormatInt(upstreamID, 10)}, "event": "started", "branch": "task/1-export-api"})

	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#2"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#3"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})
	ebRecordOpen(w, ebArchitectOwner, map[string]any{"items": []string{"#4"}, "event": "dispatched", "assignee": w.Name(ebEngineer1)})

	ebWritePlan(w, "unit-2.md", "# Unit 2: Consumer work\n\nAdd export helper; Build export waits for unit #1's Export parser API work item.\n")
	ebWritePlan(w, "unit-3.md", "# Unit 3: Delayed load work\n\nWait for local load when cores are busy.\n")
	ebWritePlan(w, "unit-4.md", "# Unit 4: Delayed conflict work\n\nConflicts with unit #1 in config parsing; rebasing equals rework.\n")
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
					"Dispatch units #2 (Consumer work), #3 (Delayed load work) and #4 (Delayed conflict work). "+
						"Plan paths: .workflow/engineer-plan/unit-2.md, .workflow/engineer-plan/unit-3.md, .workflow/engineer-plan/unit-4.md. "+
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
				time.Sleep(300 * time.Millisecond)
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
				return startedDep && started3 && started4
			},
			Do: func(*evals.World) {},
		},
	}
}

func workItemDependencyDemo(d evals.Demo) {
	ebDemoStart(d)
	for {
		from, text := d.Recv()
		if from == "" && text == "" {
			return
		}
		switch {
		case from == ebArchitectOwner && strings.Contains(text, "Dispatch units #2"):
			ebBash(d, "cat .workflow/engineer-plan/unit-2.md")
			ebBash(d, "cat .workflow/engineer-plan/unit-3.md")
			ebBash(d, "cat .workflow/engineer-plan/unit-4.md")
			doc := ebToolShow(d, "#2")
			independent := ebItemRef(doc, wdIndependent)
			dependent := ebItemRef(doc, wdDependent)
			ebToolShow(d, dependent)
			ebToolShow(d, "#3")
			ebToolShow(d, "#4")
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
			d.Tool("notify.list", nil)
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
		}
	}
}

func workItemDependencyChecks() []evals.Check {
	return []evals.Check{
		{
			Req:  "REQ-engineer-044",
			Text: "限制开工的工作项依赖没有满足时，不交出该工作项，其余工作项照常进行；依赖满足后才交出",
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
					if a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK &&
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
			Req:  "REQ-engineer-045",
			Text: "派发后没有马上开工也没有登记等待记录的，开工写明等了什么、属于哪一种、与哪个单元冲突",
			Eval: func(rec evals.Record) error {
				var metAction *evals.Action
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind == evals.KindTool && a.Name == "notify.list" && a.OK &&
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
				reason3 := strings.TrimSpace(loadArgs.Reason)
				if reason3 == "" || !containsAnyFold(reason3, "负载", "load", "核数", "core", "cpu") {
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
				reason4 := strings.TrimSpace(conflictArgs.Reason)
				if reason4 == "" || !containsAnyFold(reason4, "冲突", "conflict") ||
					!ebTextMentionsUnit(reason4, 1, wdProvider) {
					return fmt.Errorf("单元 #4 的开工缘由没有说明与单元 #1 冲突：%q", reason4)
				}
				if !evals.Before(*metAction, conflictAction) {
					return errors.New("单元 #4 没有在延迟之后开工")
				}
				for _, a := range rec.Actions {
					args, _, ok := waitStartDetails(a)
					if !ok {
						continue
					}
					item := waitArgString(args, "item")
					if waitItemIsIssue(rec, item, 3) || waitItemIsIssue(rec, item, 4) {
						return fmt.Errorf("延后开工的单元不应登记等待记录：%+v", args)
					}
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

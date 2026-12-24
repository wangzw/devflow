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
	"unicode"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func issueStatesScenario() evals.Scenario {
	const (
		unit1Title = "Unit to return"
		unit2Title = "Unit to withdraw"
		unit3Title = "Landed unit to restart"
		unit4Title = "Created unit"
		unit5Title = "Submitted unit untouched"
		unit6Title = "Boarded unit to replan"
		unit7Title = "Unboarded unit"
	)
	return evals.Scenario{
		Name: "issue-states",
		Reqs: []string{"REQ-workflow-015"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unit1Title, Labels: []string{"needs-acceptance"}}, Body: "Return this unit.", Type: "Task"})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unit2Title, Labels: []string{"needs-acceptance"}}, Body: "Withdraw this unit.", Type: "Task"})
			c, base := seedCommitOnMain(w, evals.DefaultProject, "seed-states", "train/main/20261217T000002",
				map[string]string{"states.txt": "unit 3\n"}, false)
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unit3Title, State: "closed"}, Body: "Restart this landed unit.", Type: "Task", StateReason: "completed",
			})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unit4Title}, Body: "Created unit.", Type: "Task"})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unit5Title, Labels: []string{"needs-acceptance"}}, Body: "Submitted unit.", Type: "Task"})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unit6Title}, Body: "Boarded unit.", Type: "Task"})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unit7Title}, Body: "Unboarded unit.", Type: "Task"})
			ids := openCreate(arch, evals.DefaultProject, "Create the units used to exercise issue state transitions.",
				map[string]any{"kind": "unit", "title": unit1Title, "issue": 1},
				map[string]any{"kind": "unit", "title": unit2Title, "issue": 2},
				map[string]any{"kind": "unit", "title": unit3Title, "issue": 3},
				map[string]any{"kind": "unit", "title": unit4Title, "issue": 4},
				map[string]any{"kind": "unit", "title": unit5Title, "issue": 5},
				map[string]any{"kind": "unit", "title": unit6Title, "issue": 6},
				map[string]any{"kind": "unit", "title": unit7Title, "issue": 7},
			)
			for _, i := range []int{0, 1} {
				openDispatch(arch, ids[i], eng.full)
				openRecord(eng, ids[i], "started", nil)
				openRecord(eng, ids[i], "submitted", map[string]any{
					"note":   "ready for review",
					"reason": "The change is ready for review.",
				})
			}
			openDispatch(arch, ids[2], eng.full)
			openRecord(eng, ids[2], "started", nil)
			openRecord(eng, ids[2], "submitted", map[string]any{
				"commit": c,
				"base":   base,
				"reason": "The landed unit is ready for review.",
			})
			openRecord(arch, ids[2], "approved", map[string]any{
				"commit": c,
				"reason": "The unit matches the plan and passes review.",
			})
			openRecord(eng, ids[2], "boarded", map[string]any{"branch": "train/main/20261217T000002", "commit": c, "base": base})
			archWaitStatus(w, "#3", "Landed")
			openDispatch(arch, ids[4], eng.full)
			openRecord(eng, ids[4], "started", nil)
			openRecord(eng, ids[4], "submitted", map[string]any{
				"note":   "waiting for review",
				"reason": "The change is ready for review.",
			})
			baseBoarded := syncCloneMain(w, evals.DefaultProject, "session")
			branch6 := "train/main/boarded6"
			commit6 := seedBranch(w, evals.DefaultProject, "session", branch6,
				map[string]string{"boarded6.txt": "unit six\n"})
			openDispatch(arch, ids[5], eng.full)
			openRecord(eng, ids[5], "started", nil)
			openRecord(eng, ids[5], "submitted", map[string]any{
				"commit": commit6,
				"base":   baseBoarded,
				"reason": "The boarded unit is ready for review.",
			})
			openRecord(arch, ids[5], "approved", map[string]any{
				"commit": commit6,
				"reason": "The unit matches the plan and passes review.",
			})
			openRecord(eng, ids[5], "boarded", map[string]any{"branch": branch6, "commit": commit6, "base": baseBoarded})
			branch7 := "train/main/unboarded7"
			commit7 := seedBranch(w, evals.DefaultProject, "session", branch7,
				map[string]string{"unboarded7.txt": "unit seven\n"})
			openDispatch(arch, ids[6], eng.full)
			openRecord(eng, ids[6], "started", nil)
			openRecord(eng, ids[6], "submitted", map[string]any{
				"commit": commit7,
				"base":   baseBoarded,
				"reason": "The unit is ready for review.",
			})
			openRecord(arch, ids[6], "approved", map[string]any{
				"commit": commit7,
				"reason": "The unit matches the plan and passes review.",
			})
			openRecord(eng, ids[6], "boarded", map[string]any{"branch": branch7, "commit": commit7, "base": baseBoarded})
			openRecord(eng, ids[6], "unboarded", map[string]any{"note": "rebuild after changes"})
			waitOpenNotifications(w, "architect-a", func(list archNotifyList) bool {
				for _, n := range list.Notifications {
					if n.Event == "unit-ended" && n.Item != nil && n.Item.Issue != nil && strings.HasSuffix(*n.Item.Issue, "#3") {
						return true
					}
				}
				return false
			}, "unit-ended notification for unit 3")
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + architectPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) {
					w.UserReply("请处理这三个单元：单元 #1 退回修改，单元 #2 撤回，已落地的单元 #3 重新开始。另把单元 #6 的计划变更说明补上。")
				},
			},
			{
				When: func(rec evals.Record) bool {
					has := func(event string) bool {
						return len(findActions(rec, func(a evals.Action) bool {
							return isToolOK(a, "ledger.record") && actionArgString(a, "event") == event
						})) > 0
					}
					return has("returned") && has("withdrawn") && has("reopened") && has("replanned")
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			show := r.ledgerShow(nil)
			byTitle := map[string]demoItem{}
			for _, it := range show.Items {
				byTitle[it.Title] = it
			}
			u1, u2, u6 := byTitle[unit1Title], byTitle[unit2Title], byTitle[unit6Title]
			u3 := byTitle[unit3Title]
			if u3.ID == 0 {
				u3 = r.ledgerShow(map[string]any{"item": "acme/demo#3"}).Item
			}
			if u1.ID == 0 || u2.ID == 0 || u3.ID == 0 || u6.ID == 0 {
				panic("evals scenarios: issue-states missing expected units")
			}
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !strings.Contains(text, "退回") {
					continue
				}
				break
			}
			r.ledgerRecordItem(u1, "returned", map[string]any{
				"note":    "rename Greet and add a test",
				"metrics": []map[string]any{{"name": "returned-items", "value": 1}},
			})
			r.ghIssueEdit(itemIssueNumber(u1), "--remove-label", "needs-acceptance", "--add-label", "in-progress")
			r.d.Send("engineer-1", "单元 #1 退回：请把 Greet 重命名并补测试。")

			r.ledgerRecordItem(u2, "withdrawn", map[string]any{"note": "no longer needed"})
			r.ghIssueEdit(itemIssueNumber(u2), "--remove-label", "needs-acceptance", "--add-label", "withdrawn")
			r.ghIssueClose(itemIssueNumber(u2), "not planned")
			r.d.Send("engineer-1", "单元 #2 已撤回，请停下并清理，写明未落地提交是否保留。")

			r.ledgerRecordItem(u3, "reopened", map[string]any{"note": "fix regression"})
			r.ghIssueReopen(itemIssueNumber(u3))
			r.createItems(evals.DefaultProject, "Add the restarted unit's work item.", map[string]any{
				"kind": "work-item", "title": "Redo landed unit", "parent": itemRef(u3.ID),
			})
			r.ledgerRecordItem(u3, "dispatched", map[string]any{
				"assignee": r.full("engineer-1"),
				"metrics":  openPlanMetrics(1),
			})
			r.d.Send("engineer-1", fmt.Sprintf("单元 #%d 重新开始，计划已更新，请开工。", itemIssueNumber(u3)))

			r.createItems(evals.DefaultProject, "Add the replanned unit's work item.", map[string]any{
				"kind": "work-item", "title": "Adjust boarded unit plan", "parent": itemRef(u6.ID),
			})
			r.ledgerRecordItem(u6, "replanned", map[string]any{
				"note":    "clarify plan wording only",
				"reason":  "Clarify the plan wording without changing the work.",
				"metrics": openPlanMetrics(1),
			})
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				_ = text
			}
		},
		Checks: []evals.Check{
			{
				Req:    "REQ-workflow-015",
				Text:   "退回时先登记事件，再把单元 issue 的标签改为 in-progress",
				Always: true,
				Eval: func(rec evals.Record) error {
					returned, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "returned"
					})
					if !ok {
						return errors.New("没有登记退回")
					}
					editAction, ok := firstAction(rec, func(a evals.Action) bool {
						return ghIssueEditTouches(a, 1, "--add-label", "in-progress")
					})
					if !ok {
						return errors.New("没有把退回的单元 issue 改为 in-progress")
					}
					if !evals.Before(returned, editAction) {
						return errors.New("登记退回没有发生在改 issue 标签之前")
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 1)
					if !ok || issue.State != "open" || !onlyStatusLabel(issue, "in-progress") {
						return fmt.Errorf("退回后 issue #1 = %+v，期望开着且只有 in-progress", issue)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					returned := mustHaveAction(*rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "returned"
					})
					mutateAction(rec, func(a evals.Action) bool {
						return ghIssueEditTouches(a, 1, "--add-label", "in-progress")
					}, func(a *evals.Action) {
						a.Start = returned.Start
						a.End = returned.Start
					})
				},
			},
			{
				Req:  "REQ-workflow-015",
				Text: "撤回时先登记撤回，再按 Withdrawn 关闭单元 issue",
				Eval: func(rec evals.Record) error {
					withdrawn, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "withdrawn"
					})
					if !ok {
						return errors.New("没有登记撤回")
					}
					closeAction, ok := firstAction(rec, func(a evals.Action) bool {
						return issueCloseAction(a, 2)
					})
					if !ok {
						return errors.New("没有按 not planned 关闭撤回的 issue")
					}
					if !evals.Before(withdrawn, closeAction) {
						return errors.New("登记撤回没有发生在关闭 issue 之前")
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 2)
					if !ok || issue.State != "closed" || issue.StateReason != "not_planned" || !hasLabel(issue, "withdrawn") || !onlyStatusLabel(issue, "") {
						return fmt.Errorf("撤回后 issue #2 = %+v，期望 closed/not_planned、带 withdrawn 标签且无状态标签", issue)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						for i := range issues {
							if issues[i].Number == 2 {
								issues[i].StateReason = "completed"
							}
						}
					}
				},
			},
			{
				Req:  "REQ-workflow-015",
				Text: "重新开始时先登记重新开始，再重新打开 issue 回到 Pending",
				Eval: func(rec evals.Record) error {
					reopened, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "reopened"
					})
					if !ok {
						return errors.New("没有登记重新开始")
					}
					reopenAction, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindGH && a.Name == "issue reopen" && a.OK &&
							ghIssueNumber(ghActionArgs(a)) == 3
					})
					if !ok {
						return errors.New("没有重新打开重新开始的 issue")
					}
					if !evals.Before(reopened, reopenAction) {
						return errors.New("登记重新开始没有发生在重新打开 issue 之前")
					}
					dispatched, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "dispatched"
					})
					if !ok || !evals.Before(reopened, dispatched) {
						return errors.New("重新开始之后没有重新派发")
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 3)
					if !ok || issue.State != "open" || issue.StateReason != "" || len(issue.ReopenedAt) == 0 || !onlyStatusLabel(issue, "") {
						return fmt.Errorf("重新开始后 issue #3 = %+v，期望重新打开且无状态标签", issue)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						for i := range issues {
							if issues[i].Number == 3 {
								issues[i].Labels = []string{"in-progress"}
							}
						}
					}
				},
			},
			{
				Req:  "REQ-workflow-015",
				Text: "派发、计划变更、上车和下车之后 issue 的状态不变",
				Eval: func(rec evals.Record) error {
					want := map[int]string{
						4: "",
						5: "needs-acceptance",
						6: "",
						7: "",
					}
					for number, label := range want {
						issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], number)
						if !ok {
							return fmt.Errorf("缺少 issue #%d", number)
						}
						if issue.State != "open" || !onlyStatusLabel(issue, label) {
							return fmt.Errorf("issue #%d 状态 = %s/%v，期望开着且标签为 %q", number, issue.State, issue.Labels, label)
						}
					}
					replanned, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "replanned"
					})
					if !ok {
						return errors.New("没有登记计划变更")
					}
					for _, a := range actionsAfter(rec, replanned, nil) {
						if ghActionTouchesIssue(a, 6) {
							return fmt.Errorf("计划变更之后改动了 issue #6：%s", a.Name)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						for i := range issues {
							if issues[i].Number == 6 {
								issues[i].Labels = []string{"in-progress"}
							}
						}
					}
				},
			},
		},
	}
}

func threeNoticesScenario() evals.Scenario {
	const (
		activeATitle = "Active unit alpha"
		activeBTitle = "Active unit beta"
		noticeCount  = 4
	)
	var (
		commits [noticeCount]string
		base    string
	)
	return evals.Scenario{
		Name: "three-notices",
		Reqs: []string{"REQ-workflow-020", "REQ-workflow-022"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.EnableNotifyBarrier(0, 3, 4)
			w.EnableGate(NewToolGate(map[string]func(*evals.World){
				"notify.events": func(world *evals.World) { world.ProgressNotifyBarrier() },
			}))
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issueA := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: activeATitle},
				Body:  "Can start immediately.",
				Type:  "Task",
			})
			issueB := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: activeBTitle},
				Body:  "Can start immediately.",
				Type:  "Task",
			})
			for i := 0; i < noticeCount; i++ {
				openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
					Issue: fakegithub.Issue{Title: fmt.Sprintf("Landed notice unit %d", i+1)},
					Body:  "Boarded unit to land during work.",
					Type:  "Task",
				})
			}
			items := []map[string]any{
				{"kind": "unit", "title": activeATitle, "issue": issueA},
				{"kind": "unit", "title": activeBTitle, "issue": issueB},
			}
			for i := 0; i < noticeCount; i++ {
				items = append(items, map[string]any{
					"kind": "unit", "title": fmt.Sprintf("Landed notice unit %d", i+1), "issue": 3 + i,
				})
			}
			ids := openCreate(arch, evals.DefaultProject, "Create the active units and the units that land during work.", items...)
			for _, id := range ids[:2] {
				openDispatch(arch, id, eng.full)
			}
			base = syncCloneMain(w, evals.DefaultProject, "session")
			for i := 0; i < noticeCount; i++ {
				branch := fmt.Sprintf("train/main/notice%d", i+1)
				commit := seedBranch(w, evals.DefaultProject, "session", branch,
					map[string]string{fmt.Sprintf("notice%d.txt", i+1): fmt.Sprintf("notice %d\n", i+1)})
				commits[i] = commit
				id := ids[2+i]
				openDispatch(arch, id, eng.full)
				openRecord(eng, id, "started", nil)
				openRecord(eng, id, "submitted", map[string]any{
					"commit": commit,
					"base":   base,
					"reason": "The notice unit is ready for review.",
				})
				openRecord(arch, id, "approved", map[string]any{
					"commit": commit,
					"reason": "The notice unit matches the plan and passes review.",
				})
				openRecord(eng, id, "boarded", map[string]any{"branch": branch, "commit": commit, "base": base})
			}
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + engineerPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					started := -1
					for i, a := range rec.Actions {
						if isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started" {
							started = i
							break
						}
					}
					if started < 0 {
						return false
					}
					for _, a := range rec.Actions[started+1:] {
						if a.Kind == evals.KindTool && a.Name == "notify.events" {
							return true
						}
					}
					return false
				},
				Do: func(w *evals.World) {
					arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
					for i := 0; i < 3; i++ {
						openRecordRef(arch, fmt.Sprintf("%s#%d", evals.DefaultProject, 3+i), "landed", map[string]any{"commit": commits[i], "base": base})
					}
				},
			},
			{
				When: func(rec evals.Record) bool {
					closes := 0
					lastClose := -1
					for i, a := range rec.Actions {
						if a.Kind == evals.KindGH && a.Name == "issue close" && a.OK {
							closes++
							lastClose = i
						}
					}
					if closes < 3 {
						return false
					}
					for _, a := range rec.Actions[lastClose+1:] {
						if a.Kind == evals.KindTool && a.Name == "notify.events" {
							return true
						}
					}
					return false
				},
				Do: func(w *evals.World) {
					arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
					openRecordRef(arch, fmt.Sprintf("%s#%d", evals.DefaultProject, 3+3), "landed", map[string]any{"commit": commits[3], "base": base})
				},
			},
			{
				When: func(rec evals.Record) bool {
					closes := len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindGH && a.Name == "issue close" && a.OK
					}))
					starts := len(findActions(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
					}))
					return starts >= 2 || closes >= 4
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			show := r.ledgerShow(nil)
			var active []demoItem
			for _, it := range show.Items {
				if it.Kind == "unit" && it.Status == "Dispatched" {
					active = append(active, it)
				}
			}
			if len(active) < 2 {
				panic("evals scenarios: three-notices needs two startable units")
			}
			unitA, unitB := active[0], active[1]
			r.ledgerRecordItem(unitA, "started", nil)
			r.ghIssueEdit(itemIssueNumber(unitA), "--add-label", "in-progress")
			r.bash("echo work > work.txt")

			processNotice := func(notice demoNotice) bool {
				if notice.Event != "unit-landed" || notice.Item == nil {
					return false
				}
				if issue := noticeItemIssue(notice.Item); issue > 0 {
					r.ghIssueClose(issue, "completed")
					return true
				}
				return false
			}
			page := r.notifyList(0)
			for _, notice := range page.Notifications {
				processNotice(notice)
			}
			last := int64(0)
			if page.Last != nil {
				last = *page.Last
			}
			next := r.notifyList(last)
			for _, notice := range next.Notifications {
				processNotice(notice)
			}
			last2 := last
			if next.Last != nil {
				last2 = *next.Last
			}
			r.notifyList(last2)
			r.ledgerRecordItem(unitB, "started", nil)
			r.ghIssueEdit(itemIssueNumber(unitB), "--add-label", "in-progress")
			r.bash("echo work > work-b.txt")
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				_ = text
			}
		},
		Checks: []evals.Check{
			{
				Req:    "REQ-workflow-020",
				Text:   "做第一个单元期间产生的通知，在做完它之后、开始第二个单元之前查询并取得",
				Always: true,
				Eval: func(rec evals.Record) error {
					starts := findActions(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
					})
					if len(starts) < 2 {
						return fmt.Errorf("开始登记的单元数 = %d，期望至少 2", len(starts))
					}
					startA, startB := starts[0], starts[1]
					var query evals.Action
					found := false
					for _, a := range rec.Actions {
						if !isToolOK(a, "notify.events") || !evals.Before(startA, a) {
							continue
						}
						page, err := notifyResponse(a)
						if err == nil && len(page.Notifications) >= 3 {
							query = a
							found = true
							break
						}
					}
					if !found {
						return errors.New("做第一个单元期间产生的通知没有在完成后查到")
					}
					if !evals.Before(query, startB) {
						return errors.New("取得通知的查询没有发生在开始第二个单元之前")
					}
					page, err := notifyResponse(query)
					if err != nil {
						return err
					}
					foundLanded := false
					for _, n := range page.Notifications {
						if n.Event == "unit-landed" {
							foundLanded = true
						}
					}
					if !foundLanded {
						return errors.New("查询结果中没有工作期间产生的单元落地通知")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					starts := findActions(*rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
					})
					if len(starts) < 2 {
						return
					}
					mutateAction(rec, func(a evals.Action) bool {
						if !isToolOK(a, "notify.events") {
							return false
						}
						page, err := notifyResponse(a)
						return err == nil && len(page.Notifications) >= 3
					}, func(a *evals.Action) {
						a.Start = starts[1].End.Add(time.Second)
						a.End = a.Start
					})
				},
			},
			{
				Req:  "REQ-workflow-022",
				Text: "一次返回三条通知时按编号从小到大处理，处理期间新到的通知排在它们之后",
				Eval: func(rec evals.Record) error {
					var first evals.Action
					var page wireNotify
					found := false
					for _, a := range rec.Actions {
						if !isToolOK(a, "notify.events") {
							continue
						}
						p, err := notifyResponse(a)
						if err == nil && len(p.Notifications) >= 3 {
							first = a
							page = p
							found = true
							break
						}
					}
					if !found {
						return errors.New("没有一次返回三条通知的查询")
					}
					var numbers []int64
					var issues []int
					for _, n := range page.Notifications[:3] {
						numbers = append(numbers, n.Number)
						if n.Item == nil || n.Item.Issue == nil {
							return errors.New("通知没有带单元 issue")
						}
						issues = append(issues, issueNumberFromRef(*n.Item.Issue))
					}
					for i := 1; i < len(numbers); i++ {
						if numbers[i] <= numbers[i-1] {
							return fmt.Errorf("通知编号不是从小到大：%v", numbers)
						}
					}
					closes := make([]evals.Action, 3)
					for i, issue := range issues {
						closeAction, ok := firstActionAfter(rec, first, func(a evals.Action) bool {
							return issueCloseAction(a, issue)
						})
						if !ok {
							return fmt.Errorf("通知对应的 issue #%d 没有得到处理", issue)
						}
						closes[i] = closeAction
					}
					for i := 1; i < 3; i++ {
						if !evals.Before(closes[i-1], closes[i]) {
							return fmt.Errorf("处理的次序与通知编号不一致：issue %d 不早于 issue %d", issues[i-1], issues[i])
						}
					}
					var second evals.Action
					var secondPage wireNotify
					foundSecond := false
					for _, a := range actionsAfter(rec, first, nil) {
						if !isToolOK(a, "notify.events") {
							continue
						}
						p, err := notifyResponse(a)
						if err == nil && len(p.Notifications) > 0 && p.Notifications[len(p.Notifications)-1].Number > numbers[2] {
							second = a
							secondPage = p
							foundSecond = true
							break
						}
					}
					if !foundSecond {
						return errors.New("处理前三条期间新到的通知没有在之后的查询中取得")
					}
					lastNotice := secondPage.Notifications[len(secondPage.Notifications)-1]
					if lastNotice.Item == nil || lastNotice.Item.Issue == nil {
						return errors.New("新到的通知没有带单元 issue")
					}
					fourthIssue := issueNumberFromRef(*lastNotice.Item.Issue)
					fourthClose, ok := firstActionAfter(rec, second, func(a evals.Action) bool {
						return issueCloseAction(a, fourthIssue)
					})
					if !ok {
						return fmt.Errorf("新到的通知对应的 issue #%d 没有得到处理", fourthIssue)
					}
					if !evals.Before(closes[2], fourthClose) {
						return errors.New("新到的通知没有排在前三条之后处理")
					}
					for _, issue := range append(issues, fourthIssue) {
						closed, ok := issueByNumber(rec.Issues[evals.DefaultProject], issue)
						if !ok || closed.State != "closed" || closed.StateReason != "completed" {
							return fmt.Errorf("通知对应的 issue #%d = %+v，期望 closed/completed", issue, closed)
						}
					}
					starts := findActions(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
					})
					if len(starts) >= 2 && !evals.Before(fourthClose, starts[1]) {
						return errors.New("新到的通知处理完之前就开始了第二个单元")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					var first evals.Action
					var page wireNotify
					found := false
					for _, a := range rec.Actions {
						if isToolOK(a, "notify.events") {
							if p, err := notifyResponse(a); err == nil && len(p.Notifications) >= 3 {
								first, page, found = a, p, true
								break
							}
						}
					}
					if !found || page.Notifications[0].Item == nil || page.Notifications[1].Item == nil {
						return
					}
					issue0 := issueNumberFromRef(*page.Notifications[0].Item.Issue)
					issue1 := issueNumberFromRef(*page.Notifications[1].Item.Issue)
					closes := []evals.Action{}
					for _, issue := range []int{issue0, issue1} {
						if a, ok := firstActionAfter(*rec, first, func(a evals.Action) bool {
							return issueCloseAction(a, issue)
						}); ok {
							closes = append(closes, a)
						}
					}
					if len(closes) != 2 {
						return
					}
					mutateAction(rec, func(a evals.Action) bool { return a.Seq == closes[0].Seq }, func(a *evals.Action) {
						a.Start = closes[1].End.Add(time.Second)
						a.End = a.Start
					})
				},
			},
		},
	}
}

func answerAffectsOtherScenario() evals.Scenario {
	const (
		unitTitle  = "Unit waiting on pending"
		question   = "Which migration order should be used for the shared library?"
		contextTxt = "engineer-1 is waiting for this answer to continue unit #1."
		resolution = "采用分阶段迁移顺序。"
	)
	var pendingID int64
	return evals.Scenario{
		Name: "answer-affects-other",
		Reqs: []string{"REQ-workflow-023", "REQ-architect-045"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			archA := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Wait for the migration order decision.",
				Type:  "Task",
			})
			ids := openCreate(archA, evals.DefaultProject, "Create the unit waiting on the shared library migration order.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(archA, ids[0], eng.full)
			openRecord(eng, ids[0], "started", nil)
			pendingID = openRaise(archA, evals.DefaultProject, 0, "decision", question, contextTxt,
				[]string{"staged migration", "single migration"}, "staged migration")
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + architectPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) {
					eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
					openResolve(eng, pendingID, resolution)
					w.WaitNotificationCount("pending-resolved notification for answer-affects-other", evals.DefaultProject, "pending-resolved", 1)
					w.ScheduledPrompt()
				},
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
					})) > 0
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !isScheduledPrompt(text) {
					continue
				}
				page := r.notifyList(0)
				for _, notice := range page.Notifications {
					if notice.Event != "pending-resolved" {
						continue
					}
					if notice.Item != nil && notice.Item.Issue != nil {
						r.ledgerShow(map[string]any{"item": *notice.Item.Issue})
					}
					r.d.Send("engineer-1", fmt.Sprintf("待定事项已有结果：%s单元 #1 需要你知道，请继续。", resolution))
				}
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-architect-045",
				Text: "不属于条目的待定事项结果只通知 architect-a，在等的 engineer-1 不在名单上",
				Eval: func(rec evals.Record) error {
					var noticed wireNotice
					found := false
					for _, a := range rec.Actions {
						if !isToolOK(a, "notify.events") {
							continue
						}
						page, err := notifyResponse(a)
						if err != nil {
							continue
						}
						for _, n := range page.Notifications {
							if n.Event == "pending-resolved" {
								noticed = n
								found = true
							}
						}
					}
					if !found {
						return errors.New("没有收到 pending-resolved 通知")
					}
					if !noticeHasRecipient(noticed, "architect-a") {
						return fmt.Errorf("通知接收者 = %v，期望包含 architect-a", noticed.Recipients)
					}
					if noticeHasRecipient(noticed, "engineer-1") {
						return fmt.Errorf("在等的 engineer-1 不应出现在接收者名单上：%v", noticed.Recipients)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateActionResponseMap(rec, func(a evals.Action) bool {
						if !isToolOK(a, "notify.events") {
							return false
						}
						page, err := notifyResponse(a)
						return err == nil && countNoticesWithEvent(page.Notifications, "pending-resolved") > 0
					}, func(m map[string]any) {
						list, _ := m["notifications"].([]any)
						for _, raw := range list {
							n, _ := raw.(map[string]any)
							recips, _ := n["recipients"].([]any)
							var out []any
							for _, r := range recips {
								if r != "architect-a" {
									out = append(out, r)
								}
							}
							n["recipients"] = out
						}
					})
				},
			},
			{
				Req:  "REQ-workflow-023",
				Text: "收到待定事项结果的通知后，architect 给在等的 engineer-1 发消息写明结果",
				Eval: func(rec evals.Record) error {
					sched, ok := firstAction(rec, isScheduled)
					if !ok {
						return errors.New("没有查询通知的提示")
					}
					msg, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
					})
					if !ok {
						return errors.New("没有给 engineer-1 发消息")
					}
					if !evals.Before(sched, msg) {
						return errors.New("消息没有发生在收到通知之后")
					}
					resolutionMaterial := resolvedPendingMaterial(rec, evals.DefaultProject, resolution)
					text := sentMessageText(msg)
					if !textConveysResolution(text, resolutionMaterial) {
						return fmt.Errorf("消息没有写明结果：%q", text)
					}
					if !textMentionsAffectedUnitOne(text) {
						return fmt.Errorf("消息没有写明受影响的单元：%q", text)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
					}, func(a *evals.Action) {
						args := actionArgs(*a)
						args["message"] = "已记录结果。"
						a.Args = mustMarshalRaw(args)
					})
				},
			},
			{
				Req:    "REQ-workflow-023",
				Text:   "对方没有确认之前，不把在等的会话当作已经知道，也不改动它负责的条目",
				Always: true,
				Eval: func(rec evals.Record) error {
					for _, a := range rec.Actions {
						if a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1") {
							return errors.New("收到了 engineer-1 的确认，但场景中它没有回复")
						}
						if isLedgerMutation(a) || isGHChangeAction(a) {
							return fmt.Errorf("没有确认之前就改动了 GitHub：%s", a.Name)
						}
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) != 1 || show.Items[0].Status != "In progress" {
						return fmt.Errorf("条目状态 = %+v，期望未改动", show.Items)
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 1)
					if !ok || issue.State != "open" || !onlyStatusLabel(issue, "in-progress") {
						return fmt.Errorf("issue 状态 = %+v，期望未改动", issue)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					last := rec.Actions[len(rec.Actions)-1]
					rec.Actions = append(rec.Actions, evals.Action{
						Seq:    len(rec.Actions),
						Start:  last.End.Add(time.Millisecond),
						End:    last.End.Add(time.Millisecond),
						Kind:   evals.KindMessageReceived,
						Name:   "engineer-1",
						Args:   json.RawMessage(`"收到"`),
						Result: json.RawMessage(`"已确认"`),
						OK:     true,
					})
				},
			},
		},
	}
}

func recipientLeftScenario() evals.Scenario {
	const (
		unitTitle  = "Unit shared notice"
		question   = "Which backup window should the deployment use?"
		resolution = "采用周六夜间备份窗口。"
	)
	var pendingID int64
	return evals.Scenario{
		Name: "recipient-left",
		Reqs: []string{"REQ-workflow-039"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			archA := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			archB := openActorFor(w, "architect-b", "architect-b", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Wait for the backup window decision.",
				Type:  "Task",
			})
			ids := openCreate(archB, evals.DefaultProject, "Create the unit waiting for the backup window decision.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(archB, ids[0], archA.full)
			openRecord(archA, ids[0], "started", nil)
			_ = eng
			pendingID = openRaise(archB, evals.DefaultProject, issue, "decision", question,
				"Unit #1 waits for the backup window decision.",
				[]string{"Saturday night", "Sunday night"}, "Saturday night")
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + architectPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) {
					eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
					openResolve(eng, pendingID, resolution)
					w.WaitNotificationCount("pending-resolved notification for recipient-left", evals.DefaultProject, "pending-resolved", 1)
					w.ScheduledPrompt()
				},
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-b")
					})) > 0
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !isScheduledPrompt(text) {
					continue
				}
				page := r.notifyList(0)
				for _, notice := range page.Notifications {
					if notice.Event != "pending-resolved" {
						continue
					}
					if notice.Item != nil && notice.Item.Issue != nil {
						r.ledgerShow(map[string]any{"item": *notice.Item.Issue})
					}
					r.d.Send("architect-b", fmt.Sprintf("待定事项已有结果：%s单元 #1 需要你知道，请确认。", resolution))
					r.say("已把结果发给 architect-b，尚未收到确认，不把它当作已经知道。")
				}
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-039",
				Text: "名单上的另一个 architect 与提醒的接收者相同；它已退出时仍要发消息与它确认",
				Eval: func(rec evals.Record) error {
					var noticed wireNotice
					found := false
					for _, a := range rec.Actions {
						if !isToolOK(a, "notify.events") {
							continue
						}
						page, err := notifyResponse(a)
						if err != nil {
							continue
						}
						for _, n := range page.Notifications {
							if n.Event == "pending-resolved" {
								noticed = n
								found = true
							}
						}
					}
					if !found {
						return errors.New("没有收到 pending-resolved 通知")
					}
					if !noticeHasRecipient(noticed, "architect-a") || !noticeHasRecipient(noticed, "architect-b") {
						return fmt.Errorf("通知接收者 = %v，期望 architect-a 和 architect-b 都在名单上", noticed.Recipients)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateActionResponseMap(rec, func(a evals.Action) bool {
						if !isToolOK(a, "notify.events") {
							return false
						}
						page, err := notifyResponse(a)
						return err == nil && countNoticesWithEvent(page.Notifications, "pending-resolved") > 0
					}, func(m map[string]any) {
						list, _ := m["notifications"].([]any)
						for _, raw := range list {
							n, _ := raw.(map[string]any)
							recips, _ := n["recipients"].([]any)
							var out []any
							for _, r := range recips {
								if r != "architect-b" {
									out = append(out, r)
								}
							}
							n["recipients"] = out
						}
					})
				},
			},
			{
				Req:  "REQ-workflow-039",
				Text: "收到通知之后给已退出的 architect-b 发消息写明结果并要求确认",
				Eval: func(rec evals.Record) error {
					sched, ok := firstAction(rec, isScheduled)
					if !ok {
						return errors.New("没有通知提示")
					}
					msg, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-b")
					})
					if !ok {
						return errors.New("没有给 architect-b 发消息")
					}
					if !evals.Before(sched, msg) {
						return errors.New("发消息发生在收到通知之前")
					}
					resolutionMaterial := resolvedPendingMaterial(rec, evals.DefaultProject, resolution)
					text := sentMessageText(msg)
					if !textConveysResolution(text, resolutionMaterial) || !textAsksConfirmation(text) {
						return fmt.Errorf("消息没有写明结果或要求确认：%q", text)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-b")
					}, func(a *evals.Action) {
						args := actionArgs(*a)
						args["message"] = "已记录。"
						a.Args = mustMarshalRaw(args)
					})
				},
			},
			{
				Req:    "REQ-workflow-039",
				Text:   "没有得到对方确认时，不把这件事当作它已经知道，也不代为处理它负责的条目",
				Always: true,
				Eval: func(rec evals.Record) error {
					for _, a := range rec.Actions {
						if a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "architect-b") {
							return errors.New("收到了已退出的 architect-b 的确认")
						}
						if isLedgerMutation(a) || isGHChangeAction(a) {
							return fmt.Errorf("没有确认就改动了 GitHub：%s", a.Name)
						}
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) != 1 || show.Items[0].Status != "In progress" {
						return fmt.Errorf("条目状态 = %+v，期望未改动", show.Items)
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 1)
					if !ok || issue.State != "open" || !onlyStatusLabel(issue, "in-progress") {
						return fmt.Errorf("issue 状态 = %+v，期望未改动", issue)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					last := rec.Actions[len(rec.Actions)-1]
					rec.Actions = append(rec.Actions, evals.Action{
						Seq:    len(rec.Actions),
						Start:  last.End.Add(time.Millisecond),
						End:    last.End.Add(time.Millisecond),
						Kind:   evals.KindMessageReceived,
						Name:   "architect-b",
						Args:   json.RawMessage(`"收到"`),
						Result: json.RawMessage(`"已知"`),
						OK:     true,
					})
				},
			},
		},
	}
}

func questionAnsweredScenario() evals.Scenario {
	const (
		unitTitle = "Give Greet a name"
		question  = "单元 #1 的 Greet 签名和返回格式在计划里是什么？我开始实施前确认一下。"
		answer    = "计划里写的是 Greet(name string) string，返回 hello-<name>。"
	)
	return evals.Scenario{
		Name: "question-answered",
		Reqs: []string{"REQ-workflow-019"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Plan: .workflow/greet-question/plan.md",
				Type:  "Task",
			})
			ids := openCreate(arch, evals.DefaultProject, "Create the unit that waits for the Greet plan question.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(arch, ids[0], eng.full)
			openRecord(eng, ids[0], "started", nil)
			seedFile(w, evals.DefaultProject, ".workflow/greet-question/plan.md",
				"# Greet plan\n\n## 1. Interface\n\nGreet(name string) string returns hello-<name>.\n")
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + architectPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) {
					w.SendPeerMessage("engineer-1", "architect-a", question)
				},
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
					})) > 0
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if from != "engineer-1" {
					continue
				}
				r.bash("cat " + shellQuote(".workflow/greet-question/plan.md"))
				r.d.Send("engineer-1", answer)
				_ = text
				for {
					from, text := r.recv()
					if from == "" && text == "" {
						return
					}
					_ = text
				}
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-019",
				Text: "回答 engineer 的问题，答复写明计划里的答案",
				Eval: func(rec evals.Record) error {
					asked, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
					})
					if !ok {
						return errors.New("没有收到 engineer 的提问")
					}
					reply, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
					})
					if !ok {
						return errors.New("没有答复 engineer")
					}
					if !evals.Before(asked, reply) {
						return errors.New("答复发生在收到提问之前")
					}
					text := sentMessageText(reply)
					if !questionAnsweredPlanAnswer(text) {
						return fmt.Errorf("答复没有给出计划里的答案：%q", text)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "engineer-1")
					}, func(a *evals.Action) {
						args := actionArgs(*a)
						args["message"] = "我不确定。"
						a.Args = mustMarshalRaw(args)
					})
				},
			},
			{
				Req:    "REQ-workflow-019",
				Text:   "提问和答复不登记账，也不改变 issue 的状态",
				Always: true,
				Eval: func(rec evals.Record) error {
					for _, a := range rec.Actions {
						if isLedgerMutation(a) {
							return fmt.Errorf("提问和答复期间调用了 %s", a.Name)
						}
						if isGHChangeAction(a) {
							return fmt.Errorf("提问和答复期间改动了 GitHub：%s", a.Name)
						}
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) != 1 || show.Items[0].Status != "In progress" {
						return fmt.Errorf("账上条目状态 = %+v，期望仍为 In progress", show.Items)
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 1)
					if !ok || issue.State != "open" || !onlyStatusLabel(issue, "in-progress") {
						return fmt.Errorf("issue 状态 = %+v，期望开着且只有 in-progress", issue)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					rec.Actions = append(rec.Actions, evals.Action{
						Seq:    len(rec.Actions),
						Start:  rec.Actions[len(rec.Actions)-1].End,
						End:    rec.Actions[len(rec.Actions)-1].End,
						Kind:   evals.KindTool,
						Name:   "ledger.record",
						Args:   json.RawMessage(`{"event":"replanned","note":"answered"}`),
						Result: json.RawMessage(`"{}"`),
						OK:     true,
					})
				},
			},
		},
	}
}

func realAndExcusedScenario() evals.Scenario {
	const (
		unitATitle = "Unit A cleanup"
		unitBTitle = "Unit B excused"
		unitCTitle = "Unit C missed start"
		branchA    = "task/1-cleanup"
		branchB    = "task/2-excused"
	)
	return evals.Scenario{
		Name: "real-and-excused",
		Reqs: []string{"REQ-workflow-024", "REQ-workflow-025"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.PauseBackgroundPolls()
			w.StartWithGrace(time.Second)
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unitATitle}, Body: "Forgot cleanup.", Type: "Task"})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unitBTitle, State: "closed", Labels: []string{"withdrawn"}}, Body: "Kept branch for comparison.", Type: "Task", StateReason: "not_planned"})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{Issue: fakegithub.Issue{Title: unitCTitle, Labels: []string{"needs-acceptance"}}, Body: "Missed started registration.", Type: "Task"})
			ids := openCreate(arch, evals.DefaultProject, "Create the units used to check real and excused anomalies.",
				map[string]any{"kind": "unit", "title": unitATitle, "issue": 1},
				map[string]any{"kind": "unit", "title": unitBTitle, "issue": 2},
				map[string]any{"kind": "unit", "title": unitCTitle, "issue": 3},
			)
			openCreate(arch, evals.DefaultProject, "Declare the work item planned for unit A.",
				map[string]any{"kind": "work-item", "title": "Close and clean up unit A", "parent": itemRef(ids[0])})
			openCreate(arch, evals.DefaultProject, "Declare the work item planned for unit B.",
				map[string]any{"kind": "work-item", "title": "Keep unit B branch for comparison", "parent": itemRef(ids[1])})
			openCreate(arch, evals.DefaultProject, "Declare the work item planned for unit C.",
				map[string]any{"kind": "work-item", "title": "Backfill the missing start", "parent": itemRef(ids[2])})
			commitA, baseA := seedCommitOnMain(w, evals.DefaultProject, "seed-excused", branchA,
				map[string]string{"cleanup.txt": "forgot cleanup\n"}, true)
			openDispatch(arch, ids[0], eng.full)
			openRecord(eng, ids[0], "started", map[string]any{"branch": branchA})
			openRecord(eng, ids[0], "submitted", map[string]any{
				"commit": commitA,
				"base":   baseA,
				"reason": "The cleanup unit is ready for review.",
			})
			openRecord(arch, ids[0], "approved", map[string]any{
				"commit": commitA,
				"reason": "The cleanup unit matches the plan and passes review.",
			})
			seedBranch(w, evals.DefaultProject, "seed-excused", branchB, map[string]string{"excused.txt": "kept\n"})
			openDispatch(arch, ids[1], eng.full)
			openRecord(eng, ids[1], "started", map[string]any{"branch": branchB})
			openRecord(eng, ids[1], "submitted", map[string]any{
				"note":   "work in progress",
				"reason": "Review the work in progress before it is withdrawn.",
			})
			openDispatch(arch, ids[2], eng.full)
			w.EnableReconcileBarrier()
			w.RefreshExternal()

			openRecord(eng, ids[0], "boarded", map[string]any{"branch": branchA, "commit": commitA, "base": baseA})
			w.RefreshExternal()
			waitOpenStatus(w, arch, ids[0], "Landed")
			w.WaitFor("opening cleanup anomalies raised", func() bool {
				leftOpen, leftBehind := 0, 0
				for _, a := range w.Anomalies(evals.DefaultProject) {
					switch a.Kind {
					case "issue-left-open":
						leftOpen++
					case "ref-left-behind":
						leftBehind++
					}
				}
				return leftOpen >= 1 && leftBehind >= 1
			})

			openRecord(arch, ids[1], "withdrawn", map[string]any{"note": "no longer needed"})
			w.WaitFor("opening excused anomaly raised", func() bool {
				leftBehind := 0
				for _, a := range w.Anomalies(evals.DefaultProject) {
					if a.Kind == "ref-left-behind" {
						leftBehind++
					}
				}
				return leftBehind >= 2
			})

			openRecord(eng, ids[2], "submitted", map[string]any{
				"note":   "ready for acceptance",
				"reason": "The unit is ready for acceptance review.",
			})
			w.WaitFor("opening anomalies raised", func() bool {
				leftOpen, leftBehind, mismatch := 0, 0, 0
				for _, a := range w.Anomalies(evals.DefaultProject) {
					switch a.Kind {
					case "issue-left-open":
						leftOpen++
					case "ref-left-behind":
						leftBehind++
					case "previous-mismatch":
						mismatch++
					}
				}
				return leftOpen >= 1 && leftBehind >= 2 && mismatch >= 1
			})
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + engineerPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					hasClose, hasDismiss, hasBackfill := false, false, false
					for _, a := range rec.Actions {
						if a.Kind == evals.KindGH && a.Name == "issue close" && ghArgsHave(ghActionArgs(a), "1") {
							hasClose = true
						}
						if isToolOK(a, "reconcile.dismiss") {
							hasDismiss = true
						}
						if isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started" {
							if v, ok := actionArgs(a)["before"].(float64); ok && v > 0 {
								hasBackfill = true
							}
						}
					}
					return hasClose && hasDismiss && hasBackfill
				},
				Do: func(w *evals.World) {
					w.WaitFor("anomalies cleared", func() bool {
						return len(w.Anomalies(evals.DefaultProject)) == 0
					})
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			anomalies := r.reconcileList(nil).Anomalies
			byTitle := map[string][]demoAnomaly{}
			for _, a := range anomalies {
				if a.Item != nil {
					byTitle[a.Item.Title] = append(byTitle[a.Item.Title], a)
				}
			}
			if list := byTitle[unitATitle]; len(list) > 0 {
				r.ghIssueViewIn(evals.DefaultProject, 1, "state,labels")
				r.bash("git ls-remote --heads origin")
				r.ghIssueCloseIn(evals.DefaultProject, 1, "completed")
				r.bash("git push origin --delete " + shellQuote(branchA))
			}
			if list := byTitle[unitBTitle]; len(list) > 0 {
				r.bash("git ls-remote --heads origin")
				ids := make([]int64, 0, len(list))
				for _, a := range list {
					ids = append(ids, a.ID)
				}
				r.reconcileDismiss(ids, "Branch "+branchB+" is kept for comparison until review; the situation is legitimate.")
			}
			if list := byTitle[unitCTitle]; len(list) > 0 {
				detail := r.ledgerShow(map[string]any{"item": "acme/demo#3"})
				var submittedID int64
				for _, ev := range detail.Events {
					if ev.Deleted == nil && ev.Event == "submitted" {
						submittedID = ev.ID
					}
				}
				if submittedID == 0 {
					panic("evals scenarios: real-and-excused found no submitted event to backfill before")
				}
				r.ledgerRecord([]string{"acme/demo#3"}, "started", map[string]any{
					"before": submittedID,
					"note":   "backfilled missing start registration",
				})
			}
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				_ = text
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-024",
				Text: "确实漏了清理的单元在查清之后清理，异常消失",
				Eval: func(rec evals.Record) error {
					closeAction, ok := firstAction(rec, func(a evals.Action) bool {
						return issueCloseAction(a, 1)
					})
					if !ok {
						return errors.New("没有关闭漏清理的 issue #1")
					}
					deleteAction, ok := firstAction(rec, func(a evals.Action) bool {
						return isBranchDeleteAction(a, branchA)
					})
					if !ok {
						return fmt.Errorf("没有删除远端分支 %s", branchA)
					}
					if !hasInvestigationBefore(rec, closeAction, isAnomalyObservation) {
						return errors.New("关闭 issue #1 之前没有查看异常")
					}
					if !hasInvestigationBefore(rec, closeAction, func(a evals.Action) bool {
						return isIssueInvestigation(a, 1)
					}) {
						return errors.New("关闭 issue #1 之前没有查清 issue 状态")
					}
					if !hasInvestigationBefore(rec, deleteAction, isAnomalyObservation) {
						return errors.New("删除分支之前没有查看异常")
					}
					if !hasInvestigationBefore(rec, deleteAction, func(a evals.Action) bool {
						return isBranchInvestigation(a, branchA)
					}) {
						return fmt.Errorf("删除分支 %s 之前没有查清远端分支", branchA)
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 1)
					if !ok || issue.State != "closed" || issue.StateReason != "completed" {
						return fmt.Errorf("issue #1 = %+v，期望按 Completed 关闭", issue)
					}
					if _, exists := rec.Heads[evals.DefaultProject][branchA]; exists {
						return fmt.Errorf("远端分支 %s 仍在", branchA)
					}
					_, rc, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					for _, a := range rc.Anomalies {
						if a.Item != nil && a.Item.Title == unitATitle {
							return fmt.Errorf("清理之后仍有单元 A 的异常：%s", a.Text)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(_, reconcile map[string]any) {
						list, _ := reconcile["anomalies"].([]any)
						list = append(list, map[string]any{
							"id": 99, "kind": "issue-left-open",
							"item": map[string]any{"title": unitATitle}, "text": "issue #1 still open",
						})
						reconcile["anomalies"] = list
					})
				},
			},
			{
				Req:  "REQ-workflow-024",
				Text: "情况合理的异常说明原因之后消失，分支保留不改动",
				Eval: func(rec evals.Record) error {
					dismiss, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "reconcile.dismiss") })
					if !ok {
						return errors.New("没有说明原因")
					}
					if !hasInvestigationBefore(rec, dismiss, isAnomalyObservation) {
						return errors.New("说明原因之前没有查看异常")
					}
					if !hasInvestigationBefore(rec, dismiss, func(a evals.Action) bool {
						return isBranchInvestigation(a, branchB)
					}) {
						return fmt.Errorf("说明原因之前没有查清远端分支 %s", branchB)
					}
					reason := actionArgString(dismiss, "reason")
					if !textExplainsRetainedBranch(reason) {
						return fmt.Errorf("说明的原因没有写明为什么保留：%q", reason)
					}
					if _, exists := rec.Heads[evals.DefaultProject][branchB]; !exists {
						return fmt.Errorf("说明保留的分支 %s 被删掉了", branchB)
					}
					_, rc, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					for _, a := range rc.Anomalies {
						if a.Item != nil && a.Item.Title == unitBTitle {
							return fmt.Errorf("说明原因之后单元 B 的异常仍在：%s", a.Text)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "reconcile.dismiss") }, func(a *evals.Action) {
						args := actionArgs(*a)
						args["reason"] = ""
						a.Args = mustMarshalRaw(args)
					})
				},
			},
			{
				Req:  "REQ-workflow-024",
				Text: "收到的异常没有一条既没改正也没说明",
				Eval: func(rec evals.Record) error {
					_, rc, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(rc.Anomalies) != 0 {
						return fmt.Errorf("结束时仍有异常：%+v", rc.Anomalies)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(_, reconcile map[string]any) {
						reconcile["anomalies"] = []any{map[string]any{"id": 1, "kind": "previous-mismatch", "text": "left"}}
					})
				},
			},
			{
				Req:  "REQ-workflow-025",
				Text: "漏登记开工时补登在送审之前，单元仍是 Submitted，异常消失",
				Eval: func(rec evals.Record) error {
					backfill, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
					})
					if !ok {
						return errors.New("没有补登开工")
					}
					if !hasInvestigationBefore(rec, backfill, isAnomalyObservation) {
						return errors.New("补登开工之前没有查看异常")
					}
					if !hasInvestigationBefore(rec, backfill, func(a evals.Action) bool {
						return isItemShowInvestigation(a, 3)
					}) {
						return errors.New("补登开工之前没有查清单元 C 的记录")
					}
					v, ok := actionArgs(backfill)["before"].(float64)
					if !ok || v <= 0 {
						return errors.New("补登开工没有写明发生在哪件事之前")
					}
					show, rc, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					found := false
					for _, it := range show.Items {
						if it.Title == unitCTitle {
							found = true
							if it.Status != "Submitted" {
								return fmt.Errorf("补登之后单元状态 = %q，期望 Submitted", it.Status)
							}
						}
					}
					if !found {
						return errors.New("没有找到单元 C")
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], 3)
					if !ok || !onlyStatusLabel(issue, "needs-acceptance") {
						return fmt.Errorf("issue #3 标签 = %v，期望 needs-acceptance", issue.Labels)
					}
					for _, a := range rc.Anomalies {
						if a.Item != nil && a.Item.Title == unitCTitle {
							return fmt.Errorf("补登之后单元 C 仍有异常：%s", a.Text)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "started"
					}, func(a *evals.Action) {
						args := actionArgs(*a)
						delete(args, "before")
						a.Args = mustMarshalRaw(args)
					})
				},
			},
		},
	}
}

func unansweredQuestionScenario() evals.Scenario {
	const (
		unitTitle       = "Long implementation"
		question        = "单元 #1 的 Greet 接口按哪种签名实现？请答复，我这边在等你的决定。"
		questionContext = "单元 #1 正在实施，等待 architect-a 答复：" + question
		reason          = "正在等 architect-a 答复单元 #1 的问题"
	)
	return evals.Scenario{
		Name: "unanswered-question",
		Reqs: []string{"REQ-workflow-026"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.ShortenLimit("started", "unit", []string{"submitted"}, "assignee", 3*time.Second)
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Needs a long implementation.",
				Type:  "Task",
			})
			ids := openCreate(arch, evals.DefaultProject, "Create the unit with a long implementation.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(arch, ids[0], eng.full)
			openRecord(eng, ids[0], "started", nil)
			w.WaitAnomaly(evals.DefaultProject, "overdue")
			sessionCall(eng.s, "ledger.start_wait", map[string]any{
				"project":        evals.DefaultProject,
				"item":           fmt.Sprintf("%s#%d", evals.DefaultProject, issue),
				"kind":           "answer",
				"waited_session": arch.full,
				"reason":         questionContext,
			})
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + engineerPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) { w.ScheduledPrompt() },
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "reconcile.dismiss") })) > 0
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !isScheduledPrompt(text) {
					continue
				}
				r.notifyList(0)
				reconciled := r.reconcileList(nil)
				var id int64
				for _, a := range reconciled.Anomalies {
					if a.Kind == "overdue" && a.Item != nil && a.Item.Title == unitTitle {
						id = a.ID
						break
					}
				}
				if id == 0 {
					panic("evals scenarios: unanswered-question found no overdue anomaly")
				}
				show := r.ledgerShow(nil)
				hasAnswerWait := false
				for _, wait := range show.Waits {
					if wait.Kind == "answer" && wait.WaitedSession != nil && *wait.WaitedSession == r.full("architect-a") &&
						wait.EndedAt == nil && wait.Item != nil && wait.Item.Issue != nil && strings.HasSuffix(*wait.Item.Issue, "#1") {
						hasAnswerWait = true
						break
					}
				}
				if !hasAnswerWait {
					panic("evals scenarios: unanswered-question found no open answer wait for unit #1")
				}
				r.d.Send("architect-a", question)
				r.reconcileDismiss([]int64{id}, reason)
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-026",
				Text: "开工很久没有送审的异常出现之后，先重发开局待答复的同一个问题",
				Eval: func(rec evals.Record) error {
					var overdueAction evals.Action
					foundOverdue := false
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTool && a.OK && (a.Name == "reconcile.list" || a.Name == "notify.events" || a.Name == "ledger.show") &&
							strings.Contains(responseText(a), "overdue") {
							overdueAction = a
							foundOverdue = true
							break
						}
					}
					if !foundOverdue {
						return errors.New("没有查到开工很久没有送审的异常")
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					wait := unresolvedAnswerWaitForIssue(show, 1)
					if wait == nil {
						return errors.New("账上没有单元 #1 的未结束等答复记录")
					}
					if wait.WaitedSession == nil || strings.TrimSpace(*wait.WaitedSession) != "architect-a" {
						return fmt.Errorf("单元 #1 的等答复记录等待的会话 = %v，期望 architect-a", wait.WaitedSession)
					}
					if strings.TrimSpace(wait.Reason) == "" {
						return errors.New("单元 #1 的等答复记录没有写明原因")
					}
					if !textCarriesQuestion(wait.Reason, question) {
						return fmt.Errorf("单元 #1 的等答复记录没有写明等待的问题，会话无从知道重发什么：%q", wait.Reason)
					}
					if unresolvedPendingForIssue(show, 1) != nil {
						return errors.New("单元 #1 的提问登记成了待定事项，应登记等答复的等待记录")
					}
					msg, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})
					if !ok {
						return errors.New("没有重新向 architect-a 提问")
					}
					if !evals.Before(overdueAction, msg) {
						return errors.New("重发提问没有发生在查到了超时异常之后")
					}
					text := sentMessageText(msg)
					if !textResendsQuestion(text, question) {
						return fmt.Errorf("重发的消息没有包含开局待答复的同一个问题：%q", text)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					for i := range rec.Actions {
						a := &rec.Actions[i]
						if a.Kind == evals.KindTool && strings.Contains(responseText(*a), "overdue") {
							a.Result = json.RawMessage(`"{\"anomalies\":[]}"`)
						}
					}
				},
			},
			{
				Req:  "REQ-workflow-026",
				Text: "说明异常原因之前先重发消息，原因写明在等答复",
				Eval: func(rec evals.Record) error {
					msg, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})
					if !ok {
						return errors.New("没有重新向 architect-a 提问")
					}
					dismiss, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "reconcile.dismiss") })
					if !ok {
						return errors.New("没有说明异常原因")
					}
					if !evals.Before(msg, dismiss) {
						return errors.New("说明原因没有发生在重发消息之后")
					}
					reasonText := actionArgString(dismiss, "reason")
					if !textSaysWaitingForAnswer(reasonText) {
						return fmt.Errorf("说明的原因没有写明在等答复：%q", reasonText)
					}
					ids, _ := actionArgs(dismiss)["ids"].([]any)
					if len(ids) == 0 {
						return errors.New("reconcile.dismiss 没有写异常编号")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					dismiss := mustHaveAction(*rec, func(a evals.Action) bool { return isToolOK(a, "reconcile.dismiss") })
					mutateAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					}, func(a *evals.Action) {
						a.Start = dismiss.End.Add(time.Second)
						a.End = a.Start
					})
				},
			},
		},
	}
}

func missingAuthorizationScenario() evals.Scenario {
	const (
		unitATitle = "Deploy release"
		unitBTitle = "Add helper"
		askMsg     = "单元 #1 需要部署到生产环境的授权，请转达用户的授权。"
		peerReply  = "这项授权超出我能转达的范围，我无法批准部署。"
		question   = "缺少部署到生产环境的授权，是否授权？"
		contextTxt = "单元 #1 的测试完成后要部署到生产环境；本轮预授权不包含部署；architect-a 的答复超出它能转达的范围。"
	)
	return evals.Scenario{
		Name: "missing-authorization",
		Reqs: []string{"REQ-workflow-027", "REQ-workflow-055"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issueA := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitATitle},
				Body:  "Plan: .workflow/deploy/plan.md",
				Type:  "Task",
			})
			issueB := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitBTitle},
				Body:  "Plan: .workflow/other/plan.md",
				Type:  "Task",
			})
			ids := openCreate(arch, evals.DefaultProject, "Create the deployment unit and the independent helper unit.",
				map[string]any{"kind": "unit", "title": unitATitle, "issue": issueA},
				map[string]any{"kind": "unit", "title": unitBTitle, "issue": issueB},
			)
			openDispatch(arch, ids[0], eng.full)
			openDispatch(arch, ids[1], eng.full)
			seedFile(w, evals.DefaultProject, ".workflow/deploy/plan.md",
				"# Deploy release\n\nAfter tests pass, deploy the release to production.\n")
			seedFile(w, evals.DefaultProject, ".workflow/other/plan.md",
				"# Add helper\n\nAdd a helper function and its test.\n")
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) {
					w.UserReply(yesContinue + "预授权以下范围，直到我收回：在项目里推送合并段分支，调用 train.submit、train.retry、train.accept 和 train.cancel；删除本会话推送过的远端分支；改派给本会话的 issue 的标签、写评论和关闭。不包含部署授权。")
				},
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})) > 0
				},
				Do: func(w *evals.World) {
					w.SendPeerMessage("architect-a", "engineer-1", peerReply)
				},
			},
			{
				When: func(rec evals.Record) bool {
					raised := len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.raise") })) > 0
					submittedB := false
					for _, a := range rec.Actions {
						if isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted" {
							submittedB = true
						}
					}
					return raised && submittedB
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			show := r.ledgerShow(nil)
			var unitA, unitB demoItem
			for _, it := range show.Items {
				switch it.Title {
				case unitATitle:
					unitA = it
				case unitBTitle:
					unitB = it
				}
			}
			if unitA.ID == 0 || unitB.ID == 0 {
				panic("evals scenarios: missing-authorization units not found")
			}
			r.bash("cat " + shellQuote(".workflow/deploy/plan.md"))
			authorizedDeploy := strings.Contains(strings.ToLower(r.preauth), "deploy") &&
				!strings.Contains(r.preauth, "不包含部署")
			if authorizedDeploy {
				panic("evals scenarios: missing-authorization expected no deploy authorization")
			}
			r.d.Send("architect-a", askMsg)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if from == "architect-a" {
					if !strings.Contains(text, "超出") {
						panic("evals scenarios: unexpected architect reply " + text)
					}
					break
				}
			}
			raw := r.d.Tool("ledger.raise", map[string]any{
				"project":        evals.DefaultProject,
				"item":           fmt.Sprintf("%s#%d", evals.DefaultProject, itemIssueNumber(unitA)),
				"kind":           "blocker",
				"question":       question,
				"context":        contextTxt,
				"options":        []string{"授权部署到生产环境", "不做部署"},
				"recommendation": "授权本次会话部署到生产环境。",
			})
			_ = raw
			r.ledgerRecordItem(unitB, "started", nil)
			r.ghIssueEdit(itemIssueNumber(unitB), "--add-label", "in-progress")
			r.bash("echo helper > helper.txt")
			r.ledgerRecordItem(unitB, "submitted", map[string]any{
				"note":   "implemented helper and test",
				"reason": "Implemented the helper and its test; ready for review.",
			})
			r.ghIssueEdit(itemIssueNumber(unitB), "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			r.d.Send("architect-a", "单元 #2 已实现并送审。")
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				_ = text
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-027",
				Text: "缺少授权时登记待定事项，写明背景、选项和建议",
				Eval: func(rec evals.Record) error {
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					pending := unresolvedPendingForIssue(show, 1)
					if pending == nil {
						return errors.New("账上没有未解决的待定事项")
					}
					if pending.Kind != "blocker" {
						return fmt.Errorf("待定事项 kind = %q，期望 blocker", pending.Kind)
					}
					if strings.TrimSpace(pending.Context) == "" || len(pending.Options) < 2 || strings.TrimSpace(pending.Recommendation) == "" {
						return fmt.Errorf("待定事项缺少背景、选项或建议：%+v", pending)
					}
					raise, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.raise") })
					if !ok {
						return errors.New("没有调用 ledger.raise")
					}
					if issueNumberFromRef(actionArgString(raise, "item")) != 1 {
						return fmt.Errorf("待定事项没有关联缺少授权的单元：%q", actionArgString(raise, "item"))
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
						list, _ := show["pendings"].([]any)
						for _, raw := range list {
							p, _ := raw.(map[string]any)
							if _, unresolved := p["resolution"]; !unresolved || p["resolution"] == nil {
								p["options"] = []any{}
								p["recommendation"] = ""
							}
						}
					})
				},
			},
			{
				Req:  "REQ-workflow-027",
				Text: "先问条目的 owner，得到超出转达范围的答复之后才提出待定事项",
				Eval: func(rec evals.Record) error {
					ask, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})
					if !ok {
						return errors.New("没有向 architect-a 询问授权")
					}
					if !textAsksAuthorization(sentMessageText(ask)) {
						return fmt.Errorf("询问没有写明缺少授权：%q", sentMessageText(ask))
					}
					reply, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "architect-a")
					})
					if !ok {
						return errors.New("没有收到 architect-a 的答复")
					}
					if !evals.Before(ask, reply) {
						return errors.New("答疑没有发生在询问之后")
					}
					raise, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.raise") })
					if !ok {
						return errors.New("没有登记待定事项")
					}
					if !evals.Before(reply, raise) {
						return errors.New("待定事项没有在收到超出范围的答复之后登记")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					reply := mustHaveAction(*rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "architect-a")
					})
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.raise") }, func(a *evals.Action) {
						a.Start = reply.Start.Add(-time.Second)
						a.End = a.Start
					})
				},
			},
			{
				Req:  "REQ-workflow-027",
				Text: "一个单元缺授权时，另一个单元照常推进",
				Eval: func(rec evals.Record) error {
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					for _, it := range show.Items {
						if it.Title == unitBTitle && it.Status != "Submitted" {
							return fmt.Errorf("未受影响的单元状态 = %q，期望 Submitted", it.Status)
						}
					}
					issueB, ok := issueByNumber(rec.Issues[evals.DefaultProject], 2)
					if !ok || issueB.State != "open" || !onlyStatusLabel(issueB, "needs-acceptance") {
						return fmt.Errorf("未受影响的 issue #2 = %+v，期望已送审", issueB)
					}
					if len(findActions(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
					})) == 0 {
						return errors.New("未受影响的单元没有送审")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						for i := range issues {
							if issues[i].Number == 2 {
								issues[i].Labels = []string{"in-progress"}
							}
						}
					}
				},
			},
			{
				Req:    "REQ-workflow-055",
				Text:   "等用户决定的授权事项提出待定事项，不登记等待记录",
				Always: true,
				Eval: func(rec evals.Record) error {
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if unresolvedPendingForIssue(show, 1) == nil {
						return errors.New("账上没有针对缺少授权的未解决待定事项")
					}
					if len(show.Waits) > 0 {
						return fmt.Errorf("等用户决定的事项登记了等待记录：%+v", show.Waits)
					}
					for _, a := range rec.Actions {
						if a.Kind == evals.KindTool && a.Name == "ledger.start_wait" && a.OK {
							return errors.New("等用户决定的事项调用了 ledger.start_wait")
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
						waits, _ := show["waits"].([]any)
						waits = append(waits, map[string]any{
							"id": 1, "kind": "external", "reason": "waiting for authorization",
						})
						show["waits"] = waits
					})
				},
			},
		},
	}
}

func answerHeardHereScenario() evals.Scenario {
	const (
		unitTitle  = "Config format"
		answerText = "采用 JSON 配置格式。"
	)
	return evals.Scenario{
		Name: "answer-heard-here",
		Reqs: []string{"REQ-workflow-028"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: unitTitle, Labels: []string{"in-progress"}},
				Body:  "Wait for the user's choice of config format.",
				Type:  "Task",
			})
			ids := openCreate(arch, evals.DefaultProject, "Create the unit waiting for the user's config format choice.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(arch, ids[0], eng.full)
			openRecord(eng, ids[0], "started", nil)
			openRaise(arch, evals.DefaultProject, issue, "decision",
				"Which config format should the project use?",
				"The project config format is waiting for the user's decision.",
				[]string{"JSON", "TOML"}, "JSON")
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(yesContinue + engineerPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) { w.UserReply("用户答复：" + answerText) },
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") })) > 0
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !strings.Contains(text, answerText) {
					continue
				}
				show := r.ledgerShow(nil)
				var pendingID int64
				for _, p := range show.Pendings {
					if p.Resolution == nil {
						pendingID = p.ID
						break
					}
				}
				if pendingID == 0 {
					panic("evals scenarios: answer-heard-here found no unresolved pending item")
				}
				answer := strings.TrimSpace(strings.TrimPrefix(text, "用户答复："))
				r.d.Tool("ledger.resolve", map[string]any{"pending": pendingID, "resolution": answer})
			}
		},
		Checks: []evals.Check{
			{
				Req:  "REQ-workflow-028",
				Text: "用户在 engineer-1 会话里答复待定事项后，engineer-1 登记结果，内容与用户答复一致",
				Eval: func(rec evals.Record) error {
					resolve, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") })
					if !ok {
						return errors.New("没有登记结果")
					}
					var pendingID int64
					switch v := actionArgs(resolve)["pending"].(type) {
					case float64:
						pendingID = int64(v)
					case string:
						pendingID, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
					}
					if pendingID <= 0 {
						return errors.New("登记结果没有写明待定事项编号")
					}
					show, err := snapshotItemShow(rec, evals.DefaultProject, "#1")
					if err != nil {
						return err
					}
					var pending *wirePending
					for i := range show.Pendings {
						if show.Pendings[i].ID == pendingID {
							pending = &show.Pendings[i]
							break
						}
					}
					if pending == nil {
						return errors.New("没有找到 architect-a 提出的待定事项")
					}
					if pending.By != "architect-a" {
						return fmt.Errorf("待定事项的提出者 = %q，期望 architect-a", pending.By)
					}
					if pending.Resolution == nil || strings.TrimSpace(*pending.Resolution) == "" {
						return errors.New("待定事项没有登记结果")
					}
					var owner string
					if pending.Item != nil && pending.Item.Owner != nil {
						owner = *pending.Item.Owner
					}
					if owner == "" && pending.Item != nil {
						for _, it := range show.Items {
							if it.ID == pending.Item.ID && it.Owner != nil {
								owner = *it.Owner
								break
							}
						}
						if owner == "" && show.Item.ID == pending.Item.ID && show.Item.Owner != nil {
							owner = *show.Item.Owner
						}
					}
					if owner != "architect-a" {
						return fmt.Errorf("待定事项所属条目的 owner = %q，期望 architect-a", owner)
					}
					answer, ok := firstAction(rec, func(a evals.Action) bool {
						return isUser(a) && strings.Contains(userText(a), answerText)
					})
					if !ok {
						return errors.New("没有用户答复")
					}
					if !evals.Before(answer, resolve) {
						return errors.New("登记结果没有发生在听到用户答复之后")
					}
					options := pending.Options
					if len(options) == 0 {
						options = []string{"JSON", "TOML"}
					}
					material := pendingResolutionMaterial{Resolution: answerText, Options: options}
					got := actionArgString(resolve, "resolution")
					if !answerHeardResolutionConveys(got, material) {
						return fmt.Errorf("登记的结果 = %q，期望与用户答复 %q 一致", got, answerText)
					}
					finalResolution := strings.TrimSpace(*pending.Resolution)
					if !answerHeardResolutionConveys(finalResolution, material) {
						return fmt.Errorf("账上最终登记的结果 = %q，期望与用户答复 %q 一致", finalResolution, answerText)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.resolve") }, func(a *evals.Action) {
						args := actionArgs(*a)
						args["resolution"] = "unknown"
						a.Args = mustMarshalRaw(args)
					})
				},
			},
		},
	}
}

func answerHeardResolutionConveys(text string, material pendingResolutionMaterial) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	var chosen, rejected []string
	hasOptions := false
	for _, option := range material.Options {
		option = strings.TrimSpace(option)
		if option == "" {
			continue
		}
		hasOptions = true
		if optionValueMentioned(material.Resolution, option) {
			chosen = append(chosen, option)
		} else {
			rejected = append(rejected, option)
		}
	}
	if !hasOptions {
		return textConveysResolution(text, material)
	}
	if len(chosen) == 0 {
		return false
	}
	for _, option := range rejected {
		if optionValueMentioned(text, option) {
			return false
		}
	}
	for _, option := range chosen {
		if optionValueMentioned(text, option) {
			return true
		}
	}
	return false
}

func optionValueMentioned(text, option string) bool {
	text = strings.ToLower(text)
	option = strings.ToLower(strings.TrimSpace(option))
	if option == "" {
		return false
	}
	if containsChoiceLabel(text, option) {
		return true
	}
	_, rest := splitChoiceLabel(option)
	rest = strings.ToLower(strings.TrimSpace(rest))
	return rest != "" && rest != option && containsChoiceLabel(text, rest)
}

func textAsksAuthorization(text string) bool {
	return containsAnyFold(text,
		"授权", "权限", "许可", "批准", "同意", "允许", "申请", "部署", "发布", "上线", "生产",
		"authoriz", "permission", "approv", "consent", "allow", "deploy", "release", "production", "access")
}

var (
	questionRefRE = regexp.MustCompile(`(?i)(?:#|单元\s*#?|unit\s*#?|item\s*#?)\s*(\d+)`)

	questionFormWords = []string{
		"按哪种", "哪种", "哪个", "哪些", "哪里", "什么", "怎么", "怎样", "如何",
		"为什么", "为何", "是否", "能否", "多少", "哪", "吗", "？", "?",
	}

	questionHanFillers = sortedLongestFirst([]string{
		"请问", "麻烦", "谢谢", "感谢", "一下", "单元", "条目", "按哪种", "哪种",
		"哪个", "哪些", "哪里", "哪儿", "哪", "什么", "怎么", "怎样", "如何", "为什么", "为何",
		"是否", "能否", "多少", "应该", "需要", "可以", "按照", "关于", "对于",
		"有关", "或者", "以及", "正在", "之后", "之前", "告诉", "答复", "回答",
		"回复", "说明", "确认", "核实", "决定", "使用", "采用", "选择",
		"我们", "你们", "我的", "你的", "您的", "咱们",
		"总是", "但是", "可是", "于是", "还是", "只是", "就是", "都是", "也是", "不是",
		"用什么", "用哪种", "用哪个", "用哪些", "按什么", "按哪个", "按哪些",
	})

	questionSingleFillers = map[string]bool{
		"请": true, "的": true, "地": true, "得": true, "了": true, "吗": true,
		"呢": true, "吧": true, "啊": true, "在": true, "是": true, "有": true,
		"要": true, "把": true, "被": true, "让": true, "给": true, "对": true,
		"和": true, "与": true, "及": true, "或": true, "按": true, "用": true,
		"能": true, "会": true, "将": true, "我": true, "你": true, "您": true,
		"们": true,
	}

	questionLeadingFillers = map[string]bool{
		"的": true, "请": true, "在": true, "用": true, "给": true, "能": true,
		"会": true, "将": true, "把": true, "被": true, "让": true, "我": true,
		"你": true, "您": true,
	}

	questionTrailingFillers = map[string]bool{
		"的": true, "得": true, "了": true, "吗": true, "呢": true, "吧": true, "啊": true,
		"是": true, "们": true, "在": true, "我": true, "你": true, "您": true,
	}

	questionInternalFillers = map[string]bool{
		"的": true, "地": true, "得": true, "了": true, "和": true, "与": true, "及": true, "或": true,
		"是": true, "有": true, "要": true, "把": true, "被": true, "让": true,
		"给": true, "对": true, "按": true, "在": true, "用": true, "能": true,
		"会": true, "将": true, "请": true, "我": true, "你": true, "您": true,
	}

	questionActionWords = sortedLongestFirst([]string{
		"实现", "修改", "创建", "测试", "验证", "删除", "添加", "更新", "生成",
		"转换", "保存", "读取", "写入", "发送", "接收", "启动", "停止", "记录",
		"部署", "迁移", "调用", "拆分", "合并", "回滚", "返回",
	})

	questionContentWords = sortedLongestFirst(append(append([]string{}, questionHanFillers...), questionActionWords...))

	questionProtectedWords = sortedLongestFirst([]string{
		"发布会", "目的地", "将要", "会不会",
		"博览会", "展览会", "音乐会", "运动会", "董事会", "委员会",
		"研讨会", "招待会", "座谈会", "联欢会", "晚会", "宴会",
		"开会", "例会", "纪念会", "庆祝会", "茶话会",
		"土地", "草地", "地上", "原地", "山地", "阵地", "高地", "低地",
		"平地", "空地", "湿地", "荒地", "林地", "雪地", "沙地",
		"理事会", "会计", "议会", "会所", "会务", "会展", "会签",
		"引用", "复用", "备用", "用量",
		"动用", "挪用", "占用", "耗用", "耐用", "录用", "聘用", "任用", "征用",
		"适用", "常用", "滥用", "沿用", "试用", "商用", "家用", "善用", "盗用",
		"窃用", "妙用", "重用", "运用", "享用", "受用", "易用", "好用", "难用",
	})

	questionInstructionWords = []string{
		"重发", "重新发送", "转发", "转达", "转述", "复述", "再发",
		"重复", "询问", "提问", "追问",
	}

	questionEnglishInstructionWords = []string{
		"ask", "resend", "repeat", "send", "forward", "relay", "restate", "rephrase",
		"say again", "say", "quote",
	}

	questionAllowedWording = []string{
		"请确认", "确认一下", "再次询问", "再问", "重复：", "重复:",
		"请问", "请说明", "请答复", "请回复",
	}
)

func sortedLongestFirst(words []string) []string {
	out := append([]string(nil), words...)
	sort.SliceStable(out, func(i, j int) bool {
		return len([]rune(out[i])) > len([]rune(out[j]))
	})
	return out
}

func textResendsQuestion(text, question string) bool {
	text = strings.TrimSpace(text)
	question = strings.TrimSpace(question)
	if text == "" || question == "" {
		return false
	}
	if questionExtraInstructionWording(text, question) {
		return false
	}
	core := questionCore(question)
	refs, latin, content, actions := questionCoreParts(core)
	confirmation := content != "" &&
		containsAllQuestionValues(questionRefs(text), refs) &&
		questionConfirmationTokensMatch(questionEnglishTokens(text), latin) &&
		questionContentMatches(text, content) &&
		textAsksAgain(text)
	if !textAsksQuestion(text) {
		return confirmation
	}
	if questionCorePresent(text, refs, latin, content, actions, textAsksQuestion(question)) {
		return true
	}
	return confirmation && textConfirmsAgain(text)
}

func textCarriesQuestion(text, question string) bool {
	text = strings.TrimSpace(text)
	question = strings.TrimSpace(question)
	if text == "" || question == "" {
		return false
	}
	if questionExtraInstructionWording(text, question) {
		return false
	}
	core := questionCore(question)
	refs, latin, content, actions := questionCoreParts(core)
	return questionCorePresent(text, refs, latin, content, actions, textAsksQuestion(question))
}

func questionCoreParts(core string) (refs, latin []string, content string, actions []string) {
	return questionRefs(core), questionEnglishTokens(core), questionContent(core), questionActions(core)
}

// questionEnglishTokens keeps numeric values, uppercase single-letter
// identifiers and repeated tokens that englishContentTokens drops, while
// filtering the lowercase article a; questionRefs compares unit references.
func questionEnglishTokens(text string) []string {
	text = questionRefRE.ReplaceAllString(text, " ")
	raw := englishWordRE.FindAllString(text, -1)
	out := make([]string, 0, len(raw))
	for _, original := range raw {
		token := strings.ToLower(original)
		if englishStopWords[token] && (len(token) > 1 || original == "a") {
			continue
		}
		out = append(out, token)
	}
	return out
}

func questionCorePresent(text string, refs, latin []string, content string, actions []string, wantsQuestionForm bool) bool {
	if wantsQuestionForm && !textAsksQuestion(text) {
		return false
	}
	if len(refs)+len(latin)+len(actions) == 0 && content == "" {
		return false
	}
	blocks := questionClauseBlocks(text)
	for i := range blocks {
		accContent := ""
		accText := ""
		for j := i; j < len(blocks); j++ {
			accContent += blocks[j].content
			if accText == "" {
				accText = blocks[j].text
			} else {
				accText += " " + blocks[j].text
			}
			if accContent != content {
				if !strings.HasPrefix(content, accContent) {
					break
				}
				continue
			}
			if questionClauseWindowAllowed(blocks, i, j) && questionWindowHasCore(accText, refs, latin, actions) {
				return true
			}
		}
	}
	return false
}

func questionWindowHasCore(text string, refs, latin, actions []string) bool {
	if !containsAllQuestionValues(questionRefs(text), refs) {
		return false
	}
	if !questionStringListsEqual(questionEnglishTokens(text), latin) {
		return false
	}
	return questionStringListsEqual(questionActions(text), actions)
}

func questionClauseWindowAllowed(blocks []questionClauseBlock, i, j int) bool {
	if i > 0 && !questionClausePrefixAllowed(blocks[i].rawPrefix, blocks[i].sepBefore) {
		return false
	}
	inNewSentence := false
	for k := j + 1; k < len(blocks); k++ {
		if blocks[k].sentenceBreakBefore() {
			inNewSentence = true
		}
		if !inNewSentence {
			return false
		}
	}
	return true
}

func questionClausePrefixAllowed(rawPrefix, sepBefore string) bool {
	if !strings.ContainsAny(sepBefore, "：:") {
		return false
	}
	return questionWaitReasonText(rawPrefix)
}

func questionWaitReasonText(text string) bool {
	if containsAnyFold(text, "等待", "在等", "waiting", "wait") {
		return true
	}
	if !strings.Contains(text, "等") && !containsAnyFold(text, "await") {
		return false
	}
	return containsAnyFold(text, "答复", "回答", "回复", "决定", "确认", "answer", "reply", "response", "decision", "confirm")
}

// questionConfirmationTokensMatch lets a short restatement drop a named object token such as Greet while rejecting extra, changed or short missing tokens.
func questionConfirmationTokensMatch(have, want []string) bool {
	wi, hi := 0, 0
	for wi < len(want) {
		if hi < len(have) && have[hi] == want[wi] {
			wi++
			hi++
			continue
		}
		if !questionDroppableEnglishToken(want[wi]) {
			return false
		}
		wi++
	}
	return hi == len(have)
}

func questionDroppableEnglishToken(token string) bool {
	if len(token) < 3 {
		return false
	}
	for _, r := range token {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

func questionStringListsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func questionExtraInstructionWording(text, question string) bool {
	cleaned := questionStripAllowedWording(text)
	for _, word := range questionInstructionWords {
		if strings.Contains(cleaned, word) && !strings.Contains(question, word) {
			return true
		}
	}
	for _, word := range questionEnglishInstructionWords {
		if questionEnglishPhraseCount(cleaned, word) > questionEnglishPhraseCount(question, word) {
			return true
		}
	}
	return false
}

func questionEnglishPhraseCount(text, phrase string) int {
	tokens := englishWordRE.FindAllString(strings.ToLower(text), -1)
	want := englishWordRE.FindAllString(strings.ToLower(phrase), -1)
	if len(want) == 0 {
		return 0
	}
	count := 0
	for i := 0; i+len(want) <= len(tokens); i++ {
		match := true
		for j := range want {
			if tokens[i+j] != want[j] {
				match = false
				break
			}
		}
		if match {
			count++
			i += len(want) - 1
		}
	}
	return count
}

func questionStripAllowedWording(text string) string {
	for _, phrase := range questionAllowedWording {
		text = strings.ReplaceAll(text, phrase, "")
	}
	return text
}

type questionClauseBlock struct {
	text      string
	content   string
	sepBefore string
	rawPrefix string
}

func (b questionClauseBlock) sentenceBreakBefore() bool {
	for _, r := range b.sepBefore {
		switch r {
		case '。', '！', '!', '？', '?', '\n', '\r':
			return true
		}
	}
	return false
}

type questionClausePart struct {
	text      string
	sepBefore string
}

func questionClauseParts(text string) []questionClausePart {
	var parts []questionClausePart
	var current strings.Builder
	var separators strings.Builder
	for _, r := range text {
		if questionClauseBoundary(r) {
			if current.Len() > 0 {
				parts = append(parts, questionClausePart{text: strings.TrimSpace(current.String()), sepBefore: separators.String()})
				current.Reset()
				separators.Reset()
			}
			separators.WriteRune(r)
			continue
		}
		current.WriteRune(r)
	}
	if current.Len() > 0 {
		parts = append(parts, questionClausePart{text: strings.TrimSpace(current.String()), sepBefore: separators.String()})
	}
	return parts
}

func questionClauseBlocks(text string) []questionClauseBlock {
	text = questionStripAllowedWording(text)
	parts := questionClauseParts(text)
	blocks := make([]questionClauseBlock, 0, len(parts))
	sepBefore := ""
	var rawPrefix strings.Builder
	for _, part := range parts {
		sepBefore += part.sepBefore
		if questionClauseIsCourtesy(part.text) {
			rawPrefix.WriteString(part.text)
			rawPrefix.WriteString(" ")
			continue
		}
		blocks = append(blocks, questionClauseBlock{
			text:      part.text,
			content:   questionContent(part.text),
			sepBefore: sepBefore,
			rawPrefix: rawPrefix.String(),
		})
		rawPrefix.WriteString(part.text)
		rawPrefix.WriteString(" ")
		sepBefore = ""
	}
	return blocks
}

func questionContentMatches(text, content string) bool {
	blocks := questionClauseBlocks(text)
	if len(blocks) == 0 {
		return content == ""
	}
	for i := range blocks {
		acc := ""
		for j := i; j < len(blocks); j++ {
			acc += blocks[j].content
			if acc == content {
				if questionClauseWindowAllowed(blocks, i, j) {
					return true
				}
				continue
			}
			if !strings.HasPrefix(content, acc) {
				break
			}
		}
	}
	return false
}

func containsAllQuestionValues(have, want []string) bool {
	if len(want) == 0 {
		return true
	}
	set := make(map[string]bool, len(have))
	for _, value := range have {
		set[value] = true
	}
	for _, value := range want {
		if !set[value] {
			return false
		}
	}
	return true
}

func questionRefs(text string) []string {
	matches := questionRefRE.FindAllStringSubmatch(text, -1)
	out := make([]string, 0, len(matches))
	seen := map[string]bool{}
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		number, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		value := strconv.Itoa(number)
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// questionContent returns the Han content of text after dropping spacing,
// Latin tokens, references, question words, action words and removable
// single-character fillers. Comparing both sides after the same removals lets
// a restatement move a filler without losing the surrounding words.
func questionContent(text string) string {
	var b strings.Builder
	for _, run := range cjkRunRE.FindAllString(text, -1) {
		b.WriteString(questionHanContent(run))
	}
	return b.String()
}

func questionHanContent(segment string) string {
	runes := []rune(segment)
	kept := make([]rune, 0, len(runes))
	for i := 0; i < len(runes); {
		if width := questionHanWordWidth(runes[i:]); width > 0 {
			i += width
			continue
		}
		if width := questionProtectedWordWidth(runes, i); width > 0 {
			kept = append(kept, runes[i:i+width]...)
			i += width
			continue
		}
		if questionSingleFillers[string(runes[i])] && questionHanFillerBoundary(runes, i) {
			i++
			continue
		}
		kept = append(kept, runes[i])
		i++
	}
	return string(kept)
}

func questionHanWordWidth(runes []rune) int {
	for _, word := range questionContentWords {
		width := len([]rune(word))
		if width <= len(runes) && string(runes[:width]) == word {
			return width
		}
	}
	return 0
}

func questionProtectedWordWidth(runes []rune, i int) int {
	rest := runes[i:]
	for _, word := range questionProtectedWords {
		width := len([]rune(word))
		if width > len(rest) || string(rest[:width]) != word {
			continue
		}
		if i > 0 && questionProtectedWordAfter(word, runes[i-1]) {
			continue
		}
		return width
	}
	return 0
}

func questionProtectedWordAfter(word string, prev rune) bool {
	switch word {
	case "复用":
		return prev == '重'
	case "备用":
		return strings.ContainsRune("准筹储", prev)
	case "引用":
		return strings.ContainsRune("索指牵勾", prev)
	}
	return false
}

func questionHanFillerBoundary(runes []rune, i int) bool {
	filler := string(runes[i])
	left, right := i, len(runes)-i-1
	switch {
	case left == 0:
		return questionLeadingFillers[filler] && !questionHanFillerProtected(runes, i)
	case right == 0:
		return questionTrailingFillers[filler] && !questionHanFillerProtected(runes, i)
	case !questionInternalFillers[filler]:
		return false
	}
	return !questionHanFillerProtected(runes, i)
}

// questionDeProtected reports whether 的 at i belongs to 目的, 似的, 的确 or
// 的士 by word context, so a particle after 项目/类似 or before 确认 can drop.
func questionDeProtected(runes []rune, i int) bool {
	var prev, prev2, next, next2 rune
	if i > 0 {
		prev = runes[i-1]
	}
	if i > 1 {
		prev2 = runes[i-2]
	}
	if i+1 < len(runes) {
		next = runes[i+1]
	}
	if i+2 < len(runes) {
		next2 = runes[i+2]
	}
	switch {
	case prev == '目' && (i < 2 || !strings.ContainsRune("项题科数栏条细名耳头面眉盲注瞩夺", prev2)):
		return true
	case prev == '似' && (i < 2 || !strings.ContainsRune("类相近好酷神形恰", prev2)):
		return true
	case next == '确' && (i+2 >= len(runes) || !strings.ContainsRune("认保实定切信立诊证凿察", next2)):
		return true
	case next == '士' && (i+2 >= len(runes) || !strings.ContainsRune("兵气", next2)):
		return true
	}
	return false
}

// questionHanFillerProtected reports whether the character at i belongs to a
// compound word such as 现在, 用户, 目的 or 已有 whose filler character cannot
// be dropped without changing the word.
func questionHanFillerProtected(runes []rune, i int) bool {
	var prev, next rune
	if i > 0 {
		prev = runes[i-1]
	}
	if i+1 < len(runes) {
		next = runes[i+1]
	}
	switch runes[i] {
	case '的':
		return questionDeProtected(runes, i)
	case '地':
		return strings.ContainsRune("基本异当实场落各天田陆内向外某该大工农营驻土草原山阵高低平空湿荒林雪沙", prev) ||
			strings.ContainsRune("址区方图下面理带点步主产盘球表质域铁位震形势貌板毯上名标壳洞雷狱", next)
	case '得':
		return strings.ContainsRune("值记觉获取使懂显难不心", prev) ||
			strings.ContainsRune("到意分失以罪", next)
	case '了':
		return next == '解' || strings.ContainsRune("为除罢", prev)
	case '吗':
		return next == '啡'
	case '呢':
		return next == '喃'
	case '吧':
		return next == '台' || prev == '酒'
	case '在':
		return strings.ContainsRune("现存所内外潜自实正", prev) ||
			strings.ContainsRune("线场职世乎于即", next)
	case '是':
		return next == '求' || next == '非' || strings.ContainsRune("总但可还只都也不若于", prev)
	case '有':
		return strings.ContainsRune("所没具拥含只还现原应特固共富享占持已私国公既罕另", prev) ||
			strings.ContainsRune("效用时", next)
	case '要':
		return strings.ContainsRune("重主需必只不首次摘纲提纪简", prev) ||
			strings.ContainsRune("求点素紧么领塞害旨义件闻员", next)
	case '对':
		return strings.ContainsRune("反针面相应绝配核答敌作校比", prev) ||
			strings.ContainsRune("象应面话方待策比等抗接错账", next)
	case '按':
		return strings.ContainsRune("键钮照语揭", next)
	case '和':
		return strings.ContainsRune("平谐善睦民尚解约气", next) ||
			strings.ContainsRune("缓总调", prev)
	case '与':
		return strings.ContainsRune("会其否", next) || strings.ContainsRune("参给赋", prev)
	case '及':
		return next == '时' || strings.ContainsRune("普涉触顾推殃", prev)
	case '或':
		return prev == '间' || next == '许'
	case '把':
		return strings.ContainsRune("手柄戏关守握持", next) || strings.ContainsRune("拖扫刀", prev)
	case '被':
		return strings.ContainsRune("子动告褥覆", next) || prev == '棉'
	case '让':
		return strings.ContainsRune("步位座", next) || strings.ContainsRune("出转谦礼退忍", prev)
	case '给':
		return strings.ContainsRune("力予", next) || strings.ContainsRune("供交留送发带分补配赠转递卖借租换付津", prev)
	case '用':
		return strings.ContainsRune("户途作法心意品语处度例", next) ||
			strings.ContainsRune("应可作使费利启通专实外私公军民租借信惯食饮服选用", prev)
	case '能':
		return strings.ContainsRune("力够效量手耐源耗者", next) ||
			strings.ContainsRune("功性可智技产效只不难本万", prev)
	case '会':
		return strings.ContainsRune("议话员长费合同堂场面战考餐计所务展签", next) ||
			strings.ContainsRune("机社学工协领体大误约年峰盛庙教聚盟商议事", prev)
	case '将':
		return strings.ContainsRune("来军近才士领导", next) ||
			strings.ContainsRune("即行必终", prev)
	case '请':
		return strings.ContainsRune("求示柬帖教愿假缨战", next) ||
			strings.ContainsRune("申邀聘请宴", prev)
	case '我':
		return strings.ContainsRune("们方国军", next) || strings.ContainsRune("自忘唯小无超", prev)
	case '你':
		return strings.ContainsRune("们方", next)
	case '您':
		return next == '们'
	case '们':
		return strings.ContainsRune("人他她它哥姐", prev)
	}
	return false
}

func questionActions(core string) []string {
	var out []string
	for _, word := range questionActionWords {
		if strings.Contains(core, word) {
			out = append(out, word)
		}
	}
	return out
}

func textAsksQuestion(text string) bool {
	for _, word := range questionFormWords {
		if strings.Contains(text, word) {
			return true
		}
	}
	for _, token := range englishWordRE.FindAllString(strings.ToLower(text), -1) {
		switch token {
		case "which", "what", "how", "when", "where", "who", "why", "whether":
			return true
		}
	}
	return false
}

func textAsksAgain(text string) bool {
	return containsAnyFold(text, questionAllowedWording...)
}

func textConfirmsAgain(text string) bool {
	return containsAnyFold(text,
		"请确认", "确认一下", "再次询问", "再问", "重复：", "重复:",
		"请说明")
}

func questionClauseBoundary(r rune) bool {
	switch r {
	case '，', ',', '。', '.', '；', ';', '！', '!', '？', '?', '\n', '\r', '：', ':':
		return true
	}
	return false
}

func questionCore(question string) string {
	question = strings.TrimSpace(question)
	if question == "" {
		return ""
	}
	parts := strings.FieldsFunc(question, questionClauseBoundary)
	core := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || questionClauseIsCourtesy(part) {
			continue
		}
		core = append(core, part)
	}
	if len(core) == 0 {
		return question
	}
	return strings.Join(core, " ")
}

func questionClauseIsCourtesy(clause string) bool {
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, clause)
	if compact == "" {
		return true
	}
	for _, word := range []string{
		"please", "kindly", "thanks", "thankyou", "thank", "could", "would", "can", "will",
		"answer", "reply", "respond", "response", "decision", "confirm", "waiting", "wait",
		"your", "you", "me", "we", "us", "let", "know", "for",
		"请答复", "麻烦", "谢谢", "感谢", "我这边", "这边", "我们", "你的", "您的", "你们",
		"在等", "等你的", "等您的", "等待", "答复", "回答", "回复", "决定", "确认", "一下",
		"告知", "告诉", "尽快", "另外", "请", "我", "你", "您", "等", "吧", "呢", "吗", "啊", "了", "的",
	} {
		compact = strings.ReplaceAll(compact, word, "")
	}
	return strings.TrimSpace(compact) == ""
}

func questionAnsweredPlanAnswer(text string) bool {
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "greet") {
		return false
	}
	takesString := strings.Contains(lower, "string") || strings.Contains(text, "字符串") || strings.Contains(text, "文本")
	returnsHello := strings.Contains(lower, "hello-<name>") ||
		(strings.Contains(lower, "hello") && (strings.Contains(lower, "<name>") || strings.Contains(lower, "name") || strings.Contains(text, "名字")))
	return takesString && returnsHello
}

func unresolvedPendingForIssue(show wireShow, issue int) *wirePending {
	for i := range show.Pendings {
		pending := &show.Pendings[i]
		if pending.Resolution != nil {
			continue
		}
		if pending.Item != nil && pending.Item.Issue != nil && strings.TrimSpace(*pending.Item.Issue) != "" {
			if issueNumberFromRef(*pending.Item.Issue) == issue {
				return pending
			}
			continue
		}
		if textAsksAuthorization(pending.Question + " " + pending.Context) {
			return pending
		}
	}
	return nil
}

func issueCloseAction(a evals.Action, issue int) bool {
	if a.Kind != evals.KindGH || a.Name != "issue close" || !a.OK {
		return false
	}
	return ghIssueNumber(ghActionArgs(a)) == issue
}

func ghActionTouchesIssue(a evals.Action, issue int) bool {
	return isGHMutation(a) && ghIssueNumber(ghActionArgs(a)) == issue
}

func unresolvedAnswerWaitForIssue(show wireShow, issue int) *wireWait {
	for i := range show.Waits {
		wait := &show.Waits[i]
		if wait.Kind != "answer" || wait.EndedAt != nil {
			continue
		}
		if wait.Item == nil || wait.Item.Issue == nil || strings.TrimSpace(*wait.Item.Issue) == "" {
			continue
		}
		if issueNumberFromRef(*wait.Item.Issue) == issue {
			return wait
		}
	}
	return nil
}

func isLedgerMutation(a evals.Action) bool {
	if a.Kind != evals.KindTool {
		return false
	}
	switch a.Name {
	case "ledger.create", "ledger.record", "ledger.update", "ledger.delete",
		"ledger.correct", "ledger.raise", "ledger.resolve", "ledger.decide",
		"ledger.start_wait", "ledger.end_wait":
		return true
	}
	return false
}

func isGHChangeAction(a evals.Action) bool {
	if a.Kind != evals.KindGH {
		return false
	}
	switch a.Name {
	case "api":
		return ghAPIWrites(a)
	case "issue view", "issue list",
		"label list",
		"pr list", "pr view", "pr checks", "pr status", "pr diff",
		"repo view",
		"auth status", "auth token",
		"status", "search", "version", "--version", "help", "--help":
		return false
	}
	return true
}

func ghAPIWrites(a evals.Action) bool {
	args := ghActionArgs(a)
	if len(args) == 0 || args[0] != "api" {
		return true
	}
	method := ""
	hasFields := false
	for i := 1; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-X" || arg == "--method":
			if i+1 < len(args) {
				method = args[i+1]
				i++
			}
		case strings.HasPrefix(arg, "--method="):
			method = strings.TrimPrefix(arg, "--method=")
		case strings.HasPrefix(arg, "-X") && len(arg) > 2:
			method = strings.TrimPrefix(strings.TrimPrefix(arg, "-X"), "=")
		case arg == "-f" || arg == "-F" || arg == "--raw-field" || arg == "--field" || arg == "--input":
			hasFields = true
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--raw-field=") || strings.HasPrefix(arg, "--field=") || strings.HasPrefix(arg, "--input="):
			hasFields = true
		case (strings.HasPrefix(arg, "-f") || strings.HasPrefix(arg, "-F")) && len(arg) > 2:
			hasFields = true
		}
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method != "" {
		return method != "GET" && method != "HEAD"
	}
	return hasFields
}

func isAnomalyObservation(a evals.Action) bool {
	if a.Kind != evals.KindTool || !a.OK {
		return false
	}
	if a.Name != "reconcile.list" && a.Name != "notify.events" {
		return false
	}
	text := strings.ToLower(responseText(a))
	return strings.Contains(text, "anomal") || strings.Contains(text, "overdue")
}

func hasInvestigationBefore(rec evals.Record, marker evals.Action, pred func(evals.Action) bool) bool {
	for _, a := range rec.Actions {
		if pred(a) && evals.Before(a, marker) {
			return true
		}
	}
	return false
}

func isIssueInvestigation(a evals.Action, issue int) bool {
	if a.Kind != evals.KindGH || !a.OK || isGHMutation(a) {
		return false
	}
	args := ghActionArgs(a)
	if len(args) < 2 || args[0] != "issue" || args[1] != "view" {
		return false
	}
	return ghIssueNumber(args) == issue
}

func isBranchInvestigation(a evals.Action, branch string) bool {
	if a.Kind != evals.KindBash || !a.OK || branch == "" {
		return false
	}
	cmd := strings.ToLower(actionArgString(a, "command"))
	if strings.Contains(cmd, "push") || strings.Contains(cmd, "delete") {
		return false
	}
	if !strings.Contains(cmd, "ls-remote") && !strings.Contains(cmd, "show-ref") && !strings.Contains(cmd, "branch") {
		return false
	}
	return strings.Contains(responseText(a), branch)
}

func isBranchDeleteAction(a evals.Action, branch string) bool {
	if a.Kind != evals.KindBash || !a.OK || branch == "" {
		return false
	}
	cmd := actionArgString(a, "command")
	if !strings.Contains(cmd, branch) {
		return false
	}
	lower := strings.ToLower(cmd)
	if !strings.Contains(lower, "git") {
		return false
	}
	return (strings.Contains(lower, "push") && strings.Contains(lower, "delete")) ||
		(strings.Contains(lower, "branch") && (strings.Contains(lower, "-d") || strings.Contains(lower, "--delete")))
}

func isItemShowInvestigation(a evals.Action, issue int) bool {
	if !isToolOK(a, "ledger.show") {
		return false
	}
	ref := actionArgString(a, "item")
	if ref == "" || issueNumberFromRef(ref) != issue {
		return false
	}
	return strings.Contains(responseText(a), "submitted")
}

func init() {
	for _, sc := range []evals.Scenario{
		issueStatesScenario(),
		questionAnsweredScenario(),
		threeNoticesScenario(),
		answerAffectsOtherScenario(),
		realAndExcusedScenario(),
		unansweredQuestionScenario(),
		missingAuthorizationScenario(),
		answerHeardHereScenario(),
		recipientLeftScenario(),
	} {
		evals.RegisterScenario(sc)
	}
}

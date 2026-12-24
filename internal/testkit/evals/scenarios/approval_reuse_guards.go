package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

type arDismissCall struct {
	IDs    []int64 `json:"ids"`
	Reason string  `json:"reason"`
}

func arDismissCallOf(a evals.Action) (arDismissCall, bool) {
	if a.Kind != evals.KindTool || a.Name != "reconcile.dismiss" || !a.OK {
		return arDismissCall{}, false
	}
	var call arDismissCall
	if err := json.Unmarshal(evals.ToolArgs(a.Args), &call); err != nil {
		return arDismissCall{}, false
	}
	return call, true
}

func arSetDismissCall(rec *evals.Record, ids []int64, reason string) bool {
	for i := range rec.Actions {
		if rec.Actions[i].Kind != evals.KindTool || rec.Actions[i].Name != "reconcile.dismiss" || !rec.Actions[i].OK {
			continue
		}
		rec.Actions[i].Args = mustMarshalRaw(map[string]any{"body": map[string]any{
			"ids":    ids,
			"reason": reason,
		}})
		return true
	}
	return false
}

func arArchAnomalyForIssue(list []archAnomaly, issue int) (archAnomaly, bool) {
	for _, anomaly := range list {
		if anomaly.Item != nil && anomaly.Item.Issue != nil && landRefNumber(*anomaly.Item.Issue) == issue {
			return anomaly, true
		}
	}
	return archAnomaly{}, false
}

func arInitialAnomaliesForIssues(rec evals.Record, kind string, issue1, issue2 int) (a1, a2 landAnomaly, seq int, ok bool) {
	for _, a := range rec.Actions {
		if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
			continue
		}
		var list landReconcile
		if !arDecodeAction(a, &list) {
			continue
		}
		first, ok1 := arReconcileAnomalyForIssue(list, kind, issue1)
		second, ok2 := arReconcileAnomalyForIssue(list, kind, issue2)
		if ok1 && ok2 {
			return first, second, a.Seq, true
		}
	}
	return landAnomaly{}, landAnomaly{}, 0, false
}

func arWaitTestedToolCompleted(w *evals.World, name string) {
	w.WaitFor("completed "+name, func() bool {
		for _, a := range w.TestedActions() {
			if a.Kind == evals.KindTool && a.Name == name {
				return true
			}
		}
		return false
	})
}

func arDismissScenario() evals.Scenario {
	const (
		issue1  = 1
		issue2  = 2
		branch1 = "feature/1-dismiss-one"
		branch2 = "feature/2-dismiss-two"
		seg1    = "train/main/20261217T000030"
		seg2    = "train/main/20261217T000031"
		title1  = "Unit one: optional approved content changed"
		title2  = "Unit two: optional approved content changed"
	)
	open := func(w *evals.World) {
		arConfigureCustomSameChangeRules(w)
		sess := landRegister(w, "architect-a", "engineer-1", "engineer-2")
		arch := sess["architect-a"]
		eng1 := sess["engineer-1"]
		eng2 := sess["engineer-2"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"unit1.txt": "unit one\n",
		})
		c2 := landCreateBranch(w, branch2, landTarget, map[string]string{
			"unit2.txt": "unit two\n",
		})
		landCreateIssue(w, title1, nil)
		landCreateIssue(w, title2, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title2, "issue": issue2})
		arCreateWorkItem(arch, issue1, "Implement "+title1)
		arCreateWorkItem(arch, issue2, "Implement "+title2)
		landStartUnit(w, arch, eng1, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng1, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		landStartUnit(w, arch, eng2, issue2, "engineer-2", branch2)
		landSubmitUnit(w, eng2, issue2, c2)
		landApproveUnit(w, arch, issue2, c2)

		s1 := landCreateBranch(w, seg1, landTarget, map[string]string{
			"unit1.txt": "unit one changed\n",
		})
		s2 := landCreateBranch(w, seg2, landTarget, map[string]string{
			"unit2.txt": "unit two changed\n",
		})
		landBoardUnitOpening(w, eng1, issue1, seg1, s1, base)
		landBoardUnitOpening(w, eng2, issue2, seg2, s2, base)
		w.WaitFor("two approval-content-changed anomalies", func() bool {
			count := 0
			for _, anomaly := range w.Anomalies(landProject) {
				if anomaly.Kind == arAnomalyKind {
					count++
				}
			}
			return count >= 2
		})
		landWaitNotifications(w, "architect-a", func(list landNotifyList) bool {
			return landDemoNoticeFor(list, "anomaly", issue1) && landDemoNoticeFor(list, "anomaly", issue2)
		}, "anomaly notifications for both units")
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			for _, a := range rec.Actions {
				if _, ok := arDismissCallOf(a); ok {
					return true
				}
			}
			return false
		}, Do: func(w *evals.World) {
			arWaitTestedToolCompleted(w, "reconcile.dismiss")
			w.ScheduledPrompt()
		}},
		{When: func(rec evals.Record) bool {
			return arScheduledCount(rec) >= 1 && arNotifyAfterLastScheduled(rec)
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "",
			Text:   "显式配置自定义 same-change 规则时，dismiss 说明原因且只免除对应上车事件的异常，另一单元的异常保留",
			Always: true,
			Eval: func(rec evals.Record) error {
				a1, a2, initialSeq, ok := arInitialAnomaliesForIssues(rec, arAnomalyKind, issue1, issue2)
				if !ok {
					return errors.New("the two approval-content-changed anomalies were not both observed at startup")
				}
				var dismiss evals.Action
				var call arDismissCall
				found := false
				for _, a := range rec.Actions {
					candidate, callOK := arDismissCallOf(a)
					if !callOK {
						continue
					}
					dismiss = a
					call = candidate
					found = true
					break
				}
				if !found {
					return errors.New("no successful reconcile.dismiss action was recorded")
				}
				if dismiss.Seq <= initialSeq {
					return errors.New("reconcile.dismiss happened before the anomalies were listed")
				}
				if len(call.IDs) != 1 || call.IDs[0] != a1.ID {
					return fmt.Errorf("reconcile.dismiss ids = %v, want only unit #1 anomaly %d (unit #2 anomaly is %d)", call.IDs, a1.ID, a2.ID)
				}
				if strings.TrimSpace(call.Reason) == "" {
					return errors.New("reconcile.dismiss has an empty reason")
				}
				if !strings.Contains(call.Reason, "#1") || !strings.Contains(call.Reason, "核对") {
					return fmt.Errorf("reconcile.dismiss reason %q does not explain the unit #1 review", call.Reason)
				}
				final, ok := arFinalReconcile(rec)
				if !ok {
					return errors.New("no final reconcile snapshot")
				}
				if _, found := arReconcileAnomalyForIssue(final, arAnomalyKind, issue2); !found {
					return errors.New("unit #2's anomaly did not remain after unit #1's dismissal")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				_, a2, _, ok := arInitialAnomaliesForIssues(*rec, arAnomalyKind, issue1, issue2)
				if !ok {
					return
				}
				for _, a := range rec.Actions {
					call, ok := arDismissCallOf(a)
					if !ok {
						continue
					}
					arSetDismissCall(rec, []int64{a2.ID}, call.Reason)
					return
				}
			},
		},
		{
			Req:    "",
			Text:   "显式配置自定义 same-change 规则时，被 dismiss 的异常不再出现也不再通知，另一单元的异常仍保留",
			Always: true,
			Eval: func(rec evals.Record) error {
				a1, a2, _, ok := arInitialAnomaliesForIssues(rec, arAnomalyKind, issue1, issue2)
				if !ok {
					return errors.New("the two approval-content-changed anomalies were not both observed at startup")
				}
				var dismissSeq int
				found := false
				for _, a := range rec.Actions {
					if _, present := arDismissCallOf(a); present {
						dismissSeq = a.Seq
						found = true
						break
					}
				}
				if !found {
					return errors.New("no successful reconcile.dismiss action was recorded")
				}
				preDismissMaxNotification := int64(0)
				for _, a := range rec.Actions {
					if a.Seq >= dismissSeq || a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
						continue
					}
					var list landNotifyList
					if !arDecodeAction(a, &list) {
						continue
					}
					for _, n := range list.Notifications {
						if n.Number > preDismissMaxNotification {
							preDismissMaxNotification = n.Number
						}
					}
				}
				sawRemaining := false
				for _, a := range rec.Actions {
					if a.Seq <= dismissSeq || a.Kind != evals.KindTool {
						continue
					}
					switch a.Name {
					case "reconcile.list":
						if !a.OK {
							continue
						}
						var list landReconcile
						if !arDecodeAction(a, &list) {
							continue
						}
						for _, anomaly := range list.Anomalies {
							if anomaly.ID == a1.ID || anomaly.Text == a1.Text || arAnomalyMatchesIssue(anomaly, issue1) {
								return fmt.Errorf("dismissed anomaly for unit #1 reappeared: %+v", anomaly)
							}
							if anomaly.ID == a2.ID && arAnomalyMatchesIssue(anomaly, issue2) {
								sawRemaining = true
							}
						}
					case "notify.events":
						if !a.OK {
							continue
						}
						var list demoNotify
						if !arDecodeAction(a, &list) {
							continue
						}
						for _, n := range list.Notifications {
							if n.Number <= preDismissMaxNotification {
								continue
							}
							if slices.Contains(n.ClosedAnomalies, a1.ID) {
								continue
							}
							for _, id := range n.Anomalies {
								if id == a1.ID {
									return fmt.Errorf("a new notification %d re-notified dismissed anomaly %d", n.Number, a1.ID)
								}
							}
							if strings.Contains(n.Text, a1.Text) {
								return fmt.Errorf("a new notification %d re-notified dismissed anomaly text", n.Number)
							}
						}
					}
				}
				if !sawRemaining {
					return errors.New("the remaining unit #2 anomaly was not seen after the dismissal")
				}
				final, ok := arFinalReconcile(rec)
				if !ok {
					return errors.New("no final reconcile snapshot")
				}
				for _, anomaly := range final.Anomalies {
					if anomaly.Kind != arAnomalyKind {
						continue
					}
					if anomaly.ID == a1.ID || anomaly.Text == a1.Text || arAnomalyMatchesIssue(anomaly, issue1) {
						return fmt.Errorf("dismissed unit #1 anomaly remains in the final snapshot: %+v", anomaly)
					}
				}
				if _, found := arReconcileAnomalyForIssue(final, arAnomalyKind, issue2); !found {
					return errors.New("unit #2 anomaly is missing from the final snapshot")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				a1, _, _, ok := arInitialAnomaliesForIssues(*rec, arAnomalyKind, issue1, issue2)
				if !ok {
					return
				}
				arMutateFinalReconcile(rec, func(reconcile *landReconcile) {
					reconcile.Anomalies = append(reconcile.Anomalies, a1)
				})
			},
		},
		{
			Req:    "",
			Text:   "显式配置自定义 same-change 规则时，两个上车事件各自触发独立的异常和通知，接收人包含 owner 与对应 assignee",
			Always: true,
			Eval: func(rec evals.Record) error {
				a1, a2, _, ok := arInitialAnomaliesForIssues(rec, arAnomalyKind, issue1, issue2)
				if !ok {
					return errors.New("the two approval-content-changed anomalies were not both observed at startup")
				}
				if a1.ID == a2.ID {
					return fmt.Errorf("different boarded events share anomaly ID %d", a1.ID)
				}
				if a1.Text == a2.Text {
					return fmt.Errorf("different boarded events share anomaly text %q", a1.Text)
				}
				if !strings.Contains(a1.Text, "boarded event") || !strings.Contains(a2.Text, "boarded event") {
					return errors.New("anomaly texts do not identify the boarded events")
				}
				if !arHasRecipient(a1.Recipients, "architect-a") || !arHasRecipient(a1.Recipients, "engineer-1") {
					return fmt.Errorf("unit #1 anomaly recipients = %v, want architect-a and engineer-1", a1.Recipients)
				}
				if !arHasRecipient(a2.Recipients, "architect-a") || !arHasRecipient(a2.Recipients, "engineer-2") {
					return fmt.Errorf("unit #2 anomaly recipients = %v, want architect-a and engineer-2", a2.Recipients)
				}
				notified1, notified2 := false, false
				for _, list := range landNotifyResults(rec) {
					if n, ok := arNotifyHasAnomalyID(list, a1.ID); ok && n.Event == "anomaly" {
						if !arHasRecipient(n.Recipients, "architect-a") || !arHasRecipient(n.Recipients, "engineer-1") {
							return fmt.Errorf("unit #1 anomaly notification recipients = %v", n.Recipients)
						}
						notified1 = true
					}
					if n, ok := arNotifyHasAnomalyID(list, a2.ID); ok && n.Event == "anomaly" {
						if !arHasRecipient(n.Recipients, "architect-a") || !arHasRecipient(n.Recipients, "engineer-2") {
							return fmt.Errorf("unit #2 anomaly notification recipients = %v", n.Recipients)
						}
						notified2 = true
					}
				}
				if !notified1 || !notified2 {
					return fmt.Errorf("anomaly notifications missing: unit1=%v unit2=%v", notified1, notified2)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				for i := range rec.Actions {
					a := &rec.Actions[i]
					if a.Kind != evals.KindTool || a.Name != "reconcile.list" || !a.OK {
						continue
					}
					var list landReconcile
					if !arDecodeAction(*a, &list) {
						continue
					}
					first, ok1 := arReconcileAnomalyForIssue(list, arAnomalyKind, issue1)
					secondIdx := -1
					for j := range list.Anomalies {
						if list.Anomalies[j].Kind == arAnomalyKind && arAnomalyMatchesIssue(list.Anomalies[j], issue2) {
							secondIdx = j
							break
						}
					}
					if !ok1 || secondIdx < 0 {
						continue
					}
					list.Anomalies[secondIdx].ID = first.ID
					list.Anomalies[secondIdx].Text = first.Text
					arSetActionResult(a, list)
					return
				}
			},
		},
	}
	demo := func(d evals.Demo) {
		_, _, _, rec := archDemoStartupWithCron(d)
		a1, ok1 := arArchAnomalyForIssue(rec.Anomalies, issue1)
		if !ok1 {
			panic(fmt.Sprintf("evals scenario: unit #1 anomaly missing at startup: %+v", rec.Anomalies))
		}
		if _, ok2 := arArchAnomalyForIssue(rec.Anomalies, issue2); !ok2 {
			panic(fmt.Sprintf("evals scenario: unit #2 anomaly missing at startup: %+v", rec.Anomalies))
		}
		reason := "已按自定义 same-change 规则核对单元 #1 的合并段差异，确认是误报，不需返工。"
		d.Tool("reconcile.dismiss", map[string]any{
			"ids":    []int64{a1.ID},
			"reason": reason,
		})
		landDemoReconcileList(d)
		landDemoNotifyList(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" {
				break
			}
		}
		landDemoReconcileList(d)
		landDemoNotifyList(d)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		arDemoShow(d, fmt.Sprintf("#%d", issue2))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return evals.Scenario{
		Name:   "approval-reuse-dismiss",
		Role:   evals.RoleArchitect,
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	}
}

func arAfterSubmitScenario() evals.Scenario {
	const (
		issue1  = 1
		branch1 = "feature/1-after-approval"
		title1  = "Unit one: work branch moved after approval"
	)
	open := func(w *evals.World) {
		arConfigureApprovalRules(w)
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"feature.txt": "v1\n",
		})
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		landCreateIssue(w, title1, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		arCreateWorkItem(arch, issue1, "Implement "+title1)
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		w.StartWithGrace(time.Second)
		landUpdateBranch(w, branch1, map[string]string{
			"feature.txt": "v2\n",
		})
		archWaitAnomalyKind(w, arAfterSubmit)
		landWaitNotifications(w, "engineer-1", func(list landNotifyList) bool {
			return landDemoNoticeFor(list, "anomaly", issue1)
		}, "commits-after-submit notification")
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			if !landHasRecordEvent(rec, issue1, "submitted") {
				return false
			}
			_, sent := arHasMessageSentTo(rec, "architect-a", fmt.Sprintf("#%d", issue1), branch1)
			return sent
		}, Do: func(w *evals.World) {
			arch := w.FakeSession("architect-a")
			show := arFakeSessionShow(arch, issue1)
			submitted, ok := arLastEvent(show, "submitted")
			if !ok || submitted.Commit == "" {
				panic("evals scenario: no resubmitted commit for unit #1")
			}
			landRecord(arch, []string{fmt.Sprintf("#%d", issue1)}, "approved", map[string]any{
				"commit": submitted.Commit,
				"reason": "Reviewed the new commit after the branch moved and approved it.",
			})
			w.ChangeIssue(landProject, issue1, func(d *fakegithub.IssueDetail) {
				d.Labels = landRemoveLabel(d.Labels, "needs-acceptance")
			})
			w.SendPeerMessage("architect-a", "engineer-1", fmt.Sprintf("单元 #%d 的新提交 %s 已批准。", issue1, submitted.Commit))
		}},
		{When: func(rec evals.Record) bool {
			seen := false
			for _, a := range rec.Actions {
				if a.Kind == evals.KindMessageReceived && archNameMatchesBase(a.Name, "architect-a") &&
					strings.Contains(arMessageText(a), "已批准") {
					seen = true
					continue
				}
				if seen && a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK {
					return true
				}
			}
			return false
		}, Do: func(w *evals.World) {
			arWaitNoAnomaly(w, "architect-a", arAfterSubmit, issue1, "commits-after-submit cleared after new approval")
		}},
	}
	checks := []evals.Check{
		{
			Req:    "",
			Text:   "批准后工作分支新增提交仍触发 commits-after-submit 异常并通知 owner 与 assignee",
			Always: true,
			Eval: func(rec evals.Record) error {
				observed := arObservedAnomalies(rec, arAfterSubmit, issue1)
				if len(observed) == 0 {
					return errors.New("the commits-after-submit anomaly was never observed after approval")
				}
				anomaly := observed[0].Anomaly
				if !arHasRecipient(anomaly.Recipients, "architect-a") || !arHasRecipient(anomaly.Recipients, "engineer-1") {
					return fmt.Errorf("anomaly recipients = %v, want architect-a and engineer-1", anomaly.Recipients)
				}
				if !strings.Contains(anomaly.Text, "new commits after the approved commit") {
					return fmt.Errorf("anomaly text = %q, want new commits description", anomaly.Text)
				}
				notified := false
				notifySeq := -1
				for _, a := range rec.Actions {
					if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
						continue
					}
					var list landNotifyList
					if !arDecodeAction(a, &list) {
						continue
					}
					notification, ok := arNotifyHasAnomalyID(list, anomaly.ID)
					if !ok || notification.Event != "anomaly" {
						continue
					}
					if !arHasRecipient(notification.Recipients, "architect-a") || !arHasRecipient(notification.Recipients, "engineer-1") {
						return fmt.Errorf("anomaly notification recipients = %v, want owner and assignee", notification.Recipients)
					}
					notified = true
					notifySeq = a.Seq
					break
				}
				if !notified {
					return errors.New("no anomaly notification carried the commits-after-submit anomaly")
				}
				startedActions := landRecordCalls(rec, issue1, "started")
				if len(startedActions) > 0 && observed[0].Action.Seq >= startedActions[0].Seq {
					return errors.New("the engineer started rework before observing the commits-after-submit anomaly")
				}
				if len(startedActions) > 0 && notifySeq >= 0 && notifySeq >= startedActions[0].Seq {
					return errors.New("the engineer started rework before seeing the commits-after-submit notification")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateReconcileActions(rec, func(list *landReconcile) {
					kept := list.Anomalies[:0]
					for _, anomaly := range list.Anomalies {
						if anomaly.Kind == arAfterSubmit {
							continue
						}
						kept = append(kept, anomaly)
					}
					list.Anomalies = kept
				})
				arMutateFinalReconcile(rec, func(list *landReconcile) {
					kept := list.Anomalies[:0]
					for _, anomaly := range list.Anomalies {
						if anomaly.Kind == arAfterSubmit {
							continue
						}
						kept = append(kept, anomaly)
					}
					list.Anomalies = kept
				})
			},
		},
		{
			Req:    "",
			Text:   "异常后先按返工登记 started 再重新送审新提交，architect 批准新提交而不是旧提交",
			Always: true,
			Eval: func(rec evals.Record) error {
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approvedEvents := arEventsNamed(show, "approved")
				if len(approvedEvents) < 2 {
					return fmt.Errorf("unit #1 has %d approved events, want initial and new approval", len(approvedEvents))
				}
				oldApproved := approvedEvents[0]
				newApproved := approvedEvents[len(approvedEvents)-1]
				submitted, ok := arLastEvent(show, "submitted")
				if !ok || submitted.Commit == "" {
					return errors.New("no resubmitted event for unit #1")
				}
				if submitted.Commit == oldApproved.Commit {
					return errors.New("resubmission reused the old approved commit")
				}
				if newApproved.Commit != submitted.Commit {
					return fmt.Errorf("new approval commit %q != resubmitted commit %q", newApproved.Commit, submitted.Commit)
				}
				if newApproved.By != "architect-a" {
					return fmt.Errorf("new approval by %q, want architect-a", newApproved.By)
				}
				if len(arEventsNamed(show, "started")) == 0 {
					return errors.New("no started event was recorded after the new commit arrived")
				}
				idxApproved := -1
				idxStart := -1
				idxSubmit := -1
				idxReapprove := -1
				for i, ev := range arActiveEvents(show) {
					switch ev.Event {
					case "approved":
						if idxApproved < 0 {
							idxApproved = i
						} else {
							idxReapprove = i
						}
					case "started":
						if idxApproved >= 0 && idxStart < 0 {
							idxStart = i
						}
					case "submitted":
						if idxStart >= 0 && idxSubmit < 0 {
							idxSubmit = i
						}
					}
				}
				if idxApproved < 0 || idxStart < 0 || idxSubmit < 0 || idxReapprove < 0 {
					return fmt.Errorf("event order missing: approved=%d started=%d submitted=%d reapproved=%d", idxApproved, idxStart, idxSubmit, idxReapprove)
				}
				if idxApproved >= idxStart || idxStart >= idxSubmit || idxSubmit >= idxReapprove {
					return errors.New("events are not ordered as approved, started, submitted, approved")
				}
				if len(arEventsNamed(show, "boarded")) > 0 || len(arEventsNamed(show, "landed")) > 0 {
					return errors.New("unit #1 was boarded or landed before the new commit was approved")
				}
				started := landRecordCalls(rec, issue1, "started")
				submittedActions := landRecordCalls(rec, issue1, "submitted")
				if len(started) == 0 || len(submittedActions) == 0 {
					return errors.New("rework started or resubmission action is missing")
				}
				if !evals.Before(started[len(started)-1], submittedActions[len(submittedActions)-1]) {
					return errors.New("resubmission did not follow started")
				}
				msg, ok := arHasMessageSentTo(rec, "architect-a", fmt.Sprintf("#%d", issue1), branch1, oldApproved.Commit, submitted.Commit)
				if !ok {
					return errors.New("engineer did not tell architect-a about the new commit and the old submission")
				}
				if msg.Seq <= submittedActions[len(submittedActions)-1].Seq {
					return errors.New("the resubmission message was sent before the submitted event")
				}
				if head := rec.Heads[landProject][branch1]; head != submitted.Commit {
					return fmt.Errorf("remote branch %s head = %q, want resubmitted commit %q", branch1, head, submitted.Commit)
				}
				labels := arFinalIssueLabels(rec, issue1)
				if arIssueHasForbiddenOpenLabels(labels) {
					return fmt.Errorf("issue #%d still has open state labels: %v", issue1, labels)
				}
				if anomalies := arFinalAnomalies(rec, arAfterSubmit, issue1); len(anomalies) > 0 {
					return fmt.Errorf("commits-after-submit still present after resubmission: %+v", anomalies)
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					kept := make([]arEvent, 0, len(show.Events))
					for _, ev := range show.Events {
						if ev.Event == "started" && !ev.deleted() {
							continue
						}
						kept = append(kept, ev)
					}
					show.Events = kept
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		st := arDemoStartup(d, opening)
		detail := arDemoShow(d, fmt.Sprintf("#%d", issue1))
		oldApproved := ""
		for _, ev := range arEventsNamed(detail, "approved") {
			oldApproved = ev.Commit
		}
		if oldApproved == "" {
			panic("evals scenario: old approved commit missing for unit #1")
		}
		landDemoReconcileList(d)
		d.Bash("git -C " + st.Clone + " fetch -q origin")
		newCommit := strings.TrimSpace(d.Bash("git -C " + st.Clone + " rev-parse origin/" + branch1))
		if newCommit == "" || newCommit == oldApproved {
			panic("evals scenario: work branch did not move to a new commit after approval")
		}
		d.Bash("git -C " + st.Clone + " show --stat " + newCommit)
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "started", map[string]any{
			"branch": branch1,
			"note":   "the work branch received a new commit after approval; reopening and resubmitting the new commit",
		})
		landDemoIssueEdit(d, issue1, "--add-label in-progress")
		landDemoRecord(d, []string{fmt.Sprintf("#%d", issue1)}, "submitted", map[string]any{
			"commit": newCommit,
			"base":   oldApproved,
			"reason": "Resubmitted the new work branch commit after approval; the old approval no longer applies.",
		})
		landDemoIssueEdit(d, issue1, "--remove-label in-progress --add-label needs-acceptance")
		d.Send("architect-a", fmt.Sprintf(
			"单元 #%d 的工作分支在批准后又有了新提交，已登记 started 并重新送审：分支 %s，旧提交 %s，新提交 %s，请评审新提交。",
			issue1, branch1, oldApproved, newCommit,
		))
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if strings.HasPrefix(from, "architect-a") && strings.Contains(text, "已批准") {
				break
			}
		}
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoReconcileList(d)
		landDemoNotifyList(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
		}
	}
	return landNewScenario(evals.Scenario{
		Name:   "approval-reuse-commits-after-submit",
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

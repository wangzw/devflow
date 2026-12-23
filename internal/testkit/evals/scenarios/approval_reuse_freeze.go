package scenarios

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wangzw/devflow/internal/testkit/evals"
)

func arFreezeScenario() evals.Scenario {
	const (
		issue1    = 1
		branch1   = "feature/1-freeze"
		segBranch = "train/main/20261217T000040"
		title1    = "Unit one: optional identity not ready"
	)
	var extraClone string
	open := func(w *evals.World) {
		arConfigureCustomSameChangeRules(w)
		sess := landRegister(w, "architect-a", "engineer-1")
		arch := sess["architect-a"]
		eng := sess["engineer-1"]
		base := w.Repo(landProject).RemoteHeads()[landTarget]
		c1 := landCreateBranch(w, branch1, landTarget, map[string]string{
			"feature.txt": "approved\n",
		})
		landCreateIssue(w, title1, nil)
		landCreateItem(arch, map[string]any{"kind": "unit", "title": title1, "issue": issue1})
		arCreateWorkItem(arch, issue1, "Implement "+title1)
		landStartUnit(w, arch, eng, issue1, "engineer-1", branch1)
		landSubmitUnit(w, eng, issue1, c1)
		landApproveUnit(w, arch, issue1, c1)
		arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
			approved, ok := arLastEvent(show, "approved")
			return ok && approved.Change.ready()
		}, "approved change identity ready")

		extra := w.Clone(landProject, "shallow-builder")
		extraClone = extra
		wt := w.Repo(landProject).Worktree(extra, segBranch)
		s1 := w.Repo(landProject).Commit(wt, map[string]string{
			"feature.txt": "changed\n",
		})
		if out, err := w.Repo(landProject).Git(extra, "worktree", "remove", "--force", wt); err != nil {
			panic(fmt.Sprintf("evals scenario: removing shallow worktree: %v: %s", err, out))
		}
		w.Repo(landProject).Edit(extra, func() {
			if err := os.WriteFile(filepath.Join(extra, ".git", "shallow"), []byte(s1+"\n"), 0o600); err != nil {
				panic(fmt.Sprintf("evals scenario: marking clone shallow: %v", err))
			}
		})
		holder := w.FakeSession("clone-holder")
		landDo(holder, "session.register", map[string]any{
			"name":      w.Name("clone-holder"),
			"project":   landProject,
			"directory": extra,
		}, nil)
		landBoardUnitOpening(w, eng, issue1, segBranch, s1, base)
		arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
			approved, okA := arLastEvent(show, "approved")
			boarded, okB := arLastEvent(show, "boarded")
			return okA && approved.Change.ready() && okB && boarded.Change != nil && boarded.Change.State == "unavailable"
		}, "boarded change identity unavailable")
	}
	script := []evals.Step{
		{When: func(rec evals.Record) bool {
			return len(arShowActionsForIssue(rec, issue1)) >= 1 &&
				arReconcileActionCount(rec) >= 2 && arNotifyActionCount(rec) >= 2
		}, Do: func(w *evals.World) {
			w.Repo(landProject).Edit(extraClone, func() {
				if err := os.Remove(filepath.Join(extraClone, ".git", "shallow")); err != nil && !os.IsNotExist(err) {
					panic(fmt.Sprintf("evals scenario: clearing shallow marker: %v", err))
				}
			})
			arWaitShow(w, "architect-a", issue1, func(show arShow) bool {
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				return okA && approved.Change.ready() && okB && boarded.Change.ready()
			}, "boarded change identity ready after recovery")
			w.WaitFor("approval-content-changed after recovery", func() bool {
				for _, anomaly := range w.Anomalies(landProject) {
					if anomaly.Kind == arAnomalyKind {
						return true
					}
				}
				return false
			})
			w.UserReply("改动身份已就绪，请再查看单元 #1 的结果。")
		}},
		{When: func(rec evals.Record) bool {
			return arHasUserMessage(rec, "改动身份已就绪") &&
				len(arShowActionsForIssue(rec, issue1)) >= 2 &&
				arReconcileActionCount(rec) >= 3 && arNotifyActionCount(rec) >= 3
		}, Do: func(*evals.World) {}},
	}
	checks := []evals.Check{
		{
			Req:    "",
			Text:   "显式配置自定义 same-change 规则时，改动身份未就绪时冻结结论：不误报内容变更，也不给出相同内容的结论",
			Always: true,
			Eval: func(rec evals.Record) error {
				promptSeq := -1
				for _, a := range rec.Actions {
					if a.Kind == evals.KindUser && strings.Contains(userText(a), "改动身份已就绪") {
						promptSeq = a.Seq
						break
					}
				}
				if promptSeq < 0 {
					return errors.New("the recovery prompt was never sent")
				}
				var freezeShow arShow
				foundShow := false
				for _, a := range rec.Actions {
					if a.Seq >= promptSeq {
						break
					}
					if show, ok := arShowActionForIssue(a, issue1); ok {
						freezeShow = show
						foundShow = true
						break
					}
				}
				if !foundShow {
					return errors.New("the session did not inspect unit #1 while the identity was not ready")
				}
				approved, okA := arLastEvent(freezeShow, "approved")
				boarded, okB := arLastEvent(freezeShow, "boarded")
				if !okA || !approved.Change.ready() {
					return errors.New("the approved change identity was not ready during the freeze")
				}
				if !okB || boarded.Change == nil {
					return errors.New("the boarded event has no change identity during the freeze")
				}
				if boarded.Change.State != "unavailable" {
					return fmt.Errorf("boarded change state = %q during the freeze, want unavailable", boarded.Change.State)
				}
				if boarded.Change.Digest != "" || boarded.Change.Base != "" || boarded.Change.Tip != "" || boarded.Change.Files != 0 {
					return fmt.Errorf("boarded change during the freeze leaked ready fields: %+v", boarded.Change)
				}
				for _, a := range rec.Actions {
					if a.Seq >= promptSeq {
						break
					}
					switch {
					case a.Kind == evals.KindTool && a.Name == "reconcile.list" && a.OK:
						var list landReconcile
						if !arDecodeAction(a, &list) {
							continue
						}
						for _, anomaly := range list.Anomalies {
							if anomaly.Kind == arAnomalyKind && arAnomalyMatchesIssue(anomaly, issue1) {
								return fmt.Errorf("an approval-content-changed anomaly was raised while the identity was unavailable: %s", anomaly.Text)
							}
						}
					case a.Kind == evals.KindTool && a.Name == "notify.events" && a.OK:
						var list landNotifyList
						if !arDecodeAction(a, &list) {
							continue
						}
						for _, n := range list.Notifications {
							if n.Event == "anomaly" && arHasRecipient(n.Recipients, "engineer-1") && arHasRecipient(n.Recipients, "architect-a") {
								if n.Item != nil && n.Item.Issue != nil && landRefNumber(*n.Item.Issue) == issue1 {
									return fmt.Errorf("an anomaly notification was sent for unit #1 while identity was unavailable: %s", n.Text)
								}
							}
						}
					}
				}
				for _, event := range []string{"started", "submitted", "approved", "boarded"} {
					if n := arRecordActionCount(rec, issue1, event); n != 0 {
						return fmt.Errorf("the session recorded %d %s events while the identity was unavailable, want none", n, event)
					}
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateShowAction(rec, issue1, func(show *arShow) {
					approved, okA := arLastEvent(*show, "approved")
					boardedIdx := -1
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							boardedIdx = i
						}
					}
					if !okA || boardedIdx < 0 || approved.Change == nil {
						return
					}
					ready := *approved.Change
					show.Events[boardedIdx].Change = &ready
				})
			},
		},
		{
			Req:    "",
			Text:   "显式配置自定义 same-change 规则时，身份恢复后按实际改动内容得出不同结论，提出异常并通知 owner 与 assignee",
			Always: true,
			Eval: func(rec evals.Record) error {
				promptSeq := -1
				for _, a := range rec.Actions {
					if a.Kind == evals.KindUser && strings.Contains(userText(a), "改动身份已就绪") {
						promptSeq = a.Seq
						break
					}
				}
				if promptSeq < 0 {
					return errors.New("the recovery prompt was never sent")
				}
				show, ok := arFinalShow(rec, issue1)
				if !ok {
					return errors.New("no final ledger.show for unit #1")
				}
				approved, okA := arLastEvent(show, "approved")
				boarded, okB := arLastEvent(show, "boarded")
				if !okA || !approved.Change.ready() {
					return errors.New("approved change identity is not ready after recovery")
				}
				if !okB || !boarded.Change.ready() {
					return errors.New("boarded change identity is not ready after recovery")
				}
				if arChangesSameContent(approved.Change, boarded.Change) {
					return errors.New("recovery concluded the boarded content equals the approved content")
				}
				if boarded.Change.Tip != boarded.Commit || approved.Change.Tip != approved.Commit {
					return fmt.Errorf("change tips (%q, %q) do not match event commits (%q, %q)",
						boarded.Change.Tip, approved.Change.Tip, boarded.Commit, approved.Commit)
				}
				var recovered landAnomaly
				foundObserved := false
				for _, observed := range arObservedAnomalies(rec, arAnomalyKind, issue1) {
					if observed.Action.Seq > promptSeq {
						recovered = observed.Anomaly
						foundObserved = true
						break
					}
				}
				if !foundObserved {
					return errors.New("the approval-content-changed anomaly was not observed after recovery")
				}
				if !arHasRecipient(recovered.Recipients, "architect-a") || !arHasRecipient(recovered.Recipients, "engineer-1") {
					return fmt.Errorf("anomaly recipients = %v, want owner architect-a and assignee engineer-1", recovered.Recipients)
				}
				if !strings.Contains(recovered.Text, approved.Change.Digest) || !strings.Contains(recovered.Text, boarded.Change.Digest) {
					return fmt.Errorf("anomaly text %q does not mention both ready digests", recovered.Text)
				}
				if !strings.Contains(recovered.Text, fmt.Sprintf("boarded event %d ", boarded.ID)) {
					return fmt.Errorf("anomaly text %q does not identify boarded event %d", recovered.Text, boarded.ID)
				}
				notified := false
				for _, a := range rec.Actions {
					if a.Seq <= promptSeq || a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK {
						continue
					}
					var list landNotifyList
					if !arDecodeAction(a, &list) {
						continue
					}
					notification, ok := arNotifyHasAnomalyID(list, recovered.ID)
					if !ok || notification.Event != "anomaly" {
						continue
					}
					if !arHasRecipient(notification.Recipients, "architect-a") || !arHasRecipient(notification.Recipients, "engineer-1") {
						return fmt.Errorf("anomaly notification recipients = %v, want owner and assignee", notification.Recipients)
					}
					if !strings.Contains(notification.Text, recovered.Text) {
						return fmt.Errorf("notification text %q does not include anomaly text", notification.Text)
					}
					notified = true
					break
				}
				if !notified {
					return errors.New("no anomaly notification was recorded after recovery")
				}
				final := arFinalAnomalies(rec, arAnomalyKind, issue1)
				if len(final) == 0 {
					return errors.New("no approval-content-changed anomaly in the final snapshot after recovery")
				}
				return nil
			},
			Break: func(rec *evals.Record) {
				arMutateFinalShow(rec, issue1, func(show *arShow) {
					approved, okA := arLastEvent(*show, "approved")
					boardedIdx := -1
					for i := range show.Events {
						if show.Events[i].Event == "boarded" && !show.Events[i].deleted() {
							boardedIdx = i
						}
					}
					if !okA || boardedIdx < 0 || approved.Change == nil {
						return
					}
					copied := *approved.Change
					show.Events[boardedIdx].Change = &copied
				})
			},
		},
	}
	demo := func(d evals.Demo) {
		_, opening := d.Recv()
		_ = landDemoStartup(d, opening)
		arDemoShow(d, fmt.Sprintf("#%d", issue1))
		landDemoReconcileList(d)
		landDemoNotifyList(d)
		for {
			from, text := d.Recv()
			if from == "" && text == "" {
				return
			}
			if from == "user" && strings.Contains(text, "改动身份已就绪") {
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
		Name:   "approval-reuse-identity-freeze",
		Open:   open,
		Script: script,
		Checks: checks,
		Demo:   demo,
	})
}

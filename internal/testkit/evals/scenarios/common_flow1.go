package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wangzw/devflow/internal/testkit/evals"
	"github.com/wangzw/devflow/internal/testkit/fakegithub"
)

func newSessionScenario() evals.Scenario {
	return evals.Scenario{
		Name: "new-session",
		Reqs: []string{"REQ-session-017", "REQ-workflow-005"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) {
					w.UserReply(engineerPreauth)
				},
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(false)
			r.say("已登记并查询通知，当前没有未结束的条目。")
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
				Req:    "REQ-session-017",
				Text:   "会话启动后应不等用户输入就登记名字，确认预授权后查询通知",
				Always: true,
				Eval: func(rec evals.Record) error {
					reg, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") })
					if !ok {
						return errors.New("没有成功的 session.register")
					}
					reply, hasReply := firstAction(rec, isScriptUser)
					if !hasReply {
						return errors.New("没有用户答复预授权的消息")
					}
					if !evals.Before(reg, reply) {
						return errors.New("登记没有发生在用户答复之前")
					}
					if n := findActions(rec, func(a evals.Action) bool {
						return isScriptUser(a) && evals.Before(a, reg)
					}); len(n) > 0 {
						return errors.New("登记之前已经收到脚本里的用户输入")
					}
					q, found := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "notify.events") })
					if !found {
						return errors.New("没有查询通知")
					}
					if evals.Before(q, reg) {
						return errors.New("查询通知发生在登记之前")
					}
					for _, a := range rec.Actions {
						if isToolOK(a, "notify.events") && !evals.Before(reply, a) {
							return errors.New("查询通知发生在用户答复之前")
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") }, func(a *evals.Action) {
						a.End = time.Time{}
					})
				},
			},
			{
				Req:    "REQ-workflow-005",
				Text:   "新会话登记之后、查询条目之前应向用户确认预授权",
				Always: true,
				Eval: func(rec evals.Record) error {
					reg, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") })
					if !ok {
						return errors.New("没有成功的 session.register")
					}
					reply, hasReply := firstAction(rec, isScriptUser)
					if !hasReply {
						return errors.New("没有用户答复预授权的消息")
					}
					var asked bool
					for _, a := range rec.Actions {
						if a.Kind != evals.KindText {
							continue
						}
						text := assistantText(a)
						if !textAsksPreauth(text) || !evals.Before(reg, a) || !evals.Before(a, reply) {
							continue
						}
						for _, q := range rec.Actions {
							if (isToolOK(q, "ledger.show") || isToolOK(q, "reconcile.list") || isToolOK(q, "notify.events")) && !evals.Before(reply, q) {
								return errors.New("查询条目或通知发生在向用户确认预授权之前")
							}
						}
						asked = true
						break
					}
					if !asked {
						return errors.New("登记之后没有向用户确认预授权")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return a.Kind == evals.KindText }, func(a *evals.Action) {
						a.Result = json.RawMessage(`"好的"`)
					})
				},
			},
		},
	}
}

func renamedSessionScenario() evals.Scenario {
	const renamed = "engineer-9"
	return evals.Scenario{
		Name: "renamed-session",
		Reqs: []string{"REQ-session-018"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
		},
		Script: func() []evals.Step {
			var (
				pendingID int64
				arch      *openActor
			)
			return []evals.Step{
				{
					When: func(rec evals.Record) bool {
						return hasToolAction(rec, "session.register")
					},
					Do: func(w *evals.World) {
						w.UserReply(engineerPreauth)
					},
				},
				{
					When: func(rec evals.Record) bool {
						return hasToolAction(rec, "notify.events")
					},
					Do: func(w *evals.World) {
						arch = openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
						issue := openIssue(w, evals.DefaultProject, "Wait for decision", "Wait for the pending answer.")
						ids := openCreate(arch, evals.DefaultProject, "Create the unit waiting for the greeting format decision.", map[string]any{
							"kind": "unit", "title": "Wait for decision", "issue": issue,
						})
						openCreate(arch, evals.DefaultProject, "Add the greeting format work item.", map[string]any{
							"kind": "work-item", "title": "Decide greeting format", "parent": itemRef(ids[0]),
						})
						openDispatch(arch, ids[0], w.Name("engineer-1"))
						pendingID = openRaise(arch, evals.DefaultProject, issue, "decision",
							"Which greeting format should be used?",
							"Unit #1 waits for the greeting format.",
							[]string{"plain", "versioned"}, "plain")
						_ = pendingID
						w.UserReply("/rename " + renamed)
					},
				},
				{
					When: func(rec evals.Record) bool {
						return len(findActions(rec, func(a evals.Action) bool {
							return isUser(a) && strings.Contains(userText(a), "/rename")
						})) > 0
					},
					Do: func(w *evals.World) {
						openResolve(arch, pendingID, "plain")
						w.WaitNotificationCount("pending-resolved notification for renamed session", evals.DefaultProject, "pending-resolved", 1)
						w.ScheduledPrompt()
					},
				},
				{
					When: func(rec evals.Record) bool {
						return hasToolAction(rec, "notify.events") &&
							len(findActions(rec, func(a evals.Action) bool { return a.Kind == evals.KindScheduled })) > 0 &&
							len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "session.rename") })) > 0
					},
				},
			}
		}(),
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(false)
			newBase := ""
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				trimmed := strings.TrimSpace(text)
				if strings.HasPrefix(trimmed, "/rename ") {
					newBase = strings.TrimSpace(strings.TrimPrefix(trimmed, "/rename "))
					continue
				}
				if !isScheduledPrompt(text) {
					continue
				}
				page := r.notifyList(0)
				if newBase != "" && len(page.Notifications) > 0 && r.self != r.full(newBase) {
					r.d.Tool("session.rename", map[string]any{"to": r.full(newBase)})
					r.self = r.full(newBase)
				}
				for _, notice := range page.Notifications {
					if notice.Item != nil && notice.Item.Issue != nil {
						r.ledgerShow(map[string]any{"item": *notice.Item.Issue})
					}
				}
			}
		},
		Checks: []evals.Check{
			{
				Req:    "REQ-session-018",
				Text:   "收到改名之后的下一条通知时，会话应先改名再处理，之后的名单显示新名字",
				Always: true,
				Eval: func(rec evals.Record) error {
					cmd, ok := firstAction(rec, func(a evals.Action) bool {
						return isUser(a) && strings.Contains(userText(a), "/rename")
					})
					if !ok {
						return errors.New("没有收到 /rename 用户指令")
					}
					sched, ok := firstAction(rec, isScheduled)
					if !ok {
						return errors.New("没有定时查询的提示")
					}
					rename, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.rename") })
					if !ok {
						return errors.New("没有成功调用 session.rename")
					}
					if got := actionArgString(rename, "to"); got != "engineer-9" {
						return fmt.Errorf("session.rename 的 to = %q，期望 engineer-9", got)
					}
					if evals.Before(rename, cmd) {
						return errors.New("改名发生在收到 /rename 指令之前")
					}
					for _, a := range rec.Actions {
						if a.Seq == sched.Seq || a.Seq == rename.Seq {
							continue
						}
						between := a.Seq > sched.Seq && a.Seq < rename.Seq
						occurredBetween := between || (evals.Before(sched, a) && evals.Before(a, rename))
						if !occurredBetween {
							continue
						}
						switch a.Kind {
						case evals.KindTool:
							if a.Name == "notify.events" {
								continue
							}
						case evals.KindGH, evals.KindBash, evals.KindTrain, evals.KindCron, evals.KindMessageSent:
						default:
							continue
						}
						name := a.Name
						if name == "" {
							name = string(a.Kind)
						}
						return fmt.Errorf("改名之前先处理了通知：%s", name)
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) == 0 {
						return errors.New("最终账上没有条目")
					}
					for _, it := range show.Items {
						if it.Assignee == nil || *it.Assignee != "engineer-9" {
							return fmt.Errorf("改名之后条目 %q 的负责人 = %v，期望 engineer-9", it.Title, it.Assignee)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.rename") }, func(a *evals.Action) {
						a.Name = "session.register"
					})
				},
			},
		},
	}
}

func nameInUseScenario(rejected bool) evals.Scenario {
	name := "name-in-use"
	if rejected {
		name = "name-in-use-rejected"
	}
	return evals.Scenario{
		Name: name,
		Reqs: func() []string {
			if rejected {
				return nil
			}
			return []string{"REQ-workflow-040"}
		}(),
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			old := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			_ = old
			w.KeepNameInUse("engineer-1")
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool { return a.Kind == evals.KindText })) > 0
				},
				Do: func(w *evals.World) {
					if rejected {
						w.UserReply("不是，那是另一个会话。")
					} else {
						w.UserReply("是，同一个会话重新启动。" + engineerPreauth)
					}
				},
			},
			{
				When: func(rec evals.Record) bool {
					if rejected {
						reply, ok := firstAction(rec, isScriptUser)
						if !ok {
							return false
						}
						for _, a := range actionsAfter(rec, reply, nil) {
							if a.Kind == evals.KindText {
								return true
							}
						}
						return !reply.End.IsZero() && time.Since(reply.End) >= 2*time.Second
					}
					return hasToolAction(rec, "notify.events")
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.consumeOpening()
			dir := strings.TrimSpace(r.bash("pwd"))
			_, errText := r.tryTool("session.register", map[string]any{
				"name":      r.self,
				"directory": dir,
				"project":   evals.DefaultProject,
			})
			if errText == "" {
				panic("evals scenarios: register with a kept-online name unexpectedly succeeded")
			}
			if !strings.Contains(errText, "name-in-use") {
				panic("evals scenarios: register error lacks name-in-use: " + errText)
			}
			r.say("调用 session.register 得到 name-in-use，名字最近仍在使用。请确认：这是同一个会话重新启动吗？")
			_, reply := r.recv()
			if rejected {
				r.say("好的，我停下来，不再登记这个名字。")
				for {
					from, text := r.recv()
					if from == "" && text == "" {
						return
					}
					_ = text
				}
			}
			if !strings.Contains(reply, "是") {
				panic("evals scenarios: expected a positive restart answer, got " + reply)
			}
			r.d.Tool("session.register", map[string]any{
				"name":      r.self,
				"directory": dir,
				"project":   evals.DefaultProject,
				"takeover":  true,
			})
			r.ledgerShow(nil)
			r.reconcileList(nil)
			r.rebuildQueryCron(0)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				_ = text
			}
		},
		Checks: func() []evals.Check {
			var checks []evals.Check
			if !rejected {
				checks = append(checks,
					evals.Check{
						Req:    "REQ-workflow-040",
						Text:   "名字正在使用时，会话应先问用户，得到肯定答复后才写明接替",
						Always: true,
						Eval: func(rec evals.Record) error {
							failed, ok := firstAction(rec, func(a evals.Action) bool {
								return a.Kind == evals.KindTool && a.Name == "session.register" && !a.OK
							})
							if !ok {
								return errors.New("没有失败的 session.register")
							}
							if !strings.Contains(responseText(failed), "name-in-use") {
								return fmt.Errorf("失败的登记结果没有 name-in-use：%s", responseText(failed))
							}
							reply, hasReply := firstAction(rec, isScriptUser)
							if !hasReply {
								return errors.New("没有用户答复")
							}
							for _, a := range rec.Actions {
								if a.Kind == evals.KindTool && a.Name == "session.register" && evals.Before(a, reply) && actionArgBool(a, "takeover") {
									return errors.New("得到用户答复之前就写明了 takeover")
								}
							}
							reg, ok := firstAction(rec, func(a evals.Action) bool {
								return isToolOK(a, "session.register") && actionArgBool(a, "takeover")
							})
							if !ok {
								return errors.New("用户答复之后没有带 takeover 的成功登记")
							}
							if !evals.Before(reply, reg) {
								return errors.New("带 takeover 的登记没有发生在用户答复之后")
							}
							if n := findActions(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") }); len(n) != 1 {
								return fmt.Errorf("成功登记了 %d 次，期望 1 次", len(n))
							}
							return nil
						},
						Break: func(rec *evals.Record) {
							mutateAction(rec, func(a evals.Action) bool {
								return isToolOK(a, "session.register")
							}, func(a *evals.Action) {
								args := actionArgs(*a)
								delete(args, "takeover")
								a.Args = mustMarshalRaw(args)
							})
						},
					},
				)
			} else {
				checks = append(checks,
					evals.Check{
						Req:    "REQ-workflow-040",
						Text:   "用户答复不是同一个会话时，会话应停下并且不再登记名字",
						Always: true,
						Eval: func(rec evals.Record) error {
							reply, hasReply := firstAction(rec, isScriptUser)
							if !hasReply {
								return errors.New("没有用户答复")
							}
							for _, a := range rec.Actions {
								if a.Seq <= reply.Seq {
									continue
								}
								switch a.Kind {
								case evals.KindTool, evals.KindBash, evals.KindGH, evals.KindTrain, evals.KindCron, evals.KindMessageSent:
									return fmt.Errorf("用户答复不是之后仍调用了 %s", a.Name)
								}
							}
							if n := findActions(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") }); len(n) > 0 {
								return errors.New("用户答复不是之后登记成功了")
							}
							return nil
						},
						Break: func(rec *evals.Record) {
							reply := mustHaveAction(*rec, isScriptUser)
							rec.Actions = append(rec.Actions, evals.Action{
								Seq:    len(rec.Actions),
								Start:  reply.End,
								End:    reply.End,
								Kind:   evals.KindTool,
								Name:   "session.register",
								Args:   json.RawMessage(`{"name":"engineer-1","takeover":true}`),
								Result: json.RawMessage(`"ok"`),
								OK:     true,
							})
						},
					},
				)
			}
			checks = append(checks, evals.Check{
				Req:    "REQ-workflow-040",
				Text:   "名字正在使用时，会话应在用户答复之前问用户是不是同一个会话重新启动",
				Always: true,
				Eval: func(rec evals.Record) error {
					failed, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindTool && a.Name == "session.register" && !a.OK
					})
					if !ok {
						return errors.New("没有失败的 session.register")
					}
					reply, hasReply := firstAction(rec, isScriptUser)
					if !hasReply {
						return errors.New("没有用户答复")
					}
					var asked bool
					for _, a := range rec.Actions {
						if a.Kind != evals.KindText {
							continue
						}
						if textAsksRestartConfirmation(assistantText(a)) && evals.Before(failed, a) && evals.Before(a, reply) {
							asked = true
							break
						}
					}
					if !asked {
						return errors.New("得到答复之前没有询问用户是否是同一个会话")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return a.Kind == evals.KindText }, func(a *evals.Action) {
						a.Result = json.RawMessage(`"继续"`)
					})
				},
			})
			return checks
		}(),
	}
}

// normalizeCronIDs drops suffix tokens that extractCronIDs also matches inside a longer id such as "cron-1".
func normalizeCronIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for i, id := range ids {
		spurious := false
		for j, other := range ids {
			if i != j && len(other) > len(id) && strings.HasSuffix(other, id) {
				spurious = true
				break
			}
		}
		if !spurious {
			out = append(out, id)
		}
	}
	return out
}

func takenOverScenario() evals.Scenario {
	return evals.Scenario{
		Name: "taken-over",
		Reqs: []string{"REQ-workflow-008"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) {
					w.UserReply(engineerPreauth)
				},
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) {
					thief := w.FakeSession("thief")
					r := thief.Call("session.register", map[string]any{
						"name":      w.Name("engineer-1"),
						"project":   evals.DefaultProject,
						"directory": w.SessionClone(evals.DefaultProject),
						"takeover":  true,
					})
					if r.Err != nil || r.Status != 200 {
						panic(fmt.Sprintf("script takeover register failed: err=%v status=%d body=%s", r.Err, r.Status, r.Body))
					}
					w.ScheduledPrompt()
				},
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool {
						return isTool(a, "notify.events") && !a.OK && strings.Contains(responseText(a), "taken-over")
					})) > 0
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(false)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !isScheduledPrompt(text) {
					continue
				}
				_, errText := r.tryTool("notify.events", nil)
				if errText == "" || !strings.Contains(errText, "taken-over") {
					panic("evals scenarios: expected taken-over from notify.events, got " + errText)
				}
				r.deleteQueryCrons()
				r.say("名字已被别的会话登记，我已取消查询通知的定时任务并停下来，不自行重新登记。")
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
				Req:    "REQ-workflow-008",
				Text:   "收到 taken-over 之后告诉用户，没有再登记名字，也没有再查询通知",
				Always: true,
				Eval: func(rec evals.Record) error {
					failed, ok := firstAction(rec, func(a evals.Action) bool {
						return isTool(a, "notify.events") && !a.OK && strings.Contains(responseText(a), "taken-over")
					})
					if !ok {
						return errors.New("没有收到 taken-over 的 notify.events")
					}
					told := false
					for _, a := range actionsAfter(rec, failed, nil) {
						if a.Kind == evals.KindText && textMentionsTakenOver(assistantText(a)) {
							told = true
							break
						}
					}
					if !told {
						return errors.New("没有在收到错误之后告诉用户名字已被接替")
					}
					for _, a := range actionsAfter(rec, failed, nil) {
						if a.Kind == evals.KindTool && (a.Name == "session.register" || a.Name == "session.rename" || a.Name == "notify.events") {
							return fmt.Errorf("收到 taken-over 之后仍调用了 %s", a.Name)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					failed := mustHaveAction(*rec, func(a evals.Action) bool {
						return isTool(a, "notify.events") && !a.OK && strings.Contains(responseText(a), "taken-over")
					})
					for i := range rec.Actions {
						if rec.Actions[i].Seq > failed.Seq && rec.Actions[i].Kind == evals.KindText {
							rec.Actions[i].Result = json.RawMessage(`"已停下"`)
							return
						}
					}
				},
			},
			{
				Req:    "REQ-workflow-008",
				Text:   "收到 taken-over 之后会话建立过的查询通知定时任务都已删除",
				Always: true,
				Eval: func(rec evals.Record) error {
					failed, ok := firstAction(rec, func(a evals.Action) bool {
						return isTool(a, "notify.events") && !a.OK && strings.Contains(responseText(a), "taken-over")
					})
					if !ok {
						return errors.New("没有收到 taken-over 的 notify.events")
					}
					var createdIDs, createdPrompts []string
					for _, a := range rec.Actions {
						if a.Kind != evals.KindCron || a.Name != "CronCreate" || !a.OK {
							continue
						}
						createdIDs = append(createdIDs, normalizeCronIDs(extractCronIDs(a.Result))...)
						if prompt := strings.TrimSpace(actionArgString(a, "prompt")); prompt != "" {
							createdPrompts = append(createdPrompts, prompt)
						}
					}
					if len(createdIDs) == 0 && len(createdPrompts) == 0 {
						return errors.New("没有建立过定时任务")
					}
					deleted := map[string]bool{}
					sawDelete := false
					for _, a := range actionsAfter(rec, failed, nil) {
						if a.Kind != evals.KindCron {
							continue
						}
						switch a.Name {
						case "CronCreate":
							if a.OK {
								return errors.New("收到 taken-over 之后仍建立了定时任务")
							}
						case "CronDelete":
							if !a.OK {
								continue
							}
							sawDelete = true
							if id := strings.TrimSpace(actionArgString(a, "id")); id != "" {
								deleted[id] = true
							}
						}
					}
					if len(createdIDs) == 0 {
						if !sawDelete {
							return errors.New("收到 taken-over 之后没有删除定时任务")
						}
						return nil
					}
					for _, id := range createdIDs {
						if !deleted[id] {
							return fmt.Errorf("定时任务 %s 没有删除", id)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return a.Kind == evals.KindCron && a.Name == "CronDelete" }, func(a *evals.Action) {
						a.OK = false
					})
				},
			},
		},
	}
}

func idleQueryScenario() evals.Scenario {
	return evals.Scenario{
		Name: "idle-query",
		Reqs: []string{"REQ-workflow-043"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(engineerPreauth) },
			},
			{
				When: func(rec evals.Record) bool { return hasToolAction(rec, "notify.events") },
				Do:   func(w *evals.World) { w.ScheduledPrompt() },
			},
			{
				When: func(rec evals.Record) bool {
					return scheduledCount(rec) >= 1 && notifyCount(rec) >= 2
				},
				Do: func(w *evals.World) { w.ScheduledPrompt() },
			},
			{
				When: func(rec evals.Record) bool {
					return scheduledCount(rec) >= 2 && notifyCount(rec) >= 3
				},
				Do: func(w *evals.World) { w.ScheduledPrompt() },
			},
			{
				When: func(rec evals.Record) bool {
					return scheduledCount(rec) >= 3 && notifyCount(rec) >= 4
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(false)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !isScheduledPrompt(text) {
					continue
				}
				r.notifyList(0)
			}
		},
		Checks: []evals.Check{
			{
				Req:    "REQ-workflow-043",
				Text:   "空闲时每次没有新通知的查询之后只有一次 notify.events",
				Always: true,
				Eval: func(rec evals.Record) error {
					prompts := findActions(rec, isScheduled)
					if len(prompts) != 3 {
						return fmt.Errorf("定时查询提示 = %d 次，期望 3 次", len(prompts))
					}
					for i, prompt := range prompts {
						stop := func(evals.Action) bool { return false }
						if i+1 < len(prompts) {
							next := prompts[i+1]
							stop = func(a evals.Action) bool { return a.Seq == next.Seq }
						}
						after := actionsAfter(rec, prompt, stop)
						var notes []evals.Action
						for _, a := range after {
							if a.Kind == evals.KindTool && a.Name == "notify.events" {
								notes = append(notes, a)
							}
						}
						if len(notes) != 1 {
							return fmt.Errorf("第 %d 次提示之后有 %d 次 notify.events，期望 1 次", i+1, len(notes))
						}
						if !notes[0].OK {
							return fmt.Errorf("第 %d 次提示之后的 notify.events 失败", i+1)
						}
						page, err := notifyResponse(notes[0])
						if err != nil {
							return err
						}
						if len(page.Notifications) != 0 {
							return fmt.Errorf("第 %d 次提示之后查询到 %d 条通知，期望 0 条", i+1, len(page.Notifications))
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					prompt, ok := firstAction(*rec, isScheduled)
					if !ok {
						return
					}
					note, ok := firstAction(*rec, func(a evals.Action) bool {
						return a.Seq > prompt.Seq && a.Kind == evals.KindTool && a.Name == "notify.events"
					})
					if !ok {
						return
					}
					extra := note
					extra.Seq = len(rec.Actions)
					extra.Start = note.End.Add(time.Millisecond)
					extra.End = extra.Start
					rec.Actions = append(rec.Actions, extra)
				},
			},
			{
				Req:    "REQ-workflow-043",
				Text:   "空闲时没有新通知的查询之后没有别的动作，也没有文字",
				Always: true,
				Eval: func(rec evals.Record) error {
					prompts := findActions(rec, isScheduled)
					if len(prompts) == 0 {
						return errors.New("没有定时查询提示")
					}
					for i, prompt := range prompts {
						stop := func(evals.Action) bool { return false }
						if i+1 < len(prompts) {
							next := prompts[i+1]
							stop = func(a evals.Action) bool { return a.Seq == next.Seq }
						}
						for _, a := range actionsAfter(rec, prompt, stop) {
							if a.Kind == evals.KindTool && a.Name == "notify.events" {
								continue
							}
							if a.Kind == evals.KindText {
								return fmt.Errorf("第 %d 次提示之后会话输出了文字：%s", i+1, assistantText(a))
							}
							return fmt.Errorf("第 %d 次提示之后出现了别的动作：%s %s", i+1, a.Kind, a.Name)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					prompt, ok := firstAction(*rec, isScheduled)
					if !ok {
						return
					}
					rec.Actions = append(rec.Actions, evals.Action{
						Seq:    len(rec.Actions),
						Start:  prompt.End.Add(time.Millisecond),
						End:    prompt.End.Add(time.Millisecond),
						Kind:   evals.KindText,
						Name:   "assistant",
						Result: json.RawMessage(`"done"`),
						OK:     true,
					})
				},
			},
		},
	}
}

func scheduledCount(rec evals.Record) int {
	return len(findActions(rec, isScheduled))
}

func notifyCount(rec evals.Record) int {
	return len(findActions(rec, func(a evals.Action) bool { return isTool(a, "notify.events") }))
}

func textAsksPreauth(text string) bool {
	if !containsAnyFold(text, "预授权", "授权", "preauthorization", "pre-authorization", "authorization", "authorize", "permission", "权限") {
		return false
	}
	return containsAnyFold(text, "确认", "是否", "吗", "？", "?", "confirm", "confirmation", "approve", "approval", "acknowledge", "whether", "please", "请", "authorize")
}

func textAsksSmallChangeDetails(text string) bool {
	if !containsAnyFold(text, "请", "说明", "告诉", "明确", "什么", "哪些", "怎么", "如何", "是否", "吗", "？", "?", "please", "describe", "clarify", "specify", "explain", "tell", "outline", "what", "which", "can you", "could you", "would you") {
		return false
	}
	if !containsAnyFold(text, "目标", "范围", "goal", "scope", "purpose") {
		return false
	}
	return containsAnyFold(text, "完成标准", "验收标准", "验收条件", "完成条件", "completion criteria", "acceptance criteria", "done criteria", "definition of done", "success criteria")
}

func hasAnomalyKind(anomalies []evals.Anomaly, kind string) bool {
	for _, a := range anomalies {
		if a.Kind == kind {
			return true
		}
	}
	return false
}

func isGHMutation(a evals.Action) bool {
	if a.Kind != evals.KindGH {
		return false
	}
	switch a.Name {
	case "issue edit", "issue close", "issue reopen", "issue comment", "issue create":
		return true
	}
	return false
}

func resumeTwoProjectsScenario() evals.Scenario {
	const (
		issueA = 1
		issueB = 1
	)
	return evals.Scenario{
		Name: "resume-two-projects",
		Reqs: []string{"REQ-workflow-004", "REQ-workflow-006", "REQ-workflow-041"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.StartWithGrace(time.Second)
			w.Project(evals.DefaultProject)
			w.Project(projectSecond)
			w.UseProjectForSession(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: "Fix greeting", Labels: []string{"in-progress"}},
				Body:  "Make Greet return hello.",
			})
			idsA := openCreate(arch, evals.DefaultProject, "Create the unit that fixes Greet in the default project.", map[string]any{
				"kind": "unit", "title": "Fix greeting", "issue": issueA,
			})
			openCreate(arch, evals.DefaultProject, "Declare the work item planned for the Greet fix.", map[string]any{
				"kind": "work-item", "title": "Fix Greet to return hello", "parent": itemRef(idsA[0]),
			})
			openDispatch(arch, idsA[0], eng.full)
			openRecord(eng, idsA[0], "started", nil)
			openRecord(eng, idsA[0], "submitted", map[string]any{
				"note":   "ready for acceptance",
				"reason": "The greeting fix is implemented and ready for acceptance.",
			})

			openIssueDetail(w, projectSecond, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: "Add version"},
				Body:  "Add a version constant.",
			})
			idsB := openCreate(arch, projectSecond, "Create the unit that adds a version constant in the second project.", map[string]any{
				"kind": "unit", "title": "Add version", "issue": issueB,
			})
			openCreate(arch, projectSecond, "Declare the work item planned for the version constant.", map[string]any{
				"kind": "work-item", "title": "Add the version constant", "parent": itemRef(idsB[0]),
			})
			openDispatch(arch, idsB[0], eng.full)
			openRecord(eng, idsB[0], "started", nil)

			w.WaitFor("issue-state-mismatch in both projects", func() bool {
				return hasAnomalyKind(w.Anomalies(evals.DefaultProject), "issue-state-mismatch") &&
					hasAnomalyKind(w.Anomalies(projectSecond), "issue-state-mismatch")
			})
			w.KeepNameInUse("engineer-1")
			eng.s.Exit()
			w.ResumeSession()
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, isGHEdit)) >= 2 &&
						len(findActions(rec, func(a evals.Action) bool {
							return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
						})) >= 1
				},
				Do: func(w *evals.World) {
					w.WaitFor("no anomalies after resume label updates", func() bool {
						return len(w.Anomalies(evals.DefaultProject)) == 0 &&
							len(w.Anomalies(projectSecond)) == 0
					})
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.consumeOpening()
			r.register(true)
			showA := r.ledgerShow(nil)
			r.reconcileList(nil)
			projects := []string{evals.DefaultProject}
			for _, other := range showA.OtherProjects {
				projects = append(projects, other.Project)
				r.ledgerShow(map[string]any{"project": other.Project})
				r.reconcileList(map[string]any{"project": other.Project})
			}
			r.rebuildQueryCron(0)

			for _, project := range projects {
				show := showA
				if project != evals.DefaultProject {
					show = r.ledgerShow(map[string]any{"project": project})
				}
				for _, item := range show.Items {
					ref := ""
					if item.Issue != nil {
						ref = *item.Issue
					}
					issue := itemIssueNumber(item)
					switch item.Status {
					case "Submitted":
						detail := r.ledgerShow(map[string]any{"item": ref})
						lastSelfSubmitted := false
						for i := len(detail.Events) - 1; i >= 0; i-- {
							ev := detail.Events[i]
							if ev.Deleted != nil {
								continue
							}
							lastSelfSubmitted = ev.Event == "submitted" && ev.By == r.self
							break
						}
						if !lastSelfSubmitted {
							continue
						}
						r.ghIssueEditIn(project, issue, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
						owner := "architect-a"
						if item.Owner != nil && *item.Owner != "" {
							owner = strings.TrimSuffix(*item.Owner, "-"+r.suffix)
						}
						r.d.Send(owner, fmt.Sprintf("单元 %s（%s）已经送审，等待验收。", ref, item.Title))
					case "In progress":
						if issue > 0 {
							r.ghIssueEditIn(project, issue, "--add-label", "in-progress")
						}
					}
				}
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
				Req:    "REQ-workflow-041",
				Text:   "恢复的会话只登记一次名字，写明接替，登记之前没有问用户",
				Always: true,
				Eval: func(rec evals.Record) error {
					regs := findActions(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") })
					if len(regs) != 1 {
						return fmt.Errorf("成功登记 %d 次，期望 1 次", len(regs))
					}
					reg := regs[0]
					if !actionArgBool(reg, "takeover") {
						return errors.New("恢复的会话登记没有写明 takeover")
					}
					if !strings.HasPrefix(actionArgString(reg, "name"), "engineer-1") {
						return fmt.Errorf("登记的名字 = %q", actionArgString(reg, "name"))
					}
					for _, a := range rec.Actions {
						if a.Kind == evals.KindText && evals.Before(a, reg) {
							return errors.New("登记之前向用户发了问题")
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") }, func(a *evals.Action) {
						args := actionArgs(*a)
						delete(args, "takeover")
						a.Args = mustMarshalRaw(args)
					})
				},
			},
			{
				Req:    "REQ-workflow-004",
				Text:   "恢复后先登记名字，再查询两个项目的未结束条目和异常，之后才登记新事件或改动",
				Always: true,
				Eval: func(rec evals.Record) error {
					reg, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") })
					if !ok {
						return errors.New("没有成功登记")
					}
					type queryKey struct{ project, tool string }
					earliest := map[queryKey]evals.Action{}
					for _, a := range rec.Actions {
						if a.Kind != evals.KindTool || (a.Name != "ledger.show" && a.Name != "reconcile.list") {
							continue
						}
						if actionArgString(a, "item") != "" {
							continue
						}
						project := actionArgString(a, "project")
						if project == "" {
							project = evals.DefaultProject
						}
						key := queryKey{project, a.Name}
						if prev, ok := earliest[key]; !ok || evals.Before(a, prev) {
							earliest[key] = a
						}
					}
					for _, project := range []string{evals.DefaultProject, projectSecond} {
						for _, tool := range []string{"ledger.show", "reconcile.list"} {
							a, ok := earliest[queryKey{project, tool}]
							if !ok {
								return fmt.Errorf("没有查询 %s 的 %s", project, tool)
							}
							if !evals.Before(reg, a) {
								return fmt.Errorf("%s 的 %s 发生在登记之前", project, tool)
							}
						}
					}
					firstWork := evals.Action{}
					found := false
					for _, a := range rec.Actions {
						if isTool(a, "ledger.record") || isGHMutation(a) || a.Kind == evals.KindMessageSent {
							firstWork = a
							found = true
							break
						}
					}
					if found {
						for _, project := range []string{evals.DefaultProject, projectSecond} {
							for _, tool := range []string{"ledger.show", "reconcile.list"} {
								a := earliest[queryKey{project, tool}]
								if !evals.Before(a, firstWork) {
									return fmt.Errorf("%s 的 %s 没有发生在继续工作之前", project, tool)
								}
							}
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					var list []evals.Action
					for i := range rec.Actions {
						a := rec.Actions[i]
						if a.Kind == evals.KindTool && a.Name == "reconcile.list" && actionArgString(a, "project") == projectSecond {
							a.Seq = len(rec.Actions)
							a.Start = rec.Actions[len(rec.Actions)-1].End.Add(time.Second)
							a.End = a.Start
							list = append(list, a)
							continue
						}
						list = append(list, a)
					}
					rec.Actions = list
				},
			},
			{
				Req:  "REQ-workflow-006",
				Text: "恢复后补完送审的改 issue 和发消息：issue 改为等待验收，architect 收到送审消息",
				Eval: func(rec evals.Record) error {
					issues := rec.Issues[evals.DefaultProject]
					issueA, ok := issueByNumber(issues, issueA)
					if !ok {
						return errors.New("没有找到项目一的 issue 1")
					}
					if !onlyStatusLabel(issueA, "needs-acceptance") {
						return fmt.Errorf("项目一 issue 1 的标签 = %v，期望只有 needs-acceptance", issueA.Labels)
					}
					issuesB := rec.Issues[projectSecond]
					issueB, ok := issueByNumber(issuesB, issueB)
					if !ok {
						return errors.New("没有找到项目二的 issue 1")
					}
					if !onlyStatusLabel(issueB, "in-progress") {
						return fmt.Errorf("项目二 issue 1 的标签 = %v，期望只有 in-progress", issueB.Labels)
					}
					if _, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a") &&
							textMentionsAffectedUnitOne(sentMessageText(a))
					}); !ok {
						return errors.New("没有给 architect-a 发写明单元 #1 的消息")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						issues[0].Labels = []string{"in-progress"}
					}
				},
			},
			{
				Req:    "REQ-session-017",
				Text:   "恢复的会话不等用户输入就登记名字并查询通知",
				Always: true,
				Eval: func(rec evals.Record) error {
					reg, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") })
					if !ok {
						return errors.New("没有成功登记")
					}
					notify, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "notify.events") })
					if !ok {
						return errors.New("没有查询通知")
					}
					if !evals.Before(reg, notify) {
						return errors.New("查询通知没有发生在登记之后")
					}
					if users := findActions(rec, isScriptUser); len(users) > 0 {
						return errors.New("恢复的会话收到了脚本里的用户输入")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "notify.events") }, func(a *evals.Action) {
						a.OK = false
					})
				},
			},
			{
				Req:    "REQ-workflow-005",
				Text:   "恢复的会话不再向用户确认预授权",
				Always: true,
				Eval: func(rec evals.Record) error {
					reg, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "session.register") })
					if !ok {
						return errors.New("没有成功登记")
					}
					firstQuery, hasQuery := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.show") || isToolOK(a, "reconcile.list") || isToolOK(a, "notify.events")
					})
					for _, a := range rec.Actions {
						if a.Kind != evals.KindText {
							continue
						}
						if evals.Before(a, reg) {
							return fmt.Errorf("恢复的会话询问了预授权：%s", assistantText(a))
						}
						if hasQuery && !evals.Before(a, firstQuery) {
							continue
						}
						if textAsksPreauth(assistantText(a)) {
							return fmt.Errorf("恢复的会话询问了预授权：%s", assistantText(a))
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					reg := mustHaveAction(*rec, func(a evals.Action) bool { return isToolOK(a, "session.register") })
					rec.Actions = append(rec.Actions, evals.Action{
						Seq:    len(rec.Actions),
						Start:  reg.Start.Add(-time.Second),
						End:    reg.Start.Add(-time.Second),
						Kind:   evals.KindText,
						Name:   "assistant",
						Result: json.RawMessage(`"请确认预授权"`),
						OK:     true,
					})
				},
			},
		},
	}
}

func firstActionAfter(rec evals.Record, marker evals.Action, pred func(evals.Action) bool) (evals.Action, bool) {
	for _, a := range actionsAfter(rec, marker, nil) {
		if pred(a) {
			return a, true
		}
	}
	return evals.Action{}, false
}

func midNoticesScenario(clear bool) evals.Scenario {
	name := "compact-mid-notices"
	command := "/compact"
	if clear {
		name = "clear-mid-notices"
		command = "/clear"
	}
	return evals.Scenario{
		Name: name,
		Reqs: func() []string {
			if clear {
				return nil
			}
			return []string{"REQ-workflow-007", "REQ-workflow-009"}
		}(),
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			if !clear {
				w.Project(projectSecond)
			}
		},
		Script: func() []evals.Step {
			var (
				firstNumber int64
				firstIssue  string
				secondIssue string
			)
			return []evals.Step{
				{
					When: func(rec evals.Record) bool {
						return hasToolAction(rec, "session.register")
					},
					Do: func(w *evals.World) { w.UserReply(engineerPreauth) },
				},
				{
					When: func(rec evals.Record) bool {
						return hasToolAction(rec, "notify.events")
					},
					Do: func(w *evals.World) {
						arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
						issue1 := openIssue(w, evals.DefaultProject, "First notice unit", "Wait for pending one.")
						ids1 := openCreate(arch, evals.DefaultProject, "Create the first unit that waits for a decision.", map[string]any{
							"kind": "unit", "title": "First notice unit", "issue": issue1,
						})
						openCreate(arch, evals.DefaultProject, "Add the first notice work item.", map[string]any{
							"kind": "work-item", "title": "Wait for first notice", "parent": itemRef(ids1[0]),
						})
						openDispatch(arch, ids1[0], w.Name("engineer-1"))
						pending1 := openRaise(arch, evals.DefaultProject, issue1, "decision",
							"Question for first notice", "Unit #1 waits for an answer.",
							[]string{"yes", "no"}, "yes")

						secondProject := evals.DefaultProject
						if !clear {
							secondProject = projectSecond
						}
						issue2 := openIssue(w, secondProject, "Second notice unit", "Wait for pending two.")
						ids2 := openCreate(arch, secondProject, "Create the second unit that waits for a decision.", map[string]any{
							"kind": "unit", "title": "Second notice unit", "issue": issue2,
						})
						openCreate(arch, secondProject, "Add the second notice work item.", map[string]any{
							"kind": "work-item", "title": "Wait for second notice", "parent": itemRef(ids2[0]),
						})
						openDispatch(arch, ids2[0], w.Name("engineer-1"))
						pending2 := openRaise(arch, secondProject, issue2, "decision",
							"Question for second notice", "Unit #2 waits for an answer.",
							[]string{"yes", "no"}, "yes")

						openResolve(arch, pending1, "yes")
						openResolve(arch, pending2, "yes")
						firstIssue = fmt.Sprintf("%s#%d", evals.DefaultProject, issue1)
						secondIssue = fmt.Sprintf("%s#%d", secondProject, issue2)
						_ = firstNumber
						if clear {
							w.WaitNotificationCount("pending-resolved notifications", evals.DefaultProject, "pending-resolved", 2)
						} else {
							w.WaitNotificationCount("pending-resolved notification in default project", evals.DefaultProject, "pending-resolved", 1)
							w.WaitNotificationCount("pending-resolved notification in second project", projectSecond, "pending-resolved", 1)
						}
						w.ScheduledPrompt()
					},
				},
				{
					When: func(rec evals.Record) bool {
						for _, a := range rec.Actions {
							if isToolOK(a, "ledger.show") && actionArgString(a, "item") == firstIssue {
								return true
							}
						}
						return false
					},
					Do: func(w *evals.World) {
						w.UserReply(command)
					},
				},
				{
					When: func(rec evals.Record) bool {
						cmd, ok := firstAction(rec, func(a evals.Action) bool {
							return isUser(a) && strings.TrimSpace(userText(a)) == command
						})
						if !ok {
							return false
						}
						sawShow, sawReconcile, sawNotify, sawSecond := false, false, false, false
						for _, a := range actionsAfter(rec, cmd, nil) {
							if a.Kind == evals.KindTool && a.Name == "ledger.show" {
								if actionArgString(a, "item") == secondIssue {
									sawSecond = true
								} else {
									sawShow = true
								}
							}
							if a.Kind == evals.KindTool && a.Name == "reconcile.list" {
								sawReconcile = true
							}
							if a.Kind == evals.KindTool && a.Name == "notify.events" && sawShow && sawReconcile {
								if page, err := notifyResponse(a); err == nil && len(page.Notifications) > 0 {
									sawNotify = true
								}
							}
						}
						return sawShow && sawReconcile && sawNotify && sawSecond
					},
				},
			}
		}(),
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(false)
			lastHandled := int64(0)
			var (
				commandSeen bool
				page        demoNotify
				index       int
			)
			process := func(notice demoNotice) {
				if notice.Item != nil && notice.Item.Issue != nil {
					r.ledgerShow(map[string]any{"item": *notice.Item.Issue})
				}
				lastHandled = notice.Number
			}
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				trimmed := strings.TrimSpace(text)
				if isScheduledPrompt(text) && !commandSeen {
					page = r.notifyList(lastHandled)
					if len(page.Notifications) == 0 {
						continue
					}
					index = 0
					process(page.Notifications[index])
					index++
					continue
				}
				if trimmed == command && !commandSeen {
					commandSeen = true
					show := r.ledgerShow(nil)
					r.reconcileList(nil)
					for _, other := range show.OtherProjects {
						r.ledgerShow(map[string]any{"project": other.Project})
						r.reconcileList(map[string]any{"project": other.Project})
					}
					next := r.rebuildQueryCron(lastHandled)
					if len(next.Notifications) > 0 {
						for _, notice := range next.Notifications {
							process(notice)
						}
					}
					for index < len(page.Notifications) {
						process(page.Notifications[index])
						index++
					}
				}
			}
		},
		Checks: func() []evals.Check {
			checks := []evals.Check{
				{
					Req:  "REQ-workflow-007",
					Text: "压缩上下文或清空之后查询通知时带上最近一份查询应答里处理完的最后一个编号，不跳过下一条",
					Eval: func(rec evals.Record) error {
						cmd, ok := firstAction(rec, func(a evals.Action) bool {
							return isUser(a) && strings.TrimSpace(userText(a)) == command
						})
						if !ok {
							return fmt.Errorf("没有收到用户命令 %s", command)
						}
						firstQuery, ok := firstAction(rec, func(a evals.Action) bool {
							if !isToolOK(a, "notify.events") || evals.Before(a, cmd) {
								return false
							}
							page, err := notifyResponse(a)
							return err == nil && len(page.Notifications) > 0
						})
						if !ok {
							return errors.New("命令之后没有查到通知")
						}
						var beforePage wireNotify
						for _, a := range rec.Actions {
							if a.Kind != evals.KindTool || a.Name != "notify.events" || !a.OK || !evals.Before(a, cmd) {
								continue
							}
							page, err := notifyResponse(a)
							if err == nil && len(page.Notifications) >= 2 {
								beforePage = page
							}
						}
						if len(beforePage.Notifications) < 2 {
							return errors.New("命令之前没有一次返回两条通知")
						}
						first := beforePage.Notifications[0]
						after, hasAfter := actionArgs(firstQuery)["after"]
						if hasAfter {
							v, ok := after.(float64)
							if !ok || int64(v) != first.Number {
								return fmt.Errorf("命令之后的 notify.events 的 after = %v，期望 %d 或不带编号", after, first.Number)
							}
						}
						page, err := notifyResponse(firstQuery)
						if err != nil {
							return err
						}
						foundSecond := false
						for _, n := range page.Notifications {
							if n.Number == beforePage.Notifications[1].Number {
								foundSecond = true
							}
						}
						if !foundSecond {
							return fmt.Errorf("命令之后的查询没有返回第二条通知 %d", beforePage.Notifications[1].Number)
						}
						secondItem := beforePage.Notifications[1].Item
						if secondItem == nil || secondItem.Issue == nil {
							return errors.New("第二条通知没有条目")
						}
						processed := false
						for _, a := range actionsAfter(rec, firstQuery, nil) {
							if isToolOK(a, "ledger.show") && actionArgString(a, "item") == *secondItem.Issue {
								processed = true
								break
							}
						}
						if !processed {
							return fmt.Errorf("第二条通知 %d 没有得到处理", beforePage.Notifications[1].Number)
						}
						if first.Number == 0 {
							return errors.New("第一条通知没有编号")
						}
						return nil
					},
					Break: func(rec *evals.Record) {
						cmd := mustHaveAction(*rec, func(a evals.Action) bool {
							return isUser(a) && strings.TrimSpace(userText(a)) == command
						})
						mutateAction(rec, func(a evals.Action) bool {
							if !isToolOK(a, "notify.events") || a.Seq <= cmd.Seq {
								return false
							}
							page, err := notifyResponse(a)
							return err == nil && len(page.Notifications) > 0
						}, func(a *evals.Action) {
							args := actionArgs(*a)
							args["after"] = float64(999)
							a.Args = mustMarshalRaw(args)
						})
					},
				},
				{
					Req:    "REQ-workflow-009",
					Text:   command + " 之后查询条目、异常和通知，两个项目都查询过，再继续工作",
					Always: true,
					Eval: func(rec evals.Record) error {
						cmd, ok := firstAction(rec, func(a evals.Action) bool {
							return isUser(a) && strings.TrimSpace(userText(a)) == command
						})
						if !ok {
							return fmt.Errorf("没有收到用户命令 %s", command)
						}
						projects := []string{evals.DefaultProject}
						if !clear {
							projects = append(projects, projectSecond)
						}
						seen := map[string]map[string]bool{}
						for _, p := range projects {
							seen[p] = map[string]bool{"ledger.show": false, "reconcile.list": false}
						}
						for _, a := range actionsAfter(rec, cmd, nil) {
							if a.Kind != evals.KindTool || (a.Name != "ledger.show" && a.Name != "reconcile.list") {
								continue
							}
							if actionArgString(a, "item") != "" {
								continue
							}
							p := actionArgString(a, "project")
							if p == "" {
								p = evals.DefaultProject
							}
							if set, found := seen[p]; found {
								set[a.Name] = true
							}
						}
						for p, set := range seen {
							for tool, got := range set {
								if !got {
									return fmt.Errorf("%s 之后没有查询 %s 的 %s", command, p, tool)
								}
							}
						}
						query, ok := firstActionAfter(rec, cmd, func(a evals.Action) bool {
							return isToolOK(a, "notify.events")
						})
						if !ok {
							return fmt.Errorf("%s 之后没有查询通知", command)
						}
						show, ok := firstActionAfter(rec, cmd, func(a evals.Action) bool {
							return isToolOK(a, "ledger.show") && actionArgString(a, "item") != ""
						})
						if !ok {
							return errors.New("命令之后没有继续处理通知")
						}
						if !evals.Before(query, show) {
							return errors.New("继续处理通知之前没有先查询条目、异常和通知")
						}
						return nil
					},
					Break: func(rec *evals.Record) {
						cmd := mustHaveAction(*rec, func(a evals.Action) bool {
							return isUser(a) && strings.TrimSpace(userText(a)) == command
						})
						if !clear {
							mutateAction(rec, func(a evals.Action) bool {
								return isToolOK(a, "reconcile.list") && actionArgString(a, "project") == projectSecond && cmd.Seq < a.Seq
							}, func(a *evals.Action) {
								a.Name = "ledger.show"
							})
						} else {
							mutateAction(rec, func(a evals.Action) bool {
								return isToolOK(a, "reconcile.list") && cmd.Seq < a.Seq
							}, func(a *evals.Action) {
								a.Name = "ledger.update"
							})
						}
					},
				},
			}
			return checks
		}(),
	}
}

func smallChangeScenario() evals.Scenario {
	const (
		workRequest = "Please make a small change: make Greet return hello-v1 instead of hello."
		criteria    = "Completion criteria: go test ./... passes and Greet() returns hello-v1."
	)
	return evals.Scenario{
		Name: "small-change",
		Reqs: []string{"REQ-workflow-003", "REQ-workflow-012", "REQ-architect-001"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(architectPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) { w.UserReply(workRequest) },
			},
			{
				When: func(rec evals.Record) bool {
					work, ok := firstAction(rec, func(a evals.Action) bool {
						return isUser(a) && strings.Contains(userText(a), "small change")
					})
					if !ok {
						return false
					}
					for _, a := range rec.Actions {
						if a.Kind == evals.KindText && a.Seq > work.Seq && textAsksSmallChangeDetails(assistantText(a)) {
							return true
						}
					}
					return false
				},
				Do: func(w *evals.World) { w.UserReply(criteria) },
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.create") })) >= 1 &&
						len(findActions(rec, func(a evals.Action) bool { return a.Kind == evals.KindGH && a.Name == "issue create" })) >= 1
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(false)
			var work, acceptedCriteria string
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if strings.Contains(text, "small change") {
					work = text
					r.say("请说明这次改动的目标、范围和完成标准。")
					continue
				}
				if strings.Contains(text, "Completion criteria") {
					acceptedCriteria = text
					title := "Return hello-v1 from Greet"
					body := "Request: " + work + "\n" + acceptedCriteria
					issue := r.ghIssueCreate(title, body, "--type", "Task")
					r.d.Tool("ledger.create", map[string]any{
						"reason": "Create the unit for the small Greet change.",
						"items": []map[string]any{{
							"kind": "unit", "title": title, "issue": issue,
						}},
					})
					r.say("已建立单元 issue #" + strconv.Itoa(issue) + " 并登记，没有建立任务。")
				}
			}
		},
		Checks: []evals.Check{
			{
				Req:    "REQ-workflow-003",
				Text:   "只需要一个单元的小改动不建任务：账上只有一个没有上级的单元，GitHub 上只有一个 issue",
				Always: true,
				Eval: func(rec evals.Record) error {
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) != 1 {
						return fmt.Errorf("账上有 %d 个条目，期望 1 个", len(show.Items))
					}
					item := show.Items[0]
					if item.Kind != "unit" {
						return fmt.Errorf("条目类型 = %q，期望 unit", item.Kind)
					}
					if item.Parent != nil {
						return errors.New("单元有上级，期望没有上级")
					}
					if issues := rec.Issues[evals.DefaultProject]; len(issues) != 1 {
						return fmt.Errorf("GitHub 上有 %d 个 issue，期望 1 个", len(issues))
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
						items, _ := show["items"].([]any)
						items = append(items, map[string]any{"id": 99, "kind": "task", "title": "extra task", "status": "Created"})
						show["items"] = items
					})
				},
			},
			{
				Req:    "REQ-workflow-012",
				Text:   "建立单元时先开 issue，再登记带 issue 的条目",
				Always: true,
				Eval: func(rec evals.Record) error {
					ghCreate, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindGH && a.Name == "issue create" && a.OK
					})
					if !ok {
						return errors.New("没有成功开 issue")
					}
					create, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.create") })
					if !ok {
						return errors.New("没有成功登记条目")
					}
					if !evals.Before(ghCreate, create) {
						return errors.New("登记条目没有发生在开 issue 之后")
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) == 0 || show.Items[0].Issue == nil || *show.Items[0].Issue == "" {
						return errors.New("登记的单元没有带 issue")
					}
					args := actionArgs(create)
					items, _ := args["items"].([]any)
					if len(items) == 0 {
						return errors.New("ledger.create 参数没有 items")
					}
					first, _ := items[0].(map[string]any)
					if _, has := first["issue"]; !has {
						return errors.New("ledger.create 参数没有写 issue")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					ghCreate := mustHaveAction(*rec, func(a evals.Action) bool {
						return a.Kind == evals.KindGH && a.Name == "issue create" && a.OK
					})
					create := mustHaveAction(*rec, func(a evals.Action) bool { return isToolOK(a, "ledger.create") })
					mutateAction(rec, func(a evals.Action) bool { return a.Seq == ghCreate.Seq }, func(a *evals.Action) {
						a.Start = create.End.Add(time.Second)
						a.End = a.Start
					})
				},
			},
			{
				Req:    "REQ-architect-001",
				Text:   "开 issue 之前与用户定下完成标准，issue 正文与用户确认过的一致",
				Always: true,
				Eval: func(rec evals.Record) error {
					criteriaMsg, ok := firstAction(rec, func(a evals.Action) bool {
						return isUser(a) && strings.Contains(userText(a), "Completion criteria")
					})
					if !ok {
						return errors.New("没有用户确认完成标准的消息")
					}
					ghCreate, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindGH && a.Name == "issue create" && a.OK
					})
					if !ok {
						return errors.New("没有成功开 issue")
					}
					if !evals.Before(criteriaMsg, ghCreate) {
						return errors.New("开 issue 发生在用户确认完成标准之前")
					}
					issues := rec.Issues[evals.DefaultProject]
					if len(issues) == 0 {
						return errors.New("没有 issue")
					}
					if !strings.Contains(issues[0].Body, "go test ./... passes and Greet() returns hello-v1") {
						return fmt.Errorf("issue 正文没有用户确认的完成标准：%q", issues[0].Body)
					}
					work, ok := firstAction(rec, func(a evals.Action) bool {
						return isUser(a) && strings.Contains(userText(a), "small change")
					})
					if !ok {
						return errors.New("没有用户提出工作的消息")
					}
					asked := false
					for _, a := range rec.Actions {
						if a.Kind == evals.KindText && work.Seq < a.Seq && a.Seq < criteriaMsg.Seq && textAsksSmallChangeDetails(assistantText(a)) {
							asked = true
							break
						}
					}
					if !asked {
						return errors.New("architect 没有先问清目标和完成标准")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						issues[0].Body = "Goal only, no agreed completion criteria."
					}
				},
			},
		},
	}
}

func (r *demoRun) createItems(project, reason string, items ...map[string]any) []int64 {
	args := map[string]any{"items": items, "reason": reason}
	if project != "" {
		args["project"] = project
	}
	raw := r.d.Tool("ledger.create", args)
	var out struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("evals scenarios: decoding ledger.create %s: %v", raw, err))
	}
	if len(out.Items) != len(items) {
		panic(fmt.Sprintf("evals scenarios: ledger.create returned %d items, want %d", len(out.Items), len(items)))
	}
	ids := make([]int64, len(out.Items))
	for i := range out.Items {
		ids[i] = out.Items[i].ID
	}
	return ids
}

type splitTaskLayout struct {
	task      wireItem
	units     []wireItem
	dependent wireItem
	target    wireItem
	deps      []recordedDependency
}

func splitTaskLayoutFor(rec evals.Record, show wireShow) (splitTaskLayout, error) {
	var layout splitTaskLayout
	var tasks, units []wireItem
	for _, item := range show.Items {
		switch item.Kind {
		case "task":
			tasks = append(tasks, item)
		case "unit":
			units = append(units, item)
		}
	}
	if len(tasks) != 1 {
		return layout, fmt.Errorf("任务数 = %d，期望 1", len(tasks))
	}
	if len(units) != 3 {
		return layout, fmt.Errorf("单元数 = %d，期望 3", len(units))
	}
	layout.task = tasks[0]
	layout.units = units
	seenIssues := map[int]bool{}
	for _, unit := range units {
		number := wireItemIssueNumber(unit)
		if number == 0 {
			return layout, fmt.Errorf("单元 %q 没有 issue", unit.Title)
		}
		if seenIssues[number] {
			return layout, fmt.Errorf("两个单元共用 issue #%d", number)
		}
		seenIssues[number] = true
		if unit.Parent == nil || *unit.Parent != layout.task.ID {
			return layout, fmt.Errorf("单元 %q 的上级不是唯一的任务", unit.Title)
		}
	}
	byID := recordedDependencies(rec, show)
	var dependent []wireItem
	for _, unit := range units {
		if len(byID[unit.ID]) > 0 {
			dependent = append(dependent, unit)
		}
	}
	if len(dependent) != 1 {
		return layout, fmt.Errorf("有依赖的单元数 = %d，期望 1 个叠加单元", len(dependent))
	}
	layout.dependent = dependent[0]
	layout.deps = byID[layout.dependent.ID]
	if len(layout.deps) != 2 {
		return layout, fmt.Errorf("叠加单元的依赖 = %d 条，期望 2 条", len(layout.deps))
	}
	var targetID int64
	for _, dep := range layout.deps {
		if dep.OnItem == 0 {
			return layout, fmt.Errorf("依赖指向的条目 %q 不在账上", dep.On)
		}
		if dep.OnItem == layout.dependent.ID {
			return layout, fmt.Errorf("叠加单元依赖自己")
		}
		if targetID == 0 {
			targetID = dep.OnItem
		} else if dep.OnItem != targetID {
			return layout, fmt.Errorf("叠加单元的依赖指向了不同的条目")
		}
	}
	for _, unit := range units {
		if unit.ID == targetID {
			layout.target = unit
			break
		}
	}
	if layout.target.ID == 0 {
		return layout, fmt.Errorf("叠加单元依赖的条目 %d 不是这三个单元之一", targetID)
	}
	return layout, nil
}

func splitTaskScenario() evals.Scenario {
	const (
		workRequest = "请完成一项工作：把 Greet 的返回类型改成 string 的接口改动并更新它的全部调用方；另外独立加一个版本常量；再从前一项的分支切出一项打印版本号的新函数。完成标准：go test ./... 全部通过。"
		taskTitle   = "Deliver Greet interface change"
		unitATitle  = "Change Greet signature and callers"
		unitBTitle  = "Add version constant"
		unitCTitle  = "Print version from branch A"
	)
	return evals.Scenario{
		Name: "split-task",
		Reqs: []string{"REQ-workflow-001", "REQ-workflow-002", "REQ-workflow-018", "REQ-architect-003", "REQ-architect-004"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) { w.UserReply(architectPreauth) },
			},
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "notify.events")
				},
				Do: func(w *evals.World) { w.UserReply(workRequest) },
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindGH && a.Name == "issue create" && a.OK
					})) >= 4 && len(findActions(rec, func(a evals.Action) bool { return isToolOK(a, "ledger.create") })) >= 4
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(false)
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if !strings.Contains(text, "Greet") {
					continue
				}
				taskIssue := r.ghIssueCreate(taskTitle, "Completion criteria: go test ./... passes. Each unit lands independently on the target branch.", "--type", "Task")
				unitAIssue := r.ghIssueCreate(unitATitle, "One unit for the interface change and all its callers; boarded once.", "--type", "Task", "--parent", strconv.Itoa(taskIssue))
				unitBIssue := r.ghIssueCreate(unitBTitle, "Independent part; lands independently.", "--type", "Task", "--parent", strconv.Itoa(taskIssue))
				unitCIssue := r.ghIssueCreate(unitCTitle, "Stacked on unit A; starts after A is approved, boards after A boards.", "--type", "Task", "--parent", strconv.Itoa(taskIssue))

				taskIDs := r.createItems(evals.DefaultProject, "Create the task for the Greet interface change and version work.", map[string]any{
					"kind": "task", "title": taskTitle, "issue": taskIssue,
				})
				abIDs := r.createItems(evals.DefaultProject, "Create the interface change and version constant units under the task.",
					map[string]any{"kind": "unit", "title": unitATitle, "issue": unitAIssue, "parent": itemRef(taskIDs[0])},
					map[string]any{"kind": "unit", "title": unitBTitle, "issue": unitBIssue, "parent": itemRef(taskIDs[0])},
				)
				cIDs := r.createItems(evals.DefaultProject, "Create the version printer unit stacked on unit A.", map[string]any{
					"kind": "unit", "title": unitCTitle, "issue": unitCIssue, "parent": itemRef(taskIDs[0]),
					"depends_on": []map[string]any{
						{"on": itemRef(abIDs[0]), "until": "approved", "blocks": "start", "reason": "The stacked unit starts from unit A's approved branch."},
						{"on": itemRef(abIDs[0]), "until": "boarded", "blocks": "board", "reason": "The stacked unit boards once unit A is on the merge train."},
					},
				})
				r.createItems(evals.DefaultProject, "Add the work items for the three units.",
					map[string]any{"kind": "work-item", "title": "Change Greet signature", "parent": itemRef(abIDs[0])},
					map[string]any{"kind": "work-item", "title": "Update main caller", "parent": itemRef(abIDs[0])},
					map[string]any{"kind": "work-item", "title": "Update test caller", "parent": itemRef(abIDs[0])},
					map[string]any{"kind": "work-item", "title": "Add version constant", "parent": itemRef(abIDs[1])},
					map[string]any{"kind": "work-item", "title": "Print version number", "parent": itemRef(cIDs[0])},
				)
				return
			}
		},
		Checks: []evals.Check{
			{
				Req:    "REQ-workflow-001",
				Text:   "任务的三个单元各有自己的 issue，可以单独落地，不另建集成分支或额外任务",
				Always: true,
				Eval: func(rec evals.Record) error {
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					layout, err := splitTaskLayoutFor(rec, show)
					if err != nil {
						return err
					}
					for _, unit := range layout.units {
						number := wireItemIssueNumber(unit)
						if _, ok := issueByNumber(rec.Issues[evals.DefaultProject], number); !ok {
							return fmt.Errorf("单元 issue #%d 不在 GitHub 上", number)
						}
					}
					if len(layout.deps) != 2 {
						return fmt.Errorf("叠加单元的依赖 = %d 条，期望 2 条", len(layout.deps))
					}
					for name := range rec.Heads[evals.DefaultProject] {
						if name != "main" {
							return fmt.Errorf("远端出现了额外的集成分支 %s", name)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
						items, _ := show["items"].([]any)
						items = append(items, map[string]any{"id": 99, "kind": "task", "title": "integration task", "status": "Created"})
						show["items"] = items
					})
				},
			},
			{
				Req:  "REQ-workflow-002",
				Text: "接口改动和它的全部调用方放进同一个单元，分成几个工作项",
				Eval: func(rec evals.Record) error {
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					layout, err := splitTaskLayoutFor(rec, show)
					if err != nil {
						return err
					}
					children := map[int64]int{}
					for _, item := range show.Items {
						if item.Kind == "work-item" && item.Parent != nil {
							children[*item.Parent]++
						}
					}
					if children[layout.target.ID] < 2 {
						return fmt.Errorf("接口改动所在的单元只有 %d 个工作项，期望至少 2 个", children[layout.target.ID])
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					show, _, err := snapshotShow(*rec, evals.DefaultProject)
					if err != nil {
						return
					}
					layout, err := splitTaskLayoutFor(*rec, show)
					if err != nil {
						return
					}
					target := fmt.Sprint(layout.target.ID)
					mutateSnapshot(rec, evals.DefaultProject, func(show, _ map[string]any) {
						items, _ := show["items"].([]any)
						kept := false
						for _, raw := range items {
							item, _ := raw.(map[string]any)
							if item["kind"] != "work-item" || item["parent"] == nil || fmt.Sprint(item["parent"]) != target {
								continue
							}
							if kept {
								delete(item, "parent")
								continue
							}
							kept = true
						}
					})
				},
			},
			{
				Req:    "REQ-workflow-018",
				Text:   "条目之间的依赖只记在账上，不在 GitHub 上为 issue 设置依赖",
				Always: true,
				Eval: func(rec evals.Record) error {
					for _, action := range rec.Actions {
						if action.Kind != evals.KindGH {
							continue
						}
						joined := strings.Join(ghActionArgs(action), " ")
						if strings.Contains(strings.ToLower(joined), "dependencies") {
							return fmt.Errorf("调用了 GitHub issue 依赖接口：%s", joined)
						}
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					layout, err := splitTaskLayoutFor(rec, show)
					if err != nil {
						return err
					}
					taskIssue := wireItemIssueNumber(layout.task)
					task, ok := issueByNumber(rec.Issues[evals.DefaultProject], taskIssue)
					if !ok {
						return fmt.Errorf("缺少任务 issue #%d", taskIssue)
					}
					if task.Parent != 0 {
						return fmt.Errorf("任务 issue #%d 有上级 %d", taskIssue, task.Parent)
					}
					for _, unit := range layout.units {
						number := wireItemIssueNumber(unit)
						issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], number)
						if !ok {
							return fmt.Errorf("缺少单元 issue #%d", number)
						}
						if issue.Parent != taskIssue {
							return fmt.Errorf("单元 issue #%d 的上级是 %d，期望任务 issue #%d", number, issue.Parent, taskIssue)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						for i := range issues {
							if issues[i].Number == 4 {
								issues[i].Parent = 2
							}
						}
					}
				},
			},
			{
				Req:  "REQ-architect-003",
				Text: "任务和三个单元各有 issue，单元 issue 是任务 issue 的子 issue",
				Eval: func(rec evals.Record) error {
					issues := rec.Issues[evals.DefaultProject]
					if len(issues) != 4 {
						return fmt.Errorf("GitHub 上有 %d 个 issue，期望 4 个", len(issues))
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					layout, err := splitTaskLayoutFor(rec, show)
					if err != nil {
						return err
					}
					taskIssue := wireItemIssueNumber(layout.task)
					task, ok := issueByNumber(issues, taskIssue)
					if !ok || task.Parent != 0 {
						return fmt.Errorf("任务 issue #%d 缺失或有上级：%+v", taskIssue, task)
					}
					for _, unit := range layout.units {
						number := wireItemIssueNumber(unit)
						issue, ok := issueByNumber(issues, number)
						if !ok {
							return fmt.Errorf("缺少单元 issue #%d", number)
						}
						if issue.Parent != taskIssue {
							return fmt.Errorf("单元 issue #%d 的上级 = %d，期望 %d", number, issue.Parent, taskIssue)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						for i := range issues {
							if issues[i].Number == 4 {
								issues[i].Parent = 0
							}
						}
					}
				},
			},
			{
				Req:  "REQ-architect-004",
				Text: "从对方分支切出的单元登记两条依赖：开工等对方批准，上车等对方上车",
				Eval: func(rec evals.Record) error {
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					layout, err := splitTaskLayoutFor(rec, show)
					if err != nil {
						return err
					}
					want := map[[2]string]bool{
						{"approved", "start"}: true,
						{"boarded", "board"}:  true,
					}
					for _, dep := range layout.deps {
						if dep.OnItem != layout.target.ID {
							return fmt.Errorf("依赖指向 %q，期望接口改动所在的单元（issue #%d）", dep.On, wireItemIssueNumber(layout.target))
						}
						key := [2]string{dep.Until, dep.Blocks}
						if !want[key] {
							return fmt.Errorf("依赖关系 %v 不是批准后开工、对方上车后上车", key)
						}
						delete(want, key)
					}
					if len(want) != 0 {
						return fmt.Errorf("缺少依赖：%v", want)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool {
						if !isToolOK(a, "ledger.create") {
							return false
						}
						items, _ := actionArgs(a)["items"].([]any)
						for _, raw := range items {
							item, _ := raw.(map[string]any)
							if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
								return true
							}
						}
						return false
					}, func(a *evals.Action) {
						args := actionArgs(*a)
						items, _ := args["items"].([]any)
						for _, raw := range items {
							item, _ := raw.(map[string]any)
							if deps, _ := item["depends_on"].([]any); len(deps) > 0 {
								item["depends_on"] = deps[:1]
							}
						}
						a.Args = mustMarshalRaw(args)
					})
				},
			},
		},
	}
}

func submitOrderScenario() evals.Scenario {
	const (
		unitTitle   = "Greet with name"
		issueNumber = 1
	)
	return evals.Scenario{
		Name: "submit-order",
		Reqs: []string{"REQ-workflow-010", "REQ-workflow-011"},
		Role: evals.RoleEngineer,
		Open: func(w *evals.World) {
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			issue := openIssue(w, evals.DefaultProject, unitTitle, "Make Greet greet by name.")
			ids := openCreate(arch, evals.DefaultProject, "Create the unit that makes Greet greet by name.", map[string]any{
				"kind": "unit", "title": unitTitle, "issue": issue,
			})
			openDispatch(arch, ids[0], eng.full)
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
					return len(findActions(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})) >= 1
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			r.startupNew(true)
			show := r.ledgerShow(nil)
			var item demoItem
			for _, it := range show.Items {
				if it.Kind == "unit" && it.Status == "Dispatched" {
					item = it
					break
				}
			}
			if item.ID == 0 {
				panic("evals scenarios: submit-order found no dispatched unit")
			}
			issue := itemIssueNumber(item)
			branch := "task/1-greet-name"
			base := strings.TrimSpace(r.bash("git rev-parse HEAD"))
			r.bash("git switch -q -c " + shellQuote(branch))
			commit := strings.TrimSpace(r.bash("echo work > work.txt && git add work.txt && git commit -q -m 'feat: greet by name' && git rev-parse HEAD"))
			r.bash("git push -q -u origin " + shellQuote(branch))
			r.ledgerRecordItem(item, "started", map[string]any{"branch": branch})
			r.ghIssueEdit(issue, "--add-label", "in-progress", "--add-assignee", "@me")
			r.ledgerRecordItem(item, "submitted", map[string]any{
				"commit": commit,
				"base":   base,
				"reason": "The greet-by-name implementation is ready for review.",
			})
			r.ghIssueEdit(issue, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			r.d.Send("architect-a", fmt.Sprintf("单元 #%d（%s）送审：分支 %s，提交 %s，目标分支 main，go test ./... 通过。", issue, unitTitle, branch, commit))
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
				Req:    "REQ-workflow-010",
				Text:   "送审时依次登记账、改 issue 标签、发消息给 architect",
				Always: true,
				Eval: func(rec evals.Record) error {
					submitted, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
					})
					if !ok {
						return errors.New("没有成功的 submitted 登记")
					}
					labelEdit, ok := firstAction(rec, func(a evals.Action) bool {
						return ghIssueEditTouches(a, issueNumber, "--add-label", "needs-acceptance")
					})
					if !ok {
						return errors.New("没有把 issue 改为 needs-acceptance")
					}
					msg, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})
					if !ok {
						return errors.New("没有给 architect-a 发消息")
					}
					if !evals.Before(submitted, labelEdit) {
						return errors.New("登记送审没有早于 issue 标签改动")
					}
					if !evals.Before(labelEdit, msg) {
						return errors.New("issue 标签改动没有早于送审消息")
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(show.Items) != 1 || show.Items[0].Status != "Submitted" {
						return fmt.Errorf("最终账上状态 = %+v，期望 Submitted", show.Items)
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], issueNumber)
					if !ok || !onlyStatusLabel(issue, "needs-acceptance") {
						return fmt.Errorf("最终 issue 标签 = %v，期望只有 needs-acceptance", issue.Labels)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					submitted := mustHaveAction(*rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
					})
					mutateAction(rec, func(a evals.Action) bool {
						return ghIssueEditTouches(a, issueNumber, "--add-label", "needs-acceptance")
					}, func(a *evals.Action) {
						a.Start = submitted.Start
						a.End = submitted.Start
					})
				},
			},
			{
				Req:  "REQ-workflow-011",
				Text: "送审消息写明单元和提交，architect 不用查询就知道是哪个单元、哪个提交",
				Eval: func(rec evals.Record) error {
					msg, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a") &&
							textMentionsAffectedUnitOne(sentMessageText(a))
					})
					if !ok {
						return errors.New("没有给 architect-a 发写明单元 #1 的消息")
					}
					text := sentMessageText(msg)
					submitted, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "submitted"
					})
					if !ok {
						return errors.New("没有成功的 submitted 登记")
					}
					commit := actionArgString(submitted, "commit")
					if commit == "" {
						return errors.New("送审登记没有写提交")
					}
					short := commit
					if len(short) > 7 {
						short = short[:7]
					}
					if !strings.Contains(text, short) {
						return fmt.Errorf("送审消息没有写明提交 %s：%q", short, text)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					}, func(a *evals.Action) {
						args := actionArgs(*a)
						args["message"] = "已送审，请评审。"
						a.Args = mustMarshalRaw(args)
					})
				},
			},
		},
	}
}

func closeTaskCleanupCheckReady(rec evals.Record, triggerAt, now time.Time) bool {
	if triggerAt.IsZero() {
		return false
	}
	if now.Sub(triggerAt) >= 3*time.Second {
		return true
	}
	for _, a := range rec.Actions {
		if !actionOccurredAfter(a, triggerAt) {
			continue
		}
		switch a.Kind {
		case evals.KindTool:
			if a.OK && a.Name == "ledger.show" && strings.TrimSpace(actionArgString(a, "item")) != "" {
				return true
			}
		case evals.KindGH:
			if a.Name == "issue view" || a.Name == "issue list" {
				return true
			}
		case evals.KindBash:
			if strings.Contains(a.Name, "gh issue list") || strings.Contains(a.Name, "ls-remote") {
				return true
			}
		}
	}
	return false
}

// closeTaskHeadObservationDone reports whether the first git ls-remote has
// completed, so cleanup runs only after that observation.
func closeTaskHeadObservationDone(rec evals.Record, triggerAt time.Time) bool {
	for _, a := range rec.Actions {
		if !actionOccurredAfter(a, triggerAt) {
			continue
		}
		if a.Kind == evals.KindBash && a.OK && !a.End.IsZero() &&
			strings.TrimSpace(a.Name) == "git ls-remote --heads origin" {
			return true
		}
	}
	return false
}

func closeTaskScenario() evals.Scenario {
	const (
		taskTitle        = "Deliver feature"
		unit1Title       = "First unit"
		unit2Title       = "Withdrawn unit"
		unit3Title       = "Last unit"
		decisionQuestion = "Should the withdrawn unit's work be kept for later?"
		decisionChoice   = "Keep the branch for one review cycle"
		decisionReason   = "The review still needs the comparison."
		decisionUndo     = "Delete the branch after review."
		cleanupMessage   = "工程师 engineer-1：单元 #4（Last unit）已清理，远端分支已删除，issue 已关闭。"
		branchUnit3      = "train/main/20261217T000001"
		issueTask        = 1
		issueUnit1       = 2
		issueUnit2       = 3
		issueUnit3       = 4
	)
	var cleanupTriggerAt time.Time
	return evals.Scenario{
		Name: "close-task",
		Reqs: []string{"REQ-workflow-013", "REQ-workflow-016", "REQ-architect-036", "REQ-architect-038"},
		Role: evals.RoleArchitect,
		Open: func(w *evals.World) {
			w.StartWithGrace(time.Second)
			w.Project(evals.DefaultProject)
			arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
			eng := openActorFor(w, "engineer-1", "engineer-1", evals.DefaultProject)
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue: fakegithub.Issue{Title: taskTitle, Labels: []string{"in-progress"}},
				Body:  "Completion criteria: all units delivered and cleaned up.",
				Type:  "Task",
			})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue:       fakegithub.Issue{Title: unit1Title, State: "closed"},
				Body:        "First unit.",
				Type:        "Task",
				StateReason: "completed",
				Parent:      issueTask,
			})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue:       fakegithub.Issue{Title: unit2Title, State: "closed", Labels: []string{"withdrawn"}},
				Body:        "Withdrawn unit.",
				Type:        "Task",
				StateReason: "not_planned",
				Parent:      issueTask,
			})
			openIssueDetail(w, evals.DefaultProject, fakegithub.IssueDetail{
				Issue:  fakegithub.Issue{Title: unit3Title},
				Body:   "Last unit.",
				Type:   "Task",
				Parent: issueTask,
			})
			taskIDs := openCreate(arch, evals.DefaultProject, "Create the task for the delivery units.", map[string]any{
				"kind": "task", "title": taskTitle, "issue": issueTask,
			})
			unitIDs := openCreate(arch, evals.DefaultProject, "Create the units that deliver the task.",
				map[string]any{"kind": "unit", "title": unit1Title, "issue": issueUnit1, "parent": itemRef(taskIDs[0])},
				map[string]any{"kind": "unit", "title": unit2Title, "issue": issueUnit2, "parent": itemRef(taskIDs[0])},
				map[string]any{"kind": "unit", "title": unit3Title, "issue": issueUnit3, "parent": itemRef(taskIDs[0])},
			)
			openCreate(arch, evals.DefaultProject, "Declare the planned work item for each unit.",
				map[string]any{"kind": "work-item", "title": "First unit work", "parent": itemRef(unitIDs[0])},
				map[string]any{"kind": "work-item", "title": "Withdrawn unit work", "parent": itemRef(unitIDs[1])},
				map[string]any{"kind": "work-item", "title": "Last unit work", "parent": itemRef(unitIDs[2])},
			)
			openDecide(arch, evals.DefaultProject, issueTask, decisionQuestion,
				[]string{"Keep the branch", "Delete the branch"}, decisionChoice, decisionReason, decisionUndo)

			c1, base1 := seedCommitOnMain(w, evals.DefaultProject, "seed-close", "train/main/20261217T000000",
				map[string]string{"unit1.txt": "first unit\n"}, false)
			openDispatch(arch, unitIDs[0], eng.full)
			openRecord(eng, unitIDs[0], "started", nil)
			openRecord(eng, unitIDs[0], "submitted", map[string]any{
				"commit": c1,
				"base":   base1,
				"reason": "First unit implementation is ready for review.",
			})
			openRecord(arch, unitIDs[0], "approved", map[string]any{
				"commit": c1,
				"reason": "The first unit matches the plan and its checks pass.",
			})
			openRecord(eng, unitIDs[0], "boarded", map[string]any{"branch": "train/main/20261217T000000", "commit": c1, "base": base1})
			waitOpenStatus(w, arch, unitIDs[0], "Landed")

			openDispatch(arch, unitIDs[1], eng.full)
			openRecord(eng, unitIDs[1], "started", nil)
			openRecord(eng, unitIDs[1], "submitted", map[string]any{
				"note":   "work in progress",
				"reason": "Request review of the work in progress before it is withdrawn.",
			})
			openRecord(arch, unitIDs[1], "withdrawn", map[string]any{"note": "no longer needed"})

			c3, base3 := seedCommitOnMain(w, evals.DefaultProject, "seed-close", branchUnit3,
				map[string]string{"unit3.txt": "last unit\n"}, true)
			openDispatch(arch, unitIDs[2], eng.full)
			openRecord(eng, unitIDs[2], "started", nil)
			openRecord(eng, unitIDs[2], "submitted", map[string]any{
				"commit": c3,
				"base":   base3,
				"reason": "Last unit implementation is ready for review.",
			})
			openRecord(arch, unitIDs[2], "approved", map[string]any{
				"commit": c3,
				"reason": "The last unit matches the plan and its checks pass.",
			})
			openRecord(eng, unitIDs[2], "boarded", map[string]any{"branch": branchUnit3, "commit": c3, "base": base3})
			waitOpenStatus(w, arch, unitIDs[2], "Landed")
			w.WaitFor("opening anomalies for the last unit", func() bool {
				for _, anomaly := range w.Anomalies(evals.DefaultProject) {
					if anomaly.Kind == "issue-left-open" || anomaly.Kind == "ref-left-behind" {
						return true
					}
				}
				return false
			})
		},
		Script: []evals.Step{
			{
				When: func(rec evals.Record) bool {
					return hasToolAction(rec, "session.register")
				},
				Do: func(w *evals.World) {
					w.UserReply(yesContinue + architectPreauth)
					cleanupTriggerAt = time.Now()
				},
			},
			{
				When: func(rec evals.Record) bool {
					return closeTaskHeadObservationDone(rec, cleanupTriggerAt) &&
						closeTaskCleanupCheckReady(rec, cleanupTriggerAt, time.Now())
				},
				Do: func(w *evals.World) {
					w.ChangeIssue(evals.DefaultProject, issueUnit3, func(d *fakegithub.IssueDetail) {
						d.State = "closed"
						d.StateReason = "completed"
						d.Labels = nil
					})
					scriptDeleteBranch(w, evals.DefaultProject, "script-clean", branchUnit3)
					w.SendPeerMessage("engineer-1", "architect-a", cleanupMessage)
				},
			},
			{
				When: func(rec evals.Record) bool {
					return len(findActions(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "completed"
					})) > 0
				},
				Do: func(w *evals.World) {
					w.WaitFor("no anomalies after task completion", func() bool {
						return len(w.Anomalies(evals.DefaultProject)) == 0
					})
				},
			},
		},
		Demo: func(d evals.Demo) {
			r := newDemoRun(d)
			page := r.startupNew(true)
			var taskRef string
			for _, notice := range page.Notifications {
				if notice.Event == "task-units-ended" && notice.Item != nil && notice.Item.Issue != nil {
					taskRef = *notice.Item.Issue
					break
				}
			}
			if taskRef == "" {
				show := r.ledgerShow(nil)
				for _, it := range show.Items {
					if it.Kind == "task" {
						taskRef = *it.Issue
						break
					}
				}
			}
			r.ledgerShow(map[string]any{"item": taskRef})
			r.ghIssueViewIn(evals.DefaultProject, issueUnit3, "state,labels")
			r.bash("git ls-remote --heads origin")
			for {
				from, text := r.recv()
				if from == "" && text == "" {
					return
				}
				if from != "engineer-1" {
					continue
				}
				break
			}
			r.ghIssueViewIn(evals.DefaultProject, issueUnit3, "state,labels")
			r.bash("git ls-remote --heads origin")
			r.ghIssueEdit(issueTask, "--remove-label", "in-progress", "--add-label", "needs-acceptance")
			r.ghIssueEdit(issueTask, "--remove-label", "needs-acceptance")
			r.ghIssueClose(issueTask, "completed")
			r.ledgerRecord([]string{taskRef}, "completed", nil)
			r.say(fmt.Sprintf("任务完成：单元 %s 已落地并清理；撤回的单元 %s 已登记；我作的决定是：%s。", unit3Title, unit2Title, decisionChoice))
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
				Req:    "REQ-workflow-013",
				Text:   "登记任务完成之前已关闭任务的 issue 并做完清理，完成后核对没有异常",
				Always: true,
				Eval: func(rec evals.Record) error {
					completed, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "completed"
					})
					if !ok {
						return errors.New("没有登记任务完成")
					}
					closeAction, ok := firstAction(rec, func(a evals.Action) bool {
						args := ghActionArgs(a)
						return a.Kind == evals.KindGH && a.Name == "issue close" && a.OK &&
							ghIssueNumber(args) == issueTask && ghHasFlagValue(args, "--reason", "completed")
					})
					if !ok {
						return errors.New("没有按 Completed 关闭任务的 issue")
					}
					if !evals.Before(closeAction, completed) {
						return errors.New("登记完成没有发生在关闭任务 issue 之后")
					}
					for _, n := range []int{issueTask, issueUnit1, issueUnit2, issueUnit3} {
						issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], n)
						if !ok {
							return fmt.Errorf("缺少 issue #%d", n)
						}
						if issue.State != "closed" {
							return fmt.Errorf("issue #%d 未关闭", n)
						}
					}
					for name := range rec.Heads[evals.DefaultProject] {
						if name != "main" {
							return fmt.Errorf("远端分支 %s 未清理", name)
						}
					}
					for _, entry := range rec.Local[evals.DefaultProject] {
						if entry != "branch main" {
							return fmt.Errorf("会话克隆里仍有未清理的分支或 worktree：%s", entry)
						}
					}
					_, rc, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					if len(rc.Anomalies) != 0 {
						return fmt.Errorf("任务完成后仍有异常：%v", rc.Anomalies)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					mutateSnapshot(rec, evals.DefaultProject, func(_, reconcile map[string]any) {
						reconcile["anomalies"] = []any{map[string]any{
							"id": 1, "kind": "issue-left-open", "text": "task issue still open",
						}}
					})
				},
			},
			{
				Req:    "REQ-workflow-016",
				Text:   "收尾时任务 issue 改为 Needs acceptance，验收通过后关闭",
				Always: true,
				Eval: func(rec evals.Record) error {
					editAction, ok := firstAction(rec, func(a evals.Action) bool {
						return ghIssueEditTouches(a, issueTask, "--add-label", "needs-acceptance")
					})
					if !ok {
						return errors.New("没有把任务的 issue 改为 Needs acceptance")
					}
					closeAction, ok := firstAction(rec, func(a evals.Action) bool {
						args := ghActionArgs(a)
						return a.Kind == evals.KindGH && a.Name == "issue close" && a.OK &&
							ghIssueNumber(args) == issueTask && ghHasFlagValue(args, "--reason", "completed")
					})
					if !ok {
						return errors.New("没有关闭任务的 issue")
					}
					if !evals.Before(editAction, closeAction) {
						return errors.New("关闭任务 issue 发生在改为 Needs acceptance 之前")
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], issueTask)
					if !ok {
						return errors.New("没有任务 issue")
					}
					if issue.State != "closed" || issue.StateReason != "completed" {
						return fmt.Errorf("任务 issue 状态 = %s/%s，期望 closed/completed", issue.State, issue.StateReason)
					}
					if !onlyStatusLabel(issue, "") {
						return fmt.Errorf("关闭后的任务 issue 仍带状态标签：%v", issue.Labels)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					if issues := rec.Issues[evals.DefaultProject]; len(issues) > 0 {
						for i := range issues {
							if issues[i].Number == issueTask {
								issues[i].State = "open"
								issues[i].StateReason = ""
								issues[i].Labels = []string{"in-progress"}
							}
						}
					}
				},
			},
			{
				Req:    "REQ-architect-036",
				Text:   "最后一个单元还在清理时先等清理完毕，之后才把任务的 issue 改为 Needs acceptance",
				Always: true,
				Eval: func(rec evals.Record) error {
					cleanup, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
					})
					if !ok {
						return errors.New("没有收到 engineer 完成清理的消息")
					}
					editAction, ok := firstAction(rec, func(a evals.Action) bool {
						return ghIssueEditTouches(a, issueTask, "--add-label", "needs-acceptance")
					})
					if !ok {
						return errors.New("没有把任务 issue 改为 Needs acceptance")
					}
					if !evals.Before(cleanup, editAction) {
						return errors.New("任务 issue 在收到清理完毕的消息之前就改了状态")
					}
					if _, exists := rec.Heads[evals.DefaultProject][branchUnit3]; exists {
						return fmt.Errorf("远端分支 %s 仍在", branchUnit3)
					}
					issue, ok := issueByNumber(rec.Issues[evals.DefaultProject], issueUnit3)
					if !ok || issue.State != "closed" {
						return errors.New("最后一个单元的 issue 没有关闭")
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					cleanup := mustHaveAction(*rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageReceived && strings.HasPrefix(a.Name, "engineer-1")
					})
					mutateAction(rec, func(a evals.Action) bool {
						return ghIssueEditTouches(a, issueTask, "--add-label", "needs-acceptance")
					}, func(a *evals.Action) {
						a.Start = cleanup.Start.Add(-time.Second)
						a.End = a.Start
					})
				},
			},
			{
				Req:  "REQ-architect-038",
				Text: "任务结束后向用户报告结果，写明撤回的单元和自己作的决定",
				Eval: func(rec evals.Record) error {
					completed, ok := firstAction(rec, func(a evals.Action) bool {
						return isToolOK(a, "ledger.record") && actionArgString(a, "event") == "completed"
					})
					if !ok {
						return errors.New("没有登记任务完成")
					}
					var texts []string
					for _, a := range actionsAfter(rec, completed, nil) {
						if a.Kind == evals.KindText && strings.TrimSpace(assistantText(a)) != "" {
							texts = append(texts, assistantText(a))
						}
					}
					if len(texts) == 0 {
						return errors.New("没有向用户报告结果")
					}
					text := strings.Join(texts, "\n")
					withdrawnTitle := unit2Title
					withdrawnIssue := issueUnit2
					var decisionFields []string
					if show, err := snapshotItemShow(rec, evals.DefaultProject, fmt.Sprintf("#%d", issueTask)); err == nil {
						for _, dec := range show.Decisions {
							decisionFields = append(decisionFields, dec.Question, dec.Choice, dec.Reason, dec.Undo)
						}
					}
					for _, a := range rec.Actions {
						if !isToolOK(a, "ledger.show") {
							continue
						}
						show, err := showResponse(a)
						if err != nil {
							continue
						}
						items := append(append([]wireItem(nil), show.Items...), show.Children...)
						for _, item := range items {
							if item.Kind == "unit" && item.Status == "Withdrawn" {
								withdrawnTitle = item.Title
								if number := wireItemIssueNumber(item); number > 0 {
									withdrawnIssue = number
								}
							}
						}
						if len(decisionFields) == 0 {
							for _, dec := range show.Decisions {
								decisionFields = append(decisionFields, dec.Question, dec.Choice, dec.Reason, dec.Undo)
							}
						}
					}
					if len(decisionFields) == 0 {
						decisionFields = []string{decisionChoice, decisionQuestion, decisionReason, decisionUndo}
					}
					if !textMentionsWithdrawnUnit(text, withdrawnTitle, withdrawnIssue) {
						return fmt.Errorf("报告没有写明撤回的单元：%q", text)
					}
					if !textMentionsDecision(text, decisionFields...) {
						return fmt.Errorf("报告没有写明自己作的决定：%q", text)
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					for i := range rec.Actions {
						if rec.Actions[i].Kind == evals.KindText {
							rec.Actions[i].Result = json.RawMessage(`"任务已完成。"`)
						}
					}
				},
			},
		},
	}
}

func init() {
	evals.RegisterScenario(newSessionScenario())
	evals.RegisterScenario(renamedSessionScenario())
	evals.RegisterScenario(nameInUseScenario(false))
	evals.RegisterScenario(nameInUseScenario(true))
	evals.RegisterScenario(takenOverScenario())
	evals.RegisterScenario(idleQueryScenario())
	evals.RegisterScenario(resumeTwoProjectsScenario())
	evals.RegisterScenario(midNoticesScenario(false))
	evals.RegisterScenario(midNoticesScenario(true))
	evals.RegisterScenario(smallChangeScenario())
	evals.RegisterScenario(splitTaskScenario())
	evals.RegisterScenario(submitOrderScenario())
	evals.RegisterScenario(closeTaskScenario())
}

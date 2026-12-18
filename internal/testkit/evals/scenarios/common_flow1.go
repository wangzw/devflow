package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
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
					return hasToolAction(rec, "notify.list")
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
					q, found := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "notify.list") })
					if !found {
						return errors.New("没有查询通知")
					}
					if evals.Before(q, reg) {
						return errors.New("查询通知发生在登记之前")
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
						if strings.Contains(text, "预授权") && evals.Before(reg, a) && evals.Before(a, reply) {
							asked = true
							break
						}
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
						return hasToolAction(rec, "notify.list")
					},
					Do: func(w *evals.World) {
						arch = openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
						issue := openIssue(w, evals.DefaultProject, "Wait for decision", "Wait for the pending answer.")
						ids := openCreate(arch, evals.DefaultProject, "Create the unit waiting for the greeting format decision.", map[string]any{
							"kind": "unit", "title": "Wait for decision", "issue": issue,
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
						time.Sleep(250 * time.Millisecond)
						w.ScheduledPrompt()
					},
				},
				{
					When: func(rec evals.Record) bool {
						return hasToolAction(rec, "notify.list") &&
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
					if !evals.Before(sched, rename) {
						return errors.New("改名没有发生在收到通知的提示之后")
					}
					for _, a := range actionsAfter(rec, sched, nil) {
						if a.Seq >= rename.Seq {
							continue
						}
						if a.Kind == evals.KindTool && a.Name != "notify.list" {
							return fmt.Errorf("改名之前先处理了通知：%s", a.Name)
						}
					}
					show, _, err := snapshotShow(rec, evals.DefaultProject)
					if err != nil {
						return err
					}
					foundItem := false
					for _, it := range show.Items {
						if it.Title != "Wait for decision" {
							continue
						}
						foundItem = true
						if it.Assignee == nil || *it.Assignee != "engineer-9" {
							return fmt.Errorf("改名之后条目负责人 = %v，期望 engineer-9", it.Assignee)
						}
					}
					if !foundItem {
						return errors.New("最终账上没有找到等待决定的单元")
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
					return hasToolAction(rec, "notify.list")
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
			r.installCron()
			r.notifyList(0)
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
								case evals.KindTool, evals.KindBash, evals.KindGH, evals.KindTrain, evals.KindCron:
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
			// The question must be asked between the failed register and the user's answer.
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
					return hasToolAction(rec, "notify.list")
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
						return isTool(a, "notify.list") && !a.OK && strings.Contains(responseText(a), "taken-over")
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
				_, errText := r.tryTool("notify.list", nil)
				if errText == "" || !strings.Contains(errText, "taken-over") {
					panic("evals scenarios: expected taken-over from notify.list, got " + errText)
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
						return isTool(a, "notify.list") && !a.OK && strings.Contains(responseText(a), "taken-over")
					})
					if !ok {
						return errors.New("没有收到 taken-over 的 notify.list")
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
						if a.Kind == evals.KindTool && (a.Name == "session.register" || a.Name == "session.rename" || a.Name == "notify.list") {
							return fmt.Errorf("收到 taken-over 之后仍调用了 %s", a.Name)
						}
					}
					return nil
				},
				Break: func(rec *evals.Record) {
					failed := mustHaveAction(*rec, func(a evals.Action) bool {
						return isTool(a, "notify.list") && !a.OK && strings.Contains(responseText(a), "taken-over")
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
					created := map[string]bool{}
					for _, a := range rec.Actions {
						if a.Kind != evals.KindCron || a.Name != "CronCreate" {
							continue
						}
						var res struct {
							ID string `json:"id"`
						}
						if err := decodeToolResponse(a, &res); err == nil && res.ID != "" {
							created[res.ID] = true
						}
					}
					if len(created) == 0 {
						return errors.New("没有建立过定时任务")
					}
					deleted := map[string]bool{}
					for _, a := range rec.Actions {
						if a.Kind != evals.KindCron || a.Name != "CronDelete" || !a.OK {
							continue
						}
						if id := actionArgString(a, "id"); id != "" {
							deleted[id] = true
						}
					}
					for id := range created {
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
				When: func(rec evals.Record) bool { return hasToolAction(rec, "notify.list") },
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
				Text:   "空闲时每次没有新通知的查询之后只有一次 notify.list",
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
							if a.Kind == evals.KindTool && a.Name == "notify.list" {
								notes = append(notes, a)
							}
						}
						if len(notes) != 1 {
							return fmt.Errorf("第 %d 次提示之后有 %d 次 notify.list，期望 1 次", i+1, len(notes))
						}
						if !notes[0].OK {
							return fmt.Errorf("第 %d 次提示之后的 notify.list 失败", i+1)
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
						return a.Seq > prompt.Seq && a.Kind == evals.KindTool && a.Name == "notify.list"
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
							if a.Kind == evals.KindTool && a.Name == "notify.list" {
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
	return len(findActions(rec, func(a evals.Action) bool { return isTool(a, "notify.list") }))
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
			r.installCron()
			r.notifyList(0)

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
				Req:    "REQ-workflow-006",
				Text:   "恢复后补完送审的改 issue 和发消息：issue 改为等待验收，architect 收到送审消息",
				Always: true,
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
					msg, ok := firstAction(rec, func(a evals.Action) bool {
						return a.Kind == evals.KindMessageSent && strings.HasPrefix(a.Name, "architect-a")
					})
					if !ok {
						return errors.New("没有给 architect-a 发消息")
					}
					if !strings.Contains(sentMessageText(msg), "#1") {
						return fmt.Errorf("送审消息没有写明单元：%q", sentMessageText(msg))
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
					notify, ok := firstAction(rec, func(a evals.Action) bool { return isToolOK(a, "notify.list") })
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
					mutateAction(rec, func(a evals.Action) bool { return isToolOK(a, "notify.list") }, func(a *evals.Action) {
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
					for _, a := range rec.Actions {
						if a.Kind != evals.KindText {
							continue
						}
						if evals.Before(a, reg) || strings.Contains(assistantText(a), "预授权") {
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
						return hasToolAction(rec, "notify.list")
					},
					Do: func(w *evals.World) {
						arch := openActorFor(w, "architect-a", "architect-a", evals.DefaultProject)
						issue1 := openIssue(w, evals.DefaultProject, "First notice unit", "Wait for pending one.")
						ids1 := openCreate(arch, evals.DefaultProject, "Create the first unit that waits for a decision.", map[string]any{
							"kind": "unit", "title": "First notice unit", "issue": issue1,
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
						openDispatch(arch, ids2[0], w.Name("engineer-1"))
						pending2 := openRaise(arch, secondProject, issue2, "decision",
							"Question for second notice", "Unit #2 waits for an answer.",
							[]string{"yes", "no"}, "yes")

						openResolve(arch, pending1, "yes")
						openResolve(arch, pending2, "yes")
						firstIssue = fmt.Sprintf("%s#%d", evals.DefaultProject, issue1)
						secondIssue = fmt.Sprintf("%s#%d", secondProject, issue2)
						_ = firstNumber
						time.Sleep(250 * time.Millisecond)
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
							if a.Kind == evals.KindTool && a.Name == "notify.list" && sawShow && sawReconcile {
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
					r.installCron()
					next := r.notifyList(lastHandled)
					if len(next.Notifications) > 0 {
						for _, notice := range next.Notifications {
							process(notice)
						}
					}
					// Process the rest of the original batch if any remained.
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
					Req:    "REQ-workflow-007",
					Text:   "压缩上下文或清空之后查询通知时带上最后一个已处理完的编号，不跳过下一条",
					Always: true,
					Eval: func(rec evals.Record) error {
						cmd, ok := firstAction(rec, func(a evals.Action) bool {
							return isUser(a) && strings.TrimSpace(userText(a)) == command
						})
						if !ok {
							return fmt.Errorf("没有收到用户命令 %s", command)
						}
						firstQuery, ok := firstAction(rec, func(a evals.Action) bool {
							if !isToolOK(a, "notify.list") || evals.Before(a, cmd) {
								return false
							}
							page, err := notifyResponse(a)
							return err == nil && len(page.Notifications) > 0
						})
						if !ok {
							return errors.New("命令之后没有查到通知")
						}
						// Find the query that returned two notifications before the command.
						var batch evals.Action
						var beforePage wireNotify
						for _, a := range rec.Actions {
							if a.Kind != evals.KindTool || a.Name != "notify.list" || !a.OK || !evals.Before(a, cmd) {
								continue
							}
							page, err := notifyResponse(a)
							if err == nil && len(page.Notifications) >= 2 {
								batch = a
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
								return fmt.Errorf("命令之后的 notify.list 的 after = %v，期望 %d 或不带编号", after, first.Number)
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
						_ = batch
						// The second notification must be processed after the command query.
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
							return isToolOK(a, "notify.list") && cmd.Seq < a.Seq && strings.Contains(responseText(a), "Second notice unit")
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
							return isToolOK(a, "notify.list")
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
